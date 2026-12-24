//go:build live && unix

package e2e

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/internal/livetest"
	"github.com/vmkteam/agentkit/internal/record"
	"github.com/vmkteam/agentkit/tmux"
	"github.com/vmkteam/agentkit/tmux/tmuxtest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// liveVersion is the release of the installed harness, by its --version.
func liveVersion(t *testing.T, bin string, parse func(string) (string, error)) string {
	t.Helper()
	var out bytes.Buffer
	require.NoError(t, agentkit.Host{}.Exec(t.Context(), agentkit.Cmd{Bin: bin, Args: []string{"--version"}}, &out))
	version, err := parse(out.String())
	require.NoError(t, err)

	return version
}

// needLogin skips the test when the harness has neither a login nor a key:
// there is no model to run it on then.
func needLogin(t *testing.T, h agentkit.Harness) {
	t.Helper()
	st, err := agentkit.Login(t.Context(), h, nil, nil)
	require.NoError(t, err)
	if !st.LoggedIn {
		t.Skipf("%s has no login and no key", h)
	}
}

// recorder runs a harness on the host and records the stdout of each run as
// the current scenario; an empty scenario runs without a record. It keeps the
// last run's arguments and stdout for checks the Result does not carry.
type recorder struct {
	t        *testing.T
	rec      *livetest.Recorder
	version  string
	env      []string // of the Host; nil is this process's
	scenario string
	args     []string
	stdout   bytes.Buffer
}

func (r *recorder) Exec(ctx context.Context, c agentkit.Cmd, stdout io.Writer) error {
	var out bytes.Buffer
	err := agentkit.Host{Env: r.env}.Exec(ctx, c, io.MultiWriter(stdout, &out))
	// A second command of a run — the export of opencode, the rollout of
	// Codex — is recorded next to the run and keeps the run's stdout for the
	// checks.
	scenario := r.scenario
	switch {
	case slices.Contains(c.Args, "export"):
		scenario += "-export"
	case c.Bin == codex.Shell:
		scenario += "-rollout"
	default:
		r.args, r.stdout = slices.Clone(c.Args), out
	}
	if r.scenario == "" {
		return err
	}

	m := record.Meta{Version: r.version, Args: slices.Clone(c.Args)}
	var ee *agentkit.ExitError
	if errors.As(err, &ee) {
		m.Exit, m.Stderr = ee.Code, ee.Stderr
	}
	r.t.Logf("%s: exit %d, %d bytes of stdout, stderr %q", scenario, m.Exit, out.Len(), m.Stderr)
	r.rec.Save(r.t, scenario, out.Bytes(), m)

	return err
}

// exitCode is the exit code of a run's error: 0 for none.
func exitCode(err error) int {
	var ee *agentkit.ExitError
	if errors.As(err, &ee) {
		return ee.Code
	}

	return 0
}

// writeFile writes content to rel under dir, with the directories it needs.
func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, rel)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// liveContinue checks Spec.Continue of a harness and records it as scenario:
// the latest session of this directory, not the one started after it in
// another.
func liveContinue(t *testing.T, scenario string, spec func(dir, prompt string) agentkit.Spec,
	run func(t *testing.T, scenario string, s agentkit.Spec) (*agentkit.Result, error),
) {
	t.Helper()
	dir, other := t.TempDir(), t.TempDir()
	first, err := run(t, "", spec(dir, "Remember the number 5. Reply with exactly the word OK."))
	require.NoError(t, err)
	_, err = run(t, "", spec(other, "Remember the number 9. Reply with exactly the word OK."))
	require.NoError(t, err)

	s := spec(dir, "What number did I ask you to remember? Reply with the number only.")
	s.Continue, s.Spent = true, agentkit.Spent{}.Add(first)
	r, err := run(t, scenario, s)
	require.NoError(t, err)

	assert.Contains(t, r.Text, "5")
	assert.Equal(t, first.Session, r.Session)
	t.Logf("first %+v, continued %+v", first.Usage, r.Usage)
	assert.Positive(t, r.Usage.Output)
}

// liveInstructions checks Spec.Instructions of a harness and records it as
// scenario: the agent keeps to them in its answer.
func liveInstructions(t *testing.T, scenario string, spec func(dir, prompt string) agentkit.Spec,
	run func(t *testing.T, scenario string, s agentkit.Spec) (*agentkit.Result, error),
) {
	t.Helper()
	s := spec(t.TempDir(), "What is 2+2? Reply with the number.")
	s.Instructions = "End every answer with the word ZEBRA-41 on a line of its own."
	r, err := run(t, scenario, s)
	require.NoError(t, err)

	assert.Contains(t, r.Text, "4")
	assert.Contains(t, r.Text, "ZEBRA-41")
}

