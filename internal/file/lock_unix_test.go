//go:build unix

package file

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")

	t.Run("one holder at a time", func(t *testing.T) {
		unlock, err := Lock(t.Context(), path)
		require.NoError(t, err)

		got := make(chan error, 1)
		go func() {
			second, err := Lock(t.Context(), path)
			if err == nil {
				second()
			}
			got <- err
		}()
		select {
		case err := <-got:
			require.FailNow(t, "a second holder while the first holds it", "%v", err)
		case <-time.After(100 * time.Millisecond):
		}
		unlock()
		select {
		case err := <-got:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the lock was not released")
		}
	})

	t.Run("the wait ends with the context", func(t *testing.T) {
		unlock, err := Lock(t.Context(), path)
		require.NoError(t, err)
		defer unlock()

		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		_, err = Lock(ctx, path)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("a directory not there", func(t *testing.T) {
		_, err := Lock(t.Context(), filepath.Join(t.TempDir(), "no", "lock"))
		require.Error(t, err)
	})

	t.Run("the file stays", func(t *testing.T) {
		unlock, err := Lock(t.Context(), path)
		require.NoError(t, err)
		unlock()
		assert.FileExists(t, path)
	})
}

// TestReadFIFO: a pipe in place of a file, in a project someone else made, does
// not hold whoever reads it: no writer ever comes.
func TestReadFIFO(t *testing.T) {
	dir := t.TempDir()
	pipe := filepath.Join(dir, ".git")
	require.NoError(t, syscall.Mkfifo(pipe, 0o600))
	link := filepath.Join(dir, "link")
	require.NoError(t, os.Symlink(pipe, link))
	for name, read := range map[string]func(){
		"a file": func() {
			_, err := ReadExisting(pipe)
			assert.ErrorContains(t, err, "not a regular file")
		},
		"by a link": func() {
			_, err := Read(link)
			assert.ErrorContains(t, err, "not a regular file")
		},
		"the .git of a worktree": func() { assert.Empty(t, WorktreeMain(pipe)) },
	} {
		t.Run(name, func(t *testing.T) {
			done := make(chan struct{})
			go func() {
				defer close(done)
				read()
			}()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("it waits for a writer")
			}
		})
	}
}
