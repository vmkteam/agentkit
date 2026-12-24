package agentkit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestOpencodeCost(t *testing.T) {
	peak := time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC) // a Monday
	offPeak := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	u := Usage{Input: 1_000_000, Output: 1_000_000}
	// What opencode reports for u on deepseek-flash: models.dev has the
	// off-peak rates, 0.15 and 0.6.
	modelsDev := 0.15 + 0.6

	tests := []struct {
		name     string
		reported float64
		usage    Usage
		model    string
		at       time.Time
		want     Cost
	}{
		{"DeepSeek at peak: the table, not opencode's half", modelsDev, u, "deepseek/deepseek-flash", peak,
			Cost{USD: 0.3 + 1.2, Source: Estimated, Raw: modelsDev}},
		{"DeepSeek off-peak: the table, at half", modelsDev, u, "deepseek/deepseek-flash", offPeak,
			Cost{USD: modelsDev, Source: Estimated, Raw: modelsDev}},
		{"DeepSeek with nothing spent", 0, Usage{}, "deepseek/deepseek-flash", peak, Cost{Source: Reported}},
		{"another provider's figure stands", 1.5, u, "anthropic/claude-haiku-5-5", peak, Cost{USD: 1.5, Source: Reported, Raw: 1.5}},
		{"a free model of another provider", 0, u, "opencode/deepseek-v4.1-flash-free", peak, Cost{Source: Reported}},
		{"a zero for a priced model is estimated", 0, u, "anthropic/claude-haiku-5-5", peak, Cost{USD: 0.6, Source: Estimated}},
		{"a zero without a model says nothing", 0, u, "", peak, Cost{Source: Unknown}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := opencodeCost(tt.reported, tt.usage, tt.model, tt.at)
			assert.Equal(t, tt.want.Source, got.Source)
			assert.InDelta(t, tt.want.USD, got.USD, 1e-9)
			assert.InDelta(t, tt.want.Raw, got.Raw, 1e-9)
		})
	}
}
