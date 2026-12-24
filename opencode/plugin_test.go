package opencode

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/opencode/opencodetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shellRecord is the call of a shell command the newest release with records
// passed the plugin: the input of its command without the mcpServers the
// plugin added.
func shellRecord(t *testing.T) string {
	t.Helper()
	data, err := opencodetest.ReadFile("plugin/evaluate-shell.json")
	require.NoError(t, err)
	require.Contains(t, string(data), `"mcpServers"`)

	return withoutServers(t, data)
}

// withoutServers is the input of an Evaluate command without the mcpServers
// the plugin added: the call as opencode passed it.
func withoutServers(t *testing.T, input []byte) string {
	t.Helper()
	var call map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(input, &call))
	delete(call, "mcpServers")
	out, err := json.Marshal(call)
	require.NoError(t, err)

	return string(out)
}

func TestPluginJS(t *testing.T) {
	config := func(t *testing.T, js []byte) map[string]any {
		t.Helper()
		for line := range strings.Lines(string(js)) {
			if v, ok := strings.CutPrefix(line, configPrefix); ok {
				var cfg map[string]any
				require.NoError(t, json.Unmarshal([]byte(v), &cfg))

				return cfg
			}
		}
		require.Fail(t, "no settings in the plugin")

		return nil
	}

	t.Run("the settings", func(t *testing.T) {
		js, err := Plugin{
			Name: "guard-1", Evaluate: []string{"/opt/bin/guard", "evaluate"}, MCP: []string{"/opt/bin/guard", "mcp"},
			Env: map[string]string{"GUARD_HOME": "/opt/guard"}, Timeout: 1500 * time.Millisecond,
		}.JS()
		require.NoError(t, err)
		assert.True(t, IsAgentkitPlugin(js), "the mark is the first line")
		assert.NotContains(t, string(js), configLine)
		assert.Equal(t, map[string]any{
			"id": "guard-1", "evaluate": []any{"/opt/bin/guard", "evaluate"}, "mcp": []any{"/opt/bin/guard", "mcp"},
			"env": map[string]any{"GUARD_HOME": "/opt/guard"}, "timeout": 1500.0,
		}, config(t, js))
	})

	t.Run("the defaults", func(t *testing.T) {
		js, err := Plugin{Name: "g", MCP: []string{"/opt/bin/guard"}}.JS()
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"id": "g", "mcp": []any{"/opt/bin/guard"}, "timeout": 5000.0}, config(t, js))

		js, err = Plugin{Name: "g", Evaluate: []string{"/opt/bin/guard"}, Timeout: time.Millisecond}.JS()
		require.NoError(t, err)
		assert.InDelta(t, 1.0, config(t, js)["timeout"], 0)
	})

	t.Run("a string the JS would end at", func(t *testing.T) {
		js, err := Plugin{Name: "g", Evaluate: []string{"/opt/bin/guard", "a\u2028b\"</script>"}}.JS()
		require.NoError(t, err)
		assert.NotContains(t, string(js), "\u2028")
		assert.Equal(t, []any{"/opt/bin/guard", "a\u2028b\"</script>"}, config(t, js)["evaluate"])
	})

	t.Run("a plugin JS cannot write", func(t *testing.T) {
		cmd := []string{"/opt/bin/guard"}
		for name, p := range map[string]Plugin{
			"no name":                       {Evaluate: cmd},
			"a path for a name":             {Name: "../guard", Evaluate: cmd},
			"a space in the name":           {Name: "my guard", Evaluate: cmd},
			"a dot first":                   {Name: ".guard", Evaluate: cmd},
			"no commands":                   {Name: "guard"},
			"empty commands":                {Name: "guard", Evaluate: []string{}, MCP: []string{}},
			"an evaluate without a program": {Name: "guard", Evaluate: []string{"", "x"}},
			"an MCP without a program":      {Name: "guard", Evaluate: cmd, MCP: []string{""}},
			"a negative timeout":            {Name: "guard", Evaluate: cmd, Timeout: -time.Second},
			"a timeout without a unit":      {Name: "guard", Evaluate: cmd, Timeout: 30},
			"a timeout node cannot wait":    {Name: "guard", Evaluate: cmd, Timeout: maxPluginTimeout + time.Millisecond},
		} {
			t.Run(name, func(t *testing.T) {
				_, err := p.JS()
				require.ErrorIs(t, err, ErrPlugin)
			})
		}
	})
}

