package codex

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/fakebin"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The outputs of codex 0.175.0 app-server daemon in a CODEX_HOME of /tmp/h.
const (
	daemonStarted = `{"timestampMs":1797145705348,"processPid":87899,"stage":"process_spawn","outcome":"succeeded","elapsedMs":3,"failure":null}
{"timestampMs":1797145705348,"processPid":87899,"event":"process_spawned","details":{"pid":87934}}
{"status":"started","backend":"pid","pid":87934,"managedCodexPath":"/tmp/h/packages/app-server-daemon/current/bin/codex","managedCodexVersion":"0.175.0","socketPath":"/tmp/h/app-server-control/app-server-control.sock","cliVersion":"0.175.0","appServerVersion":"0.175.0"}
`
	daemonRunning   = `{"status":"running","backend":"pid","managedCodexPath":"/tmp/h/packages/app-server-daemon/current/bin/codex","managedCodexVersion":"0.175.0","socketPath":"/tmp/h/app-server-control/app-server-control.sock","cliVersion":"0.175.0","appServerVersion":"0.177.4"}` + "\n"
	daemonNoConnect = "Error: failed to connect to /tmp/h/app-server-control/app-server-control.sock\n\nCaused by:\n    No such file or directory (os error 2)\n"
)

// backtrace is what RUST_BACKTRACE=1 adds to an error, longer than the tail
// kept of stderr.
var backtrace = strings.Repeat("   0: std::backtrace::Backtrace::create\n", 40)

// listenSocket makes a socket for the daemon of home, as the daemon does: in
// a short directory of /tmp, linked from home.
func listenSocket(t *testing.T, home string) {
	t.Helper()
	require.NoError(t, linkSocket(home, listen(t)))
}

// listen makes a socket in a short directory of /tmp: a path of t.TempDir()
// is too long for a unix socket on macOS.
func listen(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "akd") //nolint:usetesting // see above
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	return sock
}

func linkSocket(home, sock string) error {
	link := SocketPath(home)
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		return err
	}

	return os.Symlink(sock, link)
}

