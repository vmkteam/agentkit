package claude

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vmkteam/agentkit/fakebin"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCPAdd(t *testing.T) {
	srv := MCPConfig{Type: "http", URL: "http://127.0.0.1:9/mcp?a=1&b=2", Headers: map[string]string{"Authorization": "Bearer ${TOKEN}"},
		HeadersHelper: "own mcp-headers"}

	t.Run("remove, then add-json, in the directory", func(t *testing.T) {
		dir := t.TempDir()
		bin := fakebin.Install(t, Bin, fakebin.Reply{Stdout: []byte("Added http MCP server own to local config\n")})
		require.NoError(t, MCP{Dir: dir, Scope: MCPLocal}.Add(t.Context(), "own", srv))

		calls := bin.Calls()
		require.Len(t, calls, 2)
		assert.Equal(t, []string{"mcp", "remove", "-s", "local", "--", "own"}, calls[0].Args)
		require.Len(t, calls[1].Args, 7)
		assert.Equal(t, []string{"mcp", "add-json", "-s", "local", "--", "own"}, calls[1].Args[:6])
		assert.JSONEq(t, `{"type":"http","url":"http://127.0.0.1:9/mcp?a=1&b=2","headers":{"Authorization":"Bearer ${TOKEN}"},"headersHelper":"own mcp-headers"}`,
			calls[1].Args[6])
		assert.Contains(t, calls[1].Args[6], "a=1&b=2", "no HTML escaping")
		pwd, _ := calls[1].Getenv("PWD")
		assert.Equal(t, dir, pwd)
	})

	t.Run("a server not there yet", func(t *testing.T) {
		bin := fakebin.Install(t, Bin, fakebin.Reply{}).
			On("remove", fakebin.Reply{Stderr: []byte(`No MCP server named "own" in user scope` + "\n"), Exit: 1})
		require.NoError(t, MCP{Dir: t.TempDir(), Scope: MCPUser}.Add(t.Context(), "own", MCPConfig{Command: "/bin/own", Args: []string{"mcp"}}))
		calls := bin.Calls()
		require.Len(t, calls, 2)
		assert.JSONEq(t, `{"command":"/bin/own","args":["mcp"]}`, calls[1].Args[6])
	})

	t.Run("a remove that fails otherwise stops the add", func(t *testing.T) {
		bin := fakebin.Install(t, Bin, fakebin.Reply{}).
			On("remove", fakebin.Reply{Stderr: []byte("Permission denied\n"), Exit: 1})
		err := MCP{Dir: t.TempDir(), Scope: MCPUser}.Add(t.Context(), "own", srv)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Permission denied")
		assert.Len(t, bin.Calls(), 1)
	})

	t.Run("a refused add says why", func(t *testing.T) {
		fakebin.Install(t, Bin, fakebin.Reply{}).
			On("add-json", fakebin.Reply{Stderr: []byte("Invalid configuration: url: Invalid url\n"), Exit: 1})
		err := MCP{Dir: t.TempDir(), Scope: MCPProject}.Add(t.Context(), "own", MCPConfig{Type: "http", URL: "not a url"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Invalid configuration")
	})

	t.Run("refused before claude, the server there kept", func(t *testing.T) {
		bin := fakebin.Install(t, Bin, fakebin.Reply{})
		for _, tt := range []struct {
			scope MCPScope
			name  string
			srv   MCPConfig
		}{
			{"global", "own", srv}, {MCPUser, "", srv}, {MCPUser, "a b", srv}, {MCPUser, "a.b", srv},
			{MCPUser, "own", MCPConfig{Type: "http"}}, {MCPUser, "own", MCPConfig{Type: "sse", Command: "/bin/own"}},
			{MCPUser, "own", MCPConfig{}}, {MCPUser, "own", MCPConfig{Type: "stdio", URL: "http://u"}},
		} {
			require.Error(t, MCP{Dir: t.TempDir(), Scope: tt.scope}.Add(t.Context(), tt.name, tt.srv), "%s %q %+v", tt.scope, tt.name, tt.srv)
		}
		assert.Empty(t, bin.Calls())
	})

	t.Run("a type of a later version is claude's to judge", func(t *testing.T) {
		bin := fakebin.Install(t, Bin, fakebin.Reply{})
		require.NoError(t, MCP{Dir: t.TempDir(), Scope: MCPUser}.Add(t.Context(), "own", MCPConfig{Type: "grpc"}))
		assert.Len(t, bin.Calls(), 2)
	})
}

func TestMCPRemove(t *testing.T) {
	bin := fakebin.Install(t, Bin, fakebin.Reply{Stdout: []byte("Removed MCP server -x from user config\n")}).
		On("gone", fakebin.Reply{Stderr: []byte(`No MCP server named "gone" in user scope`), Exit: 1})

	removed, err := MCP{Dir: t.TempDir(), Scope: MCPUser}.Remove(t.Context(), "-x")
	require.NoError(t, err)
	assert.True(t, removed)
	assert.Equal(t, []string{"mcp", "remove", "-s", "user", "--", "-x"}, bin.Last().Args, "a name like a flag after --")

	removed, err = MCP{Dir: t.TempDir(), Scope: MCPUser}.Remove(t.Context(), "gone")
	require.NoError(t, err)
	assert.False(t, removed)

	bin.On("warned", fakebin.Reply{Stderr: []byte("Warning: the config is old\n" + `No MCP server named "warned" in user scope`), Exit: 1})
	removed, err = MCP{Dir: t.TempDir(), Scope: MCPUser}.Remove(t.Context(), "warned")
	require.NoError(t, err, "a warning before it")
	assert.False(t, removed)
}

func TestMCPList(t *testing.T) {
	config := t.TempDir()
	t.Setenv(ConfigDirEnv, config)
	base := resolvedDir(t, t.TempDir())
	repo := filepath.Join(base, "repo")
	plain := filepath.Join(base, "plain")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "sub"), 0o750))
	require.NoError(t, os.MkdirAll(plain, 0o750))
	tree := filepath.Join(base, "tree") // a worktree: .git is a file
	require.NoError(t, os.MkdirAll(filepath.Join(tree, "sub"), 0o750))
	writeJSON(t, filepath.Join(tree, ".git"), "gitdir: "+filepath.Join(repo, ".git", "worktrees", "tree")+"\n")
	link := filepath.Join(base, "link")
	require.NoError(t, os.Symlink(repo, link))

	t.Run("missing files have none", func(t *testing.T) {
		for _, scope := range []MCPScope{MCPUser, MCPLocal, MCPProject} {
			servers, err := MCP{Dir: repo, Scope: scope}.List()
			require.NoError(t, err)
			assert.Empty(t, servers, scope)
			assert.NotNil(t, servers)
		}
	})

	writeJSON(t, filepath.Join(config, ".claude.json"), `{"numStartups":3,"mcpServers":{"web":{"type":"http","url":"http://u","headersHelper":"h"}},`+
		`"projects":{"`+repo+`":{"mcpServers":{"tool":{"command":"/bin/tool","args":["a"],"env":{"K":"v"},"timeout":"x"},`+
		`"odd":{"command":"/bin/odd","args":"x"}}},`+
		`"`+tree+`":{"mcpServers":{"w":{"command":"/bin/w"}}},`+
		`"`+plain+`":{"mcpServers":{"p":{"type":"sse","url":"http://p"}}}}}`)
	writeJSON(t, filepath.Join(repo, "sub", ".mcp.json"), `{"mcpServers":{"shared":{"type":"http","url":"http://s","headers":{"A":"b"}}}}`)

	// A field of a type it does not expect drops alone: odd keeps its command.
	inRepo := map[string]MCPConfig{"tool": {Command: "/bin/tool", Args: []string{"a"}, Env: map[string]string{"K": "v"}}, "odd": {Command: "/bin/odd"}}
	tests := []struct {
		name  string
		dir   string
		scope MCPScope
		want  map[string]MCPConfig
	}{
		{"user", repo, MCPUser, map[string]MCPConfig{"web": {Type: "http", URL: "http://u", HeadersHelper: "h"}}},
		{"local: the git root from a subdirectory", filepath.Join(repo, "sub"), MCPLocal, inRepo},
		{"local: through a link, by the real path", filepath.Join(link, "sub"), MCPLocal, inRepo},
		{"local: a worktree is its own root", filepath.Join(tree, "sub"), MCPLocal, map[string]MCPConfig{"w": {Command: "/bin/w"}}},
		{"local: outside git, the directory", plain, MCPLocal, map[string]MCPConfig{"p": {Type: "sse", URL: "http://p"}}},
		{"project: .mcp.json of the directory itself", filepath.Join(repo, "sub"), MCPProject,
			map[string]MCPConfig{"shared": {Type: "http", URL: "http://s", Headers: map[string]string{"A": "b"}}}},
		{"project: not the one of a subdirectory", repo, MCPProject, map[string]MCPConfig{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			servers, err := MCP{Dir: tt.dir, Scope: tt.scope}.List()
			require.NoError(t, err)
			assert.Equal(t, tt.want, servers)
		})
	}

	t.Run("Get", func(t *testing.T) {
		srv, ok, err := MCP{Dir: repo, Scope: MCPUser}.Get("web")
		require.NoError(t, err)
		assert.True(t, ok)
		assert.Equal(t, "http://u", srv.URL)
		_, ok, err = MCP{Dir: repo, Scope: MCPUser}.Get("tool")
		require.NoError(t, err)
		assert.False(t, ok, "another scope's")
	})

	t.Run("refused", func(t *testing.T) {
		_, err := MCP{Dir: repo, Scope: "global"}.List()
		require.Error(t, err)
		_, err = MCP{Dir: filepath.Join(base, "missing"), Scope: MCPLocal}.List()
		require.Error(t, err, "no directory, no project")
		writeJSON(t, filepath.Join(plain, ".mcp.json"), `[]`)
		_, err = MCP{Dir: plain, Scope: MCPProject}.List()
		require.Error(t, err, "not an object")
		assert.Contains(t, err.Error(), filepath.Join(plain, ".mcp.json"), "the file in the error")
	})
}

