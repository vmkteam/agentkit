package opencode

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/opencode/opencodetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// listener reads the stream of a client into a channel, as a consumer does.
type listener struct {
	ch   chan Notification
	done chan struct{} // closed when the stream ends, with err
	err  error
}

// listen opens the stream of c and waits for server.connected: the events of
// a turn begun before it would be lost.
func listen(t *testing.T, c *Client) *listener {
	t.Helper()
	l := &listener{ch: make(chan Notification, 1024), done: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer close(l.done)
		l.err = c.Events(ctx, func(n Notification) {
			select {
			case l.ch <- n:
			case <-ctx.Done():
			}
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-l.done
	})
	l.until(t, "", NotifyServerConnected)

	return l
}

// until reads the events of session up to the first of types and gives them
// all, the match last.
func (l *listener) until(t *testing.T, session string, types ...string) []Notification {
	t.Helper()

	return l.untilIn(t, []string{session}, session, types...)
}

// untilIn reads the events of sessions up to the first of types in the
// session last, and gives them all, the match last.
func (l *listener) untilIn(t *testing.T, sessions []string, last string, types ...string) []Notification {
	t.Helper()
	var seen []Notification
	timeout := time.After(5 * time.Second)
	for {
		select {
		case n := <-l.ch:
			if !slices.Contains(sessions, n.SessionID()) {
				continue
			}
			seen = append(seen, n)
			if n.SessionID() == last && slices.Contains(types, n.Type) {
				return seen
			}
		case <-l.done:
			t.Fatalf("waiting for %v: the stream ended: %v", types, l.err)
		case <-timeout:
			t.Fatalf("no %v; seen %v", types, typesOf(seen))
		}
	}
}

// dropped waits for the stream to break, as a dropped connection breaks it.
func (l *listener) dropped(t *testing.T) {
	t.Helper()
	select {
	case <-l.done:
		require.ErrorIs(t, l.err, io.ErrUnexpectedEOF)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "the stream was not dropped")
	}
}

func typesOf(ns []Notification) []string {
	out := make([]string, 0, len(ns))
	for _, n := range ns {
		out = append(out, n.Type)
	}

	return out
}

func decodeLast[T any](t *testing.T, ns []Notification) T {
	t.Helper()
	var v T
	require.NoError(t, ns[len(ns)-1].Decode(&v))

	return v
}

// onTestService is a test service with a client and its stream, and a
// session in a directory of the test.
func onTestService(t *testing.T) (*opencodetest.Service, *Client, *listener, Session) {
	t.Helper()
	srv := opencodetest.NewService(t)
	c := NewClient(Endpoint{URL: srv.URL, Password: srv.Password}, ClientOptions{})
	l := listen(t, c)
	s, err := c.CreateSession(t.Context(), SessionCreate{
		Title: "agentkit", Model: &ModelRef{ProviderID: "opencode", ID: "deepseek-v4.1-flash-free"}, Location: &Location{Directory: t.TempDir()},
	})
	require.NoError(t, err)
	created := decodeLast[SessionCreated](t, l.until(t, s.ID, NotifySessionCreated))
	assert.Equal(t, s.Location, created.Location)

	return srv, c, l, s
}

