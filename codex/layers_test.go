package codex

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tree writes files under root: a path ending in / is a directory.
func tree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, content := range files {
		path := filepath.Join(root, rel)
		if rel[len(rel)-1] == '/' {
			require.NoError(t, os.MkdirAll(path, 0o750))

			continue
		}
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
}

// trust is config.toml of the user trusting dirs: path → trust_level.
func trust(levels map[string]string) string {
	var b strings.Builder
	for dir, level := range levels {
		fmt.Fprintf(&b, "[projects.%q]\ntrust_level = %q\n\n", dir, level)
	}

	return b.String()
}

// layout is the repository of the tests of layers: repo with .codex in its
// root and in sub, .codex above the root, a worktree wt of repo, and a
// directory outside git.
func layout(t *testing.T) (base, home string) {
	t.Helper()
	base = t.TempDir()
	home = filepath.Join(base, "home")
	tree(t, base, map[string]string{
		".codex/config.toml": "[mcp_servers.above]\nurl = \"http://above/mcp\"\n",
		"repo/.git/":         "",
		"repo/.codex/config.toml": "[mcp_servers.a]\nurl = \"http://root/mcp\"\nstartup_timeout_sec = 5\n\n" +
			"[mcp_servers.s]\ncommand = \"root-mcp\"\nargs = [\"r1\", \"r2\"]\nenv = { A = \"1\", C = \"root\" }\n\n[mcp_servers.b]\nurl = \"http://root-b/mcp\"\n",
		"repo/sub/.codex/config.toml": "[mcp_servers.a]\nurl = \"http://sub/mcp\"\n\n" +
			"[mcp_servers.s]\nargs = [\"s1\"]\n\n[mcp_servers.s.env]\nB = \"2\"\nC = \"sub\"\n\n[mcp_servers.off]\nurl = \"http://off/mcp\"\nenabled = false\n",
		"repo/sub/deeper/":                 "",
		"repo/.git/worktrees/wt/commondir": "../..\n",
		"repo/.git/worktrees/wt/gitdir":    filepath.Join(base, "wt/.git") + "\n",
		"wt/.git":                          "gitdir: " + filepath.Join(base, "repo/.git/worktrees/wt") + "\n",
		"wt/.codex/config.toml":            "[mcp_servers.w]\nurl = \"http://wt/mcp\"\n",
		"wt/sub/.codex/config.toml":        "[mcp_servers.ws]\nurl = \"http://wt-sub/mcp\"\n",
		"nogit/.codex/config.toml":         "[mcp_servers.n]\nurl = \"http://nogit/mcp\"\n",
		"nogit/x/":                         "",
	})

	return base, home
}

