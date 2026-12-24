package agentkit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPriceOfDonorModels walks every model the copies this table replaced
// priced, with the price they used. Where the table differs, why says so.
func TestPriceOfDonorModels(t *testing.T) {
	// The copies knew four prices: the hour's write and the long tier are new here.
	type base struct{ Input, CachedInput, CacheWrite, Output float64 }
	gpt56 := base{Input: 5, CachedInput: 0.5, CacheWrite: 6.25, Output: 30}
	flash := base{Input: 0.3, CachedInput: 0.006, CacheWrite: 0.3, Output: 1.2}

	tests := []struct {
		model string
		donor base // the price of the copy
		want  base // the price here; zero with found=false for a model left out
		found bool
		why   string // required when want differs from donor
	}{
		// Claude.
		{model: "claude-fable-5-1", donor: base{10, 0.25, 12.5, 50}, want: base{10, 0.25, 12.5, 50}, found: true},
		{model: "claude-fable-5", donor: base{10, 1, 12.5, 50}, want: base{10, 1, 12.5, 50}, found: true},
		{model: "claude-opus-5-5", donor: base{4, 0.2, 5, 20}, want: base{4, 0.2, 5, 20}, found: true},
		{model: "claude-opus-5", donor: base{5, 0.5, 6.25, 25}, want: base{5, 0.5, 6.25, 25}, found: true},
		{model: "claude-opus-4-8", donor: base{5, 0.5, 6.25, 25}, want: base{5, 0.5, 6.25, 25}, found: true},
		{model: "claude-sonnet-5", donor: base{2, 0.2, 2.5, 10}, want: base{2, 0.2, 2.5, 10}, found: true},
		{model: "claude-sonnet-4-6", donor: base{3, 0.3, 3.75, 15}, want: base{3, 0.3, 3.75, 15}, found: true},
		{model: "claude-haiku-4-5", donor: base{1, 0.1, 1.25, 5}, want: base{1, 0.1, 1.25, 5}, found: true},
		{model: "claude-haiku-4-5-20251001", donor: base{1, 0.1, 1.25, 5}, want: base{1, 0.1, 1.25, 5}, found: true},
		{model: "opus", donor: base{5, 0.5, 6.25, 25},
			why: "a family alias of the claude CLI names whatever model is current; a guess by family is what this table refuses"},
		{model: "sonnet", donor: base{2, 0.2, 2.5, 10}, why: "a family alias, as opus"},
		{model: "haiku", donor: base{1, 0.1, 1.25, 5}, why: "a family alias, as opus"},
		{model: "fable", donor: base{10, 0.25, 12.5, 50}, why: "a family alias, as opus"},

		// OpenAI.
		{model: "gpt-6-astra", donor: base{10, 1, 12.5, 50}, want: base{10, 1, 12.5, 50}, found: true},
		{model: "gpt-6-sol", donor: base{2, 0.2, 2.5, 10}, want: base{2, 0.2, 2.5, 10}, found: true},
		{model: "gpt-6-luna", donor: base{0.1, 0.01, 0.125, 0.5}, want: base{0.1, 0.01, 0.125, 0.5}, found: true},
		{model: "gpt-5.6", donor: base{4, 0.4, 5, 20}, want: gpt56, found: true,
			why: "the copies had the promotional price that ran through 2026-11-21; LiteLLM has the standard one"},
		{model: "gpt-5.6-sol", donor: base{4, 0.4, 5, 20}, want: gpt56, found: true, why: "the promotion, as gpt-5.6"},
		{model: "gpt-5.6-terra", donor: base{2, 0.2, 2.5, 12}, want: base{2, 0.2, 2.5, 12}, found: true},
		{model: "gpt-5.6-luna", donor: base{0.2, 0.02, 0.25, 1.2}, want: base{0.2, 0.02, 0.25, 1.2}, found: true},
		{model: "gpt-5.5", donor: base{5, 0.5, 5, 30}, want: base{5, 0.5, 5, 30}, found: true},
		{model: "gpt-5.5-pro", donor: base{30, 30, 30, 180}, want: base{30, 30, 30, 180}, found: true},
		{model: "gpt-5.4", donor: base{2.5, 0.25, 2.5, 15}, want: base{2.5, 0.25, 2.5, 15}, found: true},
		{model: "gpt-5.4-mini", donor: base{0.75, 0.075, 0.75, 4.5}, want: base{0.75, 0.075, 0.75, 4.5}, found: true},
		{model: "gpt-5.4-nano", donor: base{0.2, 0.02, 0.2, 1.25}, want: base{0.2, 0.02, 0.2, 1.25}, found: true},
		{model: "gpt-5.4-pro", donor: base{30, 30, 30, 180}, want: base{30, 30, 30, 180}, found: true},
		{model: "gpt-5.3-codex", donor: base{1.75, 0.175, 1.75, 14}, want: base{1.75, 0.175, 1.75, 14}, found: true},
		{model: "codex-default", donor: base{10, 1, 12.5, 50},
			why: "a placeholder for codex run without -m; which model that is, the codex package knows"},

		// DeepSeek, peak rates.
		{model: "deepseek-v4-pro", donor: base{1.32, 0.044, 1.32, 3.96}, want: base{1.32, 0.044, 1.32, 3.96}, found: true},
		{model: "deepseek-flash", donor: flash, want: flash, found: true},
		{model: "deepseek-v4-flash", donor: flash, want: flash, found: true},
		{model: "deepseek-chat", donor: flash, want: flash, found: true},
		{model: "deepseek-reasoner", donor: flash, want: flash, found: true},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			p, ok := PriceOf(tt.model)
			got := base{Input: p.Input, CachedInput: p.CachedInput, CacheWrite: p.CacheWrite, Output: p.Output}
			assert.Equal(t, tt.found, ok)
			assert.Equal(t, tt.want, got) // exact: the generator rounds to a millionth and prints the shortest form
			if tt.want != tt.donor {
				assert.NotEmpty(t, tt.why, "the price differs from the copy's: say why")
			}
		})
	}
}

