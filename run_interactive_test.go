package agentkit

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/claude/claudetest"
	"github.com/vmkteam/agentkit/tmux/tmuxtest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// interactiveLong is a turn cut from a record that waits for an interrupt
// after its call of a tool.
const interactiveLong = `{"type":"assistant","message":{"id":"msg_4","model":"claude-haiku-5-5","role":"assistant","content":[{"type":"tool_use","id":"toolu_2","name":"Bash","input":{"command":"sleep 30"}}],"stop_reason":"tool_use","usage":{"input_tokens":3,"output_tokens":5}},"sessionId":"rec-session","uuid":"a4"}
`

// recordedTurn is a turn of a record of the TUI, and what its answers spent.
func recordedTurn(t *testing.T, name string) (claudetest.TUITurn, Usage) {
	t.Helper()
	turn, err := claudetest.RecordedTurn(name)
	require.NoError(t, err)
	entries, err := claude.ReadTranscript(bytes.NewReader(turn.Lines))
	require.NoError(t, err)
	var u Usage
	for _, a := range claude.Answers(entries) {
		u = u.Add(UsageFromClaude(a.Usage))
	}

	return turn, u
}

// withLimit is the lines of a turn with its synthetic answer turned into
// one of a used-up limit with text.
func withLimit(t *testing.T, lines []byte, text string) []byte {
	t.Helper()
	out := rewrite(t, lines, "assistant", func(e map[string]any) {
		msg, ok := e["message"].(map[string]any)
		if e["isApiErrorMessage"] != true || !ok {
			return
		}
		e["error"], e["apiErrorStatus"], e["apiErrorType"] = "rate_limit", 429, "rate_limit_error"
		msg["content"] = []any{map[string]any{"type": "text", "text": text}}
	})
	require.Contains(t, string(out), `"rate_limit_error"`, "the record has a synthetic answer")

	return out
}

// interactiveSpec is a turn in a window of a tmux server of the test's own,
// on a fake TUI.
func interactiveSpec(t *testing.T, turns ...claudetest.TUITurn) (Spec, *claudetest.Fake) {
	t.Helper()
	fake := claudetest.InstallTUI(t, claudetest.TUI{Turns: turns})
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	s := claudeSpec("Run echo agentkit-tool.")
	s.Dir = dir
	s.Env = []string{claude.ConfigDirEnv + "=" + t.TempDir()}
	s.Claude.Interactive = &claude.Interactive{Tmux: tmuxtest.New(t), Prefix: "ak-"}

	return s, fake
}

