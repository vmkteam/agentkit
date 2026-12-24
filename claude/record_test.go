package claude

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/claude/claudetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// read runs a record through a Stream, line by line as Run does.
func read(t *testing.T, stdout []byte) (*Stream, []Event) {
	t.Helper()
	var events []Event
	s := &Stream{OnEvent: func(e Event) { events = append(events, e) }}
	for line := range bytes.Lines(stdout) {
		s.Line(bytes.TrimSuffix(line, []byte("\n")))
	}

	return s, events
}

// kinds are the kinds of the events but answers, which come with every
// message and are checked apart.
func kinds(events []Event) []EventKind {
	out := make([]EventKind, 0, len(events))
	for _, e := range events {
		if e.Kind != EventAnswer {
			out = append(out, e.Kind)
		}
	}

	return out
}

// results are the tool results of the events by call id.
func results(events []Event) map[string]Event {
	out := make(map[string]Event)
	for _, e := range events {
		if e.Kind == EventToolResult {
			out[e.ToolID] = e
		}
	}

	return out
}

func tools(events []Event) []string {
	var out []string
	for _, e := range events {
		if e.Kind == EventTool {
			out = append(out, e.Tool)
		}
	}

	return out
}

// scenarios are what each recorded run means, whatever release recorded it.
var scenarios = map[string]func(t *testing.T, s *Stream, events []Event){
	"exec-ok": func(t *testing.T, s *Stream, events []Event) {
		require.Len(t, s.Results, 1)
		r := s.Last()
		assert.False(t, r.IsError)
		assert.Equal(t, "end_turn", r.Stop())
		assert.Equal(t, "OK", s.Text())
		assert.Equal(t, 1, r.NumTurns)
		assert.Positive(t, r.TotalCostUSD)
		assert.NotEmpty(t, r.ModelUsageSinceLastResult)
		assert.Equal(t, []EventKind{EventSession, EventText}, kinds(events))
		assert.Nil(t, s.APIError)
		require.NotNil(t, s.RateLimit)
		assert.Positive(t, s.RateLimit.ResetsAt)
	},
	"exec-continue": func(t *testing.T, s *Stream, _ []Event) {
		// --continue: the latest session of the directory, as --resume does.
		r := s.Last()
		require.NotNil(t, r)
		assert.Equal(t, "5", s.Text())
		assert.Greater(t, r.TotalCostUSD, r.ModelUsageSinceLastResult[s.Model].CostUSD, "the total is the session's")
	},
	"exec-resume": func(t *testing.T, s *Stream, _ []Event) {
		r := s.Last()
		require.NotNil(t, r)
		assert.Equal(t, "7", s.Text())
		// The total is the session's, the count since the last result is
		// this process's.
		since := r.ModelUsageSinceLastResult[s.Model].CostUSD
		assert.Greater(t, r.TotalCostUSD, since)
	},
	"exec-subagent": func(t *testing.T, s *Stream, events []Event) {
		// The subagent ran in the background: its end woke the agent for a
		// second turn and a second result.
		require.Len(t, s.Results, 2)
		var since float64
		for _, r := range s.Results {
			since += r.ModelUsageSinceLastResult[s.Model].CostUSD
		}
		assert.InDelta(t, s.Last().TotalCostUSD, since, 1e-9)
		assert.Equal(t, "PONG", s.Text())
		var call Event
		for _, e := range events {
			if e.Kind == EventTool && e.Tool == "Agent" {
				call = e
			}
		}
		var in struct {
			Description string `json:"description"`
			Prompt      string `json:"prompt"`
			Type        string `json:"subagent_type"`
		}
		require.NoError(t, json.Unmarshal(call.Input, &in))
		require.NotEmpty(t, in.Description)
		assert.Equal(t, in.Type+": "+in.Description, call.Detail)
		assert.Equal(t, "Reply with exactly the word PONG.", in.Prompt)
		assert.False(t, call.Background, "the input did not ask for the background")
		res := results(events)[call.ToolID]
		assert.True(t, res.Background, "Claude Code launched it async: the result says so")
		assert.Contains(t, res.Output, "Async agent launched")
		require.Len(t, s.Texts(), 2, "the main loop's messages, the subagent's own PONG aside")
		assert.Contains(t, s.Texts()[0], "The subagent is running in the background")
		assert.Equal(t, "PONG", s.Texts()[1])
	},
	"exec-tool": func(t *testing.T, s *Stream, events []Event) {
		assert.Equal(t, "marker-4217", s.Text())
		require.Equal(t, []string{"Read"}, tools(events))
		for _, e := range events {
			if e.Kind == EventTool {
				assert.True(t, strings.HasSuffix(e.Detail, "/note.txt"), e.Detail)
				assert.Contains(t, string(e.Input), `"file_path"`)
				res, ok := results(events)[e.ToolID]
				require.True(t, ok, "the call has a result")
				assert.Equal(t, "1\tmarker-4217\n2\t", res.Output, "a result that is a string")
				assert.False(t, res.Failed)
			}
		}
		assert.Equal(t, 2, s.Last().NumTurns)
		assert.Equal(t, []EventKind{EventSession, EventTool, EventToolResult, EventText}, kinds(events))
		answers := 0
		for _, e := range events {
			if e.Kind == EventAnswer {
				answers++
				assert.NotEmpty(t, e.Answer.ID)
				assert.Equal(t, s.Model, e.Answer.Model)
			}
		}
		assert.Len(t, s.Messages(), 2)
		assert.GreaterOrEqual(t, answers, len(s.Messages()), "an answer each, and again on new usage")
	},
	"exec-bad-model": func(t *testing.T, s *Stream, _ []Event) {
		r := s.Last()
		require.NotNil(t, r)
		assert.True(t, r.IsError)
		assert.Equal(t, 404, r.APIErrorStatus)
		assert.Equal(t, "not_found_error", r.APIErrorType)
		assert.Equal(t, "api_error", r.Stop())
		require.NotNil(t, s.APIError)
		assert.Contains(t, s.APIError.Message, "claude-nonexistent-9")
		assert.Empty(t, s.Text(), "the failure is not the agent's text")
	},
	"exec-auth": func(t *testing.T, s *Stream, _ []Event) {
		r := s.Last()
		require.NotNil(t, r)
		assert.True(t, r.IsError)
		assert.Equal(t, 401, r.APIErrorStatus)
		assert.Equal(t, "authentication_error", r.APIErrorType)
		require.NotNil(t, s.APIError)
		assert.Equal(t, "authentication_failed", s.APIError.Kind)
		assert.Empty(t, s.Text())
	},
	"exec-readonly": func(t *testing.T, s *Stream, events []Event) {
		// The search goes through Grep; the model still tries Write and Bash,
		// and Claude Code answers that there is no such tool.
		assert.Contains(t, s.Text(), "marker-9031")
		assert.Equal(t, "Grep", tools(events)[0])
		var failed int
		for _, r := range results(events) {
			if r.Failed {
				failed++
				assert.NotEmpty(t, r.Output, "the refusal says why")
			}
		}
		assert.Positive(t, failed, "the tools denied are failed calls")
	},
	"exec-isolated": func(t *testing.T, s *Stream, _ []Event) {
		assert.Equal(t, "NONE", s.Text())
	},
	"exec-mcp": func(t *testing.T, s *Stream, events []Event) {
		assert.Contains(t, tools(events), "mcp__agentkit__secret_word")
		assert.True(t, strings.HasPrefix(s.Text(), "kumquat-"), s.Text())
		for _, e := range events {
			if e.Kind == EventTool && e.Tool == "mcp__agentkit__secret_word" {
				assert.Equal(t, s.Text(), results(events)[e.ToolID].Output, "the text blocks of the result")
			}
		}
	},
	"exec-instructions": func(t *testing.T, s *Stream, _ []Event) {
		assert.Equal(t, "4\n\nZEBRA-41", s.Text(), "the appended system prompt is kept to")
	},
	"exec-readonly-mcp": func(t *testing.T, s *Stream, events []Event) {
		// The tool of the allowed server runs; what the model tries besides
		// is not there to run.
		assert.Contains(t, tools(events), "mcp__agentkit__secret_word")
		var word string
		for _, e := range events {
			if e.Kind != EventTool {
				continue
			}
			res := results(events)[e.ToolID]
			switch e.Tool {
			case "mcp__agentkit__secret_word":
				assert.False(t, res.Failed, "approved in a read-only run")
				word = res.Output
			case ToolBash, ToolWrite:
				assert.True(t, res.Failed, "denied in a read-only run")
			}
		}
		assert.True(t, strings.HasPrefix(word, "kumquat-"), word)
		assert.Contains(t, s.Text(), word)
	},
	"exec-no-session": func(t *testing.T, s *Stream, events []Event) {
		// --resume of a session Claude Code does not have: no init and no
		// turn, a result with the failure only.
		r := s.Last()
		require.NotNil(t, r)
		assert.True(t, r.IsError)
		assert.Equal(t, "error_during_execution", r.Subtype)
		assert.True(t, r.NoSession())
		assert.Zero(t, r.NumTurns)
		assert.Empty(t, tools(events))
		assert.Empty(t, s.Text())
	},
	"exec-cancel": func(t *testing.T, s *Stream, events []Event) {
		assert.Empty(t, s.Results, "cancelled before a result")
		assert.Equal(t, []string{"Bash"}, tools(events))
		assert.NotEmpty(t, s.Messages())
		assert.Empty(t, s.Text())
	},
}

