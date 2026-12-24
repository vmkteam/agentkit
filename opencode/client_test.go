package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testPassword = "secret"

// got is a call the test service received.
type got struct {
	Method, Path, Query, Dir, Body string
	Auth                           bool
}

// service is an HTTP server that answers every call with answer, after it
// writes down the call.
func service(t *testing.T, status int, answer string) (*Client, *got) {
	t.Helper()
	var mu sync.Mutex
	g := &got{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		user, pass, ok := r.BasicAuth()
		mu.Lock()
		*g = got{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Dir: r.Header.Get(directoryHeader),
			Body: string(body), Auth: ok && user == basicUser && pass == testPassword}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)

	return NewClient(Endpoint{URL: srv.URL + "/", Password: testPassword}, ClientOptions{}), g
}

func TestClientCalls(t *testing.T) {
	session := `{"id":"ses_1","title":"t","cost":0.5,"tokens":{"input":1,"output":2,"reasoning":0,"cache":{"read":3,"write":0}},` +
		`"location":{"directory":"/p"},"model":{"id":"m","providerID":"p"}}`
	item := `{"id":"msg_1","sessionID":"ses_1","type":"user","payload":{"text":"hi"},"delivery":"queue"}`
	tests := []struct {
		name   string
		answer string
		call   func(context.Context, *Client) (any, error)
		want   got
		result any
	}{
		{"info, without the envelope", `{"version":"2.5.1","pid":7,"hostname":"box"}`,
			func(ctx context.Context, c *Client) (any, error) { return c.Info(ctx) },
			got{Method: "GET", Path: "/api/info"}, ServerInfo{Version: "2.5.1", PID: 7}},
		{"create a session", `{"data":` + session + `}`,
			func(ctx context.Context, c *Client) (any, error) {
				return c.CreateSession(ctx, SessionCreate{ID: "ses_1", Location: &Location{Directory: "/p"},
					Permissions: []Rule{{Action: "question", Effect: Deny}}})
			},
			got{Method: "POST", Path: "/api/session", Body: `{"id":"ses_1","location":{"directory":"/p"},"permissions":[{"action":"question","resource":"*","effect":"deny"}]}`},
			Session{ID: "ses_1", Title: "t", Cost: 0.5, Tokens: tokens(1, 2, 3), Location: Location{Directory: "/p"}, Model: &ModelRef{ID: "m", ProviderID: "p"}}},
		{"a session, its id escaped", `{"data":` + session + `}`,
			func(ctx context.Context, c *Client) (any, error) {
				s, err := c.Session(ctx, "ses/1")

				return s.ID, err
			},
			got{Method: "GET", Path: "/api/session/ses%2F1"}, "ses_1"},
		{"update a session", `{"data":` + session + `}`,
			func(ctx context.Context, c *Client) (any, error) {
				archived := true

				return nil, c.UpdateSession(ctx, "ses_1", SessionUpdate{Archived: &archived})
			},
			got{Method: "PATCH", Path: "/api/session/ses_1", Body: `{"archived":true}`}, nil},
		{"delete a session", ``,
			func(ctx context.Context, c *Client) (any, error) { return nil, c.DeleteSession(ctx, "ses_1") },
			got{Method: "DELETE", Path: "/api/session/ses_1"}, nil},
		{"the active sessions, sorted", `{"data":{"ses_b":{"type":"running"},"ses_a":{"type":"running"}}}`,
			func(ctx context.Context, c *Client) (any, error) { return c.ActiveSessions(ctx) },
			got{Method: "GET", Path: "/api/session/active"}, []string{"ses_a", "ses_b"}},
		{"a prompt", `{"data":` + item + `}`,
			func(ctx context.Context, c *Client) (any, error) {
				return c.Prompt(ctx, "ses_1", Prompt{Text: "hi", Delivery: DeliveryQueue})
			},
			got{Method: "POST", Path: "/api/session/ses_1/prompt", Body: `{"text":"hi","delivery":"queue"}`},
			InboxItem{ID: "msg_1", SessionID: "ses_1", InboxEntry: InboxEntry{Type: InputUser, Payload: InboxPayload{Text: "hi"}, Delivery: DeliveryQueue}}},
		{"a synthetic input", `{"data":` + item + `}`,
			func(ctx context.Context, c *Client) (any, error) {
				i, err := c.Synthetic(ctx, "ses_1", Synthetic{Text: "ring", Description: "a ring", Metadata: map[string]any{"origin": "x"}})

				return i.ID, err
			},
			got{Method: "POST", Path: "/api/session/ses_1/synthetic", Body: `{"text":"ring","description":"a ring","metadata":{"origin":"x"}}`}, "msg_1"},
		{"an interrupt: its answer is not in {data}", `{"interrupted":true}`,
			func(ctx context.Context, c *Client) (any, error) { return c.Interrupt(ctx, "ses_1") },
			got{Method: "POST", Path: "/api/session/ses_1/interrupt"}, true},
		{"the instructions", ``,
			func(ctx context.Context, c *Client) (any, error) {
				return nil, c.PutInstruction(ctx, "ses_1", "a key", "v")
			},
			got{Method: "PUT", Path: "/api/experimental/session/ses_1/instructions/entries/a%20key", Body: `{"value":"v"}`}, nil},
		{"the requests of a directory", `{"location":{"directory":"/p"},"data":[{"id":"per_1","sessionID":"ses_1","action":"shell",` +
			`"resources":["ls"],"save":["ls *"],"source":{"type":"tool","messageID":"msg_1","id":"call_1"},"message":"may I?"}]}`,
			func(ctx context.Context, c *Client) (any, error) { return c.PermissionRequests(ctx, "/p") },
			got{Method: "GET", Path: "/api/permission/request", Dir: "/p"},
			[]PermissionRequest{{ID: "per_1", SessionID: "ses_1", Action: "shell", Resources: []string{"ls"}, Save: []string{"ls *"},
				Message: "may I?", Source: PermissionSource{Type: "tool", MessageID: "msg_1", ID: "call_1"}}}},
		{"a reply", ``,
			func(ctx context.Context, c *Client) (any, error) {
				return nil, c.ReplyPermission(ctx, "ses_1", "per_1", PermissionReply{Decision: ReplyReject, Message: "no"})
			},
			got{Method: "POST", Path: "/api/session/ses_1/permission/per_1/reply", Body: `{"decision":"reject","message":"no"}`}, nil},
		{"the models, without the settings", `{"data":[{"id":"m","providerID":"p","name":"M","settings":{"apiKey":"k"},"limit":{"context":200000,"output":32000}}]}`,
			func(ctx context.Context, c *Client) (any, error) {
				m, err := c.Models(ctx, "/p")

				return fmt.Sprintf("%+v", m), err
			},
			got{Method: "GET", Path: "/api/model", Dir: "/p"}, "[{ID:m ProviderID:p Name:M Limit:{Context:200000 Output:32000}}]"},
		{"a directory not in ASCII, escaped: the service decodes the header", `{"data":[]}`,
			func(ctx context.Context, c *Client) (any, error) { return c.MCP(ctx, "/p/проект 1") },
			got{Method: "GET", Path: "/api/mcp", Dir: "/p/%D0%BF%D1%80%D0%BE%D0%B5%D0%BA%D1%82%201"}, []MCPServerState{}},
		{"the MCP servers", `{"data":[{"name":"docs","status":{"status":"failed","error":"refused"}}]}`,
			func(ctx context.Context, c *Client) (any, error) { return c.MCP(ctx, "/p") },
			got{Method: "GET", Path: "/api/mcp", Dir: "/p"}, []MCPServerState{{Name: "docs", Status: MCPStatus{Status: MCPFailed, Error: "refused"}}}},
		{"the skills, without their content", `{"location":{"directory":"/p"},"data":[{"id":"review","name":"Review","description":"d",` +
			`"path":"/p/.opencode/skills/review/SKILL.md","content":"body"}]}`,
			func(ctx context.Context, c *Client) (any, error) { return c.Skills(ctx, "/p") },
			got{Method: "GET", Path: "/api/skill", Dir: "/p"},
			[]Skill{{ID: "review", Name: "Review", Description: "d", Path: "/p/.opencode/skills/review/SKILL.md"}}},
		{"a reload", ``,
			func(ctx context.Context, c *Client) (any, error) { return nil, c.Reload(ctx) },
			got{Method: "POST", Path: "/api/location/reload"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, g := service(t, http.StatusOK, tt.answer)
			result, err := tt.call(t.Context(), c)
			require.NoError(t, err)
			assert.Equal(t, tt.result, result)
			tt.want.Auth = true
			assert.Equal(t, tt.want, *g)
		})
	}
}

