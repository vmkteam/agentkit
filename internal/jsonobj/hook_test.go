package jsonobj

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/internal/parse"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// own is the consumer of the tests: its hooks are commands of its binary.
func own(command string) bool { return strings.HasPrefix(command, "/opt/own/bin/own") }

// cmd is a command handler.
func cmd(command string, timeout int) json.RawMessage {
	h := map[string]any{"type": "command", "command": command}
	if timeout > 0 {
		h["timeout"] = timeout
	}

	return parse.Encode(h)
}

// placed runs placeHooks on the events in and gives them back compact.
func placed(t *testing.T, in string, hooks ...Hook) (string, bool) {
	t.Helper()
	events, err := Parse([]byte(in))
	require.NoError(t, err)
	changed, err := placeHooks(events, own, hooks)
	require.NoError(t, err)

	return string(events.Bytes()), changed
}

func TestPlaceHooks(t *testing.T) {
	pre := Hook{Event: "PreToolUse", Matcher: "Bash", Handler: cmd("/opt/own/bin/own pre", 10)}
	stop := Hook{Event: "Stop", Handler: cmd("/opt/own/bin/own stop && true", 0)}
	const (
		ourPre  = `{"command":"/opt/own/bin/own pre","timeout":10,"type":"command"}`
		ourStop = `{"command":"/opt/own/bin/own stop && true","type":"command"}`
		lint    = `{"hooks":[{"type":"command","command":"lint.sh"}]}`
	)
	tests := []struct {
		name    string
		in      string
		hooks   []Hook
		want    string
		changed bool
	}{
		{"into no events", `{}`, []Hook{pre, stop},
			`{"PreToolUse":[{"matcher":"Bash","hooks":[` + ourPre + `]}],"Stop":[{"hooks":[` + ourStop + `]}]}`, true},
		{"ours as it is stays before the person's, who keep their places",
			`{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","timeout":10,"command":"/opt/own/bin/own pre"}]},` + lint + `]}`,
			[]Hook{pre},
			`{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","timeout":10,"command":"/opt/own/bin/own pre"}]},` + lint + `]}`, false},
		{"ours changed takes its place, the person's keep theirs",
			`{"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"/opt/own/bin/own pre","timeout":5}]},` + lint + `]}`,
			[]Hook{pre},
			`{"PreToolUse":[{"matcher":"Bash","hooks":[` + ourPre + `]},` + lint + `]}`, true},
		{"ours alone in a group of another matcher takes the place and the matcher",
			`{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"/opt/own/bin/own pre","timeout":10}]},` + lint + `]}`,
			[]Hook{pre},
			`{"PreToolUse":[{"matcher":"Bash","hooks":[` + ourPre + `]},` + lint + `]}`, true},
		{"a matcher taken away",
			`{"Stop":[{"matcher":"x","hooks":[{"type":"command","command":"/opt/own/bin/own old"}]}]}`,
			[]Hook{stop},
			`{"Stop":[{"hooks":[` + ourStop + `]}]}`, true},
		{"ours in the person's group of another matcher goes, the new one goes to the end",
			`{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"lint.sh"},{"type":"command","command":"/opt/own/bin/own old"}]}]}`,
			[]Hook{pre},
			`{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"lint.sh"}]},{"matcher":"Bash","hooks":[` + ourPre + `]}]}`, true},
		{"ours in the person's group of its matcher takes its place there; an event left empty goes; the order of events stays",
			`{"SessionStart":[{"hooks":[{"type":"command","command":"/opt/own/bin/own start"}]}],` +
				`"Stop":[{"hooks":[{"type":"command","command":"say done"},{"type":"command","command":"/opt/own/bin/own old"}]}]}`,
			[]Hook{stop},
			`{"Stop":[{"hooks":[{"type":"command","command":"say done"},` + ourStop + `]}]}`, true},
		{"ours as it is in the person's group stays",
			`{"Stop":[{"hooks":[{"type":"command","command":"say done"},{"type":"command","command":"/opt/own/bin/own stop && true"}]}]}`,
			[]Hook{stop},
			`{"Stop":[{"hooks":[{"type":"command","command":"say done"},{"type":"command","command":"/opt/own/bin/own stop && true"}]}]}`, false},
		{"the same hook twice is kept twice",
			`{"Stop":[{"hooks":[{"type":"command","command":"/opt/own/bin/own stop && true"},{"type":"command","command":"/opt/own/bin/own stop && true"}]}]}`,
			[]Hook{stop, stop},
			`{"Stop":[{"hooks":[{"type":"command","command":"/opt/own/bin/own stop && true"},{"type":"command","command":"/opt/own/bin/own stop && true"}]}]}`, false},
		{"one there, the same wanted twice: the other goes to the end",
			`{"Stop":[{"hooks":[{"type":"command","command":"/opt/own/bin/own stop && true"}]}]}`,
			[]Hook{stop, stop},
			`{"Stop":[{"hooks":[{"type":"command","command":"/opt/own/bin/own stop && true"}]},{"hooks":[` + ourStop + `]}]}`, true},
		{"a hook as it is is found before a changed one takes a place",
			`{"Stop":[{"hooks":[{"type":"command","command":"/opt/own/bin/own old"}]},{"hooks":[{"type":"command","command":"/opt/own/bin/own stop && true"}]},` +
				`{"hooks":[{"type":"command","command":"say done"}]}]}`,
			[]Hook{stop},
			`{"Stop":[{"hooks":[{"type":"command","command":"/opt/own/bin/own stop && true"}]},{"hooks":[{"type":"command","command":"say done"}]}]}`, true},
		{"none of ours: others, other types and what is not understood stay byte for byte",
			`{"Stop":[{"hooks":[{"type":"prompt","prompt":"Is it done? <yes/no>"},{"type":"command","command":"/opt/own/bin/own x","x":1}]},` +
				`"text",{"hooks":"text"},{"hooks":[{"type":"command"}]}],"Odd":{"a":1}}`,
			nil,
			`{"Stop":[{"hooks":[{"type":"prompt","prompt":"Is it done? <yes/no>"}]},` +
				`"text",{"hooks":"text"},{"hooks":[{"type":"command"}]}],"Odd":{"a":1}}`, true},
		{"nothing to do", `{"Stop":[]}`, nil, `{"Stop":[]}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := placed(t, tt.in, tt.hooks...)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.changed, changed)
		})
	}

	t.Run("a second time changes nothing", func(t *testing.T) {
		once, changed := placed(t, `{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}`, pre, stop)
		require.True(t, changed)
		twice, changed := placed(t, once, pre, stop)
		assert.False(t, changed)
		assert.Equal(t, once, twice)
	})

	t.Run("a hook into an event that is not a list changes nothing", func(t *testing.T) {
		in := `{"PreToolUse":[{"hooks":[{"type":"command","command":"/opt/own/bin/own old"}]}],"Stop":{}}`
		events, err := Parse([]byte(in))
		require.NoError(t, err)
		_, err = placeHooks(events, own, []Hook{pre, stop})
		require.ErrorContains(t, err, "Stop")
		assert.Equal(t, in, string(events.Bytes()))
	})
}

func TestSetHooks(t *testing.T) {
	stop := Hook{Event: "Stop", Handler: cmd("/opt/own/bin/own stop", 0)}
	tests := []struct {
		name  string
		in    string
		own   func(string) bool
		hooks []Hook
		want  string // the file after, or the error
	}{
		{"into a file without hooks", `{"model":"x"}`, own, []Hook{stop},
			`{"model":"x","hooks":{"Stop":[{"hooks":[{"command":"/opt/own/bin/own stop","type":"command"}]}]}}`},
		{"the last of ours goes with the key", `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"/opt/own/bin/own old"}]}]},"model":"x"}`,
			own, nil, `{"model":"x"}`},
		{"a person's empty hooks stay", `{"hooks":{}}`, own, nil, `{"hooks":{}}`},
		{"without own", `{}`, nil, nil, "without own"},
		{"own does not claim it", `{}`, own, []Hook{{Event: "Stop", Handler: cmd("say done", 0)}}, `own does not claim the hook "say done"`},
		{"no event", `{}`, own, []Hook{{Handler: cmd("/opt/own/bin/own x", 0)}}, "without an event or a command"},
		{"no command", `{}`, own, []Hook{{Event: "Stop", Handler: parse.Encode(map[string]string{"type": "prompt"})}}, "without an event or a command"},
		{"hooks that are no object", `{"hooks":[]}`, own, []Hook{stop}, "hooks: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, err := Parse([]byte(tt.in))
			require.NoError(t, err)
			err = root.SetHooks(tt.own, tt.hooks)
			if !strings.HasPrefix(tt.want, "{") {
				require.ErrorContains(t, err, tt.want)
				assert.Equal(t, tt.in, string(root.Bytes()), "nothing changes on an error")

				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(root.Bytes()))
		})
	}
}

func TestHooks(t *testing.T) {
	root, err := Parse([]byte(`{"hooks":{"Stop":[{"hooks":[{"type":"prompt","prompt":"p"},{"type":"command","command":"say done","timeout":"30"}]}],` +
		`"PreToolUse":[{"matcher":"Bash","hooks":[{"type":"command","command":"lint.sh"},{"type":"command"}]},"text",` +
		`{"matcher":1,"hooks":[{"type":"command","command":"x"}]}],"Odd":{}}}`))
	require.NoError(t, err)
	got := root.Hooks()
	require.Len(t, got, 3)
	assert.Equal(t, Hook{Event: "Stop", Handler: json.RawMessage(`{"type":"command","command":"say done","timeout":"30"}`)}, got[0],
		"a field of another type is read")
	assert.Equal(t, Hook{Event: "PreToolUse", Matcher: "Bash", Handler: json.RawMessage(`{"type":"command","command":"lint.sh"}`)}, got[1])
	assert.Empty(t, got[2].Matcher, "a matcher of another type is none")
	assert.Empty(t, New().Hooks())

	root, err = Parse([]byte(`{"hooks":"text"}`))
	require.NoError(t, err)
	assert.Empty(t, root.Hooks())
}
