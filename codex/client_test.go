package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/codex/codextest"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const waitMsg = 5 * time.Second

// testClient is a client of a test daemon that keeps the messages of the
// daemon for the test.
type testClient struct {
	*Client
	msgs chan Message
}

func dialTest(t *testing.T, srv *codextest.Server, o ClientOptions) *testClient {
	t.Helper()
	tc := &testClient{msgs: make(chan Message, 256)}
	o.Handler = func(_ *Client, m Message) { tc.msgs <- m }
	if o.Info.Name == "" {
		o.Info = ClientInfo{Name: "agentkit", Version: "0.0.0"}
	}
	c, err := Dial(t.Context(), srv.Socket, o)
	require.NoError(t, err)
	t.Cleanup(c.Close)
	tc.Client = c

	return tc
}

// next waits for the message of the daemon with method, skipping others.
func (tc *testClient) next(t *testing.T, method string) Message {
	t.Helper()
	for {
		if m := tc.any(t); m.Method == method {
			return m
		}
	}
}

// userDone waits for item/completed of the message of the user text.
func (tc *testClient) userDone(t *testing.T, text string) {
	t.Helper()
	for {
		if decode[ItemEvent](t, tc.next(t, NotifyItemCompleted)).Item.UserText() == text {
			return
		}
	}
}

// resolved waits for serverRequest/resolved of the request id, skipping
// those of the requests before it.
func (tc *testClient) resolved(t *testing.T, id int64) {
	t.Helper()
	want := strconv.FormatInt(id, 10)
	for {
		if string(decode[ServerRequestResolved](t, tc.next(t, NotifyServerRequestResolved)).RequestID) == want {
			return
		}
	}
}

// any waits for the next message of the daemon.
func (tc *testClient) any(t *testing.T) Message {
	t.Helper()
	select {
	case m := <-tc.msgs:
		return m
	case <-time.After(waitMsg):
		t.Fatalf("no message in %s", waitMsg)

		return Message{}
	}
}

// decode is the params of m as T.
func decode[T any](t *testing.T, m Message) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(m.Params, &v), "%s", m.Params)

	return v
}

func TestDial(t *testing.T) {
	srv := codextest.NewServer(t)
	assert.Equal(t, SocketPath(srv.Home), srv.Socket)

	var mu sync.Mutex
	var trace []string
	c := dialTest(t, srv, ClientOptions{
		Info:   ClientInfo{Name: "agentkit", Title: "agentkit test", Version: "1.2.3"},
		OptOut: DeltaNotifications(),
		Trace: func(out bool, msg []byte) {
			mu.Lock()
			defer mu.Unlock()
			dir := "<"
			if out {
				dir = ">"
			}
			trace = append(trace, dir+string(msg))
		},
	})
	assert.Equal(t, "macos", c.Info.PlatformOS)
	assert.Contains(t, c.Info.UserAgent, "agentkit/")
	assert.Equal(t, srv.Home, c.Info.CodexHome)

	init := srv.Calls(MethodInitialize)
	require.Len(t, init, 1)
	p := decodeRaw[initializeParams](t, init[0])
	assert.Equal(t, ClientInfo{Name: "agentkit", Title: "agentkit test", Version: "1.2.3"}, p.ClientInfo)
	assert.Equal(t, DeltaNotifications(), p.Capabilities.OptOutNotificationMethods)
	require.Eventually(t, func() bool { return len(srv.Calls(MethodInitialized)) == 1 }, waitMsg, 10*time.Millisecond)

	mu.Lock()
	require.Len(t, trace, 3, "initialize, its answer, initialized")
	assert.Contains(t, trace[0], `>{"jsonrpc":"2.0","id":1,"method":"initialize"`)
	assert.Contains(t, trace[1], `<{"id":1,"result":{`)
	assert.Contains(t, trace[2], `>{"jsonrpc":"2.0","method":"initialized"}`)
	mu.Unlock()

	t.Run("no socket", func(t *testing.T) {
		_, err := Dial(t.Context(), SocketPath(t.TempDir()), ClientOptions{})
		require.ErrorIs(t, err, ErrNoSocket)
	})

	t.Run("the socket of a daemon killed", func(t *testing.T) {
		srv := codextest.NewServer(t)
		sock, err := filepath.EvalSymlinks(srv.Socket)
		require.NoError(t, err)
		dead := filepath.Join(filepath.Dir(sock), "dead")
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", dead)
		require.NoError(t, err)
		ln.(*net.UnixListener).SetUnlinkOnClose(false) // as kill -9 leaves it
		require.NoError(t, ln.Close())
		_, err = Dial(t.Context(), dead, ClientOptions{})
		require.ErrorIs(t, err, ErrNoSocket)
	})

	t.Run("initialize hangs", func(t *testing.T) {
		srv := codextest.NewServer(t)
		srv.Hold(MethodInitialize)
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()
		_, err := Dial(ctx, srv.Socket, ClientOptions{})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Eventually(t, func() bool { return srv.Clients() == 0 }, waitMsg, 10*time.Millisecond, "the connection is closed")
	})
}

func decodeRaw[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()

	return decode[T](t, Message{Params: raw})
}

