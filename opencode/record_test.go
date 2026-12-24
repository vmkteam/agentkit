package opencode

import (
	"bytes"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/opencode/opencodetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// read runs output through a Stream, line by line as Run does.
func read(t *testing.T, stdout []byte) (*Stream, []Event) {
	t.Helper()
	var events []Event
	s := &Stream{OnEvent: func(e Event) { events = append(events, e) }}
	for line := range bytes.Lines(stdout) {
		s.Line(bytes.TrimSuffix(line, []byte("\n")))
	}

	return s, events
}

func tools(events []Event) []string {
	var out []string
	for _, e := range events {
		if e.Kind == EventTool {
			out = append(out, e.Tool)
		}
	}

	return out
}

// scenarios are what each recorded run means, whatever release recorded it.
var scenarios = map[string]func(t *testing.T, s *Stream, events []Event){
	"run-ok": func(t *testing.T, s *Stream, events []Event) {
		assert.True(t, s.Completed())
		assert.Equal(t, "OK", s.Text())
		assert.Equal(t, "stop", s.Finish)
		assert.Positive(t, s.Tokens.Input)
		assert.Zero(t, s.Cost, "a free model")
		assert.Equal(t, EventSession, events[0].Kind)
	},
	"run-default": func(t *testing.T, s *Stream, _ []Event) {
		assert.True(t, s.Completed())
		assert.Equal(t, "OK", s.Text())
	},
	"run-base-config": func(t *testing.T, s *Stream, _ []Event) {
		// A provider of the caller's config, a local OpenAI-compatible server.
		assert.True(t, strings.HasPrefix(s.Text(), "quince-"), s.Text())
		assert.Equal(t, 1, s.Steps)
		assert.Equal(t, 11, s.Tokens.Input)
	},
	"run-continue": func(t *testing.T, s *Stream, _ []Event) {
		// --continue: the latest session of the directory.
		assert.Equal(t, "5", s.Text())
		assert.Equal(t, 1, s.Steps, "the steps of this run only")
	},
	"run-noauto": func(t *testing.T, s *Stream, events []Event) {
		// Without --auto the ask of the config was rejected: the tool failed,
		// the run went on and finished.
		assert.Equal(t, "FAILED", s.Text())
		assert.Equal(t, []string{"shell"}, tools(events))
		assert.True(t, s.Completed())
		assert.Nil(t, s.Error)
		var res []Event
		for _, e := range events {
			if e.Kind == EventToolResult {
				res = append(res, e)
			}
		}
		require.Len(t, res, 1)
		assert.True(t, res[0].Failed)
		assert.Contains(t, res[0].Output, "cannot ask the user for permission")
		assert.NotEmpty(t, res[0].ToolID)
	},
	"run-resume": func(t *testing.T, s *Stream, _ []Event) {
		assert.Equal(t, "7", s.Text())
		assert.Equal(t, 1, s.Steps, "the steps of this run only")
	},
	"run-tool": func(t *testing.T, s *Stream, events []Event) {
		assert.Equal(t, "marker-4217", s.Text(), "the last message, not the step before it")
		assert.Equal(t, []string{"read"}, tools(events))
		assert.GreaterOrEqual(t, s.Steps, 2)
		assert.Equal(t, "stop", s.Finish)
		var steps Tokens
		for _, e := range events {
			if e.Kind == EventStep {
				steps = steps.Add(e.Tokens)
			}
			if e.Kind == EventToolResult {
				assert.Contains(t, e.Output, "marker-4217")
			}
		}
		assert.Equal(t, s.Tokens, steps, "the steps add up to the run")
		assert.Equal(t, s.Text(), s.Texts()[len(s.Texts())-1])
	},
	"run-bad-model": func(t *testing.T, s *Stream, _ []Event) {
		require.NotNil(t, s.Error)
		assert.Equal(t, "provider.no-route", s.Error.Type)
		assert.False(t, s.Completed())
	},
	"run-auth": func(t *testing.T, s *Stream, _ []Event) {
		require.NotNil(t, s.Error)
		assert.Equal(t, "provider.auth", s.Error.Type)
		assert.Equal(t, 401, s.Error.Status)
	},
	"run-billing": func(t *testing.T, s *Stream, _ []Event) {
		require.NotNil(t, s.Error)
		assert.Equal(t, "provider.quota", s.Error.Type)
		assert.Equal(t, 402, s.Error.Status)
		assert.Zero(t, s.Error.RetryAfterMS)
	},
	"run-readonly": func(t *testing.T, s *Stream, _ []Event) {
		assert.True(t, s.Completed())
		assert.Contains(t, s.Text(), "marker-9031")
	},
	"run-isolated": func(t *testing.T, s *Stream, _ []Event) {
		assert.Equal(t, "NONE", s.Text())
	},
	"run-mcp": func(t *testing.T, s *Stream, events []Event) {
		assert.True(t, strings.HasPrefix(s.Text(), "kumquat-"), s.Text())
		called := tools(events)
		assert.Contains(t, called, "agentkit_secret_word", "codemode off: the server's tool, called as itself")
		assert.NotContains(t, called, "execute", "not through Code Mode")
	},
	"run-instructions": func(t *testing.T, s *Stream, _ []Event) {
		// The model writes the lines apart as it likes.
		assert.True(t, strings.HasPrefix(s.Text(), "4\n"), s.Text())
		assert.True(t, strings.HasSuffix(s.Text(), "\nZEBRA-41"), "the instructions before the prompt are kept to: %q", s.Text())
	},
	"run-permission": func(t *testing.T, s *Stream, events []Event) {
		// Rules with patterns: rm denied, alone and after echo in a compound
		// command, the rest of the shell allowed.
		assert.True(t, strings.HasPrefix(s.Text(), "quince-"), s.Text())
		assert.Equal(t, []string{ActionShell, ActionShell, ActionShell}, tools(events))
		var results []bool
		for _, e := range events {
			if e.Kind == EventToolResult {
				results = append(results, e.Failed)
				if e.Failed {
					assert.Contains(t, e.Output, "Permission denied", "the call fails, the run goes on")
				}
			}
		}
		assert.Equal(t, []bool{false, true, true}, results)
	},
	"run-readonly-mcp": func(t *testing.T, s *Stream, events []Event) {
		called := tools(events)
		assert.Contains(t, called, "agentkit_secret_word", "the allowed server's tool, called as itself")
		for _, tool := range []string{"write", "edit", "patch", "shell"} {
			assert.NotContains(t, called, tool, "read-only: the model has no such tool")
		}
		var id, out string
		for _, e := range events {
			switch {
			case e.Kind == EventTool && e.Tool == "agentkit_secret_word":
				id = e.ToolID
			case e.Kind == EventToolResult:
				assert.False(t, e.Failed, e.Output)
				if e.ToolID == id {
					out = e.Output
				}
			}
		}
		assert.True(t, strings.HasPrefix(out, "kumquat-"), out)
		assert.Contains(t, s.Text(), out)
	},
	"run-worktree": func(t *testing.T, s *Stream, events []Event) {
		assert.True(t, s.Completed())
		assert.NotEmpty(t, tools(events))
	},
	"run-cancel": func(t *testing.T, s *Stream, _ []Event) {
		assert.False(t, s.Completed())
		assert.Nil(t, s.Error)
	},
}

func TestStreamRecords(t *testing.T) {
	files := opencodetest.Files("")
	require.NotEmpty(t, files)
	for _, file := range files {
		name, ok := strings.CutSuffix(file, ".jsonl")
		if !ok || strings.HasSuffix(name, "-export") {
			continue
		}
		t.Run(name, func(t *testing.T) {
			rec, err := opencodetest.Load(name)
			require.NoError(t, err)
			s, events := read(t, rec.Stdout)

			assert.True(t, strings.HasPrefix(s.Session, "ses_"), s.Session)
			check, ok := scenarios[name]
			require.True(t, ok, "no expectations for the scenario %s", name)
			check(t, s, events)
		})
	}
}

func TestNoSession(t *testing.T) {
	// The stderr of the export of a session opencode does not have, 2.5.1.
	assert.True(t, NoSession("Session not found: ses_00000000000000000000000000\n"))
	assert.False(t, NoSession("database is locked"))
	assert.False(t, NoSession(""))
}

func TestExportModel(t *testing.T) {
	t.Run("the model of the last answer when the session names none", func(t *testing.T) {
		rec, err := opencodetest.Load("run-default-export")
		require.NoError(t, err)
		model, err := ExportModel(rec.Stdout)
		require.NoError(t, err)
		assert.Equal(t, "opencode/deepseek-v4.1-flash-free", model)
	})

	t.Run("the last answer over the session's model: a continued session may switch", func(t *testing.T) {
		model, err := ExportModel([]byte(`{"info":{"model":{"id":"deepseek-flash","providerID":"deepseek","variant":"high"}},` +
			`"messages":[{"model":{"id":"deepseek-flash","providerID":"deepseek"}},{"type":"user"},{"model":{"id":"deepseek-pro","providerID":"deepseek"}},{}]}`))
		require.NoError(t, err)
		assert.Equal(t, "deepseek/deepseek-pro", model)
	})

	t.Run("the session's model when no answer names one", func(t *testing.T) {
		model, err := ExportModel([]byte(`{"info":{"model":{"id":"deepseek-flash","providerID":"deepseek"}},"messages":[]}`))
		require.NoError(t, err)
		assert.Equal(t, "deepseek/deepseek-flash", model)
	})

	t.Run("no model is an empty model, not an error", func(t *testing.T) {
		model, err := ExportModel([]byte(`{"info":{"id":"ses_1"},"messages":[{"type":"user"}]}`))
		require.NoError(t, err)
		assert.Empty(t, model)
	})

	t.Run("not JSON", func(t *testing.T) {
		_, err := ExportModel([]byte("Exporting session: ses_1"))
		require.Error(t, err)
	})
}

func TestExportRules(t *testing.T) {
	t.Run("a session with rules of its own", func(t *testing.T) {
		rec, err := opencodetest.Load("run-session-rules-export")
		require.NoError(t, err)
		rules, err := ExportRules(rec.Stdout)
		require.NoError(t, err)
		assert.Equal(t, []Rule{{Action: ActionShell, Effect: Allow}}, rules)
	})

	t.Run("a session of a run has none", func(t *testing.T) {
		rec, err := opencodetest.Load("run-resume-export")
		require.NoError(t, err)
		rules, err := ExportRules(rec.Stdout)
		require.NoError(t, err)
		assert.Empty(t, rules)
	})

	t.Run("what cannot be read is no answer", func(t *testing.T) {
		for _, out := range []string{"", "Exporting session: ses_1", `{}`, `{"info":null}`, `[]`, `{"info":{"permissions":{"shell":"allow"}}}`, `{"info":{"permissions":["allow"]}}`} {
			_, err := ExportRules([]byte(out))
			require.Error(t, err, out)
		}
	})
}
