package opencode

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRuleJSON(t *testing.T) {
	tests := []struct {
		name string
		rule Rule
		want string
	}{
		{"the names of the service", Rule{Action: "shell", Pattern: "git *", Effect: Ask}, `{"action":"shell","resource":"git *","effect":"ask"}`},
		{"any pattern is a star", Rule{Action: "question", Effect: Deny}, `{"action":"question","resource":"*","effect":"deny"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.rule)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(data))
		})
	}

	t.Run("a rule goes and comes back the same", func(t *testing.T) {
		for _, r := range []Rule{{Action: "shell", Effect: Ask}, {Action: "read", Pattern: "*.go", Effect: Allow}} {
			data, err := json.Marshal(r)
			require.NoError(t, err)
			var back Rule
			require.NoError(t, json.Unmarshal(data, &back))
			assert.Equal(t, r, back)
		}
	})

	t.Run("a session reads its rules back", func(t *testing.T) {
		var s Session
		require.NoError(t, json.Unmarshal([]byte(`{"id":"ses_1","permissions":[{"action":"shell","resource":"*","effect":"deny"}]}`), &s))
		assert.Equal(t, []Rule{{Action: "shell", Effect: Deny}}, s.Permissions, "any pattern is empty again")
	})
}

func TestSessionUpdateJSON(t *testing.T) {
	title := "renamed"
	tests := []struct {
		name string
		in   SessionUpdate
		want string
	}{
		{"nothing changes", SessionUpdate{}, `{}`},
		{"the title alone", SessionUpdate{Title: &title}, `{"title":"renamed"}`},
		{"an empty list clears the rules", SessionUpdate{Permissions: []Rule{}}, `{"permissions":[]}`},
		{"an empty map clears the metadata", SessionUpdate{Metadata: map[string]any{}}, `{"metadata":{}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.in)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(data))
		})
	}
}

func TestNotification(t *testing.T) {
	line := `{"id":"evt_1","created":1797281283304,"type":"session.step.ended","location":{"directory":"/p"},` +
		`"data":{"sessionID":"ses_1","assistantMessageID":"msg_1","finish":"stop","rawFinish":"stop",` +
		`"tokens":{"input":127,"output":4,"reasoning":0,"cache":{"read":7552,"write":0}},"cost":0,"files":[]},` +
		`"durable":{"aggregateID":"ses_1","seq":18,"version":1}}`
	var n Notification
	require.NoError(t, json.Unmarshal([]byte(line), &n))
	assert.Equal(t, NotifyStepEnded, n.Type)
	assert.Equal(t, "ses_1", n.SessionID())

	var step StepEnded
	require.NoError(t, n.Decode(&step))
	assert.Equal(t, "stop", step.Finish)
	assert.Equal(t, 7552, step.Tokens.Cache.Read)

	t.Run("an event of no session", func(t *testing.T) {
		n := Notification{Type: NotifyServerConnected, Data: json.RawMessage(`{"stream":"x"}`)}
		assert.Empty(t, n.SessionID())
	})

	t.Run("a form has its session in the form", func(t *testing.T) {
		n := Notification{Type: NotifyFormCreated, Data: json.RawMessage(`{"form":{"id":"frm_1","sessionID":"ses_2","title":"Questions"}}`)}
		assert.Equal(t, "ses_2", n.SessionID())
		n = Notification{Type: NotifyFormCancelled, Data: json.RawMessage(`{"id":"frm_1","sessionID":"ses_2"}`)}
		assert.Equal(t, "ses_2", n.SessionID())
	})
}

func TestMessageLastText(t *testing.T) {
	tests := []struct {
		name string
		m    Message
		want string
	}{
		{"the last text, not reasoning or a tool", Message{Content: []MessagePart{
			{Type: PartText, Text: "first"}, {Type: PartReasoning, Text: "thinking"}, {Type: PartText, Text: "last"}, {Type: PartTool, Name: "shell"},
		}}, "last"},
		{"a blank text is skipped", Message{Content: []MessagePart{{Type: PartText, Text: "said"}, {Type: PartText, Text: " \n"}}}, "said"},
		{"no text", Message{Type: MessageIdle, Outcome: OutcomeSucceeded}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.m.LastText())
		})
	}
}

func TestModelRef(t *testing.T) {
	assert.Equal(t, "opencode/deepseek-v4.1-flash-free", ModelRef{ID: "deepseek-v4.1-flash-free", ProviderID: "opencode"}.String())
}
