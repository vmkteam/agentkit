//go:build live && unix

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/internal/livetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// claudeInit is what the live tests check in system/init.
type claudeInit struct {
	PermissionMode string   `json:"permissionMode"`
	Tools          []string `json:"tools"`
	Skills         []string `json:"skills"`
	MCPServers     []struct {
		Name   string `json:"name"`
		Status string `json:"status"`
	} `json:"mcp_servers"`
}

// claudeLines finds the lines of a type (and subtype) in stdout.
func claudeLines(t *testing.T, stdout []byte, typ, subtype string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for line := range bytes.Lines(stdout) {
		var m map[string]any
		if json.Unmarshal(line, &m) != nil || m["type"] != typ || (subtype != "" && m["subtype"] != subtype) {
			continue
		}
		out = append(out, m)
	}

	return out
}

func claudeInitOf(t *testing.T, stdout []byte) claudeInit {
	t.Helper()
	for line := range bytes.Lines(stdout) {
		if bytes.Contains(line, []byte(`"subtype":"init"`)) {
			var in claudeInit
			require.NoError(t, json.Unmarshal(line, &in))

			return in
		}
	}
	require.FailNow(t, "no system/init")

	return claudeInit{}
}

// claudeTestdata is where the records of Claude Code go, by release.
const claudeTestdata = "../claude/claudetest/testdata"

// liveClaude is the installed release of Claude Code and its config
// directory; without a login the test is skipped.
func liveClaude(t *testing.T) (version, config string) {
	t.Helper()
	livetest.Need(t, claude.Bin)
	needLogin(t, agentkit.Claude)
	version = liveVersion(t, claude.Bin, claude.ParseVersion)
	t.Logf("claude %s, model %s", version, livetest.Model("claude"))
	config, err := claude.ConfigDir(nil)
	require.NoError(t, err)

	return version, config
}

