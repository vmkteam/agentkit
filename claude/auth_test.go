package claude

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseAuthStatus(t *testing.T) {
	// The shapes of claude auth status 2.1.346, the account's values made up.
	tests := []struct {
		name    string
		out     string
		want    Auth
		expires time.Time
	}{
		{"a claude.ai login", `{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty","email":"a@example.com",` +
			`"orgId":"00000000-0000-0000-0000-000000000000","orgName":"Example","subscriptionType":"team",` +
			`"loginExpiresAt":"2027-01-10T20:37:01.627Z","configDirectory":"/home/u/.claude"}`,
			Auth{LoggedIn: true, Method: "claude.ai", Provider: "firstParty", ExpiresAt: "2027-01-10T20:37:01.627Z"},
			time.Date(2027, 1, 10, 20, 37, 1, 627e6, time.UTC)},
		{"a key in the environment", `{"loggedIn":true,"authMethod":"api_key","apiProvider":"firstParty","apiKeySource":"ANTHROPIC_API_KEY","loginExpiresAt":null}`,
			Auth{LoggedIn: true, Method: "api_key", Provider: "firstParty"}, time.Time{}},
		{"no login", "{\n  \"loggedIn\": false,\n  \"authMethod\": \"none\",\n  \"apiProvider\": \"firstParty\",\n  \"loginExpiresAt\": null\n}\n",
			Auth{Method: "none", Provider: "firstParty"}, time.Time{}},
		{"a field of another type", `{"loggedIn":true,"authMethod":"claude.ai","loginExpiresAt":1799612221}`,
			Auth{LoggedIn: true, Method: "claude.ai"}, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, err := ParseAuthStatus([]byte(tt.out))
			require.NoError(t, err)
			assert.Equal(t, tt.want, a)
			assert.True(t, tt.expires.Equal(a.Expires()), a.Expires())
		})
	}

	t.Run("not the JSON of a login", func(t *testing.T) {
		for _, out := range []string{"error: unknown command 'auth'", "", `["loggedIn"]`, `{}`, `null`, `{"loggedIn":null}`, `{"loggedIn":"false"}`} {
			_, err := ParseAuthStatus([]byte(out))
			require.Error(t, err, out)
		}
	})
}
