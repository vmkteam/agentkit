package claude

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExecArgs(t *testing.T) {
	base := []string{"-p", "--output-format=stream-json", "--verbose"}
	bypass := "--permission-mode=bypassPermissions"
	unsigned := `--settings={"attribution":{"commit":"","pr":""},"includeCoAuthoredBy":false}`
	tests := []struct {
		name string
		exec Exec
		want []string
	}{
		{"a new run with the defaults", Exec{}, append(base, bypass, unsigned, "--strict-mcp-config")},
		{"model, effort and a session to continue",
			Exec{Model: "claude-haiku-5-5", Effort: "low", Session: "5d4e5a41-bdfd-4844-90ad-498315567e4b"},
			append(base, "--model=claude-haiku-5-5", "--effort=low", "--resume=5d4e5a41-bdfd-4844-90ad-498315567e4b",
				bypass, unsigned, "--strict-mcp-config")},
		{"the latest session of the directory", Exec{Continue: true}, append(base, "--continue", bypass, unsigned, "--strict-mcp-config")},
		{"a session wins over continue", Exec{Session: "s", Continue: true}, append(base, "--resume=s", bypass, unsigned, "--strict-mcp-config")},
		{"write", Exec{Access: Write}, append(base, bypass, unsigned, "--strict-mcp-config")},
		{"full is write", Exec{Access: Full}, append(base, bypass, unsigned, "--strict-mcp-config")},
		{"read only", Exec{Access: ReadOnly},
			append(base, "--restricted", "--permission-mode=dontAsk", "--tools=Read,Glob,Grep,Agent,Skill,ToolSearch", "--disallowedTools=Edit,Write,NotebookEdit,Bash,PowerShell", unsigned, "--strict-mcp-config")},
		{"read only adds its denials to the caller's",
			Exec{Access: ReadOnly, Options: Options{DisallowedTools: []string{"Write", "WebSearch"}}},
			append(base, "--restricted", "--permission-mode=dontAsk", "--tools=Read,Glob,Grep,Agent,Skill,ToolSearch", "--disallowedTools=Edit,Write,NotebookEdit,Bash,PowerShell,WebSearch", unsigned, "--strict-mcp-config")},
		{"tools, denials and turns",
			Exec{Options: Options{Tools: []string{"Read", "Bash"}, DisallowedTools: []string{"Bash(git push:*)"}, MaxTurns: 3}},
			append(base, bypass, "--tools=Read,Bash", "--disallowedTools=Bash(git push:*)", "--max-turns=3", unsigned, "--strict-mcp-config")},
		{"no background tasks: no wakeup to wait for either", Exec{Options: Options{NoBackgroundTasks: true}},
			append(base, bypass, "--disallowedTools=ScheduleWakeup,CronCreate", unsigned, "--strict-mcp-config")},
		{"read only with the caller's tools", Exec{Access: ReadOnly, Options: Options{Tools: []string{"Read"}}},
			append(base, "--restricted", "--permission-mode=dontAsk", "--tools=Read", "--disallowedTools=Edit,Write,NotebookEdit,Bash,PowerShell", unsigned, "--strict-mcp-config")},
		{"no tools at all", Exec{Options: Options{Tools: []string{}}}, append(base, bypass, "--tools=", unsigned, "--strict-mcp-config")},
		{"attribution as the settings say", Exec{Attribution: true}, append(base, bypass, "--strict-mcp-config")},
		{"isolated and unsigned: the flag's settings still apply", Exec{Isolated: true},
			append(base, bypass, "--setting-sources=", unsigned, "--strict-mcp-config")},
		{"instructions after Claude Code's system prompt", Exec{Instructions: "Answer in French.\n-- a line like a flag"},
			append(base, "--append-system-prompt=Answer in French.\n-- a line like a flag", bypass, unsigned, "--strict-mcp-config")},
		{"allowed tools: what a read-only run would deny for asking",
			Exec{Access: ReadOnly, Options: Options{AllowedTools: []string{"WebSearch", "Bash(git log:*)"}}},
			append(base, "--restricted", "--permission-mode=dontAsk", "--tools=Read,Glob,Grep,Agent,Skill,ToolSearch,WebSearch", "--allowedTools=WebSearch,Bash(git log:*)",
				"--disallowedTools=Edit,Write,NotebookEdit,Bash,PowerShell", unsigned, "--strict-mcp-config")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args, err := tt.exec.Args()
			require.NoError(t, err)
			assert.Equal(t, tt.want, args)
		})
	}

	t.Run("MCP servers go as one JSON argument with the headers as given", func(t *testing.T) {
		e := Exec{MCP: []MCPServer{
			{Name: "tracker", URL: "https://mcp.example.com/mcp?a=1&b=2", Headers: map[string]string{"Authorization": "Bearer ${TRACKER_TOKEN}"}},
			{Name: "docs", URL: "http://127.0.0.1:8080/mcp"},
		}}
		args := argsOf(t, e)
		require.Equal(t, "--strict-mcp-config", args[len(args)-2])
		cfg, ok := strings.CutPrefix(args[len(args)-1], "--mcp-config=")
		require.True(t, ok, args[len(args)-1])
		assert.JSONEq(t, `{"mcpServers":{
			"tracker":{"type":"http","url":"https://mcp.example.com/mcp?a=1&b=2","headers":{"Authorization":"Bearer ${TRACKER_TOKEN}"}},
			"docs":{"type":"http","url":"http://127.0.0.1:8080/mcp"}}}`, cfg)
	})

	t.Run("an allowed MCP server: all its tools, once, after the caller's", func(t *testing.T) {
		e := Exec{Access: ReadOnly, MCP: []MCPServer{
			{Name: "tracker", URL: "http://t", Allow: true},
			{Name: "docs", URL: "http://d"},
			{Name: "wiki", URL: "http://w", Allow: true},
		}, Options: Options{AllowedTools: []string{"WebSearch", "mcp__wiki"}}}
		assert.Contains(t, argsOf(t, e), "--allowedTools=WebSearch,mcp__wiki,mcp__tracker")
		assert.Equal(t, []string{"WebSearch", "mcp__wiki"}, e.Options.AllowedTools, "the caller's list is not changed")
	})

	t.Run("an allowed MCP server: its tools by the name Claude Code gives them", func(t *testing.T) {
		e := Exec{Access: ReadOnly, MCP: []MCPServer{
			{Name: "my.wiki", URL: "http://w", Allow: true},
			{Name: "a,b c", URL: "http://a", Allow: true},
		}}
		assert.Contains(t, argsOf(t, e), "--allowedTools=mcp__my_wiki,mcp__a_b_c")
	})

	t.Run("no value of a flag is a separate argument", func(t *testing.T) {
		e := Exec{Model: "m", Effort: "high", Session: "s", Access: ReadOnly, Isolated: true, Instructions: "be brief",
			MCP:     []MCPServer{{Name: "x", URL: "http://x", Allow: true}},
			Options: Options{Tools: []string{"Read"}, DisallowedTools: []string{"WebFetch"}, AllowedTools: []string{"WebSearch"}, MaxTurns: 1}}
		for _, a := range argsOf(t, e) {
			assert.True(t, strings.HasPrefix(a, "-"), "%q would be taken into a list flag before it", a)
		}
	})

	t.Run("the settings sign neither commits nor pull requests", func(t *testing.T) {
		var settings string
		for _, a := range argsOf(t, Exec{}) {
			if v, ok := strings.CutPrefix(a, "--settings="); ok {
				settings = v
			}
		}
		assert.JSONEq(t, `{"attribution":{"commit":"","pr":""},"includeCoAuthoredBy":false}`, settings)
	})

	t.Run("the MCP JSON is valid", func(t *testing.T) {
		e := Exec{MCP: []MCPServer{{Name: `a"b`, URL: "http://x", Headers: map[string]string{"X-Key": `${K}"`}}}}
		args := argsOf(t, e)
		cfg, _ := strings.CutPrefix(args[len(args)-1], "--mcp-config=")
		assert.True(t, json.Valid([]byte(cfg)))
	})
}

