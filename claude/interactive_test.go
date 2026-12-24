package claude

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/claude/claudetest"
	"github.com/vmkteam/agentkit/tmux"
	"github.com/vmkteam/agentkit/tmux/tmuxtest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Turns written for the fake TUI, the lines in the form of the records: one
// that waits for an interrupt after its call of a tool, one the TUI exits in
// the middle of.
const (
	toolTurn = `{"type":"assistant","message":{"id":"msg_3","model":"claude-haiku-5-5","role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"sleep 30"}}],"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":5}},"sessionId":"rec-session","uuid":"a3"}
`
	halfTurn = `{"type":"assistant","message":{"id":"msg_4","model":"claude-haiku-5-5","role":"assistant","content":[{"type":"text","text":"Half"}],"stop_reason":"tool_use","usage":{"input_tokens":10,"output_tokens":1}},"sessionId":"rec-session","uuid":"a4"}
`
)

// recorded is a turn of a record of the TUI.
func recorded(t *testing.T, name string) claudetest.TUITurn {
	t.Helper()
	turn, err := claudetest.RecordedTurn(name)
	require.NoError(t, err)

	return turn
}

// withExit is the turn with the TUI exiting after it.
func withExit(turn claudetest.TUITurn, code int) claudetest.TUITurn {
	turn.Exit = code

	return turn
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// interactiveTest is a fake TUI first on PATH, a tmux server of the test's
// own, a working directory and a config directory of Claude Code.
type interactiveTest struct {
	in     Interactive
	fake   *claudetest.Fake
	tm     *tmux.Client
	dir    string
	config string
}

func newInteractiveTest(t *testing.T, tui claudetest.TUI) *interactiveTest {
	t.Helper()
	tm := tmuxtest.New(t)
	it := &interactiveTest{
		in:     Interactive{Tmux: tm, Prefix: "ak-"},
		fake:   claudetest.InstallTUI(t, tui),
		tm:     tm,
		dir:    resolvedTemp(t),
		config: t.TempDir(),
	}

	return it
}

// turn is a Turn in the test's directories.
func (it *interactiveTest) turn(prompt string, exec Exec) Turn {
	return Turn{Exec: exec, Dir: it.dir, Prompt: prompt, Env: []string{ConfigDirEnv + "=" + it.config}}
}

// run runs the turn and reads its lines as a stream.
func (it *interactiveTest) run(ctx context.Context, tr Turn) (*TurnResult, *Stream, error) {
	st := &Stream{}
	tr.OnEntry = st.Entry
	r, err := it.in.Run(ctx, tr)

	return r, st, err
}

func (it *interactiveTest) screen(t *testing.T, pane string) string {
	t.Helper()
	s, err := it.tm.Capture(t.Context(), pane, 0, false)
	require.NoError(t, err)

	return s
}

// transcript is the transcript of session, as Claude Code writes it.
func (it *interactiveTest) transcript(t *testing.T, session string) []byte {
	t.Helper()
	path, err := TranscriptPath(it.config, it.dir, session)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)

	return data
}

// person runs a tmux command of a person on the test's server.
func (it *interactiveTest) person(t *testing.T, args ...string) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), tmux.Bin, append([]string{"-L", it.tm.Socket}, args...)...).CombinedOutput() //nolint:gosec // the test's own server
	require.NoError(t, err, string(out))
}

// wrapTmux puts a tmux first on PATH that runs body, a shell script, before
// it goes on as the real one: $tmux is that one, $d a directory to keep
// marks in.
func wrapTmux(t *testing.T, body string) {
	t.Helper()
	bin, err := exec.LookPath(tmux.Bin)
	require.NoError(t, err)
	dir := t.TempDir()
	script := "#!/bin/sh\ntmux='" + bin + "'\nd='" + dir + "'\n" + body + "\nexec \"$tmux\" \"$@\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, tmux.Bin), []byte(script), 0o700)) //nolint:gosec // an executable is the point
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func resolvedTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)

	return dir
}