func TestClientThread(t *testing.T) {
	srv := codextest.NewServer(t)
	c := dialTest(t, srv, ClientOptions{})
	ctx := t.Context()
	cwd := t.TempDir()

	_, err := c.ThreadStart(ctx, ThreadStartParams{})
	require.ErrorIs(t, err, errThreadCwd, "no thread in the directory of the daemon")
	assert.Empty(t, srv.Calls(MethodThreadStart))

	th, err := c.ThreadStart(ctx, ThreadStartParams{Cwd: cwd, ApprovalPolicy: ApprovalOnRequest, ApprovalsReviewer: ReviewerUser, Sandbox: SandboxReadOnly})
	require.NoError(t, err)
	require.NotEmpty(t, th.ID)
	assert.Contains(t, string(srv.Calls(MethodThreadStart)[0]), `"approvalsReviewer":"user"`)
	assert.Equal(t, cwd, th.Cwd)
	assert.Equal(t, ThreadIdle, th.Status.Type)
	assert.NotEmpty(t, th.Model, "the model of the config")
	assert.NotContains(t, th.Model, "nonexistent", "the model of a plain turn of the records")
	started := decode[ThreadStarted](t, c.next(t, NotifyThreadStarted))
	assert.Equal(t, th.ID, started.Thread.ID)
	assert.Equal(t, 1, srv.Subscribers(th.ID))

	turn, err := c.TurnStart(ctx, TurnStartParams{ThreadID: th.ID, Input: TextInput("hi"), ClientUserMessageID: "u-1"})
	require.NoError(t, err)
	assert.Equal(t, TurnInProgress, turn.Status)
	assert.Equal(t, turn.ID, srv.Turn(th.ID))
	assert.True(t, decode[ThreadStatusChanged](t, c.next(t, NotifyThreadStatusChanged)).Status.IsActive())
	assert.Equal(t, turn.ID, decode[TurnEvent](t, c.next(t, NotifyTurnStarted)).Turn.ID)
	user := decode[ItemEvent](t, c.next(t, NotifyItemStarted))
	assert.Equal(t, "hi", user.Item.UserText())
	assert.Equal(t, "u-1", user.Item.ClientID)

	srv.TokenUsage(th.ID, 112000, 150000, 212000)
	usage := decode[TokenUsageUpdated](t, c.next(t, NotifyTokenUsageUpdated))
	assert.Equal(t, th.ID, usage.ThreadID)
	assert.InDelta(t, 50.0, usage.TokenUsage.ContextUsed(), 1e-9)

	srv.Complete(th.ID, codextest.Completion{Text: "OK"})
	done := decode[TurnEvent](t, c.next(t, NotifyTurnCompleted))
	assert.Equal(t, TurnCompleted, done.Turn.Status)
	require.Len(t, done.Turn.Items, 1)
	assert.Equal(t, "OK", done.Turn.Items[0].Text)

	last, ok, err := c.LastTurn(ctx, th.ID)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, turn.ID, last.ID)
	srv.AddThread("thread-without-turns")
	_, ok, err = c.LastTurn(ctx, "thread-without-turns")
	require.NoError(t, err)
	assert.False(t, ok, "a thread without turns")

	require.NoError(t, c.ThreadNameSet(ctx, th.ID, "named"))
	assert.Equal(t, "named", decode[ThreadNameUpdated](t, c.next(t, NotifyThreadNameUpdated)).ThreadName)
	require.NoError(t, c.ThreadInjectItems(ctx, th.ID, DeveloperMessage("the word is AMBER")))
	inject := srv.Calls(MethodThreadInjectItems)
	require.Len(t, inject, 1)
	assert.Contains(t, string(inject[0]), "the word is AMBER")

	loaded, err := c.ThreadLoadedList(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{th.ID}, loaded)
	require.NoError(t, c.ThreadUnsubscribe(ctx, th.ID))
	assert.Equal(t, 0, srv.Subscribers(th.ID))

	srv.Unload(th.ID)
	_, err = c.TurnStart(ctx, TurnStartParams{ThreadID: th.ID, Input: TextInput("again")})
	assert.True(t, IsThreadNotFound(err), "an unloaded thread: %v", err)
	again, err := c.ThreadResume(ctx, th.ID)
	require.NoError(t, err)
	assert.Equal(t, "named", again.Name)
	assert.Equal(t, ThreadIdle, decode[ThreadStatusChanged](t, c.next(t, NotifyThreadStatusChanged)).Status.Type,
		"a thread the daemon closed goes idle on resume")
	assert.True(t, srv.Loaded(th.ID))
	assert.Equal(t, 1, srv.Subscribers(th.ID))
	resume := srv.Calls(MethodThreadResume)
	assert.JSONEq(t, `{"threadId":"`+th.ID+`","excludeTurns":true}`, string(resume[len(resume)-1]))

	other := dialTest(t, srv, ClientOptions{})
	require.NoError(t, c.ThreadUnsubscribe(ctx, th.ID))
	srv.Close(th.ID)
	for _, tc := range []*testClient{c, other} {
		assert.Equal(t, ThreadNotLoaded, decode[ThreadStatusChanged](t, tc.next(t, NotifyThreadStatusChanged)).Status.Type)
		assert.Equal(t, th.ID, decode[ThreadEvent](t, tc.next(t, NotifyThreadClosed)).ThreadID, "every client, subscribed or not")
	}
	assert.False(t, srv.Loaded(th.ID))
	_, err = c.TurnStart(ctx, TurnStartParams{ThreadID: th.ID, Input: TextInput("again")})
	assert.True(t, IsThreadNotFound(err), "a closed thread: %v", err)
	_, err = c.ThreadResume(ctx, th.ID)
	require.NoError(t, err)
	assert.Equal(t, ThreadIdle, decode[ThreadStatusChanged](t, c.next(t, NotifyThreadStatusChanged)).Status.Type)

	srv.Idle(th.ID)
	idle := decode[ThreadStatusChanged](t, c.next(t, NotifyThreadStatusChanged))
	assert.Equal(t, th.ID, idle.ThreadID)
	assert.Equal(t, ThreadIdle, idle.Status.Type)

	srv.AddThread("thread-of-a-run")
	known, err := c.ThreadResume(ctx, "thread-of-a-run")
	require.NoError(t, err)
	assert.Equal(t, "thread-of-a-run", known.ID)
}

