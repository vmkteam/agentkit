package agentkit

import (
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/opencode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogin(t *testing.T) {
	tests := []struct {
		name  string
		h     Harness
		reply fakebin.Reply
		env   []string
		want  LoginStatus
	}{
		{"claude: a claude.ai login", Claude, fakebin.Reply{Stdout: []byte(`{"loggedIn":true,"authMethod":"claude.ai","apiProvider":"firstParty",` +
			`"email":"a@example.com","loginExpiresAt":"2027-01-10T20:37:01Z"}`)}, nil,
			LoginStatus{Harness: Claude, LoggedIn: true, Method: "claude.ai", Providers: []string{"firstParty"},
				ExpiresAt: time.Date(2027, 1, 10, 20, 37, 1, 0, time.UTC)}},
		{"claude: none, exit 1 with the answer", Claude, fakebin.Reply{Stdout: []byte(`{"loggedIn":false,"authMethod":"none","apiProvider":"firstParty","loginExpiresAt":null}`), Exit: 1}, nil,
			LoginStatus{Harness: Claude, Method: "none", Providers: []string{"firstParty"}}},
		{"codex: a login of its own", Codex, fakebin.Reply{Stderr: []byte("Logged in using ChatGPT\n")}, nil,
			LoginStatus{Harness: Codex, LoggedIn: true}},
		{"codex: none", Codex, fakebin.Reply{Stderr: []byte("Not logged in\n"), Exit: 1}, nil,
			LoginStatus{Harness: Codex}},
		{"codex: none, but a key exec runs with", Codex, fakebin.Reply{Stderr: []byte("Not logged in\n"), Exit: 1}, []string{codex.KeyEnv + "=sk-test"},
			LoginStatus{Harness: Codex, LoggedIn: true, Method: "api_key"}},
		{"codex: an empty key is none", Codex, fakebin.Reply{Stderr: []byte("Not logged in\n"), Exit: 1}, []string{codex.KeyEnv + "="},
			LoginStatus{Harness: Codex}},
		{"opencode: the providers", Opencode, fakebin.Reply{Stdout: []byte(`[{"id":"deepseek","connections":[{"type":"env","name":"DEEPSEEK_API_KEY"}]}]`)}, nil,
			LoginStatus{Harness: Opencode, LoggedIn: true, Providers: []string{"deepseek"}}},
		{"opencode: none", Opencode, fakebin.Reply{Stdout: []byte("[]\n")}, nil,
			LoginStatus{Harness: Opencode, Providers: []string{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(codex.KeyEnv, "") // the machine's key is not the case's
			fake := fakebin.Install(t, string(tt.h), tt.reply)
			st, err := Login(t.Context(), tt.h, nil, tt.env)
			require.NoError(t, err)
			assert.Equal(t, tt.want, st)
			require.Len(t, fake.Calls(), 1)
			for _, kv := range tt.env {
				assert.Contains(t, fake.Last().Env, kv, "env reaches the command")
			}
		})
	}

	t.Run("the commands", func(t *testing.T) {
		for h, args := range map[Harness][]string{Claude: claude.AuthStatusArgs(), Codex: codex.LoginStatusArgs(), Opencode: opencode.AuthListArgs()} {
			fake := fakebin.Install(t, string(h), fakebin.Reply{Stdout: []byte(`{"loggedIn":true}`)})
			_, _ = Login(t.Context(), h, nil, nil)
			assert.Equal(t, args, fake.Last().Args, h)
		}
	})

	t.Run("claude: telemetry off over env", func(t *testing.T) {
		fake := fakebin.Install(t, "claude", fakebin.Reply{Stdout: []byte(`{"loggedIn":true}`)})
		_, err := Login(t.Context(), Claude, nil, []string{"DISABLE_TELEMETRY=0"})
		require.NoError(t, err)
		v, _ := fake.Last().Getenv("DISABLE_TELEMETRY")
		assert.Equal(t, "1", v)
	})

	t.Run("codex: a key of the host", func(t *testing.T) {
		fakebin.Install(t, "codex", fakebin.Reply{Stderr: []byte("Not logged in\n"), Exit: 1})
		st, err := Login(t.Context(), Codex, Host{Env: append(os.Environ(), codex.KeyEnv+"=sk-host")}, nil)
		require.NoError(t, err)
		assert.True(t, st.LoggedIn)
	})

	t.Run("a harness that cannot tell", func(t *testing.T) {
		for name, c := range map[string]struct {
			h     Harness
			reply fakebin.Reply
		}{
			"claude: success with exit 2": {Claude, fakebin.Reply{Stdout: []byte(`{"loggedIn":true}`), Exit: 2}},
			"claude: success with exit 1": {Claude, fakebin.Reply{Stdout: []byte(`{"loggedIn":true}`), Exit: 1}},
			"claude: failure with exit 2": {Claude, fakebin.Reply{Stdout: []byte(`{"loggedIn":false}`), Exit: 2}},
			"claude: not JSON":            {Claude, fakebin.Reply{Stderr: []byte("error: unknown command 'auth'\n"), Exit: 1}},
			"codex: another failure":      {Codex, fakebin.Reply{Stderr: []byte("Error: failed to read auth.json\n"), Exit: 1}},
			"opencode: a failed command":  {Opencode, fakebin.Reply{Stderr: []byte("database is locked\n"), Exit: 1}},
			"opencode: not the JSON list": {Opencode, fakebin.Reply{Stdout: []byte("no providers\n")}},
		} {
			t.Run(name, func(t *testing.T) {
				fakebin.Install(t, string(c.h), c.reply)
				_, err := Login(t.Context(), c.h, nil, nil)
				require.Error(t, err)
			})
		}
		_, err := Login(t.Context(), "aider", nil, nil)
		require.Error(t, err)
	})
}

// TestLoginCancelled: the claude a cancel stopped exits 1 after it printed no
// login yet, and that is not its answer.
func TestLoginCancelled(t *testing.T) {
	fakebin.InstallScript(t, "claude", `trap 'exit 1' TERM; echo '{"loggedIn":false}'; while :; do sleep 0.05; done
`)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ex := cancelOnWrite{cancel: cancel}
	_, err := Login(ctx, Claude, ex, nil)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, Cancelled, ReasonOf(err))
}

// cancelOnWrite is a Host whose first output cancels the run.
type cancelOnWrite struct{ cancel func() }

func (e cancelOnWrite) Exec(ctx context.Context, c Cmd, stdout io.Writer) error {
	return Host{}.Exec(ctx, c, io.MultiWriter(stdout, writerFunc(func([]byte) { e.cancel() })))
}
