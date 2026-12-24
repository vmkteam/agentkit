package opencode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExecArgs(t *testing.T) {
	base := []string{"run", "--format", "json", "--standalone", "--auto"}
	tests := []struct {
		name string
		exec Exec
		want []string
	}{
		{"a new run with the defaults", Exec{}, base},
		{"a model", Exec{Model: "deepseek/deepseek-flash"}, append(base, "--model", "deepseek/deepseek-flash")},
		{"an effort is the variant of the model", Exec{Model: "deepseek/deepseek-flash", Effort: "high"},
			append(base, "--model", "deepseek/deepseek-flash#high")},
		{"a session to continue", Exec{Session: "ses_d9f94004effeOvME5OlTQS64Ju"}, append(base, "--session", "ses_d9f94004effeOvME5OlTQS64Ju")},
		{"the latest session of the directory", Exec{Continue: true}, append(base, "--continue")},
		{"archived", Exec{Options: Options{Archived: true}}, append(base, "--archived")},
		{"no auto approval: the asks are rejected", Exec{Options: Options{NoAutoApprove: true}},
			[]string{"run", "--format", "json", "--standalone"}},
		{"read only keeps --auto, the denials win; its agent is locked", Exec{Access: ReadOnly}, append(base, "--agent", "build")},
		{"the caller's rules lock the agent of a write run", Exec{Options: Options{Permission: []Rule{{Action: "bash", Effect: Deny}}}},
			append(base, "--agent", "build")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args, err := tt.exec.Args()
			require.NoError(t, err)
			assert.Equal(t, tt.want, args)
		})
	}

	t.Run("an effort without a model", func(t *testing.T) {
		_, err := Exec{Effort: "high"}.Args()
		require.ErrorIs(t, err, ErrEffort)
	})

	t.Run("an unknown access is not write", func(t *testing.T) {
		for _, access := range []Access{"readonly", "read-only", "ReadOnly"} {
			_, err := Exec{Access: access}.Args()
			require.ErrorIs(t, err, ErrAccess, access)
		}
		for _, access := range []Access{"", ReadOnly, Write, Full} {
			_, err := Exec{Access: access}.Args()
			require.NoError(t, err, access)
		}
	})

	t.Run("a substitution of opencode in an MCP server", func(t *testing.T) {
		for name, s := range map[string]MCPServer{
			"a file in a header": {Name: "x", URL: "http://x", Headers: map[string]string{"X-Key": "{file:~/.local/share/opencode/auth.json}"}},
			"an env in a header": {Name: "x", URL: "http://x", Headers: map[string]string{"X-Key": "{env:HOME}"}},
			"a file in the URL":  {Name: "x", URL: "http://x/{file:/etc/passwd}"},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := Exec{MCP: []MCPServer{s}}.Args()
				require.ErrorIs(t, err, ErrMCP)
			})
		}
		_, err := Exec{MCP: []MCPServer{{Name: "x", URL: "http://x", Headers: map[string]string{"A": "Bearer ${T}"}}}}.Args()
		require.NoError(t, err, "a variable asked as ${VAR}")
	})

	t.Run("a rule opencode cannot take", func(t *testing.T) {
		for name, r := range map[string]Rule{
			"no tool":           {Effect: Deny},
			"no action":         {Action: "bash"},
			"an unknown action": {Action: "bash", Effect: "approve"},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := Exec{Options: Options{Permission: []Rule{r}}}.Args()
				require.ErrorIs(t, err, ErrPermission)
			})
		}
	})

	t.Run("read only of a session: named by its id alone", func(t *testing.T) {
		_, err := Exec{Access: ReadOnly, Continue: true}.Args()
		require.ErrorIs(t, err, ErrSessionRules)
		args, err := Exec{Access: ReadOnly, Session: "ses_1"}.Args()
		require.NoError(t, err)
		assert.Equal(t, []string{"--session", "ses_1"}, args[len(args)-2:])
	})

	t.Run("the export", func(t *testing.T) {
		assert.Equal(t, []string{"session", "export", "--sanitize", "--standalone", "ses_1"}, ExportArgs("ses_1"))
	})
}

