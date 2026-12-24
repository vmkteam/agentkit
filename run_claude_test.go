package agentkit

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/claude/claudetest"
	"github.com/vmkteam/agentkit/fakebin"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// record is a record of the tested release.
func record(t *testing.T, scenario string) claudetest.Record {
	t.Helper()
	r, err := claudetest.Load(scenario)
	require.NoError(t, err)

	return r
}

// rewrite changes each JSON line of a record that has the type.
func rewrite(t *testing.T, stdout []byte, typ string, edit func(map[string]any)) []byte {
	t.Helper()
	var out bytes.Buffer
	for line := range bytes.Lines(stdout) {
		var m map[string]any
		if json.Unmarshal(line, &m) == nil && m["type"] == typ {
			edit(m)
			b, err := json.Marshal(m)
			require.NoError(t, err)
			line = append(b, '\n') //nolint:gocritic // a new line in place of the old one
		}
		out.Write(line)
	}

	return out.Bytes()
}

// told is a result of a record as its JSON has it: what a run is checked
// against without the code under test.
type told struct {
	Session string               `json:"session_id"`
	Turns   int                  `json:"num_turns"`
	USD     float64              `json:"total_cost_usd"`
	APIMS   int                  `json:"duration_api_ms"`
	Whole   map[string]toldModel `json:"modelUsage"`
	Process map[string]toldModel `json:"model_usage_since_last_result"`
}

type toldModel struct {
	Input      int     `json:"inputTokens"`
	Output     int     `json:"outputTokens"`
	CacheRead  int     `json:"cacheReadInputTokens"`
	CacheWrite int     `json:"cacheCreationInputTokens"`
	Write5m    int     `json:"cacheCreationEphemeral5mInputTokens"`
	Write1h    int     `json:"cacheCreationEphemeral1hInputTokens"`
	Thinking   int     `json:"thinkingTokens"`
	USD        float64 `json:"costUSD"`
}

func (m toldModel) usage() Usage {
	return Usage{Input: m.Input, CachedInput: m.CacheRead, CacheWrite: m.CacheWrite, Output: m.Output, Reasoning: m.Thinking,
		CacheWrite5m: m.Write5m, CacheWrite1h: m.Write1h}
}

// toldBy are the results of a record.
func toldBy(t *testing.T, scenario string) []told {
	t.Helper()
	var out []told
	for line := range bytes.Lines(record(t, scenario).Stdout) {
		var typ struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &typ) == nil && typ.Type == "result" {
			var r told
			require.NoError(t, json.Unmarshal(line, &r))
			out = append(out, r)
		}
	}
	require.NotEmpty(t, out)

	return out
}

// runRecord runs claude that prints stdout and exits with exit.
func runRecord(t *testing.T, stdout []byte, exit int) (*Result, error) {
	t.Helper()
	fakebin.Install(t, "claude", fakebin.Reply{Stdout: stdout, Exit: exit})
	r, err := Run(t.Context(), claudeSpec("hi"))
	require.NotNil(t, r)

	return r, err
}

func claudeSpec(prompt string) Spec {
	return Spec{Harness: Claude, Prompt: prompt, Model: "claude-haiku-5-5"}
}

