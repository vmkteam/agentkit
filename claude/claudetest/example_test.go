package claudetest_test

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/claude/claudetest"
)

// A failure without a record is made of one that has it: a used-up limit of
// a subscription is a failed call too, with words of its own. In a test, put
// it on PATH with fakebin.Install(t, claude.Bin, rec.Reply()).
func ExampleLoad() {
	rec, err := claudetest.Load("exec-auth")
	if err != nil {
		fmt.Println(err)

		return
	}
	rec.Stdout = []byte(strings.NewReplacer(
		`"authentication_failed"`, `"rate_limit"`,
		`"authentication_error"`, `"rate_limit_error"`,
		`"api_error_status":401`, `"api_error_status":429`,
		`Invalid API key · Fix external API key`, `You've hit your session limit · resets 3pm (UTC)`,
	).Replace(string(rec.Stdout)))

	var s claude.Stream // agentkit.Run reads it so, and returns a Failure
	for line := range bytes.Lines(rec.Stdout) {
		s.Line(line)
	}
	fmt.Println(s.APIError.Kind, s.APIError.Status)
	fmt.Println(s.APIError.Message)
	// Output:
	// rate_limit 429
	// You've hit your session limit · resets 3pm (UTC)
}
