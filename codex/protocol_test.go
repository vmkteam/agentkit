package codex

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTurnErrorUnmarshal(t *testing.T) {
	// badModel is the error of a turn on a model the account lacks, as the
	// app-server sent it: "other", the body of the API in the message.
	const badModel = `{"message":"{\"type\":\"error\",\"status\":400,\"error\":{\"type\":\"invalid_request_error\",` +
		`\"message\":\"The 'gpt-nonexistent-9' model is not supported when using Codex with a ChatGPT account.\"}}",` +
		`"codexErrorInfo":"other","additionalDetails":null}`
	tests := []struct {
		name string
		in   string
		want TurnError
	}{
		{"a kind of a string", `{"message":"You've hit your usage limit.","codexErrorInfo":"usageLimitExceeded"}`,
			TurnError{Message: "You've hit your usage limit.", Kind: "usageLimitExceeded"}},
		{"a kind of an object with a status", `{"message":"stream failed","codexErrorInfo":{"httpConnectionFailed":{"httpStatusCode":502}}}`,
			TurnError{Message: "stream failed", Kind: "httpConnectionFailed", Status: 502}},
		{"a kind of an object without a status", `{"message":"dropped","codexErrorInfo":{"responseStreamDisconnected":{"httpStatusCode":null}}}`,
			TurnError{Message: "dropped", Kind: "responseStreamDisconnected"}},
		{"other: the body of the message", badModel, TurnError{
			Message: `{"type":"error","status":400,"error":{"type":"invalid_request_error","message":"The 'gpt-nonexistent-9' model is not supported when using Codex with a ChatGPT account."}}`,
			Kind:    "invalid_request_error", Status: 400,
		}},
		{"no info", `{"message":"boom"}`, TurnError{Message: "boom"}},
		{"a form nobody knows", `{"message":"boom","codexErrorInfo":[1,2]}`, TurnError{Message: "boom"}},
		{"an object of two keys", `{"message":"boom","codexErrorInfo":{"a":{},"b":{}}}`, TurnError{Message: "boom"}},
		{"a message of another type", `{"message":7,"codexErrorInfo":"badRequest"}`, TurnError{Kind: "badRequest"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got TurnError
			require.NoError(t, json.Unmarshal([]byte(tt.in), &got))
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("in a notification", func(t *testing.T) {
		var n ErrorNotification
		require.NoError(t, json.Unmarshal([]byte(`{"error":`+badModel+`,"willRetry":false,"threadId":"th","turnId":"tu"}`), &n))
		assert.Equal(t, "invalid_request_error", n.Error.Kind)
		assert.Equal(t, "th", n.ThreadID)
		assert.False(t, n.WillRetry)
	})
}

func TestItem(t *testing.T) {
	tests := []struct {
		name  string
		item  Item
		tool  string
		text  string
		paths []string
	}{
		{"a command", Item{Type: ItemCommandExecution, Command: "/bin/zsh -lc 'ls -a'", CommandActions: []CommandAction{{Type: "listFiles", Command: "ls -a"}}},
			ToolBash, "ls -a", []string{}},
		{"a command of two actions", Item{Type: ItemCommandExecution, Command: "/bin/zsh -lc 'ls && pwd'",
			CommandActions: []CommandAction{{Command: "ls"}, {Command: "pwd"}}}, ToolBash, "/bin/zsh -lc 'ls && pwd'", []string{}},
		{"a file change", Item{Type: ItemFileChange, Changes: []FileUpdateChange{{Path: "a.go"}, {Path: "b.go"}}}, ToolApplyPatch, "", []string{"a.go", "b.go"}},
		{"an MCP call", Item{Type: ItemMCPToolCall, Server: "docs", Tool: "search"}, "mcp__docs__search", "", []string{}},
		{"a web search", Item{Type: ItemWebSearch}, ToolWebSearch, "", []string{}},
		{"a message", Item{Type: ItemAgentMessage, Text: "OK"}, "", "", []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.tool, tt.item.ToolName())
			if tt.item.Type == ItemCommandExecution {
				assert.Equal(t, tt.text, tt.item.CommandText())
			}
			assert.Equal(t, tt.paths, tt.item.Paths())
		})
	}

	t.Run("the text of a user", func(t *testing.T) {
		it := Item{Type: ItemUserMessage, Content: []UserInput{{Type: "text", Text: "one"}, {Type: "image"}, {Type: "text", Text: "two"}}}
		assert.Equal(t, "one\ntwo", it.UserText())
	})
	t.Run("a text input sends empty text elements", func(t *testing.T) {
		data, err := json.Marshal(TextInput("hi"))
		require.NoError(t, err)
		assert.JSONEq(t, `[{"type":"text","text":"hi","text_elements":[]}]`, string(data))
	})
	t.Run("an input made by hand sends no null", func(t *testing.T) {
		data, err := json.Marshal(UserInput{Type: "text", Text: "hi"})
		require.NoError(t, err)
		assert.JSONEq(t, `{"type":"text","text":"hi"}`, string(data))
	})

	t.Run("the content of an item", func(t *testing.T) {
		tests := []struct {
			name string
			in   string
			want UserInputs
		}{
			{"a message of the user", `{"type":"userMessage","id":"u","content":[{"type":"text","text":"hi","text_elements":[]}]}`,
				UserInputs{{Type: "text", Text: "hi", TextElements: []any{}}}},
			{"the reasoning: strings", `{"type":"reasoning","id":"rs","summary":["s"],"content":["thinking","more"]}`, nil},
			{"parts of both kinds", `{"type":"userMessage","content":["x",{"type":"text","text":"y"},7]}`, UserInputs{{Type: "text", Text: "y"}}},
			{"not a list", `{"type":"reasoning","content":"x"}`, nil},
			{"none", `{"type":"agentMessage","text":"OK"}`, nil},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				var it Item
				require.NoError(t, json.Unmarshal([]byte(tt.in), &it))
				assert.Equal(t, tt.want, it.Content)
			})
		}
	})

	t.Run("a turn with the reasoning in its items", func(t *testing.T) {
		var e TurnEvent
		require.NoError(t, json.Unmarshal([]byte(`{"threadId":"th","turn":{"id":"tu","status":"completed","items":[`+
			`{"type":"reasoning","id":"rs","summary":[],"content":["step one"]},{"type":"agentMessage","id":"m","text":"OK"}]}}`), &e))
		require.Len(t, e.Turn.Items, 2)
		assert.Equal(t, "OK", e.Turn.Items[1].Text)
	})
}

