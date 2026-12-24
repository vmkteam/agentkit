package codex

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigPaths(t *testing.T) {
	assert.Equal(t, filepath.Join("/h", "config.toml"), UserConfigPath("/h"))
	assert.Equal(t, filepath.Join("/p", ".codex", "config.toml"), ProjectConfigPath("/p"))
}

func TestConfigWrite(t *testing.T) {
	t.Run("a new file: its directory, 0600, then no write when nothing changed", func(t *testing.T) {
		path := ProjectConfigPath(t.TempDir())
		c, err := ReadConfig(path)
		require.NoError(t, err, "a missing file is an empty config")
		require.NoError(t, c.Set([]string{"model"}, "gpt-6-sol"))
		changed, err := c.Write(path)
		require.NoError(t, err)
		assert.True(t, changed)
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		assert.Equal(t, "model = \"gpt-6-sol\"\n", readFile(t, path))

		again, err := ReadConfig(path)
		require.NoError(t, err)
		changed, err = again.Write(path)
		require.NoError(t, err)
		assert.False(t, changed)
		entries, err := os.ReadDir(filepath.Dir(path))
		require.NoError(t, err)
		assert.Len(t, entries, 1, "no temporary file left")
	})

	t.Run("an old file keeps its mode and its text, a link stays a link", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "dotfiles", "config.toml")
		require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o750))
		require.NoError(t, os.WriteFile(target, []byte("# mine\nmodel = \"o3\" # the model\n"), 0o644)) //nolint:gosec // a mode to keep
		path := UserConfigPath(dir)
		require.NoError(t, os.Symlink(filepath.Join("dotfiles", "config.toml"), path))

		c, err := ReadConfig(path)
		require.NoError(t, err)
		require.NoError(t, c.Set([]string{"analytics", "enabled"}, false))
		_, err = c.Write(path)
		require.NoError(t, err)

		info, err := os.Lstat(path)
		require.NoError(t, err)
		assert.Equal(t, os.ModeSymlink, info.Mode().Type())
		info, err = os.Stat(target)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
		assert.Equal(t, "# mine\nmodel = \"o3\" # the model\n\n[analytics]\nenabled = false\n", readFile(t, target))
	})

	t.Run("a file written since it was read", func(t *testing.T) {
		path := UserConfigPath(t.TempDir())
		c, err := ReadConfig(path)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, []byte("[projects.\"/p\"]\ntrust_level = \"trusted\"\n"), 0o600))
		require.NoError(t, c.Set([]string{"model"}, "o3"))
		_, err = c.Write(path)
		require.ErrorIs(t, err, ErrConfigChanged)

		_, err = (&Config{}).Write(path)
		require.NoError(t, err, "a config not read from the file does not check it")
	})

	t.Run("a file that is no TOML is not read", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.toml")
		require.NoError(t, os.WriteFile(path, []byte("model = \n"), 0o600))
		_, err := ReadConfig(path)
		require.ErrorContains(t, err, path)
	})

	t.Run("a directory in place of the file", func(t *testing.T) {
		_, err := ReadConfig(t.TempDir())
		require.Error(t, err)
	})
}

