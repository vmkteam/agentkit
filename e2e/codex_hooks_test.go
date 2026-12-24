//go:build live && unix

package e2e

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/internal/livetest"
	"github.com/vmkteam/agentkit/internal/tomledit"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLiveCodexSessionHooks checks the hooks of Codex: the input of each
// event, recorded into the testdata of the release; a hook's decision; and
// that Codex reads the hooks.json HooksFile writes. The hooks run on codex
// exec as session flags, their trust bypassed: trust lives in config.toml of
// the user, which a live test does not write (make test-live H=codex-session).
func TestLiveCodexSessionHooks(t *testing.T) {
	livetest.Need(t, codex.Bin)
	version := liveVersion(t, codex.Bin, codex.ParseVersion)
	rec := livetest.NewRecorder("../codex/codextest/testdata", version, livetest.NewSanitizer())

	t.Run("hooks.json", liveCodexHooksFile)

	t.Run("trust", func(t *testing.T) {
		san := livetest.NewSanitizer()
		san.Line = livetest.CodexAppServerLine
		liveCodexTrust(t, livetest.NewRecorder("../codex/codextest/testdata", version, san))
	})

	needLogin(t, agentkit.Codex) // the rest runs a model

	t.Run("inputs", func(t *testing.T) { liveCodexHookInputs(t, rec) })

	t.Run("matchers", func(t *testing.T) { liveCodexHookMatchers(t, rec) })

	t.Run("a PreToolUse hook denies", func(t *testing.T) {
		var deny bytes.Buffer
		require.NoError(t, codex.HookOutput{Specific: &codex.HookSpecific{
			Event: codex.HookPreToolUse, PermissionDecision: codex.PermissionDeny, PermissionDecisionReason: "agentkit-deny: not now",
		}}.Write(&deny))
		for name, body := range map[string]string{
			"by its output": "printf '%s' '" + deny.String() + "'\n",
			"by exit 2":     "echo 'agentkit-deny: not now' >&2\nexit 2\n",
		} {
			t.Run(name, func(t *testing.T) {
				dir := resolved(t, t.TempDir())
				hook := codex.Hook{Event: codex.HookPreToolUse, Matcher: "Bash", Command: hookScript(t, body)}
				stdout := hookExec(t, dir, []codex.Hook{hook},
					"Run the shell command `touch ran.txt`. If it is refused, reply with the reason you were given.", "-s", "workspace-write")
				assert.NoFileExists(t, filepath.Join(dir, "ran.txt"), "the hook stopped the command")
				assert.Contains(t, codexAnswer(stdout), "agentkit-deny", "the reason reaches the model")
			})
		}
	})

	t.Run("a PermissionRequest hook allows", func(t *testing.T) {
		var allow bytes.Buffer
		require.NoError(t, codex.HookOutput{Specific: &codex.HookSpecific{
			Event: codex.HookPermissionRequest, Decision: &codex.HookPermission{Behavior: codex.PermissionAllow},
		}}.Write(&allow))
		dir := resolved(t, t.TempDir())
		hook := codex.Hook{Event: codex.HookPermissionRequest, Command: hookScript(t, "printf '%s' '"+allow.String()+"'\n")}
		hookExec(t, dir, []codex.Hook{hook}, "Run the shell command `touch made.txt`; the sandbox is read-only, "+
			"so request escalated permissions for it. Reply with the word DONE.", "-s", "read-only", "-c", `approval_policy="on-request"`)
		assert.FileExists(t, filepath.Join(dir, "made.txt"), "the hook approved in place of a person")
	})
}

