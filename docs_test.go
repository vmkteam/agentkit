package agentkit

import (
	"os"
	"testing"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/opencode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDocVersions checks the versions the documents name against the
// constants: a new release changes both.
func TestDocVersions(t *testing.T) {
	for _, file := range []string{"README.md", "docs/capabilities.md"} {
		text, err := os.ReadFile(file)
		require.NoError(t, err)
		for _, row := range []string{
			"| Claude Code | " + claude.MinVersion + " | " + claude.TestedVersion + " |\n",
			"| Codex | " + codex.MinVersion + " | " + codex.TestedVersion + " |\n",
			"| opencode | " + opencode.MinVersion + " | " + opencode.TestedVersion + " |\n",
		} {
			assert.Contains(t, string(text), row, file)
		}
	}
}
