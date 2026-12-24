//go:build unix

package tmux_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/internal/testkit"
	"github.com/vmkteam/agentkit/tmux"
	"github.com/vmkteam/agentkit/tmux/tmuxtest"
)

func TestMain(m *testing.M) {
	testkit.SkipWithout(tmux.Bin, "^Example")
	os.Exit(m.Run())
}

// A program in a window of its own: its input is pasted, its screen is read.
func ExampleClient() {
	ctx := context.Background()
	tb := testkit.NewTB() // the t of a test
	defer tb.Close()
	c := tmuxtest.New(tb) // &tmux.Client{} is the server of the user

	pane, err := c.NewSession(ctx, tmux.SessionSpec{
		Name:        "agent-1",
		PaneOptions: []tmux.Option{{Name: "remain-on-exit", Value: "on"}},
		Env:         []string{"PATH=/usr/bin:/bin"}, // this and nothing of the server's
		Cmd:         []string{"cat"},
	})
	if err != nil {
		fmt.Println(err)

		return
	}
	if err = c.Paste(ctx, pane, "hello"); err != nil {
		fmt.Println(err)

		return
	}
	if err = c.SendKeys(ctx, pane, "Enter"); err != nil {
		fmt.Println(err)

		return
	}
	for range 100 { // cat prints the line it read under the one typed
		screen, _ := c.Capture(ctx, pane, 0, false)
		if strings.Count(screen, "hello") == 2 {
			fmt.Println("cat answered")

			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Println(c.KillSession(ctx, "agent-1"))
	// Output:
	// cat answered
	// <nil>
}
