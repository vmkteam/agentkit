package agentkit

import (
	"bytes"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/claude"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveCost(t *testing.T) {
	tests := []struct {
		name                       string
		reported, spent, est, want float64
	}{
		{"nothing reported", 0, 1, 0.1, 0},
		{"nothing spent before: the figure is the run's", 0.2, 0, 0.1, 0.2},
		{"what was spent before, and nothing since", 0.30000000000000004, 0.3, 0.1, 0},
		{"what was spent before, rounded where it was kept", 5.1234564, 5.123457, 0.1, 0},
		{"a figure not over what was spent is the run's", 0.3, 1, 0.05, 0.3},
		{"no estimate: the session's total less what was spent", 1.2, 1, 0, 0.2},
		{"the session's total: the difference is nearer the estimate", 1.2, 1, 0.21, 0.2},
		{"the run's own figure: it is nearer the estimate", 1.2, 0.6, 1.1, 1.2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.InDelta(t, tt.want, resolveCost(tt.reported, tt.spent, tt.est), 1e-9)
		})
	}

	t.Run("never over the reported figure, never below zero", func(t *testing.T) {
		values := []float64{0, 0.001, 0.05, 0.3, 1, 1.2, 7}
		for _, reported := range values {
			for _, spent := range values {
				for _, est := range values {
					usd := resolveCost(reported, spent, est)
					assert.GreaterOrEqual(t, usd, 0.0)
					assert.LessOrEqual(t, usd, reported, "reported %v, spent %v, estimate %v", reported, spent, est)
				}
			}
		}
	})
}

func TestClaudeModel(t *testing.T) {
	usage := map[string]claude.ModelUsage{
		"claude-sonnet-5-5": {CanonicalModel: "claude-sonnet-5-5", CostUSD: 0.9},
		"claude-haiku-5-5":  {CanonicalModel: "claude-haiku-5-5", CostUSD: 0.1},
	}
	assert.Equal(t, "claude-haiku-5-5", claudeModel("claude-haiku-5-5", usage, "haiku"), "the session's model")
	assert.Equal(t, "claude-sonnet-5-5", claudeModel("sonnet", usage, "sonnet"), "not the alias: the model that cost most")
	assert.Equal(t, "claude-nonexistent-9", claudeModel("claude-nonexistent-9", nil, "x"), "nothing spent: the session's word")
	assert.Equal(t, "opus", claudeModel("", nil, "opus"), "nothing at all: what was asked")
}

func TestUsageFromClaude(t *testing.T) {
	u := claude.Usage{InputTokens: 2, CacheCreationInputTokens: 5386, CacheReadInputTokens: 11235, OutputTokens: 126}
	u.OutputTokensDetails.ThinkingTokens = 122
	u.CacheCreation = claude.CacheCreation{Ephemeral5mInputTokens: 386, Ephemeral1hInputTokens: 5000}
	u.ServerToolUse = claude.ServerToolUse{WebSearchRequests: 3, WebFetchRequests: 1}
	assert.Equal(t, Usage{Input: 2, CachedInput: 11235, CacheWrite: 5386, Output: 126, Reasoning: 122,
		CacheWrite5m: 386, CacheWrite1h: 5000, WebSearches: 3, WebFetches: 1}, UsageFromClaude(u))
}