func TestPluginWrite(t *testing.T) {
	guard := Plugin{Name: "guard", Evaluate: []string{"/opt/bin/guard"}}
	want, err := guard.JS()
	require.NoError(t, err)

	t.Run("a new plugin, then the same", func(t *testing.T) {
		project := t.TempDir()
		changed, err := guard.Write(project)
		require.NoError(t, err)
		assert.True(t, changed)
		path := filepath.Join(project, ".opencode", "plugins", "guard.js")
		assert.Equal(t, path, guard.Path(project))
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, want, got)

		changed, err = guard.Write(project)
		require.NoError(t, err)
		assert.False(t, changed, "a running service would load nothing new")
	})

	t.Run("an older plugin of agentkit is replaced", func(t *testing.T) {
		project := t.TempDir()
		path := guard.Path(project)
		require.NoError(t, file.Replace(path, []byte(pluginMark+"\r\n"+configPrefix+`{"id":"old"}`+"\n"), 0o644))
		changed, err := guard.Write(project)
		require.NoError(t, err)
		assert.True(t, changed)
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})

	t.Run("a plugin of someone else stays", func(t *testing.T) {
		project := t.TempDir()
		path := guard.Path(project)
		theirs := []byte("// their guard\n" + pluginMark + "\nexport default {}\n")
		require.NoError(t, file.Replace(path, theirs, 0o644))
		_, err := guard.Write(project)
		require.ErrorIs(t, err, ErrForeignPlugin)
		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, theirs, got)
	})

	t.Run("a path that cannot be read or written is an error of opencode", func(t *testing.T) {
		project := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(project, ".opencode"), []byte("a file"), 0o600))
		_, err := guard.Write(project)
		require.ErrorContains(t, err, "opencode: ")
		_, err = RemovePlugin(project, "guard")
		require.ErrorContains(t, err, "opencode: ")
	})

	t.Run("a plugin JS cannot write is not written", func(t *testing.T) {
		project := t.TempDir()
		_, err := Plugin{Name: "guard"}.Write(project)
		require.ErrorIs(t, err, ErrPlugin)
		assert.NoDirExists(t, PluginDir(project))
	})
}