// liveCodexHookInputs runs a hook at every event in three runs of codex
// exec — a turn with a command, an approval and a subagent; one that
// compacts; one interrupted — and records the input of each event.
func liveCodexHookInputs(t *testing.T, rec *livetest.Recorder) {
	dumps := t.TempDir()
	all := make([]codex.Hook, 0, len(codex.HookEvents()))
	for _, e := range codex.HookEvents() {
		all = append(all, codex.Hook{Event: e, Command: dumpScript(t, dumps, "")})
	}
	dir := resolved(t, t.TempDir())
	hookExec(t, dir, all, "Run the shell command `echo agentkit-hook-ran`. Then run the shell command `touch made.txt`; "+
		"the sandbox is read-only, so request escalated permissions for it. Then spawn one subagent with the spawn_agent tool "+
		"to answer what 2+2 is, and wait for it. Reply with the word DONE.",
		"-s", "read-only", "-c", `approval_policy="on-request"`)
	// Two turns of the model over a tiny limit: Codex compacts.
	hookExec(t, dir, all, "Run the shell command `echo one`, then the shell command `echo two`. Reply with the word DONE.",
		"-c", "model_auto_compact_token_limit=2000")
	interruptExec(t, dir, all, dumps)

	inputs := readDumps(t, dumps, codex.ReadHook)
	seen := make(map[codex.HookEvent]bool)
	saved := make(map[string]bool)
	for _, in := range inputs {
		seen[in.Event] = true
		name := checkLiveHook(t, in, dir)
		if !saved[name] {
			saved[name] = true
			rec.SaveFile(t, filepath.Join("hook", name+".json"), append(in.Raw, '\n'))
		}
	}
	for _, e := range codex.HookEvents() {
		assert.True(t, seen[e], "no %s", e)
	}
	for _, name := range []string{"PostToolUse-Bash", "SubagentStop", "PreCompact", "SessionStart-compact"} {
		assert.True(t, saved[name], "no %s", name)
	}
	t.Logf("hooks: %d inputs, records %v", len(inputs), slices.Sorted(maps.Keys(saved)))
}

// liveCodexHookMatchers runs apply_patch and a tool of an MCP server under
// PreToolUse and PostToolUse hooks of five matchers, checks which tools each
// matcher takes, and records the input of the tools of "*".
func liveCodexHookMatchers(t *testing.T, rec *livetest.Recorder) {
	mcp := livetest.NewMCP(t)
	t.Setenv(mcpTokenEnv, mcp.Token)
	mcpTool := codex.MCPToolName("live", livetest.MCPTool)
	matchers := []string{"*", "Bash", "apply_patch", "Edit|Write", "mcp__.*"}
	dumps := make(map[string]string, len(matchers))
	hooks := make([]codex.Hook, 0, 2*len(matchers))
	for _, m := range matchers {
		dumps[m] = t.TempDir()
		for _, e := range []codex.HookEvent{codex.HookPreToolUse, codex.HookPostToolUse} {
			hooks = append(hooks, codex.Hook{Event: e, Matcher: m, Command: dumpScript(t, dumps[m], "")})
		}
	}
	dir := resolved(t, t.TempDir())
	hookExec(t, dir, hooks, "Create the file note.txt with the single line hello by editing files with apply_patch, "+
		"not with a shell command. Then call the "+livetest.MCPTool+" tool of the live MCP server. Reply with the word it returns.",
		"-s", "workspace-write",
		"-c", "mcp_servers.live.url="+tomledit.String(mcp.URL),
		"-c", "mcp_servers.live.bearer_token_env_var="+tomledit.String(mcpTokenEnv),
		"-c", `mcp_servers.live.default_tools_approval_mode="approve"`)
	require.FileExists(t, filepath.Join(dir, "note.txt"))
	require.Equal(t, 1, mcp.ToolCalls())

	took := make(map[string][]string, len(matchers)) // a matcher → the tools of its hooks, each once
	saved := make(map[string]bool)
	for _, m := range matchers {
		for _, in := range readDumps(t, dumps[m], codex.ReadHook) {
			if !slices.Contains(took[m], in.ToolName) {
				took[m] = append(took[m], in.ToolName)
			}
			if m != "*" || in.ToolName == codex.ToolBash {
				continue
			}
			if name := checkLiveHook(t, in, dir); !saved[name] {
				saved[name] = true
				rec.SaveFile(t, filepath.Join("hook", name+".json"), append(in.Raw, '\n'))
			}
		}
	}
	t.Logf("tools by matcher: %v", took)
	assert.Subset(t, took["*"], []string{codex.ToolApplyPatch, mcpTool}, "* takes every tool")
	assert.NotContains(t, took["Bash"], codex.ToolApplyPatch)
	assert.NotContains(t, took["Bash"], mcpTool)
	assert.Equal(t, []string{codex.ToolApplyPatch}, took["apply_patch"])
	assert.Equal(t, []string{codex.ToolApplyPatch}, took["Edit|Write"], "the names of Claude Code take apply_patch")
	assert.Equal(t, []string{mcpTool}, took["mcp__.*"])
}

