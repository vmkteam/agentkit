package opencode

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestToolName(t *testing.T) {
	servers := []string{"probe", "my", "my_srv", "docs.v2", ""}
	// The names are those opencode 2.5.1 gave the model and its events
	// (2026-12-15): the tools of a model of the GPT family have patch in
	// place of write and edit, and those of execute's namespaces come out
	// when execute is denied.
	for _, tt := range []struct{ name, want string }{
		{"shell", ToolBash},
		{"read", ToolRead},
		{"write", ToolWrite},
		{"edit", ToolEdit},
		{"patch", ToolEdit},
		{"glob", ToolGlob},
		{"grep", ToolGrep},
		{"webfetch", ToolWebFetch},
		{"websearch", ToolWebSearch},
		{"skill", ToolSkill},
		{"subagent", ToolAgent},
		{"question", ToolAskUser},
		{"execute", "execute"},
		{"probe_secret_word", "mcp__probe__secret_word"},
		{"my_srv_search", "mcp__my_srv__search"},
		{"my_search", "mcp__my__search"},
		{"docs_v2_search", "mcp__docs_v2__search"},
		{"probe_", "probe_"},
		{"automation_create", "automation_create"},
		{"opencode_models", "opencode_models"},
		{"", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ToolName(tt.name, servers))
		})
	}

	t.Run("no servers: an MCP tool is as it is", func(t *testing.T) {
		assert.Equal(t, "probe_secret_word", ToolName("probe_secret_word", nil))
	})
}

func TestActionTools(t *testing.T) {
	servers := []string{"probe"}
	// The permissions are those the plugin got from opencode 2.5.1
	// (2026-12-15): write, edit and patch all ask for edit.
	for _, tt := range []struct {
		action string
		want   []string
	}{
		{ActionShell, []string{ToolBash}},
		{ActionRead, []string{ToolRead}},
		{ActionEdit, []string{ToolEdit, ToolWrite}},
		{"glob", []string{ToolGlob}},
		{"grep", []string{ToolGrep}},
		{"webfetch", []string{ToolWebFetch}},
		{"websearch", []string{ToolWebSearch}},
		{"skill", []string{ToolSkill}},
		{"subagent", []string{ToolAgent}},
		{"probe_secret_word", []string{"mcp__probe__secret_word"}},
		{"external_directory", []string{"external_directory"}},
	} {
		t.Run(tt.action, func(t *testing.T) {
			assert.Equal(t, tt.want, ActionTools(tt.action, servers))
		})
	}
}

func TestCalls(t *testing.T) {
	const proj = "/work/proj"
	servers := []string{"probe"}
	call := func(tool, input string) Call { return Call{Tool: tool, Input: json.RawMessage(input)} }
	for _, tt := range []struct {
		name      string
		action    string
		resources []string
		dir       string
		want      []Call
	}{
		{"a command", ActionShell, []string{"git status"}, proj, []Call{call(ToolBash, `{"command":"git status"}`)}},
		{"each command of a line", ActionShell, []string{"cd sub", "git push"}, proj,
			[]Call{call(ToolBash, `{"command":"cd sub"}`), call(ToolBash, `{"command":"git push"}`)}},
		{"a command with what HTML escapes, as it is", ActionShell, []string{"a && b > c"}, proj, []Call{call(ToolBash, `{"command":"a && b > c"}`)}},
		{"a read, from the directory", ActionRead, []string{"a.txt"}, proj, []Call{call(ToolRead, `{"file_path":"/work/proj/a.txt"}`)}},
		{"a read of an absolute path", ActionRead, []string{"/etc/hosts"}, proj, []Call{call(ToolRead, `{"file_path":"/etc/hosts"}`)}},
		{"no directory: a path stays relative", ActionRead, []string{"a.txt"}, "", []Call{call(ToolRead, `{"file_path":"a.txt"}`)}},
		{"an edit is Edit and Write of each file", ActionEdit, []string{"b.txt", "../c.txt"}, proj, []Call{
			call(ToolEdit, `{"file_path":"/work/proj/b.txt"}`), call(ToolWrite, `{"file_path":"/work/proj/b.txt"}`),
			call(ToolEdit, `{"file_path":"/work/c.txt"}`), call(ToolWrite, `{"file_path":"/work/c.txt"}`),
		}},
		{"a glob", ActionGlob, []string{"**/*.go"}, proj, []Call{call(ToolGlob, `{"pattern":"**/*.go"}`)}},
		{"a grep", ActionGrep, []string{"TODO"}, proj, []Call{call(ToolGrep, `{"pattern":"TODO"}`)}},
		{"a fetch", ActionWebFetch, []string{"https://example.com/a?b=1&c=2"}, proj, []Call{call(ToolWebFetch, `{"url":"https://example.com/a?b=1&c=2"}`)}},
		{"an MCP tool", "probe_secret_word", []string{"*"}, proj, []Call{call("mcp__probe__secret_word", `{}`)}},
		{"a tool without a key", "external_directory", []string{"/tmp/*"}, proj, []Call{call("external_directory", `{}`)}},
		{"no resources: the tools still, a rule of a tool applies", ActionEdit, nil, proj,
			[]Call{call(ToolEdit, `{}`), call(ToolWrite, `{}`)}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, Calls(tt.action, tt.resources, tt.dir, servers))
		})
	}
}