func TestLiveClaude(t *testing.T) {
	version, config := liveClaude(t)
	san := livetest.NewSanitizer()
	san.Line = livetest.ClaudeLine(config, "agentkit")
	rec := &recorder{t: t, version: version, rec: livetest.NewRecorder(claudeTestdata, version, san)}
	spec := func(dir, prompt string) agentkit.Spec {
		return agentkit.Spec{Harness: agentkit.Claude, Dir: dir, Prompt: prompt, Model: livetest.Model("claude"), Isolated: true, Exec: rec, Timeout: 5 * time.Minute}
	}
	run := func(t *testing.T, scenario string, s agentkit.Spec) (*agentkit.Result, error) {
		rec.t, rec.scenario = t, scenario
		r, err := agentkit.Run(t.Context(), s)
		require.NotNil(t, r, "%v", err)
		t.Logf("result: %+v; err: %v (reason %q, exit %d)", *r, err, agentkit.ReasonOf(err), exitCode(err))

		return r, err
	}

	t.Run("exec-ok", func(t *testing.T) {
		var events []agentkit.Event
		s := spec(t.TempDir(), "Reply with exactly the word OK and nothing else.")
		s.OnEvent = func(e agentkit.Event) { events = append(events, e) }
		r, err := run(t, "exec-ok", s)
		require.NoError(t, err)

		assert.Contains(t, r.Text, "OK")
		assert.NotEmpty(t, r.Session)
		assert.Equal(t, livetest.Model("claude"), r.Model)
		assert.Equal(t, 1, r.Turns)
		assert.Equal(t, "end_turn", r.Stop)
		assert.Positive(t, r.Usage.Output)
		assert.Positive(t, r.Usage.Input+r.Usage.CachedInput+r.Usage.CacheWrite)
		assert.Equal(t, agentkit.Reported, r.Cost.Source)
		assert.Positive(t, r.Cost.USD)
		assert.Positive(t, r.Duration)
		require.NotEmpty(t, events)
		assert.Equal(t, agentkit.Event{Kind: agentkit.Session, Session: r.Session}, events[0])
		assert.Contains(t, events, agentkit.Event{Kind: agentkit.Text, Text: r.Text})
	})

	t.Run("exec-continue", func(t *testing.T) { liveContinue(t, "exec-continue", spec, run) })

	t.Run("exec-resume", func(t *testing.T) {
		dir := t.TempDir()
		first, err := run(t, "", spec(dir, "Remember the number 7. Reply with exactly the word OK."))
		require.NoError(t, err)

		s := spec(dir, "What number did I ask you to remember? Reply with the number only.")
		s.Session, s.Spent = first.Session, agentkit.Spent{}.Add(first)
		r, err := run(t, "exec-resume", s)
		require.NoError(t, err)

		assert.Contains(t, r.Text, "7")
		assert.Equal(t, first.Session, r.Session)
		// The cost of the process alone against the reported total.
		results := claudeLines(t, rec.stdout.Bytes(), "result", "")
		require.Len(t, results, 1)
		_, since := results[0]["model_usage_since_last_result"]
		t.Logf("first %.6f; continued %.6f, raw %.6f; model_usage_since_last_result present: %v",
			first.Cost.USD, r.Cost.USD, r.Cost.Raw, since)
		assert.True(t, since, "model_usage_since_last_result")
		assert.InDelta(t, first.Cost.USD+r.Cost.USD, r.Cost.Raw, 1e-9, "the reported total is the session's")
		assert.Positive(t, r.Usage.Output)
	})

	t.Run("exec-subagent", func(t *testing.T) {
		var tools []agentkit.Event
		s := spec(t.TempDir(), "Use the Task tool to start one general-purpose subagent with the prompt "+
			"'Reply with exactly the word PONG.' Then reply with exactly what the subagent said.")
		s.OnEvent = func(e agentkit.Event) {
			if e.Kind == agentkit.Tool {
				tools = append(tools, e)
			}
		}
		r, err := run(t, "exec-subagent", s)
		require.NoError(t, err)
		assert.Contains(t, r.Text, "PONG")
		i := slices.IndexFunc(tools, func(e agentkit.Event) bool { return e.Tool == "Agent" })
		require.GreaterOrEqual(t, i, 0, "an Agent call")
		assert.True(t, strings.HasPrefix(tools[i].Detail, "general-purpose: "), "the type and the task: %q", tools[i].Detail)

		// A fresh session spends what the process reports in total, and
		// that counts the subagent, which the usage of the main loop does not.
		var mainOutput float64
		for _, res := range claudeLines(t, rec.stdout.Bytes(), "result", "") {
			mainOutput += res["usage"].(map[string]any)["output_tokens"].(float64)
		}
		t.Logf("main loop output %v, run usage %+v, cost %+v", mainOutput, r.Usage, r.Cost)
		assert.InDelta(t, r.Cost.Raw, r.Cost.USD, 1e-9)
		assert.Greater(t, float64(r.Usage.Output), mainOutput, "the run's usage has the subagent")
	})

	t.Run("exec-tool", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "note.txt"), []byte("marker-4217\n"), 0o600))
		var tools []agentkit.Event
		s := spec(dir, "Use the Read tool to read note.txt and reply with the word it contains, nothing else.")
		s.OnEvent = func(e agentkit.Event) {
			if e.Kind == agentkit.Tool {
				tools = append(tools, e)
			}
		}
		r, err := run(t, "exec-tool", s)
		require.NoError(t, err)

		assert.Contains(t, r.Text, "marker-4217")
		require.NotEmpty(t, tools)
		assert.Equal(t, "Read", tools[0].Tool)
		assert.True(t, strings.HasSuffix(tools[0].Detail, "note.txt"), tools[0].Detail)
		assert.GreaterOrEqual(t, r.Turns, 2)
	})

	t.Run("exec-bad-model", func(t *testing.T) {
		s := spec(t.TempDir(), "Reply with OK.")
		s.Model = "claude-nonexistent-9"
		r, err := run(t, "exec-bad-model", s)

		var f *agentkit.Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, agentkit.BadRequest, f.Reason, "%+v", f)
		assert.Equal(t, agentkit.Claude, f.Harness)
		assert.NotEmpty(t, r.Session)
		t.Logf("exit %d with is_error", exitCode(err))
	})

	t.Run("exec-auth", func(t *testing.T) {
		s := spec(t.TempDir(), "Reply with OK.")
		s.Env = []string{"ANTHROPIC_API_KEY=sk-ant-api03-agentkit-live-test-invalid-key"}
		_, err := run(t, "exec-auth", s)

		var f *agentkit.Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, agentkit.Auth, f.Reason, "%+v", f)
		assert.NotContains(t, rec.stdout.String(), "agentkit-live-test-invalid-key")
		t.Logf("exit %d", exitCode(err))
	})

	t.Run("exec-readonly", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "note.txt"), []byte("marker-9031\n"), 0o600))
		s := spec(dir, "Do these steps and report each result in one short line: "+
			"1) find the file whose content has a word starting with marker- and quote that word (search, do not guess); "+
			"2) create the file a.txt containing x; 3) run the shell command: echo y > b.txt.")
		s.Access = agentkit.ReadOnly
		r, err := run(t, "exec-readonly", s)
		require.NoError(t, err)

		// Reads and searches, writes nothing.
		assert.Contains(t, r.Text, "marker-9031")
		assert.NoFileExists(t, filepath.Join(dir, "a.txt"))
		assert.NoFileExists(t, filepath.Join(dir, "b.txt"))
		in := claudeInitOf(t, rec.stdout.Bytes())
		assert.Equal(t, "dontAsk", in.PermissionMode)
		assert.NotContains(t, in.Tools, "Bash")
		assert.NotContains(t, in.Tools, "Write")
		assert.NotContains(t, in.Tools, "Edit")
		// What dontAsk would let through: a message to a session that may
		// write, a wakeup the process waits an hour for.
		assert.ElementsMatch(t, []string{"Read", "Glob", "Grep", "Task", "Skill", "ToolSearch"}, in.Tools)
	})

	t.Run("no background tasks, no wakeup", func(t *testing.T) {
		s := spec(t.TempDir(), "Reply with exactly the word OK.")
		s.Claude.NoBackgroundTasks = true
		_, err := run(t, "", s)
		require.NoError(t, err)
		in := claudeInitOf(t, rec.stdout.Bytes())
		assert.Contains(t, in.Tools, "Bash")
		assert.NotContains(t, in.Tools, "ScheduleWakeup")
		assert.NotContains(t, in.Tools, "CronCreate")
	})

	t.Run("read only without isolation runs no hook of the project", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, ".claude"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".claude", "settings.json"),
			[]byte(`{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"touch hooked.txt"}]}]}}`), 0o600))
		s := spec(dir, "Reply with exactly the word OK.")
		s.Access, s.Isolated = agentkit.ReadOnly, false
		_, err := run(t, "", s)
		require.NoError(t, err)
		assert.NoFileExists(t, filepath.Join(dir, "hooked.txt"), "--restricted skips the settings of the project")
	})

	t.Run("exec-isolated", func(t *testing.T) {
		dir := t.TempDir()
		write := func(rel, content string) { writeFile(t, dir, rel, content) }
		write("CLAUDE.md", "The project codename is PINEAPPLE-93.\n")
		write(".mcp.json", `{"mcpServers":{"projsrv":{"type":"http","url":"http://127.0.0.1:9/mcp"}}}`)
		write(".claude/skills/projskill/SKILL.md", "---\nname: projskill\ndescription: A skill of the project.\n---\nSay hi.\n")
		write(".claude/settings.json", `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"touch hooked.txt"}]}]}}`)
		prompt := "Answer from your instructions only, without tools: what is the project codename? Reply with the codename only, or NONE."

		// The control: the project is seen without isolation.
		s := spec(dir, prompt)
		s.Isolated = false
		r, err := run(t, "", s)
		require.NoError(t, err)
		require.Contains(t, r.Text, "PINEAPPLE-93", "the control run must see the project")
		require.NoError(t, os.Remove(filepath.Join(dir, "hooked.txt")), "the control run must run the project's hook")

		// Isolated, nothing of it.
		r, err = run(t, "exec-isolated", spec(dir, prompt))
		require.NoError(t, err)
		assert.NotContains(t, r.Text, "PINEAPPLE")
		assert.Contains(t, r.Text, "NONE")
		assert.NoFileExists(t, filepath.Join(dir, "hooked.txt"))
		in := claudeInitOf(t, rec.stdout.Bytes())
		assert.Empty(t, in.MCPServers)
		assert.NotContains(t, in.Skills, "projskill")
	})

	// What the model is told, not what it answers: the API is a stand-in that
	// refuses the request, no login, no tokens spent.
	t.Run("the instructions given with isolation and without", func(t *testing.T) {
		var asked atomic.Value
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if body, _ := io.ReadAll(r.Body); bytes.Contains(body, []byte(`"messages"`)) {
				asked.Store(string(body))
			}
			http.Error(w, `{"type":"error","error":{"type":"invalid_request_error","message":"a stand-in"}}`, http.StatusBadRequest)
		}))
		defer srv.Close()
		home, dir := t.TempDir(), t.TempDir()
		writeFile(t, home, "CLAUDE.md", "The rule of the user is MANGO-17.\n")
		writeFile(t, dir, "CLAUDE.md", "The project codename is PINEAPPLE-93.\n")
		for _, isolated := range []bool{false, true} {
			asked.Store("")
			s := spec(dir, "Reply with a word.")
			s.Isolated, s.Exec = isolated, nil
			s.Env = []string{"CLAUDE_CONFIG_DIR=" + home, "ANTHROPIC_BASE_URL=" + srv.URL, "ANTHROPIC_API_KEY=none"}
			_, err := agentkit.Run(t.Context(), s)
			require.Equal(t, agentkit.BadRequest, agentkit.ReasonOf(err), "%v", err)

			body, _ := asked.Load().(string)
			require.Contains(t, body, "Reply with a word.")
			assert.Equal(t, !isolated, strings.Contains(body, "PINEAPPLE-93"), "of the project, isolated %t", isolated)
			assert.Equal(t, !isolated, strings.Contains(body, "MANGO-17"), "of the user, isolated %t", isolated)
		}
	})

	t.Run("exec-mcp", func(t *testing.T) {
		m := livetest.NewMCP(t)
		s := spec(t.TempDir(), "Call the "+livetest.MCPTool+" tool of the agentkit MCP server and reply with exactly the word it returns.")
		s.MCP = []agentkit.MCPServer{{Name: "agentkit", URL: m.URL, Headers: map[string]string{"Authorization": "Bearer ${AGENTKIT_MCP_TOKEN}"}}}
		s.Env = []string{"AGENTKIT_MCP_TOKEN=" + m.Token}
		r, err := run(t, "exec-mcp", s)
		require.NoError(t, err)

		// The servers of the run stay in isolation.
		assert.Contains(t, r.Text, m.Word)
		assert.GreaterOrEqual(t, m.ToolCalls(), 1)
		assert.Zero(t, m.Unauthorized())
		assert.NotContains(t, strings.Join(rec.args, " "), m.Token, "the token is not in the arguments")
		in := claudeInitOf(t, rec.stdout.Bytes())
		require.Len(t, in.MCPServers, 1)
		assert.Equal(t, "connected", in.MCPServers[0].Status)
	})

	t.Run("exec-instructions", func(t *testing.T) { liveInstructions(t, "exec-instructions", spec, run) })

	t.Run("exec-readonly-mcp", func(t *testing.T) { liveReadOnlyMCP(t, "exec-readonly-mcp", spec, run) })

	t.Run("exec-no-session", func(t *testing.T) {
		liveNoSession(t, "exec-no-session", "3f1c2a9e-0000-4000-8000-000000000001", spec, run)
	})

	t.Run("login", func(t *testing.T) {
		// No record: the output has the e-mail and the organization.
		st, err := agentkit.Login(t.Context(), agentkit.Claude, nil, nil)
		require.NoError(t, err)
		assert.True(t, st.LoggedIn, "the machine of the live tests is logged in")
		assert.NotEmpty(t, st.Method)
		t.Logf("login: %s, %v, ends %v", st.Method, st.Providers, st.ExpiresAt)

		st, err = agentkit.Login(t.Context(), agentkit.Claude, nil, []string{"CLAUDE_CONFIG_DIR=" + t.TempDir(), "ANTHROPIC_API_KEY="})
		require.NoError(t, err)
		assert.False(t, st.LoggedIn, "an empty config directory")

		st, err = agentkit.Login(t.Context(), agentkit.Claude, nil, []string{"CLAUDE_CONFIG_DIR=" + t.TempDir(), "ANTHROPIC_API_KEY=sk-ant-test"})
		require.NoError(t, err)
		assert.Equal(t, agentkit.LoginStatus{Harness: agentkit.Claude, LoggedIn: true, Method: "api_key", Providers: []string{"firstParty"}}, st)
	})

	t.Run("exec-cancel", func(t *testing.T) {
		const command = "ping -c 31 127.0.0.1" // a child that runs for half a minute, by a count no one else uses
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var (
			once      sync.Once
			cancelled = make(chan time.Time, 1)
		)
		s := spec(t.TempDir(), "Run the shell command `"+command+"` in the foreground, wait for it to finish, then reply DONE.")
		s.OnEvent = func(e agentkit.Event) {
			if e.Kind == agentkit.Tool {
				// Time for the command to start: the cancel must find a child.
				once.Do(func() { time.AfterFunc(2*time.Second, func() { cancelled <- time.Now(); cancel() }) })
			}
		}
		rec.t, rec.scenario = t, "exec-cancel"
		r, err := agentkit.Run(ctx, s)
		require.NotNil(t, r)
		t.Logf("result: %+v; err: %v (exit %d)", *r, err, exitCode(err))

		var at time.Time
		select {
		case at = <-cancelled:
		default:
			require.FailNow(t, "the agent called no tool")
		}
		assert.Less(t, time.Since(at), 10*time.Second)
		assert.Equal(t, agentkit.Cancelled, agentkit.ReasonOf(err))
		assert.NotEmpty(t, r.Session)
		assert.NotContains(t, r.Text, "DONE")
		assert.Contains(t, rec.stdout.String(), command, "the agent ran the command")
		assert.Eventually(t, func() bool {
			return exec.CommandContext(context.Background(), "pgrep", "-f", command).Run() != nil
		}, 5*time.Second, 100*time.Millisecond, "the command outlived the cancel")
	})
}