func writeJSON(t *testing.T, path, data string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
}

func resolvedDir(t *testing.T, dir string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)

	return r
}

// TestMCPEnv checks the servers of a Claude Code with an environment of its
// own, as a Host with Env runs one: its config, its claude, not this
// process's.
func TestMCPEnv(t *testing.T) {
	theirs := t.TempDir()
	bin := fakebin.Install(t, Bin, fakebin.Reply{}) // on PATH of the test
	path := os.Getenv("PATH")
	ours := fakebin.Install(t, Bin, fakebin.Reply{Exit: 1}) // before it on PATH: this process's
	t.Setenv(ConfigDirEnv, t.TempDir())
	writeJSON(t, filepath.Join(theirs, ".claude.json"), `{"mcpServers":{"web":{"type":"http","url":"http://u"}}}`)
	m := MCP{Dir: t.TempDir(), Scope: MCPUser, Env: []string{"PATH=" + path, ConfigDirEnv + "=" + theirs}}

	srv, ok, err := m.Get("web")
	require.NoError(t, err)
	assert.True(t, ok, "read from the config of Env")
	assert.Equal(t, "http://u", srv.URL)

	require.NoError(t, m.Add(t.Context(), "own", MCPConfig{Command: "/bin/own"}))
	assert.Empty(t, ours.Calls())
	require.Len(t, bin.Calls(), 2)
	dir, _ := bin.Last().Getenv(ConfigDirEnv)
	assert.Equal(t, theirs, dir, "claude writes there")

	_, _, err = MCP{Scope: MCPUser, Env: []string{"PATH=/nowhere"}}.Get("web")
	require.NoError(t, err, "reading needs no claude")
	_, err = MCP{Dir: t.TempDir(), Scope: MCPUser, Env: []string{"PATH=/nowhere"}}.Remove(t.Context(), "own")
	require.ErrorIs(t, err, exec.ErrNotFound)
}
