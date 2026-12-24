//go:build unix

package proc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/internal/testkit"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// waitFile waits until path exists.
func waitFile(t *testing.T, path string) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, err := os.Stat(path)

		return err == nil
	}, 10*time.Second, 10*time.Millisecond)
}

// slowWriter takes its time over every write, like a consumer that stores
// each event before taking the next.
type slowWriter struct {
	mu    sync.Mutex
	delay time.Duration
	b     strings.Builder
}

func (w *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(w.delay)
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.b.Write(p)
}

// gatedWriter takes nothing until it is open.
type gatedWriter struct {
	open chan struct{}
	b    strings.Builder
}

func (w *gatedWriter) Write(p []byte) (int, error) {
	<-w.open

	return w.b.Write(p)
}

func TestRun(t *testing.T) {
	t.Run("a slow consumer gets all the output", func(t *testing.T) {
		// 200 KB: more than a pipe holds, written at once, then exit 0. The
		// consumer is slower than WaitDelay, which os/exec would cut it at.
		cmd := Command(t.Context(), "sh", "-c", `i=0; while [ $i -lt 4000 ]; do echo "line $i of the output, long enough"; i=$((i+1)); done; echo last`)
		w := &slowWriter{delay: 100 * time.Millisecond}
		cmd.Stdout = w
		cmd.WaitDelay = 50 * time.Millisecond

		require.NoError(t, Run(cmd))
		out := w.b.String()
		assert.True(t, strings.HasSuffix(out, "line 3999 of the output, long enough\nlast\n"), out[max(len(out)-80, 0):])
		assert.Equal(t, 4001, strings.Count(out, "\n"))
	})

	t.Run("a child left holding stdout does not hold a finished run", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "pid")
		var out strings.Builder
		// The background sleep inherits stdout; the run must not wait for it,
		// not even for WaitDelay.
		cmd := Command(t.Context(), "sh", "-c", `sleep 60 & echo $! >"$1"; echo done`, "sh", pidFile)
		cmd.Stdout = &out

		start := time.Now()
		require.NoError(t, Run(cmd))
		assert.Less(t, time.Since(start), WaitDelay/2)
		assert.Equal(t, "done\n", out.String())
		assert.Eventually(t, testkit.Gone(testkit.ReadPID(t, pidFile)), 5*time.Second, 20*time.Millisecond)
	})

	t.Run("nor does one left holding stderr", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "pid")
		var out, errOut strings.Builder
		cmd := Command(t.Context(), "sh", "-c", `sleep 60 >/dev/null & echo $! >"$1"; echo done; echo oops >&2`, "sh", pidFile)
		cmd.Stdout, cmd.Stderr = &out, &errOut

		start := time.Now()
		require.NoError(t, Run(cmd))
		assert.Less(t, time.Since(start), WaitDelay/2)
		assert.Equal(t, "done\n", out.String())
		assert.Equal(t, "oops\n", errOut.String())
		assert.Eventually(t, testkit.Gone(testkit.ReadPID(t, pidFile)), 5*time.Second, 20*time.Millisecond)
	})

	t.Run("a process that left the group gets WaitDelay to let go of stdout", func(t *testing.T) {
		var out strings.Builder
		cmd := Command(t.Context(), "perl", "-e", `if (fork() == 0) { POSIX::setsid(); sleep 60; exit } print "done\n"`)
		cmd.Stdout = &out
		cmd.WaitDelay = 200 * time.Millisecond

		start := time.Now()
		require.NoError(t, Run(cmd))
		assert.Less(t, time.Since(start), 5*time.Second)
		assert.Equal(t, "done\n", out.String())
	})

	t.Run("one that holds both outputs gets it once, not for good", func(t *testing.T) {
		var out, errOut strings.Builder
		cmd := Command(t.Context(), "perl", "-e", `use POSIX; if (fork() == 0) { POSIX::setsid(); sleep 20; exit } print "done\n"; print STDERR "oops\n"`)
		cmd.Stdout, cmd.Stderr = &out, &errOut
		cmd.WaitDelay = 200 * time.Millisecond

		start := time.Now()
		require.NoError(t, Run(cmd))
		assert.Less(t, time.Since(start), 5*time.Second)
		assert.Equal(t, "done\n", out.String())
		assert.Equal(t, "oops\n", errOut.String())
	})

	t.Run("a process waits for a consumer too far behind, and its output comes whole", func(t *testing.T) {
		wrote := filepath.Join(t.TempDir(), "wrote")
		// 400 KB: over the pipe and the limit together.
		cmd := Command(t.Context(), "sh", "-c", `i=0; while [ $i -lt 8000 ]; do echo "line $i of the output, long enough, and then some"; i=$((i+1)); done; touch "$1"`, "sh", wrote)
		w := &gatedWriter{open: make(chan struct{})}
		cmd.Stdout = w
		cmd.WaitDelay = 50 * time.Millisecond
		done := make(chan error, 1)
		go func() { done <- run(cmd, 4<<10, func() {}) }()

		time.Sleep(300 * time.Millisecond)
		assert.NoFileExists(t, wrote, "it is still writing")
		close(w.open)
		require.NoError(t, <-done)
		assert.Equal(t, 8000, strings.Count(w.b.String(), "\n"))
	})

	t.Run("the end of the process is told before its consumer is done", func(t *testing.T) {
		cmd := Command(t.Context(), "echo", "done")
		w := &gatedWriter{open: make(chan struct{})}
		cmd.Stdout = w
		done := make(chan error, 1)
		go func() { done <- RunThen(cmd, func() { close(w.open) }) }()
		select {
		case err := <-done:
			require.NoError(t, err)
			assert.Equal(t, "done\n", w.b.String())
		case <-time.After(10 * time.Second):
			t.Fatal("it waits for the consumer")
		}
	})

	t.Run("what waits when the process is gone is not cut", func(t *testing.T) {
		cmd := Command(t.Context(), "sh", "-c", `i=0; while [ $i -lt 1000 ]; do echo "line $i of the output, long enough"; i=$((i+1)); done`)
		w := &slowWriter{delay: 100 * time.Millisecond}
		cmd.Stdout = w
		cmd.WaitDelay = 20 * time.Millisecond
		require.NoError(t, run(cmd, 1<<10, func() {}))
		assert.Equal(t, 1000, strings.Count(w.b.String(), "\n"))
	})

	t.Run("a cancel sends SIGTERM to the whole group", func(t *testing.T) {
		dir := t.TempDir()
		got, started := filepath.Join(dir, "got"), filepath.Join(dir, "started")
		// The grandchild records SIGTERM: only a signal to the group reaches it.
		// The leader takes its time on SIGTERM, as a harness finishing its
		// transcript does, so the kill after the run does not cut the record.
		script := `trap "sleep 0.3; exit 143" TERM; (trap 'echo term >"$1"; exit 0' TERM; touch "$2"; while :; do sleep 0.05; done) >/dev/null 2>&1 & wait`
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		cmd := Command(ctx, "sh", "-c", script, "sh", got, started)
		cmd.Stdout = &strings.Builder{}

		done := make(chan error, 1)
		go func() { done <- Run(cmd) }()
		waitFile(t, started)
		cancel()
		require.Error(t, <-done)

		data, err := os.ReadFile(got)
		require.NoError(t, err, "the grandchild got no SIGTERM")
		assert.Equal(t, "term\n", string(data))
	})

	t.Run("a process that ignores SIGTERM is killed WaitDelay later", func(t *testing.T) {
		started := filepath.Join(t.TempDir(), "started")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		cmd := Command(ctx, "sh", "-c", `trap "" TERM; touch "$1"; sleep 60`, "sh", started)
		cmd.WaitDelay = 200 * time.Millisecond

		done := make(chan error, 1)
		go func() { done <- Run(cmd) }()
		waitFile(t, started)
		start := time.Now()
		cancel()
		err := <-done
		assert.Less(t, time.Since(start), 5*time.Second)
		code, ok := Exit(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, 128+int(syscall.SIGKILL), code)
	})

	t.Run("a consumer that fails fails the run", func(t *testing.T) {
		cmd := Command(t.Context(), "sh", "-c", `echo one; echo two`)
		cmd.Stdout = brokenWriter{}
		require.EqualError(t, Run(cmd), "the consumer broke")
	})

	t.Run("a failure is returned as is", func(t *testing.T) {
		cmd := Command(t.Context(), "sh", "-c", "exit 2")
		cmd.Stdout = &strings.Builder{}
		err := Run(cmd)
		code, ok := Exit(err)
		require.True(t, ok)
		assert.Equal(t, 2, code)
	})

	t.Run("a missing binary", func(t *testing.T) {
		cmd := Command(t.Context(), "agentkit-no-such-harness")
		cmd.Stdout = &strings.Builder{}
		require.ErrorIs(t, Run(cmd), exec.ErrNotFound)
	})

	t.Run("killing a group already gone is not an error", func(t *testing.T) {
		cmd := Command(t.Context(), "true")
		require.NoError(t, Run(cmd))
		require.ErrorIs(t, killGroup(cmd), os.ErrProcessDone)
		require.ErrorIs(t, killGroup(&exec.Cmd{}), os.ErrProcessDone, "never started")
	})
}