func TestRunClaude(t *testing.T) {
	t.Run("a turn", func(t *testing.T) {
		fake := claudetest.Install(t, "exec-ok")
		var events []Event
		s := claudeSpec("Reply with OK.")
		s.Dir = t.TempDir()
		s.OnEvent = func(e Event) { events = append(events, e) }

		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, Claude, r.Harness)
		assert.NotEmpty(t, r.Session)
		assert.Equal(t, "claude-haiku-5-5", r.Model)
		assert.Equal(t, "OK", r.Text)
		assert.Equal(t, 1, r.Turns)
		assert.Equal(t, "end_turn", r.Stop)
		want := toldBy(t, "exec-ok")[0]
		assert.Equal(t, want.Whole["claude-haiku-5-5"].usage(), r.Usage)
		assert.Positive(t, r.Usage.CacheWrite1h)
		assert.InDelta(t, want.USD, r.Cost.USD, 1e-12)
		assert.InDelta(t, r.Cost.USD, r.Cost.Raw, 1e-12)
		assert.Equal(t, Reported, r.Cost.Source)
		assert.Positive(t, r.Duration)
		require.Len(t, events, 3)
		assert.Equal(t, []Event{{Kind: Session, Session: r.Session}, {Kind: Text, Text: "OK"}}, []Event{events[0], events[2]})
		spend := events[1]
		assert.Equal(t, Spend, spend.Kind, "the answer came before its text")
		assert.Equal(t, Estimated, spend.Cost.Source)
		assert.Positive(t, spend.Cost.USD)
		assert.LessOrEqual(t, spend.Cost.USD, r.Cost.USD+1e-12, "an answer's usage as it started: a lower bound")
		assert.Equal(t, r.Usage.CachedInput, spend.Usage.CachedInput)
		assert.Equal(t, []string{"OK"}, r.Texts)

		call := fake.Last()
		assert.Equal(t, "Reply with OK.", call.Stdin)
		args, err := claude.Exec{Model: "claude-haiku-5-5"}.Args()
		require.NoError(t, err)
		assert.Equal(t, args, call.Args)
	})

	t.Run("the spec's env goes over the harness's", func(t *testing.T) {
		fake := claudetest.Install(t, "exec-ok")
		s := claudeSpec("hi")
		s.Isolated = true
		s.Env = []string{"CLAUDE_CODE_DISABLE_AUTO_MEMORY=0", "ANTHROPIC_API_KEY=sk-test"}
		_, err := Run(t.Context(), s)
		require.NoError(t, err)

		v, _ := fake.Last().Getenv("CLAUDE_CODE_DISABLE_AUTO_MEMORY")
		assert.Equal(t, "0", v)
		v, _ = fake.Last().Getenv("ANTHROPIC_API_KEY")
		assert.Equal(t, "sk-test", v)
		assert.NotContains(t, strings.Join(fake.Last().Args, " "), "sk-test")
	})

	t.Run("telemetry and the signature are off over the machine's and the spec's env", func(t *testing.T) {
		fake := claudetest.Install(t, "exec-ok")
		s := claudeSpec("hi")
		// After Install: the fake binary is on PATH.
		s.Exec = Host{Env: append(os.Environ(), "DISABLE_TELEMETRY=0", "DISABLE_AUTOUPDATER=0")}
		s.Env = []string{"DISABLE_TELEMETRY=0"}
		_, err := Run(t.Context(), s)
		require.NoError(t, err)

		call := fake.Last()
		for _, kv := range (claude.Exec{}).TelemetryEnv() {
			k, want, _ := strings.Cut(kv, "=")
			v, _ := call.Getenv(k)
			assert.Equal(t, want, v, k)
		}
		assert.Contains(t, strings.Join(call.Args, " "), `"includeCoAuthoredBy":false`)

		s.Telemetry, s.Attribution = true, true
		_, err = Run(t.Context(), s)
		require.NoError(t, err)

		call = fake.Last()
		v, _ := call.Getenv("DISABLE_TELEMETRY")
		assert.Equal(t, "0", v, "the spec's, as asked")
		v, _ = call.Getenv("DISABLE_AUTOUPDATER")
		assert.Equal(t, "0", v, "the machine's")
		assert.NotContains(t, strings.Join(call.Args, " "), "--settings")
	})

	t.Run("a continued session: the cost of the process", func(t *testing.T) {
		claudetest.Install(t, "exec-resume")
		want := toldBy(t, "exec-resume")[0]
		process := want.Process["claude-haiku-5-5"]
		require.Less(t, process.USD, want.USD, "the session had spent before")
		s := claudeSpec("What number?")
		s.Session, s.Spent = want.Session, Spent{USD: want.USD - process.USD}
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, "7", r.Text)
		assert.InDelta(t, process.USD, r.Cost.USD, 1e-12, "this process's")
		assert.InDelta(t, want.USD, r.Cost.Raw, 1e-12, "the session's")
		assert.Equal(t, Reported, r.Cost.Source)
		assert.Equal(t, process.usage(), r.Usage)
	})

	t.Run("a continued session without the count of the process: Spent is taken off", func(t *testing.T) {
		stdout := rewrite(t, record(t, "exec-resume").Stdout, "result", func(m map[string]any) {
			delete(m, "model_usage_since_last_result")
		})
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: stdout})
		s := claudeSpec("What number?")
		want := toldBy(t, "exec-resume")[0]
		whole, process := want.Whole["claude-haiku-5-5"], want.Process["claude-haiku-5-5"]
		s.Session = want.Session
		s.Spent = Spent{Usage: whole.usage().Sub(process.usage()), USD: want.USD - process.USD, APIDuration: time.Second}
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.InDelta(t, process.USD, r.Cost.USD, 1e-12)
		assert.Equal(t, Reported, r.Cost.Source)
		assert.InDelta(t, want.USD, r.Cost.Raw, 1e-12)
		assert.Equal(t, process.usage(), r.Usage, "the session's less Spent")
		assert.Equal(t, map[string]ModelUse{"claude-haiku-5-5": {Usage: process.usage(), Cost: r.Cost}}, r.Models,
			"the totals by model are the session's: one entry, the run's")
		assert.Equal(t, time.Duration(want.APIMS)*time.Millisecond-time.Second, r.APIDuration, "the session's API time less Spent")
	})

	t.Run("by model, the cache by its term, the API time", func(t *testing.T) {
		claudetest.Install(t, "exec-subagent")
		r, err := Run(t.Context(), claudeSpec("Ask a subagent."))
		require.NoError(t, err)
		require.NotEmpty(t, r.Models)
		var sum Usage
		var usd float64
		for _, m := range r.Models {
			sum, usd = sum.Add(m.Usage), usd+m.Cost.USD
			assert.Equal(t, Reported, m.Cost.Source)
		}
		assert.Equal(t, r.Usage, sum, "the models add up to the run")
		assert.InDelta(t, r.Cost.USD, usd, 1e-12)
		assert.Equal(t, r.Usage.CacheWrite, r.Usage.CacheWrite5m+r.Usage.CacheWrite1h, "the terms add up to the writes")
		results := toldBy(t, "exec-subagent")
		assert.Equal(t, time.Duration(results[len(results)-1].APIMS)*time.Millisecond, r.APIDuration, "a new session: the last result's count")
	})

	t.Run("web requests: searches by model, fetches on the model of the session", func(t *testing.T) {
		stdout := rewrite(t, record(t, "exec-ok").Stdout, "result", func(m map[string]any) {
			m["usage"].(map[string]any)["server_tool_use"] = map[string]any{"web_search_requests": 9, "web_fetch_requests": 2}
			since := m["model_usage_since_last_result"].(map[string]any)
			since["claude-haiku-5-5"].(map[string]any)["webSearchRequests"] = 3
			since["claude-sonnet-5-5"] = map[string]any{"inputTokens": 10, "webSearchRequests": 1, "costUSD": 0.5}
		})
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: stdout})
		r, err := Run(t.Context(), claudeSpec("Reply with OK."))
		require.NoError(t, err)
		assert.Equal(t, 4, r.Usage.WebSearches, "from the count by model, subagents included")
		assert.Equal(t, 2, r.Usage.WebFetches, "from the main loop's usage, once")
		assert.Equal(t, 2, r.Models["claude-haiku-5-5"].Usage.WebFetches)
		assert.Equal(t, 1, r.Models["claude-sonnet-5-5"].Usage.WebSearches)
		assert.InDelta(t, 0.5, r.Models["claude-sonnet-5-5"].Cost.USD, 1e-12)
	})

	t.Run("a continued session without the count of the process: the run's own web fetches", func(t *testing.T) {
		stdout := rewrite(t, record(t, "exec-resume").Stdout, "result", func(m map[string]any) {
			delete(m, "model_usage_since_last_result")
			m["usage"].(map[string]any)["server_tool_use"] = map[string]any{"web_fetch_requests": 2}
		})
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: stdout})
		s := claudeSpec("What number?")
		s.Session = "959b9bf6-50ef-46d1-bd25-6a0fd8a4ce3c"
		s.Spent = Spent{Usage: Usage{Input: 2, CachedInput: 13678, CacheWrite: 3858, Output: 4, WebFetches: 3}}
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, 2, r.Usage.WebFetches, "not less the fetches of the runs before")
	})

	t.Run("a continued session: the API time less Spent", func(t *testing.T) {
		claudetest.Install(t, "exec-resume")
		s := claudeSpec("What number?")
		s.Session = "959b9bf6-50ef-46d1-bd25-6a0fd8a4ce3c"
		s.Spent = Spent{APIDuration: 1000 * time.Millisecond}
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		whole := time.Duration(toldBy(t, "exec-resume")[0].APIMS) * time.Millisecond
		require.Greater(t, whole, time.Second)
		assert.Equal(t, whole-time.Second, r.APIDuration)
		assert.Len(t, r.Models, 1, "the count of the process is by model whatever the session spent")
		assert.InDelta(t, r.Cost.USD, r.Models["claude-haiku-5-5"].Cost.USD, 1e-12)

		s.Spent.APIDuration = time.Hour
		r, err = Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, whole, r.APIDuration, "a count under Spent started over")
	})

	t.Run("a subagent in the background: two results, one run", func(t *testing.T) {
		claudetest.Install(t, "exec-subagent")
		r, err := Run(t.Context(), claudeSpec("Ask a subagent."))
		require.NoError(t, err)
		assert.Equal(t, "PONG", r.Text)
		results := toldBy(t, "exec-subagent")
		require.Len(t, results, 2)
		last := results[1]
		assert.Equal(t, results[0].Turns+last.Turns, r.Turns)
		assert.InDelta(t, last.USD, r.Cost.USD, 1e-12)
		assert.InDelta(t, r.Cost.Raw, r.Cost.USD, 1e-12)
		assert.Equal(t, last.Whole["claude-haiku-5-5"].usage(), r.Usage, "the subagent is counted")
	})

	t.Run("the failures of the records", func(t *testing.T) {
		tests := []struct {
			scenario string
			reason   Reason
			kind     string
			status   int
		}{
			{"exec-bad-model", BadRequest, "not_found_error", 404},
			{"exec-auth", Auth, "authentication_error", 401},
		}
		for _, tt := range tests {
			t.Run(tt.scenario, func(t *testing.T) {
				claudetest.Install(t, ""+tt.scenario)
				r, err := Run(t.Context(), claudeSpec("hi"))
				require.NotNil(t, r)
				assert.NotEmpty(t, r.Session)
				assert.Empty(t, r.Text)
				assert.Equal(t, "api_error", r.Stop)

				var f *Failure
				require.ErrorAs(t, err, &f)
				assert.Equal(t, tt.reason, f.Reason)
				assert.Equal(t, Claude, f.Harness)
				assert.Equal(t, tt.kind, f.Kind)
				assert.Equal(t, tt.status, f.Status)
				assert.NotEmpty(t, f.Message)
				var ee *ExitError
				require.ErrorAs(t, err, &ee, "the exit stays in the chain")
				assert.Equal(t, 1, ee.Code)
				assert.Equal(t, tt.reason, ReasonOf(err))
				assert.Nil(t, r.Models, "the synthetic message spent nothing")
			})
		}
	})

	t.Run("an error result with exit 0 is a failure", func(t *testing.T) {
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: record(t, "exec-bad-model").Stdout})
		r, err := Run(t.Context(), claudeSpec("hi"))
		require.NotNil(t, r)
		var f *Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, BadRequest, f.Reason)
		var ee *ExitError
		assert.NotErrorAs(t, err, &ee)
	})

	t.Run("a cancel mid-turn", func(t *testing.T) {
		claudetest.Hang(t, "exec-cancel")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := claudeSpec("Run sleep 60.")
		s.OnEvent = func(e Event) {
			if e.Kind == Tool {
				cancel()
			}
		}
		start := time.Now()
		r, err := Run(ctx, s)
		assert.Less(t, time.Since(start), 5*time.Second)

		require.NotNil(t, r)
		assert.Equal(t, Cancelled, ReasonOf(err), "%v", err)
		require.ErrorIs(t, err, context.Canceled)
		assert.NotEmpty(t, r.Session)
		assert.Zero(t, r.Turns)
		assert.Equal(t, Estimated, r.Cost.Source, "no result: the tokens priced here")
		assert.Positive(t, r.Cost.USD)
		assert.Positive(t, r.Usage.Output)
	})

	t.Run("a timeout", func(t *testing.T) {
		claudetest.Hang(t, "exec-cancel")
		s := claudeSpec("Run sleep 60.")
		s.Timeout = 300 * time.Millisecond
		r, err := Run(t.Context(), s)
		require.NotNil(t, r)
		assert.Equal(t, Timeout, ReasonOf(err), "%v", err)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("a line over a megabyte does not lose the result after it", func(t *testing.T) {
		long := strings.Repeat("x", 2<<20)
		rec := record(t, "exec-ok")
		// Before the last line, the result.
		i := bytes.LastIndexByte(bytes.TrimSuffix(rec.Stdout, []byte("\n")), '\n') + 1
		require.Positive(t, i)
		line := `{"type":"assistant","message":{"id":"msg_long","model":"claude-haiku-5-5","content":[{"type":"text","text":"` + long + `"}]}}` + "\n"
		stdout := append(append(bytes.Clone(rec.Stdout[:i]), line...), rec.Stdout[i:]...)
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: stdout})

		var longest int
		s := claudeSpec("hi")
		s.OnEvent = func(e Event) { longest = max(longest, len(e.Text)) }
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, len(long), longest)
		assert.Equal(t, "OK", r.Text)
		assert.Equal(t, Reported, r.Cost.Source)
	})

	t.Run("output cut off with exit 0", func(t *testing.T) {
		rec := record(t, "exec-tool")
		end := bytes.LastIndex(rec.Stdout, []byte(`{"`))
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: rec.Stdout[:end+40]})
		r, err := Run(t.Context(), claudeSpec("hi"))

		require.NotNil(t, r)
		assert.Equal(t, "marker-4217", r.Text)
		assert.Equal(t, Estimated, r.Cost.Source)
		var f *Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, Other, f.Reason)
		assert.Contains(t, f.Message, "without a result")
	})

	t.Run("a failure in stderr only", func(t *testing.T) {
		fakebin.Install(t, "claude", fakebin.Reply{Stderr: []byte("Not logged in · Please run /login\n"), Exit: 1})
		r, err := Run(t.Context(), claudeSpec("hi"))
		require.NotNil(t, r)
		assert.Equal(t, Cost{Source: Estimated}, r.Cost, "nothing was spent")
		var f *Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, Auth, f.Reason)
		assert.Equal(t, "Not logged in · Please run /login", f.Message)
	})

	t.Run("a finished turn wins over the exit code", func(t *testing.T) {
		rec := record(t, "exec-ok")
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: rec.Stdout, Stderr: []byte("crashed on the way out\n"), Exit: 1})
		r, err := Run(t.Context(), claudeSpec("hi"))
		require.NoError(t, err)
		assert.Equal(t, "OK", r.Text)
	})

	t.Run("an API Error status in stderr is read", func(t *testing.T) {
		fakebin.Install(t, "claude", fakebin.Reply{Stderr: []byte("API Error: 529 {\"type\":\"error\"}\n"), Exit: 1})
		_, err := Run(t.Context(), claudeSpec("hi"))
		var f *Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, 529, f.Status)
		assert.Equal(t, Overloaded, f.Reason)
	})

	t.Run("a zero cost for tokens spent is priced here", func(t *testing.T) {
		stdout := rewrite(t, record(t, "exec-ok").Stdout, "result", func(m map[string]any) {
			m["total_cost_usd"] = 0
			for _, u := range m["model_usage_since_last_result"].(map[string]any) {
				u.(map[string]any)["costUSD"] = 0
			}
		})
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: stdout})
		r, err := Run(t.Context(), claudeSpec("hi"))
		require.NoError(t, err)
		assert.Equal(t, Estimated, r.Cost.Source)
		assert.Positive(t, r.Cost.USD)
	})

	t.Run("no claude", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		r, err := Run(t.Context(), claudeSpec("hi"))
		require.Error(t, err)
		require.NotNil(t, r)
		assert.Equal(t, Other, ReasonOf(err))
	})
}

