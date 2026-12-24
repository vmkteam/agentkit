package agentkit

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/claude/claudetest"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/codex/codextest"
	"github.com/vmkteam/agentkit/opencode"
	"github.com/vmkteam/agentkit/opencode/opencodetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each binary stays alive after its last event. A budget stop has to reach
// the process even if the stream already looks complete.
func TestRunStopOnSpend(t *testing.T) {
	tests := []struct {
		spec    Spec
		install func(*testing.T)
	}{
		{claudeSpec("review"), func(t *testing.T) { claudetest.Hang(t, "exec-ok") }},
		{codexSpec("review"), func(t *testing.T) { codextest.Hang(t, "exec-ok") }},
		{opencodeSpec("review"), func(t *testing.T) { opencodetest.Hang(t, "run-ok") }},
	}
	for _, tt := range tests {
		t.Run(string(tt.spec.Harness), func(t *testing.T) {
			tt.install(t)
			ctx, stop := context.WithCancelCause(t.Context())
			defer stop(nil)
			budget := errors.New("token budget reached")
			s := tt.spec
			s.Timeout = 10 * time.Second
			s.OnEvent = func(e Event) {
				if e.Kind == Spend && e.Usage.Total() > 0 {
					stop(budget)
				}
			}
			r, err := Run(ctx, s)
			require.ErrorIs(t, err, context.Canceled)
			require.ErrorIs(t, context.Cause(ctx), budget)
			assert.Equal(t, Cancelled, ReasonOf(err))
			require.NotNil(t, r)
			assert.NotEmpty(t, r.Session)
			assert.Positive(t, r.Usage.Total())
		})
	}
}

// TestEventKinds checks that an event of a harness has the kind it has here:
// the conversion passes the word as it is. The spending the run counts
// itself, so its kinds do not come through.
func TestEventKinds(t *testing.T) {
	kinds := []EventKind{Session, Text, Tool, ToolResult, Retry}
	for i, k := range []claude.EventKind{claude.EventSession, claude.EventText, claude.EventTool, claude.EventToolResult, claude.EventRetry} {
		assert.Equal(t, kinds[i], newClaudeEvent(claude.Event{Kind: k}).Kind)
	}
	for i, k := range []codex.EventKind{codex.EventSession, codex.EventText, codex.EventTool, codex.EventToolResult, codex.EventRetry} {
		assert.Equal(t, kinds[i], newCodexEvent(codex.Event{Kind: k}).Kind)
	}
	for i, k := range []opencode.EventKind{opencode.EventSession, opencode.EventText, opencode.EventTool, opencode.EventToolResult, opencode.EventRetry} {
		assert.Equal(t, kinds[i], newOpencodeEvent(opencode.Event{Kind: k}).Kind)
	}
}

// TestAccess checks that each harness knows the words of Access here: the run
// passes them as they are.
func TestAccess(t *testing.T) {
	assert.Equal(t, []claude.Access{claude.ReadOnly, claude.Write, claude.Full}, []claude.Access{claude.Access(ReadOnly), claude.Access(Write), claude.Access(Full)})
	assert.Equal(t, []codex.Access{codex.ReadOnly, codex.Write, codex.Full}, []codex.Access{codex.Access(ReadOnly), codex.Access(Write), codex.Access(Full)})
	assert.Equal(t, []opencode.Access{opencode.ReadOnly, opencode.Write, opencode.Full}, []opencode.Access{opencode.Access(ReadOnly), opencode.Access(Write), opencode.Access(Full)})
}

// TestRunToolEvents checks that a tool call and its result reach the events
// whole, paired by the call's id, for each harness.
func TestRunToolEvents(t *testing.T) {
	tests := []struct {
		name    string
		install func(t *testing.T)
		spec    Spec
		tool    string
		output  string // what the result holds
		failed  bool
	}{
		{"claude", func(t *testing.T) { claudetest.Install(t, "exec-tool") },
			claudeSpec("Read note.txt."), "Read", "marker-4217", false},
		{"codex", func(t *testing.T) { codextest.Install(t, "exec-mcp") },
			codexSpec("Call secret_word."), "mcp_tool_call", "kumquat-", false},
		{"opencode", func(t *testing.T) { opencodetest.Install(t, "run-noauto") },
			opencodeSpec("Delete a.txt."), "shell", "cannot ask the user for permission", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.install(t)
			var events []Event
			s := tt.spec
			s.Dir = t.TempDir()
			s.OnEvent = func(e Event) { events = append(events, e) }
			_, err := Run(t.Context(), s)
			require.NoError(t, err)

			var call, res Event
			for _, e := range events {
				switch {
				case e.Kind == Tool && e.Tool == tt.tool:
					call = e
				case e.Kind == ToolResult && call.ToolID != "" && e.ToolID == call.ToolID:
					res = e
				}
			}
			require.NotEmpty(t, call.ToolID, "the call has an id")
			assert.NotEmpty(t, call.Input, "the call has its input")
			require.Equal(t, ToolResult, res.Kind, "the call has its result")
			assert.Contains(t, res.Output, tt.output)
			assert.Equal(t, tt.failed, res.Failed)

			assert.True(t, slices.ContainsFunc(events, func(e Event) bool { return e.Kind == Spend }), "the run told what it spent")
		})
	}
}
