package codextest

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/internal/record"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecords(t *testing.T) {
	assert.Equal(t, codex.TestedVersion, record.Release(records, ""), "the records of runs are of the tested release")
	names := record.Scenarios(records, "")
	assert.Contains(t, names, "exec-ok")
	for _, name := range names {
		r, err := Load(name)
		require.NoError(t, err, name)
		if strings.HasSuffix(name, "-rollout") {
			assert.Equal(t, "-c", r.Args[0], "the shell's script: "+name)

			continue
		}
		assert.Equal(t, "exec", r.Args[0], name)
	}
	_, err := Load("exec-gone")
	require.ErrorIs(t, err, fs.ErrNotExist)
}

// TestScenariosInDoc keeps the list of the scenarios in the package comment
// whole: a consumer has no other.
func TestScenariosInDoc(t *testing.T) {
	src, err := os.ReadFile("codextest.go")
	require.NoError(t, err)
	doc, _, _ := strings.Cut(string(src), "\npackage ")
	words := strings.FieldsFunc(doc, func(r rune) bool { return r != '-' && (r < 'a' || r > 'z') })
	for _, name := range slices.Concat(record.Scenarios(records, ""), record.Scenarios(records, appServerDir)) {
		assert.Contains(t, words, name)
	}
}

func TestInstall(t *testing.T) {
	f := Install(t, "exec-ok")
	out, err := exec.CommandContext(t.Context(), "codex", "--version").Output()
	require.NoError(t, err)
	v, err := codex.ParseVersion(string(out))
	require.NoError(t, err)
	assert.Equal(t, codex.TestedVersion, v)

	cmd := exec.CommandContext(t.Context(), "codex", "exec", "--json", "-")
	cmd.Stdin = strings.NewReader("the prompt")
	out, err = cmd.Output()
	require.NoError(t, err)
	assert.Contains(t, string(out), `"type":"turn.completed"`)
	assert.Equal(t, "the prompt", f.Last().Stdin)
}

func TestAppServerRecords(t *testing.T) {
	assert.Equal(t, codex.TestedVersion, record.Release(records, appServerDir))

	ms, err := loadMessages()
	require.NoError(t, err)
	assert.NotContains(t, string(ms.Templates["thread/started"]), "nonexistent", "the thread of a plain turn, not of bad-model")
	// The messages the test daemon sends: a release whose records lack one
	// fails here and not in a test of a consumer.
	for _, key := range []string{
		"result initialize", "result thread/start", "thread/started", "result thread/resume", "result thread/unsubscribe",
		"result thread/loaded/list", "result thread/turns/list", "result thread/name/set", "thread/name/updated",
		"result thread/inject_items", "result turn/start", "result turn/steer", "result turn/interrupt",
		"thread/status/changed", "turn/started", "item/started userMessage", "item/completed userMessage",
		"item/started agentMessage", "item/completed agentMessage", "turn/completed completed", "turn/completed interrupted",
		"turn/completed failed", "error", "thread/tokenUsage/updated", "account/rateLimits/updated",
		"item/started commandExecution", "item/completed commandExecution", "item/commandExecution/requestApproval",
		"item/started fileChange", "item/fileChange/requestApproval", "item/started mcpToolCall",
		"mcpServer/elicitation/request", "serverRequest/resolved",
	} {
		assert.Contains(t, ms.Templates, key)
	}

	for _, name := range record.Scenarios(records, appServerDir) {
		wires, lerr := LoadAppServer(name)
		require.NoError(t, lerr, name)
		require.NotEmpty(t, wires, name)
		assert.Equal(t, "client", wires[0].From, "%s starts with initialize", name)
	}
	_, err = LoadAppServer("nothing")
	require.Error(t, err)
}

func TestErrorKinds(t *testing.T) {
	kinds, err := ErrorKinds()
	require.NoError(t, err)
	assert.Contains(t, kinds, "usageLimitExceeded", "a kind of a string")
	assert.Contains(t, kinds, "httpConnectionFailed", "a kind of an object")
	assert.True(t, slices.IsSorted(kinds))
}

func TestMessage(t *testing.T) {
	ms := messages{record.Templates{"m": json.RawMessage(`{"method":"m","params":{"a":{"b":[{"c":1},{"c":2}]},"big":1797146070461}}`)}}
	tests := []struct {
		name string
		set  map[string]any
		want string
	}{
		{"as recorded, a big number intact", nil, `{"method":"m","params":{"a":{"b":[{"c":1},{"c":2}]},"big":1797146070461}}`},
		{"a field in an array", map[string]any{"a.b.1.c": 3}, `{"method":"m","params":{"a":{"b":[{"c":1},{"c":3}]},"big":1797146070461}}`},
		{"a path made", map[string]any{"x.y": "z"}, `{"method":"m","params":{"a":{"b":[{"c":1},{"c":2}]},"big":1797146070461,"x":{"y":"z"}}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := ms.message("m", tt.set)
			require.NoError(t, err)
			b, err := json.Marshal(m)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(b))
		})
	}

	for _, bad := range []map[string]any{{"a.b.5.c": 1}, {"big.x": 1}, {"a.b.x": 1}} {
		_, err := ms.message("m", bad)
		require.Error(t, err, "%v", bad)
	}
	_, err := ms.message("none", nil)
	require.Error(t, err)

	// A copy each time: a change does not reach the template.
	m, err := ms.message("m", map[string]any{"a.b.0.c": 9})
	require.NoError(t, err)
	require.NotNil(t, m)
	again, err := ms.message("m", nil)
	require.NoError(t, err)
	b, _ := json.Marshal(again)
	assert.Contains(t, string(b), `{"c":1}`)
}
