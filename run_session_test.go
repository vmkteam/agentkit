package agentkit

import (
	"errors"
	"slices"
	"testing"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/opencode"
	"github.com/vmkteam/agentkit/opencode/opencodetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRunNoSession checks that a session the harness does not have is
// ErrNoSession, and that no other failure is.
func TestRunNoSession(t *testing.T) {
	const thread = "3f1c2a9e-0000-4000-8000-000000000001"
	// What Claude Code 2.1.346 and Codex 0.175.0 answer for an id they do not
	// have.
	claudeGone := fakebin.Reply{
		Stdout: []byte(`{"type":"result","subtype":"error_during_execution","is_error":true,"num_turns":0,"session_id":"` + thread + `",` +
			`"total_cost_usd":0,"errors":["No conversation found with session ID: ` + thread + `"],"startup_failure_reason":"resume_target_not_found"}` + "\n"),
		Stderr: []byte("No conversation found with session ID: " + thread + "\n"),
		Exit:   1,
	}
	codexGone := fakebin.Reply{
		Stderr: []byte("Error: thread/resume: thread/resume failed: no rollout found for thread id " + thread + " (code -32600)\n"),
		Exit:   1,
	}
	tests := []struct {
		name  string
		bin   string
		reply fakebin.Reply
		spec  Spec
		gone  bool
	}{
		{"claude: a session it does not have", claude.Bin, claudeGone, claudeSpec("hi"), true},
		{"claude: another failure", claude.Bin, fakebin.Reply{Stderr: []byte("Invalid API key\n"), Exit: 1}, claudeSpec("hi"), false},
		{"codex: a thread it does not have", codex.Bin, codexGone, codexSpec("hi"), true},
		{"codex: another failure", codex.Bin, fakebin.Reply{Stderr: []byte("Error: unexpected status 401 Unauthorized\n"), Exit: 1}, codexSpec("hi"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakebin.Install(t, tt.bin, tt.reply)
			s := tt.spec
			s.Session = thread
			r, err := Run(t.Context(), s)
			require.Error(t, err)
			require.NotNil(t, r, "a run that did not start has a Result too")
			assert.Equal(t, tt.gone, errors.Is(err, ErrNoSession), "%v", err)
			if tt.gone {
				assert.Empty(t, r.Session, "no session to continue")
			}
			var f *Failure
			assert.ErrorAs(t, err, &f, "the harness's failure stays in the chain")
		})
	}

	t.Run("opencode: checked before the start, the run does not happen", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-ok").
			On("export", fakebin.Reply{Stderr: []byte("Session not found: ses_00000000000000000000000000\n"), Exit: 1})
		s := opencodeSpec("hi")
		s.Session = "ses_00000000000000000000000000"
		r, err := Run(t.Context(), s)
		require.ErrorIs(t, err, ErrNoSession)
		assert.Equal(t, &Result{Harness: Opencode, Cost: Cost{Source: Reported}}, r, "nothing spent")
		calls := fake.Calls()
		require.Len(t, calls, 1, "the export only")
		assert.Equal(t, opencode.ExportArgs("ses_00000000000000000000000000"), calls[0].Args)
	})

	t.Run("opencode: a check that fails otherwise keeps the run from starting", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-ok").
			On("export", fakebin.Reply{Stderr: []byte("database is locked\n"), Exit: 1})
		s := opencodeSpec("hi")
		s.Session = "ses_1"
		r, err := Run(t.Context(), s)
		require.Error(t, err)
		require.NotNil(t, r)
		require.NotErrorIs(t, err, ErrNoSession)
		var ee *ExitError
		require.ErrorAs(t, err, &ee)
		assert.Contains(t, ee.Stderr, "database is locked")
		assert.Len(t, fake.Calls(), 1)
	})

	t.Run("opencode: the session is there, the run goes on", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-ok").
			On("export", fakebin.Reply{Stdout: []byte(`{"info":{},"messages":[]}`)})
		s := opencodeSpec("hi")
		s.Session = "ses_1"
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, "OK", r.Text)
		calls := fake.Calls()
		require.Len(t, calls, 2, "the export, then the run")
		assert.Equal(t, "run", calls[1].Args[0])
	})
}

// TestReadOnlyOpencodeSession: the rules of a session win over those of the run.
func TestReadOnlyOpencodeSession(t *testing.T) {
	const allow = `{"info":{"id":"ses_1","permissions":[{"action":"shell","resource":"*","effect":"allow"}]},"messages":[]}`
	tests := []struct {
		name   string
		spec   Spec
		export string
		runs   bool
		want   error
	}{
		{"of an earlier run", Spec{Session: "ses_1", Access: ReadOnly}, `{"info":{"id":"ses_1"},"messages":[]}`, true, nil},
		{"with rules of its own", Spec{Session: "ses_1", Access: ReadOnly}, allow, false, opencode.ErrSessionRules},
		{"with rules of its own, to write", Spec{Session: "ses_1"}, allow, true, nil},
		{"the latest, whichever it is", Spec{Continue: true, Access: ReadOnly}, "", false, opencode.ErrSessionRules},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := opencodetest.Install(t, "run-ok").On("export", fakebin.Reply{Stdout: []byte(tt.export)})
			tt.spec.Harness, tt.spec.Prompt = Opencode, "review"
			_, err := Run(t.Context(), tt.spec)
			require.ErrorIs(t, err, tt.want)
			assert.Equal(t, tt.runs, slices.ContainsFunc(fake.Calls(), func(c opencodetest.Call) bool { return c.Args[0] == "run" }))
		})
	}

	t.Run("an export that cannot be read", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-ok").On("export", fakebin.Reply{Stdout: []byte(`{"info":{"permissions":"allow"}}`)})
		_, err := Run(t.Context(), Spec{Harness: Opencode, Prompt: "review", Session: "ses_1", Access: ReadOnly})
		require.ErrorContains(t, err, "the rules of the export")
		assert.Len(t, fake.Calls(), 1, "the export only")
	})
}
