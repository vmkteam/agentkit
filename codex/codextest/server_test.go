package codextest

import (
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/codex"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const waitMsg = 5 * time.Second

// client is a client of a test daemon that keeps the messages it got.
type client struct {
	*codex.Client
	mu   sync.Mutex
	msgs []codex.Message
}

func dial(t *testing.T, srv *Server, optOut ...string) *client {
	t.Helper()
	c := &client{}
	var err error
	c.Client, err = codex.Dial(t.Context(), srv.Socket, codex.ClientOptions{OptOut: optOut, Handler: func(_ *codex.Client, m codex.Message) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.msgs = append(c.msgs, m)
	}})
	require.NoError(t, err)
	t.Cleanup(c.Close)

	return c
}

// begin starts a thread and a turn in it.
func (c *client) begin(t *testing.T) (thread, turn string) {
	t.Helper()
	th, err := c.ThreadStart(t.Context(), codex.ThreadStartParams{Cwd: t.TempDir()})
	require.NoError(t, err)
	tu, err := c.TurnStart(t.Context(), codex.TurnStartParams{ThreadID: th.ID, Input: codex.TextInput("hi")})
	require.NoError(t, err)

	return th.ID, tu.ID
}

// got waits for a message ok takes.
func (c *client) got(t *testing.T, what string, ok func(m codex.Message) bool) codex.Message {
	t.Helper()
	var found codex.Message
	require.Eventually(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		i := slices.IndexFunc(c.msgs, ok)
		if i >= 0 {
			found = c.msgs[i]
		}

		return i >= 0
	}, waitMsg, time.Millisecond, what)

	return found
}

// settle waits until the client has what the daemon sent it so far, and the
// daemon has read what the client sent.
func (c *client) settle(t *testing.T, srv *Server) {
	t.Helper()
	_, err := c.ThreadLoadedList(t.Context())
	require.NoError(t, err)
	mark := "test/" + newID(4)
	srv.SendRaw(`{"method":"` + mark + `","params":{}}`)
	c.got(t, "the mark", isMethod(mark))
}

// ofThread are the methods and the states of the messages of a thread.
func (c *client) ofThread(t *testing.T, id string) []string {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, m := range c.msgs {
		var p struct {
			ThreadID string             `json:"threadId"`
			Status   codex.ThreadStatus `json:"status"`
		}
		require.NoError(t, m.Decode(&p))
		if p.ThreadID != id {
			continue
		}
		s := m.Method
		if m.Method == codex.NotifyThreadStatusChanged {
			s += " " + p.Status.Type
			if p.Status.WaitsHuman() {
				s += " waits"
			}
		}
		out = append(out, s)
	}

	return out
}

// forget drops the messages so far.
func (c *client) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = nil
}

func isMethod(method string) func(codex.Message) bool {
	return func(m codex.Message) bool { return m.Method == method }
}

// TestTurnOrder ends turns as soon as turn/start is answered: the events of
// the start go before those of the end all the same.
func TestTurnOrder(t *testing.T) {
	srv := NewServer(t)
	c := dial(t, srv)
	want := []string{
		"thread/status/changed active", "turn/started", "item/started", "item/completed",
		"item/started", "item/completed", "thread/status/changed idle", "turn/completed",
	}
	for range 300 {
		thread, _ := c.begin(t)
		srv.Complete(thread, Completion{Text: "Done."})
		c.settle(t, srv)
		require.Equal(t, want, c.ofThread(t, thread))
		c.forget()
	}
}

// TestTurnStepsOrder does what a test does to a turn as soon as the call
// before it is answered: the events keep the order of a live daemon.
func TestTurnStepsOrder(t *testing.T) {
	srv := NewServer(t)
	c := dial(t, srv)
	steps := map[string]func(thread string){
		"a command":  func(thread string) { srv.Command(thread, "ls") },
		"a request":  func(thread string) { srv.AnswerInTUI(srv.ApproveCommand(thread, "ls")) },
		"a subagent": func(thread string) { srv.SubAgent(thread) },
	}
	for name, step := range steps {
		t.Run(name, func(t *testing.T) {
			for range 100 {
				thread, _ := c.begin(t)
				step(thread)
				c.settle(t, srv)
				got := c.ofThread(t, thread)
				require.Greater(t, len(got), 4, got)
				require.Equal(t, []string{"thread/status/changed active", "turn/started", "item/started", "item/completed"}, got[:4],
					"the start of the turn first")
				srv.Complete(thread, Completion{})
				c.settle(t, srv)
				c.forget()
			}
		})
	}

	t.Run("an answer of a client, then the end", func(t *testing.T) {
		for range 300 {
			thread, _ := c.begin(t)
			r := srv.ApproveCommand(thread, "ls")
			asked := c.got(t, "the request", func(m codex.Message) bool {
				var a codex.CommandApproval

				return m.Method == codex.RequestCommandApproval && m.Decode(&a) == nil && a.ThreadID == thread
			})
			require.NoError(t, c.Respond(asked.ID, codex.ApprovalResponse{Decision: codex.DecisionAccept}))
			r.Reply(t, waitMsg)
			srv.Complete(thread, Completion{Text: "Done."})
			c.settle(t, srv)
			got := c.ofThread(t, thread)
			require.Equal(t, []string{"thread/status/changed idle", "turn/completed"}, got[len(got)-2:], "nothing of the answer after the end")
			c.forget()
		}
	})
}

