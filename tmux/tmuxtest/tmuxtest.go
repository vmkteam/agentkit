// Package tmuxtest gives a test a tmux server of its own, on its own socket,
// with the config of a user that breaks a naive order of commands.
package tmuxtest

import (
	"cmp"
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/vmkteam/agentkit/tmux"
)

// conf is the .tmux.conf of a user the windows of a consumer must withstand:
// windows numbered from 1, renamed by their programs and by tmux, sessions
// killed once no client is attached. A pane stays after its process exits,
// so a test can read what a program that quit left on the screen.
const conf = `set -g base-index 1
setw -g allow-rename on
setw -g automatic-rename on
set -g destroy-unattached on
setw -g remain-on-exit on
`

// New is a client of a tmux server of the test's own, started by its first
// NewSession. At the end of the test the server is killed and its socket file
// removed. Without tmux the test is skipped.
func New(t testing.TB) *tmux.Client {
	t.Helper()
	if _, err := exec.LookPath(tmux.Bin); err != nil {
		t.Skip("tmux is not installed")
	}
	path := filepath.Join(t.TempDir(), "tmux.conf")
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}

	c := &tmux.Client{Socket: "agentkit-test-" + rand.Text(), Config: path}
	t.Cleanup(func() {
		_ = c.KillServer(context.Background())
		// kill-server leaves the socket file: tmux -L keeps it at
		// $TMUX_TMPDIR (empty is /tmp)/tmux-<uid>/<name>.
		_ = os.Remove(filepath.Join(cmp.Or(os.Getenv("TMUX_TMPDIR"), "/tmp"), "tmux-"+strconv.Itoa(os.Getuid()), c.Socket)) //nolint:gosec // the socket of the test's own server
	})

	return c
}