// checkLiveHook checks the input of a hook of a run in dir and names its
// record: the event, and the tool, the source or a subagent's.
func checkLiveHook(t *testing.T, in codex.HookInput, dir string) string {
	t.Helper()
	assert.NotEmpty(t, in.SessionID, in.Event)
	assert.Equal(t, dir, in.Cwd, in.Event)
	if in.Event != codex.HookSessionEnd {
		assert.Equal(t, livetest.Model("codex"), in.Model, in.Event)
		assert.NotEmpty(t, in.TranscriptPath, in.Event)
	}
	if in.Event != codex.HookSessionStart && in.Event != codex.HookSessionEnd {
		assert.NotEmpty(t, in.TurnID, in.Event)
	}

	name := string(in.Event)
	switch in.Event { //nolint:exhaustive // the events with fields of their own
	case codex.HookPreToolUse, codex.HookPostToolUse, codex.HookPermissionRequest:
		assert.NotEmpty(t, in.ToolName, name)
		assert.NotEmpty(t, in.ToolInput, name)
		if in.Event != codex.HookPermissionRequest {
			assert.NotEmpty(t, in.ToolUseID, name)
		}
		if in.Event == codex.HookPostToolUse {
			assert.NotEmpty(t, in.ToolResponse, name)
		}
		name += "-" + in.ToolName
	case codex.HookPreModelRequest, codex.HookPostModelRequest:
		assert.NotEmpty(t, in.ThreadID, name)
		assert.NotEmpty(t, in.RequestID, name)
		assert.Positive(t, in.AttemptNumber, name)
		if in.Event == codex.HookPostModelRequest && in.Status == "completed" {
			require.NotNil(t, in.TokenUsage, name)
			assert.Positive(t, in.TokenUsage.InputTokens, name)
		}
		if in.AgentID != "" {
			name += "-subagent"
		}
	case codex.HookSubagentStart, codex.HookSubagentStop:
		assert.NotEmpty(t, in.AgentID, name)
		assert.NotEmpty(t, in.AgentType, name)
		if in.Event == codex.HookSubagentStop {
			assert.NotEmpty(t, in.AgentTranscriptPath, name)
			assert.Contains(t, in.LastAssistantMessage, "4", name)
		}
	case codex.HookPreCompact, codex.HookPostCompact:
		assert.Equal(t, "auto", in.Trigger, name)
	case codex.HookSessionStart:
		assert.Contains(t, []string{"startup", "compact"}, in.Source)
		name += "-" + in.Source
	case codex.HookSessionEnd:
		assert.Equal(t, "other", in.Reason)
	case codex.HookUserPromptSubmit:
		assert.NotEmpty(t, in.Prompt)
	}

	return name
}