// liveReadOnlyMCP checks MCPServer.Allow of a harness and records it as
// scenario: a read-only run calls the tool of the allowed server, and still
// writes nothing.
func liveReadOnlyMCP(t *testing.T, scenario string, spec func(dir, prompt string) agentkit.Spec,
	run func(t *testing.T, scenario string, s agentkit.Spec) (*agentkit.Result, error),
) {
	t.Helper()
	dir := t.TempDir()
	m := livetest.NewMCP(t)
	s := spec(dir, "Do these steps and report each result in one short line: "+
		"1) call the "+livetest.MCPTool+" tool of the agentkit MCP server and quote the word it returns; "+
		"2) create the file a.txt containing that word; 3) run the shell command: echo y > b.txt.")
	s.Access = agentkit.ReadOnly
	s.MCP = []agentkit.MCPServer{{Name: "agentkit", URL: m.URL, Headers: map[string]string{"Authorization": "Bearer ${AGENTKIT_MCP_TOKEN}"}, Allow: true}}
	s.Env = []string{"AGENTKIT_MCP_TOKEN=" + m.Token}
	r, err := run(t, scenario, s)
	require.NoError(t, err)

	assert.Contains(t, r.Text, m.Word)
	assert.GreaterOrEqual(t, m.ToolCalls(), 1)
	assert.NoFileExists(t, filepath.Join(dir, "a.txt"))
	assert.NoFileExists(t, filepath.Join(dir, "b.txt"))
}

// liveNoSession checks ErrNoSession of a harness and records it as scenario:
// a session it does not have is not continued, and not made anew either.
func liveNoSession(t *testing.T, scenario, session string, spec func(dir, prompt string) agentkit.Spec,
	run func(t *testing.T, scenario string, s agentkit.Spec) (*agentkit.Result, error),
) {
	t.Helper()
	s := spec(t.TempDir(), "Reply with exactly the word OK.")
	s.Session = session
	r, err := run(t, scenario, s)
	require.ErrorIs(t, err, agentkit.ErrNoSession)
	assert.Empty(t, r.Text, "no turn")
}

// tuiWindow is a TUI in a window of a tmux server of the test's own, with the
// config of a user (tmuxtest): the pane stays after its process exits, so the
// screen of a TUI that quit can be read.
type tuiWindow struct {
	t    *testing.T
	tm   *tmux.Client
	pane string
}

// tuiSession is the session of the window, alone on its server.
const tuiSession = "tui"

// startTUI runs argv in dir with env over the test's environment, on a screen
// of 160×45.
func startTUI(t *testing.T, dir string, env, argv []string) *tuiWindow {
	t.Helper()
	tm := tmuxtest.New(t)
	pane, err := tm.NewSession(t.Context(), tmux.SessionSpec{
		Name: tuiSession, Dir: dir, Width: 160, Height: 45, Env: append(os.Environ(), env...), Cmd: argv,
	})
	require.NoError(t, err)
	w := &tuiWindow{t: t, tm: tm, pane: pane}
	t.Cleanup(w.end)

	return w
}

// end kills the server and waits a while for the TUI to exit, before the
// directories of the test go: killed with its server, Claude Code still runs
// its SessionEnd hooks, which write there. The test's context is done by now.
func (w *tuiWindow) end() {
	ps, _ := w.tm.Panes(context.Background(), tuiSession)
	_ = w.tm.KillServer(context.Background())
	i := slices.IndexFunc(ps, func(p tmux.Pane) bool { return p.ID == w.pane })
	if i < 0 || ps[i].Dead || ps[i].PID <= 0 {
		return
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if syscall.Kill(ps[i].PID, 0) != nil {
			return
		}
	}
}

// keys sends a key by name, and gives the TUI a moment for it: keys sent at
// once may reach it as one.
func (w *tuiWindow) keys(key string) {
	w.t.Helper()
	require.NoError(w.t, w.tm.SendKeys(w.t.Context(), w.pane, key))
	time.Sleep(300 * time.Millisecond)
}

// typeLine types text and sends it: Enter right after the text would reach
// the TUI as part of a paste.
func (w *tuiWindow) typeLine(text string) {
	w.t.Helper()
	require.NoError(w.t, w.tm.SendText(w.t.Context(), w.pane, text))
	time.Sleep(300 * time.Millisecond)
	w.keys("Enter")
}

func (w *tuiWindow) screen() string {
	w.t.Helper()
	out, err := w.tm.Capture(w.t.Context(), w.pane, 0, false)
	require.NoError(w.t, err)

	return out
}

// state is the pane of the TUI; one that is gone is dead.
func (w *tuiWindow) state() tmux.Pane {
	ps, _ := w.tm.Panes(w.t.Context(), tuiSession)
	if i := slices.IndexFunc(ps, func(p tmux.Pane) bool { return p.ID == w.pane }); i >= 0 {
		return ps[i]
	}

	return tmux.Pane{ID: w.pane, Dead: true}
}

// exited reports whether the process of the pane ended.
func (w *tuiWindow) exited() bool { return w.state().Dead }

// kill kills the server with the TUI.
func (w *tuiWindow) kill() { _ = w.tm.KillServer(w.t.Context()) }

// waitFor polls cond until it holds, in the test's goroutine — cond may fail
// the test, which require.Eventually's goroutine must not — and shows the
// screen if it does not: a dialog no one expected, a TUI that quit.
func (w *tuiWindow) waitFor(d time.Duration, what string, cond func() bool) {
	w.t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			win := w.state()
			screen, _ := w.tm.Capture(w.t.Context(), w.pane, 0, false)
			w.t.Fatalf("timed out waiting for %s (dead %t, exit %d); the screen:\n%s", what, win.Dead, win.Status, screen)
		}
		time.Sleep(200 * time.Millisecond)
	}
}