func TestDetach(t *testing.T) {
	t.Run("a detached process leads a session of its own and Stop ends its children", func(t *testing.T) {
		dir := t.TempDir()
		child := filepath.Join(dir, "child")
		cmd := exec.CommandContext(t.Context(), "sh", "-c", `sleep 60 & echo $! >"$1"; wait`, "sh", child)
		Detach(cmd)
		require.NoError(t, cmd.Start())
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		waitFile(t, child)
		pid := testkit.ReadPID(t, child)

		sid, err := getsid(cmd.Process.Pid)
		require.NoError(t, err)
		assert.Equal(t, cmd.Process.Pid, sid)
		pgid, err := syscall.Getpgid(pid)
		require.NoError(t, err)
		assert.Equal(t, cmd.Process.Pid, pgid, "the child is in the group of the process")

		require.NoError(t, Stop(cmd))
		code, ok := Exit(<-done)
		require.True(t, ok)
		assert.Equal(t, 128+int(syscall.SIGTERM), code)
		assert.Eventually(t, testkit.Gone(pid), 5*time.Second, 20*time.Millisecond)
		require.ErrorIs(t, Stop(cmd), os.ErrProcessDone, "gone")
		require.ErrorIs(t, Stop(&exec.Cmd{}), os.ErrProcessDone, "never started")
	})

	t.Run("Kill ends what ignores Stop", func(t *testing.T) {
		ready := filepath.Join(t.TempDir(), "ready")
		cmd := exec.CommandContext(t.Context(), "sh", "-c", `trap '' TERM; touch "$1"; while :; do sleep 1; done`, "sh", ready)
		Detach(cmd)
		require.NoError(t, cmd.Start())
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		waitFile(t, ready)

		require.NoError(t, Stop(cmd))
		select {
		case err := <-done:
			require.FailNow(t, "SIGTERM was not ignored", "%v", err)
		case <-time.After(100 * time.Millisecond):
		}
		require.NoError(t, Kill(cmd))
		code, ok := Exit(<-done)
		require.True(t, ok)
		assert.Equal(t, 128+int(syscall.SIGKILL), code)
		// Its sleep goes a moment later: init reaps it.
		assert.Eventually(t, func() bool { return errors.Is(Kill(cmd), os.ErrProcessDone) }, 5*time.Second, 20*time.Millisecond, "gone")
	})
}