func TestClaudeEstimate(t *testing.T) {
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	t.Run("priced by model, the long context suffix aside", func(t *testing.T) {
		usage, cost, models := claudeEstimate([]modelSpend{
			{"claude-haiku-5-5[1m]", Usage{Input: 1_000_000}},
			{"claude-sonnet-5-5", Usage{Output: 1_000_000}},
		}, at, Price.Cost)
		assert.Equal(t, Usage{Input: 1_000_000, Output: 1_000_000}, usage)
		assert.Equal(t, Estimated, cost.Source)
		assert.InDelta(t, 0.1+10, cost.USD, 1e-9)
		require.Len(t, models, 2)
		assert.InDelta(t, 0.1, models["claude-haiku-5-5[1m]"].Cost.USD, 1e-9)
		assert.Equal(t, Estimated, models["claude-sonnet-5-5"].Cost.Source)
		assert.Equal(t, Usage{Output: 1_000_000}, models["claude-sonnet-5-5"].Usage)
	})

	t.Run("answers one by one: a long one pays the long rates", func(t *testing.T) {
		short := Usage{Input: 50_000, Output: 1_000}
		long := Usage{Input: 150_000, Output: 1_000}
		_, perAnswer, models := claudeEstimate([]modelSpend{{"claude-haiku-5-5", short}, {"claude-haiku-5-5", long}}, at, Price.RequestCost)
		_, asSum, _ := claudeEstimate([]modelSpend{{"claude-haiku-5-5", short.Add(long)}}, at, Price.Cost)
		assert.InDelta(t, (50_000*0.1+1_000*0.5+150_000*0.5+1_000*2.5)/1e6, perAnswer.USD, 1e-12)
		assert.Less(t, asSum.USD, perAnswer.USD, "a sum by model is priced as short")
		assert.Equal(t, short.Add(long), models["claude-haiku-5-5"].Usage, "a model's answers add up")
	})

	t.Run("a DeepSeek model behind Claude Code at its hour's rate", func(t *testing.T) {
		u := Usage{Input: 1_000_000}
		_, peak, _ := claudeEstimate([]modelSpend{{"deepseek-flash", u}}, time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC), Price.Cost)
		_, off, _ := claudeEstimate([]modelSpend{{"deepseek-flash", u}}, at, Price.Cost)
		assert.InDelta(t, peak.USD/2, off.USD, 1e-12)
	})

	t.Run("a model not in the table makes the cost unknown", func(t *testing.T) {
		_, cost, models := claudeEstimate([]modelSpend{
			{"claude-haiku-5-5", Usage{Input: 10}},
			{"claude-nonexistent-9", Usage{Input: 10}},
		}, at, Price.Cost)
		assert.Equal(t, Cost{Source: Unknown}, cost)
		assert.Positive(t, models["claude-haiku-5-5"].Cost.USD, "the known model keeps its share")
		assert.Equal(t, Cost{Source: Unknown}, models["claude-nonexistent-9"].Cost, "its own is unknown, not free")
	})

	t.Run("nothing spent is free, not unknown", func(t *testing.T) {
		_, cost, _ := claudeEstimate([]modelSpend{{"<synthetic>", Usage{}}}, at, Price.Cost)
		assert.Equal(t, Cost{Source: Estimated}, cost)
	})
}

func TestClaudeSpending(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	answer := func(id, model string, in, out int) claude.Message {
		return claude.Message{ID: id, Model: model, Usage: claude.Usage{InputTokens: in, OutputTokens: out}}
	}
	steps := []claude.Message{
		answer("a", "claude-haiku-5-5", 1000, 1),
		answer("a", "claude-haiku-5-5", 1000, 250), // its usage grew
		answer("b", "claude-opus-5-6", 7000, 40),
		answer("a", "claude-haiku-5-5", 1000, 300), // late
		answer("c", "a-model-of-a-gateway", 10, 10),
	}
	c := claudeSpending{at: at}
	var seen []claude.Message
	for i, m := range steps {
		if j := slices.IndexFunc(seen, func(s claude.Message) bool { return s.ID == m.ID }); j >= 0 {
			seen[j] = m
		} else {
			seen = append(seen, m)
		}
		usage, cost := c.add(m)
		wantUsage, wantCost, _ := claudeEstimate(claudeAnswers(seen), at, Price.RequestCost)
		assert.Equal(t, wantUsage, usage, i)
		assert.Equal(t, wantCost, cost, i)
	}
	_, cost := c.add(steps[0])
	assert.Equal(t, Unknown, cost.Source, "a part of the sum is not the sum")
}

