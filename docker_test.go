package agentkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/fakebin"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDockerArgs(t *testing.T) {
	dir := t.TempDir()
	var tz []string
	if zone := hostZone(); zone != "" {
		tz = []string{"-e", "TZ=" + zone}
	}

	t.Run("everything", func(t *testing.T) {
		d := Docker{Image: "agents:1", Network: "net", User: "1000:1000", Agents: "agents-vol", Home: "/srv/home",
			Mounts: []string{"/srv/creds.json:/home/agent/.claude/.credentials.json:ro"}, Volumes: []string{"go-cache:/go"}}
		c := Cmd{Bin: "claude", Args: []string{"-p", "--verbose"}, Dir: dir,
			Env: []string{"ANTHROPIC_API_KEY=sk-secret", "X=1", "X=2"}}
		args, clientEnv, err := d.args("agentkit-1", c)
		require.NoError(t, err)
		assert.Equal(t, slices.Concat(
			[]string{"run", "--rm", "-i", "--init", "--name", "agentkit-1", "--user", "1000:1000",
				"--mount", `type=bind,"source=` + dir + `",target=/work`, "-w", "/work",
				"-v", "agents-vol:/agents:ro", "-v", "/srv/home:/home/agent", "-e", "HOME=/home/agent",
				"-v", "/srv/creds.json:/home/agent/.claude/.credentials.json:ro", "-v", "go-cache:/go",
				"--network", "net", "-e", "ANTHROPIC_API_KEY", "-e", "X"},
			tz,
			[]string{"agents:1", "/agents/claude", "-p", "--verbose"},
		), args)
		assert.NotContains(t, args, "ANTHROPIC_API_KEY=sk-secret")
		assert.Equal(t, c.Env, clientEnv, "the values reach the container through the client's environment")
	})

	t.Run("what configures the client goes with its value, and the client keeps its own", func(t *testing.T) {
		c := Cmd{Bin: "sh", Env: []string{"PATH=/opt/tools/bin", "HOME=/x", "DOCKER_HOST=tcp://dind:2375", "TOKEN=t", "DOCKER_AUTH_CONFIG={}"}}
		args, clientEnv, err := Docker{Image: "i"}.args("n", c)
		require.NoError(t, err)
		for _, kv := range []string{"PATH=/opt/tools/bin", "HOME=/x", "DOCKER_HOST=tcp://dind:2375"} {
			assert.Contains(t, args, kv)
		}
		assert.Contains(t, args, "TOKEN")
		assert.Contains(t, args, "DOCKER_AUTH_CONFIG", "a secret of docker by its name alone")
		assert.Equal(t, []string{"TOKEN=t", "DOCKER_AUTH_CONFIG={}"}, clientEnv)
	})

	t.Run("a colon and a comma in the working directory", func(t *testing.T) {
		args, _, err := Docker{Image: "i"}.args("n", Cmd{Bin: "sh", Dir: "/srv/a:b,c"})
		require.NoError(t, err)
		assert.Contains(t, args, `type=bind,"source=/srv/a:b,c",target=/work`)
	})

	t.Run("the least", func(t *testing.T) {
		args, _, err := Docker{Image: "debian:stable-slim"}.args("agentkit-2", Cmd{Bin: "cat"})
		require.NoError(t, err)
		assert.Equal(t, slices.Concat(
			[]string{"run", "--rm", "-i", "--init", "--name", "agentkit-2"},
			tz,
			[]string{"debian:stable-slim", "cat"},
		), args)
	})

	t.Run("a binary with a path stays as it is", func(t *testing.T) {
		args, _, err := Docker{Image: "i", Agents: "v"}.args("n", Cmd{Bin: "/usr/local/bin/codex"})
		require.NoError(t, err)
		assert.Equal(t, "/usr/local/bin/codex", args[len(args)-1])
	})

	t.Run("only Codex runs without the seccomp profile", func(t *testing.T) {
		for bin, want := range map[string]bool{"codex": true, "/usr/local/bin/codex": true, "claude": false, "opencode": false} {
			args, _, err := Docker{Image: "i"}.args("n", Cmd{Bin: bin})
			require.NoError(t, err)
			assert.Equal(t, want, slices.Contains(args, "seccomp=unconfined"), bin)
		}
	})

	t.Run("the zone is that of this process", func(t *testing.T) {
		for tz, want := range map[string]string{"America/New_York": "America/New_York", ":Asia/Tokyo": "Asia/Tokyo", "": "UTC"} {
			t.Setenv("TZ", tz)
			args, _, err := Docker{Image: "i"}.args("n", Cmd{Bin: "sh"})
			require.NoError(t, err)
			assert.Contains(t, args, "TZ="+want)
		}
	})

	t.Run("a relative directory is made absolute", func(t *testing.T) {
		t.Chdir(dir)
		args, _, err := Docker{Image: "i"}.args("n", Cmd{Bin: "cat", Dir: "."})
		require.NoError(t, err)
		abs, _ := filepath.Abs(".")
		assert.Contains(t, args, `type=bind,"source=`+abs+`",target=/work`)
	})

	t.Run("no image", func(t *testing.T) {
		err := Docker{}.Exec(t.Context(), Cmd{Bin: "cat"}, nil)
		require.ErrorContains(t, err, "no image")
	})

	t.Run("a context done before the run starts nothing", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := Docker{Image: "i"}.Exec(ctx, Cmd{Bin: "cat"}, nil)
		require.ErrorIs(t, err, context.Canceled)
	})
}

