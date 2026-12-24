package tmux_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/tmux"
	"github.com/vmkteam/agentkit/tmux/tmuxtest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAtLeast(t *testing.T) {
	cases := []struct {
		v    string
		want bool
	}{
		{"3.8", true},
		{"3.4", true},
		{"3.4a", true},
		{"4.0", true},
		{"3.3a", false},
		{"2.9", false},
		{"next-3.6", true},
		{"next-3.3", false},
		{"3.0-rc5", false},
		{"openbsd-7.4", true},
		{"master", true},
	}
	for _, c := range cases {
		t.Run(c.v, func(t *testing.T) {
			assert.Equal(t, c.want, tmux.AtLeast(c.v, tmux.MinVersion))
		})
	}
}

func TestReason(t *testing.T) {
	cases := []struct {
		name, out, want string
	}{
		{"the last line above tmux's", "start\nlimit reached\n\nPane is dead (status 1, Thu Dec 17 20:24:39 2026)\n", "limit reached"},
		{"nothing but tmux's", "Pane is dead (status 1, Thu Dec 17 20:24:39 2026)\n", ""},
		{"a pane that is not dead", "one\ntwo\n\n", "two"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			assert.Equal(t, c.want, tmux.Reason(c.out))
		})
	}
}

func TestAttachCommand(t *testing.T) {
	c := &tmux.Client{Socket: "own", Config: "/conf"}
	global := []string{"tmux", "-u", "-L", "own", "-f", "/conf"}
	cases := []struct {
		name string
		a    tmux.Attach
		want []string
	}{
		{"read-only, the size of the window stays", tmux.Attach{ReadOnly: true}, []string{"attach-session", "-t", "%3", "-f", "read-only,ignore-size"}},
		{"to work in the window", tmux.Attach{}, []string{"attach-session", "-t", "%3"}},
		{"inside tmux: the person's own client", tmux.Attach{ReadOnly: true, Inside: true}, []string{"switch-client", "-t", "%3"}},
		{"a hint as the next command", tmux.Attach{ReadOnly: true, Hint: "#{prefix} d to leave"},
			[]string{"attach-session", "-t", "%3", "-f", "read-only,ignore-size", ";", "display-message", "-d", "10000", "#{prefix} d to leave"}},
		{"a hint ending with ; is not the end of the command", tmux.Attach{Inside: true, Hint: "ok;"},
			[]string{"switch-client", "-t", "%3", ";", "display-message", "-d", "10000", `ok\;`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, append(slices.Clone(global), tc.want...), c.AttachCommand("%3", tc.a))
		})
	}
	assert.Equal(t, []string{"tmux", "-u", "attach-session", "-t", "%3"}, (&tmux.Client{}).AttachCommand("%3", tmux.Attach{}), "the user's server")
}

