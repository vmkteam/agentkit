//go:build live && unix

package e2e

import (
	"bytes"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/internal/livetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordedHooks are the events whose input a record keeps: those of a -p
// turn with a tool and a subagent. Another event — InstructionsLoaded names
// the user's files — is checked, not recorded.
var recordedHooks = []claude.HookEvent{claude.HookSessionStart, claude.HookUserPromptSubmit, claude.HookPreToolUse,
	claude.HookPostToolUse, claude.HookPostToolBatch, claude.HookSubagentStart, claude.HookSubagentStop,
	claude.HookMessageDisplay, claude.HookStop, claude.HookSessionEnd}

// TestLiveClaudeSession checks what a live session of Claude Code gives its
// consumer — the input of hooks, a hook's decision, the transcript, the
// statusline, the MCP servers it keeps — and records them into the testdata
// of the installed release (make test-live H=claude-session).
func TestLiveClaudeSession(t *testing.T) {
	version, config := liveClaude(t)
	withoutSessionEnv(t)
	rec := claudeRecorder(version, livetest.ClaudeHookLine)
	trec := claudeRecorder(version, livetest.ClaudeTranscriptLine)

	t.Run("hooks", func(t *testing.T) {
		// A real path over 200 characters with a negative hash: the name of
		// its directory of sessions is cut and ends in the absolute value.
		dir := longDir(t, resolved(t, t.TempDir()))
		writeFile(t, dir, "a.txt", "agentkit-hook\n")
		hooks := t.TempDir()
		settings := settingsFile(t, func(s *claude.Settings) error { return s.SetHooks(ownAll, dumpHooks(t, hooks)) })

		stdout := claudeSession(t, dir, settings, "Read the file a.txt. Then run the shell command `echo agentkit-hook-ran`. "+
			"Then use the Agent tool with subagent_type general-purpose to find out what 2+2 is. Reply with the word DONE.")
		session := sessionOf(t, stdout)
		transcript, err := claude.TranscriptPath(config, dir, session)
		require.NoError(t, err)
		assert.Greater(t, len(filepath.Base(filepath.Dir(transcript))), 200, "a cut name with the hash")

		inputs := readDumps(t, hooks, claude.ReadHook)
		seen := make(map[claude.HookEvent]bool)
		saved := map[string]bool{}
		var prompted, done bool // a background subagent may wake the agent for a second turn
		for _, in := range inputs {
			seen[in.Event] = true
			assert.Equal(t, session, in.SessionID, in.Event)
			assert.Equal(t, dir, in.Cwd, in.Event)
			assert.Equal(t, transcript, in.TranscriptPath, "%s: the path of the transcript by its rule", in.Event)

			name := string(in.Event)
			switch in.Event { //nolint:exhaustive // the events of one -p run, not each event
			case claude.HookPreToolUse, claude.HookPostToolUse:
				assert.NotEmpty(t, in.ToolUseID, name)
				assert.NotEmpty(t, in.ToolInput, name)
				assert.Equal(t, livetest.Model("claude"), in.Model.ID, name)
				name += "-" + in.ToolName
				if in.Event == claude.HookPostToolUse {
					assert.NotEmpty(t, in.ToolResponse, name)
				}
			case claude.HookPostToolBatch:
				assert.NotEmpty(t, in.ToolCalls)
			case claude.HookUserPromptSubmit:
				prompted = prompted || strings.Contains(in.Prompt, "a.txt")
			case claude.HookSubagentStop:
				assert.NotEmpty(t, in.AgentID)
				assert.NotEmpty(t, in.AgentTranscriptPath)
			case claude.HookStop:
				done = done || strings.Contains(in.LastAssistantMessage, "DONE")
				assert.False(t, in.StopHookActive)
			case claude.HookSessionStart:
				assert.Equal(t, "startup", in.Source)
			}
			if slices.Contains(recordedHooks, in.Event) && !saved[name] {
				saved[name] = true
				rec.SaveFile(t, filepath.Join("hook", name+".json"), rawLine(in))
			}
		}
		for _, e := range recordedHooks {
			if e != claude.HookMessageDisplay { // shown only to a terminal that streams
				assert.True(t, seen[e], "no %s", e)
			}
		}
		assert.True(t, prompted, "the prompt at UserPromptSubmit")
		assert.True(t, done, "the answer at Stop")
		t.Logf("hooks: %d inputs, events %v", len(inputs), slices.Sorted(maps.Keys(seen)))

		data, err := os.ReadFile(transcript)
		require.NoError(t, err)
		entries, err := claude.ReadTranscript(bytes.NewReader(data))
		require.NoError(t, err)
		assert.True(t, claude.TurnEnded(entries), "the turn ended")
		answers := claude.Answers(entries)
		require.NotEmpty(t, answers)
		assert.Equal(t, livetest.Model("claude"), answers[0].Model)
		var prompt, enqueue bool
		for _, e := range entries {
			prompt = prompt || e.Type == "user" && e.TurnOrigin == "sdk" && strings.Contains(e.Message.Text(), "a.txt")
			enqueue = enqueue || e.Type == "queue-operation" && e.Operation == "enqueue"
		}
		assert.True(t, prompt, "the prompt, from -p")
		assert.True(t, enqueue, "the queue")
		trec.SaveFile(t, filepath.Join("transcript", "exec-hooks.jsonl"), data)
	})

	t.Run("a PreToolUse hook denies", func(t *testing.T) {
		dir := resolved(t, t.TempDir())
		var deny bytes.Buffer
		require.NoError(t, claude.HookOutput{Specific: &claude.HookSpecific{
			Event: claude.HookPreToolUse, PermissionDecision: claude.PermissionDeny, PermissionDecisionReason: "agentkit-deny: not now",
		}}.Write(&deny))
		script := filepath.Join(t.TempDir(), "deny.sh")
		require.NoError(t, os.WriteFile(script, []byte("#!/bin/sh\ncat > /dev/null\nprintf '%s' '"+deny.String()+"'\n"), 0o700)) //nolint:gosec // a test hook
		settings := settingsFile(t, func(s *claude.Settings) error {
			return s.SetHooks(ownAll, []claude.Hook{{Event: claude.HookPreToolUse, Matcher: "Bash", Command: script}})
		})

		stdout := claudeSession(t, dir, settings, "Run the shell command `echo ran > ran.txt`. If it is refused, reply with the reason you were given.")
		assert.NoFileExists(t, filepath.Join(dir, "ran.txt"), "the hook stopped the tool")
		var refused bool
		st := &claude.Stream{OnEvent: func(e claude.Event) {
			refused = refused || e.Kind == claude.EventToolResult && e.Failed && strings.Contains(e.Output, "agentkit-deny")
		}}
		for line := range bytes.Lines(stdout) {
			st.Line(line)
		}
		assert.True(t, refused, "the tool result carries the hook's reason")
	})

	t.Run("a failing tool", func(t *testing.T) {
		hooks := t.TempDir()
		settings := settingsFile(t, func(s *claude.Settings) error {
			return s.SetHooks(ownAll, []claude.Hook{{Event: claude.HookPostToolUseFailure, Command: dumpScript(t, hooks, "")}})
		})
		claudeSession(t, resolved(t, t.TempDir()), settings, "Run the shell command `ls /nonexistent-agentkit-dir`. Then reply DONE.")
		failed := readDumps(t, hooks, claude.ReadHook)
		require.NotEmpty(t, failed)
		assert.Equal(t, "Bash", failed[0].ToolName)
		assert.Contains(t, failed[0].Error, "Exit code")
		assert.False(t, failed[0].IsInterrupt)
		rec.SaveFile(t, "hook/PostToolUseFailure-Bash.json", rawLine(failed[0]))
	})

	t.Run("statusline", func(t *testing.T) { liveClaudeStatusline(t, version, config, trec) })

	t.Run("mcp", liveClaudeMCP)
}

// liveClaudeMCP adds a server in each scope with MCP.Add in a clean global
// config, replaces it, reads it back from the files and removes it.
func liveClaudeMCP(t *testing.T) {
	livetest.Need(t, "git")
	t.Setenv(claude.ConfigDirEnv, t.TempDir()) // a clean global config; claude mcp needs no login
	repo := resolved(t, t.TempDir())
	require.NoError(t, agentkit.Host{}.Exec(t.Context(), agentkit.Cmd{Bin: "git", Args: []string{"init", "-q", repo}}, &bytes.Buffer{}))
	sub := filepath.Join(repo, "sub")
	require.NoError(t, os.MkdirAll(sub, 0o750))
	servers := map[claude.MCPScope]claude.MCPConfig{
		claude.MCPUser: {Type: "http", URL: "http://127.0.0.1:9/mcp?a=1&b=2", Headers: map[string]string{"Authorization": "Bearer ${AGENTKIT_TOKEN}"},
			HeadersHelper: "/bin/echo {}"},
		claude.MCPLocal:   {Command: "/bin/echo", Args: []string{"a b"}, Env: map[string]string{"K": "v"}},
		claude.MCPProject: {Type: "sse", URL: "http://127.0.0.1:9/sse"},
	}
	for _, scope := range []claude.MCPScope{claude.MCPUser, claude.MCPLocal, claude.MCPProject} {
		srv := servers[scope]
		require.NoError(t, claude.MCP{Dir: sub, Scope: scope}.Add(t.Context(), "agentkit", srv), scope)
		got, ok, err := claude.MCP{Dir: sub, Scope: scope}.Get("agentkit")
		require.NoError(t, err)
		require.True(t, ok, scope)
		assert.Equal(t, srv, got, "%s: kept as given", scope)

		if srv.Command != "" { // Claude Code keeps only the fields of the type
			srv.Args = append(srv.Args, "c")
		} else {
			srv.URL += "/2"
		}
		require.NoError(t, claude.MCP{Dir: sub, Scope: scope}.Add(t.Context(), "agentkit", srv), "%s: in place of the one there", scope)
		got, _, err = claude.MCP{Dir: sub, Scope: scope}.Get("agentkit")
		require.NoError(t, err)
		assert.Equal(t, srv, got, scope)
	}
	local, err := claude.MCP{Dir: repo, Scope: claude.MCPLocal}.List()
	require.NoError(t, err)
	assert.Contains(t, local, "agentkit", "local: under the git root")
	assert.FileExists(t, filepath.Join(sub, ".mcp.json"), "project: in the directory itself")

	for _, scope := range []claude.MCPScope{claude.MCPUser, claude.MCPLocal, claude.MCPProject} {
		removed, err := claude.MCP{Dir: sub, Scope: scope}.Remove(t.Context(), "agentkit")
		require.NoError(t, err)
		assert.True(t, removed, scope)
		_, ok, err := claude.MCP{Dir: sub, Scope: scope}.Get("agentkit")
		require.NoError(t, err)
		assert.False(t, ok, scope)
		removed, err = claude.MCP{Dir: sub, Scope: scope}.Remove(t.Context(), "agentkit")
		require.NoError(t, err, "%s: a server not there", scope)
		assert.False(t, removed)
	}
}

// liveClaudeStatusline runs the TUI in tmux with a statusline that records
// its input, sends one prompt and exits: the input at the start and after the
// answer, and the transcript of a turn a person typed.
func liveClaudeStatusline(t *testing.T, version, config string, trec *livetest.Recorder) {
	livetest.Need(t, "tmux")
	dir := tuiDir(t)
	out := t.TempDir()
	settings := settingsFile(t, func(s *claude.Settings) error {
		return s.SetStatusLine(claude.StatusLine{Command: dumpScript(t, out, "agentkit-status")})
	})

	tm := startTUI(t, dir, claude.Exec{}.TelemetryEnv(), tuiArgs(settings))
	tm.waitFor(time.Minute, "the statusline at the start", func() bool {
		return !trustDialog(tm) && len(readDumps(t, out, claude.ReadStatus)) > 0
	})
	start := readDumps(t, out, claude.ReadStatus)[0]

	tm.typeLine("Reply with the single word OK.")
	var answered claude.Status
	tm.waitFor(2*time.Minute, "the statusline after the answer", func() bool {
		sts := readDumps(t, out, claude.ReadStatus)
		answered = sts[len(sts)-1]

		return answered.ContextWindow.UsedPercentage != nil
	})
	quit(tm)

	session := start.SessionID
	require.NotEmpty(t, session)
	transcript, err := claude.TranscriptPath(config, dir, session)
	require.NoError(t, err)
	for _, s := range []claude.Status{start, answered} {
		assert.Equal(t, session, s.SessionID)
		assert.Equal(t, version, s.Version)
		assert.Equal(t, livetest.Model("claude"), s.Model.ID)
		assert.NotEmpty(t, s.Model.DisplayName)
		assert.Equal(t, dir, s.Cwd)
		assert.Equal(t, dir, s.Workspace.ProjectDir)
		assert.Equal(t, transcript, s.TranscriptPath, "the path of the transcript by its rule")
		assert.Positive(t, s.ContextWindow.Size)
	}
	assert.Empty(t, start.PromptID, "no prompt yet")
	assert.Zero(t, start.Cost.TotalCostUSD)
	assert.Nil(t, start.RateLimits.FiveHour, "no limits before the first answer")
	assert.NotEmpty(t, answered.PromptID)
	assert.Positive(t, *answered.ContextWindow.UsedPercentage)
	assert.Positive(t, answered.Cost.TotalCostUSD)
	assert.Positive(t, answered.ContextWindow.TotalInputTokens)
	if l := answered.RateLimits.FiveHour; l != nil { // a subscription
		assert.InDelta(t, 50, l.UsedPercentage, 50)
		assert.True(t, l.Resets().After(time.Now()), "the window resets later")
	}

	srec := claudeRecorder(version, livetest.ClaudeStatusLine)
	srec.SaveFile(t, filepath.Join("status", "start.json"), append(start.Raw, '\n'))
	srec.SaveFile(t, filepath.Join("status", "answered.json"), append(answered.Raw, '\n'))

	data, err := os.ReadFile(transcript)
	require.NoError(t, err)
	entries, err := claude.ReadTranscript(bytes.NewReader(data))
	require.NoError(t, err)
	assert.True(t, claude.TurnEnded(entries), "the turn ended")
	require.NotEmpty(t, claude.Answers(entries))
	trec.SaveFile(t, filepath.Join("transcript", "tui.jsonl"), data)
}

// tuiDir is the directory of the TUI. It stays between runs: the TUI asks
// once whether to trust it and keeps the answer in the global config — one
// entry, not one a run. Trust goes to the real path, so the directory must be
// this user's own — another user could make it first in a shared /tmp: not a
// link, and its mode this user's to set, which only the owner may.
func tuiDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(os.TempDir(), "agentkit-live-tui") //nolint:usetesting // kept between runs
	require.NoError(t, os.MkdirAll(dir, 0o700))
	info, err := os.Lstat(dir)
	require.NoError(t, err)
	require.True(t, info.IsDir(), "%s: a directory, not a link", dir)
	require.NoError(t, os.Chmod(dir, 0o700), "%s: this user's own", dir)

	return resolved(t, dir)
}

