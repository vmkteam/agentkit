//go:build live && unix

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/internal/testkit"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const liveImage = "debian:stable-slim"

// docker runs the docker client for a check of the test.
func docker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(context.Background(), "docker", args...).CombinedOutput()
	require.NoError(t, err, "docker %v: %s", args, out)

	return strings.TrimSpace(string(out))
}

func TestLiveDocker(t *testing.T) {
	if exec.CommandContext(t.Context(), "docker", "info").Run() != nil {
		t.Skip("docker is not running")
	}
	d := agentkit.Docker{Image: liveImage}
	sh := func(script string) agentkit.Cmd { return agentkit.Cmd{Bin: "sh", Args: []string{"-c", script}} }

	t.Run("stdin to stdout, the working directory", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "note.txt"), []byte("in the dir\n"), 0o600))
		var out bytes.Buffer
		c := sh("cat; cat note.txt; pwd")
		c.Dir, c.Stdin = dir, "the prompt\n"
		require.NoError(t, d.Exec(t.Context(), c, &out))
		assert.Equal(t, "the prompt\nin the dir\n/work\n", out.String())
	})

	t.Run("the exit code and stderr", func(t *testing.T) {
		err := d.Exec(t.Context(), sh("echo boom >&2; exit 3"), nil)
		var ee *agentkit.ExitError
		require.ErrorAs(t, err, &ee)
		assert.Equal(t, 3, ee.Code)
		assert.Equal(t, "boom", ee.Stderr)
	})

	t.Run("a variable goes without its value in the arguments", func(t *testing.T) {
		var out bytes.Buffer
		c := sh(`echo "$AGENTKIT_SECRET $TZ"`)
		c.Env = []string{"AGENTKIT_SECRET=s3cret"}
		require.NoError(t, d.Exec(t.Context(), c, &out))
		assert.Equal(t, "s3cret "+hostZone(), strings.TrimSpace(out.String()))
	})

	t.Run("a cancel stops the container", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		lines, ch := testkit.Lines()
		done := make(chan error, 1)
		go func() { done <- d.Exec(ctx, sh("echo started; sleep 60"), lines) }()
		assert.Equal(t, "started", testkit.NextLine(t, ch))

		start := time.Now()
		cancel()
		err := <-done
		assert.Less(t, time.Since(start), 15*time.Second)
		assert.Equal(t, agentkit.Cancelled, agentkit.ReasonOf(err), "%v", err)
		assert.Empty(t, docker(t, "ps", "-a", "--filter", "name=agentkit-", "--format", "{{.Names}}"), "no container is left")
	})

	t.Run("a harness that ignores SIGTERM is stopped by name", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		lines, ch := testkit.Lines()
		done := make(chan error, 1)
		go func() { done <- d.Exec(ctx, sh("trap '' TERM; echo started; sleep 60"), lines) }()
		assert.Equal(t, "started", testkit.NextLine(t, ch))

		cancel()
		err := <-done
		assert.Equal(t, agentkit.Cancelled, agentkit.ReasonOf(err), "%v", err)
		assert.Empty(t, docker(t, "ps", "-a", "--filter", "name=agentkit-", "--format", "{{.Names}} {{.Status}}"),
			"stopped and removed when Exec returns")
	})

	t.Run("a cancel while the container is being created leaves none", func(t *testing.T) {
		for _, ms := range []int{0, 20, 50, 80, 120} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Duration(ms)*time.Millisecond+time.Microsecond)
			err := d.Exec(ctx, sh("sleep 60"), io.Discard)
			cancel()
			assert.Equal(t, agentkit.Timeout, agentkit.ReasonOf(err), "%v", err)
			require.NotErrorIs(t, err, agentkit.ErrContainerCleanup)
			assert.Empty(t, docker(t, "ps", "-a", "--filter", "name=agentkit-", "--format", "{{.Names}} {{.Status}}"),
				"cancelled after %d ms", ms)
		}
	})

	t.Run("a cancel while volumes are filled from the image, for a second or so", func(t *testing.T) {
		v := agentkit.Docker{Image: liveImage}
		for _, dir := range []string{"/usr/share", "/var"} {
			name := "agentkit-live-" + strings.ToLower(rand.Text()[:8])
			v.Volumes = append(v.Volumes, name+":"+dir)
			t.Cleanup(func() { _ = exec.CommandContext(context.Background(), "docker", "volume", "rm", "-f", name).Run() })
		}
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		err := v.Exec(ctx, sh("sleep 60"), io.Discard)
		assert.Equal(t, agentkit.Timeout, agentkit.ReasonOf(err), "%v", err)
		require.NotErrorIs(t, err, agentkit.ErrContainerCleanup)
		time.Sleep(5 * time.Second) // one the daemon went on creating would be there by now
		assert.Empty(t, docker(t, "ps", "-a", "--filter", "name=agentkit-", "--format", "{{.Names}} {{.Status}}"))
	})

	t.Run("the user, and the home under the mounts", func(t *testing.T) {
		home := t.TempDir()
		creds := filepath.Join(t.TempDir(), "creds.json")
		require.NoError(t, os.WriteFile(creds, []byte("login\n"), 0o644))
		u := agentkit.Docker{Image: liveImage, User: strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid()), Home: home,
			Mounts: []string{creds + ":/home/agent/.creds.json:ro"}}
		var out bytes.Buffer
		require.NoError(t, u.Exec(t.Context(), sh(`id -u; echo "$HOME"; cat ~/.creds.json; touch ~/written; touch ~/.creds.json 2>&1 || echo read-only`), &out))
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		require.GreaterOrEqual(t, len(lines), 4, out.String())
		assert.Equal(t, strconv.Itoa(os.Getuid()), lines[0])
		assert.Equal(t, "/home/agent", lines[1])
		assert.Equal(t, "login", lines[2], "the mount lies over the home")
		assert.Equal(t, "read-only", lines[len(lines)-1])
		assert.FileExists(t, filepath.Join(home, "written"), "HOME is writable and the host's")
	})

	t.Run("EnsureAgents fills a volume once per image", func(t *testing.T) {
		image := "agentkit-live-agents:" + strings.ToLower(rand.Text()[:8])
		volume := "agentkit-live-" + strings.ToLower(rand.Text()[:8])
		t.Cleanup(func() {
			_ = exec.CommandContext(context.Background(), "docker", "volume", "rm", "-f", volume).Run()
			_ = exec.CommandContext(context.Background(), "docker", "rmi", "-f", image).Run()
		})
		build := func(word string) {
			dir := t.TempDir()
			// USER nobody: the image of an agent often is not root's, and the
			// volume is filled all the same.
			dockerfile := "FROM " + liveImage + "\nRUN mkdir /agents && printf '#!/bin/sh\\necho " + word + "\\n' > /agents/fake && chmod +x /agents/fake\nUSER nobody\n"
			require.NoError(t, os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o600))
			docker(t, "build", "-q", "-t", image, dir)
		}
		run := func() string {
			var out bytes.Buffer
			require.NoError(t, agentkit.Docker{Image: liveImage, Agents: volume}.Exec(t.Context(), agentkit.Cmd{Bin: "fake"}, &out))

			return strings.TrimSpace(out.String())
		}

		build("fake-1")
		require.NoError(t, agentkit.EnsureAgents(t.Context(), volume, image))
		assert.Equal(t, "fake-1", run(), "/agents/<bin> from the volume")

		// A file the second call would remove if it filled the volume again.
		docker(t, "run", "--rm", "-v", volume+":/dst", liveImage, "touch", "/dst/kept")
		require.NoError(t, agentkit.EnsureAgents(t.Context(), volume, image))
		docker(t, "run", "--rm", "-v", volume+":/dst", liveImage, "test", "-f", "/dst/kept")

		build("fake-2")
		require.NoError(t, agentkit.EnsureAgents(t.Context(), volume, image))
		assert.Equal(t, "fake-2", run(), "a rebuilt image fills the volume again")
		err := exec.CommandContext(t.Context(), "docker", "run", "--rm", "-v", volume+":/dst", liveImage, "test", "-f", "/dst/kept").Run()
		assert.Error(t, err, "the old content is gone")
	})
}

// hostZone is the zone the container should get: the one /etc/localtime of
// this machine links to, as Docker reads it.
func hostZone() string {
	target, err := os.Readlink("/etc/localtime")
	if err != nil {
		return ""
	}
	_, zone, _ := strings.Cut(filepath.ToSlash(target), "zoneinfo/")

	return zone
}