func TestThreadStatus(t *testing.T) {
	var s ThreadStatus
	require.NoError(t, json.Unmarshal([]byte(`{"type":"active","activeFlags":["waitingOnApproval"]}`), &s))
	assert.True(t, s.IsActive())
	assert.True(t, s.WaitsHuman())
	assert.False(t, ThreadStatus{Type: ThreadActive}.WaitsHuman())
	assert.False(t, ThreadStatus{Type: ThreadIdle}.IsActive())
}

func TestThreadTokenUsage(t *testing.T) {
	var n TokenUsageUpdated
	require.NoError(t, json.Unmarshal([]byte(`{"threadId":"th","turnId":"tu","tokenUsage":{`+
		`"total":{"totalTokens":29713,"inputTokens":29606,"cachedInputTokens":14080,"cacheWriteInputTokens":0,"outputTokens":107,"reasoningOutputTokens":0},`+
		`"last":{"totalTokens":14937,"inputTokens":14841,"cachedInputTokens":14080,"cacheWriteInputTokens":0,"outputTokens":96,"reasoningOutputTokens":0},`+
		`"modelContextWindow":258400}}`), &n))
	u := n.TokenUsage
	assert.InDelta(t, 2937.0/246400*100, u.ContextUsed(), 1e-9)
	assert.Equal(t, TokenUsage{InputTokens: 29606, CachedInputTokens: 14080, OutputTokens: 107}, u.Total.TokenUsage())
}

// TestContextUsed checks the percent against what the TUI of 0.175.0 showed
// for the same tokens on a stand-in model with model_context_window 100000,
// which the daemon sends as 95000: "65% left (41K used / 95K)", "28% left",
// "100% left".
func TestContextUsed(t *testing.T) {
	usage := func(window, last int) ThreadTokenUsage {
		return ThreadTokenUsage{ModelContextWindow: window, Last: TokenBreakdown{TotalTokens: last}}
	}
	tests := []struct {
		name string
		u    ThreadTokenUsage
		left float64 // as the TUI shows it
		used float64
	}{
		{"41K of 95K", usage(95000, 41000), 65, 29000.0 / 83000 * 100},
		{"72K of 95K, 30K cached", usage(95000, 72000), 28, 60000.0 / 83000 * 100},
		{"under the baseline", usage(95000, 5500), 100, 0},
		{"over the window", usage(95000, 120000), 0, 100},
		{"no window", usage(0, 5), 100, 0},
		{"a window no larger than the baseline", usage(12000, 5000), 0, 100},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.u.ContextUsed()
			assert.InDelta(t, tt.used, got, 1e-9)
			assert.InDelta(t, tt.left, math.Round(100-got), 1e-9)
		})
	}
}