// onChoice reports whether the cursor of a menu on the screen is on the line
// with choice.
func onChoice(screen, choice string) bool {
	for line := range strings.Lines(screen) {
		if strings.Contains(line, "❯") {
			return strings.Contains(line, choice)
		}
	}

	return false
}

// trustDialog answers the TUI's question whether to trust the directory, once
// the choice is on yes: the dialog starts on "No, exit" and drops keys that
// come too early. It reports whether the dialog was there.
func trustDialog(w *tuiWindow) bool {
	screen := w.screen()
	if !strings.Contains(screen, "trust this folder") {
		return false
	}
	if onChoice(screen, "Yes, I trust this folder") {
		w.keys("Enter")
	} else {
		w.keys("Down")
	}

	return true
}

// tuiArgs are the arguments of a TUI with only the settings file given and the
// test's model.
func tuiArgs(settings string, more ...string) []string {
	return append([]string{claude.Bin, "--setting-sources=", "--settings=" + settings, "--strict-mcp-config", "--model=" + livetest.Model("claude")}, more...)
}

// dumpHooks are hooks of every event that write their input into dir.
func dumpHooks(t *testing.T, dir string) []claude.Hook {
	t.Helper()
	dump := dumpScript(t, dir, "")
	all := make([]claude.Hook, 0, len(claude.HookEvents()))
	for _, e := range claude.HookEvents() {
		all = append(all, claude.Hook{Event: e, Command: dump})
	}

	return all
}

