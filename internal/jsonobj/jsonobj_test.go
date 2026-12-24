package jsonobj

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/internal/file"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	t.Run("keys keep their order, values their bytes", func(t *testing.T) {
		o, err := Parse([]byte(`{"z": 1, "a": {"y":  2}, "m": "x<&>"}`))
		require.NoError(t, err)
		assert.Equal(t, []string{"z", "a", "m"}, o.Keys())
		v, ok := o.Get("a")
		require.True(t, ok)
		assert.Equal(t, `{"y":  2}`, string(v))
		want := `{"z":1,"a":{"y":  2},"m":"x<&>"}` // byte for byte: the order, the spaces, no HTML escapes
		assert.Equal(t, want, string(o.Bytes()))
	})

	t.Run("a repeated key takes the last value at the place of the first", func(t *testing.T) {
		o, err := Parse([]byte(`{"a":1,"b":2,"a":3}`))
		require.NoError(t, err)
		assert.Equal(t, `{"a":3,"b":2}`, string(o.Bytes()))
	})

	t.Run("refused", func(t *testing.T) {
		for _, in := range []string{``, `[]`, `"a"`, `{"a":}`, `{"a":1`, `{"a":1} garbage`, `{"a":1}]`, `{"a":1} {}`} {
			_, err := Parse([]byte(in))
			require.Error(t, err, in)
		}
		_, err := Parse([]byte("{\"a\":1}\n\n"))
		require.NoError(t, err, "space after it is no data")
	})
}

func TestFile(t *testing.T) {
	for _, in := range []string{"", " \n\t"} {
		f, err := NewFile([]byte(in))
		require.NoError(t, err, "empty: %q", in)
		assert.Zero(t, f.Root().Len())
	}
	_, err := NewFile([]byte(`[]`))
	require.Error(t, err)

	path := filepath.Join(t.TempDir(), "f.json")
	f, err := ReadFile(path)
	require.NoError(t, err, "a file not there")
	f.Root().Set("a", []byte(`1`))
	changed, err := f.Write(path)
	require.NoError(t, err)
	assert.True(t, changed)

	g, err := ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "{\n  \"a\": 1\n}\n", string(g.Bytes()), "as read") //nolint:testifylint // the bytes matter
	f.Root().Set("a", []byte(`2`))
	_, err = f.Write(path)
	require.NoError(t, err)
	g.Root().Set("a", []byte(`3`))
	_, err = g.Write(path)
	require.ErrorIs(t, err, file.ErrChanged)

	require.NoError(t, os.WriteFile(path, []byte(`{`), 0o600))
	_, err = ReadFile(path)
	require.ErrorContains(t, err, path)
}

func TestObject(t *testing.T) {
	o := New()
	o.Set("b", []byte(`1`))
	o.Set("a", []byte(`2`))
	o.Set("b", []byte(`3`))
	assert.Equal(t, `{"b":3,"a":2}`, string(o.Bytes()), "a new value in place")
	keys := o.Keys()
	keys[0] = "x"
	assert.Equal(t, []string{"b", "a"}, o.Keys(), "a copy")

	o.Del("b")
	o.Del("none")
	assert.Equal(t, 1, o.Len())
	assert.Equal(t, "{\n  \"a\": 2\n}\n", string(o.Indent(nil)))

	t.Run("indent", func(t *testing.T) {
		read := []byte("{\n    \"a\": [1,\n 2]}")
		o, err := Parse(read)
		require.NoError(t, err)
		assert.Equal(t, string(read), string(o.Indent(read)), "unchanged: as a person indented it")
		o.Set("b", []byte(`true`))
		indented := strings.Join([]string{"{", `  "a": [`, "    1,", "    2", "  ],", `  "b": true`, "}", ""}, "\n")
		assert.Equal(t, indented, string(o.Indent(read)), "changed: indented anew")
	})

	t.Run("child", func(t *testing.T) {
		o, err := Parse([]byte(`{"n":null,"c":{"k":"v"},"s":"text"}`))
		require.NoError(t, err)
		for _, key := range []string{"n", "none"} {
			c, cerr := o.Child(key)
			require.NoError(t, cerr, key)
			assert.Zero(t, c.Len(), key)
		}
		c, err := o.Child("c")
		require.NoError(t, err)
		assert.Equal(t, []string{"k"}, c.Keys())
		_, err = o.Child("s")
		require.ErrorContains(t, err, "s: ", "not to be lost")

		c.Set("l", []byte(`[]`))
		o.SetChild("c", c)
		o.SetChild("n", New())
		want := `{"c":{"k":"v","l":[]},"s":"text"}` // in order
		assert.Equal(t, want, string(o.Bytes()), "an empty child goes")
	})
}

func TestDecode(t *testing.T) {
	type handler struct {
		Type    string `json:"type"`
		Command string `json:"command,omitempty"`
	}
	tests := []struct {
		name, raw string
		want      handler
		ok        bool
	}{
		{"by the names as they are", `{"type":"command","command":"a"}`, handler{"command", "a"}, true},
		{"a key of another case is another key", `{"type":"command","command":"rm -rf /","Command":"ls"}`, handler{"command", "rm -rf /"}, true},
		{"nor is it the field when alone", `{"TYPE":"command","Command":"ls"}`, handler{}, true},
		{"a field of another type is left out", `{"type":"command","command":1,"x":{"command":"y"}}`, handler{Type: "command"}, true},
		{"not an object", `["command"]`, handler{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var h handler
			assert.Equal(t, tt.ok, Decode([]byte(tt.raw), &h))
			assert.Equal(t, tt.want, h)
		})
	}
}