func TestInteractive(t *testing.T) {
	t.Run("a fresh turn and the next one in the same window", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		prompt := "First line\tof the prompt.\nSecond, \"quoted\" \\ line."
		r, st, err := it.run(t.Context(), it.turn(prompt, Exec{Model: "claude-haiku-5-5"}))
		require.NoError(t, err)

		assert.Regexp(t, uuidRe, r.Session)
		assert.Equal(t, "ak-"+r.Session, r.Window)
		assert.Regexp(t, `^%\d+$`, r.Pane)
		require.Len(t, r.Entries, 3, "the prompt and the turn")
		assert.Equal(t, prompt, r.Entries[0].Message.Text())
		assert.Positive(t, r.Duration, "as Claude Code counted it")
		assert.Equal(t, "end_turn", r.Stop)
		assert.Equal(t, "PONG", st.Text())
		assert.Equal(t, r.Session, st.Session)
		assert.Equal(t, "claude-haiku-5-5", st.Model)
		assert.Nil(t, st.APIError)

		call := it.fake.Last()
		assert.Equal(t, it.dir, call.Dir)
		assert.Contains(t, call.Args, "--session-id="+r.Session)
		assert.Contains(t, call.Args, "--model=claude-haiku-5-5")
		assert.NotContains(t, call.Args, "-p")

		next, st, err := it.run(t.Context(), it.turn("Second prompt.", Exec{Model: "claude-haiku-5-5", Session: r.Session}))
		require.NoError(t, err)
		assert.Equal(t, r.Pane, next.Pane, "the same window")
		assert.Len(t, it.fake.Calls(), 1, "no second start")
		require.Len(t, next.Entries, 3)
		assert.Equal(t, "Second prompt.", next.Entries[0].Message.Text())
		assert.Equal(t, "PONG", st.Text())

		data := it.transcript(t, r.Session)
		assert.Equal(t, 2, strings.Count(string(data), `"turnOrigin":"human"`), "both turns in one transcript")
	})

	t.Run("a dead window or a closed one goes on with --resume", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{
			withExit(recorded(t, "interactive-ok"), 3), recorded(t, "interactive-ok"),
		}})
		r, _, err := it.run(t.Context(), it.turn("One.", Exec{}))
		require.NoError(t, err, "the turn ended before the TUI exited")
		require.Eventually(t, func() bool {
			ps, werr := it.tm.Panes(t.Context(), r.Window)

			return werr == nil && len(ps) == 1 && ps[0].Dead
		}, 5*time.Second, 50*time.Millisecond)

		// The server may have ended with its only window: pane ids start over.
		_, _, err = it.run(t.Context(), it.turn("Two.", Exec{Session: r.Session}))
		require.NoError(t, err)
		calls := it.fake.Calls()
		require.Len(t, calls, 2, "a new window")
		assert.Contains(t, calls[1].Args, "--resume="+r.Session)
		assert.NotContains(t, calls[1].Args, "--session-id="+r.Session)

		require.NoError(t, it.in.Kill(t.Context(), r.Session))
		_, _, err = it.run(t.Context(), it.turn("Three.", Exec{Session: r.Session}))
		require.NoError(t, err)
		calls = it.fake.Calls()
		require.Len(t, calls, 3)
		assert.Contains(t, calls[2].Args, "--resume="+r.Session)
	})

	t.Run("a turn with other flags starts the window again with --resume", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{
			recorded(t, "interactive-ok"), recorded(t, "interactive-ok"), recorded(t, "interactive-ok"),
		}})
		haiku := Exec{Model: "claude-haiku-5-5"}
		r, _, err := it.run(t.Context(), it.turn("One.", haiku))
		require.NoError(t, err)

		sonnet := Exec{Model: "claude-sonnet-5-5", Session: r.Session}
		next, st, err := it.run(t.Context(), it.turn("Two.", sonnet))
		require.NoError(t, err)
		calls := it.fake.Calls()
		require.Len(t, calls, 2, "a new window")
		assert.Contains(t, calls[1].Args, "--model=claude-sonnet-5-5")
		assert.Contains(t, calls[1].Args, "--resume="+r.Session)
		assert.Equal(t, "PONG", st.Text())
		ps, err := it.tm.Panes(t.Context(), r.Window)
		require.NoError(t, err)
		require.Len(t, ps, 1, "the old window is gone")
		assert.Equal(t, next.Pane, ps[0].ID)

		// A window of an agentkit that did not label its flags.
		it.person(t, "set-option", "-p", "-u", "-t", next.Pane, flagsOption)
		_, _, err = it.run(t.Context(), it.turn("Three.", sonnet))
		require.NoError(t, err)
		assert.Len(t, it.fake.Calls(), 3)

		data := it.transcript(t, r.Session)
		assert.Equal(t, 3, strings.Count(string(data), `"turnOrigin":"human"`), "one transcript")
	})

	t.Run("two directories Claude Code names alike", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		first, other, link := filepath.Join(it.dir, "app-a"), filepath.Join(it.dir, "app_a"), filepath.Join(it.dir, "alias")
		require.NoError(t, os.Mkdir(first, 0o700))
		require.NoError(t, os.Mkdir(other, 0o700))
		require.NoError(t, os.Symlink(first, link))
		in := func(dir, session string) Turn {
			tr := it.turn("One.", Exec{Session: session})
			tr.Dir = dir

			return tr
		}
		r, _, err := it.run(t.Context(), in(first, ""))
		require.NoError(t, err)

		_, _, err = it.run(t.Context(), in(other, r.Session))
		require.ErrorIs(t, err, ErrNoSession, "its window lives")
		require.ErrorContains(t, err, first)
		_, _, err = it.run(t.Context(), in(link, r.Session))
		require.NoError(t, err, "the same directory by a link")
		assert.Len(t, it.fake.Calls(), 1, "the turns are of one window")

		require.NoError(t, it.in.Kill(t.Context(), r.Session))
		_, _, err = it.run(t.Context(), in(other, r.Session))
		require.ErrorIs(t, err, ErrNoSession, "its window is closed")
		_, _, err = it.run(t.Context(), in(first, r.Session))
		require.NoError(t, err)
		assert.Len(t, it.fake.Calls(), 2)
	})

	t.Run("a window without a turn yet starts again in the other directory", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{AskTrust: true, Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		first, other := filepath.Join(it.dir, "app-a"), filepath.Join(it.dir, "app_a")
		require.NoError(t, os.Mkdir(first, 0o700))
		require.NoError(t, os.Mkdir(other, 0o700))
		tr := it.turn("One.", Exec{})
		tr.Dir = first
		r, _, err := it.run(t.Context(), tr)
		require.ErrorIs(t, err, ErrNotTrusted)

		tr.Dir, tr.Exec.Session, it.in.TrustDir = other, r.Session, true
		_, _, err = it.run(t.Context(), tr)
		require.NoError(t, err)
		assert.Equal(t, other, it.fake.Last().Dir)
	})

	t.Run("a directory with a tab, and one the model left", func(t *testing.T) {
		moved := recorded(t, "interactive-ok")
		moved.Lines = regexp.MustCompile(`"cwd":"[^"]*"`).ReplaceAll(moved.Lines, []byte(`"cwd":"/elsewhere"`))
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{moved}})
		tr := it.turn("One.", Exec{})
		tr.Dir = filepath.Join(it.dir, "a\tb")
		require.NoError(t, os.Mkdir(tr.Dir, 0o700))
		for range 2 {
			r, _, err := it.run(t.Context(), tr)
			require.NoError(t, err)
			tr.Exec.Session = r.Session
		}
		assert.Len(t, it.fake.Calls(), 1)
	})

	t.Run("a window of the session is found by its transcript: not of another directory, not a person's", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		r, _, err := it.run(t.Context(), it.turn("One.", Exec{}))
		require.NoError(t, err)
		elsewhere := it.turn("Two.", Exec{Session: r.Session})
		elsewhere.Dir = resolvedTemp(t)
		_, _, err = it.run(t.Context(), elsewhere)
		require.ErrorContains(t, err, "another directory or config")

		// A person made a window of the session and closed Claude Code's.
		_, err = it.tm.NewWindow(t.Context(), r.Window, tmux.WindowSpec{Cmd: []string{"sleep", "60"}})
		require.NoError(t, err)
		require.NoError(t, it.tm.KillWindow(t.Context(), r.Pane))
		_, _, err = it.run(t.Context(), it.turn("Two.", Exec{Session: r.Session}))
		require.ErrorIs(t, err, ErrNoPane)
		assert.Len(t, it.fake.Calls(), 1)
	})

	t.Run("a person's pane before Claude Code's gets nothing: the turns go on in hers", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		r, _, err := it.run(t.Context(), it.turn("One.", Exec{}))
		require.NoError(t, err)
		typed := filepath.Join(t.TempDir(), "typed")
		it.person(t, "split-window", "-b", "-t", r.Pane, "cat > "+typed)

		next, st, err := it.run(t.Context(), it.turn("Two.", Exec{Session: r.Session}))
		require.NoError(t, err)
		assert.Equal(t, r.Pane, next.Pane)
		assert.Equal(t, "PONG", st.Text())

		// Claude Code's pane closed, the person's stays: no turn into it.
		it.person(t, "kill-pane", "-t", r.Pane)
		_, _, err = it.run(t.Context(), it.turn("Three.", Exec{Session: r.Session}))
		require.ErrorIs(t, err, ErrNoPane)
		data, err := os.ReadFile(typed)
		require.NoError(t, err)
		assert.Empty(t, string(data))
	})

	t.Run("a prompt a going turn took in from the queue is the turn's", func(t *testing.T) {
		queued := recorded(t, "interactive-ok")
		queued.Queued, queued.QueuedFor = true, 3*time.Second
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{queued}})
		it.in.Stall = time.Second // under the wait in the queue: a turn may run a command for long
		r, st, err := it.run(t.Context(), it.turn("One.\n\"Two\".", Exec{}))
		require.NoError(t, err)
		require.Len(t, r.Entries, 3)
		assert.Equal(t, "queued_command", r.Entries[0].Attachment.Type)
		assert.Equal(t, "end_turn", r.Stop)
		assert.Equal(t, "PONG", st.Text())
	})

	t.Run("a turn that ended while the pane was looked at is not lost with the TUI", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{withExit(recorded(t, "interactive-ok"), 0), withExit(recorded(t, "interactive-ok"), 3)}})
		r, _, err := it.run(t.Context(), it.turn("One.", Exec{}))
		require.NoError(t, err)
		// The Enter of the next prompt gets in with the check of the pane, and
		// the TUI writes its turn and exits before the check is answered.
		wrapTmux(t, `case " $* " in
*" -- Enter "*) printf '%s\n' "$*" > "$d/enter"; exit ;;
*" list-panes "*)
	if [ -f "$d/enter" ]; then
		rm "$d/enter"
		"$tmux" -u -L `+it.tm.Socket+` send-keys -t `+r.Pane+` Enter
		sleep 1
	fi ;;
esac`)
		next, st, err := it.run(t.Context(), it.turn("Two.", Exec{Session: r.Session}))
		require.NoError(t, err)
		assert.Len(t, next.Entries, 3)
		assert.Equal(t, "PONG", st.Text())
	})

	t.Run("a dialog in place of the input line gets no key: ErrNotReady, the next turn goes on once it is answered", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{
			Dialog: " Resume from summary?\n\n ❯ 1. Resume from summary (recommended)\n   2. Resume full session as-is\n",
			Turns:  []claudetest.TUITurn{recorded(t, "interactive-ok")},
		})
		// Allow the fake TUI time to start under concurrent package tests.
		it.in.Ready = 3 * time.Second
		r, _, err := it.run(t.Context(), it.turn("One.", Exec{}))
		require.ErrorIs(t, err, ErrNotReady)
		require.ErrorContains(t, err, "2. Resume full session as-is")
		require.NotNil(t, r)
		assert.NoFileExists(t, filepath.Join(it.fake.Dir(), "dialog-answered"))

		it.person(t, "send-keys", "-t", r.Pane, "Enter")
		next, _, err := it.run(t.Context(), it.turn("One.", Exec{Session: r.Session}))
		require.NoError(t, err)
		assert.Equal(t, r.Pane, next.Pane)
	})

	t.Run("a directory named as the footer is asked about as any other", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{AskTrust: true, Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		it.dir = filepath.Join(it.dir, modeFooter+" bypass")
		require.NoError(t, os.Mkdir(it.dir, 0o750))
		_, _, err := it.run(t.Context(), it.turn("One.", Exec{}))
		require.ErrorIs(t, err, ErrNotTrusted)
	})

	t.Run("instructions as long as a spec may have", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		long := strings.Repeat("Keep to the style of the file. ", 100<<10/31)
		_, _, err := it.run(t.Context(), it.turn("One.", Exec{Instructions: long}))
		require.NoError(t, err)
		assert.Contains(t, it.fake.Last().Args, "--append-system-prompt="+long)
	})

	t.Run("no claude in the PATH of the window: said before one, no result", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{})
		tr := it.turn("One.", Exec{})
		tr.Env = append(tr.Env, "PATH="+t.TempDir())
		r, _, err := it.run(t.Context(), tr)
		require.ErrorIs(t, err, exec.ErrNotFound)
		require.ErrorContains(t, err, "claude")
		assert.Nil(t, r)
		_, err = it.tm.Sessions(t.Context())
		require.ErrorIs(t, err, tmux.ErrNoServer, "no window made")
	})

	t.Run("the launcher starts the server", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		it.in.Launcher = []string{"env", "AGENTKIT_LAUNCHED=1"}
		_, _, err := it.run(t.Context(), it.turn("One.", Exec{}))
		require.NoError(t, err)
		it.person(t, "show-environment", "-g", "AGENTKIT_LAUNCHED")
	})

	t.Run("a TUI that exits mid-turn", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{{Lines: []byte(halfTurn), Exit: 2}}})
		r, st, err := it.run(t.Context(), it.turn("One.", Exec{}))
		require.ErrorIs(t, err, ErrExited)
		assert.Contains(t, err.Error(), "with 2: fake claude: exit 2")
		require.NotNil(t, r)
		assert.Len(t, r.Entries, 2, "the lines before the exit")
		assert.Equal(t, "Half", st.Text())
	})

	t.Run("a directory not trusted: the question stays, the next turn with TrustDir answers it", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{AskTrust: true, Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		r, _, err := it.run(t.Context(), it.turn("One.", Exec{}))
		require.ErrorIs(t, err, ErrNotTrusted)
		require.NotNil(t, r, "the window is there for a person")
		assert.Contains(t, it.screen(t, r.Pane), "Yes, I trust this folder")
		assert.NoFileExists(t, filepath.Join(it.fake.Dir(), "trusted"))

		it.in.TrustDir = true
		next, _, err := it.run(t.Context(), it.turn("One.", Exec{Session: r.Session}))
		require.NoError(t, err)
		assert.Equal(t, r.Pane, next.Pane, "the same window, the question answered")
		trusted, err := os.ReadFile(filepath.Join(it.fake.Dir(), "trusted"))
		require.NoError(t, err)
		assert.Equal(t, it.dir+"\n", string(trusted))
		assert.Len(t, it.fake.Calls(), 1)

		// The conversation on the screen quotes the question: no question.
		it.in.TrustDir = false
		quoting := "Answer " + trustYes + " or " + trustNo + "?"
		_, _, err = it.run(t.Context(), it.turn(quoting, Exec{Session: r.Session}))
		require.NoError(t, err)
		_, _, err = it.run(t.Context(), it.turn("Three.", Exec{Session: r.Session}))
		require.NoError(t, err, "the input line comes before the question")
	})

	t.Run("a failed API call ends the turn", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{recorded(t, "interactive-bad-model")}})
		r, st, err := it.run(t.Context(), it.turn("One.", Exec{Model: "claude-bogus-9"}))
		require.NoError(t, err, "the failure is in the lines")
		assert.Zero(t, r.Duration)
		require.NotNil(t, st.APIError)
		assert.Equal(t, "model_not_found", st.APIError.Kind)
		assert.Equal(t, 404, st.APIError.Status)
		assert.Equal(t, "not_found_error", st.APIError.Type)
		assert.Contains(t, st.APIError.Message, "claude-bogus-9")
		assert.Equal(t, "model_not_found", r.Stop)
		assert.Empty(t, st.Text(), "a failure is not the agent's text")
		assert.Empty(t, st.Messages(), "a synthetic answer cost nothing")
	})

	t.Run("a cancel interrupts the turn with Escape and the window stays", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{{Lines: []byte(toolTurn), Hang: true}, recorded(t, "interactive-ok")}})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var events []Event
		st := &Stream{OnEvent: func(e Event) { events = append(events, e) }}
		tr := it.turn("Run sleep 30.", Exec{})
		tr.OnEntry = func(e Entry) {
			st.Entry(e)
			if e.Type == lineAssistant {
				cancel()
			}
		}
		r, err := it.in.Run(ctx, tr)
		require.ErrorIs(t, err, context.Canceled)
		require.NotNil(t, r)
		assert.Equal(t, "interrupted", r.Stop)
		require.Len(t, r.Entries, 3)
		assert.Equal(t, "[Request interrupted by user]", r.Entries[2].Message.Text())
		assert.True(t, slices.ContainsFunc(events, func(e Event) bool { return e.Kind == EventTool && e.Detail == "sleep 30" }))

		next, _, err := it.run(t.Context(), it.turn("Again.", Exec{Session: r.Session}))
		require.NoError(t, err)
		assert.Equal(t, r.Pane, next.Pane)
	})

	t.Run("a prompt the TUI does not take stalls; the next turn clears it", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{{Ignore: true}, recorded(t, "interactive-ok")}})
		it.in.Stall = time.Second
		r, _, err := it.run(t.Context(), it.turn("One.", Exec{}))
		require.ErrorIs(t, err, ErrStalled)
		require.NotNil(t, r)
		assert.Empty(t, r.Entries)
		assert.Contains(t, it.screen(t, r.Pane), cursor+" One.", "in the input line")

		next, _, err := it.run(t.Context(), it.turn("Two.", Exec{Session: r.Session}))
		require.NoError(t, err)
		assert.Equal(t, "Two.", next.Entries[0].Message.Text(), "not joined to the one before")
	})

	t.Run("a prompt that starts with ! is no shell command, whatever a paste would drop before it", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		var session string
		for _, prompt := range []string{"!important: say PONG", "\x1b!important: say PONG", "\x00\x1b\x7f!important: say PONG", "\u009b!important: say PONG"} {
			r, _, err := it.run(t.Context(), it.turn(prompt, Exec{Session: session}))
			require.NoError(t, err, "%q", prompt)
			assert.Equal(t, " !important: say PONG", r.Entries[0].Message.Text(), "%q: after a space", prompt)
			session = r.Session
		}
	})

	t.Run("an Enter the TUI dropped goes again", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{DropEnters: 1, Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		r, _, err := it.run(t.Context(), it.turn("One.", Exec{}))
		require.NoError(t, err)
		assert.Equal(t, "One.", r.Entries[0].Message.Text())
	})

	t.Run("the window has the environment given, not the server's", func(t *testing.T) {
		t.Setenv("AGENTKIT_SERVER_SECRET", "leak") // the tmux server starts with it
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		tr := it.turn("One.", Exec{Options: Options{NoMemory: true}})
		tr.Environ = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "AGENTKIT_BASE=1", "AGENTKIT_OVER=base"}
		tr.Env = append(tr.Env, "AGENTKIT_OVER=env", "DISABLE_TELEMETRY=0")
		_, _, err := it.run(t.Context(), tr)
		require.NoError(t, err)

		call := it.fake.Last()
		for key, want := range map[string]string{
			"AGENTKIT_BASE": "1", "AGENTKIT_OVER": "env", ConfigDirEnv: it.config,
			"CLAUDE_CODE_DISABLE_AUTO_MEMORY": "1", "DISABLE_TELEMETRY": "1",
		} {
			v, _ := call.Getenv(key)
			assert.Equal(t, want, v, key)
		}
		_, leaked := call.Getenv("AGENTKIT_SERVER_SECRET")
		assert.False(t, leaked, "the tmux server's environment stays out")
	})

	t.Run("a session to continue that is nowhere", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{})
		r, _, err := it.run(t.Context(), it.turn("One.", Exec{Session: newSessionID()}))
		require.ErrorIs(t, err, ErrNoSession)
		assert.Nil(t, r)
		assert.Empty(t, it.fake.Calls())
	})

	t.Run("what a window cannot do is refused before it", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{})
		for name, tr := range map[string]Turn{
			"no prompt":    it.turn(" \n", Exec{}),
			"continue":     it.turn("One.", Exec{Continue: true}),
			"max turns":    it.turn("One.", Exec{Options: Options{MaxTurns: 3}}),
			"a command":    it.turn("/compact", Exec{}),
			"one indented": it.turn("\n \t/cost", Exec{}), // the TUI takes it for one all the same
			"a hidden one": it.turn("\x1b/compact", Exec{}),
			"controls":     it.turn("\x1b\x00", Exec{}),
			"an access":    it.turn("One.", Exec{Access: "readonly"}),
			"a flag as id": it.turn("One.", Exec{Session: "--dangerously-skip-permissions"}),
			"not a UUID":   it.turn("One.", Exec{Session: "abc"}),
		} {
			r, err := it.in.Run(t.Context(), tr)
			require.Error(t, err, name)
			assert.Nil(t, r, name)
		}
		assert.Empty(t, it.fake.Calls())
		_, err := it.tm.Sessions(t.Context())
		require.ErrorIs(t, err, tmux.ErrNoServer, "no window made")
	})

	t.Run("Kill and KillAll go by the prefix", func(t *testing.T) {
		it := newInteractiveTest(t, claudetest.TUI{Turns: []claudetest.TUITurn{recorded(t, "interactive-ok")}})
		a, _, err := it.run(t.Context(), it.turn("One.", Exec{}))
		require.NoError(t, err)
		b, _, err := it.run(t.Context(), it.turn("Two.", Exec{}))
		require.NoError(t, err)
		other := Interactive{Tmux: it.tm, Prefix: "other-"}
		require.NoError(t, other.Kill(t.Context(), a.Session), "another prefix: not its window")
		require.NoError(t, it.in.Kill(t.Context(), newSessionID()), "a session without a window")
		require.ErrorIs(t, it.in.Kill(t.Context(), "notes"), ErrSessionID)
		_, err = it.tm.NewSession(t.Context(), tmux.SessionSpec{Name: "ak-notes", Cmd: []string{"sleep", "60"}})
		require.NoError(t, err, "a person's session of the prefix")

		killed, err := it.in.KillAll(t.Context())
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{a.Session, b.Session}, killed)
		killed, err = it.in.KillAll(t.Context())
		require.NoError(t, err)
		assert.Empty(t, killed)
		ok, err := it.tm.HasSession(t.Context(), "ak-notes")
		require.NoError(t, err)
		assert.True(t, ok, "a session of the prefix without an id stays")
	})
}