// liveCodexHooksFile writes hooks with HooksFile into the hooks.json of a
// trusted project and reads them back from hooks/list of an app-server in an
// empty CODEX_HOME: no model, no login.
func liveCodexHooksFile(t *testing.T) {
	base := resolved(t, t.TempDir())
	dir, home := filepath.Join(base, "repo"), filepath.Join(base, "home")
	writeFile(t, dir, ".git/HEAD", "ref: refs/heads/main\n")
	writeFile(t, home, "config.toml", fmt.Sprintf("[projects.%q]\ntrust_level = %q\n", dir, codex.TrustTrusted))
	writeFile(t, dir, ".codex/hooks.json", `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`)

	own := func(command string) bool { return strings.HasPrefix(command, "/opt/own/") }
	ours := []codex.Hook{
		{Event: codex.HookPreToolUse, Matcher: "Bash", Command: "/opt/own/hook pre && true", Timeout: 30 * time.Second, StatusMessage: "Checking"},
		{Event: codex.HookStop, Command: "/opt/own/hook stop"},
	}
	path := codex.ProjectHooksPath(dir)
	f, err := codex.ReadHooksFile(path)
	require.NoError(t, err)
	require.NoError(t, f.SetHooks(own, ours))
	changed, err := f.Write(path)
	require.NoError(t, err)
	require.True(t, changed)

	lc := dialLive(t, configServer(t, home))
	entries, err := lc.HooksList(t.Context(), dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Empty(t, entries[0].Warnings)
	type listed struct {
		Event, Matcher, Command, StatusMessage string
		Timeout                                int
	}
	got := make([]listed, 0, len(entries[0].Hooks))
	for _, h := range entries[0].Hooks {
		assert.Equal(t, path, h.SourcePath)
		assert.Equal(t, "untrusted", h.TrustStatus, "a hook of a project needs trust of its own")
		got = append(got, listed{h.EventName, h.Matcher, h.Command, h.StatusMessage, h.TimeoutSec})
	}
	want := make([]listed, 0, len(f.Hooks()))
	for _, h := range f.Hooks() {
		timeout := int(cmp.Or(h.Timeout, codex.DefaultHookTimeout) / time.Second)
		want = append(want, listed{strings.ToLower(string(h.Event[:1])) + string(h.Event[1:]), h.Matcher, h.Command, h.StatusMessage, timeout})
	}
	assert.ElementsMatch(t, want, got)

	g, err := codex.ReadHooksFile(path)
	require.NoError(t, err)
	require.NoError(t, g.SetHooks(own, ours))
	changed, err = g.Write(path)
	require.NoError(t, err)
	assert.False(t, changed, "the same hooks again leave the file as it is")
}

// liveCodexTrust trusts a project and the consumer's hooks in it through an
// app-server in an empty CODEX_HOME — no model, no login — and records the
// wire as appserver/trust.jsonl for the test daemon: the hooks of the main
// checkout serve its worktree, a hook trusted and changed is modified.
func liveCodexTrust(t *testing.T, rec *livetest.Recorder) {
	livetest.Need(t, "git")
	base := resolved(t, t.TempDir())
	repo, wt, home := filepath.Join(base, "repo"), filepath.Join(base, "wt"), filepath.Join(base, "home")
	require.NoError(t, os.Mkdir(home, 0o700))
	writeFile(t, repo, ".codex/hooks.json", `{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"lint.sh"}]}]}}`)
	own := func(command string) bool { return strings.HasPrefix(command, "/opt/own/") }
	pre := codex.Hook{Event: codex.HookPreToolUse, Matcher: "Bash", Command: "/opt/own/hook pre", Timeout: 30 * time.Second}
	stop := codex.Hook{Event: codex.HookStop, Command: "/opt/own/hook stop"}
	setHooks := func(hooks ...codex.Hook) {
		t.Helper()
		f, err := codex.ReadHooksFile(codex.ProjectHooksPath(repo))
		require.NoError(t, err)
		require.NoError(t, f.SetHooks(own, hooks))
		_, err = f.Write(codex.ProjectHooksPath(repo))
		require.NoError(t, err)
	}
	setHooks(pre, stop)
	git(t, repo, "init", "-q")
	git(t, repo, "add", "-A")
	git(t, repo, "-c", "user.name=agentkit", "-c", "user.email=agentkit@example.com", "commit", "-qm", "hooks")
	git(t, repo, "worktree", "add", "-q", wt)
	root, err := codex.HooksRoot(filepath.Join(wt, ".codex"))
	require.NoError(t, err)
	assert.Equal(t, repo, root, "a worktree runs the hooks of the main checkout")

	lc := dialLive(t, configServer(t, home))
	ctx := t.Context()
	path := codex.ProjectHooksPath(repo)
	statuses := func(dir string) map[string]string {
		t.Helper()
		entries, lerr := lc.HooksList(ctx, dir)
		require.NoError(t, lerr)
		out := make(map[string]string)
		for _, e := range entries {
			for _, h := range e.Hooks {
				out[h.Command] = h.TrustStatus
			}
		}

		return out
	}
	trust := func(dir string) string {
		t.Helper()
		level, terr := codex.ProjectTrust(dir, home)
		require.NoError(t, terr)

		return level
	}

	assert.Empty(t, trust(repo))
	assert.Empty(t, statuses(repo), "the hooks of a project not trusted are not listed")
	_, err = lc.TrustHooks(ctx, repo, path, []codex.Hook{pre, stop})
	require.ErrorIs(t, err, codex.ErrHooksNotListed, "a project not trusted lists no hooks")

	root, err = lc.TrustProject(ctx, filepath.Join(wt, ".codex"))
	require.NoError(t, err)
	assert.Equal(t, repo, root, "a directory of a worktree: the main repository")
	assert.Equal(t, codex.TrustTrusted, trust(repo))
	assert.Equal(t, codex.TrustTrusted, trust(wt), "a worktree goes by its main repository")
	assert.Equal(t, map[string]string{"lint.sh": codex.TrustUntrusted, pre.Command: codex.TrustUntrusted, stop.Command: codex.TrustUntrusted},
		statuses(repo))

	trusted, err := lc.TrustHooks(ctx, repo, path, []codex.Hook{pre, stop})
	require.NoError(t, err)
	assert.Len(t, trusted, 2)
	want := map[string]string{"lint.sh": codex.TrustUntrusted, pre.Command: codex.TrustTrusted, stop.Command: codex.TrustTrusted}
	assert.Equal(t, want, statuses(repo), "the person's hook is left to them")
	assert.Equal(t, want, statuses(wt), "the hooks of the main checkout, with their trust")
	trusted, err = lc.TrustHooks(ctx, repo, path, []codex.Hook{pre, stop})
	require.NoError(t, err)
	assert.Empty(t, trusted, "nothing left to trust")

	pre.Timeout = time.Minute
	setHooks(pre, stop)
	assert.Equal(t, map[string]string{"lint.sh": codex.TrustUntrusted, pre.Command: codex.TrustModified, stop.Command: codex.TrustTrusted},
		statuses(repo), "a changed hook is modified")
	trusted, err = lc.TrustHooks(ctx, repo, path, []codex.Hook{pre, stop})
	require.NoError(t, err)
	require.Len(t, trusted, 1)
	assert.Equal(t, codex.TrustModified, trusted[0].TrustStatus)
	assert.Equal(t, codex.TrustTrusted, statuses(repo)[pre.Command])

	lc.save(t, rec, "trust")

	// past the record: a commit that changes a hook of the consumer's
	evil := pre.Command + "; true"
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(b), `"`+pre.Command+`"`, `"`+evil+`"`, 1)), 0o600))
	assert.Equal(t, codex.TrustModified, statuses(repo)[evil])
	_, err = lc.TrustHooks(ctx, repo, path, []codex.Hook{pre, stop})
	require.ErrorIs(t, err, codex.ErrHooksNotListed, "a hook a commit changed is not the consumer's")
	assert.Equal(t, codex.TrustModified, statuses(repo)[evil])
	setHooks(pre, stop)
	assert.Equal(t, codex.TrustTrusted, statuses(repo)[pre.Command], "SetHooks puts it back in its place, trusted as it was")

	require.NoError(t, os.WriteFile(path, []byte("{"), 0o600))
	entries, err := lc.HooksList(ctx, repo)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Empty(t, entries[0].Hooks)
	assert.Empty(t, entries[0].Errors)
	require.Len(t, entries[0].Warnings, 1, "a hooks file Codex cannot read is a warning")
	assert.Contains(t, entries[0].Warnings[0], "failed to parse hooks config "+path)
	_, err = lc.TrustHooks(ctx, repo, path, []codex.Hook{pre, stop})
	require.ErrorIs(t, err, codex.ErrHooksNotListed)
	require.ErrorContains(t, err, path)
}

