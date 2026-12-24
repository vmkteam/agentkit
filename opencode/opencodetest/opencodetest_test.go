package opencodetest

import (
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/internal/record"
	"github.com/vmkteam/agentkit/opencode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecords(t *testing.T) {
	assert.Equal(t, opencode.TestedVersion, record.Release(records, ""), "the records of runs are of the tested release")
	names := record.Scenarios(records, "")
	assert.Contains(t, names, "run-ok")
	for _, name := range names {
		_, err := Load(name)
		require.NoError(t, err, name)
	}
	_, err := Load("run-gone")
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestDocNamesScenarios(t *testing.T) {
	doc, err := os.ReadFile("opencodetest.go")
	require.NoError(t, err)
	names := slices.Concat(record.Scenarios(records, ""), record.Scenarios(records, serviceDir))
	for _, f := range Files("plugin") {
		names = append(names, strings.TrimSuffix(path.Base(f), ".json"))
	}
	require.NotEmpty(t, names)
	for _, name := range names {
		assert.Regexp(t, `\b`+regexp.QuoteMeta(strings.TrimSuffix(name, "-export"))+`\b`, string(doc))
	}
}

func TestInstall(t *testing.T) {
	f := Install(t, "run-default")
	out, err := exec.CommandContext(t.Context(), "opencode", "--version").Output()
	require.NoError(t, err)
	v, err := opencode.ParseVersion(string(out))
	require.NoError(t, err)
	assert.Equal(t, opencode.TestedVersion, v)

	out, err = exec.CommandContext(t.Context(), "opencode", opencode.ExportArgs("ses_1")...).Output()
	require.NoError(t, err)
	model, err := opencode.ExportModel(out)
	require.NoError(t, err)
	assert.NotEmpty(t, model, "the export of the scenario is played back")
	assert.Equal(t, opencode.ExportArgs("ses_1"), f.Last().Args)
}

func TestServiceRecords(t *testing.T) {
	assert.Equal(t, opencode.TestedVersion, record.Release(records, serviceDir))
	scenarios := record.Scenarios(records, serviceDir)
	assert.Contains(t, scenarios, "turn")
	for _, s := range scenarios {
		t.Run(s, func(t *testing.T) {
			wires, err := LoadService(s)
			require.NoError(t, err)
			require.NotEmpty(t, wires)
			var connected opencode.Notification
			require.NotNil(t, wires[0].Event, "the stream is open before the first call")
			require.NoError(t, json.Unmarshal(wires[0].Event, &connected))
			assert.Equal(t, opencode.NotifyServerConnected, connected.Type)
		})
	}
	_, err := LoadService("no-such")
	require.Error(t, err)

	t.Run("the templates of the test service are all there", func(t *testing.T) {
		tm, err := loadTemplates()
		require.NoError(t, err)
		assert.Empty(t, tm.missing())
	})
}

func TestTemplateObject(t *testing.T) {
	tm := templates{record.Templates{"e": json.RawMessage(`{"created":1797289419533,"data":{"items":[{"a":1}],"keep":true}}`)}}

	t.Run("paths of dots and indexes; numbers stay as they are", func(t *testing.T) {
		m, err := tm.object("e", map[string]any{"data.items.0.a": 2, "data.new.deep": "x"})
		require.NoError(t, err)
		out, err := json.Marshal(m)
		require.NoError(t, err)
		assert.JSONEq(t, `{"created":1797289419533,"data":{"items":[{"a":2}],"keep":true,"new":{"deep":"x"}}}`, string(out))
	})

	t.Run("a copy each time", func(t *testing.T) {
		m, err := tm.object("e", nil)
		require.NoError(t, err)
		assert.Equal(t, true, m["data"].(map[string]any)["keep"])
	})

	for name, set := range map[string]map[string]any{
		"an index out of the array": {"data.items.5.a": 1},
		"a field of a number":       {"created.x": 1},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := tm.object("e", set)
			require.Error(t, err)
		})
	}

	t.Run("no template", func(t *testing.T) {
		_, err := tm.object("none", nil)
		require.Error(t, err)
	})
}
