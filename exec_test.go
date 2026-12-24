//go:build unix

package agentkit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/internal/testkit"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sh is a Cmd running script in sh; "$1" and on are args.
func sh(script string, args ...string) Cmd {
	return Cmd{Bin: "sh", Args: append([]string{"-c", script, "sh"}, args...)}
}

func TestHost(t *testing.T) {
	t.Run("stdout comes line by line while the process runs", func(t *testing.T) {
		flag := filepath.Join(t.TempDir(), "flag")
		out, ch := testkit.Lines()
		done := make(chan error, 1)
		go func() {
			done <- Host{}.Exec(t.Context(), sh(`echo one; while [ ! -f "$1" ]; do sleep 0.02; done; echo two`, flag), out)
		}()

		assert.Equal(t, "one", testkit.NextLine(t, ch), "the first line before the process ends")
		require.NoError(t, os.WriteFile(flag, nil, 0o600))
		assert.Equal(t, "two", testkit.NextLine(t, ch))
		require.NoError(t, <-done)
	})

	t.Run("the prompt goes to stdin", func(t *testing.T) {
		out, ch := testkit.Lines()
		c := Cmd{Bin: "cat", Stdin: "hello\n"}
		require.NoError(t, Host{}.Exec(t.Context(), c, out))
		assert.Equal(t, "hello", testkit.NextLine(t, ch))
	})

	t.Run("Dir is the working directory", func(t *testing.T) {
		dir, err := filepath.EvalSymlinks(t.TempDir())
		require.NoError(t, err)
		out, ch := testkit.Lines()
		c := Cmd{Bin: "pwd", Dir: dir}
		require.NoError(t, Host{}.Exec(t.Context(), c, out))
		assert.Equal(t, dir, testkit.NextLine(t, ch))
	})

	t.Run("Env goes over the environment of this process", func(t *testing.T) {
		t.Setenv("AGENTKIT_TEST_KEEP", "kept")
		t.Setenv("AGENTKIT_TEST_OVER", "host")
		out, ch := testkit.Lines()
		c := sh(`echo "$AGENTKIT_TEST_KEEP $AGENTKIT_TEST_OVER $AGENTKIT_TEST_NEW"`)
		c.Env = []string{"AGENTKIT_TEST_OVER=cmd", "AGENTKIT_TEST_NEW=new"}
		require.NoError(t, Host{}.Exec(t.Context(), c, out))
		assert.Equal(t, "kept cmd new", testkit.NextLine(t, ch))
	})

	t.Run("a non-zero exit is an ExitError with the tail of stderr", func(t *testing.T) {
		err := Host{}.Exec(t.Context(), sh(`echo working; echo "boom: no credit" >&2; exit 3`), nil)
		var ee *ExitError
		require.ErrorAs(t, err, &ee)
		assert.Equal(t, 3, ee.Code)
		assert.Equal(t, "boom: no credit", ee.Stderr)
		assert.False(t, ee.Signal)
		assert.Equal(t, Other, ReasonOf(err))
		assert.Contains(t, err.Error(), "sh: exit status 3: boom: no credit")
	})

	t.Run("only the end of a long stderr is kept", func(t *testing.T) {
		err := Host{}.Exec(t.Context(), sh(`i=0; while [ $i -lt 200 ]; do echo "trace line $i" >&2; i=$((i+1)); done; echo "final error" >&2; exit 1`), nil)
		var ee *ExitError
		require.ErrorAs(t, err, &ee)
		assert.LessOrEqual(t, len(ee.Stderr), stderrTail)
		assert.True(t, strings.HasSuffix(ee.Stderr, "final error"), ee.Stderr)
	})

	t.Run("a harness exiting 143 after SIGTERM is interrupted", func(t *testing.T) {
		err := Host{}.Exec(t.Context(), sh(`exit 143`), nil)
		var ee *ExitError
		require.ErrorAs(t, err, &ee)
		assert.True(t, ee.Signal)
		assert.Equal(t, Cancelled, ReasonOf(err))
	})

	t.Run("a cancel stops the process and what it spawned", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "pid")
		// The grandchild ignores SIGTERM and lets go of stdout: only the kill
		// of the group after the run ends it.
		script := `(trap "" TERM; exec sleep 60) >/dev/null 2>&1 & echo $! >"$1"; echo started; wait`
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		out, ch := testkit.Lines()
		done := make(chan error, 1)
		go func() { done <- Host{}.Exec(ctx, sh(script, pidFile), out) }()

		require.Equal(t, "started", testkit.NextLine(t, ch))
		pid := testkit.ReadPID(t, pidFile)
		cancel()

		var err error
		select {
		case err = <-done:
		case <-time.After(10 * time.Second):
			require.FailNow(t, "the cancelled process is still running")
		}
		require.ErrorIs(t, err, context.Canceled)
		var ee *ExitError
		require.ErrorAs(t, err, &ee)
		assert.True(t, ee.Signal, "SIGTERM from the cancel")
		assert.Equal(t, Cancelled, ReasonOf(err))
		assert.Eventually(t, testkit.Gone(pid), 5*time.Second, 20*time.Millisecond, "the grandchild is killed with the run")
	})

	t.Run("a deadline is a timeout", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()

		start := time.Now()
		err := Host{}.Exec(ctx, sh(`sleep 30`), nil)
		assert.Less(t, time.Since(start), 10*time.Second)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, Timeout, ReasonOf(err))
	})

	t.Run("what the harness left running is killed when it exits", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "pid")
		err := Host{}.Exec(t.Context(), sh(`sleep 60 >/dev/null 2>&1 & echo $! >"$1"; echo done`, pidFile), nil)
		require.NoError(t, err)
		assert.Eventually(t, testkit.Gone(testkit.ReadPID(t, pidFile)), 5*time.Second, 20*time.Millisecond)
	})

	t.Run("a missing directory is not a missing binary", func(t *testing.T) {
		for _, dir := range []string{filepath.Join(t.TempDir(), "none"), "/bin/sh"} {
			c := sh(`echo ran`)
			c.Dir = dir
			err := Host{}.Exec(t.Context(), c, nil)
			require.ErrorContains(t, err, "sh: the working directory: ")
			require.ErrorContains(t, err, dir)
			require.NotErrorIs(t, err, exec.ErrNotFound)
		}
	})

	t.Run("a missing binary is not an exit", func(t *testing.T) {
		err := Host{}.Exec(t.Context(), Cmd{Bin: "agentkit-no-such-harness"}, nil)
		require.ErrorIs(t, err, exec.ErrNotFound)
		var ee *ExitError
		assert.NotErrorAs(t, err, &ee)
	})
}