func TestPriceOf(t *testing.T) {
	tests := []struct {
		name  string
		model string
		found bool
	}{
		{"opencode's provider prefix", "anthropic/claude-sonnet-4-6", true},
		{"spaces around", " claude-sonnet-4-6\n", true},
		{"a date suffix of a model in the table without it", "claude-sonnet-4-6-20991231", true},
		{"a dated OpenAI id", "gpt-5.4-2026-03-05", true},
		{"a provider prefix and a date", "openai/gpt-5.4-2026-03-05", true},
		{"an unknown model", "claude-sonnet-9", false},
		{"no guess by family", "claude-opus", false},
		{"a prefix of another provider is not stripped", "opencode/claude-sonnet-4-6", false},
		{"empty", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, ok := PriceOf(tt.model)
			assert.Equal(t, tt.found, ok)
			if !tt.found {
				assert.Zero(t, p)
			}
		})
	}

	t.Run("a correction wins over the generated table", func(t *testing.T) {
		gen, ok := generatedPrices["deepseek-chat"]
		require.True(t, ok)
		p, _ := PriceOf("deepseek-chat")
		assert.NotEqual(t, gen, p)
		assert.Equal(t, corrections["deepseek-chat"], p)
	})
}

func TestPriceCost(t *testing.T) {
	p := Price{Input: 3, CachedInput: 0.3, CacheWrite: 3.75, Output: 15}

	t.Run("every field at its own rate", func(t *testing.T) {
		u := Usage{Input: 1_000_000, CachedInput: 2_000_000, CacheWrite: 1_000_000, Output: 100_000, Reasoning: 50_000}
		assert.InDelta(t, 3+0.6+3.75+1.5, p.Cost(u), 1e-9, "reasoning is inside output")
	})

	t.Run("zero usage costs nothing", func(t *testing.T) {
		assert.Zero(t, p.Cost(Usage{}))
	})

	t.Run("the hour's write at its own rate", func(t *testing.T) {
		hourly := Price{Input: 3, CachedInput: 0.3, CacheWrite: 3.75, CacheWrite1h: 6, Output: 15}
		u := Usage{CacheWrite: 3_000_000, CacheWrite5m: 1_000_000, CacheWrite1h: 2_000_000}
		assert.InDelta(t, 3.75+2*6, hourly.Cost(u), 1e-9)
		assert.InDelta(t, 3*3.75, p.Cost(u), 1e-9, "a model without an hour's price bills it as the short write")
		assert.InDelta(t, 3*3.75, hourly.Cost(Usage{CacheWrite: 3_000_000}), 1e-9, "a write of unknown term is the short one")
	})

	t.Run("a long request pays the long rates for all of it", func(t *testing.T) {
		haiku, ok := PriceOf("claude-haiku-5-5")
		require.True(t, ok)
		require.Equal(t, 100_000, haiku.LongAbove)

		short := Usage{Input: 10_000, CachedInput: 80_000, CacheWrite: 10_000, Output: 1_000}
		long := Usage{Input: 10_000, CachedInput: 80_000, CacheWrite: 10_001, Output: 1_000}
		assert.InDelta(t, haiku.Cost(short), haiku.RequestCost(short), 1e-12, "a prompt of exactly the size is short")
		assert.InDelta(t, (10_000*0.5+80_000*0.05+10_001*0.625+1_000*2.5)/1e6, haiku.RequestCost(long), 1e-12)
		assert.Less(t, haiku.Cost(long), haiku.RequestCost(long), "a sum of requests is priced as short")
	})
}

