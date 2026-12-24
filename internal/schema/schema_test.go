package schema

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// doc is a bundle in the shape of the one of Codex: definitions at the top
// and a group of them under v2.
const doc = `{
 "definitions": {
  "Top": {"type": "object", "properties": {"id": {"type": "string"}, "inner": {"$ref": "#/definitions/v2/Inner"}}},
  "Dup": {"type": "string"},
  "v2": {
   "Dup": {"type": "integer"},
   "Inner": {"type": "object", "properties": {
    "n": {"type": ["integer", "null"]},
    "ratio": {"type": "number"},
    "tags": {"type": "array", "items": {"type": "string"}},
    "path": {"allOf": [{"$ref": "#/definitions/v2/Path"}], "description": "a path"},
    "any": true,
    "free": {"description": "no type"},
    "status": {"anyOf": [{"$ref": "#/definitions/v2/Status"}, {"type": "null"}]},
    "env": {"type": "object", "additionalProperties": {"type": "string"}},
    "self": {"$ref": "#/definitions/v2/Inner"}
   }},
   "Path": {"type": "string"},
   "Status": {"enum": ["idle", "active"], "type": "string"},
   "Item": {"oneOf": [
    {"type": "object", "properties": {"type": {"enum": ["a"]}, "text": {"type": "string"}}},
    {"type": "object", "properties": {"type": {"enum": ["b"]}, "code": {"type": "integer"}}}
   ]},
   "Both": {"allOf": [
    {"type": "object", "properties": {"x": {"type": "string"}}},
    {"type": "object", "properties": {"y": {"type": "boolean"}}}
   ]},
   "Open": {"type": "object"},
   "Unused": {"type": "string"}
  }
 }
}`

var roots = []string{"#/definitions/", "#/definitions/v2/"}

func load(t *testing.T) *Bundle {
	t.Helper()
	b, err := Load([]byte(doc), roots...)
	require.NoError(t, err)

	return b
}

func TestLoad(t *testing.T) {
	b := load(t)

	t.Run("a group is not a definition", func(t *testing.T) {
		_, ok := b.Def("#/definitions/v2")
		assert.False(t, ok)
	})
	t.Run("Find takes the first root", func(t *testing.T) {
		ref, ok := b.Find("Dup")
		assert.True(t, ok)
		assert.Equal(t, "#/definitions/Dup", ref)
		ref, _ = b.Find("Inner")
		assert.Equal(t, "#/definitions/v2/Inner", ref)
		_, ok = b.Find("Nope")
		assert.False(t, ok)
	})
	t.Run("no definitions", func(t *testing.T) {
		_, err := Load([]byte(`{"definitions": {}}`), roots...)
		require.Error(t, err)
		_, err = Load([]byte(`not json`), roots...)
		require.Error(t, err)
	})
}

func TestSubset(t *testing.T) {
	b := load(t)
	data, err := b.Subset("#/definitions/Top")
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	defs := got["definitions"].(map[string]any)
	v2 := defs["v2"].(map[string]any)
	assert.Contains(t, defs, "Top")
	assert.NotContains(t, defs, "Dup")
	assert.ElementsMatch(t, []string{"Inner", "Path", "Status"}, keys(v2), "what Top refers to, and nothing else")

	t.Run("the subset loads and checks alike", func(t *testing.T) {
		sub, err := Load(data, roots...)
		require.NoError(t, err)
		assert.Empty(t, sub.Check(reflect.TypeFor[top](), "#/definitions/Top"))
	})
	t.Run("a missing definition", func(t *testing.T) {
		_, err := b.Subset("#/definitions/v2/Nope")
		require.Error(t, err)
	})
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}

	return out
}

type top struct {
	ID    string `json:"id"`
	Inner *inner `json:"inner"`
}

type inner struct {
	N      int               `json:"n"`
	Ratio  float64           `json:"ratio"`
	Tags   []string          `json:"tags"`
	Path   string            `json:"path"`
	Any    map[string]int    `json:"any"`
	Free   []bool            `json:"free"`
	Status string            `json:"status"`
	Env    map[string]string `json:"env"`
	Self   *inner            `json:"self"`
	skip   int               //nolint:unused // an unexported field, which the checker skips
	Gone   string            `json:"-"`
}

// selfDecoding reads itself: its decoding knows the forms.
type selfDecoding struct{}

func (*selfDecoding) UnmarshalJSON([]byte) error { return nil }

