//go:build unix

package agentkit_test

import (
	"context"
	"fmt"
	"os"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/claude/claudetest"
	"github.com/vmkteam/agentkit/internal/testkit"
)

func ExampleHost() {
	c := agentkit.Cmd{Bin: "echo", Args: []string{"hello from the harness"}}
	if err := (agentkit.Host{}).Exec(context.Background(), c, os.Stdout); err != nil {
		fmt.Println(agentkit.ReasonOf(err), err)
	}
	// Output: hello from the harness
}

// Is the harness here, and does this module know its release?
func ExampleCheck() {
	tb := testkit.NewTB() // the t of a test
	defer tb.Close()
	claudetest.Install(tb, "exec-ok") // a fake claude on PATH

	in := agentkit.Check(context.Background(), agentkit.Claude, nil)
	switch in.State {
	case agentkit.Missing, agentkit.Outdated:
		fmt.Println("run:", in.Hint)
	case agentkit.Tested, agentkit.Untested:
		fmt.Println("claude is", in.State)
	}
	// Output: claude is tested
}
