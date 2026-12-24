package codex

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// read runs output through a Stream, line by line as Run does.
func read(t *testing.T, stdout string) (*Stream, []Event) {
	t.Helper()
	var events []Event
	s := &Stream{Dir: "/w", OnEvent: func(e Event) { events = append(events, e) }}
	for line := range bytes.Lines([]byte(stdout)) {
		s.Line(bytes.TrimSuffix(line, []byte("\n")))
	}

	return s, events
}

func TestCommandDetail(t *testing.T) {
	tests := []struct{ in, want string }{
		{`/bin/zsh -lc 'cat note.txt'`, "cat note.txt"},
		{`/bin/bash -lc "ls -la"`, "ls -la"},
		{`bash -c 'go test ./...'`, "go test ./..."},
		{`sh -c 'echo a'`, "echo a"},
		{"git status", "git status"},
		{"/bin/zsh -lc 'python3 - <<EOF\nprint(1)\nEOF'", "python3 - <<EOF"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.want, commandDetail(tt.in))
		})
	}
	assert.Len(t, []rune(commandDetail("echo "+strings.Repeat("я", 300))), 120)
}

func TestTurnError(t *testing.T) {
	tests := []struct {
		name, message, kind string
		status              int
	}{
		{"a plain text", "stream disconnected before completion", "", 0},
		{"the API body after a prefix",
			`unexpected status 400 Bad Request: {"error":{"message":"The model does not exist","type":"invalid_request_error","code":"model_not_found"}}`,
			"model_not_found", 0},
		{"the body as is, with a status", `{"type":"error","status":401,"error":{"type":"invalid_request_error","message":"bad key"}}`,
			"invalid_request_error", 401},
		{"an envelope only", `{"type":"error","message":"x"}`, "", 0},
		{"broken JSON", `boom {"error":`, "", 0},
		{"fields of other types", `{"code":400,"status":"RESOURCE_EXHAUSTED","error":{"type":"rate_limit_error"}} and text after`,
			"rate_limit_error", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := turnError(tt.message)
			assert.Equal(t, tt.kind, e.Kind)
			assert.Equal(t, tt.status, e.Status)
			assert.Equal(t, strings.TrimSpace(tt.message), e.Message)
		})
	}
}

