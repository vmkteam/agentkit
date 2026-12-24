package codex

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/codex/codextest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHookRecords reads the input of every hook a live run recorded and
// checks it by what the event is about; the records hold each event.
func TestHookRecords(t *testing.T) {
	names := codextest.Files("hook")
	seen := make(map[HookEvent]bool)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			data, err := codextest.ReadFile("hook/" + name)
			require.NoError(t, err)
			in, err := ReadHook(bytes.NewReader(data))
			require.NoError(t, err)

			event, part, _ := strings.Cut(strings.TrimSuffix(name, ".json"), "-")
			assert.Equal(t, HookEvent(event), in.Event)
			assert.Contains(t, HookEvents(), in.Event)
			seen[in.Event] = true
			assert.NotEmpty(t, in.SessionID)
			assert.NotEmpty(t, in.TranscriptPath)
			assert.NotEmpty(t, in.Cwd)
			assert.JSONEq(t, string(data), string(in.Raw))
			if in.Event != HookSessionEnd {
				assert.NotEmpty(t, in.Model)
			}
			if in.Event != HookSessionStart && in.Event != HookSessionEnd {
				assert.NotEmpty(t, in.TurnID, "a turn's event")
			}

			checkHookRecord(t, in, part)
		})
	}
	assert.Len(t, seen, len(HookEvents()), "a record of each event")
}

// checkHookRecord checks the fields of the event of a record; part is what
// its name has after the event: the tool, the source, a subagent's.
func checkHookRecord(t *testing.T, in HookInput, part string) {
	t.Helper()
	switch in.Event {
	case HookPreToolUse, HookPostToolUse, HookPermissionRequest:
		assert.Equal(t, part, in.ToolName)
		assert.NotEmpty(t, in.ToolInput)
		if in.ToolName == ToolApplyPatch {
			assert.Contains(t, string(in.ToolInput), `"command":"*** Begin Patch`, "the patch is the command")
		}
		if in.Event != HookPermissionRequest {
			assert.NotEmpty(t, in.ToolUseID)
		}
		if in.Event == HookPostToolUse {
			assert.NotEmpty(t, in.ToolResponse)
		}
	case HookPreModelRequest, HookPostModelRequest:
		assert.Equal(t, "sampling", in.Kind)
		assert.NotEmpty(t, in.ThreadID)
		assert.NotEmpty(t, in.RequestID)
		assert.Equal(t, 1, in.AttemptNumber)
		assert.Equal(t, part == "subagent", in.AgentID != "", "a subagent's request")
		if in.Event == HookPostModelRequest {
			assert.Equal(t, "completed", in.Status)
			assert.JSONEq(t, "null", string(in.Error))
			assert.NotEmpty(t, in.ResponseID)
			require.NotNil(t, in.TokenUsage)
			assert.Positive(t, in.TokenUsage.InputTokens)
		}
	case HookSubagentStart, HookSubagentStop:
		assert.NotEmpty(t, in.AgentID)
		assert.Equal(t, "default", in.AgentType)
		if in.Event == HookSubagentStop {
			assert.NotEmpty(t, in.AgentTranscriptPath)
			assert.Contains(t, in.LastAssistantMessage, "4")
		}
	case HookPreCompact, HookPostCompact:
		assert.Equal(t, "auto", in.Trigger)
	case HookSessionStart:
		assert.Equal(t, part, in.Source)
	case HookSessionEnd:
		assert.Equal(t, "other", in.Reason)
	case HookUserPromptSubmit:
		assert.NotEmpty(t, in.Prompt)
	case HookStop:
		assert.Contains(t, in.LastAssistantMessage, "DONE")
		assert.False(t, in.StopHookActive)
	case HookInterrupt:
		assert.NotEmpty(t, in.PermissionMode)
	}
}

func TestReadHook(t *testing.T) {
	t.Run("a field of another type, one of a later version", func(t *testing.T) {
		in, err := ReadHook(strings.NewReader(`{"hook_event_name":"PostModelRequest","attempt_number":"x","status":"failed",` +
			`"error":{"message":"overloaded"},"token_usage":null,"new_field":1}`))
		require.NoError(t, err)
		assert.Equal(t, HookPostModelRequest, in.Event)
		assert.Zero(t, in.AttemptNumber)
		assert.JSONEq(t, `{"message":"overloaded"}`, string(in.Error))
		assert.Nil(t, in.TokenUsage)
		assert.Contains(t, string(in.Raw), "new_field")
	})

	t.Run("a transcript of null is none", func(t *testing.T) {
		in, err := ReadHook(strings.NewReader(`{"hook_event_name":"Stop","transcript_path":null,"last_assistant_message":null}`))
		require.NoError(t, err)
		assert.Empty(t, in.TranscriptPath)
		assert.Empty(t, in.LastAssistantMessage)
	})

	t.Run("not the input of a hook", func(t *testing.T) {
		for _, s := range []string{"", "not json", `["a"]`, "null"} {
			_, err := ReadHook(strings.NewReader(s))
			require.Error(t, err, s)
		}
	})
}

func TestHookOutputWrite(t *testing.T) {
	no := false
	tests := []struct {
		name string
		out  HookOutput
		want string
	}{
		{"nothing to say", HookOutput{}, `{}`},
		{"PreToolUse denies, the reason as it is",
			HookOutput{Specific: &HookSpecific{Event: HookPreToolUse, PermissionDecision: PermissionDeny, PermissionDecisionReason: "make test && make lint first"}},
			`{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"make test && make lint first"}}`},
		{"a Stop blocked: the agent goes on",
			HookOutput{Decision: DecisionBlock, Reason: "the tests fail"},
			`{"decision":"block","reason":"the tests fail"}`},
		{"the turn ends",
			HookOutput{Continue: &no, StopReason: "out of budget", SystemMessage: "stopped"},
			`{"continue":false,"stopReason":"out of budget","systemMessage":"stopped"}`},
		{"a permission request allowed",
			HookOutput{Specific: &HookSpecific{Event: HookPermissionRequest, Decision: &HookPermission{Behavior: PermissionAllow}}},
			`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow"}}}`},
		{"a permission request denied",
			HookOutput{Specific: &HookSpecific{Event: HookPermissionRequest, Decision: &HookPermission{Behavior: PermissionDeny, Message: "not here"}}},
			`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"not here"}}}`},
		{"context at the start",
			HookOutput{Specific: &HookSpecific{Event: HookSessionStart, AdditionalContext: "<note>ready</note>"}},
			`{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"<note>ready</note>"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b bytes.Buffer
			require.NoError(t, tt.out.Write(&b))
			assert.Equal(t, tt.want+"\n", b.String(), "one line, no HTML escapes")
		})
	}

	t.Run("a writer that fails", func(t *testing.T) {
		require.Error(t, HookOutput{}.Write(failWriter{}))
	})
}

// failWriter fails every write.
type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, assert.AnError }

// TestHookEvents checks the list against the constants: an event of the
// release once.
func TestHookEvents(t *testing.T) {
	events := HookEvents()
	assert.Len(t, events, 14)
	assert.Len(t, slices.Compact(slices.Sorted(slices.Values(events))), 14, "each once")
}
