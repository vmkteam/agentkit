//go:build live && unix

package e2e

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/internal/livetest"
	"github.com/vmkteam/agentkit/opencode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The environment of the guard: the test binary, run by the plugin, is the
// consumer's command when guardEnv is set.
const (
	guardEnv      = "AGENTKIT_LIVE_GUARD"
	guardDirEnv   = "AGENTKIT_LIVE_GUARD_DIR" // where evaluate keeps its input
	guardURLEnv   = "AGENTKIT_LIVE_GUARD_MCP_URL"
	guardTokenEnv = "AGENTKIT_LIVE_GUARD_MCP_TOKEN"

	guardServer = "guard"         // the MCP server the mcp command gives
	guardDeny   = "agentkit-deny" // a call that touches it is denied
	guardAsk    = "agentkit-ask"  // a call that touches it is asked about
	guardNo     = "the guard says no && why"
	guardAsks   = "the guard asks"
)

// TestMain runs the guard instead of the tests when the plugin runs the test
// binary as its command.
func TestMain(m *testing.M) {
	if os.Getenv(guardEnv) != "" {
		os.Exit(guard(os.Args[1:]))
	}
	os.Exit(m.Run())
}

// guard is the consumer's side of the plugin, made of what the opencode
// package gives a consumer: evaluate reads the call with ReadPermission,
// keeps it, and denies or asks by the words of its resources; mcp leaves a
// mark of the setup it runs at and gives the test's MCP server with its
// token.
func guard(args []string) int {
	var err error
	switch strings.Join(args, " ") {
	case "evaluate":
		err = guardEvaluate()
	case "mcp":
		var f *os.File
		if f, err = os.CreateTemp(os.Getenv(guardDirEnv), "setup-*"); err == nil {
			err = errors.Join(f.Close(), opencode.WriteServers(os.Stdout, map[string]opencode.PluginServer{guardServer: {
				URL:     os.Getenv(guardURLEnv),
				Headers: map[string]string{"Authorization": "Bearer " + os.Getenv(guardTokenEnv)},
			}}))
		}
	default:
		err = fmt.Errorf("unknown command %q", args)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "guard:", err)

		return 1
	}

	return 0
}

func guardEvaluate() error {
	in, err := opencode.ReadPermission(os.Stdin)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(os.Getenv(guardDirEnv), "evaluate-*.json")
	if err != nil {
		return err
	}
	_, err = f.Write(in.Raw)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}

	resources := strings.Join(in.Resources, " ")
	switch {
	case strings.Contains(resources, guardDeny):
		return opencode.PermissionOutput{Effect: opencode.Deny, Message: guardNo}.Write(os.Stdout)
	case strings.Contains(resources, guardAsk):
		return opencode.PermissionOutput{Effect: opencode.Ask, Message: guardAsks}.Write(os.Stdout)
	}

	return nil // no answer: the rules decide
}

