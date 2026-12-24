package livetest

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/internal/record"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSanitizer(t *testing.T) {
	s := newSanitizer("/Users/dev", "/Users/dev/tmp/T/", "dev", "devbox.local")
	tests := []struct {
		name, in, want string
	}{
		{"the temp directory before the home it lies in", `{"cwd":"/Users/dev/tmp/T/TestLive/001"}`, `{"cwd":"$TMPDIR/TestLive/001"}`},
		{"the home directory", `"path":"/Users/dev/.claude/plugins/x"`, `"path":"$HOME/.claude/plugins/x"`},
		{"the host, long and short", "devbox.local and devbox", "host and host"},
		{"the user as a whole word", "user dev, not developer or /devices", "user user, not developer or /devices"},
		{"nothing of the machine", `{"type":"result","result":"OK"}`, `{"type":"result","result":"OK"}`},
		{"a request id of DeepSeek", "Insufficient Balance (request_id: 29db7bfc-45aa-4eb2-ad40-8ab342547303)",
			"Insufficient Balance (request_id: 0)"},
		{"a request id of OpenAI", "cf-ray: a1, request id: req_e5665a98f24a47e7a12598dcb1b46a2b)", "cf-ray: a1, request id: req_0)"},
		{"the request id of an answer of Anthropic", `{"type":"assistant","request_id":"req_011Cx0aBcDeFgHiJkLmNoPqR"}`,
			`{"type":"assistant","request_id":"req_0"}`},
		{"the response id of OpenAI, not the harness's own request id",
			`{"request_id":"c79e23d7-b7f5-4f36-9602-3d7e6c7f5b60","response_id":"resp_0a88b9a2cd64478e016b28fc9da4d087"}`,
			`{"request_id":"c79e23d7-b7f5-4f36-9602-3d7e6c7f5b60","response_id":"resp_0"}`},
		{"the signature of a thinking block", `{"thinking":"hm","signature":"CAQSwQwKEAgkGAI4AUIIdGhpbmtpbmcSDGKOAjQL+/=="}`,
			`{"thinking":"hm","signature":"0"}`},
		{"the city in a Cloudflare ray", "url: wss://api.example.com, cf-ray: a67cd7eb1c4eb1fb-AMS, request id: r1",
			"url: wss://api.example.com, cf-ray: a67cd7eb1c4eb1fb-XXX, request id: r1"},
		{"a path escaped into a file name", `"output_file":"/tmp/claude-501/-Users-dev-tmp-T-TestLive-001/tasks/a.output"`,
			`"output_file":"/tmp/claude-501/-TMPDIR-TestLive-001/tasks/a.output"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, s.String(tt.in))
		})
	}

	t.Run("a path resolved through a symlink", func(t *testing.T) {
		target := t.TempDir()
		link := filepath.Join(t.TempDir(), "link")
		require.NoError(t, os.Symlink(target, link))
		resolved, err := filepath.EvalSymlinks(link)
		require.NoError(t, err)

		s := newSanitizer("", link, "", "")
		assert.Equal(t, "$TMPDIR/x and $TMPDIR/y", s.String(link+"/x and "+resolved+"/y"))
	})

	t.Run("Lines keeps the line ends and runs Line first", func(t *testing.T) {
		s := newSanitizer("/Users/dev", "", "", "")
		s.Line = func(line []byte) []byte { return append([]byte("> "), line...) }
		assert.Equal(t, "> a\n> $HOME/b\n> tail", string(s.Lines([]byte("a\n/Users/dev/b\ntail"))))
	})
}

func TestClaudeLine(t *testing.T) {
	config := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(config, "skills", "my-skill"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(config, "commands"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(config, "commands", "my-command.md"), nil, 0o600))
	cut := ClaudeLine(config, "agentkit")

	t.Run("keeps what every machine has", func(t *testing.T) {
		in := `{"type":"system","subtype":"init","session_id":"s1",` +
			`"tools":["Bash","Read","mcp__agentkit__secret_word","mcp__private__tool"],` +
			`"mcp_servers":[{"name":"agentkit","status":"connected"},{"name":"private","status":"failed"}],` +
			`"skills":["simplify","my-skill","plugin:skill"],` +
			`"slash_commands":["clear","my-command","plugin:command"],` +
			`"agents":["Explore","Plan"],` +
			`"plugins":[{"name":"own","path":"/Users/dev/.claude/plugins/own"},{"name":"core","path":"builtin"}]}`

		var got struct {
			SessionID     string           `json:"session_id"`
			Tools         []string         `json:"tools"`
			MCPServers    []map[string]any `json:"mcp_servers"`
			Skills        []string         `json:"skills"`
			SlashCommands []string         `json:"slash_commands"`
			Agents        []string         `json:"agents"`
			Plugins       []map[string]any `json:"plugins"`
		}
		require.NoError(t, json.Unmarshal(cut([]byte(in)), &got))
		assert.Equal(t, "s1", got.SessionID)
		assert.Equal(t, []string{"Bash", "Read", "mcp__agentkit__secret_word"}, got.Tools)
		assert.Equal(t, []map[string]any{{"name": "agentkit", "status": "connected"}}, got.MCPServers)
		assert.Equal(t, []string{"simplify"}, got.Skills)
		assert.Equal(t, []string{"clear"}, got.SlashCommands)
		assert.Equal(t, []string{"Explore", "Plan"}, got.Agents)
		assert.Equal(t, []map[string]any{{"name": "core", "path": "builtin"}}, got.Plugins)
	})

	t.Run("the result loses when the login expires", func(t *testing.T) {
		got := cut([]byte(`{"type":"result","total_cost_usd":0.0012527500000000002,"credential_expires_at":"2026-12-27T09:00:38.954Z","result":"<OK>"}`))
		assert.JSONEq(t, `{"type":"result","total_cost_usd":0.0012527500000000002,"result":"<OK>"}`, string(got))
		assert.Contains(t, string(got), "0.0012527500000000002", "numbers stay as written")
		assert.Contains(t, string(got), "<OK>", "no HTML escaping")
	})

	t.Run("the rate limit keeps the state of the window and its end", func(t *testing.T) {
		got := cut([]byte(`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1796920200,` +
			`"rateLimitType":"five_hour","overageStatus":"rejected","overageDisabledReason":"out_of_credits",` +
			`"isUsingOverage":false,"unifiedWindows":{"five_hour":{"utilization":0.58}}},"session_id":"s1"}`))
		assert.JSONEq(t, `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1796920200,`+
			`"rateLimitType":"five_hour"},"session_id":"s1"}`, string(got))
	})

	t.Run("a list of another form goes whole, its items not known", func(t *testing.T) {
		got := cut([]byte(`{"type":"system","subtype":"init","plugins":"own /Users/dev/.claude/plugins/own","tools":["Read","a&b"]}`))
		assert.JSONEq(t, `{"type":"system","subtype":"init","tools":["Read","a&b"]}`, string(got))
		assert.Contains(t, string(got), "a&b", "no HTML escaping in a cut list")
	})

	t.Run("a rate limit it cannot read is dropped", func(t *testing.T) {
		assert.Nil(t, cut([]byte(`{"type":"rate_limit_event","rate_limit_info":"five_hour 58%"}`)))
	})

	t.Run("other lines pass as they are", func(t *testing.T) {
		for _, line := range []string{
			`{"type":"assistant","message":{"content":[{"type":"text","text":"init"}]}}`,
			`{"type":"system","subtype":"api_retry"}`,
			`{"type":"result","result":"OK"}`,
			`not json "init"`,
		} {
			assert.Equal(t, line, string(cut([]byte(line))))
		}
	})
}

// sendResponse posts body to path of the stand-in at base, with token if
// any, and gives the answer, its body read.
func sendResponse(t *testing.T, base, token, path, body string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+path, strings.NewReader(body))
	require.NoError(t, err)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	return resp, string(out)
}

// complete is the answer of q to a chat completion of body, which must be
// streamed.
func complete(t *testing.T, q *LLM, body string) string {
	t.Helper()
	resp, out := sendResponse(t, q.URL, q.Token, "/chat/completions", body)
	require.Equal(t, http.StatusOK, resp.StatusCode, out)

	return out
}

// toolCall is the tool call of an answer: its name and arguments.
func toolCall(t *testing.T, answer string) (string, map[string]any) {
	t.Helper()
	first, _, _ := strings.Cut(strings.TrimPrefix(answer, "data: "), "\n\n")
	var chunk struct {
		Choices []struct {
			Delta struct {
				ToolCalls []chatToolCall `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
	}
	require.NoError(t, json.Unmarshal([]byte(first), &chunk), first)
	require.Len(t, chunk.Choices, 1)
	require.Len(t, chunk.Choices[0].Delta.ToolCalls, 1, first)
	c := chunk.Choices[0].Delta.ToolCalls[0]
	assert.NotEmpty(t, c.ID)
	var args map[string]any
	require.NoError(t, json.Unmarshal([]byte(c.Function.Arguments), &args))

	return c.Function.Name, args
}