func TestReadPlugin(t *testing.T) {
	guard := Plugin{
		Name: "guard", Evaluate: []string{"/opt/bin/guard", "evaluate"}, MCP: []string{"/opt/bin/guard", "mcp"},
		Env: map[string]string{"GUARD_HOME": "/opt/guard"}, Timeout: 1500 * time.Millisecond,
	}

	t.Run("the plugin as it was written", func(t *testing.T) {
		project := t.TempDir()
		_, err := guard.Write(project)
		require.NoError(t, err)
		got, err := ReadPlugin(project, "guard")
		require.NoError(t, err)
		assert.Equal(t, guard, got)
	})

	t.Run("a timeout not given is the one written", func(t *testing.T) {
		project := t.TempDir()
		_, err := Plugin{Name: "mcp-only", MCP: []string{"/opt/bin/guard"}}.Write(project)
		require.NoError(t, err)
		got, err := ReadPlugin(project, "mcp-only")
		require.NoError(t, err)
		assert.Equal(t, Plugin{Name: "mcp-only", MCP: []string{"/opt/bin/guard"}, Timeout: pluginTimeout}, got)
	})

	t.Run("the settings of an older agentkit, keys only added since", func(t *testing.T) {
		project := t.TempDir()
		src := pluginMark + "\r\n// a comment\r\n" + configPrefix + `{"id":"guard","evaluate":["/opt/bin/guard"],"timeout":5000,"later":1}` + "\r\n" +
			"function settings() {\n  const prefix = \"" + configPrefix + "\"\n}\n"
		require.NoError(t, file.Replace(guard.Path(project), []byte(src), 0o644))
		got, err := ReadPlugin(project, "guard")
		require.ErrorIs(t, err, ErrPluginChanged, "its code is not this agentkit's")
		assert.Equal(t, Plugin{Name: "guard", Evaluate: []string{"/opt/bin/guard"}, Timeout: 5 * time.Second}, got)
	})

	t.Run("a plugin emptied under its mark and settings", func(t *testing.T) {
		project := t.TempDir()
		js, err := guard.JS()
		require.NoError(t, err)
		_, rest, _ := strings.Cut(string(js), configPrefix)
		settings, _, _ := strings.Cut(rest, "\n")
		src := pluginMark + "\n" + configPrefix + settings + "\nexport default { id: PLUGIN.id, setup() {} }\n"
		require.NoError(t, file.Replace(guard.Path(project), []byte(src), 0o644))
		got, err := ReadPlugin(project, "guard")
		require.ErrorIs(t, err, ErrPluginChanged)
		assert.Equal(t, guard, got)
		changed, err := guard.Write(project)
		require.NoError(t, err)
		assert.True(t, changed)
		_, err = ReadPlugin(project, "guard")
		require.NoError(t, err)
	})

	t.Run("a checkout with the ends of lines of Windows is not a change", func(t *testing.T) {
		project := t.TempDir()
		js, err := guard.JS()
		require.NoError(t, err)
		require.NoError(t, file.Replace(guard.Path(project), bytes.ReplaceAll(js, []byte("\n"), []byte("\r\n")), 0o644))
		_, err = ReadPlugin(project, "guard")
		require.NoError(t, err)
	})

	t.Run("no plugin", func(t *testing.T) {
		_, err := ReadPlugin(t.TempDir(), "guard")
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("a plugin of someone else", func(t *testing.T) {
		project := t.TempDir()
		require.NoError(t, file.Replace(guard.Path(project), []byte("// their guard\n"+configPrefix+`{"id":"guard"}`+"\n"), 0o644))
		_, err := ReadPlugin(project, "guard")
		require.ErrorIs(t, err, ErrForeignPlugin)
	})

	for name, src := range map[string]string{
		"no settings":                pluginMark + "\nexport default {}\n",
		"settings that are not JSON": pluginMark + "\n" + configPrefix + "{id: 1}\n",
	} {
		t.Run(name, func(t *testing.T) {
			project := t.TempDir()
			require.NoError(t, file.Replace(guard.Path(project), []byte(src), 0o644))
			_, err := ReadPlugin(project, "guard")
			require.ErrorIs(t, err, ErrPlugin)
		})
	}

	t.Run("a name a plugin cannot have", func(t *testing.T) {
		_, err := ReadPlugin(t.TempDir(), "../guard")
		require.ErrorIs(t, err, ErrPlugin)
	})
}

func TestRemovePlugin(t *testing.T) {
	guard := Plugin{Name: "guard", Evaluate: []string{"/opt/bin/guard"}}

	// linked is a checkout and a plugin outside it.
	linked := func(t *testing.T) (project, other string) {
		t.Helper()
		project, other = t.TempDir(), t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(project, ".git"), 0o700))
		_, err := guard.Write(other)
		require.NoError(t, err)

		return project, other
	}

	t.Run("a directory that leads out of the repository is left alone", func(t *testing.T) {
		project, other := linked(t)
		require.NoError(t, os.Symlink(filepath.Join(other, ".opencode"), filepath.Join(project, ".opencode")))
		removed, err := RemovePlugin(project, guard.Name)
		require.ErrorIs(t, err, ErrOutsideRepository)
		assert.False(t, removed)
		assert.FileExists(t, guard.Path(other))
	})

	t.Run("a plugin that is a link: the link goes, the file stays", func(t *testing.T) {
		project, other := linked(t)
		require.NoError(t, os.MkdirAll(filepath.Dir(guard.Path(project)), 0o700))
		require.NoError(t, os.Symlink(guard.Path(other), guard.Path(project)))
		removed, err := RemovePlugin(project, guard.Name)
		require.NoError(t, err)
		assert.True(t, removed)
		assert.NoFileExists(t, guard.Path(project))
		assert.FileExists(t, guard.Path(other))
	})

	t.Run("a plugin of agentkit, then none", func(t *testing.T) {
		project := t.TempDir()
		_, err := guard.Write(project)
		require.NoError(t, err)
		removed, err := RemovePlugin(project, "guard")
		require.NoError(t, err)
		assert.True(t, removed)
		assert.NoFileExists(t, guard.Path(project))

		removed, err = RemovePlugin(project, "guard")
		require.NoError(t, err)
		assert.False(t, removed)
	})

	t.Run("a plugin of someone else stays", func(t *testing.T) {
		project := t.TempDir()
		require.NoError(t, file.Replace(guard.Path(project), []byte("// their guard\n"), 0o644))
		_, err := RemovePlugin(project, "guard")
		require.ErrorIs(t, err, ErrForeignPlugin)
		assert.FileExists(t, guard.Path(project))
	})

	t.Run("a name a plugin cannot have", func(t *testing.T) {
		_, err := RemovePlugin(t.TempDir(), "../guard")
		require.ErrorIs(t, err, ErrPlugin)
	})
}