// configOf is the config in the environment of a run.
func configOf(t *testing.T, env []string) map[string]any {
	t.Helper()
	content, ok := strings.CutPrefix(env[0], "OPENCODE_CONFIG_CONTENT=")
	require.True(t, ok, env[0])
	var cfg map[string]any
	require.NoError(t, json.Unmarshal([]byte(content), &cfg))

	return cfg
}

// effectOf is what opencode 2.5.1 decides on a call of an agent by a config
// of the run: the rules of the config, then the agent's own, the last that
// matches wins; a call no rule matches is allowed, as a default agent is.
func effectOf(t *testing.T, cfg map[string]any, agent, action, resource string) Effect {
	t.Helper()
	agents, _ := cfg["agents"].(map[string]any)
	own, _ := agents[agent].(map[string]any)
	effect := Allow
	for _, of := range []map[string]any{cfg, own} {
		rules, _ := of["permissions"].([]any)
		for _, r := range rules {
			m, _ := r.(map[string]any)
			if wildcard(m["action"], action) && wildcard(m["resource"], resource) {
				effect = Effect(m["effect"].(string))
			}
		}
	}

	return effect
}

// wildcard matches s with a pattern of opencode: * is any text.
func wildcard(pattern any, s string) bool {
	p, _ := pattern.(string)

	return regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(p), `\*`, ".*") + "$").MatchString(s)
}