func TestLLM(t *testing.T) {
	m := NewLLM(t)
	post := func(t *testing.T, token, path string) (int, string) {
		t.Helper()
		resp, out := sendResponse(t, m.URL, token, path, `{"stream":true}`)

		return resp.StatusCode, out
	}

	t.Run("a completion streams the word, the end and the usage", func(t *testing.T) {
		code, body := post(t, m.Token, "/chat/completions")
		require.Equal(t, http.StatusOK, code)
		events := strings.Split(strings.TrimSpace(body), "\n\n")
		require.Len(t, events, 4)
		assert.Contains(t, events[0], `"content":"`+m.Word+`"`)
		assert.Contains(t, events[1], `"finish_reason":"stop"`)
		assert.Contains(t, events[2], `"prompt_tokens":11`)
		assert.Equal(t, "data: [DONE]", events[3])
	})

	t.Run("a response streams named events, the usage last", func(t *testing.T) {
		code, body := post(t, m.Token, "/responses")
		require.Equal(t, http.StatusOK, code)
		events := strings.Split(strings.TrimSpace(body), "\n\n")
		require.Len(t, events, 5)
		for _, e := range events {
			name, data, ok := strings.Cut(e, "\ndata: ")
			require.True(t, ok, e)
			var v struct {
				Type string `json:"type"`
			}
			require.NoError(t, json.Unmarshal([]byte(data), &v), data)
			assert.Equal(t, "event: "+v.Type, name)
		}
		assert.True(t, strings.HasPrefix(events[0], "event: response.created\ndata: {"), events[0])
		assert.Contains(t, events[2], `"delta":"`+m.Word+`"`)
		assert.Contains(t, events[4], `"input_tokens":11`)
		assert.Contains(t, events[4], `"total_tokens":13`)
		assert.JSONEq(t, `{"stream":true}`, m.Asked())
	})

	t.Run("a usage set, zero too, goes to both", func(t *testing.T) {
		calls := m.Calls()
		m.SetUsage(Usage{Input: 40000, Cached: 30000, Output: 1000})
		_, body := post(t, m.Token, "/responses")
		assert.Contains(t, body, `"cached_tokens":30000`)
		assert.Contains(t, body, `"total_tokens":41000`)
		_, body = post(t, m.Token, "/chat/completions")
		assert.Contains(t, body, `"prompt_tokens":40000`)
		assert.Contains(t, body, `"cached_tokens":30000`)

		m.SetUsage(Usage{})
		_, body = post(t, m.Token, "/responses")
		assert.Contains(t, body, `"total_tokens":0`)
		assert.Equal(t, calls+3, m.Calls())
	})

	t.Run("queued tool calls answer the completions that offer tools, one after another", func(t *testing.T) {
		q := NewLLM(t)
		q.Call(ToolCall{Name: "shell", Args: map[string]any{"command": "echo a&b"}}, ToolCall{Name: "read", Args: map[string]any{"path": "a.txt"}})
		const tools = `"tools":[{"type":"function","function":{"name":"shell"}},{"type":"function","function":{"name":"read"}}]`

		answer := complete(t, q, `{"messages":[{"role":"system","content":"title"},{"role":"user","content":"hi"}]}`)
		assert.Contains(t, answer, q.Word, "no tools offered, the word: a title")
		assert.Empty(t, q.Offered())
		answer = complete(t, q, `{"messages":[{"role":"user","content":"hi"}],`+tools+`}`)
		name, args := toolCall(t, answer)
		assert.Equal(t, "shell", name)
		assert.Equal(t, map[string]any{"command": "echo a&b"}, args)
		assert.Contains(t, answer, `"finish_reason":"tool_calls"`)
		assert.Contains(t, answer, `"prompt_tokens":11`)
		assert.Equal(t, []string{"shell", "read"}, q.Offered())

		answer = complete(t, q, `{"messages":[{"role":"user","content":"hi"},{"role":"tool","content":"denied: no"}],`+tools+`}`)
		name, _ = toolCall(t, answer)
		assert.Equal(t, "read", name, "after a result, the next call")
		answer = complete(t, q, `{"messages":[{"role":"tool","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}],`+tools+`}`)
		assert.Contains(t, answer, q.Word, "the queue is empty")
		assert.Equal(t, []string{"denied: no", "a\nb"}, q.Results())
	})

	t.Run("queued failures answer the completions that offer tools first", func(t *testing.T) {
		q := NewLLM(t)
		q.Fail(Failure{Status: http.StatusTooManyRequests, Message: "slow down"}, Failure{Status: http.StatusServiceUnavailable, Message: "overloaded"})
		q.Call(ToolCall{Name: "shell", Args: map[string]any{"command": "true"}})
		const tools = `"tools":[{"type":"function","function":{"name":"shell"}}]`

		answer := complete(t, q, `{"messages":[{"role":"user","content":"title"}]}`)
		assert.Contains(t, answer, q.Word, "a title is not failed")
		for _, want := range []struct {
			status int
			after  string
			body   string
		}{
			{http.StatusTooManyRequests, "1", "slow down"},
			{http.StatusServiceUnavailable, "", "overloaded"},
		} {
			resp, body := sendResponse(t, q.URL, q.Token, "/chat/completions", `{"messages":[{"role":"user","content":"hi"}],`+tools+`}`)
			assert.Equal(t, want.status, resp.StatusCode)
			assert.Equal(t, want.after, resp.Header.Get("Retry-After"))
			assert.JSONEq(t, `{"error":{"message":"`+want.body+`","type":"server_error"}}`, body)
		}
		name, _ := toolCall(t, complete(t, q, `{"messages":[{"role":"user","content":"hi"}],`+tools+`}`))
		assert.Equal(t, "shell", name, "the call after the failures")
	})

	t.Run("no token, no answer", func(t *testing.T) {
		code, _ := post(t, "", "/chat/completions")
		assert.Equal(t, http.StatusUnauthorized, code)
		assert.Equal(t, 1, m.Unauthorized())
	})

	t.Run("another path is not found", func(t *testing.T) {
		code, _ := post(t, m.Token, "/embeddings")
		assert.Equal(t, http.StatusNotFound, code)
	})
}

