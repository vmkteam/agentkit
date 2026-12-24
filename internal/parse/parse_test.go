package parse

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDecode(t *testing.T) {
	var v struct {
		A int    `json:"a"`
		B string `json:"b"`
	}
	assert.True(t, Decode([]byte(`{"a":"text","b":"kept"}`), &v), "a field of another type")
	assert.Equal(t, "kept", v.B)
	assert.Zero(t, v.A)
	assert.False(t, Decode([]byte(`{broken`), &v))
}

func TestRead(t *testing.T) {
	var v struct {
		A int    `json:"a"`
		B string `json:"b"`
	}
	require.NoError(t, Read([]byte(" {\"a\":\"text\",\"b\":\"kept\"}\n"), &v), "a field of another type")
	assert.Equal(t, "kept", v.B)
	assert.Zero(t, v.A)

	var list []struct {
		ID string `json:"id"`
	}
	require.NoError(t, Read([]byte(`[{"id":1},{"id":"x"}]`), &list))
	assert.Equal(t, "x", list[1].ID)

	for _, out := range []string{"", "{broken", "Not logged in", `[1,2]`, `"text"`} {
		require.Error(t, Read([]byte(out), &v), out)
	}
	require.Error(t, Read([]byte(`{"id":"x"}`), &list), "an object for a list")
}

func TestInput(t *testing.T) {
	var v struct {
		A int    `json:"a"`
		B string `json:"b"`
	}
	raw, err := Input(strings.NewReader("\n {\"a\":\"text\",\"b\":\"kept\"}\n"), &v)
	require.NoError(t, err, "a field of another type")
	assert.JSONEq(t, `{"a":"text","b":"kept"}`, string(raw), "as it came, trimmed")
	assert.Equal(t, "kept", v.B)

	for _, in := range []string{"", "null", "{broken", "[1]"} {
		_, ierr := Input(strings.NewReader(in), &v)
		require.Error(t, ierr, in)
	}
	_, err = input(strings.NewReader("{}"), &v, 2)
	require.NoError(t, err)
	long := strings.NewReader("{}    ")
	_, err = input(long, &v, 2)
	require.ErrorContains(t, err, "over 2 bytes")
	assert.Equal(t, 3, long.Len(), "stop after the first byte over the limit")
	_, err = Input(iotest.ErrReader(errors.New("read")), &v)
	require.Error(t, err)
}

func TestObject(t *testing.T) {
	var v map[string]any
	assert.True(t, Object([]byte("  {\"a\":1}\n"), &v))
	for _, line := range []string{"", "  ", "warning: x", "[1,2]", "{broken"} {
		assert.False(t, Object([]byte(line), &v), line)
	}
}

func TestEncode(t *testing.T) {
	assert.JSONEq(t, `{"url":"http://u?a=1&b=2","cmd":"a && b <c>"}`,
		string(Encode(map[string]string{"url": "http://u?a=1&b=2", "cmd": "a && b <c>"})))
	assert.Equal(t, `"a&b"`, string(Encode("a&b")), "no HTML escapes, no newline")
	assert.Nil(t, Encode(func() {}), "what does not encode")
}

func TestWrite(t *testing.T) {
	var b strings.Builder
	require.NoError(t, Write(&b, map[string]string{"cmd": "a && b"}))
	assert.True(t, strings.HasSuffix(b.String(), "\n"), "a new line")
	assert.Contains(t, b.String(), `"a && b"`, "no HTML escapes")
	require.Error(t, Write(&b, func() {}))
}

func TestDetail(t *testing.T) {
	assert.Equal(t, "b", Detail("", "  ", " b ", "c"))
	assert.Empty(t, Detail("", " "))
	got := Detail(strings.Repeat("я", 200))
	assert.Len(t, []rune(got), detailMax)
	assert.True(t, strings.HasSuffix(got, "…"))
}

func TestBase(t *testing.T) {
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(target, link))
	resolved, err := filepath.EvalSymlinks(link)
	require.NoError(t, err)

	var b Base
	assert.Equal(t, filepath.Join("a", "b.go"), b.Rel(link, filepath.Join(link, "a", "b.go")))
	assert.Equal(t, filepath.Join("a", "b.go"), b.Rel(link, filepath.Join(resolved, "a", "b.go")), "through the resolved symlink")
	assert.Equal(t, "..foo", b.Rel(link, filepath.Join(link, "..foo")))
	assert.Equal(t, "/elsewhere/c.go", b.Rel(link, "/elsewhere/c.go"))
	assert.Equal(t, "rel/x", b.Rel(link, "rel/x"))
	assert.Equal(t, "/x", (&Base{}).Rel("", "/x"))
}

func TestStrings(t *testing.T) {
	for name, tt := range map[string]struct {
		v    any
		want []string
	}{
		"strings in order":     {[]any{"b", "a"}, []string{"b", "a"}},
		"other types left out": {[]any{"a", 1.0, nil, true, []any{"x"}}, []string{"a"}},
		"none left":            {[]any{1.0}, nil},
		"not a list":           {"a", nil},
		"nothing":              {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, Strings(tt.v))
		})
	}
}

func TestStringMap(t *testing.T) {
	for name, tt := range map[string]struct {
		v    any
		want map[string]string
	}{
		"strings":              {map[string]any{"A": "1", "B": ""}, map[string]string{"A": "1", "B": ""}},
		"other types left out": {map[string]any{"A": "1", "N": 2.0, "Z": nil}, map[string]string{"A": "1"}},
		"none left":            {map[string]any{"N": 2.0}, nil},
		"not a table":          {[]any{"A"}, nil},
		"nothing":              {nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, StringMap(tt.v))
		})
	}
}