func TestClientTurn(t *testing.T) {
	srv := codextest.NewServer(t)
	c := dialTest(t, srv, ClientOptions{})
	ctx := t.Context()
	th, err := c.ThreadStart(ctx, ThreadStartParams{Cwd: t.TempDir()})
	require.NoError(t, err)
	turn, err := c.TurnStart(ctx, TurnStartParams{ThreadID: th.ID, Input: TextInput("first")})
	require.NoError(t, err)

	t.Run("steer the turn going", func(t *testing.T) {
		err := c.TurnSteer(ctx, TurnSteerParams{ThreadID: th.ID, ExpectedTurnID: "another", Input: TextInput("more")})
		var rpcErr *RPCError
		require.ErrorAs(t, err, &rpcErr)
		assert.False(t, IsThreadNotFound(err))

		require.NoError(t, c.TurnSteer(ctx, TurnSteerParams{ThreadID: th.ID, ExpectedTurnID: turn.ID, Input: TextInput("more")}))
		for {
			e := decode[ItemEvent](t, c.next(t, NotifyItemStarted))
			if e.Item.UserText() == "more" {
				assert.Equal(t, turn.ID, e.TurnID)

				break
			}
		}
	})

	t.Run("a turn/start into the turn going", func(t *testing.T) {
		in, err := c.TurnStart(ctx, TurnStartParams{ThreadID: th.ID, Input: TextInput("into")})
		require.NoError(t, err)
		assert.Equal(t, turn.ID, in.ID)
	})

	t.Run("interrupt", func(t *testing.T) {
		var rpcErr *RPCError
		require.ErrorAs(t, c.TurnInterrupt(ctx, th.ID, "another"), &rpcErr, "not the turn going")
		require.NoError(t, c.TurnInterrupt(ctx, th.ID, turn.ID))
		done := decode[TurnEvent](t, c.next(t, NotifyTurnCompleted))
		assert.Equal(t, TurnInterrupted, done.Turn.Status)
		assert.Empty(t, srv.Turn(th.ID))
	})

	t.Run("a failed turn", func(t *testing.T) {
		_, err := c.TurnStart(ctx, TurnStartParams{ThreadID: th.ID, Input: TextInput("fail")})
		require.NoError(t, err)
		// The events of turn/start go after its answer: wait for them, so
		// that the order below is of the end of the turn alone.
		c.userDone(t, "fail")
		srv.ErrorRetry(th.ID)
		retry := decode[ErrorNotification](t, c.next(t, NotifyError))
		assert.True(t, retry.WillRetry)
		assert.Equal(t, "responseStreamDisconnected", retry.Error.Kind)

		srv.Complete(th.ID, codextest.Completion{
			Status: TurnFailed, ErrorInfo: map[string]any{"httpConnectionFailed": map[string]any{"httpStatusCode": 502}},
			ErrorMessage: "stream disconnected",
		})
		want := TurnError{Message: "stream disconnected", Kind: "httpConnectionFailed", Status: 502}
		// The order of the live daemon: systemError, error, turn/completed.
		m := c.any(t)
		require.Equal(t, NotifyThreadStatusChanged, m.Method)
		assert.Equal(t, ThreadSystemError, decode[ThreadStatusChanged](t, m).Status.Type)
		m = c.any(t)
		require.Equal(t, NotifyError, m.Method)
		fail := decode[ErrorNotification](t, m)
		assert.False(t, fail.WillRetry)
		assert.Equal(t, want, fail.Error)
		m = c.any(t)
		require.Equal(t, NotifyTurnCompleted, m.Method)
		done := decode[TurnEvent](t, m)
		assert.Equal(t, TurnFailed, done.Turn.Status)
		require.NotNil(t, done.Turn.Error)
		assert.Equal(t, want, *done.Turn.Error)

		last, ok, err := c.LastTurn(ctx, th.ID)
		require.NoError(t, err)
		require.True(t, ok)
		require.NotNil(t, last.Error, "thread/turns/list keeps the error")
		assert.Equal(t, want, *last.Error)
	})

	t.Run("a turn of a human in the TUI", func(t *testing.T) {
		human := srv.HumanTurn(th.ID, "from the TUI")
		assert.Equal(t, human, srv.Turn(th.ID))
		assert.Equal(t, human, decode[TurnEvent](t, c.next(t, NotifyTurnStarted)).Turn.ID)
		user := decode[ItemEvent](t, c.next(t, NotifyItemStarted))
		assert.Equal(t, "from the TUI", user.Item.UserText())
		assert.NotEmpty(t, user.Item.ClientID, "the TUI marks its messages")

		assert.Equal(t, human, srv.HumanTurn(th.ID, "more"), "input into the turn going")
		srv.Complete(th.ID, codextest.Completion{Text: "done"})
		c.next(t, NotifyTurnCompleted)
	})

	t.Run("limits", func(t *testing.T) {
		resets := time.Now().Add(time.Hour).Unix()
		srv.RateLimits(100, resets)
		l := decode[RateLimitsUpdated](t, c.next(t, NotifyRateLimitsUpdated))
		until, usedUp := l.RateLimits.UsedUpUntil()
		assert.True(t, usedUp)
		assert.Equal(t, time.Unix(resets, 0), until)
	})
}