// TestThreadsItLacks are the answers of a live app-server of 0.180.0, asked in
// an empty CODEX_HOME.
func TestThreadsItLacks(t *testing.T) {
	srv := NewServer(t)
	c := dial(t, srv)
	const turn = "01a29811-fb53-79e0-903b-d68a5f3a8124"
	calls := map[string]func(id string) error{
		"inject": func(id string) error {
			return c.ThreadInjectItems(t.Context(), id, codex.DeveloperMessage("x"))
		},
		"name": func(id string) error { return c.ThreadNameSet(t.Context(), id, "n") },
		"last turn": func(id string) error {
			_, _, err := c.LastTurn(t.Context(), id)

			return err
		},
		"steer": func(id string) error {
			return c.TurnSteer(t.Context(), codex.TurnSteerParams{ThreadID: id, ExpectedTurnID: turn, Input: codex.TextInput("x")})
		},
		"interrupt": func(id string) error { return c.TurnInterrupt(t.Context(), id, turn) },
	}
	for name, call := range calls {
		require.True(t, codex.IsThreadNotFound(call("01a29811-fb53-79e0-903b-d68a5f3a0000")), "%s of one it never had", name)
	}

	th, err := c.ThreadStart(t.Context(), codex.ThreadStartParams{Cwd: t.TempDir()})
	require.NoError(t, err)
	require.NoError(t, c.ThreadNameSet(t.Context(), th.ID, "kept"))
	srv.Unload(th.ID)
	for name, lost := range map[string]bool{"inject": true, "steer": true, "interrupt": true, "name": false, "last turn": false} {
		err := calls[name](th.ID)
		assert.Equal(t, lost, codex.IsThreadNotFound(err), "%s of one on disk, not loaded: %v", name, err)
	}
}

func TestRequestsOfTurn(t *testing.T) {
	srv := NewServer(t)
	c := dial(t, srv)

	t.Run("the thread waits until all are answered", func(t *testing.T) {
		thread, _ := c.begin(t)
		first, second := srv.ApproveCommand(thread, "ls"), srv.ApproveFileChange(thread, "/tmp/a")
		th, err := dial(t, srv).ThreadResume(t.Context(), thread)
		require.NoError(t, err)
		assert.True(t, th.Status.WaitsHuman(), "a client that joins sees it")

		srv.AnswerInTUI(first)
		th, err = c.ThreadResume(t.Context(), thread)
		require.NoError(t, err)
		assert.True(t, th.Status.WaitsHuman(), "one is left")
		srv.AnswerInTUI(second)
		th, err = c.ThreadResume(t.Context(), thread)
		require.NoError(t, err)
		assert.True(t, th.Status.IsActive())
		assert.False(t, th.Status.WaitsHuman())
		srv.Complete(thread, Completion{Text: "Done."})
	})

	t.Run("input to a command is asked for as a command, of its own kind", func(t *testing.T) {
		thread, turn := c.begin(t)
		item := srv.Command(thread, "python3 -i")
		r := srv.ApproveInput(thread, item, "print(6*7)")
		var a codex.CommandApproval
		asked := c.got(t, "the request", func(m codex.Message) bool {
			return m.Method == codex.RequestCommandApproval && m.Decode(&a) == nil && a.ThreadID == thread
		})
		assert.Equal(t, codex.RequestCommandApproval, r.Method)
		assert.Equal(t, codex.CommandStdin, a.Kind)
		assert.Equal(t, item, a.ItemID)
		assert.Equal(t, turn, a.TurnID)
		assert.NotEmpty(t, a.ApprovalID)
		assert.Contains(t, a.Command, "print(6*7)")
		require.NoError(t, c.Respond(asked.ID, codex.ApprovalResponse{Decision: codex.DecisionAccept}))
		assert.JSONEq(t, `{"decision":"accept"}`, string(r.Reply(t, waitMsg)))
		srv.Complete(thread, Completion{Text: "42"})
	})

	t.Run("an answer after the end of the turn is dropped", func(t *testing.T) {
		thread, turn := c.begin(t)
		r := srv.ApproveCommand(thread, "ls")
		asked := c.got(t, "the request", func(m codex.Message) bool {
			var a codex.CommandApproval

			return m.Method == codex.RequestCommandApproval && m.Decode(&a) == nil && a.ThreadID == thread
		})
		require.NoError(t, c.TurnInterrupt(t.Context(), thread, turn))
		c.settle(t, srv)
		before := c.ofThread(t, thread)
		require.Equal(t, []string{codex.NotifyTurnCompleted, codex.NotifyServerRequestResolved}, before[len(before)-2:],
			"the request is closed after the turn, as a live daemon does")

		require.NoError(t, c.Respond(asked.ID, codex.ApprovalResponse{Decision: codex.DecisionAccept}))
		c.settle(t, srv)
		_, replied := r.Replied()
		assert.False(t, replied)
		assert.Equal(t, before, c.ofThread(t, thread), "an idle thread stays idle")
	})
}

