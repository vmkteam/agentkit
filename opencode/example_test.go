package opencode_test

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/vmkteam/agentkit/internal/testkit"
	"github.com/vmkteam/agentkit/opencode"
	"github.com/vmkteam/agentkit/opencode/opencodetest"
)

// testService is a service whose model asks to run a command and then
// answers, once a client prompts a session.
func testService() (ep opencode.Endpoint, stop func()) {
	tb := testkit.NewTB()
	srv := opencodetest.NewService(tb)
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-quit: // the example ended before a prompt
				return
			case <-time.After(time.Millisecond):
			}
			for _, c := range srv.Calls() {
				id, ok := strings.CutSuffix(strings.TrimPrefix(c.Path, "/api/session/"), "/prompt")
				if !ok || !srv.Active(id) {
					continue
				}
				srv.Ask(id, "go test ./...").Reply(tb, 10*time.Second)
				srv.Complete(id, opencodetest.Completion{Text: "All tests pass."})

				return
			}
		}
	}()

	return opencode.Endpoint{URL: srv.URL, Password: srv.Password}, func() {
		close(quit)
		<-done
		tb.Close()
	}
}

// A turn of a live session: a session of the service, a prompt, a permission
// and the answer. A person's TUI on the service sees it all.
func ExampleNewClient() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ep, stop := testService() // a fake of this example; yours is opencode.StartService
	defer stop()

	c := opencode.NewClient(ep, opencode.ClientOptions{})
	events, ended := make(chan opencode.Notification), make(chan error, 1)
	go func() {
		ended <- c.Events(ctx, func(n opencode.Notification) {
			select {
			case events <- n:
			case <-ctx.Done(): // nobody reads any more
			}
		})
	}()
	<-events // server.connected: the stream is open

	s, err := c.CreateSession(ctx, opencode.SessionCreate{
		Title:       "review",
		Location:    &opencode.Location{Directory: "/srv/project"},
		Permissions: []opencode.Rule{{Action: opencode.ActionShell, Effect: opencode.Ask}},
	})
	if err != nil {
		fmt.Println(err)

		return
	}
	if _, err = c.Prompt(ctx, s.ID, opencode.Prompt{Text: "Run the tests."}); err != nil {
		fmt.Println(err)

		return
	}

	for {
		var n opencode.Notification
		select {
		case n = <-events:
		case err = <-ended: // a reader that goes on reconnects: the example of Client.Events
			fmt.Println(err)

			return
		}
		if n.SessionID() != s.ID {
			continue
		}
		switch n.Type {
		case opencode.NotifyPermissionAsked:
			var p opencode.PermissionRequest
			_ = n.Decode(&p)
			fmt.Println("asks to run:", p.Resources)
			_ = c.ReplyPermission(ctx, s.ID, p.ID, opencode.PermissionReply{Decision: opencode.ReplyOnce})
		case opencode.NotifyTextEnded:
			var e opencode.TextEnded
			_ = n.Decode(&e)
			fmt.Println(e.Text)
		case opencode.NotifyExecutionSucceeded, opencode.NotifyExecutionFailed, opencode.NotifyExecutionInterrupted:
			return
		}
	}
	// Output:
	// asks to run: [go test ./...]
	// All tests pass.
}

// brokenService is a service whose stream breaks in the middle of a turn of
// the session id, in dir; the turn ends while nobody listens.
func brokenService() (ep opencode.Endpoint, id, dir string, stop func()) {
	tb := testkit.NewTB()
	srv := opencodetest.NewService(tb)
	dir = tb.TempDir()
	id = srv.AddSession(dir)
	srv.HumanPrompt(id, "Run the tests.")
	done := make(chan struct{})
	go func() {
		defer close(done)
		for srv.Streams() == 0 {
			time.Sleep(time.Millisecond)
		}
		srv.Pause()
		srv.Complete(id, opencodetest.Completion{Text: "All tests pass."})
		srv.Resume()
	}()

	return opencode.Endpoint{URL: srv.URL, Password: srv.Password}, id, dir, func() {
		<-done
		tb.Close()
	}
}