func TestClientOnTestService(t *testing.T) {
	t.Run("a turn with a command, the usage and the history", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		srv.SetPageSize(2)
		item, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "list the files"})
		require.NoError(t, err)
		ns := l.until(t, s.ID, NotifyStepStarted)
		assert.Equal(t, []string{NotifyInboxEnqueued, NotifyExecutionStarted, NotifyInboxDelivered, NotifyStepStarted}, typesOf(ns))
		enq := decodeLast[InboxEnqueued](t, ns[:1])
		assert.Equal(t, item.ID, enq.InboxID)
		assert.Equal(t, "list the files", enq.Item.Payload.Text)
		step := decodeLast[StepStarted](t, ns)
		assert.Equal(t, "opencode/deepseek-v4.1-flash-free", step.Model.String())
		active, err := c.ActiveSessions(t.Context())
		require.NoError(t, err)
		assert.Equal(t, []string{s.ID}, active)

		tool := srv.Command(s.ID, "ls")
		called := decodeLast[ToolCalled](t, l.until(t, s.ID, NotifyToolCalled))
		assert.Equal(t, tool, called.ID)
		assert.JSONEq(t, `{"command":"ls"}`, string(called.Input))
		srv.ToolDone(s.ID, tool, "a.txt\n")
		done := decodeLast[ToolEnded](t, l.until(t, s.ID, NotifyToolSuccess))
		assert.Equal(t, []ToolContent{{Type: "text", Text: "a.txt\n"}}, done.Content)
		srv.Step(s.ID, opencodetest.Tokens{Input: 100, Output: 10}, 0.01)
		srv.Complete(s.ID, opencodetest.Completion{Text: "a.txt", Tokens: opencodetest.Tokens{Input: 120, Output: 5, CacheRead: 100}, Cost: 0.02})
		ns = l.until(t, s.ID, NotifyExecutionSucceeded)
		text := decodeLast[TextEnded](t, filter(ns, NotifyTextEnded))
		assert.Equal(t, "a.txt", text.Text)
		ended := decodeLast[StepEnded](t, filter(ns, NotifyStepEnded))
		assert.Equal(t, "stop", ended.Finish)
		assert.Equal(t, 120, ended.Tokens.Input)
		usage := decodeLast[UsageUpdated](t, filter(ns, NotifyUsageUpdated))
		assert.Equal(t, 220, usage.Tokens.Input, "accrued")
		assert.InDelta(t, 0.03, usage.Cost, 1e-9)

		got, err := c.Session(t.Context(), s.ID)
		require.NoError(t, err)
		assert.Equal(t, usage.Tokens, got.Tokens)
		assert.Equal(t, "succeeded", got.Outcome)
		active, err = c.ActiveSessions(t.Context())
		require.NoError(t, err)
		assert.Empty(t, active)

		var types []string
		var last string
		for cursor := ""; ; {
			msgs, next, err := c.Messages(t.Context(), s.ID, MessagesOptions{Cursor: cursor})
			require.NoError(t, err)
			if len(msgs) == 0 {
				assert.Empty(t, next, "the page after the last has no cursor")

				break
			}
			require.NotEmpty(t, next, "a page with messages has a cursor")
			for _, m := range msgs {
				types = append(types, m.Type)
				if m.Type == MessageAssistant && last == "" {
					last = m.LastText()
				}
			}
			cursor = next
		}
		assert.Equal(t, []string{MessageIdle, MessageAssistant, MessageAssistant, MessageUser}, types, "newest first")
		assert.Equal(t, "a.txt", last)
	})

	t.Run("a request: the first answer decides, a late one is not found", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "touch x"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		r := srv.Ask(s.ID, "touch x")
		asked := decodeLast[PermissionRequest](t, l.until(t, s.ID, NotifyPermissionAsked))
		assert.Equal(t, PermissionRequest{
			ID: r.ID, SessionID: s.ID, Action: "shell", Resources: []string{"touch x"}, Save: []string{"touch *"},
			Source: asked.Source,
		}, asked)
		pending, err := c.PermissionRequests(t.Context(), s.Location.Directory)
		require.NoError(t, err)
		assert.Equal(t, []PermissionRequest{asked}, pending)
		other, err := c.PermissionRequests(t.Context(), t.TempDir())
		require.NoError(t, err)
		assert.Empty(t, other, "the requests of another directory")

		require.NoError(t, c.ReplyPermission(t.Context(), s.ID, r.ID, PermissionReply{Decision: ReplyReject, Message: "not here"}))
		assert.Equal(t, opencodetest.Answer{Decision: "reject", Message: "not here"}, r.Reply(t, time.Second))
		ns := l.until(t, s.ID, NotifyToolFailed)
		replied := decodeLast[PermissionReplied](t, filter(ns, NotifyPermissionReplied))
		assert.Equal(t, ReplyReject, replied.Reply)
		failed := decodeLast[ToolEnded](t, ns)
		require.NotNil(t, failed.Error)
		assert.Equal(t, Error{Type: "permission.rejected", Message: "not here"}, *failed.Error)

		err = c.ReplyPermission(t.Context(), s.ID, r.ID, PermissionReply{Decision: ReplyOnce})
		assert.True(t, IsNotFound(err), "%v", err)
		_, again := r.Replied()
		assert.False(t, again, "a late answer does not reach the request")
		pending, err = c.PermissionRequests(t.Context(), s.Location.Directory)
		require.NoError(t, err)
		assert.Empty(t, pending)
	})

	t.Run("the TUI answers first", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		srv.HumanPrompt(s.ID, "touch y")
		l.until(t, s.ID, NotifyStepStarted)
		r := srv.Ask(s.ID, "touch y")
		l.until(t, s.ID, NotifyPermissionAsked)
		srv.AnswerInTUI(r, "once")
		assert.Equal(t, ReplyOnce, decodeLast[PermissionReplied](t, l.until(t, s.ID, NotifyPermissionReplied)).Reply)
		err := c.ReplyPermission(t.Context(), s.ID, r.ID, PermissionReply{Decision: ReplyReject})
		assert.True(t, IsNotFound(err), "%v", err)
	})

	t.Run("an interrupt", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "sleep"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		srv.Command(s.ID, "sleep 60")
		l.until(t, s.ID, NotifyToolCalled)

		ok, err := c.Interrupt(t.Context(), s.ID)
		require.NoError(t, err)
		assert.True(t, ok)
		ns := l.until(t, s.ID, NotifyExecutionInterrupted)
		assert.Equal(t, []string{NotifyToolFailed, NotifyStepFailed, NotifyUsageUpdated, NotifyExecutionInterrupted}, typesOf(ns))
		assert.Equal(t, true, decodeLast[ToolEnded](t, ns[:1]).Metadata["interrupted"], "an interrupted shell, as recorded")
		assert.Equal(t, ReasonUser, decodeLast[ExecutionInterrupted](t, ns).Reason)
		assert.False(t, srv.Active(s.ID))
		ok, err = c.Interrupt(t.Context(), s.ID)
		require.NoError(t, err)
		assert.False(t, ok, "no turn")
	})

	t.Run("a subagent works in a session of its own and reports to its parent", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "look around"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		child := srv.SubAgent(s.ID, "general", "list the files", "List the files.")
		require.NotEmpty(t, child)
		ns := l.untilIn(t, []string{s.ID, child}, child, NotifyStepStarted)
		assert.Equal(t, "general", decodeLast[StepStarted](t, ns).Agent, "a step of the subagent names its agent")
		created := decodeLast[SessionCreated](t, filter(ns, NotifySessionCreated))
		assert.Equal(t, SessionCreated{
			SessionID: child, ParentID: s.ID, Title: "list the files", Agent: "general",
			Model: &ModelRef{ProviderID: s.Model.ProviderID, ID: s.Model.ID, Variant: "default"}, Location: s.Location,
		}, created, "the model of the parent, the variant named")
		started := decodeLast[ToolEnded](t, filter(ns, NotifyToolSuccess))
		require.Len(t, started.Content, 1)
		assert.Contains(t, started.Content[0].Text, "(sessionID: "+child+")")
		task := decodeLast[InboxEnqueued](t, filter(ns, NotifyInboxEnqueued))
		assert.Equal(t, "You are a subagent spawned by another session.\nList the files.", task.Item.Payload.Text)

		srv.Complete(s.ID, opencodetest.Completion{Text: "launched"})
		l.until(t, s.ID, NotifyExecutionSucceeded)
		srv.Complete(child, opencodetest.Completion{Text: "a.txt b.txt"})
		l.until(t, child, NotifyExecutionSucceeded)
		ns = l.until(t, s.ID, NotifyStepStarted)
		result := decodeLast[InboxEnqueued](t, filter(ns, NotifyInboxEnqueued))
		assert.Equal(t, InboxEntry{
			Type: InputSynthetic, Delivery: DeliverySteer,
			Payload: InboxPayload{
				Text:        "<background-result kind=\"subagent\" sessionID=\"" + child + "\" state=\"completed\" description=\"list the files\">\na.txt b.txt\n</background-result>",
				Description: "list the files",
				Metadata:    map[string]any{"source": "subagent", "childID": child, "agent": "General", "state": "completed"},
			},
		}, result.Item)
		assert.True(t, srv.Active(s.ID), "the result starts a turn of the parent")
	})

	t.Run("a model switched for the next steps", func(t *testing.T) {
		_, c, l, s := onTestService(t)
		before := *s.Model
		before.Variant = "default" // the service names the variant of a model the session had
		next := ModelRef{ProviderID: "agentkit", ID: "fake"}
		require.NoError(t, c.SwitchModel(t.Context(), s.ID, next))
		selected := decodeLast[ModelSelected](t, l.until(t, s.ID, NotifyModelSelected))
		assert.Equal(t, ModelSelected{SessionID: s.ID, Model: next, Previous: &before}, selected)

		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "hi"})
		require.NoError(t, err)
		step := decodeLast[StepStarted](t, l.until(t, s.ID, NotifyStepStarted))
		assert.Equal(t, ModelRef{ProviderID: next.ProviderID, ID: next.ID, Variant: "default"}, step.Model)
		got, err := c.Session(t.Context(), s.ID)
		require.NoError(t, err)
		assert.Equal(t, &next, got.Model)

		err = c.SwitchModel(t.Context(), "ses_missing", next)
		assert.True(t, IsNotFound(err), "%v", err)
	})

	t.Run("the environment of the commands of a session", func(t *testing.T) {
		srv, c, _, s := onTestService(t)
		_, ok := srv.Environment(s.ID)
		assert.False(t, ok, "none put")
		vars := map[string]string{"PATH": "/usr/bin:/bin", "AGENTKIT_ENV": "on"}
		require.NoError(t, c.PutEnvironment(t.Context(), s.ID, vars))
		env, ok := srv.Environment(s.ID)
		require.True(t, ok)
		assert.Equal(t, vars, env)

		require.NoError(t, c.PutEnvironment(t.Context(), s.ID, nil))
		env, ok = srv.Environment(s.ID)
		require.True(t, ok, "nil puts an empty environment")
		assert.Empty(t, env)
	})

	t.Run("a synthetic input waits for the prompt", func(t *testing.T) {
		_, c, l, s := onTestService(t)
		wait := false
		syn, err := c.Synthetic(t.Context(), s.ID, Synthetic{Text: "the code word is AMBER", Description: "context", Resume: &wait})
		require.NoError(t, err)
		assert.Equal(t, InputSynthetic, syn.Type)
		assert.Equal(t, "context", syn.Payload.Description)
		ns := l.until(t, s.ID, NotifyInboxEnqueued)
		assert.Equal(t, InputSynthetic, decodeLast[InboxEnqueued](t, ns).Item.Type)

		p, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "the word?"})
		require.NoError(t, err)
		ns = l.until(t, s.ID, NotifyStepStarted)
		dn := filter(ns, NotifyInboxDelivered)
		delivered := make([]string, 0, len(dn))
		for _, n := range dn {
			var d InboxDelivered
			require.NoError(t, n.Decode(&d))
			delivered = append(delivered, d.InboxID)
		}
		assert.Equal(t, []string{syn.ID, p.ID}, delivered)

		again, err := c.Prompt(t.Context(), s.ID, Prompt{ID: p.ID, Text: "the word?"})
		require.NoError(t, err)
		assert.Equal(t, p, again, "a retry with the same id is the first input")
	})

	t.Run("an input steered into a turn waits for the end of the step", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "first"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)

		second, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "second", Metadata: map[string]any{"by": "agentkit"}})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyInboxEnqueued)
		srv.Step(s.ID, opencodetest.Tokens{}, 0)
		ns := l.until(t, s.ID, NotifyStepStarted)
		assert.Equal(t, []string{NotifyStepEnded, NotifyUsageUpdated, NotifyInboxDelivered, NotifyStepStarted}, typesOf(ns))
		assert.Equal(t, second.ID, decodeLast[InboxDelivered](t, filter(ns, NotifyInboxDelivered)).InboxID)

		third, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "third"})
		require.NoError(t, err)
		srv.Complete(s.ID, opencodetest.Completion{Text: "two"})
		ns = l.until(t, s.ID, NotifyStepStarted)
		assert.NotContains(t, typesOf(ns), NotifyExecutionSucceeded, "the turn goes on with a step for it")
		assert.Equal(t, third.ID, decodeLast[InboxDelivered](t, filter(ns, NotifyInboxDelivered)).InboxID)
		srv.Complete(s.ID, opencodetest.Completion{Text: "three"})
		l.until(t, s.ID, NotifyExecutionSucceeded)
		assert.False(t, srv.Active(s.ID))
	})

	t.Run("an input left by an interrupt waits for the next prompt", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "first"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		left, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "left"})
		require.NoError(t, err)
		_, err = c.Interrupt(t.Context(), s.ID)
		require.NoError(t, err)
		l.until(t, s.ID, NotifyExecutionInterrupted)
		assert.False(t, srv.Active(s.ID))

		next, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "next"})
		require.NoError(t, err)
		delivered := filter(l.until(t, s.ID, NotifyStepStarted), NotifyInboxDelivered)
		got := make([]string, 0, len(delivered))
		for _, n := range delivered {
			got = append(got, decodeLast[InboxDelivered](t, []Notification{n}).InboxID)
		}
		assert.Equal(t, []string{left.ID, next.ID}, got)
	})

	t.Run("a queued input goes into the turn after its last step", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "first"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		q, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "second", Delivery: DeliveryQueue})
		require.NoError(t, err)
		ns := l.until(t, s.ID, NotifyInboxEnqueued)
		assert.Len(t, ns, 1, "queued, not delivered")
		srv.Complete(s.ID, opencodetest.Completion{Text: "one"})
		ns = l.until(t, s.ID, NotifyInboxDelivered)
		assert.Empty(t, filter(ns, NotifyExecutionSucceeded), "the turn goes on")
		assert.NotEmpty(t, filter(ns, NotifyStepEnded))
		assert.Equal(t, q.ID, decodeLast[InboxDelivered](t, ns).InboxID)
		assert.True(t, srv.Active(s.ID))

		srv.Complete(s.ID, opencodetest.Completion{Text: "two"})
		ns = l.until(t, s.ID, NotifyExecutionSucceeded)
		assert.Equal(t, NotifyStepStarted, ns[0].Type)
		msgs, _, err := c.Messages(t.Context(), s.ID, MessagesOptions{Oldest: true})
		require.NoError(t, err)
		kinds := make([]string, 0, len(msgs))
		for _, m := range msgs {
			kinds = append(kinds, m.Type)
		}
		assert.Equal(t, []string{MessageUser, MessageAssistant, MessageUser, MessageAssistant, MessageIdle}, kinds, "one end for both")
	})

	t.Run("a session: create again, change, instructions, delete", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		again, err := c.CreateSession(t.Context(), SessionCreate{ID: s.ID, Title: "other"})
		require.NoError(t, err)
		assert.Equal(t, s, again)

		title := "renamed"
		require.NoError(t, c.UpdateSession(t.Context(), s.ID, SessionUpdate{Title: &title, Metadata: map[string]any{"owner": "agentkit"}}))
		assert.Equal(t, "renamed", decodeLast[struct{ Title string }](t, l.until(t, s.ID, "session.renamed")).Title)
		l.until(t, s.ID, "session.metadata.updated")
		got, err := c.Session(t.Context(), s.ID)
		require.NoError(t, err)
		assert.Equal(t, "renamed", got.Title)
		assert.Equal(t, map[string]any{"owner": "agentkit"}, got.Metadata)

		require.NoError(t, c.PutInstruction(t.Context(), s.ID, "agentkit", "be brief"))
		v, ok := srv.Instruction(s.ID, "agentkit")
		assert.True(t, ok)
		assert.Equal(t, "be brief", v)

		require.NoError(t, c.DeleteSession(t.Context(), s.ID))
		l.until(t, s.ID, NotifySessionDeleted)
		_, err = c.Session(t.Context(), s.ID)
		assert.True(t, IsNotFound(err), "%v", err)
		var ae *APIError
		require.ErrorAs(t, err, &ae)
		assert.Equal(t, "SessionNotFoundError", ae.Tag)
	})

	t.Run("a child: at the place of its parent, deleted with it", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		rules := []Rule{{Action: ActionQuestion, Effect: Deny}}
		require.NoError(t, c.UpdateSession(t.Context(), s.ID, SessionUpdate{Permissions: rules, Metadata: map[string]any{"owner": "agentkit"}}))
		child, err := c.CreateSession(t.Context(), SessionCreate{ParentID: s.ID, Location: &Location{Directory: t.TempDir()}})
		require.NoError(t, err)
		assert.Equal(t, s.Location, child.Location, "whatever its own says")
		assert.Equal(t, rules, child.Permissions)
		assert.Equal(t, map[string]any{"owner": "agentkit"}, child.Metadata)
		grandchild, err := c.CreateSession(t.Context(), SessionCreate{ParentID: child.ID})
		require.NoError(t, err)
		_, err = c.CreateSession(t.Context(), SessionCreate{ParentID: "ses_missing"})
		assert.True(t, IsNotFound(err), "%v", err)

		_, err = c.Prompt(t.Context(), child.ID, Prompt{Text: "work"})
		require.NoError(t, err)
		l.until(t, child.ID, NotifyStepStarted)
		srv.Ask(child.ID, "ls")
		require.NoError(t, c.DeleteSession(t.Context(), s.ID))
		ns := l.untilIn(t, []string{s.ID, child.ID, grandchild.ID}, grandchild.ID, NotifySessionDeleted)
		assert.Len(t, filter(ns, NotifySessionDeleted), 3)
		assert.Len(t, filter(ns, NotifyExecutionInterrupted), 1, "the turn of the child")
		for _, id := range []string{s.ID, child.ID, grandchild.ID} {
			_, err = c.Session(t.Context(), id)
			assert.True(t, IsNotFound(err), "%v", err)
		}
	})

	t.Run("a session of the TUI", func(t *testing.T) {
		srv, c, l, _ := onTestService(t)
		dir := t.TempDir()
		id := srv.AddSession(dir)
		created := decodeLast[SessionCreated](t, l.until(t, id, NotifySessionCreated))
		assert.Equal(t, dir, created.Location.Directory)
		got, err := c.Session(t.Context(), id)
		require.NoError(t, err)
		assert.Equal(t, dir, got.Location.Directory)
	})

	t.Run("the models and the MCP servers of a directory", func(t *testing.T) {
		srv, c, _, s := onTestService(t)
		models, err := c.Models(t.Context(), s.Location.Directory)
		require.NoError(t, err)
		i := slices.IndexFunc(models, func(m Model) bool { return m.ProviderID == "opencode" && m.ID == "deepseek-v4.1-flash-free" })
		require.GreaterOrEqual(t, i, 0)
		assert.Positive(t, models[i].Limit.Context)

		srv.AddMCP("docs", MCPConnected, "")
		srv.AddMCP("down", MCPFailed, "connection refused")
		servers, err := c.MCP(t.Context(), s.Location.Directory)
		require.NoError(t, err)
		assert.Equal(t, []MCPServerState{
			{Name: "docs", Status: MCPStatus{Status: MCPConnected}},
			{Name: "down", Status: MCPStatus{Status: MCPFailed, Error: "connection refused"}},
		}, servers)
		info, err := c.Info(t.Context())
		require.NoError(t, err)
		assert.Equal(t, srv.Version, info.Version)

		skillPath := filepath.Join(SkillDir(s.Location.Directory), "review", "SKILL.md")
		srv.AddSkill("review", "Review", "reviews a change", skillPath)
		skills, err := c.Skills(t.Context(), s.Location.Directory)
		require.NoError(t, err)
		require.Equal(t, []Skill{{ID: "review", Name: "Review", Description: "reviews a change", Path: skillPath}}, skills)
		assert.False(t, skills[0].Builtin())
		assert.True(t, Skill{ID: "review", Path: "skill://review/SKILL.md"}.Builtin(), "one of opencode's own")

		require.NoError(t, c.Reload(t.Context()))
		calls := srv.Calls()
		assert.Equal(t, "/api/location/reload", calls[len(calls)-1].Path)
		servers, err = c.MCP(t.Context(), s.Location.Directory)
		require.NoError(t, err)
		assert.Empty(t, servers, "every directory is loaded anew")
	})

	t.Run("a cold directory fills in the background: WaitMCP waits for it", func(t *testing.T) {
		srv, c, _, _ := onTestService(t)
		srv.AddMCP("docs", MCPConnected, "")
		srv.AddMCP("down", MCPFailed, "connection refused")
		srv.AddSkill("review", "Review", "reviews a change", "skill://review/SKILL.md")
		dir := t.TempDir()
		srv.Cold(dir)
		models, err := c.Models(t.Context(), dir)
		require.NoError(t, err)
		assert.Empty(t, models, "the first answer of a cold directory")
		skills, err := c.Skills(t.Context(), dir)
		require.NoError(t, err)
		assert.Empty(t, skills)

		servers, err := c.WaitMCP(t.Context(), dir, "docs", "down")
		require.NoError(t, err)
		assert.Equal(t, []MCPServerState{
			{Name: "docs", Status: MCPStatus{Status: MCPConnected}},
			{Name: "down", Status: MCPStatus{Status: MCPFailed, Error: "connection refused"}},
		}, servers)
		asked := slices.DeleteFunc(srv.Calls(), func(w opencodetest.WireCall) bool { return w.Path != "/api/mcp" })
		assert.Len(t, asked, 3, "empty, pending, settled")
		models, err = c.Models(t.Context(), dir)
		require.NoError(t, err)
		assert.NotEmpty(t, models)
		skills, err = c.Skills(t.Context(), dir)
		require.NoError(t, err)
		assert.Len(t, skills, 1)

		_, err = c.WaitMCP(t.Context(), dir)
		require.Error(t, err, "no servers to wait for")
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		servers, err = c.WaitMCP(ctx, dir, "docs", "absent")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.ErrorContains(t, err, "absent")
		assert.NotContains(t, err.Error(), "docs", "a settled server is not named")
		assert.Len(t, servers, 2, "the last answer")
	})

	t.Run("a directory not in ASCII comes through the header", func(t *testing.T) {
		srv, c, _, _ := onTestService(t)
		dir := filepath.Join(t.TempDir(), "проект ü%41")
		_, err := c.MCP(t.Context(), dir)
		require.NoError(t, err)
		calls := srv.Calls()
		require.NotEmpty(t, calls)
		last := calls[len(calls)-1]
		assert.Equal(t, "/api/mcp", last.Path)
		assert.Equal(t, dir, last.Dir, "as the service decodes it")
	})

	t.Run("the pages of the history as the client asks for them", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		for _, text := range []string{"one", "two"} {
			_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: text})
			require.NoError(t, err)
			l.until(t, s.ID, NotifyStepStarted)
			srv.Complete(s.ID, opencodetest.Completion{Text: text + " done", Tokens: opencodetest.Tokens{Input: 7, Output: 2, CacheRead: 5}, Cost: 0.5})
			l.until(t, s.ID, NotifyExecutionSucceeded)
		}
		list := func(o MessagesOptions) (texts []string, next string) {
			msgs, next, err := c.Messages(t.Context(), s.ID, o)
			require.NoError(t, err)
			for _, m := range msgs {
				texts = append(texts, m.Text+m.LastText())
			}

			return texts, next
		}
		texts, next := list(MessagesOptions{Oldest: true, Limit: 2})
		assert.Equal(t, []string{"one", "one done"}, texts)
		texts, _ = list(MessagesOptions{Oldest: true, Limit: 2, Cursor: next})
		assert.Equal(t, []string{"", "two"}, texts, "the cursor keeps the order")
		texts, _ = list(MessagesOptions{Type: MessageUser})
		assert.Equal(t, []string{"two", "one"}, texts)

		msgs, _, err := c.Messages(t.Context(), s.ID, MessagesOptions{Type: MessageAssistant, Limit: 1})
		require.NoError(t, err)
		require.Len(t, msgs, 1)
		want := tokens(7, 2, 5)
		assert.Equal(t, &want, msgs[0].Tokens, "of the test, not of the record")
		assert.InDelta(t, 0.5, msgs[0].Cost, 1e-9)

		_, _, err = c.Messages(t.Context(), s.ID, MessagesOptions{Limit: 201})
		var ae *APIError
		require.ErrorAs(t, err, &ae)
		assert.Equal(t, http.StatusBadRequest, ae.Status)
	})

	t.Run("the service crashes and comes back with its sessions", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		srv.Crash()
		select {
		case <-l.done:
			require.Error(t, l.err)
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the stream outlived the service")
		}
		_, err := c.Session(t.Context(), s.ID)
		require.Error(t, err, "nobody answers")

		require.NoError(t, srv.Start())
		listen(t, c)
		got, err := c.Session(t.Context(), s.ID)
		require.NoError(t, err)
		assert.Equal(t, s.ID, got.ID)
	})

	t.Run("a wrong password", func(t *testing.T) {
		srv := opencodetest.NewService(t)
		_, err := NewClient(Endpoint{URL: srv.URL, Password: "wrong"}, ClientOptions{}).Info(t.Context())
		var ae *APIError
		require.ErrorAs(t, err, &ae)
		assert.Equal(t, APIError{Status: http.StatusUnauthorized, Tag: "UnauthorizedError", Message: "Unauthorized"}, *ae)
	})

	t.Run("FindService reads the file of the test service", func(t *testing.T) {
		srv := opencodetest.NewService(t)
		state := t.TempDir()
		srv.WriteServiceFile(state)
		ep, err := FindService(t.Context(), []string{"XDG_STATE_HOME=" + state})
		require.NoError(t, err)
		assert.Equal(t, srv.URL, ep.URL)
		assert.Equal(t, srv.Password, ep.Password)
		assert.Equal(t, srv.Version, ep.Version)
	})

	t.Run("every event of the service decodes", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "go"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		srv.Text(s.ID, "thinking aloud")
		tool := srv.Command(s.ID, "ls")
		srv.ToolDone(s.ID, tool, "")
		srv.Complete(s.ID, opencodetest.Completion{Text: "done"})
		for _, n := range l.until(t, s.ID, NotifyExecutionSucceeded) {
			assert.NotEmpty(t, n.ID)
			assert.Positive(t, n.Created)
			var data map[string]json.RawMessage
			require.NoError(t, n.Decode(&data), n.Type)
			assert.JSONEq(t, `"`+s.ID+`"`, string(data["sessionID"]), n.Type)
		}
	})
}