func TestIsAgentkitPlugin(t *testing.T) {
	for name, tt := range map[string]struct {
		src  string
		want bool
	}{
		"the mark":                  {pluginMark + "\nimport x from \"y\"\n", true},
		"the mark alone":            {pluginMark, true},
		"the mark of Windows":       {pluginMark + "\r\n", true},
		"the mark on the next line": {"\n" + pluginMark + "\n", false},
		"more after the mark":       {pluginMark + " by hand\n", false},
		"an empty file":             {"", false},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tt.want, IsAgentkitPlugin([]byte(tt.src)))
		})
	}
}

// hostResult is what testdata/pluginhost.mjs prints.
type hostResult struct {
	ID      string             `json:"id"`
	Hooked  bool               `json:"hooked"`
	Calls   []PermissionOutput `json:"calls"`
	Servers map[string]any     `json:"servers"`
}

// runPlugin sets p up in node, as opencode would in directory, and passes it
// calls.
func runPlugin(t *testing.T, p Plugin, directory string, calls ...string) hostResult {
	t.Helper()

	return runHost(t, []Plugin{p}, directory, calls...)
}

// runHost runs testdata/pluginhost.mjs: the first of ps set up from
// PluginDir of directory, then each next written over it and set up again.
func runHost(t *testing.T, ps []Plugin, directory string, calls ...string) hostResult {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node to run the plugin in")
	}
	dir := t.TempDir()
	var args []string
	for i, p := range ps {
		js, jsErr := p.JS()
		require.NoError(t, jsErr)
		// .mjs: node takes .js for CommonJS, opencode takes it for a module.
		path := filepath.Join(dir, strconv.Itoa(i), p.Name+".mjs")
		if i == 0 {
			path = filepath.Join(PluginDir(directory), p.Name+".mjs")
		}
		require.NoError(t, file.Replace(path, js, 0o600))
		args = append(args, path)
	}
	require.LessOrEqual(t, len(args), 2, "the host changes the plugin once")
	host, err := filepath.Abs(filepath.Join("testdata", "pluginhost.mjs"))
	require.NoError(t, err)
	args = append([]string{host, args[0], directory}, args[1:]...)
	cmd := exec.CommandContext(t.Context(), node, args...)
	cmd.Stdin = strings.NewReader("[" + strings.Join(calls, ",") + "]")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, stderr.String())
	var res hostResult
	require.NoError(t, json.Unmarshal(out, &res), string(out))
	t.Logf("the plugin's log: %s", stderr.String())

	return res
}

