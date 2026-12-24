package codex_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/codex/codextest"
	"github.com/vmkteam/agentkit/internal/testkit"
)

// testDaemon is a daemon whose model asks to run a command and then answers,
// once a client gives it a turn.
func testDaemon() (socket string, stop func()) {
	tb := testkit.NewTB()
	srv := codextest.NewServer(tb)
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for len(srv.Calls(codex.MethodTurnStart)) == 0 {
			select {
			case <-quit: // the example ended before a turn
				return
			case <-time.After(time.Millisecond):
			}
		}
		var turn codex.TurnStartParams
		_ = json.Unmarshal(srv.Calls(codex.MethodTurnStart)[0], &turn)
		srv.ApproveCommand(turn.ThreadID, "go test ./...").Reply(tb, 10*time.Second)
		srv.Complete(turn.ThreadID, codextest.Completion{Text: "All tests pass."})
	}()

	return srv.Socket, func() {
		close(quit)
		<-done
		tb.Close()
	}
}

// config is a file of a directory of its own with text in it.
func config(text string) (path string, remove func()) {
	dir, _ := os.MkdirTemp("", "example-*")
	path = filepath.Join(dir, "config.toml")
	_ = os.WriteFile(path, []byte(text), 0o600)

	return path, func() { _ = os.RemoveAll(dir) }
}

// A turn of a live session: a thread of the daemon, a prompt, an approval of
// a command and the answer. A person's TUI on the same daemon sees it all. The
// daemon here is one of codextest; yours is that of codex.StartDaemon, at
// codex.SocketPath.
func ExampleDial() {
	ctx := context.Background()
	socket, stop := testDaemon()
	defer stop()

	done := make(chan struct{})
	c, err := codex.Dial(ctx, socket, codex.ClientOptions{
		Info:   codex.ClientInfo{Name: "mytool", Version: "1.0.0"},
		OptOut: codex.DeltaNotifications(),
		Handler: func(c *codex.Client, m codex.Message) {
			switch m.Method {
			case codex.RequestCommandApproval: // a request: the daemon waits for the answer
				var a codex.CommandApproval
				decision := codex.DecisionDecline
				if err := m.Decode(&a); err == nil && a.Kind == codex.CommandRun && a.Network == nil {
					fmt.Println("asks to run:", a.CommandText())
					decision = codex.DecisionAccept
				}
				_ = c.Respond(m.ID, codex.ApprovalResponse{Decision: decision})
			case codex.NotifyTurnCompleted:
				var e codex.TurnEvent
				_ = m.Decode(&e)
				fmt.Println(e.Turn.Status+":", e.Turn.Text())
				close(done)
			}
		},
	})
	if err != nil { // codex.ErrNoSocket: no daemon there
		fmt.Println(err)

		return
	}
	defer c.Close()

	th, err := c.ThreadStart(ctx, codex.ThreadStartParams{Cwd: "/srv/project", ApprovalPolicy: codex.ApprovalOnRequest})
	if err != nil {
		fmt.Println(err)

		return
	}
	if _, err = c.TurnStart(ctx, codex.TurnStartParams{ThreadID: th.ID, Input: codex.TextInput("Run the tests.")}); err != nil {
		fmt.Println(err)

		return
	}

	select {
	case <-done:
	case <-c.Done(): // the daemon went away: Dial, ThreadResume and LastTurn, which tells a turn cut off as interrupted
		fmt.Println(c.Err())
	}
	// Output:
	// asks to run: go test ./...
	// completed: All tests pass.
}