// TestInteractiveNoTmux is a turn on a system without tmux: an error that
// says so, and no result of a turn that did not begin.
func TestInteractiveNoTmux(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv(ConfigDirEnv, t.TempDir())
	r, err := Interactive{}.Run(t.Context(), Turn{Dir: t.TempDir(), Prompt: "Hello."})
	require.ErrorIs(t, err, exec.ErrNotFound)
	require.ErrorContains(t, err, "tmux")
	assert.Nil(t, r)
}

func TestInteractiveArgs(t *testing.T) {
	const id = "5d4e5a41-bdfd-4844-90ad-498315567e4b"
	bypass := "--permission-mode=bypassPermissions"
	settings := `--settings={"attribution":{"commit":"","pr":""},"includeCoAuthoredBy":false,"skipDangerousModePermissionPrompt":true}`
	denied := "--disallowedTools=AskUserQuestion,ExitPlanMode"
	tests := []struct {
		name    string
		exec    Exec
		session string
		want    []string
	}{
		{"fresh", Exec{}, "--session-id=" + id, []string{"--session-id=" + id, bypass, denied, settings, "--strict-mcp-config"}},
		{"continued, with a model and effort", Exec{Model: "claude-haiku-5-5", Effort: "low", Session: id}, "--resume=" + id,
			[]string{"--model=claude-haiku-5-5", "--effort=low", "--resume=" + id, bypass, denied, settings, "--strict-mcp-config"}},
		{"read only", Exec{Access: ReadOnly}, "--session-id=" + id,
			[]string{"--session-id=" + id, "--restricted", "--permission-mode=dontAsk", "--tools=Read,Glob,Grep,Agent,Skill,ToolSearch",
				"--disallowedTools=Edit,Write,NotebookEdit,Bash,PowerShell,AskUserQuestion,ExitPlanMode", settings, "--strict-mcp-config"}},
		{"isolated, signed", Exec{Isolated: true, Attribution: true}, "--session-id=" + id,
			[]string{"--session-id=" + id, bypass, denied, "--setting-sources=", `--settings={"skipDangerousModePermissionPrompt":true}`, "--strict-mcp-config"}},
		{"MCP", Exec{MCP: []MCPServer{{Name: "docs", URL: "http://127.0.0.1:8080/mcp"}}},
			"--session-id=" + id,
			[]string{"--session-id=" + id, bypass, denied, settings, "--strict-mcp-config",
				`--mcp-config={"mcpServers":{"docs":{"type":"http","url":"http://127.0.0.1:8080/mcp"}}}`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.exec.flags(tt.session, true))
		})
	}
}