func TestRunClaudeFailures(t *testing.T) {
	// failed rewrites the result of a record into a failure and runs it.
	failed := func(t *testing.T, scenario string, edit func(m map[string]any)) (*Result, *Failure) {
		t.Helper()
		stdout := rewrite(t, record(t, scenario).Stdout, "result", edit)
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: stdout, Exit: 1})
		r, err := Run(t.Context(), claudeSpec("hi"))
		require.NotNil(t, r)
		var f *Failure
		require.ErrorAs(t, err, &f)

		return r, f
	}

	t.Run("a prompt too long is a context overflow", func(t *testing.T) {
		_, f := failed(t, "exec-bad-model", func(m map[string]any) {
			m["terminal_reason"], m["api_error_type"], m["api_error_status"] = "prompt_too_long", nil, nil
			m["result"] = "Prompt is too long"
		})
		assert.Equal(t, ContextOverflow, f.Reason)
	})

	t.Run("an error subtype without is_error", func(t *testing.T) {
		r, f := failed(t, "exec-ok", func(m map[string]any) {
			m["is_error"], m["subtype"], m["terminal_reason"] = false, "error_max_turns", "max_turns"
			m["api_error_type"], m["api_error_status"] = nil, nil
			m["errors"] = []any{"Reached maximum number of turns (3)"}
		})
		assert.Equal(t, Other, f.Reason)
		assert.Equal(t, "max_turns", f.Kind)
		assert.Equal(t, "Reached maximum number of turns (3)", f.Message)
		assert.Equal(t, "max_turns", r.Stop)
	})

	t.Run("a turn cut short after a result is no success", func(t *testing.T) {
		rec := record(t, "exec-ok").Stdout
		whole, err := runRecord(t, rec, 0)
		require.NoError(t, err)

		// A background task wakes the agent: the lines of a turn again, with
		// an answer of its own and no result.
		var second bytes.Buffer
		for line := range bytes.Lines(rewrite(t, rec, "assistant", func(m map[string]any) {
			m["message"].(map[string]any)["id"] = "msg_second"
		})) {
			if !bytes.Contains(line, []byte(`"type":"result"`)) {
				second.Write(line)
			}
		}
		cut := append(slices.Clone(rec), second.Bytes()...)

		for _, exit := range []int{1, 137} {
			r, rerr := runRecord(t, cut, exit)
			require.Error(t, rerr, exit)
			var ee *ExitError
			require.ErrorAs(t, rerr, &ee, exit)
			assert.Empty(t, r.Stop, "the result was of the turn before")
			assert.Greater(t, r.Usage.Total(), whole.Usage.Total(), "the turn cut short spent too")
			assert.Greater(t, r.Cost.USD, whole.Cost.USD)
			assert.Equal(t, Estimated, r.Cost.Source, "a part of it no result counts")
			assert.InDelta(t, whole.Cost.USD, r.Cost.Raw, 1e-9)
			require.Len(t, r.Models, 1)
			assert.Equal(t, r.Usage, r.Models[r.Model].Usage)
		}

		r, err := runRecord(t, cut, 0)
		require.NoError(t, err, "a process that exited well ended what it had to")
		assert.Equal(t, whole.Stop, r.Stop)

		last := rewrite(t, cut, "assistant", func(m map[string]any) {
			if msg := m["message"].(map[string]any); msg["id"] == "msg_second" {
				msg["content"] = []any{map[string]any{"type": "text", "text": "FINAL"}}
			}
		})
		r, err = runRecord(t, last, 0)
		require.NoError(t, err)
		assert.Equal(t, "FINAL", r.Text, "the last text, not that of the result before it")
	})

	t.Run("a turn cut short in a continued session counts once", func(t *testing.T) {
		// Without the count of the process the totals are the session's: of
		// this run and of what was spent before it, a little more.
		var cost float64
		rec := rewrite(t, record(t, "exec-ok").Stdout, "result", func(m map[string]any) {
			delete(m, "model_usage_since_last_result")
			cost = m["total_cost_usd"].(float64)
			m["total_cost_usd"] = 2.1 * cost
		})
		run := func(stdout []byte, exit int, spent Spent) *Result {
			t.Helper()
			fakebin.Install(t, "claude", fakebin.Reply{Stdout: stdout, Exit: exit})
			s := claudeSpec("hi")
			s.Session, s.Spent = "11111111-1111-4111-8111-111111111111", spent
			r, _ := Run(t.Context(), s)
			require.NotNil(t, r)

			return r
		}
		var second bytes.Buffer
		for line := range bytes.Lines(rewrite(t, rec, "assistant", func(m map[string]any) {
			m["message"].(map[string]any)["id"] = "msg_second"
		})) {
			if !bytes.Contains(line, []byte(`"type":"result"`)) {
				second.Write(line)
			}
		}
		spent := Spent{USD: 1.1 * cost}
		whole := run(rec, 0, spent)
		require.InDelta(t, cost, whole.Cost.USD, 1e-9, "the session's less what was spent")
		// The turn cut short adds its own estimate, and does not sway the
		// choice between the session's figure and the run's.
		twice := append(slices.Clone(rec), second.Bytes()...)
		pending := run(twice, 137, Spent{}).Cost.USD - run(rec, 0, Spent{}).Cost.USD
		require.Positive(t, pending)
		assert.InDelta(t, cost+pending, run(twice, 137, spent).Cost.USD, 1e-9)
	})

	t.Run("a failed call of a turn that came to its result does not fail the next", func(t *testing.T) {
		auth := record(t, "exec-auth").Stdout
		first := rewrite(t, auth, "result", func(m map[string]any) {
			m["is_error"], m["subtype"], m["terminal_reason"] = false, "success", "completed"
			m["api_error_type"], m["api_error_status"] = nil, nil
		})
		init, _, _ := bytes.Cut(record(t, "exec-ok").Stdout, []byte("\n"))
		_, err := runRecord(t, slices.Concat(first, init, []byte("\n")), 137)
		assert.Equal(t, Other, ReasonOf(err), "killed, not refused: %v", err)
	})

	t.Run("a limit of the run is not the failed call of a subagent before it", func(t *testing.T) {
		stdout := rewrite(t, record(t, "exec-auth").Stdout, "result", func(m map[string]any) {
			m["is_error"], m["subtype"], m["terminal_reason"] = true, "error_max_turns", "max_turns"
			m["api_error_type"], m["api_error_status"], m["result"] = nil, nil, nil
			m["errors"] = []any{"Reached maximum number of turns (3)"}
		})
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: stdout, Exit: 1})
		_, err := Run(t.Context(), claudeSpec("hi"))
		var f *Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, Other, f.Reason)
		assert.Zero(t, f.Status)
		assert.Equal(t, "max_turns", f.Kind)
		assert.Equal(t, "Reached maximum number of turns (3)", f.Message)
	})

	t.Run("errors of an unknown form do not hide the text", func(t *testing.T) {
		_, f := failed(t, "exec-bad-model", func(m map[string]any) {
			m["errors"] = []any{map[string]any{"message": "an object"}, map[string]any{}}
		})
		assert.Contains(t, f.Message, "There's an issue with the selected model")
	})

	t.Run("the window of the subscription dates a limit only when it refused", func(t *testing.T) {
		limit := func(m map[string]any) {
			m["api_error_type"], m["api_error_status"] = "rate_limit_error", 429
			m["result"] = "API Error: Rate limit reached"
		}
		_, f := failed(t, "exec-bad-model", limit)
		assert.Equal(t, RateLimit, f.Reason)
		assert.True(t, f.ResetAt.IsZero(), "an allowed window says nothing of this failure")

		// The event of a refusing window, before the same failure.
		stdout := rewrite(t, record(t, "exec-bad-model").Stdout, "result", limit)
		rejected := rewrite(t, record(t, "exec-ok").Stdout, "rate_limit_event", func(m map[string]any) {
			m["rate_limit_info"].(map[string]any)["status"] = "rejected"
		})
		var event []byte
		for line := range bytes.Lines(rejected) {
			if bytes.Contains(line, []byte(`"rate_limit_event"`)) {
				event = line
			}
		}
		require.NotEmpty(t, event)
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: append(slices.Clone(event), stdout...), Exit: 1})
		_, err := Run(t.Context(), claudeSpec("hi"))
		require.ErrorAs(t, err, &f)
		assert.Equal(t, Quota, f.Reason, "the window is used up, whatever the text calls it: no use to try again soon")
		assert.False(t, f.IsTransient())
		var info struct {
			RateLimitInfo struct {
				ResetsAt int64 `json:"resetsAt"`
			} `json:"rate_limit_info"`
		}
		require.NoError(t, json.Unmarshal(event, &info))
		assert.Equal(t, time.Unix(info.RateLimitInfo.ResetsAt, 0), f.ResetAt)
	})

	t.Run("the model of a run cut short is its id, as in Models", func(t *testing.T) {
		stdout := rewrite(t, record(t, "exec-ok").Stdout, "system", func(m map[string]any) {
			if m["subtype"] == "init" {
				m["model"] = "claude-opus-5-6[1m]"
			}
		})
		end := bytes.Index(stdout, []byte(`"type":"result"`))
		require.Positive(t, end)
		end = bytes.LastIndexByte(stdout[:end], '\n') + 1
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: stdout[:end], Exit: 1})
		r, err := Run(t.Context(), claudeSpec("hi"))
		require.Error(t, err)
		assert.Equal(t, "claude-opus-5-6", r.Model)
	})

	t.Run("a failed API call and no result", func(t *testing.T) {
		rec := record(t, "exec-auth")
		end := bytes.Index(rec.Stdout, []byte(`{"duration_api_ms"`))
		require.Positive(t, end)
		fakebin.Install(t, "claude", fakebin.Reply{Stdout: rec.Stdout[:end], Exit: 1})
		r, err := Run(t.Context(), claudeSpec("hi"))
		require.NotNil(t, r)
		var f *Failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, Auth, f.Reason)
		assert.Equal(t, 401, f.Status)
		assert.Equal(t, "Invalid API key · Fix external API key", f.Message)
	})
}
