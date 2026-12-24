package agentkit

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestUsage(t *testing.T) {
	a := Usage{Input: 100, CachedInput: 2000, CacheWrite: 300, Output: 40, Reasoning: 10,
		CacheWrite5m: 100, CacheWrite1h: 200, WebSearches: 5, WebFetches: 7}
	b := Usage{Input: 1, CachedInput: 20, CacheWrite: 3, Output: 4, Reasoning: 1,
		CacheWrite5m: 1, CacheWrite1h: 2, WebSearches: 1, WebFetches: 2}

	t.Run("Add sums every field", func(t *testing.T) {
		assert.Equal(t, Usage{Input: 101, CachedInput: 2020, CacheWrite: 303, Output: 44, Reasoning: 11,
			CacheWrite5m: 101, CacheWrite1h: 202, WebSearches: 6, WebFetches: 9}, a.Add(b))
	})

	t.Run("Sub takes a cumulative count back to the run", func(t *testing.T) {
		assert.Equal(t, Usage{Input: 99, CachedInput: 1980, CacheWrite: 297, Output: 36, Reasoning: 9,
			CacheWrite5m: 99, CacheWrite1h: 198, WebSearches: 4, WebFetches: 5}, a.Sub(b))
	})

	t.Run("since: less what was spent, unless the count started over", func(t *testing.T) {
		assert.Equal(t, a.Sub(b), a.since(b))
		assert.Equal(t, b, b.since(a), "a count under the spent one is all the run's")
	})

	t.Run("Sub does not go below zero", func(t *testing.T) {
		// The count went down: the harness started the session over.
		got := b.Sub(a)
		assert.Equal(t, Usage{}, got)

		mixed := Usage{Input: 5, Output: 1}.Sub(Usage{Input: 2, Output: 7})
		assert.Equal(t, Usage{Input: 3}, mixed)
	})

	t.Run("Total does not count reasoning twice", func(t *testing.T) {
		assert.Equal(t, 100+2000+300+40, a.Total(), "nor the parts of the cache writes, nor requests")
	})

	t.Run("zero", func(t *testing.T) {
		assert.Equal(t, Usage{}, Usage{}.Add(Usage{}))
		assert.Equal(t, Usage{}, Usage{}.Sub(Usage{}))
		assert.Zero(t, Usage{}.Total())
	})
}