// rawLine is the input of a hook as a line of a record.
func rawLine(in claude.HookInput) []byte { return append(slices.Clone(in.Raw), '\n') }

// quit ends the TUI by /exit.
func quit(w *tuiWindow) {
	w.t.Helper()
	w.typeLine("/exit")
	w.waitFor(30*time.Second, "/exit to end the session", w.exited)
}

// claudeSession runs claude -p in dir with the settings file, isolated from
// the machine's settings and MCP servers, and returns its stream.
func claudeSession(t *testing.T, dir, settings, prompt string) []byte {
	t.Helper()
	args := []string{"-p", "--output-format=stream-json", "--verbose", "--model=" + livetest.Model("claude"),
		"--setting-sources=", "--settings=" + settings, "--strict-mcp-config", "--permission-mode=bypassPermissions"}
	var out bytes.Buffer
	err := agentkit.Host{}.Exec(t.Context(), agentkit.Cmd{Bin: claude.Bin, Args: args, Dir: dir, Stdin: prompt, Env: claude.Exec{}.TelemetryEnv()}, &out)
	require.NoError(t, err, "%s", out.String())

	return out.Bytes()
}

// withoutSessionEnv takes the variables of a session out of this process's
// environment for the test: run from a session of Claude Code, a claude
// started here would pass for it and take its messaging token.
func withoutSessionEnv(t *testing.T) {
	t.Helper()
	for _, v := range agentkit.SessionVars() {
		if _, ok := os.LookupEnv(v); ok {
			t.Setenv(v, "") // and back at the end
			require.NoError(t, os.Unsetenv(v))
		}
	}
}

