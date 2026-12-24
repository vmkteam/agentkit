package record

import (
	"encoding/json"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/vmkteam/agentkit/fakebin"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testFS has a release whole, a newer one with a run recorded so far, and
// the newest with a schema alone.
func testFS() fstest.MapFS {
	file := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }

	return fstest.MapFS{
		"testdata/2.9.0/exec-ok.jsonl":       file("old\n"),
		"testdata/2.9.0/exec-ok.meta.json":   file(`{"version":"2.9.0","args":["-p"]}`),
		"testdata/2.9.0/exec-tool.jsonl":     file("tool\n"),
		"testdata/2.9.0/exec-tool.meta.json": file(`{"args":["-p","--x"],"exit":1,"stderr":"oops"}`),
		"testdata/2.9.0/hook/Stop.json":      file(`{}`),
		"testdata/2.10.0/exec-ok.jsonl":      file("new\n"),
		"testdata/2.10.0/exec-ok.meta.json":  file(`{"version":"2.10.0","args":["-p"]}`),
		"testdata/2.10.0/exec-bad.jsonl":     file("no meta\n"),
		"testdata/2.11.0/schema.json":        file(`{}`),
	}
}

func TestLoad(t *testing.T) {
	t.Run("the newest release that has it, by number", func(t *testing.T) {
		r, err := Load(testFS(), "exec-ok")
		require.NoError(t, err)
		assert.Equal(t, fakebin.Record{Version: "2.10.0", Name: "exec-ok", Args: []string{"-p"}, Stdout: []byte("new\n")}, r)
	})

	t.Run("one the newer release has not yet", func(t *testing.T) {
		r, err := Load(testFS(), "exec-tool")
		require.NoError(t, err)
		assert.Equal(t, "2.9.0", r.Version)
		assert.Equal(t, 1, r.Exit)
		assert.Equal(t, fakebin.Reply{Stdout: []byte("tool\n"), Stderr: []byte("oops\n"), Exit: 1}, r.Reply())
	})

	t.Run("no such record", func(t *testing.T) {
		for _, name := range []string{"exec-gone", "2.10.0/exec-ok", ""} {
			_, err := Load(testFS(), name)
			require.ErrorIs(t, err, fs.ErrNotExist, name)
		}
	})

	t.Run("a record without its meta", func(t *testing.T) {
		_, err := Load(testFS(), "exec-bad")
		require.ErrorContains(t, err, "no meta of exec-bad")
	})
}

func TestFiles(t *testing.T) {
	assert.Equal(t, []string{"Stop.json"}, Files(testFS(), "hook"), "of the release that has the kind")
	assert.Equal(t, []string{"exec-bad.jsonl", "exec-ok.jsonl", "exec-ok.meta.json"}, Files(testFS(), ""),
		"the runs: not of the release with a schema alone")
	assert.Equal(t, []string{"exec-bad", "exec-ok"}, Scenarios(testFS(), ""))
	assert.Equal(t, "2.10.0", Release(testFS(), ""))
	assert.Equal(t, "2.9.0", Release(testFS(), "hook"))
	assert.Empty(t, Release(testFS(), "status"))
	assert.Empty(t, Files(testFS(), "status"))
	assert.Empty(t, Files(fstest.MapFS{}, ""))
}

func TestReadFile(t *testing.T) {
	data, err := ReadFile(testFS(), "schema.json")
	require.NoError(t, err)
	assert.JSONEq(t, `{}`, string(data))
	_, err = ReadFile(testFS(), "hook/Start.json")
	require.ErrorIs(t, err, fs.ErrNotExist)
}

func TestPack(t *testing.T) {
	p := Pack{FS: testFS(), Name: "xtest"}
	_, err := p.Load("none")
	require.ErrorContains(t, err, "xtest: ")
	require.ErrorIs(t, err, fs.ErrNotExist)
	_, err = p.ReadFile("hook/None.json")
	require.ErrorContains(t, err, "xtest: ")

	names, err := p.Streams("", "exec-ok")
	require.NoError(t, err)
	assert.Equal(t, []string{"exec-ok", "exec-bad"}, names, "the plain one first")
	_, err = p.Streams("none", "")
	require.Error(t, err)
}

func TestTemplates(t *testing.T) {
	ts := Templates{}
	ts.Add("m", []byte(`{"a":{"b":[{"c":1},{"c":2}]},"big":1797146070461}`))
	ts.Add("m", []byte(`{"second":true}`))
	ts.Add("none", nil)
	require.Len(t, ts, 1, "the first of a key; nothing is no template")

	tests := []struct {
		name string
		set  map[string]any
		want string // empty is an error
	}{
		{"as it is", nil, `{"a":{"b":[{"c":1},{"c":2}]},"big":1797146070461}`},
		{"in an array, and a path not there", map[string]any{"a.b.1.c": 3, "x.y": "z"}, `{"a":{"b":[{"c":1},{"c":3}]},"big":1797146070461,"x":{"y":"z"}}`},
		{"an index out of the array", map[string]any{"a.b.2.c": 3}, ""},
		{"no index", map[string]any{"a.b.first": 3}, ""},
		{"under a value", map[string]any{"big.x": 3}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := ts.Copy("m")
			require.NoError(t, err)
			err = Set(m, tt.set)
			if tt.want == "" {
				require.Error(t, err)

				return
			}
			require.NoError(t, err)
			b, err := json.Marshal(m)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(b))
		})
	}
	_, err := ts.Copy("none")
	require.ErrorContains(t, err, `no "none" in the records`)
}