func TestConfigLayers(t *testing.T) {
	base, home := layout(t)
	repo, sub, wt := filepath.Join(base, "repo"), filepath.Join(base, "repo", "sub"), filepath.Join(base, "wt")
	tests := []struct {
		name   string
		levels map[string]string
		dir    string
		want   map[string]bool // project → trusted
	}{
		{"untrusted: up to the root, not above", nil, filepath.Join(sub, "deeper"), map[string]bool{sub: false, repo: false}},
		{"the root trusted", map[string]string{repo: TrustTrusted}, filepath.Join(sub, "deeper"), map[string]bool{sub: true, repo: true}},
		{"above the root counts for nothing", map[string]string{base: TrustTrusted}, sub, map[string]bool{sub: false, repo: false}},
		{"a subdirectory alone", map[string]string{sub: TrustTrusted}, sub, map[string]bool{sub: true, repo: false}},
		{"the nearest entry decides", map[string]string{repo: TrustTrusted, sub: "untrusted"}, sub, map[string]bool{sub: false, repo: true}},
		{"untrusted under trusted", map[string]string{repo: "untrusted", sub: TrustTrusted}, sub, map[string]bool{sub: true, repo: false}},
		{"the root itself", map[string]string{repo: TrustTrusted}, repo, map[string]bool{repo: true}},
		{"a worktree falls back on its main repository", map[string]string{repo: TrustTrusted}, filepath.Join(wt, "sub"),
			map[string]bool{filepath.Join(wt, "sub"): true, wt: true}},
		{"a worktree's own entry first", map[string]string{repo: TrustTrusted, wt: "untrusted"}, filepath.Join(wt, "sub"),
			map[string]bool{filepath.Join(wt, "sub"): false, wt: false}},
		{"outside git: the directory alone", map[string]string{filepath.Join(base, "nogit"): TrustTrusted}, filepath.Join(base, "nogit", "x"), map[string]bool{}},
		{"outside git, in the directory", map[string]string{filepath.Join(base, "nogit"): TrustTrusted}, filepath.Join(base, "nogit"),
			map[string]bool{filepath.Join(base, "nogit"): true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tree(t, home, map[string]string{"config.toml": trust(tt.levels)})
			layers, err := configLayers(tt.dir, home, noSystem(t))
			require.NoError(t, err)
			got := map[string]bool{}
			var order []string
			for _, l := range layers {
				if l.Project == "" {
					continue
				}
				assert.Equal(t, ProjectConfigPath(l.Project), l.Path)
				got[l.Project] = l.Trusted
				order = append(order, l.Project)
			}
			assert.Equal(t, tt.want, got)
			for i := 1; i < len(order); i++ {
				assert.Greater(t, len(order[i-1]), len(order[i]), "the nearest first")
			}
			user := layers[len(order)]
			assert.Equal(t, ConfigLayer{Path: UserConfigPath(home), Trusted: true}, user, "then the user")
		})
	}

	t.Run("a path matches as it really is too", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "link")
		require.NoError(t, os.Symlink(repo, link))
		resolved, err := filepath.EvalSymlinks(repo)
		require.NoError(t, err)
		tree(t, home, map[string]string{"config.toml": trust(map[string]string{resolved: TrustTrusted})})
		layers, err := configLayers(link, home, noSystem(t))
		require.NoError(t, err)
		require.NotEmpty(t, layers)
		assert.Equal(t, ConfigLayer{Path: ProjectConfigPath(link), Project: link, Trusted: true}, layers[0])
	})

	t.Run("a file in place of .codex is no layer", func(t *testing.T) {
		dir := t.TempDir()
		tree(t, dir, map[string]string{".git/": "", ".codex": ""})
		tree(t, home, map[string]string{"config.toml": trust(map[string]string{dir: TrustTrusted})})
		layers, err := configLayers(dir, home, noSystem(t))
		require.NoError(t, err)
		assert.Equal(t, []ConfigLayer{{Path: UserConfigPath(home), Trusted: true}}, layers)
		_, err = instructionFiles(dir, home, noSystem(t))
		require.NoError(t, err)
	})

	t.Run("the user's config is no layer of a project, the home directory's", func(t *testing.T) {
		dir := t.TempDir()
		own := filepath.Join(dir, ".codex")
		tree(t, own, map[string]string{"config.toml": ""})
		layers, err := configLayers(dir, own, noSystem(t))
		require.NoError(t, err)
		assert.Equal(t, []ConfigLayer{{Path: UserConfigPath(own), Trusted: true}}, layers)
	})

	t.Run("a relative directory", func(t *testing.T) {
		t.Chdir(sub)
		tree(t, home, map[string]string{"config.toml": ""})
		layers, err := configLayers(".", home, noSystem(t))
		require.NoError(t, err)
		assert.Equal(t, sub, layers[0].Project)
	})

	t.Run("a user config that is no TOML", func(t *testing.T) {
		tree(t, home, map[string]string{"config.toml": "projects = \n"})
		_, err := ConfigLayers(repo, home)
		require.Error(t, err)
	})
}

