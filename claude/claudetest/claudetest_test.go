package claudetest

import (
	"bufio"
	"bytes"
	"io"
	"io/fs"
	"os/exec"
	"strings"
	"syscall"
	"testing"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/internal/record"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecords(t *testing.T) {
	t.Run("the records of runs are of the tested release", func(t *testing.T) {
		assert.Equal(t, claude.TestedVersion, record.Release(records, ""))
	})

	t.Run("every record of a run loads", func(t *testing.T) {
		names := record.Scenarios(records, "")
		assert.Contains(t, names, "exec-ok")
		for _, name := range names {
			r, err := Load(name)
			require.NoError(t, err, name)
			assert.NotEmpty(t, r.Stdout, name)
			assert.Equal(t, "-p", r.Args[0], name)
		}
	})

	t.Run("a wrong name", func(t *testing.T) {
		for _, name := range []string{"exec-gone", claude.TestedVersion + "/exec-ok"} {
			_, err := Load(name)
			require.ErrorIs(t, err, fs.ErrNotExist, name)
		}
	})

	t.Run("the records of a live session: each kind", func(t *testing.T) {
		for _, kind := range []string{"hook", "status", "transcript"} {
			names := Files(kind)
			require.NotEmpty(t, names, kind)
			for _, name := range names {
				data, err := ReadFile(kind + "/" + name)
				require.NoError(t, err)
				assert.NotEmpty(t, data, name)
			}
		}
		assert.Empty(t, Files("no-such"))
		_, err := ReadFile("hook/NoSuch.json")
		require.ErrorIs(t, err, fs.ErrNotExist)
	})
}

func TestInstall(t *testing.T) {
	t.Run("plays back the record with its exit code", func(t *testing.T) {
		name := "exec-bad-model"
		f := Install(t, name)
		rec, err := Load(name)
		require.NoError(t, err)

		cmd := exec.CommandContext(t.Context(), "claude", "-p", "--output-format=stream-json")
		cmd.Stdin = strings.NewReader("the prompt")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err = cmd.Run()

		var ee *exec.ExitError
		require.ErrorAs(t, err, &ee)
		assert.Equal(t, rec.Exit, ee.ExitCode())
		assert.Equal(t, string(rec.Stdout), stdout.String())
		assert.Equal(t, rec.Stderr, strings.TrimSpace(stderr.String()))
		assert.Equal(t, "the prompt", f.Last().Stdin)
		assert.Equal(t, []string{"-p", "--output-format=stream-json"}, f.Last().Args)
	})

	t.Run("answers --version with the record's release", func(t *testing.T) {
		Install(t, "exec-ok")
		out, err := exec.CommandContext(t.Context(), "claude", "--version").Output()
		require.NoError(t, err)
		v, err := claude.ParseVersion(string(out))
		require.NoError(t, err)
		assert.Equal(t, claude.TestedVersion, v)
	})

	t.Run("Hang waits for a cancel", func(t *testing.T) {
		Hang(t, "exec-cancel")
		cmd := exec.CommandContext(t.Context(), "claude", "-p")
		stdout, err := cmd.StdoutPipe()
		require.NoError(t, err)
		require.NoError(t, cmd.Start())
		// The record comes after the trap is set: a SIGTERM before it would
		// kill the shell by the signal.
		_, err = bufio.NewReader(stdout).ReadString('\n')
		require.NoError(t, err)
		require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
		_, _ = io.Copy(io.Discard, stdout)
		err = cmd.Wait()

		var ee *exec.ExitError
		require.ErrorAs(t, err, &ee)
		assert.Equal(t, 143, ee.ExitCode())
	})
}
