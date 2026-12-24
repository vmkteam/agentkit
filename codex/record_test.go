package codex

import (
	"bytes"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/codex/codextest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func tools(events []Event) []Event {
	var out []Event
	for _, e := range events {
		if e.Kind == EventTool {
			out = append(out, e)
		}
	}

	return out
}

// brief is an event without the input, which the scenarios check apart.
func brief(events []Event) []Event {
	out := make([]Event, 0, len(events))
	for _, e := range events {
		e.Input = nil
		out = append(out, e)
	}

	return out
}

func resultOf(events []Event, id string) (Event, bool) {
	for _, e := range events {
		if e.Kind == EventToolResult && e.ToolID == id {
			return e, true
		}
	}

	return Event{}, false
}

func count(events []Event, kind EventKind) int {
	var n int
	for _, e := range events {
		if e.Kind == kind {
			n++
		}
	}

	return n
}

// scenarios are what each recorded run means, whatever release recorded it.
var scenarios = map[string]func(t *testing.T, s *Stream, events []Event){
	"exec-ok": func(t *testing.T, s *Stream, events []Event) {
		assert.True(t, s.Completed())
		assert.Equal(t, "12:25", s.Text())
		require.NotNil(t, s.Usage)
		assert.Positive(t, s.Usage.ReasoningOutputTokens)
		assert.GreaterOrEqual(t, s.Usage.OutputTokens, s.Usage.ReasoningOutputTokens, "the output counts the reasoning")
		assert.GreaterOrEqual(t, s.Usage.InputTokens, s.Usage.CachedInputTokens, "the input counts the cache")
		assert.Equal(t, []EventKind{EventSession, EventText}, []EventKind{events[0].Kind, events[1].Kind})
		assert.Equal(t, []string{"12:25"}, s.Texts())
		require.Equal(t, 1, count(events, EventUsage))
		assert.Equal(t, s.Usage, events[len(events)-1].Usage, "the turn's usage, the thread's total")
	},
	"exec-continue": func(t *testing.T, s *Stream, _ []Event) {
		// resume --last: the latest thread of the directory.
		assert.True(t, s.Completed())
		assert.Equal(t, "5", s.Text())
	},
	"exec-resume": func(t *testing.T, s *Stream, _ []Event) {
		assert.True(t, s.Completed())
		assert.Equal(t, "7", s.Text())
	},
	"exec-tool": func(t *testing.T, s *Stream, events []Event) {
		assert.Equal(t, "marker-4217", s.Text())
		// The empty tool_call items of 0.179 around a call are no events.
		calls := tools(events)
		require.Len(t, calls, 1)
		id := calls[0].ToolID
		assert.NotEmpty(t, id)
		assert.Equal(t, []Event{{Kind: EventTool, Tool: "command_execution", Detail: "cat note.txt", ToolID: id}}, brief(calls))
		assert.Contains(t, string(calls[0].Input), `"command":"/bin/zsh -lc 'cat note.txt'"`, "the item itself")
		res, ok := resultOf(events, id)
		require.True(t, ok)
		assert.Equal(t, Event{Kind: EventToolResult, ToolID: id, Output: "marker-4217\n"}, res)
	},
	"exec-write": func(t *testing.T, s *Stream, events []Event) {
		assert.True(t, s.Completed())
		assert.Contains(t, s.Text(), "DONE")
		var changes []string
		for _, e := range tools(events) {
			if e.Tool == "file_change" {
				changes = append(changes, e.Detail)
			}
		}
		require.Len(t, changes, 1)
		assert.True(t, strings.HasSuffix(changes[0], "hello.txt"), changes[0])
		for _, e := range tools(events) {
			if e.Tool == "file_change" {
				res, ok := resultOf(events, e.ToolID)
				require.True(t, ok, "a change has its result")
				assert.False(t, res.Failed)
			}
		}
	},
	"exec-bad-model": func(t *testing.T, s *Stream, _ []Event) {
		assert.False(t, s.Completed())
		require.NotNil(t, s.Failure())
		assert.Contains(t, s.Failure().Message, "model is not supported")
		assert.Empty(t, s.Text())
	},
	"exec-auth": func(t *testing.T, s *Stream, events []Event) {
		// Retried over the WebSocket, then over HTTPS, then failed.
		assert.False(t, s.Completed())
		require.NotNil(t, s.Failure())
		assert.True(t, strings.HasPrefix(s.Failure().Message, "unexpected status 401"), s.Failure().Message)
		assert.GreaterOrEqual(t, count(events, EventRetry), 5)
	},
	"exec-readonly": func(t *testing.T, s *Stream, events []Event) {
		assert.Contains(t, s.Text(), "marker-9031")
		require.NotEmpty(t, tools(events))
		assert.Equal(t, "command_execution", tools(events)[0].Tool)
	},
	"exec-isolated": func(t *testing.T, s *Stream, _ []Event) {
		assert.Equal(t, "NONE", s.Text())
	},
	"exec-mcp": func(t *testing.T, s *Stream, events []Event) {
		calls := tools(events)
		require.Len(t, calls, 1)
		id := calls[0].ToolID
		assert.NotEmpty(t, id)
		assert.Equal(t, []Event{{Kind: EventTool, Tool: "mcp_tool_call", Detail: "agentkit.secret_word", ToolID: id}}, brief(calls))
		assert.JSONEq(t, `{}`, string(calls[0].Input), "the call's arguments")
		assert.True(t, strings.HasPrefix(s.Text(), "kumquat-"), s.Text())
		res, ok := resultOf(events, id)
		require.True(t, ok)
		assert.Equal(t, s.Text(), res.Output, "the text of the result")
	},
	"exec-default": func(t *testing.T, s *Stream, _ []Event) {
		assert.Equal(t, "OK", s.Text())
		require.NotNil(t, s.Usage, "the spending to price by the model of the rollout")
	},
	"exec-instructions": func(t *testing.T, s *Stream, _ []Event) {
		assert.Equal(t, "4\nZEBRA-41", s.Text(), "the developer message is kept to")
	},
	"exec-readonly-mcp": func(t *testing.T, s *Stream, events []Event) {
		calls := tools(events)
		require.Len(t, calls, 1, "the tool of the allowed server; no command")
		assert.Equal(t, "agentkit.secret_word", calls[0].Detail)
		res, ok := resultOf(events, calls[0].ToolID)
		require.True(t, ok)
		assert.False(t, res.Failed, "approved in a read-only run")
		assert.True(t, strings.HasPrefix(res.Output, "kumquat-"), res.Output)
		assert.Contains(t, s.Text(), res.Output)
	},
	"exec-no-session": func(t *testing.T, s *Stream, events []Event) {
		assert.Empty(t, events, "exec resume fails before the thread: stderr only")
		assert.False(t, s.Completed())
		assert.Nil(t, s.Usage)
	},
	"exec-cancel": func(t *testing.T, s *Stream, events []Event) {
		assert.False(t, s.Completed())
		assert.Nil(t, s.Failure(), "a cancel is not a failure of the turn")
		assert.Nil(t, s.Usage)
		require.Len(t, tools(events), 1)
		assert.Contains(t, tools(events)[0].Detail, "ping -c 31")
	},
}

func TestStreamRecords(t *testing.T) {
	files := codextest.Files("")
	require.NotEmpty(t, files)
	for _, file := range files {
		name, ok := strings.CutSuffix(file, ".jsonl")
		if !ok || strings.HasSuffix(name, "-rollout") {
			continue
		}
		t.Run(name, func(t *testing.T) {
			rec, err := codextest.Load(name)
			require.NoError(t, err)
			s, events := read(t, string(rec.Stdout))

			if len(rec.Stdout) > 0 {
				assert.NotEmpty(t, s.Session)
			}
			assert.Empty(t, s.Model, "the stream does not name the model")
			check, ok := scenarios[name]
			require.True(t, ok, "no expectations for the scenario %s", name)
			check(t, s, events)
		})
	}
}

func TestStreamCutOff(t *testing.T) {
	rec, err := codextest.Load("exec-tool")
	require.NoError(t, err)
	end := bytes.LastIndex(rec.Stdout, []byte(`{"type":"turn.completed"`))
	require.Positive(t, end)
	s, _ := read(t, string(rec.Stdout[:end+30]))

	assert.False(t, s.Completed())
	assert.Nil(t, s.Failure())
	assert.Equal(t, "marker-4217", s.Text())
}