func TestMCP(t *testing.T) {
	m := NewMCP(t)
	call := func(t *testing.T, token, body string) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, m.URL, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)

		return resp.StatusCode, out
	}

	t.Run("initialize answers with the client's protocol version", func(t *testing.T) {
		code, out := call(t, m.Token, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, "2025-11-25", out["result"].(map[string]any)["protocolVersion"])
	})

	t.Run("a notification is accepted", func(t *testing.T) {
		code, _ := call(t, m.Token, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		assert.Equal(t, http.StatusAccepted, code)
	})

	t.Run("tools/list names the tool", func(t *testing.T) {
		_, out := call(t, m.Token, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
		tools := out["result"].(map[string]any)["tools"].([]any)
		require.Len(t, tools, 1)
		assert.Equal(t, MCPTool, tools[0].(map[string]any)["name"])
	})

	t.Run("tools/call answers the word", func(t *testing.T) {
		_, out := call(t, m.Token, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"secret_word","arguments":{}}}`)
		content := out["result"].(map[string]any)["content"].([]any)
		assert.Equal(t, m.Word, content[0].(map[string]any)["text"])
		assert.Equal(t, 1, m.ToolCalls())
	})

	t.Run("an unknown method is an error", func(t *testing.T) {
		_, out := call(t, m.Token, `{"jsonrpc":"2.0","id":4,"method":"resources/list"}`)
		assert.InDelta(t, -32601, out["error"].(map[string]any)["code"], 0)
	})

	t.Run("no token, no answer", func(t *testing.T) {
		code, _ := call(t, "", `{"jsonrpc":"2.0","id":5,"method":"tools/list"}`)
		assert.Equal(t, http.StatusUnauthorized, code)
		code, _ = call(t, "wrong", `{"jsonrpc":"2.0","id":6,"method":"tools/list"}`)
		assert.Equal(t, http.StatusUnauthorized, code)
		assert.Equal(t, 2, m.Unauthorized())
	})
}

func TestRecorder(t *testing.T) {
	dir := t.TempDir()
	s := newSanitizer("/Users/dev", "", "", "")
	meta := record.Meta{Version: "1.2.3", Args: []string{"-p", "/Users/dev/x"}, Exit: 1, Stderr: "error in /Users/dev"}

	t.Run("the caller's arguments stay as they were", func(t *testing.T) {
		t.Setenv("AGENTKIT_RECORD", "1")
		args := []string{"/Users/dev/x"}
		NewRecorder(dir, "1.2.3", s).Save(t, "args", nil, record.Meta{Args: args})
		assert.Equal(t, []string{"/Users/dev/x"}, args)
	})

	t.Run("does nothing unless asked", func(t *testing.T) {
		t.Setenv("AGENTKIT_RECORD", "")
		NewRecorder(dir, "1.2.3", s).Save(t, "off", []byte("{}\n"), meta)
		assert.NoFileExists(t, filepath.Join(dir, "1.2.3", "off.jsonl"))
	})

	t.Run("writes the sanitized output and meta", func(t *testing.T) {
		t.Setenv("AGENTKIT_RECORD", "1")
		NewRecorder(dir, "1.2.3", s).Save(t, "exec-ok", []byte(`{"cwd":"/Users/dev/w"}`+"\n"), meta)

		out, err := os.ReadFile(filepath.Join(dir, "1.2.3", "exec-ok.jsonl"))
		require.NoError(t, err)
		assert.JSONEq(t, `{"cwd":"$HOME/w"}`, string(out))

		data, err := os.ReadFile(filepath.Join(dir, "1.2.3", "exec-ok.meta.json"))
		require.NoError(t, err)
		var got record.Meta
		require.NoError(t, json.Unmarshal(data, &got))
		assert.Equal(t, record.Meta{Version: "1.2.3", Args: []string{"-p", "$HOME/x"}, Exit: 1, Stderr: "error in $HOME"}, got)
	})

	t.Run("a file by its path, sanitized", func(t *testing.T) {
		t.Setenv("AGENTKIT_RECORD", "1")
		NewRecorder(dir, "1.2.3", s).SaveFile(t, filepath.Join("hook", "Stop.json"), []byte(`{"cwd":"/Users/dev/w"}`+"\n"))
		out, err := os.ReadFile(filepath.Join(dir, "1.2.3", "hook", "Stop.json"))
		require.NoError(t, err)
		assert.JSONEq(t, `{"cwd":"$HOME/w"}`, string(out))
	})

	t.Run("a file the sanitizer drops whole fails the test", func(t *testing.T) {
		t.Setenv("AGENTKIT_RECORD", "1")
		drop := newSanitizer("/Users/dev", "", "", "")
		drop.Line = func([]byte) []byte { return nil }
		ft := &fatalT{TB: t}
		NewRecorder(dir, "1.2.3", drop).SaveFile(ft, "dropped.json", []byte("{}\n"))
		assert.True(t, ft.failed)
		assert.NoFileExists(t, filepath.Join(dir, "1.2.3", "dropped.json"))
	})
}

// fatalT records a Fatalf and goes on: the recorder fails the test it is
// given, and this test checks that it does.
type fatalT struct {
	testing.TB
	failed bool
}

func (f *fatalT) Fatalf(string, ...any) { f.failed = true }

func TestModel(t *testing.T) {
	t.Setenv("AGENTKIT_OPENCODE_MODEL", "")
	assert.Equal(t, "opencode/deepseek-v4.1-flash-free", Model("opencode"))
	t.Setenv("AGENTKIT_CLAUDE_MODEL", "")
	assert.Equal(t, "claude-haiku-5-5", Model("claude"))
	t.Setenv("AGENTKIT_CLAUDE_MODEL", "claude-sonnet-5-5")
	assert.Equal(t, "claude-sonnet-5-5", Model("claude"))
}

func TestClaudeTranscriptLine(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"the account is no line of a record", `{"type":"session-owner","accountUuid":"a","organizationUuid":"o","sessionId":"s"}`, ""},
		{"an attachment of the session's context is not either", `{"type":"attachment","attachment":{"type":"session_context","context":{"userEmail":"x"}},"uuid":"u"}`, ""},
		{"a queued prompt stays",
			`{"type":"attachment","attachment":{"type":"queued_command","prompt":"hi","origin":{"kind":"human"}},"uuid":"u","userType":"external","entrypoint":"sdk-cli"}`,
			`{"attachment":{"type":"queued_command","prompt":"hi","origin":{"kind":"human"}},"type":"attachment","uuid":"u"}`},
		{"a user line: its turn, not the machine's",
			`{"type":"user","uuid":"u","promptId":"p","turnOrigin":"sdk","message":{"role":"user","content":"Say OK"},"gitBranch":"main","userType":"external","sessionId":"s"}`,
			`{"message":{"content":"Say OK","role":"user"},"promptId":"p","sessionId":"s","turnOrigin":"sdk","type":"user","uuid":"u"}`},
		{"an answer: no thinking, no request id, the usage the parser reads",
			`{"type":"assistant","uuid":"u","requestId":"req_1","message":{"id":"msg_1","model":"m","role":"assistant","container":null,` +
				`"content":[{"type":"thinking","thinking":"hm","signature":"sig"},{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"a"},"caller":{"type":"direct"}}],` +
				`"stop_reason":"tool_use","usage":{"input_tokens":2,"output_tokens":3,"service_tier":"standard","inference_geo":"global"}}}`,
			`{"message":{"content":[{"id":"t1","input":{"file_path":"a"},"name":"Read","type":"tool_use"}],"id":"msg_1","model":"m","role":"assistant",` +
				`"stop_reason":"tool_use","usage":{"input_tokens":2,"output_tokens":3}},"type":"assistant","uuid":"u"}`},
		{"the end of a turn", `{"type":"system","subtype":"turn_duration","durationMs":1476,"messageCount":2,"budgetTokens":9,"uuid":"u","sessionId":"s"}`,
			`{"durationMs":1476,"sessionId":"s","subtype":"turn_duration","type":"system","uuid":"u"}`},
		{"no other system line: it may name the machine's hooks", `{"type":"system","subtype":"stop_hook_summary","hookInfos":[{"command":"/x"}]}`, ""},
		{"a failed call and a person's prompt",
			`{"type":"assistant","error":"model_not_found","isApiErrorMessage":true,"apiErrorStatus":404,"apiErrorType":"not_found_error","requestId":"r",` +
				`"message":{"model":"<synthetic>","role":"assistant","content":[{"type":"text","text":"x"}]}}`,
			`{"apiErrorStatus":404,"apiErrorType":"not_found_error","error":"model_not_found","isApiErrorMessage":true,` +
				`"message":{"content":[{"text":"x","type":"text"}],"model":"<synthetic>","role":"assistant"},"type":"assistant"}`},
		{"a meta line: the output of a command, a reminder", `{"type":"user","isMeta":true,"message":{"role":"user","content":"skills: own"}}`, ""},
		{"a message that is not an object", `{"type":"user","message":"hi"}`, ""},
		{"content of another form", `{"type":"assistant","message":{"role":"assistant","content":7}}`, ""},
		{"usage of another form goes alone", `{"type":"assistant","message":{"role":"assistant","content":"a & <b>","usage":"x"}}`,
			`{"message":{"content":"a & <b>","role":"assistant"},"type":"assistant"}`},
		{"not JSON", `{cut`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClaudeTranscriptLine([]byte(tt.in))
			if tt.want == "" {
				assert.Nil(t, got)

				return
			}
			assert.JSONEq(t, tt.want, string(got))
			assert.NotContains(t, string(got), `\u00`, "no HTML escapes")
		})
	}

	t.Run("a dropped line leaves no empty line in the record", func(t *testing.T) {
		s := newSanitizer("/home/u", "/tmp", "", "")
		s.Line = ClaudeTranscriptLine
		out := s.Lines([]byte(`{"type":"cost-state","totalCostUSD":1}` + "\n" + `{"type":"queue-operation","operation":"dequeue","sessionId":"s"}` + "\n"))
		assert.JSONEq(t, `{"operation":"dequeue","sessionId":"s","type":"queue-operation"}`, string(out))
	})
}

func TestClaudeStatusLine(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"before the first answer: as it came",
			`{"session_id":"s","model":{"id":"m"},"context_window":{"used_percentage":null},"workspace":{"current_dir":"/d","project_dir":"/d","added_dirs":[]}}`,
			`{"session_id":"s","model":{"id":"m"},"context_window":{"used_percentage":null},"workspace":{"current_dir":"/d","project_dir":"/d","added_dirs":[]}}`},
		{"the account's limits are made up, a window not known goes",
			`{"session_id":"s","rate_limits":{"five_hour":{"used_percentage":12,"resets_at":1797130800},"seven_day":{"used_percentage":37,"resets_at":1797314400},"spend_limit":{"used_usd":3}}}`,
			`{"session_id":"s","rate_limits":{"five_hour":{"used_percentage":23.5,"resets_at":1738425600},"seven_day":{"used_percentage":100,"resets_at":1738857600}}}`},
		{"the repository, the pull request and fields not known go",
			`{"session_id":"s","workspace":{"current_dir":"/d","repo":{"owner":"o","name":"n"}},"pr":{"number":1},"scratchpad_dir":"/x","account":{"email":"e"}}`,
			`{"session_id":"s","workspace":{"current_dir":"/d"}}`},
		{"a workspace that is not an object", `{"session_id":"s","workspace":"/d"}`, ""},
		{"limits that are not an object", `{"session_id":"s","rate_limits":[1]}`, ""},
		{"not JSON", `{cut`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClaudeStatusLine([]byte(tt.in))
			if tt.want == "" {
				assert.Nil(t, got)

				return
			}
			assert.JSONEq(t, tt.want, string(got))
		})
	}
}

func TestClaudeHookLine(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"the summary of /compact goes, the order of the keys stays",
			`{"session_id":"s","hook_event_name":"PostCompact","compact_summary":"<summary>\nthe user \"x\" asked\n</summary>","trigger":"manual"}`,
			`{"session_id":"s","hook_event_name":"PostCompact","compact_summary":"<summary>\nA summary of the conversation the record does not keep.\n</summary>","trigger":"manual"}`},
		{"another input as it came", `{"session_id":"s","prompt":"compact_summary"}`, `{"session_id":"s","prompt":"compact_summary"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClaudeHookLine([]byte(tt.in))
			assert.Equal(t, tt.want, string(got))
			assert.True(t, json.Valid(got))
		})
	}
}

func TestCodexAppServerLine(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"the installation and the host of remote control",
			`{"server":{"method":"remoteControl/status/changed","params":{"status":"disabled","serverName":"devbox.local","installationId":"9b1d7a3e-0c4f-4e8a-9a51-3f2b6c7d8e90","environmentId":null}}}`,
			`{"server":{"method":"remoteControl/status/changed","params":{"status":"disabled","serverName":"host","installationId":"00000000-0000-0000-0000-000000000000","environmentId":null}}}`},
		{"the terminal in the user agent",
			`{"server":{"id":1,"result":{"userAgent":"agentkit/0.175.0 (Mac OS 26.1.0; arm64) iTerm.app/3.6.2 (agentkit; 0.1.0)","platformOs":"macos"}}}`,
			`{"server":{"id":1,"result":{"userAgent":"agentkit/0.175.0 (Mac OS 26.1.0; arm64) xterm-256color (agentkit; 0.1.0)","platformOs":"macos"}}}`},
		{"the limits and the plan",
			`{"rateLimits":{"primary":{"usedPercent":3.5,"windowDurationMins":300,"resetsAt":1797160794},"credits":{"balance":"12.40"},"planType":"pro"}}`,
			`{"rateLimits":{"primary":{"usedPercent":25,"windowDurationMins":300,"resetsAt":1800000000},"credits":{"balance":"0"},"planType":"plus"}}`},
		{"the MCP server of an elicitation stays",
			`{"server":{"method":"mcpServer/elicitation/request","id":3,"params":{"serverName":"live","mode":"form"}}}`,
			`{"server":{"method":"mcpServer/elicitation/request","id":3,"params":{"serverName":"live","mode":"form"}}}`},
		{"remote control with the keys in another order",
			`{"server":{"method":"remoteControl/status/changed","params":{"serverName":"devbox.local","status":"disabled"}}}`,
			`{"server":{"method":"remoteControl/status/changed","params":{"serverName":"host","status":"disabled"}}}`},
		{"an account", `{"account":{"type":"chatgpt","email":"someone@example.org"}}`, `{"account":{"type":"chatgpt","email":"user@example.com"}}`},
		{"the ids of an account",
			`{"accountId":"acc-1","chatgptAccountId":"c-2","userId":"user-3","workspaceId":"ws-4"}`,
			`{"accountId":"00000000-0000-0000-0000-000000000000","chatgptAccountId":"00000000-0000-0000-0000-000000000000",` +
				`"userId":"00000000-0000-0000-0000-000000000000","workspaceId":"00000000-0000-0000-0000-000000000000"}`},
		{"nothing of the account", `{"client":{"id":2,"method":"thread/start","params":{"cwd":"/x"}}}`, `{"client":{"id":2,"method":"thread/start","params":{"cwd":"/x"}}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, string(CodexAppServerLine([]byte(tt.in))))
		})
	}
}

func TestOpencodeServiceLine(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"the machine in the info",
			`{"call":{"method":"GET","path":"/api/info"},"status":200,"answer":{"version":"2.5.1","pid":7,"hostname":"devbox.local","urls":["http://127.0.0.1:4096"]}}`,
			`{"call":{"method":"GET","path":"/api/info"},"status":200,"answer":{"version":"2.5.1","pid":7,"hostname":"host","urls":["http://127.0.0.1:4096"]}}`},
		{"the key of a provider",
			`{"answer":{"data":[{"id":"m","settings":{"apiKey":"sk-123","baseURL":"https://api.example.com"}}]}}`,
			`{"answer":{"data":[{"id":"m","settings":{"apiKey":"key","baseURL":"https://api.example.com"}}]}}`},
		{"a secret by any name and case",
			`{"answer":{"data":[{"options":{"API_KEY":"a","api_key":"b","Authorization":"Bearer c","refresh_token":"d","password":"e","tokens":{"input":1}}}]}}`,
			`{"answer":{"data":[{"options":{"API_KEY":"key","api_key":"key","Authorization":"key","refresh_token":"key","password":"key","tokens":{"input":1}}}]}}`},
		{"an event as it is",
			`{"event":{"type":"session.text.ended","data":{"sessionID":"ses_1","text":"the hostname is not a field here"}}}`,
			`{"event":{"type":"session.text.ended","data":{"sessionID":"ses_1","text":"the hostname is not a field here"}}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, string(OpencodeServiceLine([]byte(tt.in))))
		})
	}
}