func tokens(input, output, cacheRead int) Tokens {
	t := Tokens{Input: input, Output: output}
	t.Cache.Read = cacheRead

	return t
}

func TestClientMessages(t *testing.T) {
	page := `{"data":[{"id":"msg_1","type":"user","text":"hi"}],"cursor":{"next":null}}`
	tests := []struct {
		name        string
		options     MessagesOptions
		answer      string
		query, next string
	}{
		{"the newest page", MessagesOptions{}, `{"data":[{"id":"msg_2","type":"idle","outcome":"succeeded"}],"cursor":{"previous":null,"next":"c2"}}`, "", "c2"},
		{"the page of a cursor, the last", MessagesOptions{Cursor: "c2"}, page, "cursor=c2", ""},
		{"the oldest, a few of one type", MessagesOptions{Oldest: true, Limit: 5, Type: MessageUser}, page, "limit=5&order=asc&type=user", ""},
		{"a cursor keeps the order of its page: both the service refuses", MessagesOptions{Cursor: "c2", Oldest: true, Limit: 5, Type: MessageUser}, page,
			"cursor=c2&limit=5&type=user", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, g := service(t, http.StatusOK, tt.answer)
			messages, next, err := c.Messages(t.Context(), "ses_1", tt.options)
			require.NoError(t, err)
			assert.Len(t, messages, 1)
			assert.Equal(t, tt.next, next)
			assert.Equal(t, tt.query, g.Query)
		})
	}

	t.Run("an answer without a page is not the end of the history", func(t *testing.T) {
		c, _ := service(t, http.StatusOK, `{}`)
		_, _, err := c.Messages(t.Context(), "ses_1", MessagesOptions{})
		require.Error(t, err)
	})
}