// TestClient runs a server of its own with the config of a user that breaks
// a naive order of commands (see tmuxtest). Each subtest has sessions of
// its own.
func TestClient(t *testing.T) {
	t.Setenv("LC_ALL", "C") // as under a launchd agent: without -u tmux breaks the tabs of -F
	// The server starts with the first NewSession and takes the environment
	// of the process: a secret of someone else's.
	t.Setenv("AGENTKIT_SERVER_SECRET", "leak")
	t.Setenv("SSH_AUTH_SOCK", "/agent.sock") // what update-environment copies into a new session
	path := os.Getenv("PATH")
	c := tmuxtest.New(t)
	ctx := t.Context()
	dir := t.TempDir()

	v, verr := tmux.Version(ctx)
	require.NoError(t, verr)
	require.True(t, tmux.AtLeast(v, tmux.MinVersion), "tmux %s", v)

	t.Run("no server has no sessions", func(t *testing.T) {
		_, err := c.Sessions(ctx)
		require.ErrorIs(t, err, tmux.ErrNoServer)
		has, err := c.HasSession(ctx, "agent")
		require.NoError(t, err)
		assert.False(t, has)
		killed, err := c.KillSessions(ctx, "agent")
		require.NoError(t, err)
		assert.Empty(t, killed)
	})

	t.Run("a session lives without a client despite destroy-unattached of the user, with its options", func(t *testing.T) {
		pane, err := c.NewSession(ctx, tmux.SessionSpec{
			Name: "life", Window: "main", Dir: dir, Width: 120, Height: 30,
			Options:     []tmux.Option{{"@owner", "me"}, {"history-limit", "5000"}},
			PaneOptions: []tmux.Option{{"@role", "main"}},
			Cmd:         []string{"sh", "-c", "echo ready; exec sleep 300"},
		})
		require.NoError(t, err)
		waitText(t, c, pane, "ready") // destroy-unattached would have killed it by now

		ss, err := c.Sessions(ctx, "@owner", "@none")
		require.NoError(t, err)
		i := slices.IndexFunc(ss, func(s tmux.Session) bool { return s.Name == "life" })
		require.GreaterOrEqual(t, i, 0)
		assert.Equal(t, map[string]string{"@owner": "me", "@none": ""}, ss[i].Options)
		has, err := c.HasSession(ctx, "life")
		require.NoError(t, err)
		assert.True(t, has)
		has, err = c.HasSession(ctx, "lif")
		require.NoError(t, err)
		assert.False(t, has, "by the whole name")

		w := waitPane(t, c, "life", pane, func(tmux.Pane) bool { return true })
		assert.Equal(t, "main", w.WindowName)
		assert.Regexp(t, `^@\d+$`, w.Window)
		assert.Equal(t, map[string]string{"@role": "main"}, w.Options)
		assert.False(t, w.Dead)
		assert.Positive(t, w.PID)
	})

	t.Run("a window that dies at once: dead, its code and reason, found by id whatever it is renamed to; Start brings it back", func(t *testing.T) {
		_, err := c.NewSession(ctx, tmux.SessionSpec{Name: "dies", Dir: dir, Cmd: []string{"sleep", "300"}})
		require.NoError(t, err)
		pane, err := c.NewWindow(ctx, "dies", tmux.WindowSpec{
			Name: "dev", Dir: dir, PaneOptions: []tmux.Option{{"@role", "dev"}},
			Cmd: []string{"sh", "-c", `printf '\033krenamed\033\\'; echo "$0"; echo boom; exit 3`, "arg with space"},
		})
		require.NoError(t, err)
		w := waitPane(t, c, "dies", pane, func(w tmux.Pane) bool { return w.Dead })
		assert.Equal(t, "dev", w.Options["@role"])
		assert.Equal(t, 3, w.Status)
		assert.WithinDuration(t, time.Now(), w.DeadAt, 5*time.Second)
		out, err := c.Capture(ctx, pane, 10, false)
		require.NoError(t, err)
		assert.Contains(t, out, "arg with space", "a command is a list of arguments, without a shell")
		assert.Equal(t, "boom", tmux.Reason(out))

		require.NoError(t, c.Start(ctx, pane, "", nil, []string{"sh", "-c", `echo "pid=$$"; exec sleep 300`}))
		w = waitPane(t, c, "dies", pane, func(w tmux.Pane) bool { return !w.Dead })
		assert.Equal(t, "dev", w.Options["@role"], "the same window")
		waitText(t, c, pane, "pid="+strconv.Itoa(w.PID))
	})

	t.Run("one argument is a program, not a line for the shell; no command is an error", func(t *testing.T) {
		spaced := filepath.Join(t.TempDir(), "with space")
		require.NoError(t, os.Mkdir(spaced, 0o700))
		prog := filepath.Join(spaced, "say")
		require.NoError(t, os.WriteFile(prog, []byte("#!/bin/sh\necho \"said $#\"\nexec sleep 300\n"), 0o700)) //nolint:gosec // an executable is the point
		pane, err := c.NewSession(ctx, tmux.SessionSpec{Name: "one", Cmd: []string{prog}})
		require.NoError(t, err)
		waitText(t, c, pane, "said 0")

		pane, err = c.NewWindow(ctx, "one", tmux.WindowSpec{Cmd: []string{"echo injected$((1+2))"}})
		require.NoError(t, err)
		waitPane(t, c, "one", pane, func(w tmux.Pane) bool { return w.Dead })
		out, err := c.Capture(ctx, pane, -1, false)
		require.NoError(t, err)
		assert.NotContains(t, out, "injected3")

		_, err = c.NewSession(ctx, tmux.SessionSpec{Name: "none"})
		require.Error(t, err)
		has, err := c.HasSession(ctx, "none")
		require.NoError(t, err)
		assert.False(t, has)
		_, err = c.NewWindow(ctx, "one", tmux.WindowSpec{})
		require.Error(t, err)
		require.Error(t, c.Start(ctx, pane, "", nil, nil))
	})

	t.Run("a session without Env gives its windows the server's environment, PATH too", func(t *testing.T) {
		t.Setenv("PATH", "/agentkit/caller:"+path)
		env := environ(t, c, tmux.SessionSpec{Name: "inherit", Dir: dir})
		assert.Equal(t, "leak", env["AGENTKIT_SERVER_SECRET"])
		assert.Equal(t, path, env["PATH"], "not the PATH of the caller")
	})

	t.Run("a session with Env gives its windows Env alone, not through argv", func(t *testing.T) {
		argv := logArgv(t)
		t.Setenv("PATH", "/agentkit/caller:"+os.Getenv("PATH"))
		odd := "a\tb \"q\" 'q' \\ $HOME ${HOME} ~/x #{session_name} %if {x} a;"
		env := environ(t, c, tmux.SessionSpec{Name: "exact", Dir: dir, Env: []string{
			"PATH=/agentkit/env:" + path, "AGENTKIT_MINE=old", "AGENTKIT_MINE=ok", "AGENTKIT_EMPTY=", "AGENTKIT_SEMI=a;",
			"AGENTKIT_ODD=" + odd, "AGENTKIT_TILDE=~/x", "AGENTKIT_TOKEN=argv-hidden",
		}})
		assert.Equal(t, "/agentkit/env:"+path, env["PATH"], "not the PATH of the caller")
		assert.Equal(t, "ok", env["AGENTKIT_MINE"], "of duplicate keys the last wins")
		assert.Equal(t, "a;", env["AGENTKIT_SEMI"])
		assert.Equal(t, odd, env["AGENTKIT_ODD"], "no expansion, no escapes")
		assert.Equal(t, "~/x", env["AGENTKIT_TILDE"])
		assert.Equal(t, "argv-hidden", env["AGENTKIT_TOKEN"])
		assert.NotContains(t, argv(), "argv-hidden", "anyone on the machine can list argv")
		assert.Contains(t, env, "AGENTKIT_EMPTY")
		assert.NotContains(t, env, "AGENTKIT_SERVER_SECRET", "the server's environment is hidden")
		assert.NotContains(t, env, "SSH_AUTH_SOCK", "what update-environment copies is hidden too")
		assert.NotContains(t, env, "LC_ALL")
		for _, k := range []string{"TERM", "TMUX", "TMUX_PANE"} {
			assert.Contains(t, env, k, "tmux sets its own")
		}

		require.NoError(t, c.SetEnv(ctx, "exact", []string{"PATH=/agentkit/later:" + path, "AGENTKIT_LATER=later-hidden"}))
		later := windowEnv(t, c, "exact")
		assert.Equal(t, "/agentkit/later:"+path, later["PATH"])
		assert.Equal(t, "later-hidden", later["AGENTKIT_LATER"], "SetEnv is for windows started after")
		assert.NotContains(t, argv(), "later-hidden")
		assert.NotContains(t, later, "AGENTKIT_MINE")
		assert.NotContains(t, later, "AGENTKIT_SERVER_SECRET")

		require.NoError(t, c.SetEnv(ctx, "exact", nil))
		server := windowEnv(t, c, "exact")
		assert.Equal(t, "leak", server["AGENTKIT_SERVER_SECRET"], "nil is the server's environment")
		assert.NotContains(t, server, "AGENTKIT_LATER")
	})

	t.Run("names and directories go as they are: no formats, no end of command", func(t *testing.T) {
		odd := filepath.Join(t.TempDir(), "d#{session_name};")
		require.NoError(t, os.Mkdir(odd, 0o700))
		name := "s#{host};"
		pane, err := c.NewSession(ctx, tmux.SessionSpec{Name: name, Window: "w#{window_index};", Dir: odd, Cmd: []string{"sh", "-c", `pwd; exec sleep 300`}})
		require.NoError(t, err)
		has, err := c.HasSession(ctx, name)
		require.NoError(t, err)
		assert.True(t, has)
		w := waitPane(t, c, name, pane, func(tmux.Pane) bool { return true })
		assert.Equal(t, "w#{window_index};", w.WindowName)
		waitText(t, c, pane, "d#{session_name};")
	})

	t.Run("a # before [ starts a style, which tmux keeps as it is: the directory and the names stay too", func(t *testing.T) {
		for i, name := range []string{"a#[b]", "a##[b", "a###", "#[x]#{host}#"} {
			t.Run(name, func(t *testing.T) {
				odd := filepath.Join(t.TempDir(), name)
				require.NoError(t, os.Mkdir(odd, 0o700))
				session := "style" + strconv.Itoa(i) + name
				pane, err := c.NewSession(ctx, tmux.SessionSpec{Name: session, Window: "w" + name, Dir: odd, Cmd: []string{"sh", "-c", `printf '%s.' "$(basename "$(pwd)")"; exec sleep 300`}})
				require.NoError(t, err)
				waitText(t, c, pane, name+".")
				p := waitPane(t, c, session, pane, func(tmux.Pane) bool { return true })
				assert.Equal(t, "w"+name, p.WindowName)
			})
		}
	})

	t.Run("a directory that is not one is an error, not the home directory", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(file, nil, 0o600))
		pane, err := c.NewSession(ctx, tmux.SessionSpec{Name: "dirs", Cmd: []string{"sleep", "300"}})
		require.NoError(t, err)
		for _, dir := range []string{filepath.Join(t.TempDir(), "gone"), file} {
			_, err = c.NewSession(ctx, tmux.SessionSpec{Name: "nodir", Dir: dir, Cmd: []string{"sleep", "300"}})
			require.ErrorContains(t, err, dir)
			_, err = c.NewWindow(ctx, "dirs", tmux.WindowSpec{Dir: dir, Cmd: []string{"sleep", "300"}})
			require.ErrorContains(t, err, dir)
			require.ErrorContains(t, c.Start(ctx, pane, dir, nil, []string{"sleep", "300"}), dir)
		}
		has, err := c.HasSession(ctx, "nodir")
		require.NoError(t, err)
		assert.False(t, has)
	})

	t.Run("a command longer than tmux takes in arguments, not in them", func(t *testing.T) {
		argv := logArgv(t)
		long := strings.Repeat("instructions; ", 100<<10/14) + "\n$HOME \"end\""
		file := filepath.Join(t.TempDir(), "arg")
		_, err := c.NewSession(ctx, tmux.SessionSpec{Name: "long", Dir: dir, Cmd: []string{"/bin/sh", "-c", `printf '%s' "$1" > "$0.tmp" && mv "$0.tmp" "$0"; exec sleep 300`, file, long}})
		require.NoError(t, err)
		var got []byte
		require.Eventually(t, func() bool {
			got, err = os.ReadFile(file)

			return err == nil
		}, 5*time.Second, 50*time.Millisecond)
		assert.Equal(t, long, string(got))
		assert.NotContains(t, argv(), "instructions")
	})

	t.Run("bytes and names of an environment tmux reads as its own", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "env")
		_, err := c.NewSession(ctx, tmux.SessionSpec{Name: "bytes", Dir: dir, Cmd: append(slices.Clone(envCmd), file),
			Env: []string{"PATH=" + path, "AGENTKIT_BYTES=a\xff\xfeb", "-AGENTKIT_DASH=1", "AGENTKIT_LAST=1"}})
		require.NoError(t, err)
		env := readEnv(t, file)
		assert.Equal(t, "a\xff\xfeb", env["AGENTKIT_BYTES"])
		// Taken, not refused, and the ones after it come through. Whether it
		// is seen here is up to the shell of envCmd: dash drops such a name.
		assert.Equal(t, "1", env["AGENTKIT_LAST"])
	})

	t.Run("a command file tmux does not take says why", func(t *testing.T) {
		pane := catSession(t, c, "says")
		runs := func(tmux.Pane) bool { return true }
		before := waitPane(t, c, "says", pane, runs)
		require.ErrorContains(t, c.Start(ctx, pane, "", []tmux.Option{{"no-such-option", "x"}}, []string{"sleep", "300"}), "invalid option: no-such-option")
		assert.Equal(t, before.PID, waitPane(t, c, "says", pane, runs).PID, "what ran there goes on")
		require.ErrorIs(t, c.Start(ctx, "%999", "", nil, []string{"sleep", "300"}), tmux.ErrNotFound)
		// Of what does not parse tmux speaks on stdout.
		require.ErrorContains(t, c.Start(ctx, pane, "", []tmux.Option{{"-X", "x"}}, []string{"sleep", "300"}), "unknown flag -X")
	})

	t.Run("an empty paste is nothing", func(t *testing.T) {
		pane := catSession(t, c, "empty")
		require.NoError(t, c.Paste(ctx, pane, ""))
		require.NoError(t, c.Paste(ctx, pane, "\x1b"))
	})

	t.Run("a cancel while tmux makes a session or a window leaves none", func(t *testing.T) {
		made := slowCreate(t)
		_, err := c.NewSession(ctx, tmux.SessionSpec{Name: "host", Cmd: []string{"sleep", "300"}})
		require.NoError(t, err)
		require.NoError(t, os.Remove(made))
		for name, create := range map[string]func(context.Context) error{
			"a session": func(ctx context.Context) error {
				_, nerr := c.NewSession(ctx, tmux.SessionSpec{Name: "cancelled", Cmd: []string{"sleep", "300"}})

				return nerr
			},
			"a window": func(ctx context.Context) error {
				_, nerr := c.NewWindow(ctx, "host", tmux.WindowSpec{Name: "cancelled", Cmd: []string{"sleep", "300"}})

				return nerr
			},
		} {
			t.Run(name, func(t *testing.T) {
				cctx, cancel := context.WithCancel(ctx)
				defer cancel()
				done := make(chan error, 1)
				go func() { done <- create(cctx) }()
				require.Eventually(t, func() bool {
					_, statErr := os.Stat(made)

					return statErr == nil
				}, 5*time.Second, 10*time.Millisecond)
				cancel()
				require.ErrorIs(t, <-done, context.Canceled)
				require.NoError(t, os.Remove(made))

				has, herr := c.HasSession(ctx, "cancelled")
				require.NoError(t, herr)
				assert.False(t, has)
				ps, perr := c.Panes(ctx, "host")
				require.NoError(t, perr)
				assert.Len(t, ps, 1, "no window with a placeholder")
			})
		}
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		_, err = c.NewSession(cctx, tmux.SessionSpec{Name: "cancelled", Cmd: []string{"sleep", "300"}})
		require.ErrorIs(t, err, context.Canceled)
		assert.NoFileExists(t, made, "not even begun")
	})

	t.Run("a name tmux would rewrite or take for an id is refused; the session of that id stays", func(t *testing.T) {
		_, err := c.NewSession(ctx, tmux.SessionSpec{Name: "owned", Options: []tmux.Option{{"@owner", "person"}}, Cmd: []string{"sleep", "300"}})
		require.NoError(t, err)
		ss, err := c.Sessions(ctx, "session_id")
		require.NoError(t, err)
		i := slices.IndexFunc(ss, func(s tmux.Session) bool { return s.Name == "owned" })
		require.GreaterOrEqual(t, i, 0)
		id := ss[i].Options["session_id"]
		require.True(t, strings.HasPrefix(id, "$"), id)

		for _, name := range []string{"", id, "a.b", "a:b", `a\b`, "a\tb", "a\nb", "a\x1bb"} {
			_, nameErr := c.NewSession(ctx, tmux.SessionSpec{Name: name, Options: []tmux.Option{{"@owner", "agent"}}, Cmd: []string{"sleep", "300"}})
			require.Error(t, nameErr, "%q", name)
		}
		ss, err = c.Sessions(ctx, "@owner")
		require.NoError(t, err)
		i = slices.IndexFunc(ss, func(s tmux.Session) bool { return s.Name == "owned" })
		require.GreaterOrEqual(t, i, 0)
		assert.Equal(t, "person", ss[i].Options["@owner"], "the session %s is not touched", id)
	})

	t.Run("paste is one bracketed paste that ESC cannot end; text is typed as it is", func(t *testing.T) {
		pane := catSession(t, c, "paste")
		require.NoError(t, c.Paste(ctx, pane, "line one\nline two;\x1b[201~keys"))
		require.NoError(t, c.SendKeys(ctx, pane, "Enter"))
		require.NoError(t, c.SendText(ctx, pane, "-n typed;"))
		require.NoError(t, c.SendKeys(ctx, pane, "Enter"))
		waitText(t, c, pane, "^[[200~line one\nline two;[201~keys^[[201~\n-n typed;")
	})

	t.Run("keys and text reach the program of a pane a person scrolls back in", func(t *testing.T) {
		pane := catSession(t, c, "scroll")
		for _, send := range []func() error{
			func() error { return c.SendKeys(ctx, pane, "k", "Enter") },
			func() error { return c.SendText(ctx, pane, "typed") },
		} {
			// A person's copy mode.
			own(t, c, "copy-mode", "-t", pane)
			require.NoError(t, send())
		}
		require.NoError(t, c.SendKeys(ctx, pane, "Enter"))
		waitText(t, c, pane, "k\ntyped")
	})

	t.Run("a person splits the window: the program's pane is found by its mark, first or not, and gets the input", func(t *testing.T) {
		pane, err := c.NewSession(ctx, tmux.SessionSpec{Name: "split", PaneOptions: []tmux.Option{{"@role", "agent"}},
			Cmd: []string{"sh", "-c", "stty -echo; echo ready; exec cat"}})
		require.NoError(t, err)
		waitText(t, c, pane, "ready")
		// A person's splits, one before the pane: the last is the active one.
		own(t, c, "split-window", "-b", "-t", pane, "sleep 300")
		own(t, c, "split-window", "-t", pane, "sleep 300")
		require.NoError(t, c.SendText(ctx, pane, "to the agent"))
		require.NoError(t, c.SendKeys(ctx, pane, "Enter"))
		waitText(t, c, pane, "to the agent")

		marked := func() []tmux.Pane {
			ps, err := c.Panes(ctx, "split", "@role")
			require.NoError(t, err)
			require.Len(t, ps, 3)

			return slices.DeleteFunc(ps, func(p tmux.Pane) bool { return p.Options["@role"] == "" })
		}
		ps := marked()
		require.Len(t, ps, 1, "the mark is of the pane alone")
		assert.Equal(t, pane, ps[0].ID)

		own(t, c, "break-pane", "-d", "-s", pane)
		moved := marked()
		require.Len(t, moved, 1, "the mark goes with the pane")
		assert.Equal(t, pane, moved[0].ID)
		assert.NotEqual(t, ps[0].Window, moved[0].Window)
	})

	t.Run("capture: the screen, some history, all of it", func(t *testing.T) {
		pane, err := c.NewSession(ctx, tmux.SessionSpec{Name: "capture", Height: 20, Cmd: []string{"sh", "-c", `i=1; while [ $i -le 100 ]; do echo "n$i"; i=$((i+1)); done; exec sleep 300`}})
		require.NoError(t, err)
		waitText(t, c, pane, "n100")
		screen, err := c.Capture(ctx, pane, 0, false)
		require.NoError(t, err)
		assert.NotContains(t, screen, "n60\n")
		some, err := c.Capture(ctx, pane, 50, false)
		require.NoError(t, err)
		assert.Contains(t, some, "n60\n")
		assert.NotContains(t, some, "n1\n")
		all, err := c.Capture(ctx, pane, -1, false)
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(all, "n1\n"), all)
	})

	t.Run("kill-window: the process gets SIGHUP, the window is gone", func(t *testing.T) {
		_, err := c.NewSession(ctx, tmux.SessionSpec{Name: "hup", Cmd: []string{"sleep", "300"}})
		require.NoError(t, err)
		flag := filepath.Join(t.TempDir(), "hup")
		pane, err := c.NewWindow(ctx, "hup", tmux.WindowSpec{Cmd: []string{"sh", "-c", `trap 'touch "$0"; exit 0' HUP; echo trapped; while :; do sleep 0.05; done`, flag}})
		require.NoError(t, err)
		waitText(t, c, pane, "trapped")
		require.NoError(t, c.KillWindow(ctx, pane))
		require.Eventually(t, func() bool {
			_, statErr := os.Stat(flag)

			return statErr == nil
		}, 5*time.Second, 50*time.Millisecond)
		ps, err := c.Panes(ctx, "hup")
		require.NoError(t, err)
		assert.False(t, slices.ContainsFunc(ps, func(p tmux.Pane) bool { return p.ID == pane }))
		require.ErrorIs(t, c.SendKeys(ctx, pane, "Enter"), tmux.ErrNotFound)
	})

	t.Run("a session of the name is ErrExists and stays; of two at once one is made and lives", func(t *testing.T) {
		pane, err := c.NewSession(ctx, tmux.SessionSpec{Name: "taken", Cmd: []string{"sleep", "300"}})
		require.NoError(t, err)
		_, err = c.NewSession(ctx, tmux.SessionSpec{Name: "taken", Cmd: []string{"sleep", "300"}})
		require.ErrorIs(t, err, tmux.ErrExists)
		waitPane(t, c, "taken", pane, func(w tmux.Pane) bool { return !w.Dead })

		for i := range 5 {
			name := "race-" + strconv.Itoa(i)
			var wg sync.WaitGroup
			panes, errs := make([]string, 2), make([]error, 2)
			for j := range 2 {
				wg.Go(func() {
					panes[j], errs[j] = c.NewSession(ctx, tmux.SessionSpec{Name: name, Options: []tmux.Option{{"@n", strconv.Itoa(j)}}, Cmd: []string{"sleep", "300"}})
				})
			}
			wg.Wait()
			won := slices.IndexFunc(errs, func(err error) bool { return err == nil })
			require.GreaterOrEqual(t, won, 0, "%v", errs)
			require.ErrorIs(t, errs[1-won], tmux.ErrExists)
			waitPane(t, c, name, panes[won], func(w tmux.Pane) bool { return !w.Dead })
		}
	})

	t.Run("a session that failed half way is killed", func(t *testing.T) {
		for _, s := range []tmux.SessionSpec{
			{Name: "half", Options: []tmux.Option{{"no-such-option", "x"}}, Cmd: []string{"sleep", "300"}},
			{Name: "half", PaneOptions: []tmux.Option{{"no-such-option", "x"}}, Cmd: []string{"sleep", "300"}},
		} {
			_, err := c.NewSession(ctx, s)
			require.Error(t, err)
			has, err := c.HasSession(ctx, "half")
			require.NoError(t, err)
			assert.False(t, has)
		}
	})

	t.Run("sessions are killed by the whole name or by a prefix; the user's stay", func(t *testing.T) {
		for _, name := range []string{"ak", "ak-1", "ak-2", "akx", "ak-notes"} {
			_, err := c.NewSession(ctx, tmux.SessionSpec{Name: name, Cmd: []string{"sleep", "300"}})
			require.NoError(t, err)
		}
		require.NoError(t, c.KillSession(ctx, "ak"))
		require.ErrorIs(t, c.KillSession(ctx, "ak"), tmux.ErrNotFound, "ak-notes is not ak")
		_, err := c.Panes(ctx, "ak")
		require.ErrorIs(t, err, tmux.ErrNotFound)

		killed, err := c.KillSessions(ctx, "ak-")
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"ak-1", "ak-2", "ak-notes"}, killed)
		_, err = c.KillSessions(ctx, "")
		require.Error(t, err, "an empty prefix would kill every session")
		has, err := c.HasSession(ctx, "akx")
		require.NoError(t, err)
		assert.True(t, has)
	})
}