func TestConfigSet(t *testing.T) {
	c, err := parseConfig([]byte("# keep\nmodel = \"o3\"\n"))
	require.NoError(t, err)

	require.NoError(t, c.Set([]string{"model"}, "gpt-6-sol"))
	require.NoError(t, c.Set([]string{"sandbox_workspace_write", "network_access"}, true))
	require.NoError(t, c.Set([]string{"projects", "/home/dev/a.b", "trust_level"}, "trusted"))
	assert.Equal(t, "gpt-6-sol", c.Value("model"))
	assert.Equal(t, true, c.Value("sandbox_workspace_write", "network_access"))
	assert.Equal(t, "trusted", c.Value("projects", "/home/dev/a.b", "trust_level"))
	assert.Nil(t, c.Value("nothing"))

	require.NoError(t, c.Unset("sandbox_workspace_write"))
	require.NoError(t, c.Unset("nothing", "here"))
	assert.Equal(t, "# keep\nmodel = \"gpt-6-sol\"\n\n[projects.\"/home/dev/a.b\"]\ntrust_level = \"trusted\"\n", string(c.bytes()))

	t.Run("errors change nothing", func(t *testing.T) {
		before := string(c.bytes())
		require.Error(t, c.Set([]string{"x"}, 1.5), "no literal of a float")
		require.Error(t, c.Set(nil, "x"))
		require.Error(t, c.Set([]string{"a", ""}, "x"))
		require.Error(t, c.Unset())
		assert.Equal(t, before, string(c.bytes()))
	})

	t.Run("a key the config holds in another form", func(t *testing.T) {
		c, err := parseConfig([]byte("tools.web_search.enabled = true\n"))
		require.NoError(t, err)
		err = c.Set([]string{"tools", "web_search", "enabled"}, false)
		require.ErrorIs(t, err, ErrConfigMerge)
		assert.ErrorContains(t, err, "tools.web_search.enabled")
	})

	t.Run("KeepRelease: the daemon's updates and the TUI's offer off, the rest as it was", func(t *testing.T) {
		c, err := parseConfig([]byte("# keep\nmodel = \"o3\"\n\n[features]\nplugins = false\n"))
		require.NoError(t, err)
		require.NoError(t, c.KeepRelease())
		assert.Equal(t, false, c.Value("features", "daemon_updates"))
		assert.Equal(t, false, c.Value("check_for_update_on_startup"))
		assert.Equal(t, false, c.Value("features", "plugins"))
		assert.Equal(t, "o3", c.Value("model"))
		before := string(c.bytes())
		require.NoError(t, c.KeepRelease())
		assert.Equal(t, before, string(c.bytes()), "a second time changes nothing")
		assert.Equal(t, "# keep\nmodel = \"o3\"\ncheck_for_update_on_startup = false\n\n[features]\nplugins = false\ndaemon_updates = false\n", before)
	})

	t.Run("NoUserInput", func(t *testing.T) {
		var c Config
		require.NoError(t, c.NoUserInput())
		assert.Equal(t, false, c.Value("tools", "experimental_request_user_input", "enabled"))
		assert.Equal(t, "[tools.experimental_request_user_input]\nenabled = false\n", string(c.bytes()))
	})

	t.Run("the zero value is an empty config", func(t *testing.T) {
		var c Config
		assert.Nil(t, c.Value("model"))
		require.NoError(t, c.Set([]string{"model"}, "o3"))
		assert.Equal(t, "model = \"o3\"\n", string(c.bytes()))
	})
}