// TestLiveOpencodeSessionPlugin runs a plugin of Plugin.JS in a service
// whose model is a stand-in that calls tools by the test's queue. Its
// commands are the test binary (guard): the input of each call it decides on,
// by its tool, is the record plugin/evaluate-<tool>.json; its deny and its
// ask reach the model and the stream; the MCP server of its command is the
// service's, with tools of its own. The agent cannot change the plugin's
// file; the plugin written anew is set up again with its new settings alone.
func TestLiveOpencodeSessionPlugin(t *testing.T) {
	livetest.Need(t, opencode.Bin)
	version := liveVersion(t, opencode.Bin, opencode.ParseVersion)
	rec := livetest.NewRecorder("../opencode/opencodetest/testdata", version, livetest.NewSanitizer())
	llm := livetest.NewLLM(t)
	mcp := livetest.NewMCP(t)

	proj := resolved(t, t.TempDir())
	git(t, proj, "init", "-q")
	writeFile(t, proj, "a.txt", "agentkit-plugin\n")
	exe, err := os.Executable()
	require.NoError(t, err)
	dumps := t.TempDir()
	p := opencode.Plugin{
		Name:     "agentkit-guard",
		Evaluate: []string{exe, "evaluate"},
		MCP:      []string{exe, "mcp"},
		Env:      map[string]string{guardEnv: "1", guardDirEnv: dumps, guardURLEnv: mcp.URL, guardTokenEnv: mcp.Token},
	}
	changed, err := p.Write(proj) // before the service loads the directory: no Reload
	require.NoError(t, err)
	require.True(t, changed)

	ep, _ := standInService(t, llm)
	sc := dialService(t, ep)
	ctx := t.Context()
	s, err := sc.CreateSession(ctx, opencode.SessionCreate{Title: "agentkit live plugin", Model: &standInModel, Location: &opencode.Location{Directory: proj}})
	require.NoError(t, err)

	// The service connects the servers of a directory in the background.
	assert.EventuallyWithT(t, func(c *assert.CollectT) {
		servers, err := sc.MCP(ctx, proj)
		require.NoError(c, err)
		assert.Equal(c, []opencode.MCPServerState{{Name: guardServer, Status: opencode.MCPStatus{Status: opencode.MCPConnected}}}, servers)
	}, 10*time.Second, 100*time.Millisecond, "the server of the mcp command, its token sent")
	names := []string{guardServer}
	mcpTool := guardServer + "_" + livetest.MCPTool

	// prompt has the model call a tool in a turn of its own; call waits for
	// the turn and gives its events.
	prompt := func(t *testing.T, tool string, args map[string]any) {
		t.Helper()
		llm.Call(livetest.ToolCall{Name: tool, Args: args})
		_, err := sc.Prompt(ctx, s.ID, opencode.Prompt{Text: "call " + tool})
		require.NoError(t, err)
	}
	call := func(t *testing.T, tool string, args map[string]any) []opencode.Notification {
		t.Helper()
		prompt(t, tool, args)

		return sc.turn(t, s.ID)
	}
	// lastResult is the result of a tool the model got last.
	lastResult := func(t *testing.T) string {
		t.Helper()
		results := llm.Results()
		require.NotEmpty(t, results)

		return results[len(results)-1]
	}
	// evaluated is the input of the guard of the call of action that
	// touches resource, kept as the record name if it is given.
	evaluated := func(t *testing.T, action, resource, name string) opencode.PermissionInput {
		t.Helper()
		ins := readDumps(t, dumps, opencode.ReadPermission)
		i := slices.IndexFunc(ins, func(in opencode.PermissionInput) bool {
			return in.Action == action && slices.Contains(in.Resources, resource)
		})
		require.GreaterOrEqual(t, i, 0, "the guard got %s %s", action, resource)
		in := ins[i]
		assert.Equal(t, s.ID, in.SessionID)
		assert.Equal(t, "build", in.Agent)
		assert.Equal(t, "tool", in.Source.Type)
		assert.NotEmpty(t, in.Source.ID)
		assert.Equal(t, opencode.Allow, in.Effect, "no rule asks")
		if name != "" {
			rec.SaveFile(t, filepath.Join("plugin", name), append(in.Raw, '\n'))
		}

		return in
	}

	t.Run("a call the guard lets be", func(t *testing.T) {
		for _, tt := range []struct {
			tool   string
			args   map[string]any
			action string
			touch  string
			canon  []string
			record string
		}{
			{"shell", map[string]any{"command": "echo agentkit-plugin-ran"}, opencode.ActionShell, "echo agentkit-plugin-ran",
				[]string{opencode.ToolBash}, "evaluate-shell.json"},
			{"read", map[string]any{"path": "a.txt"}, opencode.ActionRead, "a.txt", []string{opencode.ToolRead}, "evaluate-read.json"},
			{"write", map[string]any{"path": "b.txt", "content": "agentkit-plugin\n"}, opencode.ActionEdit, "b.txt",
				[]string{opencode.ToolEdit, opencode.ToolWrite}, "evaluate-write.json"},
			{mcpTool, map[string]any{}, mcpTool, "*", []string{"mcp__" + guardServer + "__" + livetest.MCPTool}, "evaluate-mcp.json"},
		} {
			t.Run(tt.tool, func(t *testing.T) {
				ns := call(t, tt.tool, tt.args)
				assert.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type)
				var ended opencode.ToolEnded
				require.True(t, find(t, ns, opencode.NotifyToolSuccess, &ended), "the call went")
				in := evaluated(t, tt.action, tt.touch, tt.record)
				assert.Equal(t, names, in.MCPServers, "the plugin tells the servers of the directory")
				assert.Equal(t, tt.canon, opencode.ActionTools(in.Action, in.MCPServers))
				var tools []string
				for _, c := range in.Calls(proj) {
					tools = append(tools, c.Tool)
				}
				assert.Equal(t, tt.canon, tools, "the call in the words of Claude Code")
			})
		}
		assert.FileExists(t, filepath.Join(proj, "b.txt"))
		assert.Equal(t, 1, mcp.ToolCalls())
		assert.Contains(t, lastResult(t), mcp.Word, "the tool of the server answered the model")
	})

	t.Run("a deny reaches the model and the stream", func(t *testing.T) {
		ns := call(t, "shell", map[string]any{"command": "echo " + guardDeny})
		assert.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type, "the model goes on")
		var failed opencode.ToolEnded
		require.True(t, find(t, ns, opencode.NotifyToolFailed, &failed))
		require.NotNil(t, failed.Error)
		assert.Contains(t, failed.Error.Message, guardNo)
		assert.Contains(t, lastResult(t), guardNo, "as it is, with its &&")
		evaluated(t, opencode.ActionShell, "echo "+guardDeny, "")
	})

	t.Run("an ask reaches the person and a reject the model", func(t *testing.T) {
		prompt(t, "shell", map[string]any{"command": "echo " + guardAsk})
		ns := sc.until(t, s.ID, opencode.NotifyPermissionAsked)
		var asked opencode.PermissionRequest
		require.True(t, find(t, ns, opencode.NotifyPermissionAsked, &asked))
		assert.Equal(t, guardAsks, asked.Message)
		assert.Equal(t, opencode.ActionShell, asked.Action)
		pending, err := sc.PermissionRequests(ctx, proj)
		require.NoError(t, err)
		require.Len(t, pending, 1)
		assert.Equal(t, guardAsks, pending[0].Message)

		const why = "not now"
		require.NoError(t, sc.ReplyPermission(ctx, s.ID, asked.ID, opencode.PermissionReply{Decision: opencode.ReplyReject, Message: why}))
		ns = sc.turn(t, s.ID)
		assert.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type)
		assert.Contains(t, lastResult(t), why)
	})

	t.Run("the agent cannot change the plugin's file", func(t *testing.T) {
		before, err := os.ReadFile(p.Path(proj))
		require.NoError(t, err)
		rel, err := filepath.Rel(proj, p.Path(proj))
		require.NoError(t, err)
		ns := call(t, "write", map[string]any{"path": rel, "content": "export default {}\n"})
		var failed opencode.ToolEnded
		require.True(t, find(t, ns, opencode.NotifyToolFailed, &failed))
		require.NotNil(t, failed.Error)
		assert.Contains(t, failed.Error.Message, "the plugin's own file")
		after, err := os.ReadFile(p.Path(proj))
		require.NoError(t, err)
		assert.Equal(t, string(before), string(after))
	})

	t.Run("a changed plugin is set up again with its new settings alone", func(t *testing.T) {
		moved := t.TempDir()
		changed := p
		changed.Env = maps.Clone(p.Env)
		changed.Env[guardDirEnv] = moved
		ok, err := changed.Write(proj)
		require.NoError(t, err)
		require.True(t, ok)
		require.EventuallyWithT(t, func(c *assert.CollectT) {
			setups, err := filepath.Glob(filepath.Join(moved, "setup-*"))
			require.NoError(c, err)
			assert.NotEmpty(c, setups)
		}, 30*time.Second, 100*time.Millisecond, "the service sets the plugin up again by itself")

		olds := len(readDumps(t, dumps, opencode.ReadPermission))
		const command = "echo agentkit-plugin-changed"
		ns := call(t, "shell", map[string]any{"command": command})
		assert.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type)
		news := readDumps(t, moved, opencode.ReadPermission)
		require.Len(t, news, 1, "the command of the new settings decided")
		assert.Equal(t, []string{command}, news[0].Resources)
		assert.Len(t, readDumps(t, dumps, opencode.ReadPermission), olds, "the hook of the old settings is gone")
	})
}