// TestFlagsLabel: a window starts again for what its start depends on — the
// flags and the variables of Exec, the directory — and not for the session.
func TestFlagsLabel(t *testing.T) {
	base := Exec{Model: "claude-haiku-5-5"}
	label := flagsLabel(base, "/app-a")
	tests := []struct {
		name string
		exec Exec
		same bool
	}{
		{"the same", Exec{Model: "claude-haiku-5-5"}, true},
		{"the session", Exec{Model: "claude-haiku-5-5", Session: "5d4e5a41-bdfd-4844-90ad-498315567e4b"}, true},
		{"a model", Exec{Model: "claude-sonnet-5-5"}, false},
		{"memory, a variable", Exec{Model: "claude-haiku-5-5", Options: Options{NoMemory: true}}, false},
		{"telemetry, a variable", Exec{Model: "claude-haiku-5-5", Telemetry: true}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.same, flagsLabel(tt.exec, "/app-a") == label)
		})
	}
	assert.NotEqual(t, label, flagsLabel(base, "/app_a"), "the directory")
}

// TestInteractiveRecords reads the turns of the live TUI as Run reads them:
// from the prompt to the line that ends the turn — its duration, an
// interrupt, a failed call — and through a Stream.
func TestInteractiveRecords(t *testing.T) {
	type want struct {
		text, stop          string
		tool                bool
		failed, hasDuration bool
	}
	wants := map[string]want{
		"interactive-ok":        {text: "PONG", stop: "end_turn", hasDuration: true},
		"interactive-tool":      {text: "DONE", stop: "end_turn", tool: true, hasDuration: true},
		"interactive-cancel":    {stop: "interrupted", tool: true},
		"interactive-bad-model": {stop: "model_not_found", failed: true},
	}
	for name, w := range wants {
		t.Run(name, func(t *testing.T) {
			data, err := claudetest.ReadFile("transcript/" + name + ".jsonl")
			require.NoError(t, err)
			entries, err := ReadTranscript(bytes.NewReader(data))
			require.NoError(t, err)

			var events []Event
			st := &Stream{OnEvent: func(e Event) { events = append(events, e) }}
			r := &TurnResult{}
			tl := &turnTail{r: r, onEntry: st.Entry}
			for _, e := range slices.Backward(entries) {
				if text, ok := promptOf(e); ok {
					tl.prompt = promptText(text) // the first one's in the end
				}
			}
			for _, e := range entries {
				tl.entry(e)
			}
			assert.True(t, tl.prompted, "the prompt opens the record")
			assert.True(t, tl.ended, "the turn ends")
			assert.Len(t, r.Entries, len(entries), "a record is one turn")
			assert.Equal(t, w.stop, r.Stop)
			assert.Equal(t, w.hasDuration, r.Duration > 0)
			assert.Equal(t, w.failed, st.APIError != nil)
			assert.Equal(t, w.text, st.Text())
			assert.Equal(t, w.tool, slices.ContainsFunc(events, func(e Event) bool { return e.Kind == EventTool }))
			assert.NotEmpty(t, st.Session)
			if !w.failed {
				assert.Equal(t, "claude-haiku-5-5", st.Model)
				assert.NotEmpty(t, st.Messages())
			}
		})
	}
}

