//go:build live && unix

package e2e

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/internal/livetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLiveCodexSessionConfig checks the layers of the config as agentkit
// reads them against config/read of an app-server: the servers, their keys
// and the file of each key, in a repository, its worktree and with trust
// set apart. No model is called.
func TestLiveCodexSessionConfig(t *testing.T) {
	livetest.Need(t, codex.Bin)
	livetest.Need(t, "git")
	// The real path: Codex reports the files with the links resolved.
	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	repo, wt, home := filepath.Join(base, "repo"), filepath.Join(base, "wt"), filepath.Join(base, "home")

	writeFile(t, base, ".codex/config.toml", "[mcp_servers.above]\nurl = \"http://above/mcp\"\n")
	writeFile(t, repo, ".codex/config.toml", "[mcp_servers.a]\nurl = \"http://root/mcp\"\nstartup_timeout_sec = 5\n\n"+
		"[mcp_servers.s]\ncommand = \"root-mcp\"\nargs = [\"r1\", \"r2\"]\nenv = { A = \"1\", C = \"root\" }\n\n"+
		"[mcp_servers.b]\nurl = \"http://root-b/mcp\"\n")
	writeFile(t, repo, "sub/.codex/config.toml", "[mcp_servers.a]\nurl = \"http://sub/mcp\"\n\n"+
		"[mcp_servers.s]\ncommand = \"sub-mcp\"\nargs = [\"s1\"]\n\n[mcp_servers.s.env]\nB = \"2\"\nC = \"sub\"\n\n"+
		"[mcp_servers.off]\nurl = \"http://off/mcp\"\nenabled = false\n")
	writeFile(t, repo, "sub/deeper/.keep", "")
	git(t, repo, "init", "-q")
	git(t, repo, "add", "-A")
	git(t, repo, "-c", "user.name=agentkit", "-c", "user.email=agentkit@example.com", "commit", "-qm", "layers")
	git(t, repo, "worktree", "add", "-q", wt)

	users := map[string]string{
		"the root trusted": fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n\n", repo) +
			"[mcp_servers.a]\nurl = \"http://user/mcp\"\ntool_timeout_sec = 9\n\n[mcp_servers.u]\ncommand = \"u-mcp\"\n",
		"untrusted":       "[mcp_servers.u]\ncommand = \"u-mcp\"\n",
		"sub alone":       fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n", filepath.Join(repo, "sub")),
		"worktree denied": fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n\n[projects.%q]\ntrust_level = \"untrusted\"\n", repo, wt),
	}
	// By a link to the middle of the repository, and by one to its root.
	alias, whole := filepath.Join(base, "alias"), filepath.Join(base, "whole")
	require.NoError(t, os.Symlink(filepath.Join(repo, "sub"), alias))
	require.NoError(t, os.Symlink(repo, whole))
	users["trusted by a link"] = fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n", whole)
	dirs := []string{filepath.Join(repo, "sub", "deeper"), filepath.Join(wt, "sub", "deeper"), repo, alias, filepath.Join(whole, "sub")}
	for _, name := range slices.Sorted(maps.Keys(users)) {
		t.Run(name, func(t *testing.T) {
			writeFile(t, home, "config.toml", users[name])
			lc := dialLive(t, configServer(t, home))
			for _, dir := range dirs {
				want, err := codex.EffectiveMCPServers(dir, home)
				require.NoError(t, err)
				var res configRead
				require.NoError(t, lc.Call(t.Context(), "config/read", map[string]string{"cwd": dir}, &res))
				assert.Equal(t, want, readServers(t, res), "%s: the servers of config/read", dir)

				// The process has the real path of its directory.
				resolved, err := filepath.EvalSymlinks(dir)
				require.NoError(t, err)
				want, err = codex.EffectiveMCPServers(resolved, home)
				require.NoError(t, err)
				assert.Equal(t, serverNames(want), listServers(t, home, dir), "%s: the servers of a process in it", dir)
			}
		})
	}

	t.Run("the instructions of a thread and of a process by a link", func(t *testing.T) {
		writeFile(t, repo, "AGENTS.md", "the root\n")
		writeFile(t, repo, "sub/AGENTS.md", "sub\n")
		writeFile(t, home, "config.toml", users["the root trusted"])
		lc := dialLive(t, configServer(t, home))
		sources := func(cwd string) []string {
			var res struct {
				InstructionSources []string `json:"instructionSources"`
			}
			require.NoError(t, lc.Call(t.Context(), codex.MethodThreadStart, codex.ThreadStartParams{Cwd: cwd}, &res))

			return res.InstructionSources
		}
		files, err := codex.InstructionFiles(alias, home)
		require.NoError(t, err)
		assert.Equal(t, files, sources(filepath.Join(repo, "sub")), "the real path, as a process has it")
		assert.Equal(t, []string{filepath.Join(alias, "AGENTS.md")}, sources(alias), "a thread goes by the path as given")
	})
}

