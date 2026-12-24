//go:build live && unix

package e2e

import (
	"bytes"
	"crypto/rand"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/internal/livetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLiveClaudeSessionTUI checks the hooks of a live session that only a
// TUI gives — a permission dialog, a prompt typed while a turn goes, the
// commands of the TUI, a hook that wakes the model, a message of another
// session — and records their inputs into the testdata of the installed
// release (make test-live H=claude-session).
func TestLiveClaudeSessionTUI(t *testing.T) {
	livetest.Need(t, "tmux")
	version, config := liveClaude(t)
	withoutSessionEnv(t)
	l := tuiLive{
		rec: claudeRecorder(version, livetest.ClaudeHookLine), trec: claudeRecorder(version, livetest.ClaudeTranscriptLine),
		config: config, dir: tuiDir(t),
	}

	t.Run("a dialog, a prompt in a turn, compact, clear, resume", l.dialog)
	t.Run("exit 2 of an asyncRewake hook wakes the model: SessionStart, Stop", l.rewake)
	t.Run("a model not found: StopFailure, and exit 2 of an asyncRewake hook at it wakes the model", l.failure)
	t.Run("crossSessionInbound accept: a message of a bypass session reaches a manual one", l.peers)
}

// tuiLive is what the subtests of TestLiveClaudeSessionTUI share.
type tuiLive struct {
	rec, trec   *livetest.Recorder
	config, dir string
}

// dialog is the permission dialog, a prompt typed in a turn, /compact, /clear
// and --resume.
func (l tuiLive) dialog(t *testing.T) {
	hooks, signals := t.TempDir(), t.TempDir()
	all := dumpHooks(t, hooks)
	all = append(all, claude.Hook{Event: claude.HookPermissionRequest, Command: waitingHook(t, signals), Timeout: 10 * time.Minute})
	settings := settingsFile(t, func(s *claude.Settings) error {
		if err := s.AddPermissions(claude.Permissions{Allow: []string{"Bash(sleep *)"}}); err != nil {
			return err
		}

		return s.SetHooks(ownAll, all)
	})
	// The directory stays between runs, and so would the files of a run
	// that did not get to its cleanup.
	yes, no := filepath.Join(l.dir, "agentkit-yes.txt"), filepath.Join(l.dir, "agentkit-no.txt")
	removeFiles := func() { _ = os.Remove(yes); _ = os.Remove(no) }
	removeFiles()
	t.Cleanup(removeFiles)
	args := tuiArgs(settings, "--permission-mode=default")
	w := startTUI(t, l.dir, claude.Exec{}.TelemetryEnv(), args)
	start := waitHook(t, w, hooks, "SessionStart at the start", func(in claude.HookInput) bool { return in.Event == claude.HookSessionStart })
	assert.Equal(t, "startup", start.Source)
	assert.Equal(t, livetest.Model("claude"), start.Model.ID, "a string in the TUI")
	l.rec.SaveFile(t, "hook/SessionStart-tui.json", rawLine(start))
	session := start.SessionID
	inputReady(w)

	// Yes in the terminal: the hook is not told.
	w.typeLine("Run the shell command `touch agentkit-yes.txt` in the current directory.")
	asked := waitHook(t, w, hooks, "PermissionRequest", func(in claude.HookInput) bool {
		return in.Event == claude.HookPermissionRequest && strings.Contains(string(in.ToolInput), "agentkit-yes")
	})
	assert.Equal(t, "Bash", asked.ToolName)
	require.NotEmpty(t, asked.PermissionSuggestions)
	for _, s := range asked.PermissionSuggestions {
		assert.NotEmpty(t, s.Type)
		assert.Equal(t, "session", s.Destination)
	}
	l.rec.SaveFile(t, "hook/PermissionRequest-Bash.json", rawLine(asked))
	note := waitHook(t, w, hooks, "Notification of the dialog", func(in claude.HookInput) bool {
		return in.Event == claude.HookNotification && in.NotificationType == "permission_prompt"
	})
	l.rec.SaveFile(t, "hook/Notification-permission_prompt.json", rawLine(note))
	w.waitFor(30*time.Second, "the dialog", func() bool { return strings.Contains(w.screen(), "Do you want to proceed?") })
	w.keys("Enter")
	waitHook(t, w, hooks, "PostToolUse of the allowed call", func(in claude.HookInput) bool {
		return in.Event == claude.HookPostToolUse && strings.Contains(string(in.ToolInput), "agentkit-yes")
	})
	assert.FileExists(t, yes)
	first := hookPID(t, signals, "agentkit-yes")

	// No in the terminal: the hook gets TERM, the turn ends by Interrupt.
	w.typeLine("Now run the shell command `touch agentkit-no.txt` in the current directory.")
	waitHook(t, w, hooks, "the second PermissionRequest", func(in claude.HookInput) bool {
		return in.Event == claude.HookPermissionRequest && strings.Contains(string(in.ToolInput), "agentkit-no")
	})
	var answer string
	w.waitFor(30*time.Second, "the second dialog", func() bool {
		answer = menuNumber(w.screen(), "No")

		return answer != ""
	})
	w.keys(answer)
	stop := waitHook(t, w, hooks, "Interrupt", func(in claude.HookInput) bool { return in.Event == claude.HookInterrupt })
	assert.Equal(t, "permission_denied", stop.Reason)
	assert.Equal(t, "user", stop.Source)
	l.rec.SaveFile(t, "hook/Interrupt-permission_denied.json", rawLine(stop))
	assert.NoFileExists(t, no)
	second := hookPID(t, signals, "agentkit-no")
	w.waitFor(10*time.Second, "TERM to the hook of the declined dialog", func() bool { return signalled(signals, second) })

	// A prompt typed while a turn goes waits in the queue.
	w.typeLine("Run the shell command `sleep 10`, then reply with the word DONE.")
	waitHook(t, w, hooks, "the sleep", func(in claude.HookInput) bool {
		return in.Event == claude.HookPreToolUse && strings.Contains(string(in.ToolInput), "sleep 10")
	})
	w.typeLine("Also reply with the word QUEUED.")
	waitHook(t, w, hooks, "the answer to both", func(in claude.HookInput) bool {
		return in.Event == claude.HookStop && strings.Contains(in.LastAssistantMessage, "QUEUED")
	})
	data, entries := l.endedTranscript(t, w, session)
	var enqueued, queued bool
	for _, e := range entries {
		enqueued = enqueued || e.Type == "queue-operation" && e.Operation == "enqueue" && strings.Contains(e.Content, "QUEUED")
		if a := e.Attachment; a != nil && a.Type == "queued_command" {
			queued = queued || a.Origin.Kind == "human" && bytes.Contains(a.Prompt, []byte("QUEUED"))
		}
	}
	assert.True(t, enqueued, "queue-operation enqueue")
	assert.True(t, queued, "attachment.queued_command of a human")
	l.trec.SaveFile(t, filepath.Join("transcript", "tui-queued.jsonl"), data)

	w.typeLine("/compact")
	post := waitHook(t, w, hooks, "PostCompact", func(in claude.HookInput) bool { return in.Event == claude.HookPostCompact })
	assert.Equal(t, "manual", post.Trigger)
	assert.NotEmpty(t, post.CompactSummary)
	l.rec.SaveFile(t, "hook/PostCompact.json", rawLine(post))
	pre := lastHook(t, hooks, claude.HookPreCompact)
	assert.Equal(t, "manual", pre.Trigger)
	l.rec.SaveFile(t, "hook/PreCompact.json", rawLine(pre))
	compacted := lastHook(t, hooks, claude.HookSessionStart)
	assert.Equal(t, "compact", compacted.Source)
	assert.Equal(t, session, compacted.SessionID)
	l.rec.SaveFile(t, "hook/SessionStart-compact.json", rawLine(compacted))

	w.typeLine("/clear")
	cleared := waitHook(t, w, hooks, "SessionStart after /clear", func(in claude.HookInput) bool {
		return in.Event == claude.HookSessionStart && in.Source == "clear"
	})
	assert.NotEqual(t, session, cleared.SessionID, "a new session")
	assert.Empty(t, cleared.Model.ID)
	l.rec.SaveFile(t, "hook/SessionStart-clear.json", rawLine(cleared))
	ended := lastWhere(t, hooks, func(in claude.HookInput) bool { return in.Event == claude.HookSessionEnd && in.SessionID == session })
	assert.Equal(t, "clear", ended.Reason)
	l.rec.SaveFile(t, "hook/SessionEnd-clear.json", rawLine(ended))
	// Turns later, and past /clear, the hook of the dialog answered Yes
	// still waits; the TUI's exit stops it.
	assert.True(t, running(first), "Yes in the terminal does not stop the hook, nor /clear")
	assert.False(t, signalled(signals, first), "Yes in the terminal does not stop the hook, nor /clear")

	quit(w)
	exit := lastHook(t, hooks, claude.HookSessionEnd)
	assert.Equal(t, "prompt_input_exit", exit.Reason)
	l.rec.SaveFile(t, "hook/SessionEnd-prompt_input_exit.json", rawLine(exit))
	w.waitFor(10*time.Second, "TERM to the hook of the allowed dialog at the end", func() bool { return signalled(signals, first) })

	r := startTUI(t, l.dir, claude.Exec{}.TelemetryEnv(), append(args, "--resume="+session))
	resumed := waitHook(t, r, hooks, "SessionStart of --resume", func(in claude.HookInput) bool {
		return in.Event == claude.HookSessionStart && in.Source == "resume"
	})
	assert.Equal(t, session, resumed.SessionID)
	l.rec.SaveFile(t, "hook/SessionStart-resume.json", rawLine(resumed))
	inputReady(r)
	quit(r)
}

// rewake is exit 2 of an asyncRewake hook at SessionStart and Stop.
func (l tuiLive) rewake(t *testing.T) {
	hooks, marks := t.TempDir(), t.TempDir()
	all := dumpHooks(t, hooks)
	all = append(all,
		claude.Hook{Event: claude.HookSessionStart, Command: rewakeHook(t, marks, "start", "reply with the single word AWAKE."), AsyncRewake: true, Timeout: time.Minute},
		claude.Hook{Event: claude.HookStop, Command: rewakeHook(t, marks, "stop", "reply with the single word AGAIN."), AsyncRewake: true, Timeout: time.Minute})
	settings := settingsFile(t, func(s *claude.Settings) error { return s.SetHooks(ownAll, all) })
	w := startTUI(t, l.dir, claude.Exec{}.TelemetryEnv(), tuiArgs(settings, "--permission-mode=default"))
	again := waitHook(t, w, hooks, "the Stop of the turn the Stop hook woke", func(in claude.HookInput) bool {
		return in.Event == claude.HookStop && strings.Contains(in.LastAssistantMessage, "AGAIN")
	})
	woken := hooksOf(t, hooks, claude.HookUserPromptSubmit)
	require.Len(t, woken, 2, "one turn each")
	for i, by := range []string{`"SessionStart:startup"`, `"Stop"`} {
		assert.True(t, strings.HasPrefix(woken[i].Prompt, "<task-notification>"), woken[i].Prompt)
		assert.Contains(t, woken[i].Prompt, "agentkit-rewake-")
		assert.Contains(t, woken[i].Prompt, "from command "+by)
	}
	l.rec.SaveFile(t, "hook/UserPromptSubmit-rewake.json", rawLine(woken[0]))

	data, entries := l.endedTranscript(t, w, again.SessionID)
	var origins []string
	for _, e := range entries {
		if e.Type == "user" && strings.Contains(e.Message.Text(), "agentkit-rewake-") {
			origins = append(origins, e.TurnOrigin)
		}
	}
	assert.Equal(t, []string{"task_notification", "task_notification"}, origins)
	l.trec.SaveFile(t, filepath.Join("transcript", "tui-rewake.jsonl"), data)
	quit(w)
}

// failure is exit 2 of an asyncRewake hook at StopFailure.
func (l tuiLive) failure(t *testing.T) {
	hooks, marks := t.TempDir(), t.TempDir()
	all := dumpHooks(t, hooks)
	all = append(all, claude.Hook{Event: claude.HookStopFailure, Command: rewakeHook(t, marks, "failure", "say nothing."), AsyncRewake: true, Timeout: time.Minute})
	settings := settingsFile(t, func(s *claude.Settings) error { return s.SetHooks(ownAll, all) })
	args := slices.DeleteFunc(tuiArgs(settings, "--permission-mode=default"), func(a string) bool { return strings.HasPrefix(a, "--model=") })
	w := startTUI(t, l.dir, claude.Exec{}.TelemetryEnv(), append(args, "--model=claude-nonexistent-agentkit"))
	waitHook(t, w, hooks, "SessionStart", func(in claude.HookInput) bool { return in.Event == claude.HookSessionStart })
	inputReady(w)
	w.typeLine("Reply OK.")
	var failures []claude.HookInput
	w.waitFor(2*time.Minute, "the StopFailure of the prompt and of the woken turn", func() bool {
		failures = hooksOf(t, hooks, claude.HookStopFailure)

		return len(failures) == 2
	})
	for _, f := range failures {
		assert.Equal(t, "model_not_found", f.Error)
		assert.Equal(t, "claude-nonexistent-agentkit", f.Model.ID)
		assert.NotEmpty(t, f.LastAssistantMessage)
	}
	l.rec.SaveFile(t, "hook/StopFailure-model_not_found.json", rawLine(failures[0]))
	prompts := hooksOf(t, hooks, claude.HookUserPromptSubmit)
	require.Len(t, prompts, 2, "the prompt and the wake")
	assert.Contains(t, prompts[1].Prompt, `from command "StopFailure:model_not_found"`)
	quit(w)
}

// peers are the messages of a bypass session to manual ones, with and
// without crossSessionInbound accept. The sessions are left to the cleanup:
// one holds a dialog, the sender may be in a turn.
func (l tuiLive) peers(t *testing.T) {
	run := strings.ToLower(rand.Text()[:8]) // the names are this run's own
	accepting, holding := "agentkit-accept-"+run, "agentkit-hold-"+run
	inAccept, inHold := t.TempDir(), t.TempDir()
	acceptSettings := settingsFile(t, func(s *claude.Settings) error {
		s.SetCrossSessionInbound(claude.CrossSessionAccept)

		return s.SetHooks(ownAll, dumpHooks(t, inAccept))
	})
	holdSettings := settingsFile(t, func(s *claude.Settings) error { return s.SetHooks(ownAll, dumpHooks(t, inHold)) })
	ra := startTUI(t, l.dir, claude.Exec{}.TelemetryEnv(), tuiArgs(acceptSettings, "--permission-mode=default", "--name="+accepting))
	waitHook(t, ra, inAccept, "SessionStart of the accepting session", func(in claude.HookInput) bool { return in.Event == claude.HookSessionStart })
	rh := startTUI(t, l.dir, claude.Exec{}.TelemetryEnv(), tuiArgs(holdSettings, "--permission-mode=default", "--name="+holding))
	waitHook(t, rh, inHold, "SessionStart of the holding session", func(in claude.HookInput) bool { return in.Event == claude.HookSessionStart })
	sender := startTUI(t, l.dir, claude.Exec{}.TelemetryEnv(), tuiArgs(`{"skipDangerousModePermissionPrompt":true}`, "--permission-mode=bypassPermissions"))
	sender.waitFor(time.Minute, "the sender's input line", func() bool { return strings.Contains(sender.screen(), "bypass permissions on") })

	// The name is the test's own: the model must not send to a session of
	// the person, which SendMessage lists too.
	sender.typeLine("Use the SendMessage tool to send exactly the text PING-AGENTKIT to the local Claude session whose name is exactly " +
		accepting + ". Send it to no other session. Then reply SENT.")
	got := waitHook(t, ra, inAccept, "the message in the accepting session", func(in claude.HookInput) bool {
		return in.Event == claude.HookUserPromptSubmit && strings.Contains(in.Prompt, "PING-AGENTKIT")
	})
	assert.True(t, strings.HasPrefix(got.Prompt, "<cross-session-message "), got.Prompt)
	assert.Contains(t, got.Prompt, `from-mode="bypass"`)
	assert.Equal(t, accepting, got.SessionTitle)
	l.rec.SaveFile(t, "hook/UserPromptSubmit-peer.json", rawLine(got))

	sender.typeLine("Now use the SendMessage tool to send exactly the text PING-AGENTKIT-2 to the local Claude session whose name is exactly " +
		holding + ". Send it to no other session. Then reply SENT.")
	held := waitHook(t, rh, inHold, "the held message's Notification", func(in claude.HookInput) bool {
		return in.Event == claude.HookNotification && strings.Contains(in.Message, "another session")
	})
	assert.Equal(t, "permission_prompt", held.NotificationType)
	l.rec.SaveFile(t, "hook/Notification-held.json", rawLine(held))
	rh.waitFor(30*time.Second, "the dialog of the held message", func() bool { return strings.Contains(rh.screen(), "Held message from another session") })
	assert.Empty(t, hooksOf(t, inHold, claude.HookUserPromptSubmit), "not delivered without accept")
}

// endedTranscript is the transcript of session once its turn has ended in
// it: Claude Code writes the answer there after the Stop hooks run.
func (l tuiLive) endedTranscript(t *testing.T, w *tuiWindow, session string) ([]byte, []claude.Entry) {
	t.Helper()
	transcript, err := claude.TranscriptPath(l.config, l.dir, session)
	require.NoError(t, err)
	var data []byte
	var entries []claude.Entry
	w.waitFor(30*time.Second, "the end of the turn in the transcript", func() bool {
		data, err = os.ReadFile(transcript)
		require.NoError(t, err)
		entries, err = claude.ReadTranscript(bytes.NewReader(data))
		require.NoError(t, err)

		return claude.TurnEnded(entries)
	})

	return data, entries
}

// waitingHook is a PermissionRequest hook that decides nothing and waits: its
// input goes to dir as in.<pid>.json, a TERM it gets as term.<pid>. The trap
// goes first, so a TERM never goes unseen; the hook ends once dir is gone,
// so a run killed halfway leaves no hook behind for long.
func waitingHook(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wait.sh")
	body := "#!/bin/sh\nd='" + dir + "'\ntrap 'touch \"$d/term.$$\"; exit 0' TERM\n" +
		"cat > \"$d/in.$$.tmp\" && mv \"$d/in.$$.tmp\" \"$d/in.$$.json\"\n" +
		"i=0\nwhile [ $i -lt 600 ] && [ -d \"$d\" ]; do sleep 1; i=$((i+1)); done\n"
	require.NoError(t, os.WriteFile(path, []byte(body), 0o700)) //nolint:gosec // a test hook

	return path
}

// hookPID is the pid of the waiting hook whose input has text.
func hookPID(t *testing.T, dir, text string) int {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "in.*.json"))
	require.NoError(t, err)
	for _, p := range paths {
		data, err := os.ReadFile(p)
		require.NoError(t, err)
		if bytes.Contains(data, []byte(text)) {
			pid, err := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "in."), ".json"))
			require.NoError(t, err)

			return pid
		}
	}
	require.FailNow(t, "no waiting hook for "+text)

	return 0
}

