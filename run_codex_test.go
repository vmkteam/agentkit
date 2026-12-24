package agentkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/codex/codextest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func codexSpec(prompt string) Spec {
	return Spec{Harness: Codex, Prompt: prompt, Model: "gpt-6-luna"}
}

func TestRunCodex(t *testing.T) {
	t.Run("a turn", func(t *testing.T) {
		fake := codextest.Install(t, "exec-ok")
		var events []Event
		s := codexSpec("When does the train arrive?")
		s.Effort = "high"
		s.OnEvent = func(e Event) { events = append(events, e) }
		r, err := Run(t.Context(), s)
		require.NoError(t, err)

		assert.Equal(t, Codex, r.Harness)
		assert.NotEmpty(t, r.Session)
		assert.Equal(t, "gpt-6-luna", r.Model, "the stream does not name it: the spec's")
		assert.Equal(t, "12:25", r.Text)
		assert.Equal(t, 1, r.Turns)
		assert.Equal(t, "turn.completed", r.Stop)
		assert.Equal(t, map[string]ModelUse{"gpt-6-luna": {Usage: r.Usage, Cost: r.Cost}}, r.Models, "one model, the run's")
		assert.Zero(t, r.APIDuration, "Codex does not tell it")
		assert.Positive(t, r.Usage.Reasoning)
		assert.Equal(t, Estimated, r.Cost.Source)
		assert.Positive(t, r.Cost.USD)
		assert.Equal(t, []Event{
			{Kind: Session, Session: r.Session},
			{Kind: Text, Text: "12:25"},
			{Kind: Spend, Usage: r.Usage, Cost: r.Cost},
		}, events, "the turn's spending is the run's")
		assert.Equal(t, []string{"12:25"}, r.Texts)

		want, err := codex.Exec{Model: "gpt-6-luna", Effort: "high"}.Args()
		require.NoError(t, err)
		assert.Equal(t, want, fake.Last().Args)
		assert.Equal(t, "When does the train arrive?", fake.Last().Stdin)
	})

	t.Run("no model: Codex's default from the rollout of the thread, priced", func(t *testing.T) {
		for _, events := range []bool{true, false} {
			t.Run(fmt.Sprintf("events %v", events), func(t *testing.T) {
				fake := codextest.Install(t, "exec-ok")
				dir := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "2026", "12", "12") // Install's
				require.NoError(t, os.MkdirAll(dir, 0o750))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "rollout-2026-12-12T10-00-00-01a2a887-87f6-7a23-b17d-dd8aaf7b141b.jsonl"),
					[]byte(`{"type":"turn_context","payload":{"model":"gpt-6-luna"}}`+"\n"), 0o600))
				var spends []Event
				ex := &oneAtATime{}
				s := codexSpec("When does the train arrive?")
				s.Model, s.Exec = "", ex
				if events {
					s.OnEvent = func(e Event) {
						if e.Kind == Spend {
							spends = append(spends, e)
						}
					}
				}
				r, err := Run(t.Context(), s)
				require.NoError(t, err)

				assert.Equal(t, "gpt-6-luna", r.Model)
				assert.Equal(t, Estimated, r.Cost.Source)
				assert.Positive(t, r.Cost.USD)
				assert.Equal(t, map[string]ModelUse{"gpt-6-luna": {Usage: r.Usage, Cost: r.Cost}}, r.Models)
				if events {
					assert.Equal(t, []Event{{Kind: Spend, Usage: r.Usage, Cost: r.Cost}}, spends, "the end of the turn is priced too")
				}
				assert.Len(t, fake.Calls(), 1, "the rollout is read by the shell, not by codex")
				assert.Equal(t, []string{codex.Bin, codex.Shell}, ex.bins, "the rollout is read after the run")
				assert.Zero(t, ex.refused.Load(), "and not while it runs")
			})
		}
	})

	t.Run("no model and no rollout: the model unknown, the run not worse", func(t *testing.T) {
		codextest.Install(t, "exec-ok")
		s := codexSpec("When does the train arrive?")
		s.Model = ""
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Empty(t, r.Model)
		assert.Equal(t, Cost{Source: Unknown}, r.Cost)
		assert.Positive(t, r.Usage.Output)
		assert.Equal(t, "12:25", r.Text)
	})

	t.Run("a continued thread: the thread's count less what was spent", func(t *testing.T) {
		codextest.Install(t, "exec-resume")
		s := codexSpec("What number?")
		s.Session = "01a2a887-cc55-7730-98e0-2831604cb1b1"                       // the thread of the record
		s.Spent = Spent{Usage: Usage{Input: 1589, CachedInput: 9600, Output: 5}} // the first run of the thread
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, "7", r.Text)
		assert.Equal(t, Usage{Input: 29, CachedInput: 11186, Output: 5}, r.Usage)
	})

	t.Run("the latest thread of the directory: its count less what was spent", func(t *testing.T) {
		fake := codextest.Install(t, "exec-continue")
		s := codexSpec("What number?")
		s.Continue = true
		s.Spent = Spent{Usage: Usage{Input: 1597, CachedInput: 9600, Output: 5}} // the first run of the thread
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, "5", r.Text)
		assert.Equal(t, Usage{Input: 29, CachedInput: 11194, Output: 5}, r.Usage)
		want, err := codex.Exec{Model: "gpt-6-luna", Continue: true}.Args()
		require.NoError(t, err)
		assert.Equal(t, want, fake.Last().Args)

		s.Spent = Spent{Usage: Usage{Input: 1_000_000}} // of another session: the count is under it
		r, err = Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, Usage{Input: 1597 + 29, CachedInput: 9600 + 11194, Output: 10}, r.Usage, "the thread's whole count")
	})

	t.Run("telemetry off unless the spec leaves it", func(t *testing.T) {
		fake := codextest.Install(t, "exec-ok")
		s := codexSpec("When does the train arrive?")
		_, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Contains(t, fake.Last().Args, "analytics.enabled=false")

		s.Telemetry = true
		_, err = Run(t.Context(), s)
		require.NoError(t, err)
		assert.NotContains(t, fake.Last().Args, "analytics.enabled=false")
	})

	t.Run("another thread than asked is a new one", func(t *testing.T) {
		codextest.Install(t, "exec-resume")
		s := codexSpec("What number?")
		s.Session = "01a26049-1111-7000-8000-000000000000"
		s.Spent = Spent{Usage: Usage{Input: 1589, CachedInput: 9600, Output: 5}}
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.NotEqual(t, s.Session, r.Session)
		assert.Equal(t, Usage{Input: 22404 - 20786, CachedInput: 20786, Output: 10}, r.Usage, "nothing taken off")
	})

	t.Run("a count under what was spent is a thread started over", func(t *testing.T) {
		codextest.Install(t, "exec-resume")
		s := codexSpec("What number?")
		s.Session = "01a2a887-cc55-7730-98e0-2831604cb1b1"
		s.Spent = Spent{Usage: Usage{Input: 1_000_000}}
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, Usage{Input: 22404 - 20786, CachedInput: 20786, Output: 10}, r.Usage)
	})

	t.Run("the failures of the records", func(t *testing.T) {
		tests := []struct {
			scenario string
			reason   Reason
			status   int
		}{
			{"exec-bad-model", BadRequest, 0},
			{"exec-auth", Auth, 401},
		}
		for _, tt := range tests {
			t.Run(tt.scenario, func(t *testing.T) {
				codextest.Install(t, ""+tt.scenario)
				r, err := Run(t.Context(), codexSpec("hi"))
				require.NotNil(t, r)
				assert.NotEmpty(t, r.Session)
				assert.Equal(t, "turn.failed", r.Stop)

				var f *Failure
				require.ErrorAs(t, err, &f)
				assert.Equal(t, tt.reason, f.Reason)
				assert.Equal(t, Codex, f.Harness)
				assert.Equal(t, tt.status, f.Status)
				var ee *ExitError
				require.ErrorAs(t, err, &ee)
				assert.Equal(t, 1, ee.Code)
			})
		}
	})

	t.Run("a cancel mid-turn", func(t *testing.T) {
		codextest.Hang(t, "exec-cancel")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := codexSpec("Run ping.")
		s.OnEvent = func(e Event) {
			if e.Kind == Tool {
				cancel()
			}
		}
		start := time.Now()
		r, err := Run(ctx, s)
		assert.Less(t, time.Since(start), 5*time.Second)
		require.NotNil(t, r)
		assert.Equal(t, Cancelled, ReasonOf(err), "%v", err)
		assert.NotEmpty(t, r.Session)
		assert.Empty(t, r.Stop)
	})

	t.Run("a header Codex cannot take is refused before the start", func(t *testing.T) {
		fake := codextest.Install(t, "exec-ok")
		s := codexSpec("hi")
		s.MCP = []MCPServer{{Name: "x", URL: "http://x", Headers: map[string]string{"X-Key": "key-${K}"}}}
		r, err := Run(t.Context(), s)
		require.ErrorIs(t, err, codex.ErrMCP)
		assert.Nil(t, r)
		assert.Empty(t, fake.Calls())
	})

	t.Run("no model named: the cost is unknown", func(t *testing.T) {
		codextest.Install(t, "exec-ok")
		s := codexSpec("hi")
		s.Model = ""
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Empty(t, r.Model)
		assert.Equal(t, Cost{Source: Unknown}, r.Cost)
		assert.Positive(t, r.Usage.Output)
	})
}

func TestUsageFromCodex(t *testing.T) {
	u := codex.TokenUsage{InputTokens: 15414, CachedInputTokens: 11392, CacheWriteInputTokens: 22, OutputTokens: 25, ReasoningOutputTokens: 16}
	assert.Equal(t, Usage{Input: 4000, CachedInput: 11392, CacheWrite: 22, Output: 25, Reasoning: 16}, UsageFromCodex(u))
}

// oneAtATime is Host that refuses a command while another runs: a lookup
// from a callback of the run would be one, and could wait on the run.
type oneAtATime struct {
	mu      sync.Mutex
	bins    []string
	refused atomic.Int32
}

func (o *oneAtATime) Exec(ctx context.Context, c Cmd, stdout io.Writer) error {
	if !o.mu.TryLock() {
		o.refused.Add(1)

		return errors.New("a command while another runs")
	}
	defer o.mu.Unlock()
	o.bins = append(o.bins, c.Bin)

	return Host{}.Exec(ctx, c, stdout)
}