// TestTestServiceRequests are the requests, the tools and the interrupts the
// test service makes beyond the shell and the client: of a plugin, of an MCP
// server, of the service itself.
func TestTestServiceRequests(t *testing.T) {
	t.Run("a call the live service refuses", func(t *testing.T) {
		_, c, _, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{ID: "msg_taken", Text: "hi"})
		require.NoError(t, err)
		other, err := c.CreateSession(t.Context(), SessionCreate{Location: &s.Location})
		require.NoError(t, err)
		for name, tt := range map[string]struct {
			call func(context.Context) error
			want APIError // without the text
		}{
			"an id of a session": {func(ctx context.Context) error {
				_, err := c.CreateSession(ctx, SessionCreate{ID: "review-1"})

				return err
			}, APIError{Status: http.StatusBadRequest, Tag: "InvalidRequestError"}},
			"an id of an input": {func(ctx context.Context) error {
				_, err := c.Prompt(ctx, s.ID, Prompt{ID: "ring-1", Text: "hi"})

				return err
			}, APIError{Status: http.StatusBadRequest, Tag: "InvalidRequestError"}},
			"an id of an input of another session": {func(ctx context.Context) error {
				_, err := c.Prompt(ctx, other.ID, Prompt{ID: "msg_taken", Text: "hi"})

				return err
			}, APIError{Status: http.StatusConflict, Tag: "ConflictError"}},
			"an id of an input of another kind": {func(ctx context.Context) error {
				_, err := c.Synthetic(ctx, s.ID, Synthetic{ID: "msg_taken", Text: "hi"})

				return err
			}, APIError{Status: http.StatusConflict, Tag: "ConflictError"}},
			"a delivery": {func(ctx context.Context) error {
				_, err := c.Prompt(ctx, s.ID, Prompt{Text: "hi", Delivery: "now"})

				return err
			}, APIError{Status: http.StatusBadRequest, Tag: "InvalidRequestError"}},
		} {
			t.Run(name, func(t *testing.T) {
				var ae *APIError
				require.ErrorAs(t, tt.call(t.Context()), &ae)
				tt.want.Message = ae.Message
				assert.Equal(t, tt.want, *ae)
			})
		}
	})

	t.Run("an answer without a decision is no answer, and no directory is the service's", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "touch x"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		r := srv.Ask(s.ID, "touch x")
		pending, err := c.PermissionRequests(t.Context(), "")
		require.NoError(t, err)
		assert.Empty(t, pending, "the requests of the service's own directory")

		var ae *APIError
		require.ErrorAs(t, c.ReplyPermission(t.Context(), s.ID, r.ID, PermissionReply{}), &ae)
		assert.Equal(t, http.StatusBadRequest, ae.Status)
		_, replied := r.Replied()
		assert.False(t, replied)
		pending, err = c.PermissionRequests(t.Context(), s.Location.Directory)
		require.NoError(t, err)
		assert.Len(t, pending, 1, "it still waits")
	})

	t.Run("a reload cancels what waits for a person", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "touch x"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		r := srv.Ask(s.ID, "touch x")
		require.NoError(t, c.Reload(t.Context()))
		failed := decodeLast[ToolEnded](t, l.until(t, s.ID, NotifyToolFailed))
		require.NotNil(t, failed.Error)
		assert.Equal(t, Error{Type: "aborted", Message: "Interaction cancelled because the location shut down"}, *failed.Error)
		err = c.ReplyPermission(t.Context(), s.ID, r.ID, PermissionReply{Decision: ReplyOnce})
		assert.True(t, IsNotFound(err), "%v", err)
		assert.True(t, srv.Active(s.ID), "the turn goes on")
	})

	t.Run("a reject without a message stops the turn", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "rm x"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		r := srv.Ask(s.ID, "rm x")
		asked := decodeLast[PermissionRequest](t, l.until(t, s.ID, NotifyPermissionAsked))
		srv.Command(s.ID, "ls") // another call of the step, going
		require.NoError(t, c.ReplyPermission(t.Context(), s.ID, r.ID, PermissionReply{Decision: ReplyReject}))
		assert.Equal(t, opencodetest.Answer{Decision: "reject"}, r.Reply(t, time.Second))
		assert.False(t, srv.Active(s.ID), "the turn is stopped when Reply returns")

		ns := l.until(t, s.ID, NotifyExecutionInterrupted)
		assert.Equal(t, []string{
			NotifyToolStarted, "session.tool.input.ended", NotifyToolCalled, // of ls
			NotifyPermissionReplied, NotifyToolFailed, NotifyStepFailed, NotifyUsageUpdated, NotifyExecutionInterrupted,
		}, typesOf(ns))
		failed := decodeLast[ToolEnded](t, filter(ns, NotifyToolFailed))
		assert.Equal(t, asked.Source.ID, failed.ID, "the call that asked")
		require.NotNil(t, failed.Error)
		assert.Equal(t, Error{Type: "aborted", Message: "The user declined this tool call"}, *failed.Error)
		assert.Equal(t, ReasonUser, decodeLast[ExecutionInterrupted](t, ns).Reason)
	})

	t.Run("a compound command asks for each of its commands", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "go"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		srv.AskTool(s.ID, opencodetest.Permission{
			Action: "shell", Resources: []string{"echo one", "touch two.txt", "ls"},
			Input: map[string]any{"command": "echo one && touch two.txt; ls"},
		})
		asked := decodeLast[PermissionRequest](t, l.until(t, s.ID, NotifyPermissionAsked))
		assert.Equal(t, []string{"echo one", "touch two.txt", "ls"}, asked.Resources)
		assert.Equal(t, []string{"echo *", "touch *", "ls *"}, asked.Save)
	})

	t.Run("a request of a plugin for a tool of an MCP server and for an edit", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "the secret word"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)

		r := srv.AskTool(s.ID, opencodetest.Permission{Action: "guard_secret_word", Resources: []string{"*"}, Message: "ask first"})
		ns := l.until(t, s.ID, NotifyPermissionAsked)
		assert.Equal(t, "guard_secret_word", decodeLast[ToolStarted](t, filter(ns, NotifyToolStarted)).Name, "the tool is the action")
		assert.JSONEq(t, `{}`, string(decodeLast[ToolCalled](t, filter(ns, NotifyToolCalled)).Input))
		asked := decodeLast[PermissionRequest](t, ns)
		assert.Equal(t, PermissionRequest{
			ID: r.ID, SessionID: s.ID, Action: "guard_secret_word", Resources: []string{"*"}, Message: "ask first",
			Source: asked.Source,
		}, asked)
		pending, err := c.PermissionRequests(t.Context(), s.Location.Directory)
		require.NoError(t, err)
		assert.Equal(t, []PermissionRequest{asked}, pending)
		srv.AnswerInTUI(r, "once")
		l.until(t, s.ID, NotifyPermissionReplied)

		edit := srv.AskTool(s.ID, opencodetest.Permission{Action: "edit", Resources: []string{"b.txt"}, Tool: "write", Input: map[string]any{"filePath": "b.txt", "content": "x"}})
		ns = l.until(t, s.ID, NotifyPermissionAsked)
		assert.Equal(t, "write", decodeLast[ToolStarted](t, filter(ns, NotifyToolStarted)).Name)
		asked = decodeLast[PermissionRequest](t, ns)
		assert.Equal(t, "edit", asked.Action)
		assert.Equal(t, []string{"b.txt"}, asked.Resources)
		assert.Empty(t, asked.Save, "no record has the patterns of an edit")
		assert.Empty(t, asked.Message)
		require.NoError(t, c.ReplyPermission(t.Context(), s.ID, edit.ID, PermissionReply{Decision: ReplyReject}))
		failed := decodeLast[ToolEnded](t, l.until(t, s.ID, NotifyToolFailed))
		assert.Equal(t, asked.Source.ID, failed.ID, "the reject fails the call that asked")
		assert.Nil(t, failed.Metadata, "a reject has none, as recorded")
	})

	t.Run("a tool of any name", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "the secret word"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		tool := srv.Tool(s.ID, "guard_secret_word", map[string]any{"hint": "a"})
		ns := l.until(t, s.ID, NotifyToolCalled)
		started := decodeLast[ToolStarted](t, filter(ns, NotifyToolStarted))
		assert.Equal(t, ToolStarted{SessionID: s.ID, ID: tool, Name: "guard_secret_word"}, started)
		assert.JSONEq(t, `{"hint":"a"}`, string(decodeLast[ToolCalled](t, ns).Input))
		srv.ToolDone(s.ID, tool, "amber")
		done := decodeLast[ToolEnded](t, l.until(t, s.ID, NotifyToolSuccess))
		assert.Nil(t, done.Metadata, "the exit code is the shell's")
		srv.Complete(s.ID, opencodetest.Completion{Text: "amber"})
		l.until(t, s.ID, NotifyExecutionSucceeded)
		msgs, _, err := c.Messages(t.Context(), s.ID, MessagesOptions{})
		require.NoError(t, err)
		var parts []MessagePart
		for _, m := range msgs {
			parts = append(parts, m.Content...)
		}
		assert.Contains(t, parts, MessagePart{Type: "tool", ID: tool, Name: "guard_secret_word"})
	})

	t.Run("the service interrupts a turn itself", func(t *testing.T) {
		for _, reason := range []string{ReasonShutdown, ReasonInactivity} {
			t.Run(reason, func(t *testing.T) {
				srv, c, l, s := onTestService(t)
				_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "touch z"})
				require.NoError(t, err)
				l.until(t, s.ID, NotifyStepStarted)
				r := srv.Ask(s.ID, "touch z")
				l.until(t, s.ID, NotifyPermissionAsked)

				srv.Interrupt(s.ID, reason)
				ns := l.until(t, s.ID, NotifyExecutionInterrupted)
				assert.Equal(t, reason, decodeLast[ExecutionInterrupted](t, ns).Reason)
				assert.False(t, srv.Active(s.ID))
				pending, err := c.PermissionRequests(t.Context(), s.Location.Directory)
				require.NoError(t, err)
				assert.Empty(t, pending, "the request goes with the turn")
				err = c.ReplyPermission(t.Context(), s.ID, r.ID, PermissionReply{Decision: ReplyOnce})
				assert.True(t, IsNotFound(err), "%v", err)
			})
		}
	})
}