func TestClientRequests(t *testing.T) {
	srv := codextest.NewServer(t)
	c := dialTest(t, srv, ClientOptions{})
	other := dialTest(t, srv, ClientOptions{})
	ctx := t.Context()
	th, err := c.ThreadStart(ctx, ThreadStartParams{Cwd: t.TempDir()})
	require.NoError(t, err)
	_, err = other.ThreadResume(ctx, th.ID)
	require.NoError(t, err)
	_, err = c.TurnStart(ctx, TurnStartParams{ThreadID: th.ID, Input: TextInput("touch a file")})
	require.NoError(t, err)

	t.Run("a command: the first answer decides", func(t *testing.T) {
		r := srv.ApproveCommand(th.ID, "touch a.txt")
		m := c.next(t, RequestCommandApproval)
		require.True(t, m.IsRequest())
		a := decode[CommandApproval](t, m)
		assert.Equal(t, "touch a.txt", a.CommandText())
		assert.Equal(t, r.ItemID, a.ItemID)
		require.True(t, other.next(t, RequestCommandApproval).IsRequest(), "every client of the thread gets it")

		require.NoError(t, c.Respond(m.ID, ApprovalResponse{Decision: DecisionAccept}))
		assert.JSONEq(t, `{"decision":"accept"}`, string(r.Reply(t, waitMsg)))
		resolved := decode[ServerRequestResolved](t, other.next(t, NotifyServerRequestResolved))
		assert.JSONEq(t, `0`, string(resolved.RequestID))

		srv.CommandDone(th.ID, r.ItemID, "touch a.txt", ItemCompleted)
		done := decode[ItemEvent](t, c.next(t, NotifyItemCompleted))
		assert.Equal(t, ItemCompleted, done.Item.Status)
		require.NotNil(t, done.Item.ExitCode)
		assert.Equal(t, 0, *done.Item.ExitCode)
	})

	t.Run("a file change", func(t *testing.T) {
		r := srv.ApproveFileChange(th.ID, "/tmp/note.txt")
		m := c.next(t, RequestFileChangeApproval)
		assert.Equal(t, r.ItemID, decode[FileChangeApproval](t, m).ItemID)
		require.NoError(t, c.RespondError(m.ID, -32601, "not handled"))
		assert.JSONEq(t, `{"error":{"code":-32601,"message":"not handled"}}`, string(r.Reply(t, waitMsg)))
	})

	t.Run("an elicitation answered in the TUI first", func(t *testing.T) {
		r := srv.Elicit(th.ID, "docs", "search")
		m := c.next(t, RequestElicitation)
		e := decode[Elicitation](t, m)
		assert.True(t, e.IsToolApproval())
		assert.Equal(t, "mcp__docs__search", e.ToolName())
		srv.AnswerInTUI(r)
		other.resolved(t, r.ID)

		require.NoError(t, c.Respond(m.ID, ElicitationResponse{Action: ElicitationAccept, Content: map[string]any{}}), "a late answer is no error")
		require.NoError(t, c.Call(ctx, MethodThreadLoadedList, struct{}{}, nil), "the daemon read the answer")
		_, answered := r.Replied()
		assert.False(t, answered, "the daemon drops it")
	})

	t.Run("permissions", func(t *testing.T) {
		r := srv.ApprovePermissions(th.ID)
		m := c.next(t, RequestPermissionsApproval)
		a := decode[PermissionsApproval](t, m)
		assert.Equal(t, th.ID, a.ThreadID)
		assert.Equal(t, r.ItemID, a.ItemID)
		assert.Equal(t, th.Cwd, a.Cwd)
		assert.JSONEq(t, `{"network":{"enabled":true},"fileSystem":null}`, string(a.Permissions))
		require.NoError(t, c.Respond(m.ID, PermissionsResponse{Scope: PermissionsSession}))
		assert.JSONEq(t, `{"permissions":{},"scope":"session"}`, string(r.Reply(t, waitMsg)), "nothing granted")
		other.resolved(t, r.ID)
	})

	t.Run("nil is answered with an empty object", func(t *testing.T) {
		r := srv.ApproveFileChange(th.ID, "/tmp/other.txt")
		require.NoError(t, c.Respond(c.next(t, RequestFileChangeApproval).ID, nil))
		assert.JSONEq(t, `{}`, string(r.Reply(t, waitMsg)))
	})
}

