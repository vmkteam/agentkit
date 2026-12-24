package claude

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/claude/claudetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStatusRecords reads the statusline inputs of a live TUI session: at the
// start and after the first answer, with made-up limits of a subscription.
func TestStatusRecords(t *testing.T) {
	names := claudetest.Files("status")
	require.ElementsMatch(t, []string{"start.json", "answered.json"}, names)
	read := func(name string) Status {
		data, err := claudetest.ReadFile("status/" + name)
		require.NoError(t, err)
		s, err := ReadStatus(bytes.NewReader(data))
		require.NoError(t, err)
		assert.JSONEq(t, string(data), string(s.Raw))

		return s
	}
	start, answered := read("start.json"), read("answered.json")

	t.Run("both", func(t *testing.T) {
		for _, s := range []Status{start, answered} {
			assert.Equal(t, start.SessionID, s.SessionID)
			assert.Equal(t, TestedVersion, s.Version)
			assert.NotEmpty(t, s.Model.ID)
			assert.NotEmpty(t, s.Model.DisplayName, "an object")
			assert.NotEmpty(t, s.Effort.Level)
			assert.Equal(t, s.Cwd, s.Workspace.CurrentDir)
			assert.Equal(t, s.Cwd, s.Workspace.ProjectDir)
			assert.True(t, strings.HasSuffix(s.TranscriptPath, "/"+s.SessionID+".jsonl"))
			assert.Positive(t, s.ContextWindow.Size)
		}
	})
	t.Run("start", func(t *testing.T) {
		assert.Nil(t, start.ContextWindow.UsedPercentage, "null before the first answer")
		assert.Empty(t, start.PromptID)
		assert.Zero(t, start.Cost.TotalCostUSD)
		assert.Equal(t, StatusLimits{}, start.RateLimits)
		assert.True(t, start.RateLimits.UsedUpUntil().IsZero())
	})
	t.Run("answered", func(t *testing.T) {
		require.NotNil(t, answered.ContextWindow.UsedPercentage)
		assert.Positive(t, *answered.ContextWindow.UsedPercentage)
		assert.NotEmpty(t, answered.PromptID)
		assert.NotEmpty(t, answered.SessionName, "the generated title")
		assert.Positive(t, answered.Cost.TotalCostUSD)
		assert.Positive(t, answered.ContextWindow.TotalInputTokens)
		require.NotNil(t, answered.RateLimits.FiveHour)
		require.NotNil(t, answered.RateLimits.SevenDay)
		assert.InDelta(t, 23.5, answered.RateLimits.FiveHour.UsedPercentage, 1e-9)
		assert.False(t, answered.RateLimits.FiveHour.IsUsedUp())
		assert.True(t, answered.RateLimits.SevenDay.IsUsedUp())
		assert.Equal(t, time.Unix(1738857600, 0), answered.RateLimits.UsedUpUntil())
	})
}

func TestReadStatus(t *testing.T) {
	t.Run("a field of another type, a model as a string", func(t *testing.T) {
		s, err := ReadStatus(strings.NewReader(`{"session_id":"s","model":"claude-opus-5-5","cost":{"total_cost_usd":"much"},"context_window":{"used_percentage":8}}`))
		require.NoError(t, err)
		assert.Equal(t, "s", s.SessionID)
		assert.Equal(t, ModelName{ID: "claude-opus-5-5"}, s.Model)
		assert.Zero(t, s.Cost.TotalCostUSD)
		require.NotNil(t, s.ContextWindow.UsedPercentage)
		assert.InDelta(t, 8.0, *s.ContextWindow.UsedPercentage, 1e-9)
	})

	for _, in := range []string{"", "[]", "null", `{"session_id":`} {
		t.Run("not an object: "+in, func(t *testing.T) {
			_, err := ReadStatus(strings.NewReader(in))
			require.Error(t, err)
		})
	}
}

func TestStatusLimitsUsedUpUntil(t *testing.T) {
	limit := func(used float64, resets int64) *StatusLimit {
		return &StatusLimit{UsedPercentage: used, ResetsAt: resets}
	}
	tests := []struct {
		name   string
		limits StatusLimits
		want   time.Time
	}{
		{"none reported", StatusLimits{}, time.Time{}},
		{"none used up", StatusLimits{FiveHour: limit(99.9, 100), SevenDay: limit(40, 200)}, time.Time{}},
		{"the five hours", StatusLimits{FiveHour: limit(100, 100), SevenDay: limit(40, 200)}, time.Unix(100, 0)},
		{"both: the later reset", StatusLimits{FiveHour: limit(100, 100), SevenDay: limit(100, 200)}, time.Unix(200, 0)},
		{"used up without a reset says nothing", StatusLimits{FiveHour: limit(100, 0)}, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.limits.UsedUpUntil())
		})
	}
}
