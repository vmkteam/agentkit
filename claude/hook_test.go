package claude

import (
	"bytes"
	"cmp"
	"slices"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/claude/claudetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHookRecords reads the input of every hook a live session recorded and
// checks it by what the event is about. The name of a record is its event,
// then the tool of a tool event or the case it holds: a source, a reason, a
// kind of error.
func TestHookRecords(t *testing.T) {
	names := claudetest.Files("hook")
	require.NotEmpty(t, names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			data, err := claudetest.ReadFile("hook/" + name)
			require.NoError(t, err)
			in, err := ReadHook(bytes.NewReader(data))
			require.NoError(t, err)

			event, kind, _ := strings.Cut(strings.TrimSuffix(name, ".json"), "-")
			assert.Equal(t, HookEvent(event), in.Event)
			assert.Contains(t, HookEvents(), in.Event)
			assert.NotEmpty(t, in.SessionID)
			assert.NotEmpty(t, in.TranscriptPath)
			assert.NotEmpty(t, in.Cwd)
			assert.JSONEq(t, string(data), string(in.Raw))
			// A session that starts, or one idle, has no turn.
			idle := in.Event == HookSessionStart && kind != "compact" || in.Event == HookNotification && kind == "held"
			assert.Equal(t, idle, in.PromptID == "", "a turn's event")
			checkHook(t, in, kind)
		})
	}
}

// checkHook checks what a recorded hook of the case kind is about.
func checkHook(t *testing.T, in HookInput, kind string) {
	t.Helper()
	switch in.Event { //nolint:exhaustive // the events of the records, not each event
	case HookPreToolUse, HookPostToolUse, HookPostToolUseFailure, HookPermissionRequest:
		assert.Equal(t, kind, in.ToolName)
		assert.NotEmpty(t, in.ToolInput)
		assert.NotEmpty(t, in.Model.ID, "a string")
		assert.NotEmpty(t, in.Effort.Level)
		assert.Positive(t, in.ContextWindow.Size)
		assert.Equal(t, in.Event == HookPermissionRequest, in.ToolUseID == "", "a call's id but at PermissionRequest")
		switch in.Event { //nolint:exhaustive // the tool events
		case HookPostToolUse:
			assert.NotEmpty(t, in.ToolResponse)
		case HookPostToolUseFailure:
			assert.Contains(t, in.Error, "Exit code")
			assert.False(t, in.IsInterrupt)
			assert.Positive(t, in.DurationMS)
		case HookPermissionRequest:
			require.NotEmpty(t, in.PermissionSuggestions)
			for _, s := range in.PermissionSuggestions {
				assert.NotEmpty(t, s.Type)
				assert.Equal(t, "session", s.Destination)
			}
		}
	case HookPostToolBatch:
		require.NotEmpty(t, in.ToolCalls)
		for _, c := range in.ToolCalls {
			assert.NotEmpty(t, c.ToolName)
			assert.NotEmpty(t, c.ToolUseID)
			assert.NotEmpty(t, c.ToolResponse)
		}
	case HookSessionStart:
		// A TUI names the model at its start and after compact, -p does not,
		// nor a TUI after clear or resume.
		source := kind
		if kind == "" || kind == "tui" {
			source = "startup"
		}
		assert.Equal(t, source, in.Source)
		assert.Equal(t, kind == "tui" || kind == "compact", in.Model.ID != "", "the model")
	case HookSessionEnd:
		assert.Equal(t, cmp.Or(kind, "other"), in.Reason)
	case HookUserPromptSubmit:
		prefix := map[string]string{"rewake": "<task-notification>", "peer": "<cross-session-message "}[kind]
		assert.True(t, strings.HasPrefix(in.Prompt, prefix), in.Prompt)
		assert.NotEmpty(t, in.Prompt)
	case HookNotification:
		assert.Equal(t, "permission_prompt", in.NotificationType, "a dialog, of a call or of a held message")
		assert.NotEmpty(t, in.Message)
	case HookInterrupt:
		assert.Equal(t, kind, in.Reason)
		assert.Equal(t, "user", in.Source)
	case HookStopFailure:
		assert.Equal(t, kind, in.Error)
		assert.NotEmpty(t, in.LastAssistantMessage)
	case HookPreCompact, HookPostCompact:
		assert.Equal(t, "manual", in.Trigger)
		assert.Equal(t, in.Event == HookPostCompact, in.CompactSummary != "")
	case HookSubagentStart:
		assert.NotEmpty(t, in.AgentID)
		assert.Equal(t, "general-purpose", in.AgentType)
	case HookSubagentStop:
		assert.NotEmpty(t, in.AgentID)
		assert.NotEmpty(t, in.AgentTranscriptPath)
		assert.NotEmpty(t, in.LastAssistantMessage)
	case HookStop:
		assert.NotEmpty(t, in.LastAssistantMessage)
		assert.NotNil(t, in.BackgroundTasks, "an empty list, not none")
	case HookMessageDisplay: // its own fields are not read
	default:
		t.Errorf("a record of %s with nothing to check it by", in.Event)
	}
}