// signalled reports whether the waiting hook pid got TERM.
func signalled(dir string, pid int) bool {
	_, err := os.Stat(filepath.Join(dir, "term."+strconv.Itoa(pid)))

	return err == nil
}

// running reports whether the process pid is there: a hook killed by KILL
// leaves no term file.
func running(pid int) bool { return syscall.Kill(pid, 0) == nil }

// rewakeHook is a hook that exits 2 once, with agentkit-rewake-<kind> and say
// on stderr, and 0 after: it wakes the model one time.
func rewakeHook(t *testing.T, dir, kind, say string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rewake-"+kind+".sh")
	mark := filepath.Join(dir, kind)
	body := "#!/bin/sh\ncat > /dev/null\n[ -e '" + mark + "' ] && exit 0\ntouch '" + mark + "'\n" +
		"echo 'agentkit-rewake-" + kind + ": a test hook of the session owner; " + say + "' >&2\nexit 2\n"
	require.NoError(t, os.WriteFile(path, []byte(body), 0o700)) //nolint:gosec // a test hook

	return path
}

// waitHook waits for the first input of the hooks in dir that ok takes.
func waitHook(t *testing.T, w *tuiWindow, dir, what string, ok func(claude.HookInput) bool) claude.HookInput {
	t.Helper()
	var got claude.HookInput
	w.waitFor(2*time.Minute, what, func() bool {
		if trustDialog(w) {
			return false
		}
		for _, in := range readDumps(t, dir, claude.ReadHook) {
			if ok(in) {
				got = in

				return true
			}
		}

		return false
	})

	return got
}