func TestStartDaemon(t *testing.T) {
	t.Run("started: the arguments, the home, the environment", func(t *testing.T) {
		fake := fakebin.Install(t, Bin, fakebin.Reply{Exit: 2}).On("start", fakebin.Reply{Stdout: []byte(daemonStarted)})
		home := t.TempDir()
		listenSocket(t, home)

		env := append(os.Environ(), "AGENTKIT_TEST=1", HomeEnv+"=/elsewhere")
		d, err := StartDaemon(t.Context(), home, env)
		require.NoError(t, err)
		assert.Equal(t, Daemon{
			Status: DaemonStarted, PID: 87934, Socket: "/tmp/h/app-server-control/app-server-control.sock",
			CLIVersion: "0.175.0", AppServerVersion: "0.175.0", ManagedVersion: "0.175.0",
		}, d)
		assert.True(t, d.IsRunning())

		c := fake.Last()
		assert.Equal(t, []string{"app-server", "daemon", "start"}, c.Args)
		v, _ := c.Getenv("AGENTKIT_TEST")
		assert.Equal(t, "1", v, "the environment given")
		v, _ = c.Getenv(HomeEnv)
		assert.Equal(t, home, v, "home over CODEX_HOME of the environment")
		resolved, err := filepath.EvalSymlinks(home)
		require.NoError(t, err)
		assert.Equal(t, resolved, c.Dir)
	})

	t.Run("a relative home is made absolute", func(t *testing.T) {
		fake := fakebin.Install(t, Bin, fakebin.Reply{Stdout: []byte(daemonStarted)})
		dir := t.TempDir()
		t.Chdir(dir)
		listenSocket(t, filepath.Join(dir, "rel"))

		_, err := StartDaemon(t.Context(), "rel", nil)
		require.NoError(t, err)
		v, _ := fake.Last().Getenv(HomeEnv)
		assert.Equal(t, filepath.Join(dir, "rel"), v)
		resolved, err := filepath.EvalSymlinks(filepath.Join(dir, "rel"))
		require.NoError(t, err)
		assert.Equal(t, resolved, fake.Last().Dir, "not rel/rel")
	})

	t.Run("a daemon that keeps the output does not hold start", func(t *testing.T) {
		// A real start leaves the daemon with its stdout and stderr: a pipe
		// there would hold start until the daemon ends.
		bin := t.TempDir()
		pidFile := filepath.Join(bin, "daemon.pid")
		script := "#!/bin/sh\nprintf '%s' '" + strings.TrimSpace(daemonRunning) + "'\nsleep 60 &\necho $! > '" + pidFile + "'\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, Bin), []byte(script), 0o755)) //nolint:gosec // a script to run
		t.Cleanup(func() {
			b, err := os.ReadFile(pidFile)
			if pid, perr := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && perr == nil {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		})
		home := t.TempDir()
		listenSocket(t, home)

		begin := time.Now()
		d, err := StartDaemon(t.Context(), home, []string{"PATH=" + bin + ":/usr/bin:/bin"})
		require.NoError(t, err)
		assert.Equal(t, DaemonRunning, d.Status)
		assert.Less(t, time.Since(begin), 30*time.Second, "not until the daemon ends")
	})

	t.Run("the environment of the process without one", func(t *testing.T) {
		fake := fakebin.Install(t, Bin, fakebin.Reply{Stdout: []byte(daemonStarted)})
		t.Setenv("AGENTKIT_TEST", "2")
		home := t.TempDir()
		listenSocket(t, home)

		_, err := StartDaemon(t.Context(), home, nil)
		require.NoError(t, err)
		v, _ := fake.Last().Getenv("AGENTKIT_TEST")
		assert.Equal(t, "2", v)
	})

	t.Run("a home that is not there is made", func(t *testing.T) {
		fakebin.Install(t, Bin, fakebin.Reply{Exit: 1})
		home := filepath.Join(t.TempDir(), "a", "b")

		_, err := StartDaemon(t.Context(), home, nil)
		require.Error(t, err)
		assert.DirExists(t, home, "made before codex runs in it")
	})

	t.Run("a failed start", func(t *testing.T) {
		fakebin.Install(t, Bin, fakebin.Reply{Stderr: []byte("Error: the daemon did not start\n"), Exit: 1})

		_, err := StartDaemon(t.Context(), t.TempDir(), nil)
		var de *DaemonError
		require.ErrorAs(t, err, &de)
		assert.Equal(t, "start", de.Command)
		assert.Equal(t, "Error: the daemon did not start", de.Stderr)
	})

	t.Run("a start cancelled", func(t *testing.T) {
		fakebin.Install(t, Bin, fakebin.Reply{Hang: true})
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()

		_, err := StartDaemon(ctx, t.TempDir(), nil)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		var de *DaemonError
		require.ErrorAs(t, err, &de)
	})

	t.Run("no codex on the PATH of the environment", func(t *testing.T) {
		_, err := StartDaemon(t.Context(), t.TempDir(), []string{"PATH=" + t.TempDir()})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "executable file not found")
	})

	t.Run("an output without a state", func(t *testing.T) {
		fakebin.Install(t, Bin, fakebin.Reply{Stdout: []byte("Installing daemon…\n")})

		_, err := StartDaemon(t.Context(), t.TempDir(), nil)
		require.ErrorContains(t, err, "no state of the daemon")
	})
}