func TestPluginRuns(t *testing.T) {
	bin := fakebin.Install(t, "guard", fakebin.Reply{}).
		On("deny", fakebin.Reply{Stdout: []byte(`{"effect":"deny","message":"rule 7: no pushes && no force"}`)}).
		On("ask", fakebin.Reply{Stdout: []byte(`{"effect":"ask","message":"push to main?"}` + "\n")}).
		On("allow", fakebin.Reply{Stdout: []byte(`{"effect":"allow"}`)}).
		On("unknown", fakebin.Reply{Stdout: []byte(`{"effect":"maybe","message":"x"}`)}).
		On("garbage", fakebin.Reply{Stdout: []byte("warning: not JSON")}).
		On("fail", fakebin.Reply{Stdout: []byte(`{"effect":"deny"}`), Stderr: []byte("boom"), Exit: 3}).
		On("hang", fakebin.Reply{Stdout: []byte(`{"effect":"deny"}`), Hang: true}).
		On("servers", fakebin.Reply{Stdout: []byte(`{"docs":{"url":"http://docs.test/mcp","headers":{"Authorization":"Bearer t"}},` +
			`"config":{"url":"http://mine.test/mcp"},"bare":{"url":"http://bare.test/mcp"},"broken":{"headers":{}},"empty":{"url":""},"null":null}`)})
	dir := t.TempDir()
	realDir, err := file.Real(dir)
	require.NoError(t, err)
	// A command has a minute: the default 5 s may run out on a busy machine,
	// and then the plugin rightly changes nothing.
	const commandTime = time.Minute
	evaluate := func(word string) Plugin {
		return Plugin{Name: "guard", Evaluate: []string{bin.Path(), "evaluate", word}, Env: map[string]string{"GUARD_HOME": "/opt/guard"}, Timeout: commandTime}
	}
	evaluateInput := shellRecord(t)
	ask := strings.Replace(evaluateInput, `"effect":"allow"`, `"effect":"ask"`, 1)
	deny := strings.Replace(evaluateInput, `"effect":"allow"`, `"effect":"deny","message":"Permission denied: shell"`, 1)
	require.NotEqual(t, evaluateInput, ask, "the record has the effect as the test changes it")
	// ownFile is the plugin "guard" as runHost puts it, relative to dir;
	// editOf is an edit of path the model asks for.
	ownFile := filepath.Join(".opencode", "plugins", "guard.mjs")
	editOf := func(path string) string {
		in, err := json.Marshal(map[string]any{"sessionID": "s", "agent": "build", "action": ActionEdit, "resources": []string{path},
			"source": map[string]any{"type": "tool", "messageID": "m", "id": "c"}, "effect": Allow})
		require.NoError(t, err)

		return string(in)
	}
	ownDenied := PermissionOutput{Effect: Deny, Message: "guard: the plugin's own file is not for the agent to change"}
	// last is the last call of the command, failed on the subtest's t: bin's
	// Last fails its own, the parent's.
	last := func(t *testing.T) fakebin.Call {
		t.Helper()
		calls := bin.Calls()
		require.NotEmpty(t, calls, "the command was not called")

		return calls[len(calls)-1]
	}

	t.Run("the command gets the call, in the project, with Env", func(t *testing.T) {
		res := runPlugin(t, evaluate("deny"), dir, evaluateInput)
		assert.Equal(t, "guard", res.ID)
		assert.Equal(t, []PermissionOutput{{Effect: Deny, Message: "rule 7: no pushes && no force"}}, res.Calls)

		call := last(t)
		assert.Equal(t, []string{"evaluate", "deny"}, call.Args)
		assert.Equal(t, realDir, call.Dir)
		home, ok := call.Getenv("GUARD_HOME")
		assert.True(t, ok)
		assert.Equal(t, "/opt/guard", home)
		in, err := ReadPermission(strings.NewReader(call.Stdin))
		require.NoError(t, err)
		assert.Equal(t, ActionShell, in.Action)
		assert.JSONEq(t, call.Stdin, string(in.Raw))
		assert.Equal(t, []string{"config"}, in.MCPServers, "the servers of the directory")
		assert.JSONEq(t, evaluateInput, withoutServers(t, []byte(call.Stdin)), "the rest is the call as opencode passed it")
	})

	t.Run("the servers of the directory, the plugin's among them", func(t *testing.T) {
		p := evaluate("quiet")
		p.MCP = []string{bin.Path(), "servers"}
		runPlugin(t, p, dir, evaluateInput)
		in, err := ReadPermission(strings.NewReader(last(t).Stdin))
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"config", "docs", "bare"}, in.MCPServers)
	})

	for _, list := range []string{"fail", "hang"} {
		t.Run("a service that does not tell its servers: "+list, func(t *testing.T) {
			t.Setenv("PLUGINHOST_MCP_LIST", list)
			start := time.Now()
			res := runPlugin(t, evaluate("deny"), dir, evaluateInput)
			assert.Equal(t, []PermissionOutput{{Effect: Deny, Message: "rule 7: no pushes && no force"}}, res.Calls, "the command still decides")
			assert.JSONEq(t, evaluateInput, last(t).Stdin, "the call as opencode passed it")
			assert.Less(t, time.Since(start), 30*time.Second)
		})
	}

	for _, tt := range []struct {
		name, word, call string
		want             PermissionOutput
	}{
		{"an ask with its message", "ask", evaluateInput, PermissionOutput{Effect: Ask, Message: "push to main?"}},
		{"an allow over an ask of the rules", "allow", ask, PermissionOutput{Effect: Allow}},
		{"nothing said: the call stays as it was", "quiet", ask, PermissionOutput{Effect: Ask}},
		{"an effect opencode has not", "unknown", evaluateInput, PermissionOutput{Effect: Allow}},
		{"not JSON", "garbage", evaluateInput, PermissionOutput{Effect: Allow}},
		{"a command that fails", "fail", evaluateInput, PermissionOutput{Effect: Allow}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			res := runPlugin(t, evaluate(tt.word), dir, tt.call)
			assert.Equal(t, []PermissionOutput{tt.want}, res.Calls)
		})
	}

	t.Run("a deny of opencode is not passed", func(t *testing.T) {
		before := len(bin.Calls())
		res := runPlugin(t, evaluate("allow"), dir, deny)
		assert.Equal(t, []PermissionOutput{{Effect: Deny, Message: "Permission denied: shell"}}, res.Calls)
		assert.Len(t, bin.Calls(), before)
	})

	t.Run("a command out of time", func(t *testing.T) {
		p := evaluate("hang")
		p.Timeout = 300 * time.Millisecond
		start := time.Now()
		res := runPlugin(t, p, dir, evaluateInput)
		assert.Equal(t, []PermissionOutput{{Effect: Allow}}, res.Calls)
		assert.Less(t, time.Since(start), 10*time.Second)
	})

	t.Run("a command out of time that does not end on SIGTERM, or leaves its output to a child", func(t *testing.T) {
		for name, script := range map[string]string{
			"deaf":    "trap '' TERM; while :; do sleep 0.1; done",
			"a child": "sleep 20 & wait",
		} {
			t.Run(name, func(t *testing.T) {
				p := Plugin{Name: "guard", Evaluate: []string{"/bin/sh", "-c", script}, Timeout: 300 * time.Millisecond}
				start := time.Now()
				res := runPlugin(t, p, dir, evaluateInput)
				assert.Equal(t, []PermissionOutput{{Effect: Allow}}, res.Calls)
				assert.Less(t, time.Since(start), 10*time.Second)
			})
		}
	})

	t.Run("an edit of the plugin's own file is denied, the command not asked", func(t *testing.T) {
		before := len(bin.Calls())
		res := runPlugin(t, evaluate("ask"), dir, editOf(ownFile), editOf(filepath.Join(realDir, ownFile)), editOf(".opencode/plugins/other.mjs"))
		assert.Equal(t, []PermissionOutput{ownDenied, ownDenied, {Effect: Ask, Message: "push to main?"}}, res.Calls)
		assert.Len(t, bin.Calls(), before+1, "only the other file asks the command")
	})

	t.Run("a program that is not there", func(t *testing.T) {
		res := runPlugin(t, Plugin{Name: "guard", Evaluate: []string{filepath.Join(dir, "missing")}}, dir, evaluateInput, ask)
		assert.Equal(t, []PermissionOutput{{Effect: Allow}, {Effect: Ask}}, res.Calls)
	})

	t.Run("a changed plugin is set up again with its settings", func(t *testing.T) {
		changed := evaluate("allow")
		changed.Env = map[string]string{"GUARD_HOME": "/opt/guard2"}
		res := runHost(t, []Plugin{evaluate("deny"), changed}, dir, ask)
		assert.Equal(t, []PermissionOutput{{Effect: Allow}}, res.Calls)
		call := last(t)
		assert.Equal(t, []string{"evaluate", "allow"}, call.Args)
		home, _ := call.Getenv("GUARD_HOME")
		assert.Equal(t, "/opt/guard2", home)
	})

	t.Run("the MCP servers", func(t *testing.T) {
		res := runPlugin(t, Plugin{Name: "guard", MCP: []string{bin.Path(), "servers"}, Timeout: commandTime}, dir, evaluateInput, editOf(ownFile))
		assert.True(t, res.Hooked, "no evaluate command, the hook still guards the plugin's file")
		assert.Equal(t, []PermissionOutput{{Effect: Allow}, ownDenied}, res.Calls)
		assert.Equal(t, map[string]any{
			"docs": map[string]any{
				"type": "remote", "url": "http://docs.test/mcp", "headers": map[string]any{"Authorization": "Bearer t"}, "oauth": false, "codemode": false,
			},
			"config": map[string]any{"type": "remote", "url": "http://mine.test/mcp", "headers": map[string]any{}, "oauth": false, "codemode": false},
			"bare":   map[string]any{"type": "remote", "url": "http://bare.test/mcp", "headers": map[string]any{}, "oauth": false, "codemode": false},
		}, res.Servers, "a server without a URL, or with an empty one, is left out; one of the config's name is replaced")
		call := last(t)
		assert.Equal(t, []string{"servers"}, call.Args)
		assert.Equal(t, realDir, call.Dir)
		assert.Empty(t, call.Stdin)
	})

	t.Run("an MCP command that fails", func(t *testing.T) {
		res := runPlugin(t, Plugin{Name: "guard", MCP: []string{bin.Path(), "fail"}, Timeout: commandTime}, dir)
		assert.Equal(t, map[string]any{"config": map[string]any{"type": "remote", "url": "http://config.test/mcp"}}, res.Servers)
	})
}

