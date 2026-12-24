package agentkit_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/claude/claudetest"
	"github.com/vmkteam/agentkit/codex/codextest"
	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/opencode/opencodetest"
)

// recorded is an Executor that plays back what a harness printed in a real
// run, instead of starting it: the place of Host or Docker in production.
type recorded struct{ fakebin.Record }

func (r recorded) Exec(_ context.Context, _ agentkit.Cmd, stdout io.Writer) error {
	_, err := stdout.Write(r.Stdout)

	return err
}

// A one-shot run of Claude Code: a prompt in, the answer, the money and a
// failure a caller can act on out.
func ExampleRun() {
	rec, _ := claudetest.Load("exec-ok")
	r, err := agentkit.Run(context.Background(), agentkit.Spec{
		Harness:  agentkit.Claude,
		Dir:      ".",
		Prompt:   "Reply with exactly the word OK.",
		Model:    "claude-haiku-5-5",
		Access:   agentkit.ReadOnly,
		Isolated: true,
		Timeout:  5 * time.Minute,
		Exec:     recorded{rec}, // agentkit.Host{} or agentkit.Docker{…}
	})
	var f *agentkit.Failure
	switch {
	case err == nil:
		fmt.Printf("%s: %s, $%.3f %s\n", r.Model, r.Text, r.Cost.USD, r.Cost.Source)
	case errors.As(err, &f) && !f.ResetAt.IsZero():
		fmt.Println("wait until", f.ResetAt) // a used-up plan or a rate limit
	default:
		fmt.Println(agentkit.ReasonOf(err), err)
	}
	// Output: claude-haiku-5-5: OK, $0.001 reported
}

// The same run of Codex. It reports tokens and no price, so the cost is an
// estimate by the table.
func ExampleRun_codex() {
	rec, _ := codextest.Load("exec-ok")
	r, err := agentkit.Run(context.Background(), agentkit.Spec{
		Harness: agentkit.Codex,
		Dir:     ".",
		Prompt:  "A train leaves at 9:40 and rides 2 hours 45 minutes. When does it arrive?",
		Model:   "gpt-6-luna",
		Access:  agentkit.ReadOnly,
		Exec:    recorded{rec},
	})
	if err != nil {
		fmt.Println(agentkit.ReasonOf(err), err)

		return
	}
	fmt.Println(r.Text, r.Cost.Source)
	// Output: 12:25 estimated
}

// The same run of opencode, whose models are named with their provider.
func ExampleRun_opencode() {
	rec, _ := opencodetest.Load("run-ok")
	r, err := agentkit.Run(context.Background(), agentkit.Spec{
		Harness: agentkit.Opencode,
		Dir:     ".",
		Prompt:  "Reply with exactly the word OK.",
		Model:   "opencode/deepseek-v4.1-flash-free",
		Access:  agentkit.ReadOnly,
		Exec:    recorded{rec},
	})
	if err != nil {
		fmt.Println(agentkit.ReasonOf(err), err)

		return
	}
	fmt.Println(r.Text, r.Cost.Source)
	// Output: OK reported
}

// OnEvent follows a run as it goes. Detail is safe for a log; Input and
// Output are whole, file contents and secrets included.
func ExampleRun_events() {
	rec, _ := claudetest.Load("exec-tool")
	_, err := agentkit.Run(context.Background(), agentkit.Spec{
		Harness: agentkit.Claude,
		Prompt:  "Read note.txt and reply with its only word.",
		Exec:    recorded{rec},
		OnEvent: func(e agentkit.Event) {
			switch e.Kind {
			case agentkit.Tool:
				fmt.Println("calls", e.Tool)
			case agentkit.ToolResult:
				fmt.Println("done, failed:", e.Failed)
			case agentkit.Text:
				fmt.Println("says", e.Text)
			case agentkit.Session, agentkit.Spend, agentkit.Retry:
			}
		},
	})
	if err != nil {
		fmt.Println(agentkit.ReasonOf(err), err)
	}
	// Output:
	// calls Read
	// done, failed: false
	// says marker-4217
}

// A session goes on by its id. Spent carries what its earlier runs accounted
// for, so that each Result is of its own run whatever the harness counts.
func ExampleSpent() {
	first, _ := claudetest.Load("exec-ok")
	second, _ := claudetest.Load("exec-resume")
	s := agentkit.Spec{Harness: agentkit.Claude, Prompt: "Remember the number 7.", Exec: recorded{first}}
	r, err := agentkit.Run(context.Background(), s)
	if err != nil {
		fmt.Println(err)

		return
	}

	s.Session, s.Spent = r.Session, s.Spent.Add(r)
	s.Prompt, s.Exec = "What number?", recorded{second}
	r, err = agentkit.Run(context.Background(), s)
	if err != nil {
		fmt.Println(err)

		return
	}
	fmt.Println(r.Text)
	// Output: 7
}

// A failed run: the reason says what to do, and the Result still has what
// the run spent.
func ExampleReasonOf() {
	rec, _ := codextest.Load("exec-bad-model")
	r, err := agentkit.Run(context.Background(), agentkit.Spec{
		Harness: agentkit.Codex, Prompt: "Hello.", Model: "gpt-nonexistent-9", Exec: recorded{rec},
	})
	switch agentkit.ReasonOf(err) {
	case agentkit.Quota:
		fmt.Println("wait until ResetAt of the Failure")
	case agentkit.RateLimit, agentkit.Overloaded, agentkit.Server:
		fmt.Println("try again soon")
	case agentkit.Billing, agentkit.Auth:
		fmt.Println("a person has to fix the account")
	case agentkit.ContextOverflow:
		fmt.Println("start a new session")
	case agentkit.Refusal, agentkit.BadRequest:
		fmt.Println("the same request fails again; what it spent is known:", r != nil)
	case agentkit.Cancelled, agentkit.Timeout, agentkit.Other:
		fmt.Println(err)
	}
	// Output: the same request fails again; what it spent is known: true
}

// A soft budget for one run. Spend reports cumulative totals. A provider can
// report usage after the last billable action, so also check the final cost
// before starting another run. This policy stops on an unknown price.
func ExampleRun_budget() {
	const limitUSD = 0.0001
	ctx, stop := context.WithCancelCause(context.Background())
	defer stop(nil)
	budget := errors.New("budget reached")
	unpriced := errors.New("unknown price")
	check := func(cost agentkit.Cost) {
		switch {
		case cost.Source == agentkit.Unknown:
			stop(unpriced)
		case cost.USD >= limitUSD:
			stop(budget)
		}
	}
	rec, _ := claudetest.Load("exec-ok")
	r, err := agentkit.Run(ctx, agentkit.Spec{
		Harness: agentkit.Claude,
		Prompt:  "Reply with exactly the word OK.",
		Access:  agentkit.ReadOnly,
		Exec:    recorded{rec},
		OnEvent: func(e agentkit.Event) {
			if e.Kind == agentkit.Spend {
				check(e.Cost)
			}
		},
	})
	if r != nil {
		check(r.Cost)
		fmt.Println("tokens used", r.Usage.Total() > 0)
	}
	if err != nil {
		fmt.Println(err)
	}
	if cause := context.Cause(ctx); cause != nil {
		fmt.Println(cause)
	}
	// Output:
	// tokens used true
	// budget reached
}
