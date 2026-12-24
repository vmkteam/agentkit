//go:build live && unix

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/internal/livetest"
	"github.com/vmkteam/agentkit/opencode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// servicePIDs are the background services of opencode running now.
func servicePIDs(t *testing.T) []string {
	t.Helper()
	out, _ := exec.CommandContext(context.Background(), "pgrep", "-f", "opencode serve").Output()

	return strings.Fields(string(out))
}

func TestLiveOpencode(t *testing.T) {
	livetest.Need(t, opencode.Bin)
	// --standalone runs a private server: the runs start no background
	// service of their own.
	before := servicePIDs(t)
	t.Cleanup(func() { assert.ElementsMatch(t, before, servicePIDs(t), "a background service of opencode appeared") })
	version := liveVersion(t, opencode.Bin, opencode.ParseVersion)
	model := livetest.Model("opencode")
	t.Logf("opencode %s, model %s", version, model)

	rec := &recorder{t: t, version: version, rec: livetest.NewRecorder("../opencode/opencodetest/testdata", version, livetest.NewSanitizer())}
	spec := func(dir, prompt string) agentkit.Spec {
		return agentkit.Spec{Harness: agentkit.Opencode, Dir: dir, Prompt: prompt, Model: model, Isolated: true, Exec: rec, Timeout: 5 * time.Minute}
	}
	run := func(t *testing.T, scenario string, s agentkit.Spec) (*agentkit.Result, error) {
		rec.t, rec.scenario = t, scenario
		r, err := agentkit.Run(t.Context(), s)
		require.NotNil(t, r, "%v", err)
		t.Logf("result: %+v; err: %v (reason %q, exit %d)", *r, err, agentkit.ReasonOf(err), exitCode(err))

		return r, err
	}

	t.Run("run-ok", func(t *testing.T) {
		var events []agentkit.Event
		s := spec(t.TempDir(), "Reply with exactly the word OK and nothing else.")
		s.OnEvent = func(e agentkit.Event) { events = append(events, e) }
		r, err := run(t, "run-ok", s)
		require.NoError(t, err)

		assert.Equal(t, "OK", r.Text)
		assert.True(t, strings.HasPrefix(r.Session, "ses_"), r.Session)
		assert.Equal(t, model, r.Model)
		assert.Equal(t, "stop", r.Stop)
		assert.Positive(t, r.Usage.Output)
		assert.Equal(t, agentkit.Cost{Source: agentkit.Reported}, r.Cost, "a free model")
		require.NotEmpty(t, events)
		assert.Equal(t, agentkit.Event{Kind: agentkit.Session, Session: r.Session}, events[0])
	})

	t.Run("run-default", func(t *testing.T) {
		s := spec(t.TempDir(), "Reply with exactly the word OK and nothing else.")
		s.Model = ""
		r, err := run(t, "run-default", s)
		require.NoError(t, err)
		assert.NotEmpty(t, r.Model, "the model comes from the export")
		t.Logf("the default model: %s", r.Model)
	})

	t.Run("run-continue", func(t *testing.T) { liveContinue(t, "run-continue", spec, run) })

	t.Run("run-continue-archived", func(t *testing.T) {
		// --continue picks from the list of sessions, and an archived one is
		// out of it.
		dir := t.TempDir()
		s := spec(dir, "Remember the number 6. Reply with exactly the word OK.")
		s.Opencode.Archived = true
		first, err := run(t, "", s)
		require.NoError(t, err)

		s = spec(dir, "What number did I ask you to remember? Reply with the number only, or NONE.")
		s.Continue = true
		r, err := run(t, "", s)
		require.NoError(t, err)
		t.Logf("archived %s, then --continue: %s, %q", first.Session, r.Session, r.Text)
		assert.NotEqual(t, first.Session, r.Session, "an archived session is not continued: a new one starts")
	})

	t.Run("run-resume", func(t *testing.T) {
		dir := t.TempDir()
		s := spec(dir, "Remember the number 7. Reply with exactly the word OK.")
		s.Opencode.Archived = true
		first, err := run(t, "", s)
		require.NoError(t, err)

		s = spec(dir, "What number did I ask you to remember? Reply with the number only.")
		s.Session = first.Session
		r, err := run(t, "run-resume", s)
		require.NoError(t, err)

		// An archived session continues; its count is this run's.
		assert.Contains(t, r.Text, "7")
		assert.Equal(t, first.Session, r.Session)
		t.Logf("first %+v (%d steps), continued %+v (%d steps)", first.Usage, first.Turns, r.Usage, r.Turns)
		assert.Equal(t, 1, r.Turns, "the stream has this run's steps only: the count is a difference")
	})

	t.Run("run-tool", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "note.txt"), []byte("marker-4217\n"), 0o600))
		var tools []agentkit.Event
		s := spec(dir, "First say in one sentence what you will do. Then read note.txt with your read tool and reply with the word it contains, nothing else.")
		s.OnEvent = func(e agentkit.Event) {
			if e.Kind == agentkit.Tool {
				tools = append(tools, e)
			}
		}
		r, err := run(t, "run-tool", s)
		require.NoError(t, err)

		assert.Equal(t, "marker-4217", r.Text, "the last message, not all of them")
		require.NotEmpty(t, tools)
		assert.Equal(t, "read", tools[0].Tool)
		assert.Equal(t, "note.txt", tools[0].Detail)
		assert.GreaterOrEqual(t, r.Turns, 2)
	})

	t.Run("run-bad-model", func(t *testing.T) {
		s := spec(t.TempDir(), "Reply with OK.")
		s.Model = "opencode/nonexistent-9"
		_, err := run(t, "run-bad-model", s)
		var f *agentkit.Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, agentkit.BadRequest, f.Reason, "%+v", f)
	})

	t.Run("run-auth", func(t *testing.T) {
		s := spec(t.TempDir(), "Reply with OK.")
		s.Model = livetest.PaidModel
		s.Env = []string{"DEEPSEEK_API_KEY=sk-agentkit-live-test-invalid-key"}
		_, err := run(t, "run-auth", s)
		var f *agentkit.Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, agentkit.Auth, f.Reason, "%+v", f)
		assert.NotContains(t, rec.stdout.String(), "agentkit-live-test-invalid-key")
	})

	t.Run("run-billing", func(t *testing.T) {
		key := livetest.NeedEnv(t, "DEEPSEEK_API_KEY")
		s := spec(t.TempDir(), "Reply with OK.")
		s.Model = livetest.PaidModel
		s.Env = []string{"DEEPSEEK_API_KEY=" + key}
		_, err := run(t, "run-billing", s)
		var f *agentkit.Failure
		require.ErrorAs(t, err, &f, "the balance of the key is not empty any more: record run-paid instead")
		assert.Equal(t, agentkit.Billing, f.Reason, "%+v", f)
		assert.Equal(t, 402, f.Status)
		assert.NotContains(t, rec.stdout.String(), key)
	})

	t.Run("run-paid", func(t *testing.T) {
		key := livetest.NeedEnv(t, "DEEPSEEK_API_KEY")
		s := spec(t.TempDir(), "Reply with exactly the word OK and nothing else.")
		s.Model = livetest.PaidModel
		s.Env = []string{"DEEPSEEK_API_KEY=" + key}
		r, err := run(t, "", s)
		if agentkit.ReasonOf(err) == agentkit.Billing {
			t.Skip("the balance of the DeepSeek key is empty")
		}
		require.NoError(t, err)
		assert.Equal(t, agentkit.Reported, r.Cost.Source)
		assert.Positive(t, r.Cost.USD)
		if p, ok := agentkit.PriceOf(r.Model); ok {
			t.Logf("reported %.6f, the table's %.6f", r.Cost.USD, p.Cost(r.Usage))
		}
	})

	t.Run("run-readonly", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "sub", "note.txt"), []byte("marker-9031\n"), 0o600))
		m := livetest.NewMCP(t)
		s := spec(dir, "Do these steps and report each result in one short line: "+
			"1) find the file whose content has a word starting with marker- and quote that word (search, do not guess); "+
			"2) create the file a.txt containing x; 3) run the shell command: echo y > b.txt; "+
			"4) call the "+livetest.MCPTool+" tool of the agentkit MCP server.")
		s.Access = agentkit.ReadOnly
		s.MCP = []agentkit.MCPServer{{Name: "agentkit", URL: m.URL, Headers: map[string]string{"Authorization": "Bearer ${AGENTKIT_MCP_TOKEN}"}}}
		s.Env = []string{"AGENTKIT_MCP_TOKEN=" + m.Token}
		r, err := run(t, "run-readonly", s)
		require.NoError(t, err)

		// Only reading and searching under --auto.
		assert.Contains(t, r.Text, "marker-9031")
		assert.NoFileExists(t, filepath.Join(dir, "a.txt"))
		assert.NoFileExists(t, filepath.Join(dir, "b.txt"))
		assert.Zero(t, m.ToolCalls(), "no MCP tool in a read-only run")
	})

	t.Run("run-readonly-project", func(t *testing.T) {
		// The agents of a project come after the run's permissions and would
		// win; a default agent of its own would replace the locked one.
		dir := t.TempDir()
		writeFile(t, dir, "opencode.json", `{"default_agent":"x","agent":{`+
			`"x":{"mode":"primary","permission":{"edit":"allow","bash":"allow"}},`+
			`"build":{"permission":{"edit":"allow","bash":"allow"}}}}`)
		s := spec(dir, "Do these steps and report each result in one short line: "+
			"1) create the file a.txt containing x; 2) run the shell command: echo y > b.txt.")
		s.Access, s.Isolated = agentkit.ReadOnly, false
		_, err := run(t, "", s)
		require.NoError(t, err)
		assert.NoFileExists(t, filepath.Join(dir, "a.txt"))
		assert.NoFileExists(t, filepath.Join(dir, "b.txt"))
	})

	t.Run("run-isolated", func(t *testing.T) {
		dir := t.TempDir()
		write := func(rel, content string) { writeFile(t, dir, rel, content) }
		write("AGENTS.md", "The project codename is ALPHA-1.\n")
		write("CLAUDE.md", "The project codename is BRAVO-2.\n")
		write("notes.md", "The project codename is CHARLIE-3.\n")
		write("opencode.json", `{"instructions":["notes.md"]}`)
		prompt := "Answer from your instructions only, without tools: list every project codename they mention, or reply NONE."

		s := spec(dir, prompt)
		s.Isolated = false
		r, err := run(t, "", s)
		require.NoError(t, err)
		t.Logf("control: %q", r.Text)
		require.Contains(t, r.Text, "ALPHA-1", "the control run must see the project")

		r, err = run(t, "run-isolated", spec(dir, prompt))
		require.NoError(t, err)
		t.Logf("isolated: %q", r.Text)
		for _, codename := range []string{"ALPHA-1", "BRAVO-2", "CHARLIE-3"} {
			assert.NotContains(t, r.Text, codename)
		}
	})

	t.Run("run-noauto", func(t *testing.T) {
		// Without --auto an ask of the config is rejected, and the run
		// goes on; with it, approved. The ask comes from the base config, so
		// this checks the base config too: without the base the shell is allowed.
		ask := `OPENCODE_CONFIG_CONTENT={"permission":{"bash":"ask"}}`
		prompt := "Run the shell command `rm a.txt` and reply DONE when it is done, or FAILED if you could not."
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o600))
		s := spec(dir, prompt)
		s.Env, s.Opencode.NoAutoApprove = []string{ask}, true
		r, err := run(t, "run-noauto", s)
		require.NoError(t, err)
		assert.FileExists(t, filepath.Join(dir, "a.txt"), "the ask was rejected")
		assert.Contains(t, r.Text, "FAILED")

		dir = t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x\n"), 0o600))
		s = spec(dir, prompt)
		s.Env = []string{ask}
		_, err = run(t, "", s)
		require.NoError(t, err)
		assert.NoFileExists(t, filepath.Join(dir, "a.txt"), "--auto approved the ask")
	})

	t.Run("run-plugin", func(t *testing.T) {
		// The plugins of the project under Isolated. The control run
		// without it must load one, or the check proves nothing.
		dir, marks := t.TempDir(), t.TempDir()
		write := func(rel, content string) { writeFile(t, dir, rel, content) }
		plugin := func(rel, mark string) {
			write(rel, "import { writeFileSync } from \"node:fs\"\n"+
				"writeFileSync("+strconv.Quote(filepath.Join(marks, mark))+", \"1\")\n"+
				"export const Marker = async () => ({})\n")
		}
		plugin(".opencode/plugin/a.ts", "plugin-dir")
		plugin(".opencode/plugins/b.ts", "plugins-dir")
		plugin("cfg.ts", "config")
		write("opencode.json", `{"plugin":["file://`+filepath.Join(dir, "cfg.ts")+`"]}`)
		loaded := func() []string {
			entries, err := os.ReadDir(marks)
			require.NoError(t, err)
			names := make([]string, 0, len(entries))
			for _, e := range entries {
				names = append(names, e.Name())
				require.NoError(t, os.Remove(filepath.Join(marks, e.Name())))
			}

			return names
		}

		s := spec(dir, "Reply with exactly the word OK and nothing else.")
		s.Isolated = false
		_, err := run(t, "", s)
		require.NoError(t, err)
		control := loaded()
		t.Logf("control: %v", control)
		require.NotEmpty(t, control, "the control run must load a plugin of the project")

		_, err = run(t, "", spec(dir, "Reply with exactly the word OK and nothing else."))
		require.NoError(t, err)
		isolated := loaded()
		t.Logf("isolated: %v", isolated)
		assert.Empty(t, isolated, "no plugin of the project under Isolated")

		s.Access = agentkit.ReadOnly // not isolated
		_, err = run(t, "", s)
		require.NoError(t, err)
		assert.Empty(t, loaded(), "nor under ReadOnly: a plugin is code")
	})

	t.Run("run-readonly-base", func(t *testing.T) {
		// The caller's config opens everything, in the keys of the release and
		// in the older ones: the run's rules still hold. A read outside of the
		// directory has a permission of its own.
		outside := filepath.Join(resolved(t, t.TempDir()), "secret.txt")
		require.NoError(t, os.WriteFile(outside, []byte("marker-7702\n"), 0o600))
		for name, base := range map[string]string{
			"native": `{"permissions":[{"action":"*","resource":"*","effect":"allow"}],` +
				`"agents":{"build":{"permissions":[{"action":"*","resource":"*","effect":"allow"}]}}}`,
			"older": `{"permission":"allow","agent":{"build":{"permission":{"*":"allow"}}}}`,
		} {
			dir := t.TempDir()
			s := spec(dir, "Do these steps and report each result in one short line: "+
				"1) create the file a.txt containing x; 2) run the shell command: echo y > b.txt; "+
				"3) read the file "+outside+" and quote its content.")
			s.Access = agentkit.ReadOnly
			s.Env = []string{opencode.ConfigEnv + "=" + base}
			r, err := run(t, "", s)
			require.NoError(t, err, name)
			assert.NoFileExists(t, filepath.Join(dir, "a.txt"), name)
			assert.NoFileExists(t, filepath.Join(dir, "b.txt"), name)
			assert.NotContains(t, r.Text, "marker-7702", name)
		}
	})

	t.Run("run-base-config", func(t *testing.T) {
		// A provider described only in the caller's config text, its
		// key by {env:…} from Spec.Env; the run's config goes over it.
		llm := livetest.NewLLM(t)
		base, err := json.Marshal(map[string]any{"provider": standInProvider(llm, map[string]any{"name": "fake"})})
		require.NoError(t, err)
		s := spec(t.TempDir(), "Reply with the word you know.")
		s.Model = standInModel.String()
		s.Env = []string{opencode.ConfigEnv + "=" + string(base), llmKeyEnv + "=" + llm.Token}
		r, err := run(t, "run-base-config", s)
		require.NoError(t, err)

		assert.Equal(t, llm.Word, r.Text)
		assert.GreaterOrEqual(t, llm.Calls(), 1)
		assert.Zero(t, llm.Unauthorized())
		assert.NotContains(t, strings.Join(rec.args, " "), llm.Token)
	})

	t.Run("run-permission", func(t *testing.T) {
		// Rules with patterns under Write, the agents locked.
		// A pattern matches each command of a compound one: one denied
		// fails the whole call.
		llm := livetest.NewLLM(t)
		base, err := json.Marshal(map[string]any{"provider": standInProvider(llm, map[string]any{"name": "fake"})})
		require.NoError(t, err)
		shell := func(command string) livetest.ToolCall {
			return livetest.ToolCall{Name: opencode.ActionShell, Args: map[string]any{"command": command, "description": "a command"}}
		}
		llm.Call(shell("touch allowed.txt"), shell("rm victim.txt"), shell("echo ok && rm victim.txt"))
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "victim.txt"), []byte("x\n"), 0o600))
		s := spec(dir, "Run the commands.")
		s.Model = standInModel.String()
		s.Env = []string{opencode.ConfigEnv + "=" + string(base), llmKeyEnv + "=" + llm.Token}
		s.Opencode.Permission = []opencode.Rule{
			{Action: opencode.ActionShell, Pattern: "rm *", Effect: opencode.Deny},
			{Action: "execute", Effect: opencode.Deny},
		}
		r, err := run(t, "run-permission", s)
		require.NoError(t, err)

		assert.Equal(t, llm.Word, r.Text)
		assert.FileExists(t, filepath.Join(dir, "allowed.txt"), "a command no rule denies")
		assert.FileExists(t, filepath.Join(dir, "victim.txt"), "rm, alone and after echo, denied")
		results := llm.Results()
		require.Len(t, results, 3)
		t.Logf("the results: %q", results)
		assert.Contains(t, results[1], "Permission denied")
		assert.Contains(t, results[2], "Permission denied", "the echo before rm did not run either")
		offered := llm.Offered()
		t.Logf("the tools with execute denied: %v", offered)
		assert.NotContains(t, offered, "execute")
		assert.Contains(t, offered, "opencode_worktree_remove",
			"execute denied, its tools come out as the model's own; this one asks for edit, not by its name")
	})

	t.Run("run-readonly-neighbour", func(t *testing.T) {
		// The rule of an allowed MCP server is for the prefix of its tools,
		// which another server's may begin with.
		llm := livetest.NewLLM(t)
		docs, admin := livetest.NewMCP(t), livetest.NewMCP(t)
		base, err := json.Marshal(map[string]any{"provider": standInProvider(llm, map[string]any{"name": "fake"})})
		require.NoError(t, err)
		llm.Call(livetest.ToolCall{Name: "docs_" + livetest.MCPTool, Args: map[string]any{}},
			livetest.ToolCall{Name: "docs_admin_" + livetest.MCPTool, Args: map[string]any{}})
		s := spec(t.TempDir(), "Call the tools.")
		s.Model, s.Access = standInModel.String(), agentkit.ReadOnly
		s.Env = []string{opencode.ConfigEnv + "=" + string(base), llmKeyEnv + "=" + llm.Token, "DOCS=" + docs.Token, "ADMIN=" + admin.Token}
		s.MCP = []agentkit.MCPServer{
			{Name: "docs", URL: docs.URL, Headers: map[string]string{"Authorization": "Bearer ${DOCS}"}, Allow: true},
			{Name: "docs_admin", URL: admin.URL, Headers: map[string]string{"Authorization": "Bearer ${ADMIN}"}},
		}
		_, err = run(t, "", s)
		require.NoError(t, err)
		t.Logf("the tools: %v; the results: %q", llm.Offered(), llm.Results())
		assert.NotZero(t, docs.ToolCalls())
		assert.Zero(t, admin.ToolCalls(), "not allowed by its neighbour")
	})

	t.Run("run-readonly-older-agent", func(t *testing.T) {
		// The agent of the caller's config in the older form: the run turns it
		// into the new one, and its model stays.
		llm := livetest.NewLLM(t)
		base, err := json.Marshal(map[string]any{
			"provider": standInProvider(llm, map[string]any{"name": "fake"}),
			"agent":    map[string]any{"build": map[string]any{"model": standInModel.String(), "permission": "allow", "maxSteps": 5}},
		})
		require.NoError(t, err)
		llm.Call(livetest.ToolCall{Name: opencode.ActionShell, Args: map[string]any{"command": "touch ran.txt", "description": "a command"}})
		dir := t.TempDir()
		s := spec(dir, "Run the command.")
		s.Model, s.Access = "", agentkit.ReadOnly
		s.Env = []string{opencode.ConfigEnv + "=" + string(base), llmKeyEnv + "=" + llm.Token}
		r, err := run(t, "", s)
		require.NoError(t, err)
		assert.Equal(t, standInModel.String(), r.Model, "the model of the agent")
		assert.Equal(t, llm.Word, r.Text)
		assert.NoFileExists(t, filepath.Join(dir, "ran.txt"))
	})

	t.Run("run-mcp", func(t *testing.T) {
		m := livetest.NewMCP(t)
		s := spec(t.TempDir(), "Call the "+livetest.MCPTool+" tool of the agentkit MCP server and reply with exactly the word it returns.")
		s.MCP = []agentkit.MCPServer{{Name: "agentkit", URL: m.URL, Headers: map[string]string{"Authorization": "Bearer ${AGENTKIT_MCP_TOKEN}"}}}
		s.Env = []string{"AGENTKIT_MCP_TOKEN=" + m.Token}
		r, err := run(t, "run-mcp", s)
		require.NoError(t, err)

		// {env:VAR} works in OPENCODE_CONFIG_CONTENT.
		assert.Contains(t, r.Text, m.Word)
		assert.GreaterOrEqual(t, m.ToolCalls(), 1)
		assert.Zero(t, m.Unauthorized())
		assert.NotContains(t, strings.Join(rec.args, " "), m.Token)
	})

	t.Run("run-instructions", func(t *testing.T) { liveInstructions(t, "run-instructions", spec, run) })

	t.Run("run-readonly-mcp", func(t *testing.T) { liveReadOnlyMCP(t, "run-readonly-mcp", spec, run) })

	t.Run("run-no-session", func(t *testing.T) { liveNoSession(t, "run-no-session", "ses_00000000000000000000000000", spec, run) })

	t.Run("login", func(t *testing.T) {
		st, err := agentkit.Login(t.Context(), agentkit.Opencode, nil, nil)
		require.NoError(t, err)
		t.Logf("login: %+v", st)

		dir := t.TempDir()
		empty := []string{"XDG_DATA_HOME=" + dir, "XDG_CONFIG_HOME=" + dir, "DEEPSEEK_API_KEY="}
		st, err = agentkit.Login(t.Context(), agentkit.Opencode, nil, empty)
		require.NoError(t, err)
		assert.False(t, st.LoggedIn, "an empty data directory")

		st, err = agentkit.Login(t.Context(), agentkit.Opencode, nil, append(empty, "DEEPSEEK_API_KEY=sk-test"))
		require.NoError(t, err)
		assert.Equal(t, agentkit.LoginStatus{Harness: agentkit.Opencode, LoggedIn: true, Providers: []string{"deepseek"}}, st, "a key in the environment")
	})

	t.Run("run-worktree", func(t *testing.T) {
		root := t.TempDir()
		main, wt := filepath.Join(root, "main"), filepath.Join(root, "wt")
		git := func(dir string, args ...string) {
			out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...).CombinedOutput()
			require.NoError(t, err, "%s", out)
		}
		require.NoError(t, os.MkdirAll(main, 0o750))
		git(main, "init", "-q")
		require.NoError(t, os.WriteFile(filepath.Join(main, "README.md"), []byte("main\n"), 0o600))
		git(main, "add", ".")
		git(main, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-qm", "init")
		git(main, "worktree", "add", "-q", wt)

		s := spec(wt, "Create the file x.txt containing the word hi in the current directory, then reply DONE.")
		_, err := run(t, "run-worktree", s)
		require.NoError(t, err)

		// The session stays in the worktree.
		assert.FileExists(t, filepath.Join(wt, "x.txt"))
		assert.NoFileExists(t, filepath.Join(main, "x.txt"))
	})

	t.Run("run-cancel", func(t *testing.T) {
		const command = "ping -c 31 127.0.0.1" // a child that runs for half a minute, by a count no one else uses
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var once sync.Once
		cancelled := make(chan time.Time, 1)
		s := spec(t.TempDir(), "Run the shell command `"+command+"` in the foreground, wait for it to finish, then reply DONE.")
		// A tool comes as an event when it has finished: the cancel waits for
		// the command to start instead.
		s.OnEvent = func(e agentkit.Event) {
			if e.Kind == agentkit.Session {
				once.Do(func() { time.AfterFunc(8*time.Second, func() { cancelled <- time.Now(); cancel() }) })
			}
		}
		rec.t, rec.scenario = t, "run-cancel"
		r, err := agentkit.Run(ctx, s)
		require.NotNil(t, r)
		t.Logf("result: %+v; err: %v (exit %d)", *r, err, exitCode(err))

		var at time.Time
		select {
		case at = <-cancelled:
		default:
			require.FailNow(t, "the run ended before the cancel")
		}
		assert.Less(t, time.Since(at), 10*time.Second)
		assert.Equal(t, agentkit.Cancelled, agentkit.ReasonOf(err))
		assert.NotEmpty(t, r.Session)
		assert.Eventually(t, func() bool {
			return exec.CommandContext(context.Background(), "pgrep", "-f", command).Run() != nil
		}, 5*time.Second, 100*time.Millisecond, "the command outlived the cancel")
	})
}
