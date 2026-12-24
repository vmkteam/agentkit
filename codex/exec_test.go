package codex

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExecArgs(t *testing.T) {
	asked := []string{"-c", `approval_policy="never"`}
	quiet := []string{"-c", "analytics.enabled=false", "-c", "feedback.enabled=false", "-c", "check_for_update_on_startup=false"}
	never := append(slices.Clone(asked), quiet...) // what a run without Telemetry passes after the approval policy
	isolated := []string{"--ignore-user-config", "--ignore-rules", "-c", "project_doc_max_bytes=0",
		"--disable", "apps", "--disable", "plugins", "--disable", "hooks"}
	cat := func(parts ...[]string) []string {
		var out []string
		for _, p := range parts {
			out = append(out, p...)
		}

		return out
	}
	newRun := func(sandbox string) []string {
		return []string{"exec", "--json", "--sandbox", sandbox, "--skip-git-repo-check", "--color", "never"}
	}
	tests := []struct {
		name string
		exec Exec
		want []string
	}{
		{"a new run with the defaults", Exec{}, cat(newRun("workspace-write"), never, []string{"-"})},
		{"read only", Exec{Access: ReadOnly}, cat(newRun("read-only"), never, []string{"-"})},
		{"full", Exec{Access: Full}, cat(newRun("danger-full-access"), never, []string{"-"})},
		{"model and effort", Exec{Model: "gpt-6-luna", Effort: "low"},
			cat(newRun("workspace-write"), []string{"--model=gpt-6-luna", "-c", `model_reasoning_effort="low"`}, never, []string{"-"})},
		{"a continued thread: the sandbox as an override, the id after --",
			Exec{Session: "01a26046-37e8-7d90-8c44-6dfa55ec3b0f", Access: ReadOnly, Model: "gpt-6-luna"},
			cat([]string{"exec", "resume", "--json", "--skip-git-repo-check", "-c", `sandbox_mode="read-only"`, "--model=gpt-6-luna"},
				never, []string{"--", "01a26046-37e8-7d90-8c44-6dfa55ec3b0f", "-"})},
		{"the latest thread of the directory",
			Exec{Continue: true},
			cat([]string{"exec", "resume", "--json", "--skip-git-repo-check", "-c", `sandbox_mode="workspace-write"`},
				never, []string{"--last", "-"})},
		{"an id that looks like a flag stays an id",
			Exec{Session: "--dangerously-bypass-approvals-and-sandbox"},
			cat([]string{"exec", "resume", "--json", "--skip-git-repo-check", "-c", `sandbox_mode="workspace-write"`},
				never, []string{"--", "--dangerously-bypass-approvals-and-sandbox", "-"})},
		{"network for a write run", Exec{Options: Options{Network: true}},
			cat(newRun("workspace-write"), never, []string{"-c", "sandbox_workspace_write.network_access=true", "-"})},
		{"no network switch for a read-only run", Exec{Access: ReadOnly, Options: Options{Network: true}},
			cat(newRun("read-only"), never, []string{"-"})},
		{"isolated", Exec{Isolated: true}, cat(newRun("workspace-write"), never, isolated, []string{"-"})},
		{"telemetry as the config says", Exec{Telemetry: true}, cat(newRun("workspace-write"), asked, []string{"-"})},
		{"instructions as a TOML string, a developer message",
			Exec{Instructions: "Answer in French.\nSay \"done\" at the end."},
			cat(newRun("workspace-write"), []string{"-c", `developer_instructions="Answer in French.\nSay \"done\" at the end."`}, never, []string{"-"})},
		{"instructions of a continued thread",
			Exec{Session: "s", Instructions: "be brief"},
			cat([]string{"exec", "resume", "--json", "--skip-git-repo-check", "-c", `sandbox_mode="workspace-write"`,
				"-c", `developer_instructions="be brief"`}, never, []string{"--", "s", "-"})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args, err := tt.exec.Args()
			require.NoError(t, err)
			assert.Equal(t, tt.want, args)
		})
	}

	t.Run("an access that is none", func(t *testing.T) {
		for _, a := range []Access{"readonly", "read-only", "workspace-write"} { // the last two are Codex's own words
			_, err := Exec{Access: a}.Args()
			require.ErrorIs(t, err, ErrAccess, a)
		}
	})

	t.Run("MCP: three kinds of headers", func(t *testing.T) {
		e := Exec{MCP: []MCPServer{{Name: "tracker", URL: "https://mcp.example.com/mcp", Headers: map[string]string{
			"Authorization": "Bearer ${TRACKER_TOKEN}",
			"X-Api-Key":     "${TRACKER_KEY}",
			"X-Team":        `core "a"`,
		}}}}
		args, err := e.Args()
		require.NoError(t, err)
		assert.Equal(t, cat(newRun("workspace-write"), never, []string{
			"-c", `mcp_servers.tracker.url="https://mcp.example.com/mcp"`,
			"-c", `mcp_servers.tracker.default_tools_approval_mode="approve"`,
			"-c", `mcp_servers.tracker.bearer_token_env_var="TRACKER_TOKEN"`,
			"-c", `mcp_servers.tracker.env_http_headers={ "X-Api-Key" = "TRACKER_KEY" }`,
			"-c", `mcp_servers.tracker.http_headers={ "X-Team" = "core \"a\"" }`,
			"-",
		}), args)
	})

	t.Run("MCP: what Codex cannot take", func(t *testing.T) {
		for name, s := range map[string]MCPServer{
			"a variable inside text":     {Name: "x", URL: "http://x", Headers: map[string]string{"X-Key": "key-${K}"}},
			"Bearer on another header":   {Name: "x", URL: "http://x", Headers: map[string]string{"X-Auth": "Bearer ${K}"}},
			"two variables":              {Name: "x", URL: "http://x", Headers: map[string]string{"X-Key": "${A}${B}"}},
			"a name that is no TOML key": {Name: "my.server", URL: "http://x"},
			"a name with spaces":         {Name: "my server", URL: "http://x"},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := Exec{MCP: []MCPServer{s}}.Args()
				require.ErrorIs(t, err, ErrMCP)
			})
		}
	})

	t.Run("MCP: a read-only run approves no tool", func(t *testing.T) {
		args, err := Exec{Access: ReadOnly, MCP: []MCPServer{{Name: "x", URL: "http://x"}}}.Args()
		require.NoError(t, err)
		assert.Contains(t, args, `mcp_servers.x.url="http://x"`)
		assert.Contains(t, args, `mcp_servers.x.default_tools_approval_mode="prompt"`)
	})

	t.Run("MCP: a read-only run approves the tools of an allowed server", func(t *testing.T) {
		args, err := Exec{Access: ReadOnly, MCP: []MCPServer{
			{Name: "x", URL: "http://x", Allow: true},
			{Name: "y", URL: "http://y"},
		}}.Args()
		require.NoError(t, err)
		assert.Contains(t, args, `mcp_servers.x.default_tools_approval_mode="approve"`)
		assert.Contains(t, args, `mcp_servers.y.default_tools_approval_mode="prompt"`)
	})

	t.Run("no secret value in the arguments", func(t *testing.T) {
		e := Exec{MCP: []MCPServer{{Name: "x", URL: "http://x", Headers: map[string]string{"Authorization": "Bearer ${TOKEN}"}}}}
		args, err := e.Args()
		require.NoError(t, err)
		assert.Contains(t, args, `mcp_servers.x.bearer_token_env_var="TOKEN"`)
	})
}

func TestParseVersion(t *testing.T) {
	tests := []struct {
		out, want string
		ok        bool
	}{
		{"codex-cli 0.175.0\n", "0.175.0", true},
		{"0.171.0", "0.171.0", true},
		{"codex: command not found", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.out, func(t *testing.T) {
			v, err := ParseVersion(tt.out)
			assert.Equal(t, tt.want, v)
			assert.Equal(t, tt.ok, err == nil, "%v", err)
		})
	}
}

func TestNoSession(t *testing.T) {
	// The stderr of exec resume of a thread Codex does not have, 0.175.0.
	assert.True(t, NoSession("Error: thread/resume: thread/resume failed: no rollout found for thread id "+
		"3f1c2a9e-0000-4000-8000-000000000001 (code -32600)\n"))
	assert.False(t, NoSession("Error: unexpected status 401 Unauthorized"))
	assert.False(t, NoSession(""))
}

func TestNotLoggedIn(t *testing.T) {
	assert.True(t, NotLoggedIn("Not logged in\n"), "0.175.0 without a login")
	assert.False(t, NotLoggedIn("Error: failed to read auth.json: permission denied"))
}