func TestConfigMCPServer(t *testing.T) {
	const src = `# servers
[mcp_servers.docs] # the docs
url = "http://old/mcp"
bearer_token_env_var = "DOCS_TOKEN"
startup_timeout_sec = 20

[mcp_servers.docs.http_headers]
X-Old = "1"

[mcp_servers.search]
command = "search-mcp"
`
	c, err := parseConfig([]byte(src))
	require.NoError(t, err)

	require.NoError(t, c.SetMCPServer("docs", MCPServerConfig{
		URL:               "http://docs/mcp",
		BearerTokenEnvVar: "NEW_TOKEN",
		EnvHTTPHeaders:    map[string]string{"X-User": "USER"},
		HTTPHeaders:       map[string]string{"X-Project": "app"},
		HTTPHeadersHelper: "agent mcp-headers",
		ToolsApproval:     ToolsApprove,
	}))
	assert.Equal(t, `# servers
[mcp_servers.docs] # the docs
url = "http://docs/mcp"
bearer_token_env_var = "NEW_TOKEN"
startup_timeout_sec = 20
http_headers = { "X-Project" = "app" }
env_http_headers = { "X-User" = "USER" }
http_headers_helper = "agent mcp-headers"
default_tools_approval_mode = "approve"

[mcp_servers.search]
command = "search-mcp"
`, string(c.bytes()), "the keys of the server set, its other keys and the comments kept")

	t.Run("a stdio server in place of an HTTP one: the HTTP keys go", func(t *testing.T) {
		stdio, err := parseConfig(c.bytes())
		require.NoError(t, err)
		require.NoError(t, stdio.SetMCPServer("docs", MCPServerConfig{Command: "docs-mcp", Args: []string{"--stdio"}, Env: map[string]string{"A": "1"}}))
		assert.Equal(t, map[string]any{
			"command": "docs-mcp", "args": []any{"--stdio"}, "env": map[string]any{"A": "1"}, "startup_timeout_sec": int64(20),
		}, stdio.Value("mcp_servers", "docs"))
	})

	t.Run("the keys of the other transport go, the shared stay", func(t *testing.T) {
		tests := []struct {
			name, key string
			s         MCPServerConfig
		}{
			{"stdio", "bearer_token_env_var", MCPServerConfig{Command: "x"}},
			{"stdio", "bearer_token", MCPServerConfig{Command: "x"}},
			{"stdio", "env_http_headers", MCPServerConfig{Command: "x"}},
			{"stdio", "oauth_resource", MCPServerConfig{Command: "x"}},
			{"http", "env_vars", MCPServerConfig{URL: "http://x"}},
			{"http", "cwd", MCPServerConfig{URL: "http://x"}},
		}
		for _, tt := range tests {
			t.Run(tt.name+" "+tt.key, func(t *testing.T) {
				c, err := parseConfig([]byte("[mcp_servers.s]\nurl = \"http://old\"\ncommand = \"old\"\n" + tt.key + " = \"v\"\nscopes = [\"a\"]\n"))
				require.NoError(t, err)
				require.NoError(t, c.SetMCPServer("s", tt.s))
				server, _ := c.Value("mcp_servers", "s").(map[string]any)
				assert.NotContains(t, server, tt.key)
				assert.Equal(t, []any{"a"}, server["scopes"], "a key of both stays")
			})
		}
	})

	t.Run("a new server goes to the end", func(t *testing.T) {
		c, err := parseConfig([]byte(src))
		require.NoError(t, err)
		require.NoError(t, c.SetMCPServer("new-one", MCPServerConfig{URL: "http://new/mcp"}))
		assert.Equal(t, src+"\n[mcp_servers.new-one]\nurl = \"http://new/mcp\"\n", string(c.bytes()))
	})

	t.Run("remove: the table with its subtables", func(t *testing.T) {
		c, err := parseConfig([]byte(src))
		require.NoError(t, err)
		require.NoError(t, c.RemoveMCPServer("docs"))
		assert.Equal(t, "# servers\n[mcp_servers.search]\ncommand = \"search-mcp\"\n", string(c.bytes()))
		require.NoError(t, c.RemoveMCPServer("none"))
	})

	t.Run("refused", func(t *testing.T) {
		tests := []struct {
			name, server string
			s            MCPServerConfig
		}{
			{"a name that is no bare key", "my docs", MCPServerConfig{URL: "http://x"}},
			{"neither a command nor a URL", "docs", MCPServerConfig{}},
			{"both", "docs", MCPServerConfig{URL: "http://x", Command: "x"}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				c, err := parseConfig([]byte(src))
				require.NoError(t, err)
				require.ErrorIs(t, c.SetMCPServer(tt.server, tt.s), ErrMCP)
				assert.Equal(t, src, string(c.bytes()))
			})
		}
	})

	t.Run("an inline server: ErrConfigMerge, the file as it was", func(t *testing.T) {
		inline := "[mcp_servers]\ndocs = { url = \"x\" }\n"
		c, err := parseConfig([]byte(inline))
		require.NoError(t, err)
		require.ErrorIs(t, c.SetMCPServer("docs", MCPServerConfig{URL: "http://docs/mcp"}), ErrConfigMerge)
		assert.Equal(t, inline, string(c.bytes()))

		require.NoError(t, c.RemoveMCPServer("docs"), "a removal of an inline server fits")
		assert.Equal(t, "[mcp_servers]\n", string(c.bytes()))
	})
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)

	return string(b)
}