// The connection breaks after TurnStart, and the daemon ends the turn while the
// client is away. The new connection asks for the last turn, and whether it is
// its own: a person may have started another in the thread.
func ExampleClient_LastTurn() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tb := testkit.NewTB() // t, in a test
	defer tb.Close()
	srv := codextest.NewServer(tb)
	opts := codex.ClientOptions{Info: codex.ClientInfo{Name: "mytool", Version: "1.0.0"}}
	first, err := codex.Dial(ctx, srv.Socket, opts)
	if err != nil {
		fmt.Println(err)

		return
	}
	defer first.Close()
	th, err := first.ThreadStart(ctx, codex.ThreadStartParams{Cwd: "/srv/project"})
	if err != nil {
		fmt.Println(err)

		return
	}
	turn, err := first.TurnStart(ctx, codex.TurnStartParams{ThreadID: th.ID, Input: codex.TextInput("Run the tests.")})
	if err != nil {
		fmt.Println(err)

		return
	}
	srv.DropClients()
	srv.Complete(th.ID, codextest.Completion{Text: "All tests pass."})

	c, err := codex.Dial(ctx, srv.Socket, opts)
	if err != nil {
		fmt.Println(err)

		return
	}
	defer c.Close()
	if _, err = c.ThreadResume(ctx, th.ID); err != nil {
		fmt.Println(err)

		return
	}
	last, ok, err := c.LastTurn(ctx, th.ID)
	switch {
	case err != nil:
		fmt.Println(err)
	case !ok || last.ID != turn.ID:
		fmt.Println("Check the thread history before retrying.")
	case last.Status == codex.TurnCompleted:
		fmt.Println(last.Text())
	default:
		fmt.Println(last.Status)
	}
	fmt.Println("turns started", len(srv.Calls(codex.MethodTurnStart)))
	// Output:
	// All tests pass.
	// turns started 1
}

// A PreToolUse hook gets the input of a Claude Code hook. Codex has no ask: a
// hook denies, or says nothing.
func ExampleReadHook() {
	stdin := strings.NewReader(`{"hook_event_name":"PreToolUse","session_id":"s1","turn_id":"t1","tool_name":"Bash","tool_input":{"command":"git push"}}`)

	in, err := codex.ReadHook(stdin)
	if err != nil || in.ToolName != codex.ToolBash || !strings.Contains(string(in.ToolInput), "git push") {
		return
	}
	out := codex.HookOutput{Specific: &codex.HookSpecific{
		Event:                    in.Event,
		PermissionDecision:       codex.PermissionDeny,
		PermissionDecisionReason: "not on this branch",
	}}
	if err = out.Write(os.Stdout); err != nil {
		fmt.Println(err)
	}
	// Output: {"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"not on this branch"}}
}

// An MCP server goes into config.toml with the comments and the rest of the
// file as they were.
func ExampleConfig_SetMCPServer() {
	path, remove := config("# mine\nmodel = \"gpt-6-luna\" # fast\n") // codex.ProjectConfigPath(project)
	defer remove()

	cfg, err := codex.ReadConfig(path)
	if err != nil {
		fmt.Println(err)

		return
	}
	err = cfg.SetMCPServer("tracker", codex.MCPServerConfig{URL: "https://example.com/mcp", ToolsApproval: codex.ToolsPrompt})
	if err != nil {
		fmt.Println(err)

		return
	}
	if _, err = cfg.Write(path); err != nil { // codex.ErrConfigChanged: read again
		fmt.Println(err)

		return
	}
	text, _ := os.ReadFile(path)
	fmt.Print(string(text))
	// Output:
	// # mine
	// model = "gpt-6-luna" # fast
	//
	// [mcp_servers.tracker]
	// url = "https://example.com/mcp"
	// default_tools_approval_mode = "prompt"
}

// The arguments of a person's TUI that stays on the shared daemon and goes on
// with a thread of your client.
func ExampleOnDaemon() {
	kept, dropped, rest := codex.OnDaemon([]string{"--model=gpt-6-sol", "-c", "x=1", "fix", "the", "test"})
	fmt.Println("dropped:", dropped)
	tui := codex.TUI{Session: "01a29812-267a-7d73-ba8a-fa6214359836", Extra: kept, Prompt: strings.Join(rest, " ")}
	fmt.Printf("%q\n", tui.Args())
	// Output:
	// dropped: [-c x=1]
	// ["resume" "--model=gpt-6-sol" "--" "01a29812-267a-7d73-ba8a-fa6214359836" "fix the test"]
}