// TestInteractiveQueuedRecord reads the turn of a prompt a live TUI queued
// while another went: from the attachment that brought it to the model.
func TestInteractiveQueuedRecord(t *testing.T) {
	data, err := claudetest.ReadFile("transcript/tui-queued.jsonl")
	require.NoError(t, err)
	entries, err := ReadTranscript(bytes.NewReader(data))
	require.NoError(t, err)

	st, r := &Stream{}, &TurnResult{}
	tl := &turnTail{r: r, onEntry: st.Entry, prompt: "Also reply with the word QUEUED."}
	for _, e := range entries {
		tl.entry(e)
	}
	assert.True(t, tl.ended)
	require.Len(t, r.Entries, 3, "the prompt, the answer, the end of the turn")
	assert.Equal(t, "attachment", r.Entries[0].Type)
	assert.Equal(t, "end_turn", r.Stop)
	assert.Contains(t, st.Text(), "QUEUED")
}

// TestTurnTailQueue follows the queue: a prompt behind another's waits on when
// that one is taken.
func TestTurnTailQueue(t *testing.T) {
	op := func(operation, content string) Entry {
		return Entry{Type: "queue-operation", Operation: operation, Content: content}
	}
	tl := &turnTail{r: &TurnResult{}, prompt: "Ours."}
	for i, step := range []struct {
		e    Entry
		want bool
	}{
		{op("enqueue", "Theirs."), false},
		{op("enqueue", "Ours."), true},
		{op("dequeue", ""), true},
		{op("remove", "Another."), true},
		{op("remove", "Ours."), false},
		{op("dequeue", ""), false},
	} {
		tl.entry(step.e)
		assert.Equal(t, step.want, slices.Contains(tl.waiting, tl.prompt), i)
	}
}