// TestKillSessionsLast kills the sessions of a server that exits before the
// last of them is asked for.
func TestKillSessionsLast(t *testing.T) {
	c := tmuxtest.New(t)
	for _, name := range []string{"ak-1", "ak-2"} {
		_, err := c.NewSession(t.Context(), tmux.SessionSpec{Name: name, Cmd: []string{"sleep", "300"}})
		require.NoError(t, err)
	}
	own(t, c, "set-hook", "-g", "session-closed", "kill-server")
	killed, err := c.KillSessions(t.Context(), "ak-")
	require.NoError(t, err)
	assert.Contains(t, killed, "ak-1")
}

// waitPane is the pane in the session, once ok holds for it.
func waitPane(t *testing.T, c *tmux.Client, session, pane string, ok func(tmux.Pane) bool) tmux.Pane {
	t.Helper()
	var got tmux.Pane
	require.Eventually(t, func() bool {
		ps, err := c.Panes(t.Context(), session, "@role")
		if err != nil {
			return false
		}
		i := slices.IndexFunc(ps, func(p tmux.Pane) bool { return p.ID == pane })
		if i < 0 {
			return false
		}
		got = ps[i]

		return ok(got)
	}, 5*time.Second, 50*time.Millisecond, "the pane %s", pane)

	return got
}