// dockerRun is the client of a run in the fake docker of these tests: it goes on
// until its container has ended, or until it is left, which it tells.
const dockerRun = `run) echo started; trap 'mkdir "$d/left"; exit 143' TERM; while [ ! -d "$d/ended" ]; do sleep 0.02; done; exit 143;;
`

// TestDockerCancel cancels a run; each docker answers about the container as the
// real one does at that moment of its life.
func TestDockerCancel(t *testing.T) {
	tests := []struct {
		name, docker string
		want         []string // the commands after run
		left         bool     // the client was ended, not waited for
		unconfirmed  []string // what the error says of a container not known to be gone
	}{
		{
			name: "it runs: stopped, and --rm removes it a little later",
			docker: `container) if [ ! -d "$d/ended" ] || mkdir "$d/removing" 2>/dev/null; then echo 0123abc; fi;;
stop) mkdir "$d/ended";;
rm) echo "Error response from daemon: removal of container x is already in progress" >&2; exit 1;;`,
			want: []string{"container", "stop", "rm", "container", "stop", "rm", "container"},
		},
		{
			name: "created and not started: stop does nothing to it",
			docker: `container) [ -d "$d/ended" ] || echo 0123abc;;
stop) ;;
rm) mkdir "$d/ended";;`,
			want: []string{"container", "stop", "rm", "container"},
		},
		{
			name: "still being created: the client is waited for, or nobody would know of it",
			docker: `container) if [ -d "$d/three" ]; then [ -d "$d/ended" ] || echo 0123abc
	elif [ -d "$d/two" ]; then mkdir "$d/three"; elif [ -d "$d/one" ]; then mkdir "$d/two"; else mkdir "$d/one"; fi;;
image) if mkdir "$d/erred" 2>/dev/null; then echo "one error is not an answer" >&2; exit 1; fi;;
stop) ;;
rm) mkdir "$d/ended";;`,
			want: []string{"container", "image", "container", "image", "container", "image", "container", "stop", "rm", "container"},
		},
		{
			name: "docker does not say once what is there: the container is stopped by its name all the same",
			docker: `container) if mkdir "$d/erred" 2>/dev/null; then echo "timeout" >&2; exit 1; fi; [ -d "$d/ended" ] || echo 0123abc;;
stop) mkdir "$d/ended";;
rm) ;;`,
			want: []string{"container", "stop", "rm", "container"},
		},
		{
			name:        "the daemon does not answer",
			docker:      `container|stop|rm) echo "daemon unavailable" >&2; exit 1;;`,
			want:        append(slices.Repeat([]string{"container", "stop", "rm"}, dockerTries-1), "container"),
			left:        true,
			unconfirmed: []string{"daemon unavailable"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := fakebin.InstallScript(t, "docker", `case "$1" in
`+dockerRun+tt.docker+`
*) echo "unknown command: $*" >&2; exit 125;;
esac
`)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := Docker{Image: "i"}.Exec(ctx, Cmd{Bin: "cat"}, writerFunc(func([]byte) { cancel() }))
			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, Cancelled, ReasonOf(err))
			assert.Equal(t, tt.unconfirmed != nil, errors.Is(err, ErrContainerCleanup))

			calls := fake.Calls()
			name := calls[0].Args[slices.Index(calls[0].Args, "--name")+1]
			got := make([]string, 0, len(calls))
			for _, c := range calls[1:] {
				got = append(got, c.Args[0])
				switch c.Args[0] {
				case "image":
					assert.Equal(t, "i", c.Args[len(c.Args)-1])
				case "stop":
					assert.Equal(t, []string{"stop", "-t", "5", name}, c.Args, "a flag every release of docker has")
				default:
					assert.Contains(t, c.Args[len(c.Args)-1], name)
				}
			}
			assert.Equal(t, tt.want, got, "Exec returns once the container is gone")
			_, serr := os.Stat(filepath.Join(fake.Dir(), "left"))
			assert.Equal(t, tt.left, serr == nil)
			for _, text := range tt.unconfirmed {
				require.ErrorContains(t, err, text)
				require.ErrorContains(t, err, name)
			}
		})
	}
}