func TestClientSubAgent(t *testing.T) {
	srv := codextest.NewServer(t)
	c := dialTest(t, srv, ClientOptions{})
	ctx := t.Context()
	th, err := c.ThreadStart(ctx, ThreadStartParams{Cwd: t.TempDir(), Model: "gpt-test"})
	require.NoError(t, err)
	turn, err := c.TurnStart(ctx, TurnStartParams{ThreadID: th.ID, Input: TextInput("ask a subagent")})
	require.NoError(t, err)

	c.userDone(t, "ask a subagent")
	sub := srv.SubAgent(th.ID)
	require.NotEmpty(t, sub)
	started := decode[ItemEvent](t, c.next(t, NotifyItemCompleted))
	assert.Equal(t, th.ID, started.ThreadID)
	assert.Equal(t, ItemSubAgentActivity, started.Item.Type)
	assert.Equal(t, SubAgentStarted, started.Item.Kind)
	assert.Equal(t, sub, started.Item.AgentThreadID)
	assert.Equal(t, "gpt-test", started.Item.Model)
	subTurn := decode[TurnEvent](t, c.next(t, NotifyTurnStarted))
	assert.Equal(t, sub, subTurn.ThreadID, "the client of the thread hears the subagent")
	assert.Equal(t, srv.Turn(sub), subTurn.Turn.ID)
	assert.True(t, srv.Loaded(sub))
	srv.Complete(sub, codextest.Completion{Text: "4"})
	var order []string
	for len(order) < 3 {
		m := c.any(t)
		switch m.Method {
		case NotifyItemStarted, NotifyItemCompleted:
			if e := decode[ItemEvent](t, m); e.Item.Type == ItemSubAgentActivity {
				order = append(order, m.Method)
				assert.Equal(t, th.ID, e.ThreadID)
				assert.Equal(t, turn.ID, e.TurnID, "the turn that spawned it")
				assert.Equal(t, SubAgentCompleted, e.Item.Kind)
				assert.Equal(t, sub, e.Item.AgentThreadID)
			}
		case NotifyTurnCompleted:
			order = append(order, m.Method)
			done := decode[TurnEvent](t, m)
			assert.Equal(t, sub, done.ThreadID)
			assert.Equal(t, "4", done.Turn.Text())
		}
	}
	assert.Equal(t, []string{NotifyItemStarted, NotifyTurnCompleted, NotifyItemCompleted}, order, "the item of the end around the end of the turn")
	assert.Equal(t, turn.ID, srv.Turn(th.ID), "the turn of the thread goes on")

	t.Run("an interrupted subagent tells nothing", func(t *testing.T) {
		quiet := srv.SubAgent(th.ID)
		srv.Complete(quiet, codextest.Completion{Status: TurnInterrupted})
		srv.Complete(th.ID, codextest.Completion{Text: "DONE"})
		for {
			m := c.any(t)
			if m.Method == NotifyItemStarted || m.Method == NotifyItemCompleted {
				e := decode[ItemEvent](t, m)
				assert.False(t, e.Item.Type == ItemSubAgentActivity && e.Item.Kind == SubAgentCompleted, "an item of the end")
			}
			if m.Method == NotifyTurnCompleted && decode[TurnEvent](t, m).ThreadID == th.ID {
				return
			}
		}
	})
}

func TestClientClosed(t *testing.T) {
	t.Run("the daemon drops the client", func(t *testing.T) {
		srv := codextest.NewServer(t)
		c := dialTest(t, srv, ClientOptions{})
		srv.Hold(MethodThreadLoadedList)
		call := make(chan error, 1)
		go func() {
			_, err := c.ThreadLoadedList(t.Context())
			call <- err
		}()
		require.Eventually(t, func() bool { return len(srv.Calls(MethodThreadLoadedList)) == 1 }, waitMsg, 10*time.Millisecond)

		srv.DropClients()
		select {
		case <-c.Done():
		case <-time.After(waitMsg):
			t.Fatal("Done is not closed")
		}
		require.ErrorIs(t, <-call, ErrClosed, "the call waiting")
		require.ErrorIs(t, c.Err(), ErrClosed)
		_, err := c.ThreadLoadedList(t.Context())
		require.ErrorIs(t, err, ErrClosed, "a call after")
		require.ErrorIs(t, c.Notify("initialized", nil), ErrClosed)
	})

	t.Run("a crash and a new daemon", func(t *testing.T) {
		srv := codextest.NewServer(t)
		c := dialTest(t, srv, ClientOptions{})
		th, err := c.ThreadStart(t.Context(), ThreadStartParams{Cwd: t.TempDir()})
		require.NoError(t, err)
		_, err = c.TurnStart(t.Context(), TurnStartParams{ThreadID: th.ID, Input: TextInput("hi")})
		require.NoError(t, err)
		empty, err := c.ThreadStart(t.Context(), ThreadStartParams{Cwd: t.TempDir()})
		require.NoError(t, err)

		srv.Crash()
		<-c.Done()
		require.NoError(t, srv.Start())
		c2 := dialTest(t, srv, ClientOptions{})
		_, err = c2.ThreadResume(t.Context(), empty.ID)
		assert.True(t, IsThreadNotFound(err), "a thread without a turn or a name was never on disk: %v", err)
		_, err = c2.TurnStart(t.Context(), TurnStartParams{ThreadID: th.ID, Input: TextInput("hi")})
		assert.True(t, IsThreadNotFound(err), "the thread is not loaded after a crash")
		_, err = c2.ThreadResume(t.Context(), th.ID)
		require.NoError(t, err)
		last, ok, err := c2.LastTurn(t.Context(), th.ID)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, TurnInterrupted, last.Status, "the turn the crash cut off")
	})

	t.Run("a message that is not JSON", func(t *testing.T) {
		srv := codextest.NewServer(t)
		c := dialTest(t, srv, ClientOptions{})
		srv.SendRaw("{broken")
		<-c.Done()
		require.ErrorIs(t, c.Err(), ErrClosed)
		assert.Contains(t, c.Err().Error(), "not JSON")
	})

	t.Run("a message over the limit", func(t *testing.T) {
		srv := codextest.NewServer(t)
		c := dialTest(t, srv, ClientOptions{})
		srv.SendRaw(`{"method":"x","params":"` + strings.Repeat("a", maxMessage) + `"}`)
		<-c.Done()
		require.ErrorIs(t, c.Err(), websocket.ErrReadLimit)
	})

	t.Run("a field of another type is read as zero", func(t *testing.T) {
		srv := codextest.NewServer(t)
		c := dialTest(t, srv, ClientOptions{})
		srv.SendRaw(`{"method":"thread/archived","params":{"threadId":"t"},"error":{"code":"x"}}`)
		assert.Equal(t, "thread/archived", c.next(t, "thread/archived").Method)
		_, err := c.ThreadLoadedList(t.Context())
		require.NoError(t, err)
	})

	t.Run("a write to a broken connection", func(t *testing.T) {
		srv := codextest.NewServer(t)
		c := dialTest(t, srv, ClientOptions{})
		_ = c.conn.Close()
		require.ErrorIs(t, c.Notify(MethodInitialized, nil), ErrClosed)
		<-c.Done()
	})

	t.Run("Close", func(t *testing.T) {
		srv := codextest.NewServer(t)
		c := dialTest(t, srv, ClientOptions{})
		c.Close()
		require.ErrorIs(t, c.Err(), ErrClosed)
		require.Eventually(t, func() bool { return srv.Clients() == 0 }, waitMsg, 10*time.Millisecond)
	})
}