// TestTurnTail reads lines a turn may meet in a transcript.
func TestTurnTail(t *testing.T) {
	const (
		prompt = "Do the task.\n\tIn two lines."
		ours   = `{"type":"user","message":{"role":"user","content":"Do the task.\n\tIn two lines."},"turnOrigin":"human","sessionId":"s"}`
		answer = `{"type":"assistant","message":{"id":"m1","model":"claude-haiku-5-5","role":"assistant","content":[{"type":"text","text":"Done."}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":1}},"sessionId":"s"}`
		end    = `{"type":"system","subtype":"turn_duration","durationMs":1200,"sessionId":"s"}`
	)
	tests := []struct {
		name    string
		lines   []string
		entries int
		stop    string
		ended   bool
		other   string
	}{
		{"a prompt that is not this one, with its turn, comes first", []string{
			`{"type":"user","message":{"role":"user","content":"An earlier prompt."},"turnOrigin":"human","sessionId":"s"}`,
			`{"type":"assistant","message":{"id":"m0","model":"claude-haiku-5-5","role":"assistant","content":[{"type":"text","text":"Earlier."}],"stop_reason":"end_turn"},"sessionId":"s"}`,
			end, ours, answer, end,
		}, 3, "end_turn", true, "An earlier prompt."},
		{"a long paste is wrapped and its tabs are spaces", []string{
			`{"type":"user","message":{"role":"user","content":"\n\n<pasted_content id=\"ab12\">\nDo the task.\n    In two lines.\n</pasted_content id=\"ab12\">\n"},"turnOrigin":"human","sessionId":"s"}`,
			answer, end,
		}, 3, "end_turn", true, ""},
		{"a person's prompt that reads as an interrupt is no interrupt", []string{
			ours,
			`{"type":"user","message":{"role":"user","content":"[Request interrupted by user] was the last line"},"turnOrigin":"human","sessionId":"s"}`,
		}, 2, "", false, ""},
		{"a failed call flagged by isApiErrorMessage alone ends the turn", []string{
			ours,
			`{"type":"assistant","message":{"id":"x","model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"API Error: overloaded"}]},"isApiErrorMessage":true,"sessionId":"s"}`,
		}, 2, "api_error", true, ""},
		{"lines after the end are not the turn's", []string{ours, answer, end, answer}, 3, "end_turn", true, ""},
		{"a subagent started async: the transcript's toolUseResult says so", []string{
			ours,
			`{"type":"assistant","message":{"id":"m2","model":"claude-haiku-5-5","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Agent","input":{"prompt":"look"}}],"stop_reason":"tool_use"},"sessionId":"s"}`,
			`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"Async agent launched"}]},"toolUseResult":{"isAsync":true,"agentId":"a1"},"sessionId":"s"}`,
			answer, end,
		}, 5, "end_turn", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entries, err := ReadTranscript(strings.NewReader(strings.Join(tt.lines, "\n") + "\n"))
			require.NoError(t, err)
			r := &TurnResult{}
			var background []bool
			st := &Stream{OnEvent: func(e Event) {
				if e.Kind == EventToolResult {
					background = append(background, e.Background)
				}
			}}
			tl := &turnTail{r: r, onEntry: st.Entry, prompt: promptText(pasted(prompt))}
			for _, e := range entries {
				tl.entry(e)
			}
			if strings.Contains(tt.name, "async") {
				assert.Equal(t, []bool{true}, background)
			}
			assert.Len(t, r.Entries, tt.entries)
			assert.Equal(t, tt.stop, r.Stop)
			assert.Equal(t, tt.ended, tl.ended)
			assert.Equal(t, tt.other, tl.other)
			if tt.stop == "api_error" {
				require.NotNil(t, st.APIError, "the stream reads the failure as the turn does")
				assert.Equal(t, "API Error: overloaded", st.APIError.Message)
			}
		})
	}
}