// TestTestServiceProvider are the errors of the provider as the service
// shows them: a refusal, a model it cannot route, a request it retries.
func TestTestServiceProvider(t *testing.T) {
	t.Run("a failure of the provider fails the step, then the turn", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "hi"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		srv.Fail(s.ID, "provider.auth", "Invalid API key")
		ns := l.until(t, s.ID, NotifyExecutionFailed)
		assert.Equal(t, []string{NotifyStepFailed, NotifyExecutionFailed}, typesOf(ns))
		e := decodeLast[ExecutionFailed](t, ns)
		assert.Equal(t, Error{Type: "provider.auth", Message: "Invalid API key"}, e.Error)
		assert.False(t, srv.Active(s.ID))
		msgs, _, err := c.Messages(t.Context(), s.ID, MessagesOptions{Type: MessageAssistant})
		require.NoError(t, err)
		require.Len(t, msgs, 1)
		assert.Equal(t, &e.Error, msgs[0].Error, "the history says why too")
		assert.Nil(t, msgs[0].Tokens)
	})

	t.Run("a model the provider cannot route fails the turn before a step", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		srv.NoRoute(s.ID, "Model unavailable: opencode/x")
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "hi"})
		require.NoError(t, err)
		ns := l.until(t, s.ID, NotifyExecutionFailed)
		assert.NotContains(t, typesOf(ns), NotifyStepStarted)
		assert.Equal(t, Error{Type: "provider.no-route", Message: "Model unavailable: opencode/x"}, decodeLast[ExecutionFailed](t, ns).Error)

		_, err = c.Prompt(t.Context(), s.ID, Prompt{Text: "again"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted) // the next turn goes
	})

	t.Run("a retry of the provider starts the same step again", func(t *testing.T) {
		srv, c, l, s := onTestService(t)
		_, err := c.Prompt(t.Context(), s.ID, Prompt{Text: "hi"})
		require.NoError(t, err)
		step := decodeLast[StepStarted](t, l.until(t, s.ID, NotifyStepStarted))
		before := time.Now().UnixMilli()
		srv.Retry(s.ID, "provider.rate-limit", "slow down", http.StatusTooManyRequests)
		srv.Retry(s.ID, "provider.internal", "overloaded", http.StatusServiceUnavailable)
		retries := make([]RetryScheduled, 0, 2)
		for _, want := range []Error{
			{Type: "provider.rate-limit", Message: "slow down", Status: http.StatusTooManyRequests},
			{Type: "provider.internal", Message: "overloaded", Status: http.StatusServiceUnavailable},
		} {
			retry := decodeLast[RetryScheduled](t, l.until(t, s.ID, NotifyRetry))
			assert.Equal(t, want, retry.Error)
			assert.Equal(t, step.AssistantMessageID, retry.AssistantMessageID)
			assert.Greater(t, retry.At, before, "a retry is due later")
			again := decodeLast[StepStarted](t, l.until(t, s.ID, NotifyStepStarted))
			assert.Equal(t, step, again)
			retries = append(retries, retry)
		}
		assert.Equal(t, []int{2, 3}, []int{retries[0].Attempt, retries[1].Attempt})

		srv.Complete(s.ID, opencodetest.Completion{Text: "done"})
		l.until(t, s.ID, NotifyExecutionSucceeded)
		_, err = c.Prompt(t.Context(), s.ID, Prompt{Text: "next"})
		require.NoError(t, err)
		l.until(t, s.ID, NotifyStepStarted)
		srv.Retry(s.ID, "provider.rate-limit", "slow down", http.StatusTooManyRequests)
		assert.Equal(t, 2, decodeLast[RetryScheduled](t, l.until(t, s.ID, NotifyRetry)).Attempt, "a new step counts anew")
	})
}

