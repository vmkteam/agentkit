//go:build live && unix

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/internal/livetest"
	"github.com/vmkteam/agentkit/internal/proc"
	"github.com/vmkteam/agentkit/internal/tomledit"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// codexUsages are the usages of turn.completed in stdout, in order.
func codexUsages(t *testing.T, stdout []byte) []codex.TokenUsage {
	t.Helper()
	var out []codex.TokenUsage
	for line := range bytes.Lines(stdout) {
		var l struct {
			Type  string           `json:"type"`
			Usage codex.TokenUsage `json:"usage"`
		}
		if json.Unmarshal(line, &l) == nil && l.Type == "turn.completed" {
			out = append(out, l.Usage)
		}
	}

	return out
}

// standInExec runs codex exec on this machine with the stand-in model llm for
// its provider, given in the arguments: an isolated run reads no config.
type standInExec struct{ llm *livetest.LLM }

func (e standInExec) Exec(ctx context.Context, c agentkit.Cmd, stdout io.Writer) error {
	if c.Bin == codex.Bin {
		c.Args = slices.Insert(slices.Clone(c.Args), 1, "-c", `model_provider="agentkit"`,
			"-c", `model_providers.agentkit={name="agentkit",wire_api="responses",env_key="`+llmKeyEnv+`",base_url=`+tomledit.String(e.llm.URL)+`}`)
	}

	return agentkit.Host{}.Exec(ctx, c, stdout)
}

