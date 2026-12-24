//go:build unix

package claude_test

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/claude/claudetest"
	"github.com/vmkteam/agentkit/internal/testkit"
	"github.com/vmkteam/agentkit/tmux"
	"github.com/vmkteam/agentkit/tmux/tmuxtest"
)

func TestMain(m *testing.M) {
	testkit.SkipWithout(tmux.Bin, "^ExampleInteractive$")
	os.Exit(m.Run())
}

// testTUI is what a test of yours has from tmuxtest.New(t) and
// claudetest.InstallTUI(t, …): a tmux server of its own and a fake Claude Code that answers
// each prompt as a recorded one did.
func testTUI() (server *tmux.Client, stop func()) {
	tb := testkit.NewTB()
	turn, err := claudetest.RecordedTurn("interactive-ok")
	if err != nil {
		tb.Fatal(err)
	}
	claudetest.InstallTUI(tb, claudetest.TUI{Turns: []claudetest.TUITurn{turn}})

	return tmuxtest.New(tb), tb.Close
}

// Two turns of a session in one tmux window a person can attach to. With
// agentkit.Run the same is Options.Interactive of a Spec.
func ExampleInteractive() {
	ctx := context.Background()
	server, stop := testTUI() // of this example: a fake Claude Code in a server of its own
	defer stop()

	in := claude.Interactive{Tmux: server} // the zero value: the server of the user
	first, err := in.Run(ctx, claude.Turn{Prompt: "Reply with PONG."})
	if err != nil {
		fmt.Println(err)

		return
	}
	next, err := in.Run(ctx, claude.Turn{Prompt: "Once more.", Exec: claude.Exec{Session: first.Session}})
	if err != nil {
		fmt.Println(err)

		return
	}
	fmt.Println("the same window:", first.Window == next.Window)

	var s claude.Stream
	for _, e := range next.Entries {
		s.Entry(e)
	}
	fmt.Println(s.Text())
	fmt.Println(in.Kill(ctx, first.Session)) // the transcript stays
	// Output:
	// the same window: true
	// PONG
	// <nil>
}