func TestStreamRecords(t *testing.T) {
	files := claudetest.Files("")
	require.NotEmpty(t, files)
	for _, file := range files {
		name, ok := strings.CutSuffix(file, ".jsonl")
		if !ok {
			continue
		}
		t.Run(name, func(t *testing.T) {
			rec, err := claudetest.Load(name)
			require.NoError(t, err)
			s, events := read(t, rec.Stdout)

			assert.NotEmpty(t, s.Session)
			if name != "exec-no-session" { // fails before init, the line with the release and the model
				assert.Equal(t, rec.Version, s.Version)
				assert.NotEmpty(t, s.Model)
			}
			assert.Equal(t, s.Last() != nil, s.Completed(), "a run that ended by itself ended its last turn")
			if r := s.Last(); r != nil {
				assert.Equal(t, s.Session, r.SessionID)
				assert.Empty(t, s.Pending(), "the results count all of it")
			}
			for _, e := range events {
				if e.Kind == EventText {
					assert.NotEmpty(t, e.Text)
				}
			}

			check, ok := scenarios[name]
			require.True(t, ok, "no expectations for the scenario %s", name)
			check(t, s, events)
		})
	}
}

func TestStreamCutOff(t *testing.T) {
	rec, err := claudetest.Load("exec-tool")
	require.NoError(t, err)
	// Cut in the middle of the result line, as a killed process leaves it.
	end := bytes.LastIndex(rec.Stdout, []byte(`{"`))
	s, events := read(t, rec.Stdout[:end+40])

	assert.Empty(t, s.Results)
	assert.Equal(t, "marker-4217", s.Text(), "the last text of the agent")
	assert.Equal(t, []string{"Read"}, tools(events))
	var usage Usage
	for _, m := range s.Messages() {
		assert.Equal(t, s.Model, m.Model)
		usage = usage.Add(m.Usage)
	}
	assert.Positive(t, usage.CacheReadInputTokens+usage.InputTokens)
	assert.Positive(t, usage.OutputTokens)
}