// TestDockerCancelPull: a cancel while the image is pulled, which takes minutes,
// ends the client: there is no container to wait for.
func TestDockerCancelPull(t *testing.T) {
	fake := fakebin.InstallScript(t, "docker", `case "$1" in
`+dockerRun+`container) ;;
image) echo "Error response from daemon: No such image: i" >&2; exit 1;;
esac
`)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := Docker{Image: "i"}.Exec(ctx, Cmd{Bin: "cat"}, io.Discard)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotErrorIs(t, err, context.Canceled, "the end of the client is not the caller's")
	assert.Equal(t, Timeout, ReasonOf(err))
	require.NotErrorIs(t, err, ErrContainerCleanup)
	assert.DirExists(t, filepath.Join(fake.Dir(), "left"))
	assert.Less(t, time.Since(start), 5*time.Second)
}

// TestDockerCancelPulled: the image came just as the client was ended for the
// pull of it, and the daemon has its request.
func TestDockerCancelPulled(t *testing.T) {
	fake := fakebin.InstallScript(t, "docker", `case "$1" in
`+dockerRun+`container) if [ -d "$d/left" ] && [ ! -d "$d/ended" ] && ! mkdir "$d/creating" 2>/dev/null; then echo 0123abc; fi;;
image) exit 1;;
stop) ;;
rm) mkdir "$d/ended";;
esac
`)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err := Docker{Image: "i"}.Exec(ctx, Cmd{Bin: "cat"}, io.Discard)
	assert.Equal(t, Timeout, ReasonOf(err))
	require.NotErrorIs(t, err, ErrContainerCleanup)
	assert.DirExists(t, filepath.Join(fake.Dir(), "ended"), "its container is removed")
}

// TestDockerClientStays: a client that does not end with its container is ended.
func TestDockerClientStays(t *testing.T) {
	fake := fakebin.InstallScript(t, "docker", `case "$1" in
run) trap 'mkdir "$d/left"; exit 143' TERM; while :; do sleep 0.05; done;;
container) [ -d "$d/ended" ] || echo 0123abc;;
stop) mkdir "$d/ended";;
esac
`)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	err := Docker{Image: "i"}.Exec(ctx, Cmd{Bin: "cat"}, io.Discard)
	assert.Equal(t, Timeout, ReasonOf(err))
	require.NotErrorIs(t, err, ErrContainerCleanup)
	assert.DirExists(t, filepath.Join(fake.Dir(), "left"))
}

