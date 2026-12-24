package agentkit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/claude/claudetest"
	"github.com/vmkteam/agentkit/opencode/opencodetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSpecCheck(t *testing.T) {
	ok := Spec{Harness: Claude, Prompt: "hi"}
	tests := []struct {
		name string
		edit func(*Spec)
		want string // a part of the error; empty is no error
	}{
		{"a prompt is enough", func(*Spec) {}, ""},
		{"every access", func(s *Spec) { s.Access = ReadOnly }, ""},
		{"no prompt", func(s *Spec) { s.Prompt = " \n" }, "no prompt"},
		{"an unknown access", func(s *Spec) { s.Access = "admin" }, `unknown access "admin"`},
		{"an MCP server without a URL", func(s *Spec) { s.MCP = []MCPServer{{Name: "x"}} }, `MCP server "x"`},
		{"two MCP servers by one name", func(s *Spec) {
			s.MCP = []MCPServer{{Name: "x", URL: "http://a"}, {Name: "x", URL: "http://b"}}
		}, "the name is taken"},
		{"env not KEY=VALUE", func(s *Spec) { s.Env = []string{"TOKEN"} }, "env 0: not KEY=VALUE"},
		{"a secret passed without its name stays out of the error", func(s *Spec) { s.Env = []string{"A=1", "sk-secret"} }, "env 1: not KEY=VALUE"},

		{"a session that would be a flag", func(s *Spec) { s.Session = "--dangerously-bypass-approvals-and-sandbox" }, "not an id"},
		{"a model that would be a flag", func(s *Spec) { s.Model = "--auto" }, "not a name"},
		{"a session by name", func(s *Spec) { s.Session = "review-42" }, ""},
		{"the latest session", func(s *Spec) { s.Continue = true }, ""},
		{"continue and a session", func(s *Spec) { s.Continue, s.Session = true, "review-42" }, "one or the other"},
		{"env with an empty key", func(s *Spec) { s.Env = []string{"=x"} }, "env 0"},
		{"instructions at the limit", func(s *Spec) { s.Instructions = strings.Repeat("a", instructionsMax) }, ""},
		{"instructions over the limit of an argument", func(s *Spec) {
			s.Harness, s.Instructions = Codex, strings.Repeat("a", instructionsMax+1)
		}, "they go in an argument"},
		{"instructions of any length in opencode's message", func(s *Spec) {
			s.Harness, s.Instructions = Opencode, strings.Repeat("a", instructionsMax+1)
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := ok
			tt.edit(&s)
			err := s.check()
			if tt.want == "" {
				require.NoError(t, err)

				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.NotContains(t, err.Error(), "sk-secret")
		})
	}

	t.Run("Run returns no Result for a wrong spec", func(t *testing.T) {
		r, err := Run(t.Context(), Spec{Harness: Claude})
		require.Error(t, err)
		assert.Nil(t, r)
	})

	t.Run("a deadline that has passed, a ctx done: nothing starts, nothing is spent", func(t *testing.T) {
		done, cancel := context.WithCancel(t.Context())
		cancel()
		for _, tt := range []struct {
			ctx     context.Context //nolint:containedctx // the case under test
			timeout time.Duration
			want    Reason
		}{{t.Context(), -time.Second, Timeout}, {done, time.Minute, Cancelled}, {done, 0, Cancelled}} {
			fake := claudetest.Install(t, "exec-ok")
			s := ok
			s.Timeout = tt.timeout
			r, err := Run(tt.ctx, s)
			assert.Equal(t, tt.want, ReasonOf(err), "%v", err)
			require.NotNil(t, r)
			assert.Equal(t, Cost{Source: Reported}, r.Cost)
			assert.Empty(t, fake.Calls())
		}
	})

	t.Run("an unknown harness", func(t *testing.T) {
		r, err := Run(t.Context(), Spec{Harness: "aider", Prompt: "hi"})
		require.ErrorContains(t, err, `unknown harness "aider"`)
		assert.Nil(t, r)
	})
}

func TestSpentAdd(t *testing.T) {
	s := Spent{Usage: Usage{Input: 10, Output: 5}, USD: 0.5, APIDuration: time.Second}
	got := s.Add(&Result{Usage: Usage{Input: 1, CachedInput: 2, Output: 3, Reasoning: 1}, Cost: Cost{USD: 0.25, Raw: 0.75},
		APIDuration: 2 * time.Second})
	assert.Equal(t, Spent{Usage: Usage{Input: 11, CachedInput: 2, Output: 8, Reasoning: 1}, USD: 0.75, APIDuration: 3 * time.Second}, got)
	assert.Equal(t, s, s.Add(nil))
}

// failingWriter fails every write.
type failingWriter struct{ n int }

func (w *failingWriter) Write([]byte) (int, error) {
	w.n++

	return 0, errors.New("disk full")
}

func TestRunStdout(t *testing.T) {
	t.Run("a copy of the run's stdout", func(t *testing.T) {
		rec, err := claudetest.Load("exec-ok")
		require.NoError(t, err)
		claudetest.Install(t, "exec-ok")
		var out bytes.Buffer
		s := claudeSpec("Reply with OK.")
		s.Stdout = &out
		_, err = Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, string(rec.Stdout), out.String())
	})

	t.Run("the run's own: not the export of opencode", func(t *testing.T) {
		rec, err := opencodetest.Load("run-default")
		require.NoError(t, err)
		fake := opencodetest.Install(t, "run-default")
		var out bytes.Buffer
		s := opencodeSpec("Reply with OK.")
		s.Model, s.Stdout = "", &out
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		require.Len(t, fake.Calls(), 2, "the run and the export")
		assert.NotEmpty(t, r.Model)
		assert.Equal(t, string(rec.Stdout), out.String())
	})

	t.Run("a failed write ends the copy, not the run", func(t *testing.T) {
		claudetest.Install(t, "exec-ok")
		w := &failingWriter{}
		s := claudeSpec("Reply with OK.")
		s.Stdout = w
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, "OK", r.Text)
		assert.Equal(t, 1, w.n, "no write after the first failure")
	})
}

func TestLookup(t *testing.T) {
	stuck := Cmd{Bin: "/bin/sleep", Args: []string{"30"}}

	t.Run("past its own deadline: said in words, not the caller's timeout", func(t *testing.T) {
		start := time.Now()
		err := lookup(t.Context(), Host{}, stuck, io.Discard, 50*time.Millisecond)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "/bin/sleep: no answer in 50ms")
		require.NotErrorIs(t, err, context.DeadlineExceeded)
		assert.NotEqual(t, Timeout, ReasonOf(err))
		assert.Less(t, time.Since(start), 10*time.Second, "the stuck command is ended")
	})

	t.Run("the caller's end stays the caller's", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		err := lookup(ctx, Host{}, stuck, io.Discard, time.Minute)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("an answer in time", func(t *testing.T) {
		var out bytes.Buffer
		require.NoError(t, lookup(t.Context(), Host{}, Cmd{Bin: "/bin/echo", Args: []string{"ok"}}, &out, time.Minute))
		assert.Equal(t, "ok\n", out.String())
	})
}