func TestEffectiveMCPServers(t *testing.T) {
	base, home := layout(t)
	repo, sub := filepath.Join(base, "repo"), filepath.Join(base, "repo", "sub")
	tree(t, home, map[string]string{"config.toml": trust(map[string]string{repo: TrustTrusted}) +
		"[mcp_servers.a]\nurl = \"http://user/mcp\"\ntool_timeout_sec = 9\n\n[mcp_servers.u]\ncommand = \"u-mcp\"\n"})
	user, rootFile, subFile := UserConfigPath(home), ProjectConfigPath(repo), ProjectConfigPath(sub)

	servers, err := effectiveMCPServers(filepath.Join(sub, "deeper"), home, noSystem(t))
	require.NoError(t, err)
	byName := map[string]EffectiveMCPServer{}
	names := make([]string, 0, len(servers))
	for _, s := range servers {
		byName[s.Name] = s
		names = append(names, s.Name)
	}
	assert.Equal(t, []string{"a", "b", "off", "s", "u"}, names, "by name; nothing from above the root")

	a := byName["a"]
	assert.Equal(t, MCPServerConfig{URL: "http://sub/mcp"}, a.Config)
	assert.True(t, a.Enabled)
	assert.Equal(t, map[string]string{"url": subFile, "startup_timeout_sec": rootFile, "tool_timeout_sec": user}, a.Origins, "the nearest first")
	s := byName["s"]
	assert.Equal(t, MCPServerConfig{Command: "root-mcp", Args: []string{"s1"}, Env: map[string]string{"A": "1", "B": "2", "C": "sub"}}, s.Config)
	assert.Equal(t, map[string]string{
		"command": rootFile, "args": subFile, "env.A": rootFile, "env.B": subFile, "env.C": subFile,
	}, s.Origins, "a table key by key, an array whole")
	assert.False(t, byName["off"].Enabled)
	assert.Equal(t, MCPServerConfig{Command: "u-mcp"}, byName["u"].Config)
	assert.Equal(t, map[string]string{"command": user}, byName["u"].Origins)

	t.Run("untrusted layers do not count", func(t *testing.T) {
		tree(t, home, map[string]string{"config.toml": "[mcp_servers.u]\ncommand = \"u-mcp\"\n"})
		servers, err := effectiveMCPServers(sub, home, noSystem(t))
		require.NoError(t, err)
		require.Len(t, servers, 1)
		assert.Equal(t, "u", servers[0].Name)
	})

	t.Run("a trusted layer that is no TOML", func(t *testing.T) {
		tree(t, home, map[string]string{"config.toml": trust(map[string]string{repo: TrustTrusted})})
		tree(t, sub, map[string]string{".codex/config.toml": "url = \n"})
		_, err := effectiveMCPServers(sub, home, noSystem(t))
		require.ErrorContains(t, err, subFile)
	})

	t.Run("the machine's config last, a key with a dot quoted", func(t *testing.T) {
		system := filepath.Join(t.TempDir(), "config.toml")
		tree(t, filepath.Dir(system), map[string]string{"config.toml": "[mcp_servers.m]\nurl = \"http://machine/mcp\"\n" +
			"[mcp_servers.m.http_headers]\n\"X.Y\" = \"1\"\n[mcp_servers.u]\ncommand = \"machine-mcp\"\n"})
		tree(t, home, map[string]string{"config.toml": "[mcp_servers.u]\ncommand = \"u-mcp\"\n"})
		layers, err := configLayers(sub, home, system)
		require.NoError(t, err)
		assert.Equal(t, ConfigLayer{Path: system, Trusted: true}, layers[len(layers)-1])

		servers, err := effectiveMCPServers(sub, home, system)
		require.NoError(t, err)
		require.Len(t, servers, 2)
		assert.Equal(t, map[string]string{"url": system, `http_headers."X.Y"`: system}, servers[0].Origins)
		assert.Equal(t, "u-mcp", servers[1].Config.Command, "the user's before the machine's")
	})

	t.Run("on this machine", func(t *testing.T) {
		layers, err := ConfigLayers(sub, home)
		require.NoError(t, err)
		assert.Contains(t, layers, ConfigLayer{Path: UserConfigPath(home), Trusted: true})
		_, err = EffectiveMCPServers(sub, home)
		require.NoError(t, err)
	})
}

// noSystem is a config of the machine that is not there: the tests do not
// read the one of the machine they run on.
func noSystem(t *testing.T) string {
	t.Helper()

	return filepath.Join(t.TempDir(), "none", "config.toml")
}
