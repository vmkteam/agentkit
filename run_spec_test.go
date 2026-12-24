package agentkit

import (
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/claude/claudetest"
	"github.com/vmkteam/agentkit/codex/codextest"
	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/opencode"
	"github.com/vmkteam/agentkit/opencode/opencodetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRunInstructionsAndAllow checks that the instructions and an allowed MCP
// server of a read-only run reach each harness as it takes them.
func TestRunInstructionsAndAllow(t *testing.T) {
	const instructions = "Answer in French."
	mcp := []MCPServer{{Name: "tracker", URL: "http://127.0.0.1:1/mcp", Allow: true}, {Name: "docs", URL: "http://127.0.0.1:2/mcp"}}
	tests := []struct {
		name    string
		install func(t *testing.T) *fakebin.Bin
		spec    Spec
		check   func(t *testing.T, c fakebin.Call)
	}{
		{"claude: the system prompt, the server's tools allowed", func(t *testing.T) *fakebin.Bin {
			return claudetest.Install(t, "exec-ok")
		}, claudeSpec("prompt-7731"), func(t *testing.T, c fakebin.Call) {
			assert.Equal(t, "prompt-7731", c.Stdin)
			assert.Contains(t, c.Args, "--append-system-prompt="+instructions)
			assert.Contains(t, c.Args, "--allowedTools=mcp__tracker")
		}},
		{"codex: a developer message, the server's tools approved", func(t *testing.T) *fakebin.Bin {
			return codextest.Install(t, "exec-ok")
		}, codexSpec("prompt-7731"), func(t *testing.T, c fakebin.Call) {
			assert.Equal(t, "prompt-7731", c.Stdin)
			assert.Contains(t, c.Args, `developer_instructions="`+instructions+`"`)
			assert.Contains(t, c.Args, `mcp_servers.tracker.default_tools_approval_mode="approve"`)
			assert.Contains(t, c.Args, `mcp_servers.docs.default_tools_approval_mode="prompt"`)
		}},
		{"opencode: before the prompt, the server's tools allowed", func(t *testing.T) *fakebin.Bin {
			return opencodetest.Install(t, "run-ok")
		}, opencodeSpec("prompt-7731"), func(t *testing.T, c fakebin.Call) {
			assert.Equal(t, "<instructions>\n"+instructions+"\n</instructions>\n\nprompt-7731", c.Stdin)
			content, _ := c.Getenv(opencode.ConfigEnv)
			assert.Contains(t, content, `{"action":"tracker_*","resource":"*","effect":"allow"}`)
			assert.NotContains(t, content, `"docs_*"`)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := tt.install(t)
			s := tt.spec
			s.Instructions, s.Access, s.MCP = instructions, ReadOnly, mcp
			_, err := Run(t.Context(), s)
			require.NoError(t, err)
			tt.check(t, fake.Last())
			assert.NotContains(t, strings.Join(fake.Last().Args, " "), "prompt-7731", "the prompt stays out of the arguments")
		})
	}
}