// TestInputText reads the input line of screens of the TUI 2.1.346: a space
// after the cursor is U+00A0 there.
func TestInputText(t *testing.T) {
	rule := strings.Repeat("─", 20)
	footer := "  ⏵⏵ bypass permissions on (shift+tab to cycle)"
	tests := []struct {
		name, screen, want string
	}{
		{"empty", rule + "\n❯\u00a0\n" + rule + "\n" + footer, ""},
		{"a prompt of the conversation above an empty one", "❯\u00a0Earlier prompt\n\n  answer\n" + rule + "\n❯\u00a0\n" + rule + "\n" + footer, ""},
		{"text of lines", rule + "\n❯\u00a0first line\n  second line\n" + rule + "\n" + footer, "first line\n  second line"},
		{"a long paste", rule + "\n❯\u00a0[Pasted text #1 +14 lines]\n" + rule + "\n" + footer, "[Pasted text #1 +14 lines]"},
		{"no input line", "Loading", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, inputText(tt.screen))
		})
	}
}

// TestReadyScreen tells the input line from a dialog.
func TestReadyScreen(t *testing.T) {
	rule := strings.Repeat("─", 20)
	tests := []struct {
		name, screen string
		want         bool
	}{
		{"bypass", rule + "\n❯\u00a0\n" + rule + "\n  ⏵⏵ bypass permissions on (shift+tab to cycle)", true},
		{"another mode a person switched to", "❯\u00a0Earlier\n\n  answer\n" + rule + "\n❯\u00a0two\n  lines\n" + rule + "\n  plan mode on (shift+tab to cycle)", true},
		{"a dialog under the conversation", "❯\u00a0Earlier\n\n" + rule + "\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n", false},
		{"a menu from the first column", rule + "\n Pick one\n\n❯ 1. This\n  2. That\n" + rule + "\n  3. Chat about this\n", false},
		{"nothing yet", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, readyScreen(tt.screen))
		})
	}
}

