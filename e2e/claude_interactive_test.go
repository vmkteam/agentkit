//go:build live && unix

package e2e

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/internal/livetest"
	"github.com/vmkteam/agentkit/tmux/tmuxtest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLiveClaudeInteractive runs turns of Claude Code in its TUI in tmux
// through agentkit.Run, on a server with the config of a person, in the
// directory of the live TUI, and records the transcript of each kind of turn
// (make test-live H=claude-interactive): a turn, a tool, a cancel, a model
// that does not exist. A long prompt, after text left in the input line, a
// closed window and one with other flags are checked and not recorded.
func TestLiveClaudeInteractive(t *testing.T) {
	version, config := liveClaude(t)
	livetest.Need(t, "tmux")
	withoutSessionEnv(t)
	trec := claudeRecorder(version, livetest.ClaudeTranscriptLine)
	dir := tuiDir(t)
	tm := tmuxtest.New(t)
	in := &claude.Interactive{Tmux: tm, Prefix: "agentkit-live-", TrustDir: true}
	spec := func(session, prompt string, out *bytes.Buffer) agentkit.Spec {
		s := agentkit.Spec{Harness: agentkit.Claude, Dir: dir, Prompt: prompt, Model: livetest.Model("claude"), Session: session,
			Isolated: true, Timeout: 3 * time.Minute, Claude: claude.Options{Interactive: in}}
		if out != nil {
			s.Stdout = out
		}

		return s
	}
	run := func(t *testing.T, s agentkit.Spec) (*agentkit.Result, error) {
		t.Helper()
		start := time.Now()
		r, err := agentkit.Run(t.Context(), s)
		require.NotNil(t, r, "%v", err)
		t.Logf("%v: result %+v; err: %v (reason %q)", time.Since(start).Round(time.Millisecond), *r, err, agentkit.ReasonOf(err))

		return r, err
	}
	pid := func(t *testing.T, session string) int {
		t.Helper()
		ps, err := tm.Panes(t.Context(), in.Prefix+session)
		require.NoError(t, err)
		require.Len(t, ps, 1)
		require.False(t, ps[0].Dead)

		return ps[0].PID
	}

	var session string
	var firstPID int
	t.Run("a turn", func(t *testing.T) {
		var out bytes.Buffer
		r, err := run(t, spec("", "Reply with the single word PONG.", &out))
		require.NoError(t, err)
		session = r.Session
		assert.Regexp(t, `^[0-9a-f-]{36}$`, r.Session)
		assert.Contains(t, r.Text, "PONG")
		assert.Equal(t, "end_turn", r.Stop)
		assert.Equal(t, livetest.Model("claude"), r.Model)
		assert.Equal(t, agentkit.Estimated, r.Cost.Source)
		assert.Positive(t, r.Cost.USD)
		assert.Positive(t, r.Usage.Output)
		assert.Positive(t, r.Turns)

		transcript, err := claude.TranscriptPath(config, dir, r.Session)
		require.NoError(t, err)
		assert.FileExists(t, transcript, "--session-id=<id> names the transcript")
		firstPID = pid(t, r.Session)
		trec.SaveFile(t, filepath.Join("transcript", "interactive-ok.jsonl"), out.Bytes())
	})

	t.Run("a tool in the same window", func(t *testing.T) {
		require.NotEmpty(t, session)
		var out bytes.Buffer
		var events []agentkit.Event
		s := spec(session, "Run the shell command `echo agentkit-tool`. Then reply with the single word DONE.", &out)
		s.OnEvent = func(e agentkit.Event) { events = append(events, e) }
		r, err := run(t, s)
		require.NoError(t, err)
		assert.Equal(t, session, r.Session)
		assert.Contains(t, r.Text, "DONE")
		assert.Equal(t, firstPID, pid(t, session), "the same Claude Code")
		assert.True(t, slices.ContainsFunc(events, func(e agentkit.Event) bool {
			return e.Kind == agentkit.Tool && e.Tool == "Bash" && strings.Contains(e.Detail, "echo agentkit-tool")
		}), "the tool call")
		assert.True(t, slices.ContainsFunc(events, func(e agentkit.Event) bool {
			return e.Kind == agentkit.ToolResult && strings.Contains(e.Output, "agentkit-tool")
		}), "its result")
		trec.SaveFile(t, filepath.Join("transcript", "interactive-tool.jsonl"), out.Bytes())
	})

	t.Run("a cancel interrupts", func(t *testing.T) {
		require.NotEmpty(t, session)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var out bytes.Buffer
		// Not `sleep 30`: Claude Code blocks a standalone sleep at once, and the
		// model may answer before the interrupt.
		s := spec(session, "Run the shell command `perl -e 'sleep 30'` in the foreground. Then reply with the single word LATE.", &out)
		s.OnEvent = func(e agentkit.Event) {
			if e.Kind == agentkit.Tool {
				cancel()
			}
		}
		r, err := agentkit.Run(ctx, s)
		require.ErrorIs(t, err, context.Canceled)
		require.NotNil(t, r)
		assert.Equal(t, "interrupted", r.Stop)
		assert.NotContains(t, r.Text, "LATE")
		assert.Equal(t, firstPID, pid(t, session), "the window stays")
		trec.SaveFile(t, filepath.Join("transcript", "interactive-cancel.jsonl"), out.Bytes())
	})

	t.Run("a long prompt after text left in the input line", func(t *testing.T) {
		require.NotEmpty(t, session)
		ps, err := tm.Panes(t.Context(), in.Prefix+session)
		require.NoError(t, err)
		require.NoError(t, tm.Paste(t.Context(), ps[0].ID, "left over"))
		lines := make([]string, 0, 16)
		for i := range 15 {
			lines = append(lines, "Line "+strconv.Itoa(i+1)+" of a long prompt.")
		}
		lines = append(lines, "Reply with the single word LONG.")
		var out bytes.Buffer
		r, err := run(t, spec(session, strings.Join(lines, "\n"), &out))
		require.NoError(t, err, "the prompt is told in its wrapping")
		assert.Contains(t, r.Text, "LONG")
		prompt, _, _ := strings.Cut(out.String(), "\n")
		assert.Contains(t, prompt, "<pasted_content", "a long paste reaches the model wrapped")
		assert.NotContains(t, prompt, "left over", "cleared before the paste")
	})

	t.Run("a closed window goes on with --resume", func(t *testing.T) {
		require.NotEmpty(t, session)
		require.NoError(t, in.Kill(t.Context(), session))
		r, err := run(t, spec(session, "Reply with the single word AGAIN.", nil))
		require.NoError(t, err)
		assert.Equal(t, session, r.Session)
		assert.Contains(t, r.Text, "AGAIN")
		assert.NotEqual(t, firstPID, pid(t, session))
		transcript, err := claude.TranscriptPath(config, dir, session)
		require.NoError(t, err)
		data, err := os.ReadFile(transcript)
		require.NoError(t, err)
		for _, p := range []string{"PONG", "agentkit-tool", "AGAIN"} {
			assert.Contains(t, string(data), p, "one transcript")
		}
	})

	t.Run("other flags start the window again with --resume", func(t *testing.T) {
		require.NotEmpty(t, session)
		before := pid(t, session)
		s := spec(session, "Reply with the single word FLAGS.", nil)
		s.Instructions = "Keep every answer to one word."
		r, err := run(t, s)
		require.NoError(t, err)
		assert.Equal(t, session, r.Session)
		assert.Contains(t, r.Text, "FLAGS")
		assert.NotEqual(t, before, pid(t, session), "a new Claude Code")
		transcript, err := claude.TranscriptPath(config, dir, session)
		require.NoError(t, err)
		data, err := os.ReadFile(transcript)
		require.NoError(t, err)
		for _, p := range []string{"PONG", "AGAIN", "FLAGS"} {
			assert.Contains(t, string(data), p, "one transcript")
		}
	})

	t.Run("a model that does not exist", func(t *testing.T) {
		var out bytes.Buffer
		s := spec("", "Reply with the single word PONG.", &out)
		s.Model = "claude-bogus-9"
		r, err := run(t, s)
		var f *agentkit.Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, agentkit.BadRequest, f.Reason)
		assert.Equal(t, 404, f.Status)
		assert.Equal(t, "model_not_found", r.Stop)
		assert.Zero(t, r.Usage)
		require.NoError(t, in.Kill(t.Context(), r.Session))
		trec.SaveFile(t, filepath.Join("transcript", "interactive-bad-model.jsonl"), out.Bytes())
	})

	t.Run("a directory not trusted", func(t *testing.T) {
		untrusted := resolved(t, t.TempDir())
		global, err := claude.GlobalConfigPath(nil)
		require.NoError(t, err)
		ask := *in
		ask.TrustDir, ask.Prefix = false, "agentkit-live-ask-"
		s := spec("", "Reply with the single word PONG.", nil)
		s.Dir = untrusted
		s.Claude.Interactive = &ask
		_, err = agentkit.Run(t.Context(), s)
		require.ErrorIs(t, err, claude.ErrNotTrusted)
		killed, err := ask.KillAll(t.Context())
		require.NoError(t, err)
		assert.Len(t, killed, 1, "the window with the question was there")
		data, err := os.ReadFile(global)
		require.NoError(t, err)
		assert.NotContains(t, string(data), untrusted, "an unanswered question leaves no trace")
	})
}