func TestPriceAt(t *testing.T) {
	flash, ok := PriceOf("deepseek-flash")
	require.True(t, ok)
	half := Price{Input: flash.Input / 2, CachedInput: flash.CachedInput / 2, CacheWrite: flash.CacheWrite / 2, Output: flash.Output / 2}
	sunday := func(month, day, hour int) time.Time {
		return time.Date(2026, time.Month(month), day, hour, 0, 0, 0, time.UTC)
	}
	utc := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC) } // the 7th is a Monday

	tests := []struct {
		name  string
		model string
		at    time.Time
		want  Price
	}{
		{"the first peak window", "deepseek-flash", utc(7, 2, 0), flash},
		{"the second peak window", "deepseek-flash", utc(7, 9, 59), flash},
		{"between the windows", "deepseek-flash", utc(7, 4, 0), half},
		{"after the second window", "deepseek-flash", utc(7, 10, 0), half},
		{"before the first window", "deepseek-flash", utc(7, 0, 59), half},
		{"a Saturday in a window's hours", "deepseek-flash", utc(12, 2, 0), half},
		{"by UTC, whatever the zone", "deepseek-flash", time.Date(2026, 12, 7, 5, 0, 0, 0, time.FixedZone("MSK", 3*3600)), flash},
		{"opencode's provider prefix", "deepseek/deepseek-flash", utc(7, 12, 0), half},
		{"another provider's model keeps its rates", "claude-haiku-4-5", utc(7, 12, 0), Price{Input: 1, CachedInput: 0.1, CacheWrite: 1.25, Output: 5}},
		{"before off-peak rates began", "deepseek-flash", sunday(8, 16, 15), flash},
		{"once off-peak rates began", "deepseek-flash", sunday(8, 16, 16), half},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := PriceAt(tt.model, tt.at)
			require.True(t, ok)
			assert.InDelta(t, tt.want.Input, got.Input, 1e-12)
			assert.InDelta(t, tt.want.CachedInput, got.CachedInput, 1e-12)
			assert.InDelta(t, tt.want.CacheWrite, got.CacheWrite, 1e-12)
			assert.InDelta(t, tt.want.Output, got.Output, 1e-12)
		})
	}

	t.Run("the long tier and the hour's write are halved too", func(t *testing.T) {
		p := Price{Input: 2, CacheWrite1h: 4, LongAbove: 10, Long: Rates{Input: 6, CacheWrite1h: 8}}
		assert.Equal(t, Price{Input: 1, CacheWrite1h: 2, LongAbove: 10, Long: Rates{Input: 3, CacheWrite1h: 4}}, p.half())
	})

	t.Run("a model not in the table", func(t *testing.T) {
		_, ok := PriceAt("deepseek-nonexistent-9", utc(7, 12, 0))
		assert.False(t, ok)
	})
}
