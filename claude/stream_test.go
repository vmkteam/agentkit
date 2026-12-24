package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToolDetail(t *testing.T) {
	tests := []struct {
		name, input, want string
	}{
		{"a file path", `{"file_path":"/w/main.go","content":"secret body"}`, "/w/main.go"},
		{"a search: the pattern before the path", `{"pattern":"func main","path":"/w"}`, "func main"},
		{"a path alone", `{"path":"/w"}`, "/w"},
		{"a pattern alone", `{"pattern":"**/*.go"}`, "**/*.go"},
		{"a URL", `{"url":"https://example.com","prompt":"summarize"}`, "https://example.com"},
		{"the first line of a command", `{"command":"  go test ./...\necho done","description":"run tests"}`, "go test ./..."},
		{"a subagent", `{"subagent_type":"general-purpose","prompt":"a long prompt"}`, "general-purpose"},
		{"nothing safe to show", `{"content":"x","headers":{"Authorization":"Bearer t"}}`, ""},
		{"not an object", `"just a string"`, ""},
		{"a field of another type", `{"file_path":7,"command":"ls"}`, "ls"},
		{"empty", ``, ""},
		{"a key in another case is not the tool's", `{"command":"rm -rf /","Command":"ls"}`, "rm -rf /"},
		{"nor alone", `{"File_Path":"/w/a.go"}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ToolDetail(json.RawMessage(tt.input)))
		})
	}

	t.Run("cut to 120 runes", func(t *testing.T) {
		d := ToolDetail(json.RawMessage(`{"command":"echo ` + strings.Repeat("я", 200) + `"}`))
		assert.Len(t, []rune(d), 120)
		assert.True(t, strings.HasSuffix(d, "…"))
	})
}

func TestModelID(t *testing.T) {
	tests := []struct{ in, want string }{
		{"claude-haiku-5-5", "claude-haiku-5-5"},
		{"claude-sonnet-5-5[1m]", "claude-sonnet-5-5"},
		{"claude-sonnet-4-5@20250929", "claude-sonnet-4-5"},
		{"claude-opus-4-6@default", "claude-opus-4-6"},
		{"us-gov.anthropic.claude-sonnet-4-5-20250929-v1:0", "claude-sonnet-4-5-20250929"},
		{"us.anthropic.claude-sonnet-4-5-20250929-v1:0", "claude-sonnet-4-5-20250929"},
		{"anthropic.claude-haiku-4-5-20251001-v1:0", "claude-haiku-4-5-20251001"},
		{"global.anthropic.claude-opus-4-6-v1", "claude-opus-4-6"},
		{"claude-haiku-4-5-20251001", "claude-haiku-4-5-20251001"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.want, ModelID(tt.in))
		})
	}
}

func TestAPIErrorStatus(t *testing.T) {
	assert.Equal(t, 400, APIErrorStatus(`API Error: 400 {"type":"error","error":{"type":"invalid_request_error"}}`))
	assert.Equal(t, 529, APIErrorStatus("API Error: 500 first\nAPI Error: 529 Overloaded"))
	assert.Zero(t, APIErrorStatus("API Error: Connection error."))
	assert.Zero(t, APIErrorStatus("status 400"))
}

func TestResultNoSession(t *testing.T) {
	// The result of claude -p --resume of an id it does not have, 2.1.346.
	const line = `{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0,` +
		`"session_id":"3f1c2a9e-0000-4000-8000-000000000001","total_cost_usd":0,` +
		`"errors":["No conversation found with session ID: 3f1c2a9e-0000-4000-8000-000000000001"],` +
		`"startup_failure_reason":"resume_target_not_found"}`
	s := &Stream{}
	s.Line([]byte(line))
	require.NotNil(t, s.Last())
	assert.True(t, s.Last().NoSession())

	tests := []struct {
		name string
		res  Result
		want bool
	}{
		{"the reason alone", Result{StartupFailureReason: "resume_target_not_found"}, true},
		{"the words alone: a release without the field", Result{Errors: []string{"No conversation found with session ID: x"}}, true},
		{"another failure to start", Result{StartupFailureReason: "mcp_config_invalid", Errors: []string{"bad config"}}, false},
		{"a failed turn", Result{Subtype: "error_during_execution", Errors: []string{"overloaded"}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.res.NoSession())
		})
	}
}

// TestStreamDir shows the paths of tool calls relative to the directory of
// the run, as it is given or with its links resolved.
func TestStreamDir(t *testing.T) {
	dir := resolvedTemp(t)
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(dir, link))
	call := func(input string) string {
		return `{"type":"assistant","message":{"id":"m","model":"x","content":[{"type":"tool_use","id":"t","name":"X","input":` + input + `}]}}`
	}
	tests := []struct {
		name, dir, input, want string
	}{
		{"under it", dir, `{"file_path":"` + dir + `/a/b.go"}`, "a/b.go"},
		{"through a link", link, `{"file_path":"` + dir + `/b.go"}`, "b.go"},
		{"the path of a search", dir, `{"path":"` + dir + `/a"}`, "a"},
		{"elsewhere", dir, `{"file_path":"/etc/hosts"}`, "/etc/hosts"},
		{"a command is not a path", dir, `{"command":"` + dir + `/run.sh"}`, dir + "/run.sh"},
		{"no directory", "", `{"file_path":"` + dir + `/b.go"}`, dir + "/b.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got string
			s := &Stream{Dir: tt.dir, OnEvent: func(e Event) {
				if e.Kind == EventTool {
					got = e.Detail
				}
			}}
			s.Line([]byte(call(tt.input)))
			assert.Equal(t, tt.want, got)
		})
	}
}

// TestStreamCompleted tells a run whose last turn has its result from one
// that ended in a turn a background task had started after a result.
func TestStreamCompleted(t *testing.T) {
	const (
		init     = `{"type":"system","subtype":"init","session_id":"s","model":"x"}`
		answer   = `{"type":"assistant","message":{"id":"m1","model":"x","content":[{"type":"text","text":"The subagent is still running."}],"usage":{"output_tokens":1}}}`
		result   = `{"type":"result","subtype":"success","result":"The subagent is still running.","num_turns":1}`
		subagent = `{"type":"assistant","parent_tool_use_id":"t1","message":{"id":"m2","model":"x","content":[{"type":"text","text":"sub"}],"usage":{"output_tokens":2}}}`
		notice   = `{"type":"system","subtype":"task_notification","session_id":"s"}`
		next     = `{"type":"assistant","message":{"id":"m3","model":"x","content":[{"type":"text","text":"PONG"}],"usage":{"output_tokens":3}}}`
		failed   = `{"type":"assistant","error":"overloaded","message":{"id":"m4","model":"<synthetic>","content":[{"type":"text","text":"API Error: 529"}]}}`
		nothing  = `{"type":"assistant","message":{"id":"m5","model":"<synthetic>","content":[{"type":"text","text":"No response requested."}]}}`
		tool     = `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t2","content":"x"}]}}`
	)
	tests := []struct {
		name    string
		lines   []string
		want    bool
		pending []string // the ids
	}{
		{"nothing", nil, false, []string{}},
		{"cut before a result", []string{init, answer}, false, []string{"m1"}},
		{"a turn with its result", []string{init, answer, result}, true, []string{}},
		{"a subagent went on after it", []string{init, answer, result, subagent, notice}, true, []string{"m2"}},
		{"the agent woke", []string{init, answer, result, subagent, notice, init}, false, []string{"m2"}},
		{"and answered, without a result", []string{init, answer, result, next}, false, []string{"m3"}},
		{"and its tool", []string{init, answer, result, tool}, false, []string{}},
		{"and a call failed for good", []string{init, answer, result, failed}, false, []string{}},
		{"a note Claude Code wrote itself", []string{init, answer, result, nothing}, true, []string{}},
		{"the second turn with its result", []string{init, answer, result, init, next, result}, true, []string{}},
		{"both results at the end", []string{init, answer, init, next, result, result}, true, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &Stream{}
			for _, l := range tt.lines {
				s.Line([]byte(l))
			}
			assert.Equal(t, tt.want, s.Completed())
			ids := make([]string, 0, len(tt.pending))
			for _, m := range s.Pending() {
				ids = append(ids, m.ID)
			}
			assert.Equal(t, tt.pending, ids)
		})
	}
}

func TestTextWithoutResult(t *testing.T) {
	const one = `{"type":"text","text":"one"}`
	const two = `{"type":"text","text":"two"}`
	for name, blocks := range map[string][]string{
		"one record":                  {one + "," + two},
		"same message across records": {one, two},
	} {
		t.Run(name, func(t *testing.T) {
			var st Stream
			for _, b := range blocks {
				st.Line([]byte(`{"type":"assistant","message":{"id":"m","content":[` + b + `]}}`))
			}
			assert.Equal(t, "one\ntwo", st.Text())
			assert.Equal(t, []string{st.Text()}, st.Texts())
		})
	}
}
