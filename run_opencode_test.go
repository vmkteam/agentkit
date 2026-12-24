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

	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/opencode"
	"github.com/vmkteam/agentkit/opencode/opencodetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const freeModel = "opencode/deepseek-v4.1-flash-free"

func opencodeSpec(prompt string) Spec {
	return Spec{Harness: Opencode, Prompt: prompt, Model: freeModel}
}

func TestRunOpencode(t *testing.T) {
	t.Run("a turn", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-ok")
		var events []Event
		s := opencodeSpec("Reply with OK.")
		s.OnEvent = func(e Event) { events = append(events, e) }
		r, err := Run(t.Context(), s)
		require.NoError(t, err)

		assert.Equal(t, Opencode, r.Harness)
		assert.True(t, strings.HasPrefix(r.Session, "ses_"))
		assert.Equal(t, freeModel, r.Model)
		assert.Equal(t, "OK", r.Text)
		assert.Equal(t, 1, r.Turns)
		assert.Equal(t, "stop", r.Stop)
		assert.Equal(t, map[string]ModelUse{freeModel: {Usage: r.Usage, Cost: r.Cost}}, r.Models, "one model, the run's")
		assert.Positive(t, r.Usage.Input)
		assert.Equal(t, Cost{Source: Reported}, r.Cost, "a free model costs nothing")
		assert.Equal(t, []Event{
			{Kind: Session, Session: r.Session},
			{Kind: Text, Text: "OK"},
			{Kind: Spend, Usage: r.Usage, Cost: Cost{Source: Reported}},
		}, events, "the steps' spending is the run's")
		assert.Equal(t, []string{"OK"}, r.Texts)

		calls := fake.Calls()
		require.Len(t, calls, 1, "the model is known: no export")
		want, err := opencode.Exec{Model: freeModel}.Args()
		require.NoError(t, err)
		assert.Equal(t, want, calls[0].Args)
		assert.Equal(t, "Reply with OK.", calls[0].Stdin)
		content, ok := calls[0].Getenv("OPENCODE_CONFIG_CONTENT")
		assert.True(t, ok)
		assert.Contains(t, content, `"formatter":false`)
		assert.Contains(t, content, `"share":"disabled"`)
	})

	t.Run("project settings stay disabled over Env", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-ok")
		s := opencodeSpec("review")
		s.Access = ReadOnly
		s.Env = []string{"OPENCODE_CONFIG_PROJECT_DISABLE=0", "OPENCODE_DISABLE_PROJECT_CONFIG=0"}
		_, err := Run(t.Context(), s)
		require.NoError(t, err)
		for _, k := range []string{"OPENCODE_CONFIG_PROJECT_DISABLE", "OPENCODE_DISABLE_PROJECT_CONFIG"} {
			v, _ := fake.Last().Getenv(k)
			assert.Equal(t, "1", v)
		}
	})

	t.Run("telemetry leaves sharing as the config says", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-ok")
		s := opencodeSpec("Reply with OK.")
		s.Telemetry = true
		_, err := Run(t.Context(), s)
		require.NoError(t, err)
		content, _ := fake.Last().Getenv("OPENCODE_CONFIG_CONTENT")
		assert.NotContains(t, content, `"share"`)
	})

	t.Run("the operator's config is the base of the run's", func(t *testing.T) {
		base := `{"provider":{"x":{"options":{"apiKey":"{env:X_KEY}"}}}}`
		// spec is called after the fake binary is on PATH: a Host environment
		// taken before it would find the real one.
		config := func(t *testing.T, spec func() Spec) map[string]any {
			t.Helper()
			fake := opencodetest.Install(t, "run-ok")
			_, err := Run(t.Context(), spec())
			require.NoError(t, err)
			calls := fake.Calls()
			require.Len(t, calls, 1)
			var n int
			for _, kv := range calls[0].Env {
				if strings.HasPrefix(kv, "OPENCODE_CONFIG_CONTENT=") {
					n++
				}
			}
			assert.Equal(t, 1, n, "one config: the merged one")
			content, _ := calls[0].Getenv("OPENCODE_CONFIG_CONTENT")
			var cfg map[string]any
			require.NoError(t, json.Unmarshal([]byte(content), &cfg))

			return cfg
		}

		cfg := config(t, func() Spec {
			s := opencodeSpec("Reply with OK.")
			s.Env = []string{"OPENCODE_CONFIG_CONTENT=" + base, "OTHER=1"}

			return s
		})
		assert.Contains(t, cfg, "provider", "from Spec.Env")
		assert.Equal(t, false, cfg["lsp"])

		cfg = config(t, func() Spec {
			s := opencodeSpec("Reply with OK.")
			s.Exec = Host{Env: append(os.Environ(), "OPENCODE_CONFIG_CONTENT="+base)}

			return s
		})
		assert.Contains(t, cfg, "provider", "from the environment of Host")

		cfg = config(t, func() Spec {
			s := opencodeSpec("Reply with OK.")
			s.Exec = &Host{Env: append(os.Environ(), "OPENCODE_CONFIG_CONTENT="+base)}

			return s
		})
		assert.Contains(t, cfg, "provider", "from the environment of *Host")

		t.Setenv("OPENCODE_CONFIG_CONTENT", base)
		cfg = config(t, func() Spec { return opencodeSpec("Reply with OK.") })
		assert.Contains(t, cfg, "provider", "from this process's, Host{} by default")

		cfg = config(t, func() Spec {
			s := opencodeSpec("Reply with OK.")
			s.Env = []string{"OPENCODE_CONFIG_CONTENT="}

			return s
		})
		assert.NotContains(t, cfg, "provider", "an empty one in Spec.Env wins over the environment's")
	})

	t.Run("a base config that is not an object fails before the start", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-ok")
		s := opencodeSpec("Reply with OK.")
		s.Env = []string{`OPENCODE_CONFIG_CONTENT={"a":1,} // jsonc`}
		r, err := Run(t.Context(), s)
		require.ErrorIs(t, err, opencode.ErrConfig)
		assert.Nil(t, r)
		assert.Empty(t, fake.Calls())
	})

	t.Run("no model named: the export of the session names it", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-default")
		s := opencodeSpec("Reply with OK.")
		s.Model = ""
		r, err := Run(t.Context(), s)
		require.NoError(t, err)

		assert.Equal(t, freeModel, r.Model)
		calls := fake.Calls()
		require.Len(t, calls, 2)
		assert.Equal(t, opencode.ExportArgs(r.Session), calls[1].Args)
		for _, key := range []string{"OPENCODE_CONFIG_CONTENT", "PWD"} {
			run, _ := calls[0].Getenv(key)
			export, _ := calls[1].Getenv(key)
			assert.Equal(t, run, export, "the export runs with the run's %s: the same data and project", key)
		}
	})

	t.Run("a failed export: no model, the cost unknown, no error", func(t *testing.T) {
		rec, err := opencodetest.Load("run-default")
		require.NoError(t, err)
		fakebin.Install(t, "opencode", rec.Reply()).On("export", fakebin.Reply{Stderr: []byte("database is locked\n"), Exit: 1})
		s := opencodeSpec("hi")
		s.Model = ""
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Empty(t, r.Model)
		assert.Equal(t, Cost{Source: Unknown}, r.Cost, "a zero for tokens of no known model says nothing")
	})

	t.Run("access, isolation and MCP reach the process", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-ok")
		s := opencodeSpec("hi")
		s.Access, s.Isolated = ReadOnly, true
		s.MCP = []MCPServer{{Name: "tracker", URL: "http://x", Headers: map[string]string{"Authorization": "Bearer ${T}"}}}
		_, err := Run(t.Context(), s)
		require.NoError(t, err)

		call := fake.Last()
		content, _ := call.Getenv("OPENCODE_CONFIG_CONTENT")
		assert.Contains(t, content, `"permissions":[{"action":"*","resource":"*","effect":"deny"}`)
		assert.Contains(t, content, `"Authorization":"Bearer {env:T}"`)
		v, _ := call.Getenv("OPENCODE_CONFIG_PROJECT_DISABLE")
		assert.Equal(t, "1", v)
	})

	t.Run("a read-only run loads no config of the project: its plugins are code", func(t *testing.T) {
		for access, want := range map[Access]bool{ReadOnly: true, Write: false, Full: false} {
			fake := opencodetest.Install(t, "run-ok")
			s := opencodeSpec("hi")
			s.Access = access
			_, err := Run(t.Context(), s)
			require.NoError(t, err)
			_, off := fake.Last().Getenv("OPENCODE_CONFIG_PROJECT_DISABLE")
			assert.Equal(t, want, off, access)
		}
	})

	t.Run("a run killed after a step that called tools is no success", func(t *testing.T) {
		rec, err := opencodetest.Load("run-tool")
		require.NoError(t, err)
		end := bytes.Index(rec.Stdout, []byte(`"reason":"tool-calls"`))
		require.Positive(t, end)
		end += bytes.IndexByte(rec.Stdout[end:], '\n') + 1
		fakebin.Install(t, "opencode", fakebin.Reply{Stdout: rec.Stdout[:end], Stderr: []byte("out of memory\n"), Exit: 1})
		r, err := Run(t.Context(), opencodeSpec("hi"))
		require.Error(t, err)
		var ee *ExitError
		require.ErrorAs(t, err, &ee)
		assert.Equal(t, "tool-calls", r.Stop)
	})

	t.Run("the failures of the records", func(t *testing.T) {
		tests := []struct {
			scenario string
			reason   Reason
			status   int
		}{
			{"run-bad-model", BadRequest, 0},
			{"run-auth", Auth, 401},
			{"run-billing", Billing, 402},
		}
		for _, tt := range tests {
			t.Run(tt.scenario, func(t *testing.T) {
				opencodetest.Install(t, ""+tt.scenario)
				r, err := Run(t.Context(), opencodeSpec("hi"))
				require.NotNil(t, r)
				assert.NotEmpty(t, r.Session)
				var f *Failure
				require.ErrorAs(t, err, &f)
				assert.Equal(t, tt.reason, f.Reason)
				assert.Equal(t, Opencode, f.Harness)
				assert.Equal(t, tt.status, f.Status)
				var ee *ExitError
				require.ErrorAs(t, err, &ee)
				assert.Equal(t, 1, ee.Code)
			})
		}
	})

	t.Run("a turn that failed after a step is exported for its model", func(t *testing.T) {
		rec, err := opencodetest.Load("run-tool")
		require.NoError(t, err)
		end := bytes.Index(rec.Stdout, []byte(`"reason":"tool-calls"`))
		require.Positive(t, end)
		end += bytes.IndexByte(rec.Stdout[end:], '\n') + 1
		stdout := append(slices.Clone(rec.Stdout[:end]), `{"type":"error","error":{"type":"provider.rate-limit","message":"Too many requests"}}`+"\n"...)
		export, err := opencodetest.Load("run-default-export")
		require.NoError(t, err)
		fakebin.Install(t, "opencode", fakebin.Reply{Stdout: stdout, Exit: 1}).On("export", export.Reply())

		s := opencodeSpec("hi")
		s.Model = ""
		r, err := Run(t.Context(), s)
		assert.Equal(t, RateLimit, ReasonOf(err), "%v", err)
		require.NotNil(t, r)
		assert.Equal(t, freeModel, r.Model)
		assert.Contains(t, r.Models, freeModel)
		assert.Equal(t, Reported, r.Cost.Source)
	})

	t.Run("a zero for tokens of a priced model is estimated", func(t *testing.T) {
		opencodetest.Install(t, "run-ok")
		s := opencodeSpec("hi")
		s.Model = "deepseek/deepseek-flash"
		r, err := Run(t.Context(), s)
		require.NoError(t, err)
		assert.Equal(t, Estimated, r.Cost.Source)
		assert.Positive(t, r.Cost.USD)
	})

	t.Run("a cancel mid-turn", func(t *testing.T) {
		fake := opencodetest.Hang(t, "run-cancel")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := opencodeSpec("Run ping.")
		s.Model = "" // a cancelled run is not exported
		s.OnEvent = func(e Event) {
			if e.Kind == Session {
				cancel()
			}
		}
		r, err := Run(ctx, s)
		require.NotNil(t, r)
		assert.Equal(t, Cancelled, ReasonOf(err), "%v", err)
		assert.NotEmpty(t, r.Session)
		assert.Len(t, fake.Calls(), 1)
		assert.Equal(t, Cost{Source: Unknown}, r.Cost, "the model was called, and nothing told at what cost")
	})

	t.Run("an effort without a model is refused before the start", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-ok")
		s := opencodeSpec("hi")
		s.Model, s.Effort = "", "high"
		r, err := Run(t.Context(), s)
		require.ErrorIs(t, err, opencode.ErrEffort)
		assert.Nil(t, r)
		assert.Empty(t, fake.Calls())
	})
}