func TestOptOut(t *testing.T) {
	srv := NewServer(t)
	deaf, c := dial(t, srv, codex.NotifyTurnCompleted, codex.NotifyRateLimitsUpdated), dial(t, srv)
	thread, _ := deaf.begin(t)
	_, err := c.ThreadResume(t.Context(), thread)
	require.NoError(t, err)
	srv.Complete(thread, Completion{Text: "Done."})
	srv.RateLimits(100, 1)
	c.got(t, "to a client of the thread", isMethod(codex.NotifyTurnCompleted))
	c.got(t, "to every client", isMethod(codex.NotifyRateLimitsUpdated))
	deaf.settle(t, srv)
	deaf.mu.Lock()
	defer deaf.mu.Unlock()
	for _, m := range deaf.msgs {
		assert.NotContains(t, []string{codex.NotifyTurnCompleted, codex.NotifyRateLimitsUpdated}, m.Method)
	}
}

// TestNullArrays refuses null where the schema has an array.
func TestNullArrays(t *testing.T) {
	srv := NewServer(t)
	c := dial(t, srv)
	for method, params := range map[string]string{
		codex.MethodTurnStart: `{"threadId":"t","input":null}`, codex.MethodTurnSteer: `{"threadId":"t","input":null}`,
		codex.MethodThreadInjectItems: `{"threadId":"t","items":null}`, codex.MethodHooksList: `{"cwds":null}`,
	} {
		err := c.Call(t.Context(), method, json.RawMessage(params), nil)
		require.ErrorContains(t, err, "expected a sequence", method)
	}
	require.NoError(t, c.Call(t.Context(), codex.MethodHooksList, struct{}{}, nil), "cwds may be left out")
}

// failures is a test that keeps its failures.
type failures struct {
	testing.TB
	mu   sync.Mutex
	errs []string
}

func (f *failures) Errorf(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs = append(f.errs, fmt.Sprintf(format, args...))
}

// TestNoTurn fails the test that does what a thread without a turn going
// cannot: the live daemon would never send it.
func TestNoTurn(t *testing.T) {
	tb := &failures{TB: t}
	srv := NewServer(tb)
	srv.AddThread("idle")
	for name, do := range map[string]func(id string){
		"Complete":           func(id string) { srv.Complete(id, Completion{}) },
		"Command":            func(id string) { srv.Command(id, "ls") },
		"SubAgent":           func(id string) { srv.SubAgent(id) },
		"ErrorRetry":         func(id string) { srv.ErrorRetry(id) },
		"ApproveCommand":     func(id string) { srv.ApproveCommand(id, "ls") },
		"ApproveFileChange":  func(id string) { srv.ApproveFileChange(id, "/tmp/a") },
		"ApprovePermissions": func(id string) { srv.ApprovePermissions(id) },
		"Elicit":             func(id string) { srv.Elicit(id, "docs", "search") },
		"HumanTurn":          func(id string) { srv.HumanTurn(id, "hi") }, // not loaded
	} {
		for _, id := range []string{"idle", "unknown"} {
			t.Run(name+" "+id, func(t *testing.T) {
				tb.errs = nil
				do(id)
				require.Len(t, tb.errs, 1)
				assert.Contains(t, tb.errs[0], id)
			})
		}
	}
}