func TestClientCall(t *testing.T) {
	srv := codextest.NewServer(t)
	c := dialTest(t, srv, ClientOptions{})

	t.Run("answers to no call are dropped", func(t *testing.T) {
		srv.SendRaw(`{"id":999,"result":{}}`)
		srv.SendRaw(`{"id":"a string","result":{}}`)
		srv.SendRaw(`{"id":null,"method":"thread/archived","params":{"threadId":"t"}}`)
		m := c.next(t, "thread/archived")
		assert.False(t, m.IsRequest(), "a null id is a notification")
		_, err := c.ThreadLoadedList(t.Context())
		require.NoError(t, err)
	})

	t.Run("a call of a context done is not sent", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := c.TurnStart(ctx, TurnStartParams{ThreadID: "t", Input: TextInput("a paid turn")})
		require.ErrorIs(t, err, context.Canceled)
		_, err = c.ThreadLoadedList(t.Context())
		require.NoError(t, err, "the daemon read what was sent before")
		assert.Empty(t, srv.Calls(MethodTurnStart))
	})

	t.Run("an empty list is sent as one, not as null", func(t *testing.T) {
		th, err := c.ThreadStart(t.Context(), ThreadStartParams{Cwd: t.TempDir()})
		require.NoError(t, err)
		require.NoError(t, c.ThreadInjectItems(t.Context(), th.ID))
		_, err = c.HooksList(t.Context())
		require.NoError(t, err)
		_, err = c.TurnStart(t.Context(), TurnStartParams{ThreadID: th.ID})
		require.NoError(t, err)
		require.NoError(t, c.TurnSteer(t.Context(), TurnSteerParams{ThreadID: th.ID, ExpectedTurnID: srv.Turn(th.ID)}))
		for method, field := range map[string]string{
			MethodThreadInjectItems: "items", MethodHooksList: "cwds", MethodTurnStart: "input", MethodTurnSteer: "input",
		} {
			calls := srv.Calls(method)
			require.NotEmpty(t, calls, method)
			assert.JSONEq(t, `[]`, string(decodeRaw[map[string]json.RawMessage](t, calls[len(calls)-1])[field]), method)
		}
	})

	t.Run("a cancelled call", func(t *testing.T) {
		srv.Hold(MethodThreadLoadedList)
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		_, err := c.ThreadLoadedList(ctx)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		srv.Release(MethodThreadLoadedList) // the late answer finds no call
		_, err = c.ThreadLoadedList(t.Context())
		require.NoError(t, err)
	})

	t.Run("an unknown method", func(t *testing.T) {
		err := c.Call(t.Context(), "agentkit/unknown", struct{}{}, nil)
		var rpcErr *RPCError
		require.ErrorAs(t, err, &rpcErr)
		assert.Equal(t, -32600, rpcErr.Code)
		assert.False(t, IsThreadNotFound(err))
	})

	t.Run("a result that does not decode", func(t *testing.T) {
		var v int
		err := c.Call(t.Context(), MethodThreadLoadedList, struct{}{}, &v)
		require.ErrorContains(t, err, "the answer to thread/loaded/list")
	})

	t.Run("a field of the result of another type is read as zero", func(t *testing.T) {
		var v struct {
			Data int `json:"data"`
		}
		require.NoError(t, c.Call(t.Context(), MethodThreadLoadedList, struct{}{}, &v))
	})
}

