//go:build unix

package claude

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestMCPListFIFO: a pipe the project has in place of .mcp.json is an error, not a wait
// for a writer.
func TestMCPListFIFO(t *testing.T) {
	project := t.TempDir()
	path := filepath.Join(project, ".mcp.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	done := make(chan error, 1)
	go func() {
		_, err := MCP{Scope: MCPProject, Dir: project}.List()
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorContains(t, err, "not a regular file")
	case <-time.After(5 * time.Second):
		t.Fatal("it waits for a writer")
	}
}