func TestCleanupError(t *testing.T) {
	err := errors.Join(context.Canceled, cleanupError("agentkit-x", fmt.Errorf("docker: %w", context.DeadlineExceeded)))
	require.ErrorIs(t, err, ErrContainerCleanup)
	require.ErrorContains(t, err, "agentkit-x")
	assert.Equal(t, Cancelled, ReasonOf(err), "the deadline is the cleanup's, not the caller's")
}

// TestLookupCleanup: past its own deadline a second command says so in words,
// and still that its container may be there.
func TestLookupCleanup(t *testing.T) {
	fakebin.InstallScript(t, "docker", `case "$1" in
run) trap 'exit 143' TERM; while :; do sleep 0.05; done;;
*) echo "daemon unavailable" >&2; exit 1;;
esac
`)
	err := lookup(t.Context(), Docker{Image: "i"}, Cmd{Bin: "codex"}, io.Discard, 300*time.Millisecond)
	require.ErrorIs(t, err, ErrContainerCleanup)
	require.ErrorContains(t, err, "codex: no answer in 300ms")
	require.NotErrorIs(t, err, context.DeadlineExceeded, "the caller set no deadline")
}

// writerFunc is a stdout that calls the function with each write.
type writerFunc func(p []byte)

func (f writerFunc) Write(p []byte) (int, error) {
	f(p)

	return len(p), nil
}

func TestEnsureAgentsVolumeName(t *testing.T) {
	for _, volume := range []string{"/tmp/agents", "./agents", "../x", "", "a b"} {
		err := EnsureAgents(t.Context(), volume, "agents:latest")
		require.ErrorContains(t, err, "not a volume name", volume)
	}
}

// TestEnsureAgentsCancel: the container that fills the volume is removed as the
// one of a run is.
func TestEnsureAgentsCancel(t *testing.T) {
	fake := fakebin.InstallScript(t, "docker", `case "$1" in
image) echo sha256:1;;
run) : > "$d/running"; while [ ! -d "$d/removed" ]; do sleep 0.02; done; exit 137;;
stop) ;;
container) [ -d "$d/removed" ] || echo 0123abc;;
rm) mkdir "$d/removed";;
esac
`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		assert.Eventually(t, func() bool {
			_, err := os.Stat(filepath.Join(fake.Dir(), "running"))

			return err == nil
		}, 10*time.Second, 10*time.Millisecond)
		cancel()
	}()
	require.ErrorIs(t, EnsureAgents(ctx, "agents", "agents:latest"), context.Canceled)
	assert.DirExists(t, filepath.Join(fake.Dir(), "removed"))
}

// TestRunDirectory: an empty Dir is the current directory wherever the harness
// runs — an Executor over Docker mounts the project too.
func TestRunDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	wd, err := os.Getwd()
	require.NoError(t, err)
	for name, ex := range map[string]Executor{
		"value": Docker{Image: "i"}, "pointer": &Docker{Image: "i"}, "a wrapper": struct{ Executor }{Docker{Image: "i"}},
	} {
		t.Run(name, func(t *testing.T) {
			fake := fakebin.Install(t, "docker", fakebin.Reply{})
			_, err := Run(t.Context(), Spec{Harness: Claude, Prompt: "review", Exec: ex})
			require.Error(t, err, "the fake answers nothing")
			assert.Contains(t, fake.Last().Args, `type=bind,"source=`+wd+`",target=/work`)
		})
	}
}

func TestDockerHeaders(t *testing.T) {
	args, env, err := Docker{Image: "i"}.args("n", Cmd{Bin: "cat", Env: []string{"DOCKER_CUSTOM_HEADERS=X-Token=example-only"}})
	require.ErrorContains(t, err, "DOCKER_CUSTOM_HEADERS")
	assert.NotContains(t, err.Error(), "example-only")
	assert.Empty(t, args)
	assert.Empty(t, env)
}
