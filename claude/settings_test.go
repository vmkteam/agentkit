package claude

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

// parseSettings are the settings of a file of data.
func parseSettings(data []byte) (*Settings, error) {
	f, err := jsonobj.NewFile(data)

	return &Settings{file: f}, err
}

func TestSettingsSetHooks(t *testing.T) {
	ours := []Hook{
		{Event: HookPreToolUse, Matcher: "*", Command: "/opt/own/bin/own hook pre", Timeout: 10 * time.Second},
		{Event: HookStop, Command: "/opt/own/bin/own hook stop && true", Timeout: 10 * time.Minute, AsyncRewake: true},
	}
	tests := []struct {
		name  string
		in    string
		hooks []Hook
		want  string
	}{
		{"into empty settings", ``, ours, `{
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "*",
        "hooks": [
          {
            "type": "command",
            "command": "/opt/own/bin/own hook pre",
            "timeout": 10
          }
        ]
      }
    ],
    "Stop": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "/opt/own/bin/own hook stop && true",
            "timeout": 600,
            "asyncRewake": true
          }
        ]
      }
    ]
  }
}
`},
		{"another's hook stays in place, ours is replaced, an event left empty goes, the keys keep their order",
			`{"model":"opus","hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"/opt/own/bin/own hook start"}]}],` +
				`"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"lint.sh"},{"type":"command","command":"/opt/own/bin/own hook old"}]},` +
				`{"matcher":"*","hooks":[{"type":"command","command":"/opt/own/bin/own hook pre"}]}]},"zeta":{"b":1,"a":2}}`,
			ours[:1], `{
  "model": "opus",
  "hooks": {
    "PreToolUse": [
      {
        "matcher": "Bash",
        "hooks": [
          {
            "type": "command",
            "command": "lint.sh"
          }
        ]
      },
      {
        "matcher": "*",
        "hooks": [
          {
            "type": "command",
            "command": "/opt/own/bin/own hook pre",
            "timeout": 10
          }
        ]
      }
    ]
  },
  "zeta": {
    "b": 1,
    "a": 2
  }
}
`},
		{"none of ours: the file is left as it was read, byte for byte",
			`{"hooks":{"Stop":[{"hooks":[{"type":"prompt","prompt":"Is it done? <yes/no>"},{"type":"command","command":"say done"}]}]}}`,
			nil, `{"hooks":{"Stop":[{"hooks":[{"type":"prompt","prompt":"Is it done? <yes/no>"},{"type":"command","command":"say done"}]}]}}`},
		{"taking out all of ours leaves no hooks key",
			`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/opt/own/bin/own hook stop"}]}]},"env":{"A":"1"}}`,
			nil, `{
  "env": {
    "A": "1"
  }
}
`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := parseSettings([]byte(tt.in))
			require.NoError(t, err)
			require.NoError(t, s.SetHooks(ownHook, tt.hooks))
			assert.Equal(t, tt.want, string(s.file.Bytes()))
		})
	}

	t.Run("a second time changes nothing", func(t *testing.T) {
		s, err := parseSettings([]byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`))
		require.NoError(t, err)
		require.NoError(t, s.SetHooks(ownHook, ours))
		once := s.file.Bytes()
		require.NoError(t, s.SetHooks(ownHook, ours))
		assert.Equal(t, string(once), string(s.file.Bytes()))
		assert.Equal(t, []Hook{{Event: HookStop, Command: "say done"}, ours[1], ours[0]}, s.Hooks(), "the order of the file: Stop came first")
	})

	t.Run("refused", func(t *testing.T) {
		for _, tt := range []struct{ name, in string }{
			{"hooks of another type", `{"hooks":[]}`},
			{"an event's hooks not a list", `{"hooks":{"Stop":{}}}`},
		} {
			s, err := parseSettings([]byte(tt.in))
			require.NoError(t, err)
			require.Error(t, s.SetHooks(ownHook, ours), tt.name)
		}
		var s Settings
		require.Error(t, s.SetHooks(ownHook, []Hook{{Event: HookStop}}), "a hook without a command")
	})
}

func TestSettingsStatusLineEnvPermissions(t *testing.T) {
	s, err := parseSettings([]byte(`{"statusLine":{"type":"command","command":"~/.claude/line.sh","refreshInterval":5,"hideVimModeIndicator":true},` +
		`"env":{"B":"old"},"permissions":{"defaultMode":"acceptEdits","allow":["Read"]}}`))
	require.NoError(t, err)

	l, ok := s.StatusLine()
	require.True(t, ok)
	assert.Equal(t, StatusLine{Command: "~/.claude/line.sh", RefreshInterval: 5 * time.Second}, l)

	require.NoError(t, s.SetStatusLine(StatusLine{Command: "own statusline --wrap '" + l.Command + "'", Padding: 1}))
	require.NoError(t, s.SetEnv(map[string]string{"C": "3", "B": "2", "A": "1"}))
	require.NoError(t, s.AddPermissions(Permissions{Allow: []string{"Read", "Bash(git diff:*)"}, Deny: []string{"WebFetch"}}))
	//nolint:testifylint // the bytes matter: the order and the indent
	assert.Equal(t, `{
  "statusLine": {
    "type": "command",
    "command": "own statusline --wrap '~/.claude/line.sh'",
    "hideVimModeIndicator": true,
    "padding": 1
  },
  "env": {
    "B": "2",
    "A": "1",
    "C": "3"
  },
  "permissions": {
    "defaultMode": "acceptEdits",
    "allow": [
      "Read",
      "Bash(git diff:*)"
    ],
    "deny": [
      "WebFetch"
    ]
  }
}
`, string(s.file.Bytes()))

	t.Run("nothing to set adds no keys", func(t *testing.T) {
		var s Settings
		require.NoError(t, s.SetEnv(nil))
		require.NoError(t, s.AddPermissions(Permissions{}))
		_, ok := s.StatusLine()
		assert.False(t, ok)
		assert.Equal(t, "{}\n", string(s.file.Bytes()))
	})

	t.Run("refused", func(t *testing.T) {
		var s Settings
		require.Error(t, s.SetStatusLine(StatusLine{}), "no command")
		for _, tt := range []struct {
			in  string
			set func(*Settings) error
		}{
			{`{"env":"A=1"}`, func(s *Settings) error { return s.SetEnv(map[string]string{"A": "1"}) }},
			{`{"permissions":{"allow":"Read"}}`, func(s *Settings) error { return s.AddPermissions(Permissions{Allow: []string{"Read"}}) }},
			{`{"statusLine":"line.sh"}`, func(s *Settings) error { return s.SetStatusLine(StatusLine{Command: "x"}) }},
		} {
			s, err := parseSettings([]byte(tt.in))
			require.NoError(t, err)
			require.Error(t, tt.set(s), tt.in)
			assert.Equal(t, tt.in, strings.Join(strings.Fields(string(s.file.Bytes())), ""), "what is not understood stays")
		}
	})
}

func TestSettingsRead(t *testing.T) {
	t.Run("what SetEnv and AddPermissions write reads back", func(t *testing.T) {
		var s Settings
		env := map[string]string{"A": "1", "B": ""}
		p := Permissions{Allow: []string{"Read", "Bash(git diff:*)"}, Deny: []string{"WebFetch"}, Ask: []string{"Bash"}}
		require.NoError(t, s.SetEnv(env))
		require.NoError(t, s.AddPermissions(p))

		s2, err := parseSettings(s.file.Bytes())
		require.NoError(t, err)
		assert.Equal(t, env, s2.Env())
		assert.Equal(t, p, s2.Permissions())
	})

	t.Run("a file of a person: what is not understood is left out", func(t *testing.T) {
		s, err := parseSettings([]byte(`{"env":{"A":"1","N":2,"X":null},` +
			`"permissions":{"defaultMode":"acceptEdits","allow":["Read",3],"deny":"WebFetch"}}`))
		require.NoError(t, err)
		assert.Equal(t, map[string]string{"A": "1"}, s.Env())
		assert.Equal(t, Permissions{Allow: []string{"Read"}}, s.Permissions())
	})

	t.Run("none", func(t *testing.T) {
		for _, in := range []string{`{}`, `{"env":"A=1","permissions":[]}`, `{"env":{"N":1}}`} {
			s, err := parseSettings([]byte(in))
			require.NoError(t, err)
			assert.Nil(t, s.Env(), in)
			assert.Equal(t, Permissions{}, s.Permissions(), in)
		}
	})

	t.Run("crossSessionInbound: set, read, taken out, the other keys stay", func(t *testing.T) {
		s, err := parseSettings([]byte(`{"model":"opus","crossSessionInbound":"prompt"}`))
		require.NoError(t, err)
		v, ok := s.CrossSessionInbound()
		assert.True(t, ok)
		assert.Equal(t, "prompt", v, "a person's value")

		s.SetCrossSessionInbound(CrossSessionAccept)
		v, _ = s.CrossSessionInbound()
		assert.Equal(t, CrossSessionAccept, v)
		assert.JSONEq(t, `{"model":"opus","crossSessionInbound":"accept"}`, string(s.file.Bytes()))

		s.SetCrossSessionInbound("")
		_, ok = s.CrossSessionInbound()
		assert.False(t, ok)
		assert.JSONEq(t, `{"model":"opus"}`, string(s.file.Bytes()))

		s, err = parseSettings([]byte(`{"crossSessionInbound":true}`))
		require.NoError(t, err)
		_, ok = s.CrossSessionInbound()
		assert.False(t, ok, "not a string")
	})
}

func TestParseSettings(t *testing.T) {
	for _, in := range []string{`[]`, `"x"`, `{"a":1`, `{"a":1} {}`, `{"a":}`} {
		t.Run(in, func(t *testing.T) {
			_, err := parseSettings([]byte(in))
			require.Error(t, err)
		})
	}

	t.Run("a repeated key: the last value at the first place", func(t *testing.T) {
		s, err := parseSettings([]byte(`{"a":1,"b":2,"a":3}`))
		require.NoError(t, err)
		assert.JSONEq(t, `{"a":3,"b":2}`, string(s.file.Bytes()))
		assert.Equal(t, "{\n  \"a\": 3,\n  \"b\": 2\n}\n", string(s.file.Bytes()))
	})
}

func TestSettingsWrite(t *testing.T) {
	dir := t.TempDir()

	t.Run("a new file: its directory, 0600, then no write when nothing changed", func(t *testing.T) {
		path := LocalSettingsPath(filepath.Join(dir, "p"))
		s, err := ReadSettings(path)
		require.NoError(t, err, "a missing file is empty settings")
		require.NoError(t, s.SetEnv(map[string]string{"TOKEN": "x"}))
		changed, err := s.Write(path)
		require.NoError(t, err)
		assert.True(t, changed)
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

		again, err := ReadSettings(path)
		require.NoError(t, err)
		changed, err = again.Write(path)
		require.NoError(t, err)
		assert.False(t, changed)
		entries, err := os.ReadDir(filepath.Dir(path))
		require.NoError(t, err)
		assert.Len(t, entries, 1, "no temporary file left")
	})

	t.Run("an old file keeps its mode, a link stays a link", func(t *testing.T) {
		target := filepath.Join(dir, "dotfiles", "settings.json")
		require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o750))
		require.NoError(t, os.WriteFile(target, []byte(`{"model":"opus"}`), 0o644)) //nolint:gosec // a mode to keep
		config := filepath.Join(dir, "config")
		require.NoError(t, os.MkdirAll(config, 0o750))
		path := UserSettingsPath(config)
		require.NoError(t, os.Symlink(target, path))

		s, err := ReadSettings(path)
		require.NoError(t, err)
		require.NoError(t, s.SetEnv(map[string]string{"A": "1"}))
		_, err = s.Write(path)
		require.NoError(t, err)

		info, err := os.Lstat(path)
		require.NoError(t, err)
		assert.Equal(t, os.ModeSymlink, info.Mode().Type())
		info, err = os.Stat(target)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
		data, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, "{\n  \"model\": \"opus\",\n  \"env\": {\n    \"A\": \"1\"\n  }\n}\n", string(data)) //nolint:testifylint // the bytes matter
	})

	t.Run("a file that is not settings is not read", func(t *testing.T) {
		path := filepath.Join(dir, "bad.json")
		require.NoError(t, os.WriteFile(path, []byte(`[1]`), 0o600))
		_, err := ReadSettings(path)
		require.Error(t, err)
	})

	t.Run("an empty file is empty settings", func(t *testing.T) {
		path := filepath.Join(dir, "empty.json")
		require.NoError(t, os.WriteFile(path, []byte("\n"), 0o600))
		s, err := ReadSettings(path)
		require.NoError(t, err)
		assert.Equal(t, "{}\n", string(s.file.Bytes()))
	})
}

func TestSettingsPaths(t *testing.T) {
	assert.Equal(t, filepath.Join("/c", "settings.json"), UserSettingsPath("/c"))
	assert.Equal(t, filepath.Join("/p", ".claude", "settings.json"), ProjectSettingsPath("/p"))
	assert.Equal(t, filepath.Join("/p", ".claude", "settings.local.json"), LocalSettingsPath("/p"))
}

func TestSettingsSetHooksKeeps(t *testing.T) {
	pre := Hook{Event: HookPreToolUse, Matcher: "*", Command: "/opt/own/bin/own hook pre"}

	t.Run("an event of only ours keeps its place", func(t *testing.T) {
		s, err := parseSettings([]byte(`{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"/opt/own/bin/own hook old"}]}],` +
			`"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`))
		require.NoError(t, err)
		require.NoError(t, s.SetHooks(ownHook, []Hook{pre}))
		hooks := s.Hooks()
		require.Len(t, hooks, 2)
		assert.Equal(t, []HookEvent{HookPreToolUse, HookStop}, []HookEvent{hooks[0].Event, hooks[1].Event})
	})

	t.Run("nothing of ours: an empty hooks of the person stays", func(t *testing.T) {
		for _, in := range []string{`{"hooks":{}}`, `{"hooks":null}`} {
			s, err := parseSettings([]byte(in))
			require.NoError(t, err)
			require.NoError(t, s.SetHooks(ownHook, nil))
			assert.Equal(t, in, strings.Join(strings.Fields(string(s.file.Bytes())), ""))
		}
	})

	t.Run("a hook own does not claim would come again each time", func(t *testing.T) {
		var s Settings
		require.Error(t, s.SetHooks(ownHook, []Hook{{Event: HookStop, Command: "\"/opt/own/bin/own\" hook stop"}}))
		require.Error(t, s.SetHooks(nil, []Hook{pre}), "no own")
		assert.Empty(t, s.Hooks())
	})

	t.Run("a hook with a field of another type is read", func(t *testing.T) {
		s, err := parseSettings([]byte(`{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done","timeout":"30"}]}]}}`))
		require.NoError(t, err)
		assert.Equal(t, []Hook{{Event: HookStop, Command: "say done"}}, s.Hooks())
	})
}