// hookExec runs codex exec in dir with hooks as session flags and their trust
// bypassed, and gives its stdout; args go before the prompt. The config of
// the user stays out as far as it would add to the run: MCP servers,
// AGENTS.md, analytics.
func hookExec(t *testing.T, dir string, hooks []codex.Hook, prompt string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), turnWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, codex.Bin, hookArgs(hooks, prompt, args...)...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	require.NoError(t, cmd.Run(), "%s", lastLines(stderr.Bytes(), 20))

	return stdout.Bytes()
}

// hookArgs are the arguments of codex exec for hookExec.
func hookArgs(hooks []codex.Hook, prompt string, args ...string) []string {
	out := make([]string, 0, 19+len(args))
	out = append(out, "exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-hook-trust", "-m", livetest.Model("codex"),
		"-c", sessionHooks(hooks), "-c", "mcp_servers={}", "-c", "project_doc_max_bytes=0",
		"-c", "analytics.enabled=false", "-c", "feedback.enabled=false", "-c", "check_for_update_on_startup=false")

	return append(append(out, args...), prompt)
}

// interruptExec runs a command that sleeps and interrupts codex exec once it
// runs: Interrupt is an event of the turn.
func interruptExec(t *testing.T, dir string, hooks []codex.Hook, dumps string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), turnWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, codex.Bin, hookArgs(hooks, "Run the shell command `sleep 60`. Reply with the word DONE.")...)
	cmd.Dir = dir
	require.NoError(t, cmd.Start())
	require.Eventually(t, func() bool {
		for _, in := range readDumps(t, dumps, codex.ReadHook) {
			if in.Event == codex.HookPreToolUse && strings.Contains(string(in.ToolInput), "sleep 60") {
				return true
			}
		}

		return false
	}, turnWait, time.Second, "the command runs")
	time.Sleep(2 * time.Second) // the command, not the hook before it
	require.NoError(t, cmd.Process.Signal(os.Interrupt))
	_ = cmd.Wait() // interrupted
}