func TestRunClaudeInteractive(t *testing.T) {
	t.Run("a turn in a window and the next one in it", func(t *testing.T) {
		turn, spent := recordedTurn(t, "interactive-tool")
		s, fake := interactiveSpec(t, turn)
		var events []Event
		var out bytes.Buffer
		s.OnEvent = func(e Event) { events = append(events, e) }
		s.Stdout = &out

		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, Claude, r.Harness)
		assert.NotEmpty(t, r.Session)
		assert.Equal(t, "claude-haiku-5-5", r.Model)
		assert.Equal(t, "DONE", r.Text)
		assert.Equal(t, []string{"DONE"}, r.Texts)
		assert.Equal(t, 2, r.Turns, "two answers of the model")
		assert.Equal(t, "end_turn", r.Stop)
		assert.Equal(t, spent, r.Usage)
		assert.Positive(t, r.Usage.Output)
		assert.Equal(t, Estimated, r.Cost.Source, "the TUI reports no cost")
		assert.Positive(t, r.Cost.USD)
		assert.Equal(t, map[string]ModelUse{"claude-haiku-5-5": {Usage: r.Usage, Cost: r.Cost}}, r.Models)
		assert.Positive(t, r.Duration)
		assert.Zero(t, r.APIDuration)

		kinds := make([]EventKind, 0, len(events))
		for _, e := range events {
			kinds = append(kinds, e.Kind)
		}
		assert.Equal(t, []EventKind{Session, Spend, Tool, ToolResult, Spend, Text}, kinds)
		assert.Equal(t, "echo agentkit-tool", events[2].Detail)
		assert.Equal(t, "agentkit-tool", events[3].Output)
		assert.Equal(t, r.Usage, events[4].Usage, "the last spend is the turn's")
		assert.Contains(t, out.String(), `"turnOrigin":"human"`, "the lines of the transcript")
		assert.Contains(t, out.String(), `"subtype":"turn_duration"`)

		s.Session, s.Stdout, s.OnEvent = r.Session, nil, nil
		s.Prompt = "Again."
		next, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, r.Session, next.Session)
		assert.Equal(t, r.Usage, next.Usage, "the turn's own, not the session's")
		assert.Len(t, fake.Calls(), 1, "the same window")
	})

	t.Run("a failed call is a Failure", func(t *testing.T) {
		turn, _ := recordedTurn(t, "interactive-bad-model")
		s, _ := interactiveSpec(t, turn)
		r, err := Run(t.Context(), s)
		var f *Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, BadRequest, f.Reason)
		assert.Equal(t, 404, f.Status)
		assert.Equal(t, "not_found_error", f.Kind)
		require.NotNil(t, r)
		assert.Equal(t, "model_not_found", r.Stop)
		assert.Empty(t, r.Text)
		assert.Zero(t, r.Usage)
	})

	t.Run("a used-up limit is a Quota with its reset", func(t *testing.T) {
		// No limit comes on demand: the line is the synthetic answer of the
		// record with the error, the status and the text of a used-up
		// session limit, as -p reports them.
		turn, _ := recordedTurn(t, "interactive-bad-model")
		turn.Lines = withLimit(t, turn.Lines, "You've hit your session limit · resets 3pm (Europe/Moscow)")
		s, _ := interactiveSpec(t, turn)
		start := time.Now()
		_, err := Run(t.Context(), s)
		var f *Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, Quota, f.Reason)
		assert.Equal(t, 429, f.Status)
		assert.False(t, f.IsTransient())
		// Up to resetGrace back: from 3pm to 4pm the reset is today's.
		assert.True(t, f.ResetAt.After(start.Add(-resetGrace-time.Minute)), "from the text: the TUI has no rate_limit_event")
		assert.True(t, f.ResetAt.Before(start.Add(25*time.Hour)))
	})

	t.Run("a timeout interrupts the turn", func(t *testing.T) {
		s, _ := interactiveSpec(t, claudetest.TUITurn{Lines: []byte(interactiveLong), Hang: true})
		s.Timeout = 2 * time.Second
		r, err := Run(t.Context(), s)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NotNil(t, r)
		assert.Equal(t, "interrupted", r.Stop)
		assert.Equal(t, 1, r.Turns)
	})

	t.Run("a session that is nowhere", func(t *testing.T) {
		s, fake := interactiveSpec(t)
		s.Session = "5d4e5a41-bdfd-4844-90ad-498315567e4b"
		r, err := Run(t.Context(), s)
		require.ErrorIs(t, err, ErrNoSession)
		require.NotNil(t, r)
		assert.Empty(t, r.Session)
		assert.Empty(t, fake.Calls())
	})

	t.Run("a cancel before the window still has a Result", func(t *testing.T) {
		s, fake := interactiveSpec(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		r, err := Run(ctx, s)
		require.ErrorIs(t, err, context.Canceled)
		require.NotNil(t, r)
		assert.Equal(t, Claude, r.Harness)
		assert.Empty(t, fake.Calls())
	})

	t.Run("only on Host", func(t *testing.T) {
		s, fake := interactiveSpec(t)
		s.Exec = elsewhere{}
		r, err := Run(t.Context(), s)
		require.Error(t, err)
		assert.Nil(t, r)
		assert.Empty(t, fake.Calls())
	})
}