// TestClientHandler checks what a Handler may do: the reader of the
// connection never waits for it.
func TestClientHandler(t *testing.T) {
	within := func(t *testing.T, what string, done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-time.After(waitMsg):
			t.Fatal(what)
		}
	}
	dial := func(t *testing.T, srv *codextest.Server, handler func(*Client, Message)) *Client {
		t.Helper()
		c, err := Dial(t.Context(), srv.Socket, ClientOptions{Handler: handler})
		require.NoError(t, err)

		return c
	}

	t.Run("a call while it waits, a Close while it waits", func(t *testing.T) {
		srv := codextest.NewServer(t)
		events, quit := make(chan Message), make(chan struct{}) // nobody reads all the events
		c := dial(t, srv, func(_ *Client, m Message) {
			select {
			case events <- m:
			case <-quit:
			}
		})
		for i := range 100 {
			srv.RateLimits(1, int64(i))
		}
		<-events
		_, err := c.ThreadLoadedList(t.Context())
		require.NoError(t, err, "an answer behind 100 messages")
		closed := make(chan struct{})
		go func() {
			defer close(closed)
			c.Close()
		}()
		within(t, "Close waits for the handler", closed)
		close(quit)
	})

	t.Run("it calls, and closes the client", func(t *testing.T) {
		srv := codextest.NewServer(t)
		var loaded []string
		var cerr error
		done := make(chan struct{})
		c := dial(t, srv, func(c *Client, _ Message) {
			defer close(done) // a second message would close it again
			loaded, cerr = c.ThreadLoadedList(context.Background())
			c.Close()
		})
		srv.AddThread("t")
		_, err := c.ThreadResume(t.Context(), "t")
		require.NoError(t, err)
		for range 3 {
			srv.Idle("t")
		}
		within(t, "the handler waits", done)
		require.NoError(t, cerr)
		assert.Equal(t, []string{"t"}, loaded)
		require.ErrorIs(t, c.Err(), ErrClosed)
	})

	t.Run("the messages before the end come, in order", func(t *testing.T) {
		srv := codextest.NewServer(t)
		start, got := make(chan struct{}), make(chan int64, 200)
		c := dial(t, srv, func(_ *Client, m Message) {
			<-start
			got <- decode[RateLimitsUpdated](t, m).RateLimits.Primary.ResetsAt
		})
		for i := range 100 {
			srv.RateLimits(1, int64(i))
		}
		_, err := c.ThreadLoadedList(t.Context())
		require.NoError(t, err, "all 100 are read")
		srv.Crash()
		<-c.Done()
		close(start)
		for i := range 100 {
			select {
			case n := <-got:
				require.Equal(t, int64(i), n)
			case <-time.After(waitMsg):
				t.Fatalf("message %d did not come", i)
			}
		}
		require.Eventually(t, func() bool {
			c.inbox.mu.Lock()
			defer c.inbox.mu.Unlock()

			return c.inbox.ended && len(c.inbox.msgs) == 0
		}, waitMsg, time.Millisecond, "the goroutine of the Handler ends with the connection")
	})
}

// TestDialForeign refuses a socket another could have put there.
func TestDialForeign(t *testing.T) {
	srv := codextest.NewServer(t)
	sock, err := filepath.EvalSymlinks(srv.Socket)
	require.NoError(t, err)
	dir := filepath.Dir(sock)

	require.NoError(t, os.Chmod(dir, 0o777)) //nolint:gosec // the directory under test
	_, err = Dial(t.Context(), srv.Socket, ClientOptions{})
	require.ErrorIs(t, err, ErrForeignSocket, "anyone may replace the socket")
	assert.Empty(t, srv.Calls(MethodInitialize), "nothing was sent there")

	require.NoError(t, os.Chmod(dir, 0o777|os.ModeSticky)) //nolint:gosec // as /tmp
	c, err := Dial(t.Context(), srv.Socket, ClientOptions{})
	require.NoError(t, err, "a file of a sticky directory is its owner's to replace")
	c.Close()
}

// TestMessageDecode reads the params of a message tolerantly.
func TestMessageDecode(t *testing.T) {
	var e ThreadStatusChanged
	m := Message{Method: NotifyThreadStatusChanged, Params: json.RawMessage(`{"threadId":7,"status":{"type":"idle"}}`)}
	require.NoError(t, m.Decode(&e))
	assert.Equal(t, ThreadStatusChanged{Status: ThreadStatus{Type: ThreadIdle}}, e, "a field of another type is left empty")
	require.ErrorContains(t, Message{Method: "x", Params: json.RawMessage(`{`)}.Decode(&e), "codex: x")
}

// TestClientConcurrent makes calls from many goroutines: each gets the answer
// to its own. The race detector reads the rest.
func TestClientConcurrent(t *testing.T) {
	c := dialTest(t, codextest.NewServer(t), ClientOptions{})
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			cwd := fmt.Sprintf("/p/%d", i)
			entries, err := c.HooksList(t.Context(), cwd)
			if assert.NoError(t, err) && assert.Len(t, entries, 1) {
				assert.Equal(t, cwd, entries[0].Cwd)
			}
		})
	}
	wg.Wait()
}

// TestClientParams checks the params of hooks/list and config/batchWrite on
// the test daemon.
func TestClientParams(t *testing.T) {
	srv := codextest.NewServer(t)
	c := dialTest(t, srv, ClientOptions{})
	ctx := t.Context()

	entries, err := c.HooksList(ctx, "/p/a", "/p/b")
	require.NoError(t, err)
	require.Len(t, entries, 2)
	assert.Equal(t, "/p/b", entries[1].Cwd)
	assert.Empty(t, entries[1].Hooks)
	require.NoError(t, c.configBatchWrite(ctx, "projects", map[string]any{"/p/a": map[string]any{"trust_level": "trusted"}}))
	require.NoError(t, c.configBatchWrite(ctx, "model", "gpt-5"))

	assert.JSONEq(t, `{"cwds":["/p/a","/p/b"]}`, string(srv.Calls(MethodHooksList)[0]))
	assert.JSONEq(t, `{"edits":[{"keyPath":"projects","value":{"/p/a":{"trust_level":"trusted"}},"mergeStrategy":"upsert"}],`+
		`"reloadUserConfig":true}`, string(srv.Calls(MethodConfigBatchWrite)[0]))
	cfg, err := ReadConfig(UserConfigPath(srv.Home))
	require.NoError(t, err)
	assert.Equal(t, "trusted", cfg.Value("projects", "/p/a", "trust_level"))
	assert.Equal(t, "gpt-5", cfg.Value("model"))
}

