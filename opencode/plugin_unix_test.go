//go:build unix

package opencode

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestReadPluginFIFO: a pipe the project has in place of the plugin is an error, not a wait
// for a writer.
func TestReadPluginFIFO(t *testing.T) {
	project := t.TempDir()
	path := Plugin{Name: "guard"}.Path(project)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	done := make(chan error, 1)
	go func() {
		_, err := ReadPlugin(project, "guard")
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorContains(t, err, "not a regular file")
	case <-time.After(5 * time.Second):
		t.Fatal("it waits for a writer")
	}
}
