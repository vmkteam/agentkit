package agentkit

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWithoutSessionEnv(t *testing.T) {
	env := []string{
		"HOME=/h", "CLAUDECODE=1", "CLAUDE_CODE_MESSAGING_TOKEN=t", "CLAUDE_CONFIG_DIR=/c", "AI_AGENT=claude-code",
		"ANTHROPIC_API_KEY=k", "CODEX_THREAD_ID=th", "CODEX_HOME=/x", "OPENCODE_SESSION_ID=ses_1", "PATH=/bin", "NOEQUALS",
	}
	got := WithoutSessionEnv(env)
	assert.Equal(t, []string{"HOME=/h", "CLAUDE_CONFIG_DIR=/c", "ANTHROPIC_API_KEY=k", "CODEX_HOME=/x", "PATH=/bin", "NOEQUALS"}, got)
	assert.Len(t, env, 11, "the caller's list is not changed")

	vars := SessionVars()
	assert.True(t, slices.IsSorted(vars))
	assert.Len(t, vars, len(slices.Compact(slices.Clone(vars))), "once each: AI_AGENT is of two harnesses")
}