// claudeRecorder records into the testdata of the release, each line through
// line; nil keeps the lines.
func claudeRecorder(version string, line func([]byte) []byte) *livetest.Recorder {
	san := livetest.NewSanitizer()
	san.Line = line

	return livetest.NewRecorder(claudeTestdata, version, san)
}

// longDir makes a directory under base whose path is over 200 characters and
// has a negative hash, as Claude Code counts it. The name is of words: a model
// that repeats the path miscounts a run of one letter.
func longDir(t *testing.T, base string) string {
	t.Helper()
	words := strings.Repeat("the-long-name-of-a-directory-", 7) // 203 characters
	for c := 'a'; c <= 'z'; c++ {
		dir := filepath.Join(base, words+string(c))
		if javaHash(dir) < 0 {
			require.NoError(t, os.Mkdir(dir, 0o700))

			return dir
		}
	}
	require.FailNow(t, "no path with a negative hash")

	return ""
}

// javaHash is Java's hash of a string over its UTF-16 units: the hash
// Claude Code adds to a long name.
func javaHash(s string) int32 {
	var h int32
	for _, u := range utf16.Encode([]rune(s)) {
		h = 31*h + int32(u)
	}

	return h
}

// sessionOf is the session of a stream.
func sessionOf(t *testing.T, stdout []byte) string {
	t.Helper()
	st := &claude.Stream{}
	for line := range bytes.Lines(stdout) {
		st.Line(line)
	}
	require.NotEmpty(t, st.Session)

	return st.Session
}