func TestRateLimits(t *testing.T) {
	var n RateLimitsUpdated
	require.NoError(t, json.Unmarshal([]byte(`{"rateLimits":{"limitId":"codex",`+
		`"primary":{"usedPercent":100,"windowDurationMins":300,"resetsAt":1797150000},`+
		`"secondary":{"usedPercent":40,"windowDurationMins":10080,"resetsAt":1797700000}}}`), &n))
	l := n.RateLimits
	require.NotNil(t, l.Primary)
	assert.True(t, l.Primary.IsUsedUp())
	assert.True(t, RateLimitWindow{UsedPercent: 100}.Resets().IsZero(), "no reset time")

	window := func(used float64, resets int64) *RateLimitWindow {
		return &RateLimitWindow{UsedPercent: used, ResetsAt: resets}
	}
	tests := []struct {
		name   string
		limits RateLimitSnapshot
		until  time.Time
		usedUp bool
	}{
		{"only the used up window", l, time.Unix(1797150000, 0), true},
		{"the later of the used up", RateLimitSnapshot{Primary: window(100, 1797150000), Secondary: window(100, 1797700000)}, time.Unix(1797700000, 0), true},
		{"used up, no reset time told", RateLimitSnapshot{Primary: window(100, 0)}, time.Time{}, true},
		{"none used up", RateLimitSnapshot{Primary: window(99, 1797150000)}, time.Time{}, false},
		{"no windows", RateLimitSnapshot{}, time.Time{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			until, usedUp := tt.limits.UsedUpUntil()
			assert.Equal(t, tt.until, until)
			assert.Equal(t, tt.usedUp, usedUp)
		})
	}
}

// TestCommandApproval reads what a request asks for beside the command: with
// the command alone, an input into a terminal and a host pass for it.
func TestCommandApproval(t *testing.T) {
	var a CommandApproval
	require.NoError(t, json.Unmarshal([]byte(`{"itemId":"i","threadId":"t","turnId":"u","startedAtMs":1,"approvalId":"a-2","kind":"writeStdin",`+
		`"command":"python3","networkApprovalContext":{"host":"example.com","protocol":"https"}}`), &a))
	assert.Equal(t, CommandApproval{
		ThreadID: "t", TurnID: "u", ItemID: "i", ApprovalID: "a-2", Kind: CommandStdin, Command: "python3",
		Network: &NetworkAccess{Host: "example.com", Protocol: "https"},
	}, a)

	a = CommandApproval{}
	require.NoError(t, json.Unmarshal([]byte(`{"itemId":"i","kind":"command","approvalId":null,"command":null,"networkApprovalContext":null}`), &a))
	assert.Equal(t, CommandApproval{ItemID: "i", Kind: CommandRun}, a)
}

func TestElicitation(t *testing.T) {
	var e Elicitation
	require.NoError(t, json.Unmarshal([]byte(`{"threadId":"th","turnId":"tu","serverName":"docs","mode":"form",`+
		`"_meta":{"codex_approval_kind":"mcp_tool_call","persist":["session","always"],"tool_name":"search","tool_params":{"q":"x"}},`+
		`"message":"Allow the docs MCP server to run tool \"lookup\"?","requestedSchema":{"type":"object","properties":{}}}`), &e))
	assert.True(t, e.IsToolApproval())
	assert.Equal(t, "mcp__docs__search", e.ToolName(), "_meta before the text")
	assert.JSONEq(t, `{"q":"x"}`, string(e.Meta.ToolParams))

	e.Meta.ToolName = ""
	assert.Equal(t, "mcp__docs__lookup", e.ToolName(), "the text without _meta")
	e.Message = "Fill in the form"
	assert.Equal(t, "mcp__docs", e.ToolName(), "neither names the tool")
	assert.False(t, Elicitation{Mode: ElicitationModeForm}.IsToolApproval(), "a form of the server")
}

func TestPermissionsResponse(t *testing.T) {
	strict := true
	tests := []struct {
		name string
		in   PermissionsResponse
		want string
	}{
		{"nothing granted: an object, not null", PermissionsResponse{}, `{"permissions":{}}`},
		{"granted for the session", PermissionsResponse{Permissions: json.RawMessage(`{"network":{"enabled":true}}`), Scope: PermissionsSession, StrictAutoReview: &strict},
			`{"permissions":{"network":{"enabled":true}},"scope":"session","strictAutoReview":true}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.in)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(data))
		})
	}
}

func TestDeveloperMessage(t *testing.T) {
	data, err := json.Marshal(DeveloperMessage("The code word is AMBER."))
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"message","role":"developer","content":[{"type":"input_text","text":"The code word is AMBER."}]}`, string(data))
}