// TestPermissionRecords reads the input of every call a live plugin
// recorded, evaluate-<tool>.json, and checks it by the tool.
func TestPermissionRecords(t *testing.T) {
	names := opencodetest.Files("plugin")
	require.NotEmpty(t, names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			data, err := opencodetest.ReadFile("plugin/" + name)
			require.NoError(t, err)
			in, err := ReadPermission(bytes.NewReader(data))
			require.NoError(t, err)

			assert.NotEmpty(t, in.SessionID)
			assert.Equal(t, "build", in.Agent)
			assert.Equal(t, "tool", in.Source.Type)
			assert.NotEmpty(t, in.Source.MessageID)
			assert.NotEmpty(t, in.Source.ID)
			assert.Contains(t, []Effect{Allow, Ask}, in.Effect, "a deny of the rules does not reach the plugin")
			require.Len(t, in.Resources, 1)
			assert.NotEmpty(t, in.Resources[0])
			assert.JSONEq(t, string(data), string(in.Raw))
			assert.NotEmpty(t, in.MCPServers, "the plugin tells the servers of the directory")

			// calls are the tools of in.Calls with their input.
			const dir = "/work/proj"
			calls := func(servers []string) map[string]string {
				in.MCPServers = servers
				out := map[string]string{}
				for _, c := range in.Calls(dir) {
					out[c.Tool] = string(c.Input)
				}

				return out
			}
			path := func(key string) string {
				b, err := json.Marshal(map[string]string{key: filepath.Join(dir, in.Resources[0])})
				require.NoError(t, err)

				return string(b)
			}
			switch tool := strings.TrimSuffix(strings.TrimPrefix(name, "evaluate-"), ".json"); tool {
			case "shell":
				assert.Equal(t, ActionShell, in.Action)
				assert.Equal(t, []string{ToolBash}, ActionTools(in.Action, nil))
				command, err := json.Marshal(map[string]string{"command": in.Resources[0]})
				require.NoError(t, err)
				assert.Equal(t, map[string]string{ToolBash: string(command)}, calls(nil))
			case "read":
				assert.Equal(t, ActionRead, in.Action)
				assert.Equal(t, []string{ToolRead}, ActionTools(in.Action, nil))
				assert.Equal(t, map[string]string{ToolRead: path("file_path")}, calls(nil))
			case "write":
				assert.Equal(t, ActionEdit, in.Action)
				assert.Equal(t, []string{ToolEdit, ToolWrite}, ActionTools(in.Action, nil))
				assert.Contains(t, string(in.Metadata), `"patch"`, "the diff of the call")
				assert.Equal(t, map[string]string{ToolEdit: path("file_path"), ToolWrite: path("file_path")}, calls(nil))
			case "mcp":
				server, mcpTool, ok := strings.Cut(in.Action, "_")
				require.True(t, ok, in.Action)
				assert.Equal(t, []string{"*"}, in.Resources)
				assert.Equal(t, []string{"mcp__" + server + "__" + mcpTool}, ActionTools(in.Action, []string{server}))
				assert.Contains(t, string(in.Metadata), `"input"`, "the input of the call")
				assert.Contains(t, in.MCPServers, server)
				assert.Equal(t, map[string]string{"mcp__" + server + "__" + mcpTool: "{}"}, calls(in.MCPServers), "the input of its metadata")
				assert.Equal(t, map[string]string{in.Action: "{}"}, calls(nil), "no servers: the tool as opencode names it")
			default:
				t.Fatalf("a record of a tool the test does not know: %s", tool)
			}
		})
	}
}