// slowStdout takes its time over every write.
type slowStdout struct{ delay time.Duration }

func (w slowStdout) Write(p []byte) (int, error) {
	time.Sleep(w.delay)

	return len(p), nil
}

func TestHostEnvironment(t *testing.T) {
	t.Run("Host.Env replaces the environment of this process", func(t *testing.T) {
		t.Setenv("AGENTKIT_TEST_SECRET", "dsn")
		out, ch := testkit.Lines()
		h := Host{Env: []string{"PATH=" + os.Getenv("PATH"), "AGENTKIT_TEST_KEEP=kept"}}
		c := sh(`echo "[$AGENTKIT_TEST_SECRET] $AGENTKIT_TEST_KEEP $AGENTKIT_TEST_NEW"`)
		c.Env = []string{"AGENTKIT_TEST_NEW=new"}
		require.NoError(t, h.Exec(t.Context(), c, out))
		assert.Equal(t, "[] kept new", testkit.NextLine(t, ch), "the secret of this process stays here")
	})

	t.Run("no PATH in the environment finds no Bin by name", func(t *testing.T) {
		err := Host{Env: []string{"HOME=/"}}.Exec(t.Context(), Cmd{Bin: "sh"}, nil)
		require.ErrorIs(t, err, exec.ErrNotFound)
	})

	t.Run("Host.Env is not written into", func(t *testing.T) {
		base := make([]string, 1, 8)
		base[0] = "PATH=" + os.Getenv("PATH")
		h := Host{Env: base}
		c := sh(`true`)
		c.Dir = t.TempDir()
		c.Env = []string{"AGENTKIT_TEST_NEW=new"}
		require.NoError(t, h.Exec(t.Context(), c, nil))
		assert.Equal(t, []string{"PATH=" + os.Getenv("PATH")}, base[:cap(base)][:1])
		assert.Empty(t, base[1:2][0], "the spare capacity of the caller stays untouched")
	})

	t.Run("Bin is looked up in the PATH of Cmd.Env", func(t *testing.T) {
		dir := t.TempDir()
		script := "#!/bin/sh\necho fake harness\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "agentkit-fake-harness"), []byte(script), 0o755)) //nolint:gosec // an executable is the point

		out, ch := testkit.Lines()
		c := Cmd{Bin: "agentkit-fake-harness", Env: []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")}}
		require.NoError(t, Host{}.Exec(t.Context(), c, out))
		assert.Equal(t, "fake harness", testkit.NextLine(t, ch))

		err := Host{}.Exec(t.Context(), Cmd{Bin: "agentkit-fake-harness"}, nil)
		require.ErrorIs(t, err, exec.ErrNotFound, "not in the PATH of this process")
	})

	t.Run("PWD is Dir", func(t *testing.T) {
		dir := t.TempDir()
		out, ch := testkit.Lines()
		c := sh(`echo "$PWD"`)
		c.Dir = dir
		require.NoError(t, Host{}.Exec(t.Context(), c, out))
		assert.Equal(t, dir, testkit.NextLine(t, ch))
	})

	t.Run("a failure before the deadline keeps its own reason", func(t *testing.T) {
		// The process fails at once; the deadline passes while the slow
		// consumer still reads its output. The cancel never reached it.
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()

		err := Host{}.Exec(ctx, sh(`echo "You've hit your session limit"; exit 1`), slowStdout{delay: 300 * time.Millisecond})
		require.Error(t, err)
		require.Error(t, ctx.Err(), "the deadline passed during the run")
		require.NotErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, Other, ReasonOf(err))
	})
}

// TestDockerCancelLate: a run that ended before the cancel, its output still
// being read, is not a cancelled one.
func TestDockerCancelLate(t *testing.T) {
	fake := fakebin.InstallScript(t, "docker", "echo done\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := Docker{Image: "i"}.Exec(ctx, Cmd{Bin: "cat"}, writerFunc(func([]byte) {
		assert.Eventually(t, func() bool {
			calls := fake.Calls()

			return len(calls) == 1 && testkit.Gone(calls[0].PID)()
		}, 10*time.Second, 5*time.Millisecond)
		time.Sleep(100 * time.Millisecond) // from its end to this process knowing
		cancel()
	}))
	require.NoError(t, err)
	assert.Len(t, fake.Calls(), 1)
}