func TestStreamTolerates(t *testing.T) {
	t.Run("lines that are not JSON or not known", func(t *testing.T) {
		s, events := read(t, []byte("warning: something\n\n{\"type\":\"future_event\",\"session_id\":\"s1\"}\n[1,2]\n{broken"))
		assert.Equal(t, "s1", s.Session)
		assert.Equal(t, []EventKind{EventSession}, kinds(events))
	})

	t.Run("a field of a new type", func(t *testing.T) {
		s, _ := read(t, []byte(`{"type":"result","session_id":"s1","is_error":false,"result":"OK",`+
			`"api_error_status":"none","num_turns":2,"errors":[{"message":"an object now"}]}`))
		require.Len(t, s.Results, 1)
		assert.Equal(t, "OK", s.Text())
		assert.Equal(t, 2, s.Last().NumTurns)
		assert.Zero(t, s.Last().APIErrorStatus)
	})

	t.Run("a message counts once, by its last usage", func(t *testing.T) {
		s, _ := read(t, []byte(
			`{"type":"assistant","message":{"id":"m1","model":"x","content":[{"type":"thinking"}],"usage":{"input_tokens":5,"output_tokens":1}}}`+"\n"+
				`{"type":"assistant","message":{"id":"m2","model":"x","content":[{"type":"text","text":"a"}],"usage":{"input_tokens":7,"output_tokens":2}}}`+"\n"+
				`{"type":"assistant","message":{"id":"m1","model":"x","content":[{"type":"text","text":"b"}],"usage":{"input_tokens":5,"output_tokens":9}}}`))
		m := s.Messages()
		require.Len(t, m, 2)
		assert.Equal(t, []string{"m1", "m2"}, []string{m[0].ID, m[1].ID}, "in the order they came")
		assert.Equal(t, 9, m[0].Usage.OutputTokens, "the last usage of m1")
		assert.Equal(t, 12, m[0].Usage.InputTokens+m[1].Usage.InputTokens)
		assert.Equal(t, "b", s.Text())
	})

	t.Run("tool calls and their results", func(t *testing.T) {
		s, events := read(t, []byte(
			`{"type":"assistant","message":{"id":"m1","model":"x","content":[`+
				`{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"sleep 60","run_in_background":true}},`+
				`{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"a.go"}}]}}`+"\n"+
				`{"type":"user","message":{"content":[`+
				`{"type":"tool_result","tool_use_id":"t1","content":"started"},`+
				`{"type":"tool_result","tool_use_id":"t2","content":[{"type":"text","text":"no"},{"type":"image"}],"is_error":true}]},`+
				`"tool_use_result":{"isAsync":true}}`))
		require.Equal(t, []EventKind{EventTool, EventTool, EventToolResult, EventToolResult}, kinds(events))
		assert.True(t, events[1].Background, "the input asks for the background")
		assert.False(t, events[2].Background)
		res := results(events)
		assert.Equal(t, Event{Kind: EventToolResult, ToolID: "t1", Output: "started", Background: true}, res["t1"])
		assert.Equal(t, Event{Kind: EventToolResult, ToolID: "t2", Output: "no", Failed: true}, res["t2"],
			"the structured result of a line with two calls speaks for neither")
		assert.Empty(t, s.Texts())
	})

	t.Run("the main loop's texts, a message's blocks together", func(t *testing.T) {
		s, _ := read(t, []byte(
			`{"type":"assistant","message":{"id":"m1","model":"x","content":[{"type":"text","text":"a"}]}}`+"\n"+
				`{"type":"assistant","message":{"id":"m1","model":"x","content":[{"type":"text","text":"b"}]}}`+"\n"+
				`{"type":"assistant","parent_tool_use_id":"t1","message":{"id":"m2","model":"x","content":[{"type":"text","text":"sub"}]}}`+"\n"+
				`{"type":"assistant","message":{"id":"m3","model":"x","content":[{"type":"text","text":"c"}]}}`))
		assert.Equal(t, []string{"a\nb", "c"}, s.Texts())
		assert.Equal(t, "c", s.Text())
	})

	t.Run("a retry is an event", func(t *testing.T) {
		_, events := read(t, []byte(`{"type":"system","subtype":"api_retry","attempt":2,"max_retries":10,"retry_delay_ms":1200,"error_status":529,"error":"overloaded"}`))
		require.Len(t, events, 1)
		assert.Equal(t, Event{Kind: EventRetry, Message: "API error: overloaded (status 529), retry 2 of 10"}, events[0])
	})

	t.Run("a subagent's text is not the answer", func(t *testing.T) {
		s, _ := read(t, []byte(
			`{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"main"}]}}`+"\n"+
				`{"type":"assistant","parent_tool_use_id":"toolu_1","message":{"id":"m2","content":[{"type":"text","text":"sub"}]}}`))
		assert.Equal(t, "main", s.Text())
	})
}