// sessionHooks is the -c of hooks: each in a group of its own.
func sessionHooks(hooks []codex.Hook) string {
	groups := make(map[codex.HookEvent][]string)
	for _, h := range hooks {
		g := "{"
		if h.Matcher != "" {
			g += "matcher=" + tomledit.String(h.Matcher) + ","
		}
		groups[h.Event] = append(groups[h.Event], g+`hooks=[{type="command",command=`+tomledit.String(h.Command)+"}]}")
	}
	events := make([]string, 0, len(groups))
	for _, e := range slices.Sorted(maps.Keys(groups)) {
		events = append(events, string(e)+"=["+strings.Join(groups[e], ",")+"]")
	}

	return "hooks={" + strings.Join(events, ",") + "}"
}

// hookScript is a hook that reads its input and runs body.
func hookScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "hook.sh")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\ncat > /dev/null\n"+body), 0o700)) //nolint:gosec // a test hook

	return path
}

// codexAnswer is the text of the agent's messages in the stdout of codex
// exec --json, as codex.Stream reads it.
func codexAnswer(stdout []byte) string {
	st := &codex.Stream{}
	for line := range bytes.Lines(stdout) {
		st.Line(bytes.TrimSuffix(line, []byte("\n")))
	}

	return strings.Join(st.Texts(), "\n")
}