func TestIsThreadNotFound(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"turn/start of a thread not loaded", &RPCError{Code: -32600, Message: "thread not found: 01a2"}, true},
		{"thread/resume of a thread not on disk", &RPCError{Code: -32600, Message: "no rollout found for thread id 01a2"}, true},
		{"thread/turns/list of a thread it lacks", &RPCError{Code: -32600, Message: "thread not loaded: 01a2"}, true},
		{"wrapped", fmt.Errorf("wrapped: %w", &RPCError{Code: -32600, Message: "thread not found: x"}), true},
		{"another invalid request", &RPCError{Code: -32600, Message: "Invalid request: unknown variant `x`"}, false},
		{"the same text, another code", &RPCError{Code: -32603, Message: "thread not found: x"}, false},
		{"no RPC error", context.Canceled, false},
		{"nil", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsThreadNotFound(tt.err))
		})
	}
}

// TestCallWaitsForWriter: a call behind a write that hangs is not sent once
// nobody waits for it — a turn the daemon began would be paid for.
func TestCallWaitsForWriter(t *testing.T) {
	tests := []struct {
		name string
		end  func(srv *codextest.Server, cancel func())
		want error
	}{
		{"its ctx is done", func(_ *codextest.Server, cancel func()) { cancel() }, context.Canceled},
		{"the connection ended", func(srv *codextest.Server, _ func()) { srv.DropClients() }, ErrClosed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := codextest.NewServer(t)
			c := dialTest(t, srv, ClientOptions{})
			th, err := c.ThreadStart(t.Context(), ThreadStartParams{Cwd: t.TempDir()})
			require.NoError(t, err)

			c.writing <- struct{}{} // another write goes
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, terr := c.TurnStart(ctx, TurnStartParams{ThreadID: th.ID, Input: TextInput("test")})
				done <- terr
			}()
			waiting := func() int {
				c.mu.Lock()
				defer c.mu.Unlock()

				return len(c.pending)
			}
			require.Eventually(t, func() bool { return waiting() == 1 }, waitMsg, time.Millisecond)
			tt.end(srv, cancel)
			select {
			case err = <-done:
				require.ErrorIs(t, err, tt.want)
			case <-time.After(waitMsg):
				t.Fatal("the call waits for the writer")
			}
			assert.Zero(t, waiting())

			<-c.writing
			if tt.want == context.Canceled { //nolint:errorlint // the case of the table
				_, err = c.ThreadLoadedList(t.Context())
				require.NoError(t, err, "the connection goes on")
			}
			assert.Empty(t, srv.Calls(MethodTurnStart))
		})
	}
}

// TestInboxFull: how far a Handler may be behind is told by the size of what
// waits, not by the number of the messages: a turn is thousands of small ones.
func TestInboxFull(t *testing.T) {
	type dialled struct {
		*codextest.Server
		*Client
		release chan int // lets the Handler take so many messages
		got     chan int // the size of each it took
	}
	dial := func(t *testing.T) dialled {
		d := dialled{Server: codextest.NewServer(t), release: make(chan int, 1), got: make(chan int, 1<<15)}
		left := 0
		c, err := Dial(t.Context(), d.Socket, ClientOptions{Handler: func(_ *Client, m Message) {
			if left == 0 {
				left = <-d.release // zero once the test is over
			}
			left--
			d.got <- len(m.Params)
		}})
		require.NoError(t, err)
		t.Cleanup(func() {
			c.Close()
			close(d.release)
		})
		d.Client = c

		return d
	}
	taken := func(t *testing.T, d dialled, n int) {
		t.Helper()
		for i := range n {
			select {
			case <-d.got:
			case <-time.After(waitMsg):
				t.Fatalf("message %d did not come: %v", i, d.Err())
			}
		}
	}
	large := `{"method":"large","params":"` + strings.Repeat("x", 8<<20) + `"}`

	t.Run("many small messages wait and all come", func(t *testing.T) {
		const n = 10_000
		d := dial(t)
		for range n {
			d.SendRaw(`{"method":"small","params":{}}`)
		}
		_, err := d.ThreadLoadedList(t.Context())
		require.NoError(t, err, "an answer behind all of them")
		d.release <- n
		taken(t, d, n)
	})

	t.Run("64 MiB behind is the end; what was taken does not count", func(t *testing.T) {
		d := dial(t)
		for range 2 { // 80 MiB, five messages at a time
			for range 5 {
				d.SendRaw(large)
			}
			d.release <- 5
			taken(t, d, 5)
		}
		require.NoError(t, d.Err())

		for range 9 {
			d.SendRaw(large)
		}
		select {
		case <-d.Done():
			require.ErrorIs(t, d.Err(), ErrClosed)
			require.ErrorIs(t, d.Err(), ErrInboxFull)
		case <-time.After(waitMsg):
			t.Fatal("the connection is open")
		}
		_, err := d.ThreadLoadedList(t.Context())
		require.ErrorIs(t, err, ErrInboxFull, "a call says why too")
		d.release <- 9
		taken(t, d, 7) // what waited still comes, and one the Handler may have had
	})

	t.Run("an empty inbox takes a message of any size", func(t *testing.T) {
		q := newInbox()
		require.NoError(t, q.put(Message{Method: "largest", Params: make([]byte, maxMessage)}))
		require.ErrorIs(t, q.put(Message{Method: "next"}), ErrInboxFull)
	})
}