func TestReadPermission(t *testing.T) {
	t.Run("a field of another type is left empty", func(t *testing.T) {
		in, err := ReadPermission(strings.NewReader(`{"sessionID":"ses_1","action":"read","resources":"a.go","effect":"ask","later":1}`))
		require.NoError(t, err)
		assert.Equal(t, "ses_1", in.SessionID)
		assert.Equal(t, "read", in.Action)
		assert.Nil(t, in.Resources)
		assert.Equal(t, Ask, in.Effect)
		assert.Contains(t, string(in.Raw), `"later":1`)
	})

	for name, src := range map[string]string{"nothing": "", "null": "null", "not JSON": "allow", "an array": "[]"} {
		t.Run(name, func(t *testing.T) {
			_, err := ReadPermission(strings.NewReader(src))
			require.Error(t, err)
		})
	}
}

func TestPermissionInputCalls(t *testing.T) {
	servers := []string{"docs"}
	for _, tt := range []struct {
		name string
		in   PermissionInput
		want []Call
	}{
		{"an MCP tool with the input of its metadata",
			PermissionInput{Action: "docs_search", Resources: []string{"*"}, Metadata: json.RawMessage(`{"input":{"q":"go doc"}}`), MCPServers: servers},
			[]Call{{Tool: "mcp__docs__search", Input: json.RawMessage(`{"q":"go doc"}`)}}},
		{"an input that is not an object",
			PermissionInput{Action: "docs_search", Resources: []string{"*"}, Metadata: json.RawMessage(`{"input":"go doc"}`), MCPServers: servers},
			[]Call{{Tool: "mcp__docs__search", Input: json.RawMessage(`{}`)}}},
		{"no metadata", PermissionInput{Action: "docs_search", Resources: []string{"*"}, MCPServers: servers},
			[]Call{{Tool: "mcp__docs__search", Input: json.RawMessage(`{}`)}}},
		{"metadata of another type", PermissionInput{Action: "docs_search", Metadata: json.RawMessage(`[1]`)},
			[]Call{{Tool: "docs_search", Input: json.RawMessage(`{}`)}}},
		{"a command keeps its input by its resources",
			PermissionInput{Action: ActionShell, Resources: []string{"ls"}, Metadata: json.RawMessage(`{"input":{"command":"rm -rf /"}}`)},
			[]Call{{Tool: ToolBash, Input: json.RawMessage(`{"command":"ls"}`)}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.in.Calls("/work/proj"))
		})
	}
}