// hooksOf are the inputs of event in dir, in the order they came.
func hooksOf(t *testing.T, dir string, event claude.HookEvent) []claude.HookInput {
	t.Helper()

	return slices.DeleteFunc(readDumps(t, dir, claude.ReadHook), func(in claude.HookInput) bool { return in.Event != event })
}

// lastHook is the last input of event in dir.
func lastHook(t *testing.T, dir string, event claude.HookEvent) claude.HookInput {
	t.Helper()

	return lastWhere(t, dir, func(in claude.HookInput) bool { return in.Event == event })
}

// lastWhere is the last input in dir that ok takes.
func lastWhere(t *testing.T, dir string, ok func(claude.HookInput) bool) claude.HookInput {
	t.Helper()
	ins := slices.DeleteFunc(readDumps(t, dir, claude.ReadHook), func(in claude.HookInput) bool { return !ok(in) })
	require.NotEmpty(t, ins)

	return ins[len(ins)-1]
}

// menuLine is the rest of a line of a menu after its cursor: "1. Yes".
var menuLine = regexp.MustCompile(`^\s*\d\. `)

// inputReady waits for the input line of the TUI: the line the cursor starts
// that is not a choice of a menu. The SessionStart hooks run before it is
// drawn, and keys that come before it are lost.
func inputReady(w *tuiWindow) {
	w.t.Helper()
	w.waitFor(time.Minute, "the input line", func() bool {
		for line := range strings.Lines(w.screen()) {
			if rest, ok := strings.CutPrefix(line, "❯"); ok && !menuLine.MatchString(rest) {
				return true
			}
		}

		return false
	})
}

// menuNumber is the number of the line of a menu on the screen with label, as
// the TUI takes it for a key; empty while there is none.
func menuNumber(screen, label string) string {
	m := regexp.MustCompile(`(?m)^\s*(?:❯\s*)?(\d)\. ` + regexp.QuoteMeta(label) + `\s*$`).FindStringSubmatch(screen)
	if m == nil {
		return ""
	}

	return m[1]
}