func TestReadHook(t *testing.T) {
	t.Run("the model as an object, a field of another type", func(t *testing.T) {
		in, err := ReadHook(strings.NewReader(`{"hook_event_name":"SessionStart","model":{"id":"claude-opus-5-5","display_name":"Opus 5.5"},"duration_ms":"x","source":"resume"}`))
		require.NoError(t, err)
		assert.Equal(t, ModelName{ID: "claude-opus-5-5", DisplayName: "Opus 5.5"}, in.Model)
		assert.Equal(t, "resume", in.Source)
		assert.Zero(t, in.DurationMS)
	})

	t.Run("a model of no form known is none", func(t *testing.T) {
		in, err := ReadHook(strings.NewReader(`{"hook_event_name":"Stop","model":7}`))
		require.NoError(t, err)
		assert.Equal(t, ModelName{}, in.Model)
	})

	t.Run("a permission request with suggestions", func(t *testing.T) {
		in, err := ReadHook(strings.NewReader(`{"hook_event_name":"PermissionRequest","tool_name":"Bash","tool_input":{"command":"rm -rf node_modules"},` +
			`"permission_suggestions":[{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"rm -rf node_modules"}],"behavior":"allow","destination":"localSettings"},` +
			`{"type":"setMode","mode":"acceptEdits","destination":"session"}]}`))
		require.NoError(t, err)
		require.Len(t, in.PermissionSuggestions, 2)
		assert.Equal(t, []PermissionUpdate{{
			Type: "addRules", Rules: []PermissionRule{{ToolName: "Bash", RuleContent: "rm -rf node_modules"}}, Behavior: "allow", Destination: "session",
		}}, SessionRules(in.PermissionSuggestions))
		assert.Equal(t, "localSettings", in.PermissionSuggestions[0].Destination, "the suggestion itself is not changed")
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
		{"a permission request allowed for the session",
			HookOutput{Specific: &HookSpecific{Event: HookPermissionRequest, Decision: &HookPermission{
				Behavior:           PermissionAllow,
				UpdatedPermissions: []PermissionUpdate{{Type: "addRules", Rules: []PermissionRule{{ToolName: "Bash", RuleContent: "git log:*"}}, Behavior: "allow", Destination: "session"}},
			}}},
			`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"allow","updatedPermissions":[{"type":"addRules","rules":[{"toolName":"Bash","ruleContent":"git log:*"}],"behavior":"allow","destination":"session"}]}}}`},
		{"a permission request denied, the turn stopped",
			HookOutput{Specific: &HookSpecific{Event: HookPermissionRequest, Decision: &HookPermission{Behavior: PermissionDeny, Message: "not here", Interrupt: true}}},
			`{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"not here","interrupt":true}}}`},
		{"context at the start, and a title",
			HookOutput{Specific: &HookSpecific{Event: HookSessionStart, AdditionalContext: "<note>ready</note>", SessionTitle: "review 42"}},
			`{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"<note>ready</note>","sessionTitle":"review 42"}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b bytes.Buffer
			require.NoError(t, tt.out.Write(&b))
			assert.Equal(t, tt.want+"\n", b.String(), "one line, no HTML escapes")
		})
	}
}

// TestHookEvents checks the list against the constants: an event of the
// release once.
func TestHookEvents(t *testing.T) {
	events := HookEvents()
	assert.Len(t, events, 35)
	assert.Len(t, slices.Compact(slices.Sorted(slices.Values(events))), 35, "each once")
}