func TestClaudeEstimateMatchesReport(t *testing.T) {
	// The table prices a recorded run as Claude Code billed it: the hour's
	// write at its own rate. Records of other releases may price models the
	// table has changed since.
	for _, scenario := range []string{"exec-ok", "exec-tool", "exec-subagent"} {
		t.Run(scenario, func(t *testing.T) {
			st := &claude.Stream{}
			for line := range bytes.Lines(record(t, scenario).Stdout) {
				st.Line(bytes.TrimRight(line, "\n"))
			}
			last := st.Last()
			require.NotNil(t, last)
			require.Positive(t, last.TotalCostUSD)

			models := make(map[string]ModelUse)
			addModelUsage(models, last.ModelUsage)
			_, est, _ := claudeEstimate(claudeSpends(models), time.Now(), Price.Cost)
			assert.InEpsilon(t, last.TotalCostUSD, est.USD, 1e-6)
		})
	}
}

// TestClaudeResumedWithoutCost: a continued run of models Claude Code has no
// price for, behind a gateway, without the count of the process.
func TestClaudeResumedWithoutCost(t *testing.T) {
	at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	const (
		haiku  = `"claude-haiku-5-5":{"inputTokens":1200}`
		sonnet = `"claude-sonnet-5-5":{"inputTokens":3000,"outputTokens":50}`
		other  = `"unlisted":{"inputTokens":3000}`
	)
	answer := func(model string, in int) string {
		return `{"type":"assistant","message":{"id":"` + model + `","model":"` + model + `","content":[],"usage":{"input_tokens":` + strconv.Itoa(in) + `}}}`
	}
	tests := []struct {
		name, models string // of the session
		answers      []string
		usage        int // of the run: the session's less Spent
		want         Cost
		spent        float64 // the cost of the session: before the run and, as reported, after it
	}{
		{"one model: the difference by its rate", haiku, nil, 1000, Cost{USD: 1000 * 0.1 / 1e6, Source: Estimated}, 0},
		{"one model without a price", other, nil, 2800, Cost{Source: Unknown}, 0},
		{"two: the answers of the run", haiku + "," + sonnet, []string{answer("claude-haiku-5-5", 1000), answer("claude-sonnet-5-5", 500)},
			4000, Cost{USD: (1000*0.1 + 500*2) / 1e6, Source: Estimated}, 0},
		{"two, one without a price", haiku + "," + other, []string{answer("claude-haiku-5-5", 1000), answer("unlisted", 500)},
			4000, Cost{Source: Unknown}, 0},
		{"two, and the run used the one with a price", haiku + "," + other, []string{answer("claude-haiku-5-5", 1000)},
			4000, Cost{USD: 1000 * 0.1 / 1e6, Source: Estimated}, 0},
		{"a session that had a price, continued on a model without one, which the table has", haiku, nil,
			1000, Cost{USD: 1000 * 0.1 / 1e6, Source: Estimated}, 5},
		{"and which it has not", other, nil, 2800, Cost{Source: Unknown}, 5},
		{"two, no answers", haiku + "," + sonnet, nil, 4000, Cost{Source: Unknown}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var st claude.Stream
			for _, a := range tt.answers {
				st.Line([]byte(a))
			}
			s := Spec{Session: "resume", Spent: Spent{Usage: Usage{Input: 200}, USD: tt.spent}}
			if len(tt.answers) > 0 {
				cut := claudeResult(&st, s, at)
				assert.InDelta(t, tt.want.USD, cut.Cost.USD, 1e-12, "cut short before the result")
				assert.Equal(t, tt.want.Source, cut.Cost.Source)
			}

			st.Line([]byte(`{"type":"result","subtype":"success","total_cost_usd":` + strconv.FormatFloat(tt.spent, 'f', -1, 64) + `,"modelUsage":{` + tt.models + `}}`))
			r := claudeResult(&st, s, at)
			assert.Equal(t, tt.usage, r.Usage.Input)
			assert.InDelta(t, tt.want.USD, r.Cost.USD, 1e-12)
			assert.Equal(t, tt.want.Source, r.Cost.Source)
			assert.InDelta(t, tt.spent, r.Cost.Raw, 1e-12)
		})
	}
}