func TestStream(t *testing.T) {
	t.Run("the last message is the text, not all of them joined", func(t *testing.T) {
		s, events := read(t, `{"type":"thread.started","thread_id":"t1"}
{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"I will list the files."}}
{"type":"item.started","item":{"id":"item_1","type":"command_execution","command":"/bin/zsh -lc ls","status":"in_progress"}}
{"type":"item.completed","item":{"id":"item_1","type":"command_execution","command":"/bin/zsh -lc ls","exit_code":0}}
{"type":"item.completed","item":{"id":"item_2","type":"agent_message","text":"Two files."}}
{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":60,"output_tokens":20,"reasoning_output_tokens":8}}`)
		assert.Equal(t, "t1", s.Session)
		assert.Equal(t, "Two files.", s.Text())
		assert.True(t, s.Completed())
		assert.Nil(t, s.Failure())
		require.NotNil(t, s.Usage)
		assert.Equal(t, 8, s.Usage.ReasoningOutputTokens)
		assert.Equal(t, []Event{
			{Kind: EventSession, Session: "t1"},
			{Kind: EventText, Text: "I will list the files."},
			{Kind: EventTool, Tool: "command_execution", Detail: "ls", ToolID: "item_1"},
			{Kind: EventToolResult, ToolID: "item_1"},
			{Kind: EventText, Text: "Two files."},
			{Kind: EventUsage, Usage: s.Usage},
		}, brief(events))
		assert.Equal(t, []string{"I will list the files.", "Two files."}, s.Texts())
	})

	t.Run("a failed command, a declined change and a failed MCP call", func(t *testing.T) {
		_, events := read(t, `{"type":"item.completed","item":{"id":"i1","type":"command_execution","command":"false","aggregated_output":"no","exit_code":1,"status":"failed"}}
{"type":"item.completed","item":{"id":"i2","type":"file_change","changes":[{"path":"a"}],"status":"declined"}}
{"type":"item.completed","item":{"id":"i3","type":"mcp_tool_call","server":"s","tool":"t","result":null,"error":{"message":"boom"},"status":"failed"}}`)
		for id, out := range map[string]string{"i1": "no", "i2": "", "i3": "boom"} {
			res, ok := resultOf(events, id)
			require.True(t, ok, id)
			assert.True(t, res.Failed, id)
			assert.Equal(t, out, res.Output, id)
		}
	})

	t.Run("a retry is an event and a completed turn clears it", func(t *testing.T) {
		s, events := read(t, `{"type":"thread.started","thread_id":"t1"}
{"type":"error","message":"Reconnecting... 1/5 (stream disconnected before completion)"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"OK"}}
{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":1}}`)
		assert.Contains(t, events, Event{Kind: EventRetry, Message: "Reconnecting... 1/5 (stream disconnected before completion)"})
		assert.Nil(t, s.Failure())
		assert.Equal(t, "OK", s.Text())
	})

	t.Run("a cancel amid retries is no failure", func(t *testing.T) {
		s, events := read(t, `{"type":"thread.started","thread_id":"t1"}
{"type":"turn.started"}
{"type":"error","message":"Reconnecting... 2/5 (stream disconnected before completion)"}`)
		assert.Nil(t, s.Failure())
		assert.Empty(t, s.Stop())
		assert.Equal(t, 1, count(events, EventRetry))
	})

	t.Run("where the run stopped", func(t *testing.T) {
		tests := []struct{ stdout, stop string }{
			{`{"type":"turn.completed","usage":{"input_tokens":1}}`, "turn.completed"},
			{`{"type":"turn.failed","error":{"message":"x"}}`, "turn.failed"},
			{`{"type":"error","message":"exceeded retry limit"}`, "error"},
			{"{\"type\":\"error\",\"message\":\"bad\"}\n{\"type\":\"turn.completed\"}", "turn.completed"},
			{`{"type":"item.completed","item":{"type":"agent_message","text":"cut off"}}`, ""},
		}
		for _, tt := range tests {
			s, _ := read(t, tt.stdout)
			assert.Equal(t, tt.stop, s.Stop(), tt.stdout)
		}
	})

	t.Run("a completed turn without usage keeps the count", func(t *testing.T) {
		s, _ := read(t, `{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":1}}
{"type":"turn.completed"}`)
		require.NotNil(t, s.Usage)
		assert.Equal(t, 10, s.Usage.InputTokens)
		assert.Equal(t, 2, s.Turns)
	})

	t.Run("a failed turn", func(t *testing.T) {
		s, _ := read(t, `{"type":"thread.started","thread_id":"t1"}
{"type":"error","message":"Reconnecting... 5/5"}
{"type":"turn.failed","error":{"message":"unexpected status 401 Unauthorized: Incorrect API key provided"}}`)
		assert.False(t, s.Completed())
		require.NotNil(t, s.Failure())
		assert.Equal(t, "unexpected status 401 Unauthorized: Incorrect API key provided", s.Failure().Message)
	})

	t.Run("an error the stream ended on", func(t *testing.T) {
		s, events := read(t, `{"type":"thread.started","thread_id":"t1"}
{"type":"error","message":"exceeded retry limit, last status: 429 Too Many Requests"}`)
		require.NotNil(t, s.Failure())
		assert.Contains(t, s.Failure().Message, "429")
		assert.Len(t, events, 1, "not a retry: no event")
	})

	t.Run("an error item is not a failure", func(t *testing.T) {
		s, _ := read(t, `{"type":"item.completed","item":{"id":"item_0","type":"error","message":"tool output truncated"}}
{"type":"turn.completed","usage":{"input_tokens":10,"output_tokens":1}}`)
		assert.True(t, s.Completed())
		assert.Nil(t, s.Failure())
	})

	t.Run("file changes relative to the directory, MCP and web search", func(t *testing.T) {
		_, events := read(t, `{"type":"item.completed","item":{"id":"i1","type":"file_change","changes":[{"path":"/w/a/b.go","kind":"update"},{"path":"/elsewhere/c.go","kind":"add"},{"path":"/w/..foo","kind":"add"}]}}
{"type":"item.started","item":{"id":"i2","type":"mcp_tool_call","server":"agentkit","tool":"secret_word","arguments":{"token":"x"}}}
{"type":"item.started","item":{"id":"i3","type":"web_search","query":"go generics"}}`)
		assert.Equal(t, []Event{
			{Kind: EventTool, Tool: "file_change", Detail: "a/b.go", ToolID: "i1"},
			{Kind: EventTool, Tool: "file_change", Detail: "/elsewhere/c.go", ToolID: "i1"},
			{Kind: EventTool, Tool: "file_change", Detail: "..foo", ToolID: "i1"},
			{Kind: EventToolResult, ToolID: "i1"},
			{Kind: EventTool, Tool: "mcp_tool_call", Detail: "agentkit.secret_word", ToolID: "i2"},
			{Kind: EventTool, Tool: "web_search", Detail: "go generics", ToolID: "i3"},
		}, brief(events))
		assert.JSONEq(t, `{"token":"x"}`, string(events[4].Input), "an MCP call's input is its arguments")
	})

	t.Run("lines that are not JSON or not known", func(t *testing.T) {
		s, events := read(t, "warning\n{\"type\":\"future\",\"x\":1}\n{\"type\":\"thread.started\",\"thread_id\":7}\n{broken")
		assert.Empty(t, s.Session, "a thread id of another type is skipped")
		assert.Empty(t, events)
	})
}
