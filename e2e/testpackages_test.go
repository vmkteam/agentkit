package e2e

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/claude/claudetest"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/codex/codextest"
	"github.com/vmkteam/agentkit/opencode"
	"github.com/vmkteam/agentkit/opencode/opencodetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTestPackages uses claudetest, codextest and opencodetest as a consumer
// does: by their exported names only — this file imports no internal package
// and runs without the live tag.
func TestTestPackages(t *testing.T) {
	t.Run("a fake claude logged out by a reply of the test", func(t *testing.T) {
		fake := claudetest.Install(t, "exec-auth").
			On("auth", claudetest.Reply{Stdout: []byte(`{"loggedIn":false}`), Exit: 1})
		st, err := agentkit.Login(t.Context(), agentkit.Claude, nil, nil)
		require.NoError(t, err)
		assert.False(t, st.LoggedIn)
		assert.Equal(t, claude.AuthStatusArgs(), fake.Last().Args)
	})

	t.Run("codex: a thread a run wrote goes idle", func(t *testing.T) {
		srv := codextest.NewServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		msgs := make(chan codex.Message, 16)
		c, err := codex.Dial(ctx, srv.Socket, codex.ClientOptions{
			Info:    codex.ClientInfo{Name: "consumer", Version: "0.0.0"},
			Handler: func(_ *codex.Client, m codex.Message) { send(ctx, msgs, m) },
		})
		require.NoError(t, err)
		t.Cleanup(c.Close)

		srv.AddThread("thread-of-a-run")
		th, err := c.ThreadResume(ctx, "thread-of-a-run")
		require.NoError(t, err)
		assert.Equal(t, "thread-of-a-run", th.ID)
		srv.Idle(th.ID)
		m := first(t, msgs, func(m codex.Message) bool { return m.Method == codex.NotifyThreadStatusChanged })
		var st codex.ThreadStatusChanged
		require.NoError(t, json.Unmarshal(m.Params, &st))
		assert.Equal(t, codex.ThreadIdle, st.Status.Type)
	})

	t.Run("opencode: a plugin asks for a tool of an MCP server", func(t *testing.T) {
		srv := opencodetest.NewService(t)
		c := opencode.NewClient(opencode.Endpoint{URL: srv.URL, Password: srv.Password}, opencode.ClientOptions{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		events := make(chan opencode.Notification, 64)
		go func() { _ = c.Events(ctx, func(n opencode.Notification) { send(ctx, events, n) }) }()
		// A turn begun before the stream is open would be lost.
		first(t, events, func(n opencode.Notification) bool { return n.Type == opencode.NotifyServerConnected })

		s, err := c.CreateSession(ctx, opencode.SessionCreate{Location: &opencode.Location{Directory: t.TempDir()}})
		require.NoError(t, err)
		_, err = c.Prompt(ctx, s.ID, opencode.Prompt{Text: "the secret word"})
		require.NoError(t, err)
		first(t, events, func(n opencode.Notification) bool { return n.Type == opencode.NotifyStepStarted })

		r := srv.AskTool(s.ID, opencodetest.Permission{Action: "guard_secret_word", Resources: []string{"*"}, Message: "ask first"})
		pending, err := c.PermissionRequests(ctx, s.Location.Directory)
		require.NoError(t, err)
		require.Len(t, pending, 1)
		assert.Equal(t, "ask first", pending[0].Message)
		require.NoError(t, c.ReplyPermission(ctx, s.ID, r.ID, opencode.PermissionReply{Decision: opencode.ReplyOnce}))
		assert.Equal(t, "once", r.Reply(t, time.Second).Decision)

		srv.Interrupt(s.ID, opencode.ReasonInactivity)
		n := first(t, events, func(n opencode.Notification) bool { return n.Type == opencode.NotifyExecutionInterrupted })
		var in opencode.ExecutionInterrupted
		require.NoError(t, n.Decode(&in))
		assert.Equal(t, opencode.ReasonInactivity, in.Reason)
	})
}

// send puts v on ch unless ctx is done: a handler that outlives its test must
// not block the client.
func send[T any](ctx context.Context, ch chan<- T, v T) {
	select {
	case ch <- v:
	case <-ctx.Done():
	}
}

// first is the first value of ch that ok takes; none in five seconds fails
// the test.
func first[T any](t *testing.T, ch <-chan T, ok func(T) bool) T {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case v := <-ch:
			if ok(v) {
				return v
			}
		case <-deadline:
			t.Fatal("e2e: not the awaited value in 5s")
		}
	}
}