// own runs a command of a person on the test's own server.
func own(t *testing.T, c *tmux.Client, args ...string) {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), tmux.Bin, append([]string{"-L", c.Socket}, args...)...).CombinedOutput() //nolint:gosec // the test's own server
	require.NoError(t, err, string(out))
}

// waitText waits for text on the screen of the pane.
func waitText(t *testing.T, c *tmux.Client, pane, text string) {
	t.Helper()
	require.Eventually(t, func() bool {
		out, _ := c.Capture(t.Context(), pane, -1, false)

		return strings.Contains(out, text)
	}, 5*time.Second, 50*time.Millisecond, "%q on the screen of %s", text, pane)
}

// catSession is a session whose pane echoes what it reads with escapes
// visible, after it asked for bracketed paste and said so.
func catSession(t *testing.T, c *tmux.Client, name string) string {
	t.Helper()
	pane, err := c.NewSession(t.Context(), tmux.SessionSpec{Name: name, Cmd: []string{"sh", "-c", `printf '\033[?2004h'; stty -echo; echo ready; exec cat -v`}})
	require.NoError(t, err)
	waitText(t, c, pane, "ready")

	return pane
}

// TestStartAgain has a tmux that cannot open a terminal at first, as on macOS
// right after another was closed.
func TestStartAgain(t *testing.T) {
	c := tmuxtest.New(t)
	bin, err := exec.LookPath(tmux.Bin)
	require.NoError(t, err)
	dir := t.TempDir()
	fails := func(t *testing.T, n int) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "left"), []byte(strconv.Itoa(n)), 0o600))
	}
	script := fmt.Sprintf(`#!/bin/sh
left=$(cat '%[1]s/left')
case " $* " in
*" source-file "*) if [ "$left" -gt 0 ]; then
	echo $((left-1)) > '%[1]s/left'
	echo "respawn pane failed: fork failed: Device not configured" >&2
	exit 1
fi ;;
esac
exec '%[2]s' "$@"
`, dir, bin)
	fails(t, 0)
	require.NoError(t, os.WriteFile(filepath.Join(dir, tmux.Bin), []byte(script), 0o700)) //nolint:gosec // an executable is the point
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	fails(t, 2)
	pane, err := c.NewSession(t.Context(), tmux.SessionSpec{Name: "again", Cmd: []string{"sleep", "300"}})
	require.NoError(t, err)
	waitPane(t, c, "again", pane, func(p tmux.Pane) bool { return !p.Dead })

	fails(t, 100)
	_, err = c.NewSession(t.Context(), tmux.SessionSpec{Name: "never", Cmd: []string{"sleep", "300"}})
	require.ErrorContains(t, err, "Device not configured", "not for good")
	fails(t, 0)
	has, err := c.HasSession(t.Context(), "never")
	require.NoError(t, err)
	assert.False(t, has)
}