// TestLiveCodexSessionReviewer checks who Codex has answer the approvals of a
// thread: itself for workspace-write, unless the client asks for them. No
// model is called.
func TestLiveCodexSessionReviewer(t *testing.T) {
	livetest.Need(t, codex.Bin)
	lc := dialLive(t, configServer(t, t.TempDir()))
	for _, tt := range []struct {
		name    string
		sandbox codex.Sandbox
		set     codex.ApprovalsReviewer
		want    codex.ApprovalsReviewer
	}{
		{"read-only", codex.SandboxReadOnly, "", codex.ReviewerUser},
		{"workspace-write", codex.SandboxWorkspaceWrite, "", codex.ReviewerAuto},
		{"workspace-write, the user set", codex.SandboxWorkspaceWrite, codex.ReviewerUser, codex.ReviewerUser},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var res struct {
				ApprovalsReviewer codex.ApprovalsReviewer `json:"approvalsReviewer"`
			}
			require.NoError(t, lc.Call(t.Context(), codex.MethodThreadStart, codex.ThreadStartParams{
				Cwd: t.TempDir(), ApprovalPolicy: codex.ApprovalOnRequest, ApprovalsReviewer: tt.set, Sandbox: tt.sandbox,
			}, &res))
			assert.Equal(t, tt.want, res.ApprovalsReviewer)
		})
	}
}

func serverNames(servers []codex.EffectiveMCPServer) []string {
	names := make([]string, 0, len(servers))
	for _, s := range servers {
		names = append(names, s.Name)
	}

	return names
}

// listServers are the names of the MCP servers codex mcp list prints in dir.
func listServers(t *testing.T, home, dir string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), codex.Bin, "mcp", "list", "--json")
	cmd.Dir, cmd.Env = dir, append(os.Environ(), codex.HomeEnv+"="+home, "PWD="+dir)
	out, err := cmd.Output()
	require.NoError(t, err)
	var servers []struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(out, &servers), "%s", out)
	names := make([]string, 0, len(servers))
	for _, s := range servers {
		names = append(names, s.Name)
	}

	slices.Sort(names)

	return names
}

// TestLiveCodexSessionConfigTransport changes the transport of an MCP
// server with SetMCPServer and has codex load the config: the keys of the
// other transport, which Codex refuses beside it, are gone.
func TestLiveCodexSessionConfigTransport(t *testing.T) {
	livetest.Need(t, codex.Bin)
	tests := []struct {
		name, server string
		set          codex.MCPServerConfig
	}{
		{"to stdio", "[mcp_servers.docs]\nurl = \"http://127.0.0.1:9/mcp\"\nbearer_token_env_var = \"DOCS_TOKEN\"\n" +
			"env_http_headers = { X = \"DOCS_X\" }\noauth_resource = \"r\"\nscopes = [\"a\"]\n",
			codex.MCPServerConfig{Command: "docs-mcp", Args: []string{"--stdio"}}},
		{"to HTTP", "[mcp_servers.docs]\ncommand = \"docs-mcp\"\nenv_vars = [\"HOME\"]\ncwd = \"/tmp\"\nscopes = [\"a\"]\n",
			codex.MCPServerConfig{URL: "http://127.0.0.1:9/mcp"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			writeFile(t, home, "config.toml", tt.server)
			c, err := codex.ReadConfig(codex.UserConfigPath(home))
			require.NoError(t, err)
			require.NoError(t, c.SetMCPServer("docs", tt.set))
			_, err = c.Write(codex.UserConfigPath(home))
			require.NoError(t, err)

			cmd := exec.CommandContext(t.Context(), codex.Bin, "mcp", "list", "--json")
			cmd.Env = append(os.Environ(), codex.HomeEnv+"="+home)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "codex loads the config: %s", out)
			assert.Contains(t, string(out), `"docs"`)
		})
	}
}