func TestParseSettingsAfterObject(t *testing.T) {
	for _, in := range []string{`{"a":1} garbage`, `{"a":1}]`, `{"a":1}}`, `{"a":1} {}`} {
		_, err := parseSettings([]byte(in))
		require.Error(t, err, in)
	}
	_, err := parseSettings([]byte("{\"a\":1}\n\n"))
	require.NoError(t, err, "space after it is no data")
}

func TestSettingsWriteChanged(t *testing.T) {
	t.Run("a file written since it was read is refused and kept", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "settings.local.json")
		writeJSON(t, path, `{"permissions":{"allow":["Read"]}}`)
		s, err := ReadSettings(path)
		require.NoError(t, err)
		writeJSON(t, path, `{"permissions":{"allow":["Read","Bash(ls:*)"]}}`) // the person's "don't ask again"
		require.NoError(t, s.SetEnv(map[string]string{"A": "1"}))
		changed, err := s.Write(path)
		require.ErrorIs(t, err, ErrSettingsChanged)
		assert.False(t, changed)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Contains(t, string(data), "Bash(ls:*)")
	})

	t.Run("a file made since it was read missing", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "settings.json")
		s, err := ReadSettings(path)
		require.NoError(t, err)
		writeJSON(t, path, `{"model":"opus"}`)
		require.NoError(t, s.SetEnv(map[string]string{"A": "1"}))
		_, err = s.Write(path)
		require.ErrorIs(t, err, ErrSettingsChanged)
	})

	t.Run("a second Write of the same settings goes on from the first", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "settings.json")
		s, err := ReadSettings(path)
		require.NoError(t, err)
		require.NoError(t, s.SetEnv(map[string]string{"A": "1"}))
		_, err = s.Write(path)
		require.NoError(t, err)
		require.NoError(t, s.SetEnv(map[string]string{"B": "2"}))
		changed, err := s.Write(path)
		require.NoError(t, err)
		assert.True(t, changed)
	})

	t.Run("a link to a file not there yet stays a link", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "dotfiles", "settings.json")
		require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o750))
		path := filepath.Join(dir, "settings.json")
		require.NoError(t, os.Symlink(filepath.Join("dotfiles", "settings.json"), path)) // relative, as dotfiles make them

		var s Settings
		require.NoError(t, s.SetEnv(map[string]string{"A": "1"}))
		_, err := s.Write(path)
		require.NoError(t, err)
		info, err := os.Lstat(path)
		require.NoError(t, err)
		assert.Equal(t, os.ModeSymlink, info.Mode().Type())
		info, err = os.Stat(target)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	})
}