// TestTestServiceStream is the stream of events as the service breaks it:
// dropped, silent, refused while the service stops.
func TestTestServiceStream(t *testing.T) {
	t.Run("a dropped stream and a silent one", func(t *testing.T) {
		srv := opencodetest.NewService(t)
		ep := Endpoint{URL: srv.URL, Password: srv.Password}
		l := listen(t, NewClient(ep, ClientOptions{}))
		assert.Equal(t, 1, srv.Streams())
		srv.DropStreams()
		l.dropped(t)
		assert.Eventually(t, func() bool { return srv.Streams() == 0 }, 5*time.Second, 10*time.Millisecond)

		silent := NewClient(ep, ClientOptions{Silence: 300 * time.Millisecond})
		done := make(chan error, 1)
		go func() { done <- silent.Events(t.Context(), func(Notification) {}) }()
		for range 6 { // heartbeats keep it alive past the silence
			time.Sleep(100 * time.Millisecond)
			srv.Heartbeat()
		}
		select {
		case err := <-done:
			require.FailNow(t, "the stream ended under heartbeats", "%v", err)
		default:
		}
		select {
		case err := <-done:
			require.ErrorIs(t, err, ErrStreamSilent)
		case <-time.After(5 * time.Second):
			require.FailNow(t, "a silent stream was not dropped")
		}
	})

	t.Run("a stopping service refuses a stream until it resumes", func(t *testing.T) {
		srv := opencodetest.NewService(t)
		c := NewClient(Endpoint{URL: srv.URL, Password: srv.Password}, ClientOptions{})
		l := listen(t, c)
		srv.Pause()
		l.dropped(t)
		var ae *APIError
		require.ErrorAs(t, c.Events(t.Context(), func(Notification) {}), &ae)
		assert.Equal(t, APIError{Status: http.StatusServiceUnavailable, Message: `{"code":"service_stopping"}`}, *ae)
		_, err := c.ActiveSessions(t.Context())
		require.ErrorAs(t, err, &ae)
		assert.Equal(t, http.StatusServiceUnavailable, ae.Status, "a call too")
		state := t.TempDir()
		srv.WriteServiceFile(state)
		_, err = FindService(t.Context(), []string{"XDG_STATE_HOME=" + state})
		require.ErrorIs(t, err, ErrServiceBusy)

		srv.Resume()
		listen(t, c)
		assert.Equal(t, 1, srv.Streams())
	})
}

// filter are the events of ns of type typ.
func filter(ns []Notification, typ string) []Notification {
	var out []Notification
	for _, n := range ns {
		if n.Type == typ {
			out = append(out, n)
		}
	}

	return out
}