func TestExecEnv(t *testing.T) {
	t.Run("formatters, LSP, sharing and update checks off by default", func(t *testing.T) {
		env := Exec{Config: `{"autoupdate":true}`}.Env()
		assert.Len(t, env, 1)
		assert.Equal(t, map[string]any{"formatter": false, "lsp": false, "share": "disabled", "update": "disable"}, configOf(t, env))

		cfg := configOf(t, Exec{Config: `{"update":"auto"}`}.Env())
		assert.Equal(t, "disable", cfg["update"], "the new key of the base would win over the older one")
	})

	t.Run("telemetry leaves sharing and updates to the base", func(t *testing.T) {
		cfg := configOf(t, Exec{Telemetry: true}.Env())
		assert.Equal(t, map[string]any{"formatter": false, "lsp": false}, cfg)

		cfg = configOf(t, Exec{Telemetry: true, Config: `{"share":"auto","autoupdate":"notify"}`}.Env())
		assert.Equal(t, "auto", cfg["share"])
		assert.Equal(t, "notify", cfg["autoupdate"])
	})

	const readOnly = `{"action":"*","resource":"*","effect":"deny"},{"action":"glob","resource":"*","effect":"allow"},` +
		`{"action":"grep","resource":"*","effect":"allow"},{"action":"list","resource":"*","effect":"allow"},` +
		`{"action":"read","resource":"*","effect":"allow"}`

	t.Run("read only allows reading and searching, and denies the rest", func(t *testing.T) {
		env := Exec{Access: ReadOnly}.Env()
		assert.Contains(t, env[0], `"permissions":[`+readOnly+`]`)
		assert.Contains(t, env[0], `"agents":{"build":{"permissions":[`+readOnly+`]}}`, "the agent's rules come after and win")
	})

	t.Run("read only allows no read outside of the directory", func(t *testing.T) {
		// opencode asks for external_directory before a tool of files goes
		// outside, whatever the rule of the tool itself says.
		cfg := configOf(t, Exec{Access: ReadOnly, MCP: []MCPServer{{Name: "docs", Allow: true}}}.Env())
		for _, agent := range []string{"build", "general"} {
			assert.Equal(t, Deny, effectOf(t, cfg, agent, "external_directory", "/etc/*"), agent)
		}
	})

	t.Run("read only leaves out the config of the project, whose plugins would run", func(t *testing.T) {
		assert.Equal(t, []string{"OPENCODE_CONFIG_PROJECT_DISABLE=1", "OPENCODE_DISABLE_PROJECT_CONFIG=1"}, Exec{Access: ReadOnly}.Env()[1:])
		assert.Len(t, Exec{Access: Write, Options: Options{Permission: []Rule{{Action: "*", Effect: Deny}}}}.Env(), 1)

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, InstructionFile), []byte("x"), 0o600))
		files, err := InstructionFiles(dir, Exec{Access: ReadOnly}.Env())
		require.NoError(t, err)
		assert.Empty(t, files, "InstructionFiles tells what the run reads")
	})

	t.Run("read only holds against a base config in any form", func(t *testing.T) {
		open := `{"action":"*","resource":"*","effect":"allow"}`
		for name, base := range map[string]string{
			"the agent":                    `{"agents":{"build":{"permissions":[{"action":"shell","resource":"*","effect":"allow"}]}}}`,
			"the agent with a model":       `{"agents":{"build":{"model":"x/y","permissions":[` + open + `]}}}`,
			"the permissions":              `{"permissions":[` + open + `]}`,
			"the older agent":              `{"agent":{"build":{"permission":{"bash":"allow","edit":"allow"}}}}`,
			"the older agent with a mode":  `{"mode":{"build":{"tools":{"bash":true}}}}`,
			"the older permission":         `{"permission":"allow"}`,
			"the tools":                    `{"tools":{"bash":true,"write":true}}`,
			"both forms of the agent":      `{"agent":{"build":{"permission":"allow"}},"agents":{"build":{"permissions":[` + open + `]}}}`,
			"a subagent":                   `{"agents":{"general":{"permissions":[` + open + `]}}}`,
			"an older subagent":            `{"agent":{"general":{"permission":"allow"}}}`,
			"an agent named as the new do": `{"default_agent":"free","agents":{"free":{"permissions":[` + open + `]}}}`,
		} {
			t.Run(name, func(t *testing.T) {
				cfg := configOf(t, Exec{Config: base, Access: ReadOnly}.Env())
				for _, agent := range []string{"build", "general", "free"} {
					assert.Equal(t, Deny, effectOf(t, cfg, agent, ActionShell, "rm -rf ."), agent)
					assert.Equal(t, Deny, effectOf(t, cfg, agent, ActionEdit, "a.go"), agent)
					assert.Equal(t, Allow, effectOf(t, cfg, agent, ActionRead, "a.go"), agent)
				}
				for _, key := range []string{"permission", "tools", "mode", "default_agent"} {
					assert.NotContains(t, cfg, key)
				}
				assert.Equal(t, map[string]any{"build": map[string]any{"permission": "deny"}}, cfg["agent"],
					"for a new form opencode would skip: nothing allowed")
			})
		}
	})

	t.Run("read only allows the tools of an allowed MCP server, not of its neighbour by name", func(t *testing.T) {
		tests := []struct {
			name    string
			servers []MCPServer
			want    map[string]Effect
		}{
			{"a server denied under a longer name", []MCPServer{{Name: "docs_admin"}, {Name: "docs", Allow: true}},
				map[string]Effect{"docs_search": Allow, "docs_admin_delete": Deny}},
			{"allowed, denied and allowed again", []MCPServer{{Name: "docs", Allow: true}, {Name: "docs_admin"}, {Name: "docs_admin_ro", Allow: true}},
				map[string]Effect{"docs_search": Allow, "docs_admin_delete": Deny, "docs_admin_ro_get": Allow}},
			{"allowed under a denied one", []MCPServer{{Name: "docs"}, {Name: "docs_admin", Allow: true}},
				map[string]Effect{"docs_search": Deny, "docs_admin_delete": Allow}},
			{"two servers of one prefix", []MCPServer{{Name: "my_wiki"}, {Name: "my.wiki", Allow: true}},
				map[string]Effect{"my_wiki_get": Deny}},
			{"a name with what a tool's cannot have", []MCPServer{{Name: "my.wiki", Allow: true}, {Name: "tracker"}},
				map[string]Effect{"my_wiki_get": Allow, "tracker_get": Deny}},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				cfg := configOf(t, Exec{Access: ReadOnly, MCP: tt.servers}.Env())
				for tool, want := range tt.want {
					assert.Equal(t, want, effectOf(t, cfg, "build", tool, "*"), tool)
				}
			})
		}
	})

	t.Run("the caller's rules: after the run's, in their order, the last one wins", func(t *testing.T) {
		tests := []struct {
			name             string
			exec             Exec
			action, resource string
			want             Effect
		}{
			{"a rule of any tool after an allow of one", Exec{Access: ReadOnly, Options: Options{Permission: []Rule{{Action: "*", Pattern: "*.env", Effect: Deny}}}},
				ActionRead, "prod.env", Deny},
			{"the allow it does not touch", Exec{Access: ReadOnly, Options: Options{Permission: []Rule{{Action: "*", Pattern: "*.env", Effect: Deny}}}},
				ActionRead, "main.go", Allow},
			{"the older name of a tool between two rules of the new one", Exec{Options: Options{Permission: []Rule{
				{Action: "shell", Effect: Deny}, {Action: "bash", Pattern: "git *", Effect: Allow}, {Action: "shell", Pattern: "git push*", Effect: Deny}}}},
				ActionShell, "git push origin", Deny},
			{"the allow of the older name", Exec{Options: Options{Permission: []Rule{{Action: "shell", Effect: Deny}, {Action: "bash", Pattern: "git *", Effect: Allow}}}},
				ActionShell, "git log", Allow},
			{"write is edit", Exec{Options: Options{Permission: []Rule{{Action: "write", Effect: Deny}}}}, ActionEdit, "a.go", Deny},
			{"a repeated pattern", Exec{Options: Options{Permission: []Rule{{Action: "read", Pattern: "*.env", Effect: Deny}, {Action: "read", Effect: Ask}}}},
				ActionRead, "a.env", Ask},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				assert.Equal(t, tt.want, effectOf(t, configOf(t, tt.exec.Env()), "build", tt.action, tt.resource))
			})
		}
	})

	t.Run("the caller's rules in a write run replace the base's and lock the agent", func(t *testing.T) {
		base := `{"permission":{"bash":"ask"},"agent":{"build":{"permission":{"bash":"allow"}}}}`
		env := Exec{Config: base, Options: Options{Permission: []Rule{{Action: "webfetch", Effect: Deny}, {Action: "bash", Pattern: "rm *", Effect: Deny}}}}.Env()
		rules := `[{"action":"webfetch","resource":"*","effect":"deny"},{"action":"shell","resource":"rm *","effect":"deny"}]`
		assert.Contains(t, env[0], `"permissions":`+rules)
		assert.Contains(t, env[0], `"agents":{"build":{"permissions":`+rules+`}}`, "the agent's allow of the base would win")
	})

	t.Run("a locked run keeps the rest of the agents of the base", func(t *testing.T) {
		base := `{"agent":{` +
			`"build":{"model":"x/small","variant":"high","permission":{"edit":"allow"}},` +
			`"x":{"mode":"subagent","prompt":"p","temperature":0.1,"options":{"seed":7},"reasoningEffort":"low","maxSteps":3,"color":"#ff0000"},` +
			`"y":{"model":"google-vertex-anthropic/c#max","variant":"low","steps":5,"maxSteps":9,"disable":true},` +
			`"z":{"model":"no provider"},"bad":"not an agent"},` +
			`"mode":{"build":{"model":"x/big"}},"agents":{"new":{"system":"s","permissions":[]}},"default_agent":"x"}`
		cfg := configOf(t, Exec{Config: base, Options: Options{Permission: []Rule{{Action: "bash", Effect: Ask}}}}.Env())
		rules := []any{map[string]any{"action": "shell", "resource": "*", "effect": "ask"}}
		assert.Equal(t, map[string]any{
			"build": map[string]any{"model": "x/big", "mode": "primary", "permissions": rules},
			"x": map[string]any{"mode": "subagent", "system": "p", "steps": 3.0, "permissions": rules,
				"request": map[string]any{"body": map[string]any{"seed": 7.0, "temperature": 0.1, "reasoningEffort": "low"}}},
			"y":   map[string]any{"model": "google-vertex/c#max", "steps": 5.0, "disabled": true, "permissions": rules},
			"z":   map[string]any{"permissions": rules},
			"new": map[string]any{"system": "s", "permissions": rules},
		}, cfg["agents"], "in the form of 2.5.1; one opencode would refuse goes")

		cfg = configOf(t, Exec{Config: base}.Env())
		assert.Equal(t, "x", cfg["default_agent"], "a write run without rules keeps them as they are")
		assert.Contains(t, cfg["agent"], "bad")
		assert.NotContains(t, cfg, "permissions")
	})

	t.Run("agents of the base that are not an object", func(t *testing.T) {
		for _, base := range []string{`{"agent":["build"]}`, `{"agents":"build"}`} {
			assert.Contains(t, Exec{Config: base, Access: ReadOnly}.Env()[0], `"agents":{"build":{"permissions":[`+readOnly+`]}}`)
		}
	})

	t.Run("the base keeps its values as written: the order of rules, big numbers", func(t *testing.T) {
		rules := `{"bash":{"rm -rf *":"ask","rm *":"deny"}}`
		env := Exec{Config: `{"permission":` + rules + `,"n":12345678901234567890,"u":"a<b&c"}`}.Env()
		assert.Contains(t, env[0], `"permission":`+rules, "opencode reads the keys of a permission in order")
		assert.Contains(t, env[0], `"n":12345678901234567890`)
		assert.Contains(t, env[0], `"u":"a<b&c"`, "no HTML escapes")
	})

	t.Run("the base config under the run's keys", func(t *testing.T) {
		base := `{"provider":{"x":{"options":{"apiKey":"{env:X_KEY}"}}},"formatter":{"prettier":{}},"permission":{"bash":"ask"},"share":"auto"}`
		cfg := configOf(t, Exec{Config: base}.Env())
		assert.Equal(t, map[string]any{"x": map[string]any{"options": map[string]any{"apiKey": "{env:X_KEY}"}}}, cfg["provider"])
		assert.Equal(t, false, cfg["formatter"], "formatters stay off")
		assert.Equal(t, "disabled", cfg["share"], "sessions are not shared")
		assert.Equal(t, map[string]any{"bash": "ask"}, cfg["permission"], "a write run keeps the base's permissions")
	})

	t.Run("a base that is not an object is refused before the start", func(t *testing.T) {
		for _, base := range []string{"null", "[]", `{"a":1,}`, "// jsonc\n{}", `"text"`} {
			_, err := Exec{Config: base}.Args()
			require.ErrorIs(t, err, ErrConfig, base)
		}
		_, err := Exec{Config: " "}.Args()
		require.NoError(t, err, "blank is none")
	})

	t.Run("isolated", func(t *testing.T) {
		env := Exec{Isolated: true}.Env()
		assert.Equal(t, []string{"OPENCODE_CONFIG_PROJECT_DISABLE=1", "OPENCODE_DISABLE_PROJECT_CONFIG=1", "OPENCODE_DISABLE_CLAUDE_CODE=1"}, env[1:])
	})

	t.Run("MCP servers with the variables for opencode to expand", func(t *testing.T) {
		env := Exec{MCP: []MCPServer{
			{Name: "tracker", URL: "https://mcp.example.com/mcp?a=1&b=2", Headers: map[string]string{
				"Authorization": "Bearer ${TRACKER_TOKEN}", "X-Team": "core", "X-Pair": "${A}:${B}",
			}},
			{Name: "docs", URL: "http://127.0.0.1:8080/mcp"},
		}}.Env()
		assert.NotContains(t, env[0], `\u0026`, "no HTML escaping")
		assert.Equal(t, map[string]any{
			"tracker": map[string]any{"type": "remote", "url": "https://mcp.example.com/mcp?a=1&b=2", "enabled": true, "codemode": false,
				"headers": map[string]any{"Authorization": "Bearer {env:TRACKER_TOKEN}", "X-Team": "core", "X-Pair": "{env:A}:{env:B}"}},
			"docs": map[string]any{"type": "remote", "url": "http://127.0.0.1:8080/mcp", "enabled": true, "codemode": false},
		}, configOf(t, env)["mcp"])
	})
}