// A turn followed through a break of the stream. The events of the break are
// gone: once a new stream is open, the client asks for what it missed — what
// waits for an answer, then whether the turn still goes, then how it ended.
func ExampleClient_Events() {
	ep, session, dir, stop := brokenService() // a fake of this example
	defer stop()
	c := opencode.NewClient(ep, opencode.ClientOptions{})

	missed := func(ctx context.Context) (ended bool) {
		asked, err := c.PermissionRequests(ctx, dir)
		if err != nil {
			return false
		}
		for _, p := range asked {
			_ = c.ReplyPermission(ctx, p.SessionID, p.ID, opencode.PermissionReply{Decision: opencode.ReplyOnce})
		}
		active, err := c.ActiveSessions(ctx)
		if err != nil || slices.Contains(active, session) {
			return false // it goes on: its events are in the stream now
		}
		messages, _, err := c.Messages(ctx, session, opencode.MessagesOptions{Type: opencode.MessageAssistant, Limit: 1})
		if err != nil || len(messages) == 0 {
			return false
		}
		fmt.Println(messages[0].LastText())

		return true
	}

	for ended := false; !ended; {
		ctx, cancel := context.WithCancel(context.Background())
		_ = c.Events(ctx, func(n opencode.Notification) {
			switch {
			case n.Type == opencode.NotifyServerConnected:
				ended = missed(ctx)
			case n.SessionID() == session && n.Type == opencode.NotifyIdle:
				ended = true
			}
			if ended {
				cancel()
			}
		})
		cancel()
		time.Sleep(10 * time.Millisecond) // a stopping service refuses for a while
	}
	// Output: All tests pass.
}

// The guard of a Plugin: a command that gets each call of a tool. Calls gives
// it as a hook of Claude Code would get it.
func ExampleReadPermission() {
	stdin := strings.NewReader(`{"sessionID":"ses_1","action":"shell","resources":["git push"],"effect":"allow"}`)

	in, err := opencode.ReadPermission(stdin)
	if err != nil {
		return // nothing said: the rules decide
	}
	for _, call := range in.Calls("/srv/project") {
		if call.Tool == opencode.ToolBash && strings.Contains(string(call.Input), "git push") {
			_ = opencode.PermissionOutput{Effect: opencode.Deny, Message: "not on this branch"}.Write(os.Stdout)

			return
		}
	}
	// Output: {"effect":"deny","message":"not on this branch"}
}

// A plugin of the project that asks your binary about each call of a tool.
func ExamplePlugin() {
	project, err := os.MkdirTemp("", "example-*")
	if err != nil {
		return
	}
	defer func() { _ = os.RemoveAll(project) }()

	p := opencode.Plugin{Name: "mytool", Evaluate: []string{"/usr/bin/mytool", "guard"}}
	changed, err := p.Write(project) // a new one: Client.Reload, for a running service
	fmt.Println(changed, err)
	back, err := opencode.ReadPlugin(project, "mytool")
	fmt.Println(back.Evaluate, err)
	removed, err := opencode.RemovePlugin(project, "mytool")
	fmt.Println(removed, err)
	// Output:
	// true <nil>
	// [/usr/bin/mytool guard] <nil>
	// true <nil>
}

// The arguments of a person's TUI that stays on the service and opens a
// session of your client.
func ExampleOnService() {
	kept, dropped, prompt := opencode.OnService([]string{"--standalone", "--log-level=DEBUG", "--prompt", "fix the test"})
	fmt.Println("dropped:", dropped)
	tui := opencode.TUI{Server: "http://127.0.0.1:49374", Session: "ses_1", Prompt: prompt, Extra: kept}
	fmt.Printf("%q\n", tui.Args())
	// Output:
	// dropped: [--standalone]
	// ["--server=http://127.0.0.1:49374" "--session=ses_1" "--prompt=fix the test" "--log-level=DEBUG"]
}