// configServer starts codex app-server with home as CODEX_HOME and its
// config as it is: no overrides, which would make a layer of their own; env
// goes on top of the environment.
func configServer(t *testing.T, home string, env ...string) string {
	t.Helper()

	return startAppServer(t, nil, append([]string{codex.HomeEnv + "=" + home}, env...))
}

// configRead is the answer to config/read: the config in effect and, by
// dotted key, the layer each value comes from.
type configRead struct {
	Config  json.RawMessage `json:"config"`
	Origins json.RawMessage `json:"origins"`
}

// readServers are the MCP servers of a config/read answer as
// EffectiveMCPServers has them: the keys of MCPServerConfig, enabled, and
// the file of each key the layers set — an array by its first item.
func readServers(t *testing.T, res configRead) []codex.EffectiveMCPServer {
	t.Helper()
	var cfg struct {
		MCPServers map[string]struct {
			Command                  string            `json:"command"`
			Args                     []string          `json:"args"`
			Env                      map[string]string `json:"env"`
			URL                      string            `json:"url"`
			HTTPHeaders              map[string]string `json:"http_headers"`
			HTTPHeadersHelper        string            `json:"http_headers_helper"`
			DefaultToolsApprovalMode string            `json:"default_tools_approval_mode"`
			Enabled                  bool              `json:"enabled"`
		} `json:"mcp_servers"`
	}
	require.NoError(t, json.Unmarshal(res.Config, &cfg))
	var origins map[string]struct {
		Name struct {
			Type           string `json:"type"`
			File           string `json:"file"`
			DotCodexFolder string `json:"dotCodexFolder"`
		} `json:"name"`
	}
	require.NoError(t, json.Unmarshal(res.Origins, &origins))

	out := make([]codex.EffectiveMCPServer, 0, len(cfg.MCPServers))
	for _, name := range slices.Sorted(maps.Keys(cfg.MCPServers)) {
		s := cfg.MCPServers[name]
		e := codex.EffectiveMCPServer{Name: name, Enabled: s.Enabled, Origins: map[string]string{}, Config: codex.MCPServerConfig{
			Command: s.Command, Args: s.Args, Env: s.Env, URL: s.URL, HTTPHeaders: s.HTTPHeaders,
			HTTPHeadersHelper: s.HTTPHeadersHelper, ToolsApproval: codex.ToolsApproval(s.DefaultToolsApprovalMode),
		}}
		if len(e.Config.Args) == 0 {
			e.Config.Args = nil // a stdio server without args has [] in config/read
		}
		for key, o := range origins {
			k, ok := strings.CutPrefix(key, "mcp_servers."+name+".")
			if !ok {
				continue
			}
			// The origins of the items after the first keep the layer that
			// had them, though the nearest array replaced the whole.
			if rest, ok := strings.CutPrefix(k, "args."); ok {
				if rest != "0" {
					continue
				}
				k = "args"
			}
			file := o.Name.File
			if o.Name.Type == "project" {
				file = filepath.Join(o.Name.DotCodexFolder, "config.toml")
			}
			e.Origins[k] = file
		}
		out = append(out, e)
	}

	return out
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v: %s", args, out)
}