// TestLiveOpencodeSessionDeafGuard has a guard that does not end on SIGTERM
// and says nothing: its time is up all the same, and the call goes on.
func TestLiveOpencodeSessionDeafGuard(t *testing.T) {
	livetest.Need(t, opencode.Bin)
	proj := resolved(t, t.TempDir())
	git(t, proj, "init", "-q")
	p := opencode.Plugin{Name: "agentkit-deaf", Evaluate: []string{"/bin/sh", "-c", `trap "" TERM; sleep 60 & wait`}, Timeout: time.Second}
	_, err := p.Write(proj)
	require.NoError(t, err)

	llm := livetest.NewLLM(t)
	ep, _ := standInService(t, llm)
	sc := dialService(t, ep)
	s, err := sc.CreateSession(t.Context(), opencode.SessionCreate{Title: "agentkit deaf guard", Model: &standInModel, Location: &opencode.Location{Directory: proj}})
	require.NoError(t, err)
	llm.Call(livetest.ToolCall{Name: opencode.ActionShell, Args: map[string]any{"command": "touch ran.txt", "description": "a command"}})
	start := time.Now()
	_, err = sc.Prompt(t.Context(), s.ID, opencode.Prompt{Text: "run it"})
	require.NoError(t, err)
	ns := sc.turn(t, s.ID)
	took := time.Since(start)
	t.Logf("the turn took %v", took)
	assert.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type)
	assert.FileExists(t, filepath.Join(proj, "ran.txt"), "a guard that does not answer changes nothing")
	assert.Less(t, took, 20*time.Second)
	assert.Greater(t, took, time.Second, "it was waited for")
}
