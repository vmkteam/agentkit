package fakebin

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/internal/proc"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// run starts the fake "harness" through PATH as a harness would be started.
func run(ctx context.Context, stdin string, args ...string) (stdout, stderr string, err error) {
	cmd := proc.Command(ctx, "harness", args...)
	var out, errOut bytes.Buffer
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err = proc.Run(cmd)

	return out.String(), errOut.String(), err
}

func TestInstall(t *testing.T) {
	t.Run("plays back the output and the exit code", func(t *testing.T) {
		Install(t, "harness", Reply{Stdout: []byte("{\"a\":1}\n{\"b\":2}\n"), Stderr: []byte("boom\n"), Exit: 3})

		stdout, stderr, err := run(t.Context(), "")
		assert.Equal(t, "{\"a\":1}\n{\"b\":2}\n", stdout)
		assert.Equal(t, "boom\n", stderr)
		code, ok := proc.Exit(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, 3, code)
	})

	t.Run("keeps the arguments, stdin and environment of each call", func(t *testing.T) {
		b := Install(t, "harness", Reply{})
		t.Setenv("FAKEBIN_TEST", "seen")
		arg := "{\"mcpServers\":{}}\nwith a newline and 'quotes'"

		_, _, err := run(t.Context(), "the prompt\nin two lines", "-p", arg, "")
		require.NoError(t, err)
		_, _, err = run(t.Context(), "", "second")
		require.NoError(t, err)

		calls := b.Calls()
		require.Len(t, calls, 2)
		assert.Equal(t, []string{"-p", arg, ""}, calls[0].Args)
		assert.Equal(t, "the prompt\nin two lines", calls[0].Stdin)
		v, ok := calls[0].Getenv("FAKEBIN_TEST")
		assert.True(t, ok)
		assert.Equal(t, "seen", v)
		assert.Equal(t, []string{"second"}, b.Last().Args)
		assert.Positive(t, calls[0].PID)
		assert.NotEqual(t, calls[0].PID, calls[1].PID)
	})

	t.Run("answers by a word in the arguments", func(t *testing.T) {
		Install(t, "harness", Reply{Stdout: []byte("run\n")}).
			On("--version", Reply{Stdout: []byte("2.1.326 (Claude Code)\n")}).
			On("export", Reply{Stdout: []byte("{}\n"), Exit: 1})

		out, _, err := run(t.Context(), "", "--version")
		require.NoError(t, err)
		assert.Equal(t, "2.1.326 (Claude Code)\n", out)

		out, _, err = run(t.Context(), "", "session", "export", "id")
		assert.Equal(t, "{}\n", out)
		code, _ := proc.Exit(err)
		assert.Equal(t, 1, code)

		out, _, err = run(t.Context(), "", "-p")
		require.NoError(t, err)
		assert.Equal(t, "run\n", out)
	})

	t.Run("a flag answers with its value joined, a word does not", func(t *testing.T) {
		b := Install(t, "harness", Reply{Stdout: []byte("first\n")}).
			On("--resume", Reply{Stdout: []byte("resumed\n")}).
			On("export", Reply{Stdout: []byte("{}\n")})
		for _, tt := range []struct{ arg, want string }{
			{"--resume", "resumed\n"}, {"--resume=id", "resumed\n"}, {"--resume-at=id", "first\n"}, {"export=x", "first\n"},
		} {
			out, _, err := run(t.Context(), "", tt.arg)
			require.NoError(t, err)
			assert.Equal(t, tt.want, out, tt.arg)
		}

		b.On("--resume", Reply{Stdout: []byte("again\n")})
		out, _, err := run(t.Context(), "", "--resume=id")
		require.NoError(t, err)
		assert.Equal(t, "again\n", out, "a word added again has the new reply")
	})

	t.Run("the first of many words wins", func(t *testing.T) {
		b := Install(t, "harness", Reply{})
		for i := range 12 {
			b.On("w"+strconv.Itoa(i), Reply{Stdout: []byte(strconv.Itoa(i))})
		}
		out, _, err := run(t.Context(), "", "w11", "w10", "w2")
		require.NoError(t, err)
		assert.Equal(t, "2", out)
	})

	t.Run("a record is seen whole, and by this user alone", func(t *testing.T) {
		b := Install(t, "harness", Reply{})
		done := make(chan error, 1)
		go func() {
			_, _, err := run(t.Context(), "")
			done <- err
		}()
		for len(b.Calls()) == 0 { // as often as it goes: the pid must not be read half written
			runtime.Gosched()
		}
		assert.Positive(t, b.Last().PID)
		require.NoError(t, <-done)
		info, err := os.Stat(filepath.Join(b.Dir(), "calls", "0", "env"))
		require.NoError(t, err)
		assert.Zero(t, info.Mode().Perm()&0o077, "it has the environment")
	})

	for _, tt := range []struct {
		name string
		exit int
		want int
	}{
		{"a hanging binary stops on a cancel with 143", 0, 143},
		{"a hanging binary stops with the code of its reply", 1, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := Install(t, "harness", Reply{Stdout: []byte("started\n"), Exit: tt.exit, Hang: true})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			started := make(chan struct{})
			var once sync.Once
			cmd := proc.Command(ctx, "harness")
			cmd.Stdout = proc.NewLines(func([]byte) { once.Do(func() { close(started) }) })
			done := make(chan error, 1)
			go func() { done <- proc.Run(cmd) }()

			// The output comes after the trap is set: a cancel before it
			// would kill the shell by the signal.
			select {
			case <-started:
			case <-time.After(10 * time.Second):
				require.FailNow(t, "no output from the binary")
			}
			assert.Equal(t, cmd.Process.Pid, b.Last().PID, "a call is seen while the binary runs")
			start := time.Now()
			cancel()
			err := <-done
			assert.Less(t, time.Since(start), proc.WaitDelay, "stopped by SIGTERM, not by SIGKILL")
			code, ok := proc.Exit(err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tt.want, code)
		})
	}

	t.Run("the binary is found on PATH", func(t *testing.T) {
		b := Install(t, "harness", Reply{})
		path, err := exec.LookPath("harness")
		require.NoError(t, err)
		assert.Equal(t, b.Path(), path)
	})
}