// argsOf are the arguments of a run that has them.
func argsOf(t *testing.T, e Exec) []string {
	t.Helper()
	args, err := e.Args()
	require.NoError(t, err)

	return args
}

func TestExecArgsAccess(t *testing.T) {
	for _, a := range []Access{"readonly", "read-only", "ReadOnly", "none"} {
		args, err := Exec{Access: a}.Args()
		require.ErrorIs(t, err, ErrAccess, "a typo would run as Write")
		require.ErrorContains(t, err, string(a))
		assert.Nil(t, args)
	}
}

func TestExecEnv(t *testing.T) {
	tests := []struct {
		name string
		exec Exec
		want []string
	}{
		{"nothing by default", Exec{}, nil},
		{"isolated: no memory and no CLAUDE.md", Exec{Isolated: true},
			[]string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1"}},
		{"no background tasks", Exec{Options: Options{NoBackgroundTasks: true}}, []string{"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1"}},
		{"no memory, the rest of the setup stays", Exec{Options: Options{NoMemory: true}}, []string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"}},
		{"no memory when isolated: said once", Exec{Isolated: true, Options: Options{NoMemory: true}},
			[]string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.exec.Env())
		})
	}
}

func TestExecTelemetryEnv(t *testing.T) {
	t.Run("off by default: the umbrella and the switches it stands for", func(t *testing.T) {
		assert.Equal(t, []string{
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
			"DISABLE_TELEMETRY=1",
			"DISABLE_ERROR_REPORTING=1",
			"DISABLE_AUTOUPDATER=1",
			"DISABLE_FEEDBACK_COMMAND=1",
			"DISABLE_BUG_COMMAND=1",
		}, Exec{}.TelemetryEnv())
	})

	t.Run("none with telemetry", func(t *testing.T) {
		assert.Nil(t, Exec{Telemetry: true}.TelemetryEnv())
	})

	t.Run("a caller's change does not reach the next run", func(t *testing.T) {
		env := Exec{}.TelemetryEnv()
		env[0] = "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=0"
		assert.Equal(t, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", Exec{}.TelemetryEnv()[0])
	})
}

func TestParseVersion(t *testing.T) {
	tests := []struct {
		out, want string
		ok        bool
	}{
		{"2.1.326 (Claude Code)\n", "2.1.326", true},
		{"v2.1.280", "2.1.280", true},
		{"claude: command not found", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.out, func(t *testing.T) {
			v, err := ParseVersion(tt.out)
			assert.Equal(t, tt.want, v)
			assert.Equal(t, tt.ok, err == nil, "%v", err)
		})
	}
}