func TestWaitSocket(t *testing.T) {
	short := func(t *testing.T) context.Context {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		t.Cleanup(cancel)

		return ctx
	}

	t.Run("there", func(t *testing.T) {
		home := t.TempDir()
		listenSocket(t, home)
		require.NoError(t, waitSocket(short(t), SocketPath(home)))
	})

	t.Run("comes later", func(t *testing.T) {
		home, sock := t.TempDir(), listen(t)
		linked := make(chan error, 1)
		go func() {
			time.Sleep(30 * time.Millisecond)
			linked <- linkSocket(home, sock)
		}()
		require.NoError(t, waitSocket(t.Context(), SocketPath(home)))
		require.NoError(t, <-linked)
	})

	t.Run("not there", func(t *testing.T) {
		err := waitSocket(short(t), SocketPath(t.TempDir()))
		require.ErrorIs(t, err, ErrNoSocket)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("a file, not a socket", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "s")
		require.NoError(t, os.WriteFile(path, nil, 0o600))
		require.ErrorIs(t, waitSocket(short(t), path), ErrNoSocket)
	})

	t.Run("the socket of a daemon killed", func(t *testing.T) {
		dir, err := os.MkdirTemp("/tmp", "akd") //nolint:usetesting // a short path for a unix socket
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		sock := filepath.Join(dir, "s")
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
		require.NoError(t, err)
		ln.(*net.UnixListener).SetUnlinkOnClose(false) // as kill -9 leaves it
		require.NoError(t, ln.Close())
		require.FileExists(t, sock)

		require.ErrorIs(t, waitSocket(short(t), sock), ErrNoSocket)
	})
}

func TestDaemonVersion(t *testing.T) {
	tests := []struct {
		name  string
		reply fakebin.Reply
		want  Daemon
	}{
		{"running", fakebin.Reply{Stdout: []byte(daemonRunning)}, Daemon{
			Status: DaemonRunning, Socket: "/tmp/h/app-server-control/app-server-control.sock",
			CLIVersion: "0.175.0", AppServerVersion: "0.177.4", ManagedVersion: "0.175.0",
		}},
		{"not running: no socket to ask", fakebin.Reply{Stderr: []byte(daemonNoConnect), Exit: 1}, Daemon{Status: DaemonNotRunning}},
		{"not running, with a backtrace", fakebin.Reply{Stderr: []byte(daemonNoConnect + "\nStack backtrace:\n" + backtrace), Exit: 1}, Daemon{Status: DaemonNotRunning}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := fakebin.Install(t, Bin, fakebin.Reply{Exit: 2}).On("version", tt.reply)
			home := t.TempDir()
			if tt.want.Socket == "" {
				tt.want.Socket = SocketPath(home)
			}

			d, err := DaemonVersion(t.Context(), home, nil)
			require.NoError(t, err)
			assert.Equal(t, tt.want, d)
			assert.Equal(t, tt.want.Status == DaemonRunning, d.IsRunning())
			assert.Equal(t, []string{"app-server", "daemon", "version"}, fake.Last().Args)
		})
	}

	t.Run("a home that is not there", func(t *testing.T) {
		fakebin.Install(t, Bin, fakebin.Reply{Stderr: []byte(daemonNoConnect), Exit: 1})
		home := filepath.Join(t.TempDir(), "none")

		d, err := DaemonVersion(t.Context(), home, nil)
		require.NoError(t, err)
		assert.Equal(t, Daemon{Status: DaemonNotRunning, Socket: SocketPath(home)}, d)
		assert.NoDirExists(t, home, "version makes nothing")
	})

	t.Run("another failure", func(t *testing.T) {
		fakebin.Install(t, Bin, fakebin.Reply{Stderr: []byte("Error: permission denied\n"), Exit: 1})

		_, err := DaemonVersion(t.Context(), t.TempDir(), nil)
		var de *DaemonError
		require.ErrorAs(t, err, &de)
		assert.Equal(t, "version", de.Command)
		assert.Equal(t, "Error: permission denied", de.Stderr)
	})
}

func TestHome(t *testing.T) {
	t.Setenv(HomeEnv, "/of/this/process")
	tests := []struct {
		name string
		env  []string // nil — this process's
		want string
	}{
		{"this process's", nil, "/of/this/process"},
		{"CODEX_HOME", []string{"HOME=/home/agent", HomeEnv + "=/srv/codex"}, "/srv/codex"},
		{"~/.codex without it", []string{"HOME=/home/agent"}, "/home/agent/.codex"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, err := Home(tt.env)
			require.NoError(t, err)
			assert.Equal(t, tt.want, h)
		})
	}
}
