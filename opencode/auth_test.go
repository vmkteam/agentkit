package opencode

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseAuthList(t *testing.T) {
	// The shapes of opencode auth list --format json 2.5.1.
	ids, err := ParseAuthList([]byte(`[{"id":"deepseek","name":"DeepSeek","connections":[{"type":"env","name":"DEEPSEEK_API_KEY"}]},` +
		`{"id":"anthropic","name":"Anthropic","connections":[{"type":"credential","id":"c1","label":"work","method":"oauth"}]}]`))
	require.NoError(t, err)
	assert.Equal(t, []string{"deepseek", "anthropic"}, ids)

	ids, err = ParseAuthList([]byte("[]\n"))
	require.NoError(t, err)
	assert.Empty(t, ids, "no login")

	ids, err = ParseAuthList([]byte(`[{"id":7},{"id":"openai"}]`))
	require.NoError(t, err)
	assert.Equal(t, []string{"openai"}, ids, "an id of another type")

	for _, out := range []string{"Error: unknown command", "", `{"id":"openai"}`} {
		_, err = ParseAuthList([]byte(out))
		require.Error(t, err, out)
	}
}