func TestCheck(t *testing.T) {
	b := load(t)
	type base struct {
		X string `json:"x"`
	}
	tests := []struct {
		name string
		t    reflect.Type
		ref  string
		want []string
	}{
		{"a match: null, a float for an integer, arrays, allOf over a ref, true, maps, a recursive type", reflect.TypeFor[top](), "#/definitions/Top", nil},
		{"a field the schema lacks", reflect.TypeFor[struct {
			ID  string `json:"id"`
			Idd string `json:"idd"`
		}](), "#/definitions/Top", []string{".idd: no such property"}},
		{"a field without a tag goes by its name", reflect.TypeFor[struct{ Name string }](), "#/definitions/Top", []string{".Name: no such property"}},
		{"another type", reflect.TypeFor[struct {
			ID int `json:"id"`
		}](), "#/definitions/Top", []string{".id: integer, the schema has string"}},
		{"an integer does not read a fraction", reflect.TypeFor[struct {
			Ratio int `json:"ratio"`
		}](), "#/definitions/v2/Inner", []string{".ratio: integer, the schema has number"}},
		{"the items of an array", reflect.TypeFor[struct {
			Tags []int `json:"tags"`
		}](), "#/definitions/v2/Inner", []string{".tags[]: integer, the schema has string"}},
		{"the values of a map", reflect.TypeFor[struct {
			Env map[string]int `json:"env"`
		}](), "#/definitions/v2/Inner", []string{".env[]: integer, the schema has string"}},
		{"an enum is a string", reflect.TypeFor[struct {
			Status bool `json:"status"`
		}](), "#/definitions/v2/Inner", []string{".status: boolean, the schema has string"}},
		{"a union: a field of any variant", reflect.TypeFor[struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Code int    `json:"code"`
		}](), "#/definitions/v2/Item", nil},
		{"a union: a field of no variant", reflect.TypeFor[struct {
			Name string `json:"name"`
		}](), "#/definitions/v2/Item", []string{".name: no such property"}},
		{"allOf of objects merges them", reflect.TypeFor[struct {
			X string `json:"x"`
			Y bool   `json:"y"`
		}](), "#/definitions/v2/Both", nil},
		{"an embedded struct", reflect.TypeFor[struct {
			base
			Y bool `json:"y"`
		}](), "#/definitions/v2/Both", nil},
		{"an open object takes any field", reflect.TypeFor[struct {
			Whatever string `json:"whatever"`
		}](), "#/definitions/v2/Open", nil},
		{"a type that decodes itself", reflect.TypeFor[struct {
			Status selfDecoding `json:"status"`
		}](), "#/definitions/v2/Inner", nil},
		{"raw JSON", reflect.TypeFor[struct {
			Status json.RawMessage `json:"status"`
		}](), "#/definitions/v2/Inner", nil},
		{"no definition", reflect.TypeFor[top](), "#/definitions/Nope", []string{"no definition #/definitions/Nope"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, b.Check(tt.t, tt.ref))
		})
	}

	t.Run("several definitions are a union", func(t *testing.T) {
		type both struct {
			ID   string `json:"id"`
			Path string `json:"path"`
		}
		assert.Empty(t, b.Check(reflect.TypeFor[both](), "#/definitions/Top", "#/definitions/v2/Inner"))
		assert.Equal(t, []string{"both.path: no such property"}, b.Check(reflect.TypeFor[both](), "#/definitions/Top"))
	})

	t.Run("no definition to check against", func(t *testing.T) {
		assert.Equal(t, []string{"no definition to check schema.top against"}, b.Check(reflect.TypeFor[top]()))
	})
}

// openAPI is a document in the shape of the one of opencode: schemas under
// components, a count named a number, an event named by its type.
const openAPI = `{
 "openapi": "3.1.0",
 "paths": {},
 "components": {"schemas": {
  "TokenUsage.Info": {"type": "object", "properties": {"input": {"type": "number"}}},
  "session.step.ended": {"type": "object", "properties": {
   "type": {"type": "string", "enum": ["session.step.ended"]},
   "data": {"type": "object", "properties": {"tokens": {"$ref": "#/components/schemas/TokenUsage.Info"}}}
  }}
 }}
}`

func TestLoadOpenAPI(t *testing.T) {
	b, err := LoadOpenAPI([]byte(openAPI))
	require.NoError(t, err)

	type tokens struct {
		Input int `json:"input"`
	}
	type event struct {
		Type string `json:"type"`
		Data struct {
			Tokens tokens `json:"tokens"`
		} `json:"data"`
	}

	t.Run("an event by its type, a dot in the name", func(t *testing.T) {
		ref, ok := b.Find("session.step.ended")
		require.True(t, ok)
		assert.Equal(t, "#/components/schemas/session.step.ended", ref)
		assert.Empty(t, b.Check(reflect.TypeFor[event](), ref))
	})

	t.Run("an integer reads a number there, not elsewhere", func(t *testing.T) {
		ref, _ := b.Find("TokenUsage.Info")
		assert.Empty(t, b.Check(reflect.TypeFor[tokens](), ref))

		plain, err := Load([]byte(openAPI), "#/components/schemas/")
		require.NoError(t, err)
		assert.Equal(t, []string{"tokens.input: integer, the schema has number"}, plain.Check(reflect.TypeFor[tokens](), ref))
	})

	t.Run("a string still is no number", func(t *testing.T) {
		type wrong struct {
			Input string `json:"input"`
		}
		ref, _ := b.Find("TokenUsage.Info")
		assert.Equal(t, []string{"wrong.input: string, the schema has number"}, b.Check(reflect.TypeFor[wrong](), ref))
	})

	t.Run("the subset keeps the shape", func(t *testing.T) {
		data, err := b.Subset("#/components/schemas/session.step.ended")
		require.NoError(t, err)
		sub, err := LoadOpenAPI(data)
		require.NoError(t, err)
		_, ok := sub.Find("TokenUsage.Info")
		assert.True(t, ok, "what the event refers to")
	})

	t.Run("not an OpenAPI document", func(t *testing.T) {
		_, err := LoadOpenAPI([]byte(doc))
		require.Error(t, err)
	})
}