// TestAlive tells a window that runs from one that exited, and a --resume
// that found no transcript.
func TestAlive(t *testing.T) {
	tm := tmuxtest.New(t)
	ctx := t.Context()
	for _, tt := range []struct {
		name, cmd string
		want      []error
		reason    string
	}{
		{"runs", "exec sleep 60", nil, ""},
		{"exited", "echo boom; exit 3", []error{ErrExited}, "with 3: boom"},
		{"no transcript", "echo 'No conversation found with session ID: x'; exit 1", []error{ErrExited, ErrNoSession}, "No conversation found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			name := "alive-" + strings.ReplaceAll(tt.name, " ", "-")
			pane, err := tm.NewSession(ctx, tmux.SessionSpec{Name: name, PaneOptions: []tmux.Option{{Name: "remain-on-exit", Value: "on"}}, Cmd: []string{"sh", "-c", tt.cmd}})
			require.NoError(t, err)
			r := &TurnResult{Window: name, Pane: pane}
			if tt.want == nil {
				assert.NoError(t, alive(ctx, tm, r))

				return
			}
			require.Eventually(t, func() bool { return alive(ctx, tm, r) != nil }, 5*time.Second, 50*time.Millisecond)
			err = alive(ctx, tm, r)
			for _, w := range tt.want {
				require.ErrorIs(t, err, w)
			}
			assert.Contains(t, err.Error(), tt.reason)
		})
	}
	t.Run("a pane split off before it", func(t *testing.T) {
		pane, err := tm.NewSession(ctx, tmux.SessionSpec{Name: "split", Cmd: []string{"sleep", "60"}})
		require.NoError(t, err)
		out, err := exec.CommandContext(ctx, tmux.Bin, "-L", tm.Socket, "split-window", "-b", "-t", pane, "exit 3").CombinedOutput()
		require.NoError(t, err, string(out))
		assert.NoError(t, alive(ctx, tm, &TurnResult{Window: "split", Pane: pane}))
	})
	require.ErrorIs(t, alive(ctx, tm, &TurnResult{Window: "gone", Pane: "%99"}), ErrExited, "a window that is gone")
}