func TestUsageFromOpencode(t *testing.T) {
	tok := opencode.Tokens{Input: 22, Output: 3, Reasoning: 7}
	tok.Cache.Read, tok.Cache.Write = 4992, 5
	assert.Equal(t, Usage{Input: 22, CachedInput: 4992, CacheWrite: 5, Output: 10, Reasoning: 7}, UsageFromOpencode(tok))
}

func TestFailureFromOpencode(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		err   opencode.Error
		want  Reason
		reset time.Time
	}{
		{"an empty balance", opencode.Error{Type: "provider.quota", Status: 402, Message: "Insufficient Balance"}, Billing, time.Time{}},
		{"a quota that lifts is a used-up plan", opencode.Error{Type: "provider.quota", Status: 429, RetryAfterMS: 60_000}, Quota, now.Add(time.Minute)},
		{"a rate limit with its wait", opencode.Error{Type: "provider.rate-limit", RetryAfterMS: 1500}, RateLimit, now.Add(1500 * time.Millisecond)},
		{"a variant the model lacks", opencode.Error{Type: "provider.no-route", Message: "Variant unavailable for x: bogus"}, BadRequest, time.Time{}},
		{"the free tier's limit", opencode.Error{Type: "provider.free-limit"}, Quota, time.Time{}},
		{"a budget of the config", opencode.Error{Type: "provider.budget-limit"}, Other, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := failureFromOpencode(tt.err, now)
			assert.Equal(t, tt.want, f.Reason)
			assert.Equal(t, tt.reset, f.ResetAt)
		})
	}
}