func TestSettingsSeconds(t *testing.T) {
	own := func(string) bool { return true }
	tests := []struct {
		name     string
		in       time.Duration
		seconds  string // "": no key
		readBack time.Duration
	}{
		{"zero is no key", 0, "", 0},
		{"a second", time.Second, "1", time.Second},
		{"whole", 10 * time.Second, "10", 10 * time.Second},
		{"rounded up", 1500 * time.Millisecond, "2", 2 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var s Settings
			require.NoError(t, s.SetHooks(own, []Hook{{Event: HookStop, Command: "x", Timeout: tt.in}}))
			require.NoError(t, s.SetStatusLine(StatusLine{Command: "x", RefreshInterval: tt.in}))
			text := string(s.file.Bytes())
			if tt.seconds == "" {
				assert.NotContains(t, text, `"timeout"`)
				assert.NotContains(t, text, `"refreshInterval"`)
			} else {
				assert.Contains(t, text, `"timeout": `+tt.seconds)
				assert.Contains(t, text, `"refreshInterval": `+tt.seconds)
			}
			assert.Equal(t, tt.readBack, s.Hooks()[0].Timeout)
			l, ok := s.StatusLine()
			require.True(t, ok)
			assert.Equal(t, tt.readBack, l.RefreshInterval)
		})
	}

	for name, d := range map[string]time.Duration{
		"a number without its unit": 30, "a part of a second": 500 * time.Millisecond, "negative": -time.Second,
	} {
		t.Run(name+" is refused, and nothing changes", func(t *testing.T) {
			const in = `{"statusLine":{"type":"command","command":"mine"},"hooks":{"Stop":[{"hooks":[{"type":"command","command":"x"}]}]}}`
			s, err := parseSettings([]byte(in))
			require.NoError(t, err)
			require.ErrorContains(t, s.SetHooks(own, []Hook{{Event: HookStop, Command: "ok"}, {Event: HookStop, Command: "y", Timeout: d}}), "under a second")
			require.ErrorContains(t, s.SetStatusLine(StatusLine{Command: "y", RefreshInterval: d}), "under a second")
			assert.Equal(t, in, string(s.file.Bytes())) //nolint:testifylint // byte for byte
		})
	}
}

func TestSettingsStatusLine(t *testing.T) {
	t.Run("a field of another type does not hide the person's statusline", func(t *testing.T) {
		s, err := parseSettings([]byte(`{"statusLine":{"type":"command","command":"mine","padding":"1","refreshInterval":2.5}}`))
		require.NoError(t, err)
		l, ok := s.StatusLine()
		assert.True(t, ok)
		assert.Equal(t, StatusLine{Command: "mine"}, l)
	})

	t.Run("removed, the rest stays", func(t *testing.T) {
		s, err := parseSettings([]byte(`{"a":1,"statusLine":{"type":"command","command":"mine"},"b":2}`))
		require.NoError(t, err)
		s.RemoveStatusLine()
		_, ok := s.StatusLine()
		assert.False(t, ok)
		assert.Equal(t, "{\n  \"a\": 1,\n  \"b\": 2\n}\n", string(s.file.Bytes())) //nolint:testifylint // the bytes matter: the order and the indent
		s.RemoveStatusLine()                                                       // none: nothing to do
	})
}