func TestExit(t *testing.T) {
	tests := []struct {
		script string
		code   int
	}{
		{"exit 1", 1},
		{"exit 143", 143},
		{"kill -TERM $$", 128 + int(syscall.SIGTERM)},
		{"kill -INT $$", 128 + int(syscall.SIGINT)},
		{"kill -KILL $$", 128 + int(syscall.SIGKILL)},
	}
	for _, tt := range tests {
		t.Run(tt.script, func(t *testing.T) {
			code, ok := Exit(exec.CommandContext(t.Context(), "sh", "-c", tt.script).Run())
			require.True(t, ok)
			assert.Equal(t, tt.code, code)
		})
	}

	t.Run("not an exit", func(t *testing.T) {
		_, ok := Exit(errors.New("boom"))
		assert.False(t, ok)
		_, ok = Exit(nil)
		assert.False(t, ok)
	})
}

func TestLookPath(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "harness")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755)) //nolint:gosec // an executable is the point
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plain"), nil, 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "subdir"), 0o755))

	tests := []struct {
		name, bin, path, want string
	}{
		{"found", "harness", "/nonexistent" + string(os.PathListSeparator) + dir, bin},
		{"the first directory wins", "harness", dir + string(os.PathListSeparator) + "/bin", bin},
		{"not executable", "plain", dir, ""},
		{"a directory", "subdir", dir, ""},
		{"a relative directory is skipped", "harness", ".", ""},
		{"empty", "harness", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.name == "a relative directory is skipped" {
				t.Chdir(dir)
			}
			got, err := LookPath(tt.bin, tt.path)
			if tt.want == "" {
				require.ErrorIs(t, err, exec.ErrNotFound)

				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("the error names the binary", func(t *testing.T) {
		_, err := LookPath("harness", "")
		assert.EqualError(t, err, fmt.Sprintf("exec: %q: executable file not found in $PATH", "harness"))
	})
}
