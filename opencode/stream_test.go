package opencode

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStream(t *testing.T) {
	t.Run("the texts of the last message, steps summed", func(t *testing.T) {
		s, events := read(t, []byte(`{"type":"step_start","sessionID":"ses_1","part":{"messageID":"m1"}}
{"type":"text","sessionID":"ses_1","part":{"messageID":"m1","text":"I will look."}}
{"type":"tool_use","sessionID":"ses_1","part":{"messageID":"m1","id":"call_1","tool":"bash","state":{"status":"completed","input":{"command":"ls -la\necho done"},"output":"a\nb"}}}
{"type":"step_finish","sessionID":"ses_1","part":{"messageID":"m1","reason":"tool-calls","cost":0.001,"tokens":{"input":100,"output":10,"reasoning":4,"cache":{"read":50,"write":2}}}}
{"type":"text","sessionID":"ses_1","part":{"messageID":"m2","text":"Two files."}}
{"type":"text","sessionID":"ses_1","part":{"messageID":"m2","text":"Done."}}
{"type":"step_finish","sessionID":"ses_1","part":{"messageID":"m2","reason":"stop","cost":0.002,"tokens":{"input":20,"output":5,"reasoning":0,"cache":{"read":150,"write":0}}}}`))
		assert.Equal(t, "Two files.\nDone.", s.Text())
		assert.Equal(t, 2, s.Steps)
		assert.InDelta(t, 0.003, s.Cost, 1e-12)
		assert.Equal(t, "stop", s.Finish)
		assert.True(t, s.Completed())
		want := Tokens{Input: 120, Output: 15, Reasoning: 4}
		want.Cache.Read, want.Cache.Write = 200, 2
		assert.Equal(t, want, s.Tokens)
		step1 := Tokens{Input: 100, Output: 10, Reasoning: 4}
		step1.Cache.Read, step1.Cache.Write = 50, 2
		step2 := Tokens{Input: 20, Output: 5}
		step2.Cache.Read = 150
		assert.Equal(t, []Event{
			{Kind: EventSession, Session: "ses_1"},
			{Kind: EventText, Text: "I will look."},
			{Kind: EventTool, Tool: "bash", Detail: "ls -la", ToolID: "call_1", Input: []byte(`{"command":"ls -la\necho done"}`)},
			{Kind: EventToolResult, ToolID: "call_1", Output: "a\nb"},
			{Kind: EventStep, Tokens: step1, Cost: 0.001},
			{Kind: EventText, Text: "Two files."},
			{Kind: EventText, Text: "Done."},
			{Kind: EventStep, Tokens: step2, Cost: 0.002},
		}, events)
		assert.Equal(t, []string{"I will look.", "Two files.\nDone."}, s.Texts())
	})

	t.Run("a refused tool is a failed call with the reason", func(t *testing.T) {
		_, events := read(t, []byte(`{"type":"tool_use","sessionID":"ses_1","part":{"id":"call_2","tool":"shell","state":{"status":"error","input":{"command":"rm a.txt"},"error":"rejected"}}}`))
		require.Len(t, events, 3)
		assert.Equal(t, Event{Kind: EventToolResult, ToolID: "call_2", Output: "rejected", Failed: true}, events[2])
	})

	t.Run("a retry and an error", func(t *testing.T) {
		s, events := read(t, []byte(`{"type":"retry","sessionID":"ses_1","messageID":"m1","attempt":2,"error":{"message":"overloaded"}}
{"type":"error","sessionID":"ses_1","error":{"type":"provider.rate-limit","message":"slow down","status":429,"retryAfterMs":30000}}`))
		assert.Contains(t, events, Event{Kind: EventRetry, Message: "retry 2: overloaded"})
		require.NotNil(t, s.Error)
		assert.Equal(t, Error{Type: "provider.rate-limit", Message: "slow down", Status: 429, RetryAfterMS: 30000}, *s.Error)
		assert.False(t, s.Completed())
	})

	t.Run("a run cut off after a step that called tools did not finish", func(t *testing.T) {
		s, _ := read(t, []byte(`{"type":"text","sessionID":"ses_1","part":{"messageID":"m1","text":"I will read note.txt."}}
{"type":"step_finish","sessionID":"ses_1","part":{"messageID":"m1","reason":"tool-calls","tokens":{"input":10}}}`))
		assert.False(t, s.Completed())
		assert.Nil(t, s.Error)
	})

	t.Run("an error of a form not known is still a failure", func(t *testing.T) {
		s, _ := read(t, []byte(`{"type":"step_finish","sessionID":"ses_1","part":{"reason":"stop"}}
{"type":"error","sessionID":"ses_1","error":"a string now"}`))
		require.NotNil(t, s.Error)
		assert.Contains(t, s.Error.Message, "a string now", "the text of it is all there is to tell why")
		assert.False(t, s.Completed())

		s, _ = read(t, []byte(`{"type":"error","sessionID":"ses_1"}`))
		require.NotNil(t, s.Error)
		assert.NotEmpty(t, s.Error.Message)
	})

	t.Run("lines that are not JSON or not known", func(t *testing.T) {
		s, events := read(t, []byte("warn\n{\"type\":\"background_wait\",\"jobs\":[]}\n{\"type\":\"future\",\"sessionID\":\"ses_1\"}\n{broken"))
		assert.Equal(t, "ses_1", s.Session)
		assert.Len(t, events, 1)
	})
}

func TestStreamDetail(t *testing.T) {
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(target, link))
	resolved, err := filepath.EvalSymlinks(link)
	require.NoError(t, err)
	s := &Stream{Dir: link}

	tests := []struct{ input, want string }{
		{`{"filePath":"` + filepath.Join(resolved, "a.go") + `","content":"secret"}`, "a.go"},
		{`{"path":"` + filepath.Join(link, "sub") + `"}`, "sub"},
		{`{"pattern":"func main","path":"/elsewhere"}`, "func main"},
		{`{"url":"https://example.com"}`, "https://example.com"},
		{`{"code":"const x = 1"}`, ""},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, s.detail([]byte(tt.input)), tt.input)
	}
}