func TestClientErrors(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		answer   string
		want     APIError
		notFound bool
	}{
		{"a tagged error", http.StatusNotFound, `{"_tag":"PermissionNotFoundError","requestID":"per_1","message":"Permission request not found: per_1"}`,
			APIError{Status: 404, Tag: "PermissionNotFoundError", Message: "Permission request not found: per_1"}, true},
		{"a text, cut", http.StatusBadGateway, strings.Repeat("ы", 300), APIError{Status: 502, Message: strings.Repeat("ы", 200)}, false},
		{"unauthorized", http.StatusUnauthorized, `{"_tag":"UnauthorizedError","message":"Unauthorized"}`,
			APIError{Status: 401, Tag: "UnauthorizedError", Message: "Unauthorized"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := service(t, tt.status, tt.answer)
			err := c.ReplyPermission(t.Context(), "ses_1", "per_1", PermissionReply{Decision: ReplyOnce})
			var e *APIError
			require.ErrorAs(t, err, &e)
			assert.Equal(t, tt.want, *e)
			assert.Equal(t, tt.notFound, IsNotFound(err))
		})
	}

	t.Run("an answer that is not JSON", func(t *testing.T) {
		c, _ := service(t, http.StatusOK, `<html>`)
		_, err := c.Session(t.Context(), "ses_1")
		require.Error(t, err)
		assert.False(t, IsNotFound(err))
	})

	t.Run("an answer without data", func(t *testing.T) {
		for _, answer := range []string{`{}`, `{"data":null}`, `{"error":"later"}`} {
			c, _ := service(t, http.StatusOK, answer)
			s, err := c.CreateSession(t.Context(), SessionCreate{})
			require.Error(t, err, answer)
			assert.Empty(t, s)
		}
	})

	t.Run("an answer too large", func(t *testing.T) {
		c, _ := service(t, http.StatusOK, `{"data":"`+strings.Repeat("x", maxBody)+`"}`)
		_, err := c.Session(t.Context(), "ses_1")
		require.ErrorIs(t, err, ErrTooLarge)
	})

	t.Run("a call that hangs ends at its timeout", func(t *testing.T) {
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
		t.Cleanup(srv.Close)
		t.Cleanup(func() { close(release) })
		c := NewClient(Endpoint{URL: srv.URL}, ClientOptions{CallTimeout: 50 * time.Millisecond})
		_, err := c.Info(t.Context())
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})
}

