package livetest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// LLMModel is the one model of the test LLM server.
const LLMModel = "fake-1"

// LLM is an OpenAI-compatible server for a live test, of chat completions and
// of the Responses API: it streams a word made for this test, whatever is
// asked, or a tool call the test queued. A harness that says the word has
// reached a provider only the test described, with the key.
type LLM struct {
	URL   string // the base URL: <URL>/chat/completions, <URL>/responses
	Token string // the bearer token the server wants
	Word  string // what the model answers

	calls        atomic.Int32
	unauthorized atomic.Int32

	mu       sync.Mutex
	usage    Usage
	queue    []ToolCall
	failures []Failure
	results  []string
	offered  []string
	asked    string
}

// Failure is an answer of the provider with an error: the HTTP status and
// the message of its body.
type Failure struct {
	Status  int
	Message string
}

// errorBody is the body of a Failure, as an OpenAI-compatible provider
// writes it.
type errorBody struct {
	Error struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error"`
}

// ToolCall is a call of a tool the model makes: the tool's name as the
// harness offers it, and the arguments.
type ToolCall struct {
	Name string
	Args map[string]any
}

// Usage is the tokens an answer reports: input with the cache, the cached
// part of it, output.
type Usage struct {
	Input, Cached, Output int
}

// NewLLM starts the server for the test. Its answers report 11 tokens in,
// none of them cached, and 2 out, until SetUsage.
func NewLLM(t testing.TB) *LLM {
	t.Helper()
	m := &LLM{Token: random(), Word: "quince-" + random()[:8], usage: Usage{Input: 11, Output: 2}}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	m.URL = srv.URL + "/v1"

	return m
}

// Calls is how many answers were asked for with the token.
func (m *LLM) Calls() int { return int(m.calls.Load()) }

// SetUsage is the usage of the answers from now on: the context a harness
// counts.
func (m *LLM) SetUsage(u Usage) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.usage = u
}

// currentUsage is the usage of an answer now.
func (m *LLM) currentUsage() Usage {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.usage
}

// Unauthorized is how many requests came without the token.
func (m *LLM) Unauthorized() int { return int(m.unauthorized.Load()) }

// Call queues tool calls for chat completions. A completion that offers tools
// takes the next call instead of the word, the one after the result of a
// call too, so calls queued together go one after another in a turn; with
// none queued it gets the word. The result a completion ends with is kept
// for Results. Asks of a harness for itself, a title, offer no tools. The
// queue is of the LLM, not of a session: a subagent and its parent take
// from it in the order their completions come.
func (m *LLM) Call(calls ...ToolCall) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.queue = append(m.queue, calls...)
}

// Fail queues failures for chat completions that offer tools: each such
// completion takes the next one before a call or the word, and is answered
// with its status and an error body; a 429 says Retry-After: 1.
func (m *LLM) Fail(failures ...Failure) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failures = append(m.failures, failures...)
}

// Offered are the names of the tools the last chat completion that offered
// tools offered, in its order.
func (m *LLM) Offered() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.offered)
}

// Results are the results of tools the model was given, as the harness put
// them, in the order they came.
func (m *LLM) Results() []string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return slices.Clone(m.results)
}

// Asked is the body of the last request of the Responses API: all the harness
// told the model, its instructions included.
func (m *LLM) Asked() string {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.asked
}

// chatRequest is what a chat completion asks that the server looks at.
type chatRequest struct {
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
}

// chatToolCall is a tool call in the delta of a chunk, whole in one.
type chatToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// next is what to answer req with: a failure, a tool call, or the word when
// neither; it keeps the result req ends with and the tools it offers.
func (m *LLM) next(req chatRequest) (*Failure, *ToolCall) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(req.Tools) == 0 {
		return nil, nil
	}
	m.offered = m.offered[:0]
	for _, t := range req.Tools {
		m.offered = append(m.offered, t.Function.Name)
	}
	if len(m.failures) > 0 {
		f := m.failures[0]
		m.failures = m.failures[1:]

		return &f, nil
	}
	if n := len(req.Messages); n > 0 && req.Messages[n-1].Role == "tool" {
		m.results = append(m.results, contentText(req.Messages[n-1].Content))
	}
	if len(m.queue) == 0 {
		return nil, nil
	}
	c := m.queue[0]
	m.queue = m.queue[1:]

	return nil, &c
}

