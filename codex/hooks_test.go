package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/internal/jsonobj"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ownHook is the consumer of the tests: its hooks are commands of its binary.
func ownHook(command string) bool { return strings.HasPrefix(command, "/opt/own/bin/own hook") }

// parseHooksFile is a hooks file of data.
func parseHooksFile(data []byte) (*HooksFile, error) {
	f, err := jsonobj.NewFile(data)

	return &HooksFile{file: f}, err
}

func TestHooksPaths(t *testing.T) {
	assert.Equal(t, filepath.Join("/h", "hooks.json"), UserHooksPath("/h"))
	assert.Equal(t, filepath.Join("/p", ".codex", "hooks.json"), ProjectHooksPath("/p"))
}

func TestHooksFileSetHooks(t *testing.T) {
	ours := []Hook{
		{Event: HookPreToolUse, Matcher: "Bash", Command: "/opt/own/bin/own hook pre && true", Timeout: 30 * time.Second, StatusMessage: "Checking"},
		{Event: HookStop, Command: "/opt/own/bin/own hook stop"},
	}

	t.Run("into an empty file", func(t *testing.T) {
		f, err := parseHooksFile(nil)
		require.NoError(t, err)
		require.NoError(t, f.SetHooks(ownHook, ours))
		want := `{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "/opt/own/bin/own hook pre && true",
            "timeout": 30,
            "statusMessage": "Checking"
          }
        ]
      }
    ],
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "/opt/own/bin/own hook stop"
          }
        ]
      }
    ]
  }
}
` // byte for byte: indented, in order, the && as it is
		assert.Equal(t, want, string(f.file.Bytes()))
		assert.Equal(t, ours, f.Hooks())
	})

	t.Run("ours stay in place before the person's: Codex keys trust by the place", func(t *testing.T) {
		f, err := parseHooksFile([]byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/opt/own/bin/own hook stop"}]},` +
			`{"hooks":[{"type":"command","command":"say done"}]}]},"x":1}`))
		require.NoError(t, err)
		before := string(f.file.Bytes())
		require.NoError(t, f.SetHooks(ownHook, ours[1:]))
		assert.Equal(t, before, string(f.file.Bytes()))

		require.NoError(t, f.SetHooks(ownHook, ours))
		assert.Equal(t, []Hook{{Event: HookStop, Command: "/opt/own/bin/own hook stop"}, {Event: HookStop, Command: "say done"}, ours[0]},
			f.Hooks(), "a new event goes to the end of the file")

		require.NoError(t, f.SetHooks(ownHook, nil))
		assert.Equal(t, []Hook{{Event: HookStop, Command: "say done"}}, f.Hooks(), "ours go, the person's moves up")
		assert.Contains(t, string(f.file.Bytes()), `"x": 1`, "a key it does not know stays")
	})

	t.Run("ours changed keeps its place, and the person's after it theirs", func(t *testing.T) {
		f, err := parseHooksFile([]byte(`{"hooks":{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/opt/own/bin/own hook pre","timeout":5}]},` +
			`{"hooks":[{"type":"command","command":"lint.sh"}]}]}}`))
		require.NoError(t, err)
		require.NoError(t, f.SetHooks(ownHook, ours[:1]))
		assert.Equal(t, []Hook{ours[0], {Event: HookPreToolUse, Command: "lint.sh"}}, f.Hooks(), "lint.sh stays the second group")
	})

	t.Run("refused", func(t *testing.T) {
		var f HooksFile
		require.Error(t, f.SetHooks(nil, ours), "no own")
		require.Error(t, f.SetHooks(ownHook, []Hook{{Event: HookStop, Command: "say done"}}), "a hook own does not claim")
		require.Error(t, f.SetHooks(ownHook, []Hook{{Event: HookStop}}), "no command")
		require.Error(t, f.SetHooks(ownHook, []Hook{{Command: "/opt/own/bin/own hook x"}}), "no event")
		assert.Empty(t, f.Hooks())

		for _, in := range []string{`{"hooks":[]}`, `{"hooks":{"Stop":{}}}`} {
			g, err := parseHooksFile([]byte(in))
			require.NoError(t, err)
			require.Error(t, g.SetHooks(ownHook, ours), in)
			assert.Empty(t, g.Hooks(), in)
		}
	})
}