// stream is a test service whose stream of events is what write writes;
// gone is closed when the client goes.
func stream(t *testing.T, write func(w io.Writer, flush func(), gone <-chan struct{})) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/event" || r.Header.Get("Accept") != "text/event-stream" {
			w.WriteHeader(http.StatusNotFound)

			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fl, _ := w.(http.Flusher)
		write(w, fl.Flush, r.Context().Done())
	}))
	t.Cleanup(srv.Close)

	return NewClient(Endpoint{URL: srv.URL, Password: testPassword}, ClientOptions{Silence: 300 * time.Millisecond})
}

func TestClientEvents(t *testing.T) {
	t.Run("in order: a heartbeat, an event of two lines, one not JSON; the end of the stream", func(t *testing.T) {
		c := stream(t, func(w io.Writer, flush func(), gone <-chan struct{}) {
			_, _ = io.WriteString(w, `data: {"id":"evt_0","type":"server.connected","data":{"stream":"s"}}`+"\n\n")
			_, _ = io.WriteString(w, ": heartbeat\n\n")
			_, _ = io.WriteString(w, "data: {\"id\":\"evt_1\",\"type\":\"session.idle\",\ndata: \"data\":{\"sessionID\":\"ses_1\"}}\r\n\r\n")
			_, _ = io.WriteString(w, "data: not json\n\n")
			_, _ = io.WriteString(w, `data: {"id":"evt_2","type":"session.execution.succeeded","data":{"sessionID":"ses_1"}}`+"\n\n")
			flush()
		})
		var types []string
		err := c.Events(t.Context(), func(n Notification) { types = append(types, n.Type) })
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		assert.Equal(t, []string{NotifyServerConnected, NotifyIdle, NotifyExecutionSucceeded}, types)
	})

	t.Run("silence ends it, heartbeats do not", func(t *testing.T) {
		c := stream(t, func(w io.Writer, flush func(), gone <-chan struct{}) {
			for range 3 {
				_, _ = io.WriteString(w, ": heartbeat\n\n")
				flush()
				time.Sleep(200 * time.Millisecond)
			}
			<-gone
		})
		start := time.Now()
		err := c.Events(t.Context(), func(Notification) {})
		require.ErrorIs(t, err, ErrStreamSilent)
		assert.GreaterOrEqual(t, time.Since(start), 700*time.Millisecond, "the heartbeats kept it")
	})

	t.Run("silence before the headers ends it too", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
		t.Cleanup(srv.Close)
		c := NewClient(Endpoint{URL: srv.URL}, ClientOptions{Silence: 100 * time.Millisecond})
		err := c.Events(t.Context(), func(Notification) {})
		require.ErrorIs(t, err, ErrStreamSilent)
	})

	t.Run("the time of fn is not silence", func(t *testing.T) {
		back := make(chan struct{})
		c := stream(t, func(w io.Writer, flush func(), gone <-chan struct{}) {
			_, _ = io.WriteString(w, `data: {"type":"server.connected","data":{}}`+"\n\n")
			flush()
			<-back
			_, _ = io.WriteString(w, `data: {"type":"session.idle","data":{"sessionID":"ses_1"}}`+"\n\n")
			flush()
		})
		var types []string
		err := c.Events(t.Context(), func(n Notification) {
			types = append(types, n.Type)
			if n.Type == NotifyServerConnected {
				time.Sleep(600 * time.Millisecond) // twice the silence of the client
				close(back)
			}
		})
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		assert.Equal(t, []string{NotifyServerConnected, NotifyIdle}, types)
	})

	t.Run("a cancel ends it", func(t *testing.T) {
		c := stream(t, func(w io.Writer, flush func(), gone <-chan struct{}) {
			_, _ = io.WriteString(w, `data: {"type":"server.connected","data":{}}`+"\n\n")
			flush()
			<-gone
		})
		ctx, cancel := context.WithCancel(t.Context())
		err := c.Events(ctx, func(Notification) { cancel() })
		require.ErrorIs(t, err, context.Canceled)
	})

	t.Run("no event after a cancel, of those in the buffer neither", func(t *testing.T) {
		c := stream(t, func(w io.Writer, flush func(), gone <-chan struct{}) {
			_, _ = io.WriteString(w, strings.Repeat(`data: {"type":"session.idle","data":{}}`+"\n\n", 500))
			flush()
			<-gone
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var n int
		err := c.Events(ctx, func(Notification) {
			n++
			cancel()
		})
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 1, n)
	})

	t.Run("an event too large, of many lines too", func(t *testing.T) {
		c := stream(t, func(w io.Writer, flush func(), gone <-chan struct{}) {
			_, _ = io.WriteString(w, `data: {"type":"session.text.ended","data":{"text":"`+strings.Repeat("x", maxEvent)+`"}}`+"\n\n")
			flush()
		})
		err := c.Events(t.Context(), func(Notification) {})
		require.ErrorIs(t, err, ErrTooLarge)

		c = stream(t, func(w io.Writer, flush func(), gone <-chan struct{}) {
			line := "data: " + strings.Repeat("x", 1<<20) + "\n"
			for range 64 {
				_, _ = io.WriteString(w, line) // the client goes away in the middle
				flush()
			}
		})
		err = c.Events(t.Context(), func(Notification) {})
		require.ErrorIs(t, err, ErrTooLarge)
	})

	t.Run("a refusal of the service", func(t *testing.T) {
		c, _ := service(t, http.StatusUnauthorized, `{"_tag":"UnauthorizedError","message":"Unauthorized"}`)
		err := c.Events(t.Context(), func(Notification) {})
		var e *APIError
		require.ErrorAs(t, err, &e)
		assert.Equal(t, http.StatusUnauthorized, e.Status)
	})

	t.Run("the data of an event", func(t *testing.T) {
		c := stream(t, func(w io.Writer, flush func(), gone <-chan struct{}) {
			_, _ = io.WriteString(w, `data: {"type":"permission.asked","data":{"id":"per_1","sessionID":"ses_1","action":"shell","resources":["ls"]}}`+"\n\n")
			flush()
		})
		var asked PermissionRequest
		err := c.Events(t.Context(), func(n Notification) { require.NoError(t, n.Decode(&asked)) })
		require.ErrorIs(t, err, io.ErrUnexpectedEOF)
		assert.Equal(t, PermissionRequest{ID: "per_1", SessionID: "ses_1", Action: "shell", Resources: []string{"ls"}}, asked)
	})
}

