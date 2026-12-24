package claude_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/claude/claudetest"
)

// A PreToolUse hook that keeps the agent off git push. In a hook process the
// input is os.Stdin and the answer goes to os.Stdout.
func ExampleReadHook() {
	stdin := strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"s1","tool_name":"Bash","tool_input":{"command":"git push"}}`)

	in, err := claude.ReadHook(stdin)
	if err != nil {
		return // fail open: a broken hook must not stop the session
	}
	if in.Event != claude.HookPreToolUse || !strings.Contains(string(in.ToolInput), "git push") {
		return // nothing said: the call goes on by the rules
	}
	out := claude.HookOutput{Specific: &claude.HookSpecific{
		Event:                    in.Event,
		PermissionDecision:       claude.PermissionDeny,
		PermissionDecisionReason: "not on this branch",
	}}
	if err = out.Write(os.Stdout); err != nil {
		fmt.Println(err)
	}
	// Output: {"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"not on this branch"}}
}

// A statusline command prints a line of its own from what Claude Code tells.
func ExampleReadStatus() {
	stdin := strings.NewReader(`{"model":{"id":"claude-opus-5-6","display_name":"Opus 5.6"},` +
		`"cost":{"total_cost_usd":0.42},"context_window":{"used_percentage":37}}`)

	s, err := claude.ReadStatus(stdin)
	if err != nil {
		return
	}
	line := fmt.Sprintf("%s $%.2f", s.Model.DisplayName, s.Cost.TotalCostUSD)
	if p := s.ContextWindow.UsedPercentage; p != nil { // nil before the first answer
		line += fmt.Sprintf(" %.0f%%", *p)
	}
	fmt.Println(line)
	// Output: Opus 5.6 $0.42 37%
}

// Hooks of a tool go next to the person's own, and the next call replaces
// only them; without hooks it takes them out.
func ExampleSettings_SetHooks() {
	project, err := os.MkdirTemp("", "example-*")
	if err != nil {
		return
	}
	defer func() { _ = os.RemoveAll(project) }()

	path := claude.LocalSettingsPath(project)
	s, err := claude.ReadSettings(path) // no file: empty settings
	if err != nil {
		fmt.Println(err)

		return
	}
	mine := func(command string) bool { return strings.HasPrefix(command, "/usr/bin/mytool hook ") }
	err = s.SetHooks(mine, []claude.Hook{
		{Event: claude.HookPreToolUse, Matcher: claude.ToolBash, Command: "/usr/bin/mytool hook pre", Timeout: 10 * time.Second},
		{Event: claude.HookStop, Command: "/usr/bin/mytool hook stop", AsyncRewake: true},
	})
	if err != nil {
		fmt.Println(err)

		return
	}
	changed, err := s.Write(path) // claude.ErrSettingsChanged: read again
	fmt.Println(changed, err)

	for _, h := range s.Hooks() {
		fmt.Println(h.Event, h.Matcher, h.Command)
	}
	err = s.SetHooks(mine, nil) // uninstalled
	fmt.Println(len(s.Hooks()), err)
	// Output:
	// true <nil>
	// PreToolUse Bash /usr/bin/mytool hook pre
	// Stop  /usr/bin/mytool hook stop
	// 0 <nil>
}

// The servers of a Claude Code with a config of its own. Add and Remove go
// through claude mcp; List and Get read the files.
func ExampleMCP() {
	config, err := os.MkdirTemp("", "example-*")
	if err != nil {
		return
	}
	defer func() { _ = os.RemoveAll(config) }()
	_ = os.WriteFile(filepath.Join(config, ".claude.json"), []byte(`{"mcpServers":{"tracker":{"type":"http","url":"https://example.com/mcp"}}}`), 0o600)

	servers := claude.MCP{Scope: claude.MCPUser, Env: append(os.Environ(), claude.ConfigDirEnv+"="+config)}
	srv, ok, err := servers.Get("tracker")
	fmt.Println(srv.URL, ok, err)
	// Output: https://example.com/mcp true <nil>
}

// The answers of a session from its transcript. A live one is followed with
// Tail from TranscriptPath.
func ExampleReadTranscript() {
	data, err := claudetest.ReadFile("transcript/interactive-ok.jsonl")
	if err != nil {
		return
	}
	entries, err := claude.ReadTranscript(bytes.NewReader(data))
	if err != nil {
		fmt.Println(err)

		return
	}
	for _, e := range entries {
		if e.Type == "assistant" && e.Message.Text() != "" {
			fmt.Println(e.Message.Text())
		}
	}
	fmt.Println("the turn is over:", claude.TurnEnded(entries))
	// Output:
	// PONG
	// the turn is over: true
}

// The flags of a person's TUI for a new process of the same session: those
// that continue another one go.
func ExampleWithoutResume() {
	args := claude.WithoutResume([]string{"--model=opus", "--resume=5d4e5a41", "-c"})
	fmt.Println(claude.TUI{Name: "review", Extra: args}.Args())
	// Output: [--name=review --model=opus]
}