// dumpScript is a hook or a statusline that writes its input into a new file
// under dir and prints say. A file is named .json only once it is whole: a
// statusline that a newer run overtakes is cancelled.
func dumpScript(t *testing.T, dir, say string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dump.sh")
	body := "#!/bin/sh\nf=$(mktemp '" + dir + "/d.XXXXXX') && cat > \"$f\" && mv \"$f\" \"$f.json\"\n"
	if say != "" {
		body += "echo " + say + "\n"
	}
	require.NoError(t, os.WriteFile(path, []byte(body), 0o700)) //nolint:gosec // a test script

	return path
}

// readDumps reads the inputs a dump script wrote into dir, in the order they
// came. An input read cannot read is skipped: a cancelled statusline may get
// a cut one.
func readDumps[T any](t *testing.T, dir string, read func(io.Reader) (T, error)) []T {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	require.NoError(t, err)
	type dated struct {
		at time.Time
		v  T
	}
	all := make([]dated, 0, len(paths))
	for _, p := range paths {
		data, err := os.ReadFile(p)
		require.NoError(t, err)
		v, err := read(bytes.NewReader(data))
		if err != nil {
			t.Logf("skipped %s: %v", filepath.Base(p), err)

			continue
		}
		info, err := os.Stat(p)
		require.NoError(t, err)
		all = append(all, dated{info.ModTime(), v})
	}
	slices.SortStableFunc(all, func(a, b dated) int { return a.at.Compare(b.at) })
	out := make([]T, 0, len(all))
	for _, d := range all {
		out = append(out, d.v)
	}

	return out
}

// settingsFile writes the settings set makes into a file for --settings,
// through claude.Settings: Claude Code reads what it writes.
func settingsFile(t *testing.T, set func(*claude.Settings) error) string {
	t.Helper()
	var s claude.Settings
	require.NoError(t, set(&s))
	path := filepath.Join(t.TempDir(), "settings.json")
	changed, err := s.Write(path)
	require.NoError(t, err)
	require.True(t, changed)

	return path
}

// ownAll claims every hook: the settings of a test are its own alone.
func ownAll(string) bool { return true }

// resolved is dir with its links resolved, as Claude Code names it.
func resolved(t *testing.T, dir string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)

	return r
}