func TestPasswordNotPrinted(t *testing.T) {
	ep := Endpoint{URL: "http://127.0.0.1:49374", Password: testPassword, PID: 42, Version: "2.5.1"}
	c := NewClient(ep, ClientOptions{})
	var log bytes.Buffer
	slog.New(slog.NewJSONHandler(&log, nil)).Info("found", "endpoint", ep, "of", &ep)
	slog.New(slog.NewTextHandler(&log, nil)).Info("found", "endpoint", ep, "client", c)

	for name, out := range map[string]string{
		"the endpoint": fmt.Sprintf("%v %+v %#v %s", ep, ep, ep, &ep),
		"the client":   fmt.Sprintf("%v %+v %#v", c, c, c),
		"of a struct":  fmt.Sprintf("%+v", struct{ C Client }{*c}),
		"a log":        log.String(),
	} {
		assert.NotContains(t, out, testPassword, name)
	}
	assert.Contains(t, log.String(), ep.URL)
}

func TestEndpointJSON(t *testing.T) {
	var ep Endpoint
	require.NoError(t, json.Unmarshal([]byte(`{"id":"x","version":"2.5.1","url":"http://127.0.0.1:49374","pid":42,"password":"p"}`), &ep))
	assert.Equal(t, Endpoint{URL: "http://127.0.0.1:49374", Password: "p", PID: 42, Version: "2.5.1"}, ep)
}