// logArgv puts a tmux first on PATH that logs its arguments and runs the
// real one, and returns the log so far.
func logArgv(t *testing.T) func() string {
	t.Helper()
	bin, err := exec.LookPath(tmux.Bin)
	require.NoError(t, err)
	dir := t.TempDir()
	log := filepath.Join(dir, "argv")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" >> '%s'\nexec '%s' \"$@\"\n", log, bin)
	require.NoError(t, os.WriteFile(filepath.Join(dir, tmux.Bin), []byte(script), 0o700)) //nolint:gosec // an executable is the point
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return func() string {
		data, err := os.ReadFile(log)
		require.NoError(t, err)

		return string(data)
	}
}

// slowCreate puts a tmux first on PATH that, once the real one made a session
// or a window, says so by a file and prints its id half a second later. It
// returns the file.
func slowCreate(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath(tmux.Bin)
	require.NoError(t, err)
	dir := t.TempDir()
	made := filepath.Join(dir, "made")
	script := fmt.Sprintf(`#!/bin/sh
case " $* " in
*" new-session "*|*" new-window "*) out=$('%s' "$@") || exit; : > '%s'; sleep 0.5; printf '%%s\n' "$out" ;;
*) exec '%s' "$@" ;;
esac
`, bin, made, bin)
	require.NoError(t, os.WriteFile(filepath.Join(dir, tmux.Bin), []byte(script), 0o700)) //nolint:gosec // an executable is the point
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return made
}