// TestHookTimeout writes a timeout in whole seconds: one rounded down to none
// would be the ten minutes of a hook without one.
func TestHookTimeout(t *testing.T) {
	for _, tt := range []struct{ in, want time.Duration }{
		{0, 0}, {time.Second, time.Second}, {1500 * time.Millisecond, 2 * time.Second},
		{DefaultHookTimeout, DefaultHookTimeout},
	} {
		var f HooksFile
		require.NoError(t, f.SetHooks(ownHook, []Hook{{Event: HookStop, Command: "/opt/own/bin/own hook stop", Timeout: tt.in}}))
		assert.Equal(t, tt.want, f.Hooks()[0].Timeout, tt.in)
	}
}

func TestHookTimeoutWithoutUnit(t *testing.T) {
	for _, d := range []time.Duration{30, time.Second - 1, -time.Second} {
		var f HooksFile
		err := f.SetHooks(ownHook, []Hook{{Event: HookStop, Command: "/opt/own/bin/own hook stop", Timeout: d}})
		require.ErrorContains(t, err, "under a second", d)
		assert.Empty(t, f.Hooks())
	}
}

func TestHooksFileWrite(t *testing.T) {
	ours := []Hook{{Event: HookStop, Command: "/opt/own/bin/own hook stop"}}

	t.Run("a new file, then the same hooks again", func(t *testing.T) {
		path := ProjectHooksPath(t.TempDir())
		f, err := ReadHooksFile(path)
		require.NoError(t, err)
		require.NoError(t, f.SetHooks(ownHook, ours))
		changed, err := f.Write(path)
		require.NoError(t, err)
		assert.True(t, changed)
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

		g, err := ReadHooksFile(path)
		require.NoError(t, err)
		assert.Equal(t, ours, g.Hooks())
		require.NoError(t, g.SetHooks(ownHook, ours))
		changed, err = g.Write(path)
		require.NoError(t, err)
		assert.False(t, changed)
	})

	t.Run("a file a person indented otherwise stays so while it does not change", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "hooks.json")
		person := "{\n    \"hooks\": {\"Stop\": [{\"hooks\": [{\"type\": \"command\", \"command\": \"/opt/own/bin/own hook stop\"}]}]}\n}"
		require.NoError(t, os.WriteFile(path, []byte(person), 0o600))
		f, err := ReadHooksFile(path)
		require.NoError(t, err)
		require.NoError(t, f.SetHooks(ownHook, ours))
		changed, err := f.Write(path)
		require.NoError(t, err)
		assert.False(t, changed)
		assert.Equal(t, person, readFile(t, path))
	})

	t.Run("a file written since it was read is refused and kept", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "hooks.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"hooks":{}}`), 0o600))
		f, err := ReadHooksFile(path)
		require.NoError(t, err)
		person := `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`
		require.NoError(t, os.WriteFile(path, []byte(person), 0o600))
		require.NoError(t, f.SetHooks(ownHook, ours))
		_, err = f.Write(path)
		require.ErrorIs(t, err, ErrHooksChanged)
		assert.Equal(t, person, readFile(t, path))
	})

	t.Run("not a hooks file", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "hooks.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"hooks":`), 0o600))
		_, err := ReadHooksFile(path)
		require.ErrorContains(t, err, path)
		_, err = ReadHooksFile(dir)
		require.Error(t, err, "a directory")

		var f HooksFile
		_, err = f.Write(dir)
		require.Error(t, err, "a directory in the way")
	})
}