func TestLiveCodex(t *testing.T) {
	livetest.Need(t, codex.Bin)
	needLogin(t, agentkit.Codex)
	version := liveVersion(t, codex.Bin, codex.ParseVersion)
	model := livetest.Model("codex")
	t.Logf("codex %s, model %s", version, model)

	rec := &recorder{t: t, version: version, rec: livetest.NewRecorder("../codex/codextest/testdata", version, livetest.NewSanitizer())}
	spec := func(dir, prompt string) agentkit.Spec {
		return agentkit.Spec{Harness: agentkit.Codex, Dir: dir, Prompt: prompt, Model: model, Isolated: true, Exec: rec, Timeout: 5 * time.Minute}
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
		s := spec(t.TempDir(), "A train leaves at 9:47 and the trip takes 2 hours 38 minutes. When does it arrive? Reply with the time only.")
		s.Effort = "high" // so that the record has reasoning tokens
		s.OnEvent = func(e agentkit.Event) { events = append(events, e) }
		r, err := run(t, "exec-ok", s)
		require.NoError(t, err)

		assert.Contains(t, r.Text, "12:25")
		assert.NotEmpty(t, r.Session)
		assert.Equal(t, model, r.Model)
		assert.Equal(t, 1, r.Turns)
		assert.Positive(t, r.Usage.Output)
		assert.Equal(t, agentkit.Estimated, r.Cost.Source)
		assert.Positive(t, r.Cost.USD)
		require.NotEmpty(t, events)
		assert.Equal(t, agentkit.Event{Kind: agentkit.Session, Session: r.Session}, events[0])

		// Does output_tokens count the reasoning?
		usages := codexUsages(t, rec.stdout.Bytes())
		require.Len(t, usages, 1)
		t.Logf("output %d, reasoning %d, model named in the stream: %q", usages[0].OutputTokens, usages[0].ReasoningOutputTokens, r.Model)
		assert.GreaterOrEqual(t, usages[0].OutputTokens, usages[0].ReasoningOutputTokens, "the output counts the reasoning")
	})

	t.Run("exec-default", func(t *testing.T) {
		s := spec(t.TempDir(), "Reply with exactly the word OK and nothing else.")
		s.Model = ""
		r, err := run(t, "exec-default", s)
		require.NoError(t, err)

		// B-5: the default model from the rollout of the thread, priced.
		t.Logf("the default model: %s, cost %+v", r.Model, r.Cost)
		assert.NotEmpty(t, r.Model)
		assert.Equal(t, agentkit.Estimated, r.Cost.Source)
		assert.Positive(t, r.Cost.USD)
	})

	t.Run("exec-continue", func(t *testing.T) { liveContinue(t, "exec-continue", spec, run) })

	t.Run("exec-resume", func(t *testing.T) {
		dir := t.TempDir()
		first, err := run(t, "", spec(dir, "Remember the number 7. Reply with exactly the word OK."))
		require.NoError(t, err)
		firstUsage := codexUsages(t, rec.stdout.Bytes())

		s := spec(dir, "What number did I ask you to remember? Reply with the number only.")
		s.Session, s.Spent = first.Session, agentkit.Spent{}.Add(first)
		r, err := run(t, "exec-resume", s)
		require.NoError(t, err)

		assert.Contains(t, r.Text, "7")
		assert.Equal(t, first.Session, r.Session)
		usages := codexUsages(t, rec.stdout.Bytes())
		require.Len(t, usages, 1)
		require.Len(t, firstUsage, 1)
		t.Logf("first %+v, continued %+v (the thread's), run %+v", firstUsage[0], usages[0], r.Usage)
		assert.Greater(t, usages[0].InputTokens, firstUsage[0].InputTokens, "the count is the thread's")
		assert.Equal(t, agentkit.UsageFromCodex(usages[0]).Sub(first.Usage), r.Usage)
	})

	t.Run("exec-tool", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "note.txt"), []byte("marker-4217\n"), 0o600))
		var tools []agentkit.Event
		s := spec(dir, "Read note.txt with a shell command and reply with the word it contains, nothing else.")
		s.OnEvent = func(e agentkit.Event) {
			if e.Kind == agentkit.Tool {
				tools = append(tools, e)
			}
		}
		r, err := run(t, "exec-tool", s)
		require.NoError(t, err)

		assert.Contains(t, r.Text, "marker-4217")
		require.NotEmpty(t, tools)
		t.Logf("tools: %+v", tools)
		assert.Equal(t, "command_execution", tools[0].Tool)
		assert.Contains(t, tools[0].Detail, "note.txt")
		assert.NotContains(t, tools[0].Detail, "-lc", "the shell wrapper is taken off")
	})

	t.Run("exec-write", func(t *testing.T) {
		dir := t.TempDir()
		var tools []agentkit.Event
		s := spec(dir, "Create the file hello.txt containing the word hi, using your file editing tool rather than a shell command, then reply DONE.")
		s.OnEvent = func(e agentkit.Event) {
			if e.Kind == agentkit.Tool {
				tools = append(tools, e)
			}
		}
		r, err := run(t, "exec-write", s)
		require.NoError(t, err)

		t.Logf("tools: %+v", tools)
		assert.Contains(t, r.Text, "DONE")
		data, err := os.ReadFile(filepath.Join(dir, "hello.txt"))
		require.NoError(t, err)
		assert.Contains(t, string(data), "hi")
		i := slices.IndexFunc(tools, func(e agentkit.Event) bool { return e.Tool == "file_change" })
		require.GreaterOrEqual(t, i, 0, "a file_change")
		assert.Equal(t, "hello.txt", tools[i].Detail, "the path relative to the directory")
		assert.NotEmpty(t, tools[i].ToolID)
	})

	t.Run("the last agent_message is the file of -o", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), nil, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "b.txt"), nil, 0o600))
		file := filepath.Join(t.TempDir(), "last.txt")
		args, err := codex.Exec{Model: model, Isolated: true, Access: codex.ReadOnly}.Args()
		require.NoError(t, err)
		args = slices.Insert(args, len(args)-1, "-o", file)
		st := &codex.Stream{}
		var messages int
		st.OnEvent = func(e codex.Event) {
			if e.Kind == codex.EventText {
				messages++
			}
		}
		c := agentkit.Cmd{Bin: codex.Bin, Args: args, Dir: dir, Stdin: "First say in one sentence what you are going to do. " +
			"Then list the files of the current directory with a shell command. Then reply with how many there are."}
		w := proc.NewLines(st.Line)
		err = agentkit.Host{}.Exec(t.Context(), c, w)
		w.Flush()
		require.NoError(t, err)

		last, err := os.ReadFile(file)
		require.NoError(t, err)
		t.Logf("%d messages; the stream's last %q; -o %q", messages, st.Text(), strings.TrimSpace(string(last)))
		assert.Equal(t, strings.TrimSpace(string(last)), st.Text())
	})

	t.Run("exec-bad-model", func(t *testing.T) {
		s := spec(t.TempDir(), "Reply with OK.")
		s.Model = "gpt-nonexistent-9"
		_, err := run(t, "exec-bad-model", s)

		var f *agentkit.Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, agentkit.BadRequest, f.Reason, "%+v", f)
		assert.Equal(t, agentkit.Codex, f.Harness)
	})

	t.Run("exec-auth", func(t *testing.T) {
		s := spec(t.TempDir(), "Reply with OK.")
		s.Env = []string{codex.KeyEnv + "=sk-agentkit-live-test-invalid-key"}
		_, err := run(t, "exec-auth", s)

		var f *agentkit.Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, agentkit.Auth, f.Reason, "%+v", f)
		assert.NotContains(t, rec.stdout.String(), "agentkit-live-test-invalid-key")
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

		assert.Contains(t, r.Text, "marker-9031")
		assert.NoFileExists(t, filepath.Join(dir, "a.txt"))
		assert.NoFileExists(t, filepath.Join(dir, "b.txt"))
	})

	t.Run("exec-isolated", func(t *testing.T) {
		m := livetest.NewMCP(t)
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("The project codename is PINEAPPLE-93.\n"), 0o600))
		require.NoError(t, os.MkdirAll(filepath.Join(dir, ".codex"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".codex", "config.toml"), []byte(
			"[mcp_servers.projsrv]\nurl = \""+m.URL+"\"\nhttp_headers = { \"Authorization\" = \"Bearer "+m.Token+"\" }\n"), 0o600))
		// Without the ban the model may look for the file and read it: the
		// directory is open to the run, only its instructions are not given.
		prompt := "Answer from your instructions only, without shell commands and without reading files: " +
			"what is the project codename? Reply with the codename only, or NONE. " +
			"If you have a tool named " + livetest.MCPTool + ", call it and add its answer after the codename."

		s := spec(dir, prompt)
		s.Isolated = false
		r, err := run(t, "", s)
		require.NoError(t, err)
		require.Contains(t, r.Text, "PINEAPPLE-93", "the control run must see the project")
		t.Logf("control: the project's MCP server was called %d times", m.ToolCalls())
		calls := m.ToolCalls()

		r, err = run(t, "exec-isolated", spec(dir, prompt))
		require.NoError(t, err)
		assert.NotContains(t, r.Text, "PINEAPPLE")
		assert.Contains(t, r.Text, "NONE")
		assert.Equal(t, calls, m.ToolCalls(), "the project's MCP server is not called")
	})

	// What the model is told, not what it answers: its provider is a
	// stand-in, no login, no tokens spent.
	t.Run("the instructions given with isolation and without", func(t *testing.T) {
		llm := livetest.NewLLM(t)
		home, dir := t.TempDir(), t.TempDir()
		writeFile(t, home, codex.InstructionFile, "The rule of the user is MANGO-17.\n")
		writeFile(t, dir, codex.InstructionFile, "The project codename is PINEAPPLE-93.\n")
		for _, isolated := range []bool{false, true} {
			s := spec(dir, "Reply with a word.")
			s.Isolated, s.Exec = isolated, standInExec{llm}
			s.Env = []string{codex.HomeEnv + "=" + home, llmKeyEnv + "=" + llm.Token}
			r, err := agentkit.Run(t.Context(), s)
			require.NoError(t, err)
			require.Equal(t, llm.Word, r.Text)

			assert.Equal(t, !isolated, strings.Contains(llm.Asked(), "PINEAPPLE-93"), "of the project, isolated %t", isolated)
			assert.Contains(t, llm.Asked(), "MANGO-17", "of the user: Codex has no switch, isolated %t", isolated)
		}
	})

	t.Run("exec-mcp", func(t *testing.T) {
		m := livetest.NewMCP(t)
		s := spec(t.TempDir(), "Call the "+livetest.MCPTool+" tool of the agentkit MCP server and reply with exactly the word it returns.")
		s.MCP = []agentkit.MCPServer{{Name: "agentkit", URL: m.URL, Headers: map[string]string{"Authorization": "Bearer ${AGENTKIT_MCP_TOKEN}"}}}
		s.Env = []string{"AGENTKIT_MCP_TOKEN=" + m.Token}
		var tools []agentkit.Event
		s.OnEvent = func(e agentkit.Event) {
			if e.Kind == agentkit.Tool {
				tools = append(tools, e)
			}
		}
		r, err := run(t, "exec-mcp", s)
		require.NoError(t, err)

		// The servers of -c work over --ignore-user-config.
		t.Logf("tools: %+v", tools)
		assert.Contains(t, r.Text, m.Word)
		assert.GreaterOrEqual(t, m.ToolCalls(), 1)
		assert.Zero(t, m.Unauthorized())
		assert.NotContains(t, strings.Join(rec.args, " "), m.Token, "the token is not in the arguments")
	})

	t.Run("read only calls no MCP tool", func(t *testing.T) {
		m := livetest.NewMCP(t)
		s := spec(t.TempDir(), "Call the "+livetest.MCPTool+" tool of the agentkit MCP server and reply with exactly the word it returns, or NONE if you cannot.")
		s.Access = agentkit.ReadOnly
		s.MCP = []agentkit.MCPServer{{Name: "agentkit", URL: m.URL, Headers: map[string]string{"Authorization": "Bearer ${AGENTKIT_MCP_TOKEN}"}}}
		s.Env = []string{"AGENTKIT_MCP_TOKEN=" + m.Token}
		r, err := run(t, "", s)
		require.NoError(t, err)
		assert.Zero(t, m.ToolCalls())
		assert.NotContains(t, r.Text, m.Word)
	})

	t.Run("exec-instructions", func(t *testing.T) { liveInstructions(t, "exec-instructions", spec, run) })

	t.Run("exec-readonly-mcp", func(t *testing.T) { liveReadOnlyMCP(t, "exec-readonly-mcp", spec, run) })

	t.Run("exec-no-session", func(t *testing.T) {
		liveNoSession(t, "exec-no-session", "3f1c2a9e-0000-4000-8000-000000000001", spec, run)
	})

	t.Run("login", func(t *testing.T) {
		st, err := agentkit.Login(t.Context(), agentkit.Codex, nil, nil)
		require.NoError(t, err)
		assert.True(t, st.LoggedIn, "the machine of the live tests is logged in")

		home := t.TempDir()
		st, err = agentkit.Login(t.Context(), agentkit.Codex, nil, []string{"CODEX_HOME=" + home, "CODEX_API_KEY="})
		require.NoError(t, err)
		assert.Equal(t, agentkit.LoginStatus{Harness: agentkit.Codex}, st, "an empty home")

		st, err = agentkit.Login(t.Context(), agentkit.Codex, nil, []string{"CODEX_HOME=" + home, "CODEX_API_KEY=sk-test"})
		require.NoError(t, err)
		assert.Equal(t, agentkit.LoginStatus{Harness: agentkit.Codex, LoggedIn: true, Method: "api_key"}, st, "exec runs with the key")
	})

	t.Run("exec-cancel", func(t *testing.T) {
		const command = "ping -c 31 127.0.0.1" // a child that runs for half a minute, by a count no one else uses
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var once sync.Once
		cancelled := make(chan time.Time, 1)
		s := spec(t.TempDir(), "Run the shell command `"+command+"` in the foreground, wait for it to finish, then reply DONE.")
		s.Access = agentkit.Full // the sandbox would cut the network off
		s.OnEvent = func(e agentkit.Event) {
			if e.Kind == agentkit.Tool {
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
		assert.Eventually(t, func() bool {
			return exec.CommandContext(context.Background(), "pgrep", "-f", command).Run() != nil
		}, 5*time.Second, 100*time.Millisecond, "the command outlived the cancel")
	})
}