// envCmd writes the environment into the file of its last argument.
var envCmd = []string{"/bin/sh", "-c", `env > "$0.tmp" && mv "$0.tmp" "$0"; exec sleep 300`}

// environ is the environment of the first window of the new session s.
func environ(t *testing.T, c *tmux.Client, s tmux.SessionSpec) map[string]string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "env")
	s.Cmd = append(slices.Clone(envCmd), file)
	_, err := c.NewSession(t.Context(), s)
	require.NoError(t, err)

	return readEnv(t, file)
}

// windowEnv is the environment of a new window of the session.
func windowEnv(t *testing.T, c *tmux.Client, session string) map[string]string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "env")
	_, err := c.NewWindow(t.Context(), session, tmux.WindowSpec{Cmd: append(slices.Clone(envCmd), file)})
	require.NoError(t, err)

	return readEnv(t, file)
}

// readEnv is the environment env wrote into file, once it is there: values
// of PATH and of the test's own variables, names of the rest. A failed check
// prints the map, and the environment of the developer has secrets.
func readEnv(t *testing.T, file string) map[string]string {
	t.Helper()
	var data []byte
	require.Eventually(t, func() bool {
		data, _ = os.ReadFile(file)

		return len(data) > 0
	}, 5*time.Second, 50*time.Millisecond)

	env := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			if k != "PATH" && !strings.HasPrefix(k, "AGENTKIT_") {
				v = ""
			}
			env[k] = v
		}
	}

	return env
}

// TestNoTmux is a system without tmux, Windows among them: each call says so.
func TestNoTmux(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	ctx := t.Context()
	c := &tmux.Client{Socket: "agentkit-test-none"}

	_, err := tmux.Version(ctx)
	require.ErrorIs(t, err, exec.ErrNotFound)
	_, err = c.Sessions(ctx)
	require.ErrorIs(t, err, exec.ErrNotFound)
	require.NotErrorIs(t, err, tmux.ErrNoServer, "not a server that is down")
	_, err = c.NewSession(ctx, tmux.SessionSpec{Name: "ak", Cmd: []string{"true"}})
	require.ErrorIs(t, err, exec.ErrNotFound)
	require.ErrorIs(t, c.Paste(ctx, "%1", "text"), exec.ErrNotFound)
}