// contentText is the text of a message's content: a string, or the texts of
// its parts.
func contentText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var parts []struct {
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &parts) // content of another form has no text
	texts := make([]string, 0, len(parts))
	for _, p := range parts {
		texts = append(texts, p.Text)
	}

	return strings.Join(texts, "\n")
}

// ServeHTTP streams one answer to every chat completion and every request of
// the Responses API: the word or a queued tool call, the end of the step and
// the usage, as an OpenAI-compatible provider sends them.
func (m *LLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+m.Token {
		m.unauthorized.Add(1)
		http.Error(w, "unauthorized", http.StatusUnauthorized)

		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" && r.URL.Path != "/v1/responses" {
		http.NotFound(w, r)

		return
	}
	m.calls.Add(1)

	if r.URL.Path == "/v1/responses" {
		body, _ := io.ReadAll(r.Body) // a request cut short is asked again
		m.mu.Lock()
		m.asked = string(body)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		m.respond(w)

		return
	}
	var req chatRequest
	_ = json.NewDecoder(r.Body).Decode(&req) // a request it cannot read gets the word
	fail, c := m.next(req)
	if fail != nil {
		if fail.Status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "1")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(fail.Status)
		var e errorBody
		e.Error.Message, e.Error.Type = fail.Message, "server_error"
		body, _ := json.Marshal(e) // plain values
		_, _ = w.Write(body)

		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	// send writes one chunk: a choice, or the usage after the last one.
	send := func(choice, usage map[string]any) {
		chunk := map[string]any{"id": "chatcmpl-1", "object": "chat.completion.chunk", "model": LLMModel, "choices": []any{}}
		if choice != nil {
			chunk["choices"] = []any{choice}
		}
		if usage != nil {
			chunk["usage"] = usage
		}
		b, _ := json.Marshal(chunk) // maps of plain values always encode
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
	}
	delta, finish := map[string]any{"role": "assistant"}, "stop"
	if c != nil {
		args, _ := json.Marshal(c.Args) // the arguments a test wrote always encode
		call := chatToolCall{ID: "call_" + random()[:8], Type: "function"}
		call.Function.Name, call.Function.Arguments = c.Name, string(args)
		delta["tool_calls"], finish = []chatToolCall{call}, "tool_calls"
	} else {
		delta["content"] = m.Word
	}
	send(map[string]any{"index": 0, "delta": delta}, nil)
	send(map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}, nil)
	u := m.currentUsage()
	send(nil, map[string]any{"prompt_tokens": u.Input, "completion_tokens": u.Output, "total_tokens": u.Input + u.Output,
		"prompt_tokens_details": map[string]any{"cached_tokens": u.Cached}})
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}

// respond streams an answer of the Responses API: the message with the word,
// its text and the response with the usage, each event named.
func (m *LLM) respond(w http.ResponseWriter) {
	u := m.currentUsage()
	word, _ := json.Marshal(m.Word) // a string always encodes
	msg := `{"type":"message","id":"msg_1","role":"assistant","status":"completed",` +
		`"content":[{"type":"output_text","text":` + string(word) + `,"annotations":[]}]}`
	for _, e := range [][2]string{
		{"response.created", `{"type":"response.created","response":{"id":"resp_1"}}`},
		{"response.output_item.added", `{"type":"response.output_item.added","output_index":0,` +
			`"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}`},
		{"response.output_text.delta", `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,` +
			`"content_index":0,"delta":` + string(word) + `}`},
		{"response.output_item.done", `{"type":"response.output_item.done","output_index":0,"item":` + msg + `}`},
		{"response.completed", fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_1","status":"completed",`+
			`"output":[%s],"usage":{"input_tokens":%d,"input_tokens_details":{"cached_tokens":%d},`+
			`"output_tokens":%d,"output_tokens_details":{"reasoning_tokens":0},"total_tokens":%d}}}`,
			msg, u.Input, u.Cached, u.Output, u.Input+u.Output)},
	} {
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", e[0], e[1])
	}
}