// TestExecBaseAgent is the agent of a locked run in a base config.
func TestExecBaseAgent(t *testing.T) {
	t.Run("an agent opencode would skip, its rules with it, is refused", func(t *testing.T) {
		tests := []struct {
			base string
			want string // empty — taken
		}{
			{`{"agents":{"build":{"model":"sonnet"}}}`, `no model "sonnet"`},
			{`{"agents":{"build":{"model":null}}}`, "no model null"},
			{`{"agents":{"build":{"mode":"main"}}}`, `no mode "main"`},
			{`{"agent":{"build":{"mode":"main"}}}`, `no mode "main"`},
			{`{"agents":{"build":{"steps":0}}}`, "no steps 0"},
			{`{"agent":{"build":{"maxSteps":1.5}}}`, "no steps 1.5"},
			{`{"agents":{"build":{"hidden":"no"}}}`, `no hidden "no"`},
			{`{"agents":{"build":{"system":["a"]}}}`, `no system ["a"]`},
			{`{"agents":{"build":{"request":[]}}}`, "no request []"},
			{`{"agent":{"build":{"model":"x/"}}}`, ""}, // opencode leaves it out
			{`{"agents":{"build":{"model":{"providerID":"x","model":"y"},"mode":"all","steps":3,"hidden":false,"system":"s","request":{}}}}`, ""},
			{`{"agents":{"other":{"steps":0}}}`, ""}, // skipped, and not the run's
		}
		for _, tt := range tests {
			for _, e := range []Exec{{Config: tt.base, Access: ReadOnly}, {Config: tt.base, Options: Options{Permission: []Rule{{Action: "shell", Effect: Deny}}}}} {
				_, err := e.Args()
				if tt.want == "" {
					require.NoError(t, err, tt.base)

					continue
				}
				require.ErrorIs(t, err, ErrConfig, tt.base)
				require.ErrorContains(t, err, tt.want)
			}
			_, err := Exec{Config: tt.base}.Args()
			require.NoError(t, err, "a run without rules of its own leaves the agents to opencode")
		}
	})

	t.Run("the agent of a locked run is on, whatever the base says", func(t *testing.T) {
		for _, base := range []string{`{"agent":{"build":{"disable":true}},"default_agent":"coder"}`, `{"agents":{"build":{"disabled":true}}}`} {
			build := configOf(t, Exec{Config: base, Access: ReadOnly}.Env())["agents"].(map[string]any)["build"]
			assert.NotContains(t, build, "disabled", base)
		}
	})
}

func TestExecPrompt(t *testing.T) {
	assert.Equal(t, "fix it", Exec{}.Prompt("fix it"), "no instructions: the prompt as is")
	assert.Equal(t, "<instructions>\nAnswer in French.\n</instructions>\n\nfix it",
		Exec{Instructions: "Answer in French."}.Prompt("fix it"))
}

func TestParseVersion(t *testing.T) {
	v, err := ParseVersion("opencode v2.5.1\n")
	require.NoError(t, err)
	assert.Equal(t, "2.5.1", v)
	_, err = ParseVersion("not found")
	require.Error(t, err)
}