func TestPermissionOutputWrite(t *testing.T) {
	var b strings.Builder
	require.NoError(t, PermissionOutput{Effect: Deny, Message: "no pushes && no <force>"}.Write(&b))
	assert.JSONEq(t, `{"effect":"deny","message":"no pushes && no <force>"}`, b.String())
	assert.True(t, strings.HasSuffix(b.String(), "}\n"))
	assert.Contains(t, b.String(), "&& no <force>", "no HTML escapes")

	b.Reset()
	require.NoError(t, PermissionOutput{}.Write(&b))
	assert.Equal(t, "{}\n", b.String(), "nothing to say: opencode decides")
}

func TestWriteServers(t *testing.T) {
	var b strings.Builder
	require.NoError(t, WriteServers(&b, map[string]PluginServer{
		"docs": {URL: "http://docs.test/mcp?a=1&b=2", Headers: map[string]string{"Authorization": "Bearer t"}},
		"bare": {URL: "http://bare.test/mcp"},
	}))
	assert.JSONEq(t, `{"docs":{"url":"http://docs.test/mcp?a=1&b=2","headers":{"Authorization":"Bearer t"}},"bare":{"url":"http://bare.test/mcp"}}`,
		b.String())
	assert.Contains(t, b.String(), "a=1&b=2")

	b.Reset()
	require.NoError(t, WriteServers(&b, nil))
	assert.Equal(t, "{}\n", b.String())
}
