package agentkit_test

import (
	"fmt"
	"time"

	"github.com/vmkteam/agentkit"
)

// A run's tokens priced where the harness gave no cost, and a failure told
// apart: a used-up subscription is not retried, it is waited out.
func Example() {
	u := agentkit.Usage{Input: 1_200, CachedInput: 48_000, CacheWrite: 2_000, Output: 900}
	cost := agentkit.Cost{Source: agentkit.Unknown}
	if p, ok := agentkit.PriceOf("anthropic/claude-sonnet-4-6"); ok {
		cost = agentkit.Cost{USD: p.Cost(u), Source: agentkit.Estimated}
	}
	fmt.Printf("$%.4f %s\n", cost.USD, cost.Source)

	f := agentkit.NewFailure(agentkit.Claude, "rate_limit", 429, "You've hit your session limit · resets 1am (Europe/Moscow)")
	fmt.Println(f.Reason, f.IsTransient(), !f.ResetAt.IsZero())
	// Output:
	// $0.0390 estimated
	// quota false true
}

// DeepSeek bills at half outside its peak hours.
func ExamplePriceAt() {
	night := time.Date(2026, 12, 22, 20, 0, 0, 0, time.UTC)
	peak, _ := agentkit.PriceOf("deepseek-v4-pro")
	now, ok := agentkit.PriceAt("deepseek-v4-pro", night)
	fmt.Println(ok, now.Input == peak.Input/2)

	_, ok = agentkit.PriceOf("claude-opus-99") // not a guess by the family
	fmt.Println(ok)
	// Output:
	// true true
	// false
}

// An environment without the session it was taken in, for a harness started
// from a hook or from a tool of another one.
func ExampleWithoutSessionEnv() {
	env := []string{"PATH=/usr/bin", "CLAUDE_CODE_SESSION_ID=5d4e5a41", "CODEX_THREAD_ID=01a29812"}
	fmt.Println(agentkit.WithoutSessionEnv(env))
	// Output: [PATH=/usr/bin]
}
