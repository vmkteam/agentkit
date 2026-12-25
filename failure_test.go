package agentkit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/codex/codextest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// codexUsageLimit is the text of a used-up ChatGPT plan, as Codex printed it.
const codexUsageLimit = "You've hit your usage limit. Upgrade to Pro (https://chatgpt.com/explore/pro), " +
	"visit https://chatgpt.com/codex/settings/usage to purchase more credits or try again at 10:17 PM."

// TestNewFailureRealTexts classifies failures as harnesses reported them. A
// case named "<harness> <yyyy-mm>" is a text seen from that harness in that
// month (the copies this code replaced did not keep the version); "<harness>
// <version> binary" is a text found in that release's binary.
func TestNewFailureRealTexts(t *testing.T) {
	tests := []struct {
		name   string
		h      Harness
		kind   string
		status int
		text   string
		want   Reason
	}{
		// Claude Code: the "error" of the synthetic assistant message, the
		// result's api_error_type, api_error_status and text.
		{"claude 2.1.326: a model that does not exist", Claude, "not_found_error", 404,
			"There's an issue with the selected model (claude-nonexistent-9). It may not exist or you may not have access to it. Run --model to pick a different model.",
			BadRequest},
		{"claude 2.1.326: a wrong key", Claude, "authentication_error", 401, "Invalid API key · Fix external API key", Auth},
		{"claude 2.1.326: a wrong key, the synthetic message's kind", Claude, "authentication_failed", 401,
			"Invalid API key · Fix external API key", Auth},
		{"claude 2026-09: an empty balance", Claude, "billing_error", 400, "Credit balance is too low", Billing},
		{"claude 2026-09: API Error without a status", Claude, "unknown", 0, "API Error: Internal server error", Server},
		{"claude 2026-09: a connection error", Claude, "unknown", 0, "API Error: Connection error.", Server},
		{"claude 2026-09: an empty balance under a 429", Claude, "unknown", 429, "Your credit balance is too low", Billing},
		{"claude 2026-09: the prompt is too long", Claude, "invalid_request", 400, "prompt is too long", ContextOverflow},
		{"claude 2026-06: the prompt is too long, in an API Error text", Claude, "unknown", 0,
			`API Error: 400 {"type":"invalid_request_error","message":"prompt is too long"}`, ContextOverflow},
		{"claude 2026-06: the session limit", Claude, "rate_limit", 429,
			"You've hit your session limit · resets 12:20am (Europe/Moscow)", Quota},
		{"claude 2026-06: the weekly limit, text only", Claude, "", 0,
			"You've hit your weekly limit · resets 1am (Europe/Moscow)", Quota},
		{"claude 2026-06: the usage limit, text only", Claude, "", 0, "Claude AI usage limit reached for your account.", Quota},
		{"claude 2026-06: not logged in, empty stream", Claude, "", 0, "Not logged in · Please run /login", Auth},
		{"claude 2026-06: a plain rate limit", Claude, "rate_limit", 429, "Rate limit exceeded", RateLimit},
		{"claude 2026-10: the safety filter", Claude, "invalid_request", 0,
			"Opus 5's safeguards flagged this message (https://www.anthropic.com/legal/aup)", Refusal},
		{"claude 2026-10: the safety filter, another model", Claude, "invalid_request", 0,
			"This model's safeguards flagged this message", Refusal},
		{"claude 2026-06: the agent's own words are not a failure", Claude, "", 0, "implement authentication for the profile", Other},
		{"claude 2.1.326 binary: a spend limit", Claude, "billing_error", 0,
			"spend limit reached · resets Aug 8 · request an increase", Billing},
		{"claude 2.1.326 binary: a channel's spend limit", Claude, "", 0, "You've hit your channel's monthly spend limit.", Billing},
		{"claude 2.1.326 binary: the output limit is not transient", Claude, "max_output_tokens", 0,
			"API Error: Claude's response exceeded the 32000 output token maximum.", Other},
		{"claude 2.1.326 binary: an unknown API Error is not transient", Claude, "unknown", 0,
			"API Error: PDF too large.", Other},

		// Codex: text of the stream's error and of stderr.
		{"codex 2026-06: the ChatGPT plan's usage limit", Codex, "", 0, codexUsageLimit, Quota},
		{"codex 2026-06: the usage limit under a 429", Codex, "", 429, codexUsageLimit, Quota},
		{"codex 2026-06: an empty balance", Codex, "", 0, "You exceeded your current quota: insufficient_quota", Billing},
		{"codex 2026-09: an empty balance with a status", Codex, "", 0, "status 429: insufficient_quota", Billing},
		{"codex 2026-09: a wrong key", Codex, "", 0, "unexpected status 401 Unauthorized: Incorrect API key provided", Auth},
		{"codex 2026-09: retries ran out", Codex, "", 0, "exceeded retry limit, last status: 429 Too Many Requests", RateLimit},
		{"codex 2026-09: a bad tool schema", Codex, "", 0, "unexpected status 400 Bad Request: invalid tool schema", BadRequest},
		{"codex 2026-09: a dropped stream", Codex, "", 0, "stream disconnected: model is overloaded", Overloaded},
		{"codex 2026-06: a server error", Codex, "", 0, "500 Internal Server Error", Server},
		{"codex 0.171.0 binary: an empty balance", Codex, "", 0, "Quota exceeded. Check your plan and billing details.", Billing},
		{"codex 0.171.0 binary: an empty balance as a usage limit", Codex, "usageLimitExceeded", 0,
			"Quota exceeded. Check your plan and billing details.", Billing},
		{"codex 0.171.0 binary: a workspace out of credits", Codex, "", 0,
			"Your workspace is out of credits. Add credits to continue.", Billing},
		{"codex 0.171.0 binary: a spend cap", Codex, "", 0,
			"You hit your spend cap set in your workspace. Increase your spend cap to continue.", Billing},
		{"codex 0.171.0 binary: the context window", Codex, "", 0,
			"Codex ran out of room in the model's context window. Start a new thread or clear earlier history before retrying.",
			ContextOverflow},
		{"codex 0.171.0 binary: a model at capacity", Codex, "", 0,
			"Selected model is at capacity. Please try a different model.", Overloaded},

		{"codex 0.175.0: a model not supported with a ChatGPT account", Codex, "", 0,
			"The 'gpt-nonexistent-9' model is not supported when using Codex with a ChatGPT account.", BadRequest},
		{"codex 0.175.0: a thread to continue that is not there", Codex, "", 0,
			"Error: thread/resume: thread/resume failed: no rollout found for thread id 01a2604b-0000-7000-8000-000000000000 (code -32600)",
			BadRequest},

		// opencode: stderr of a failed run.
		{"opencode 2026-06: a wrong key", Opencode, "", 0, "Error: 401 Unauthorized", Auth},
		{"opencode 2026-06: a rate limit", Opencode, "", 0, "AI_APICallError: statusCode: 429", RateLimit},
		{"opencode 2026-06: a bad gateway", Opencode, "", 0, "Bad Gateway", Server},
		{"opencode 2026-09: a per-minute quota is a rate limit", Opencode, "", 0,
			"Quota exceeded for quota metric per minute; check your plan and billing details. status 429", RateLimit},
		{"opencode 2026-09: a per-minute quota without its status", Opencode, "", 0,
			"Quota exceeded for quota metric per minute; check your plan and billing details.", RateLimit},
		{"opencode 2026-09: a rate limit by text", Opencode, "", 0, "Rate limit reached for requests", RateLimit},
		{"opencode 2026-09: a gateway status", Opencode, "", 0, "HTTP 502 Bad Gateway", Server},
		{"opencode 2026-09: not found", Opencode, "", 0, "HTTP 404 Not Found", BadRequest},
		{"opencode 2026-09: an unrelated fetch", Opencode, "", 0, "fetch https://example.com/v1/models failed", Other},
		{"opencode 2026-09: a crash", Opencode, "", 0, "panic: runtime error", Other},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, NewFailure(tt.h, tt.kind, tt.status, tt.text).Reason)
		})
	}
}

// TestNewFailurePhrases gives every phrase of the text classification a case
// of its own: no status, no kind, nothing but the phrase in a sentence.
func TestNewFailurePhrases(t *testing.T) {
	tests := []struct {
		text string
		want Reason
	}{
		{"Your credit balance is too low", Billing},
		{"error code: insufficient_quota", Billing},
		{"Your workspace is out of credits", Billing},
		{"You're out of usage credits · /usage-credits to buy more", Billing},
		{"You're out of extra usage", Billing},
		{"You've hit your monthly spend limit", Billing},
		{"You hit your spend cap", Billing},
		{"monthly spend limit reached", Billing},
		{"Quota exceeded. Check your plan and billing details.", Billing},
		{"usage limit reached", Quota},
		{"You've hit your session limit", Quota},
		{"You've hit your weekly limit", Quota},
		{"You've hit your limit · resets 3pm (UTC)", Quota},
		{"You've hit your Opus limit · resets Dec 25, 3pm", Quota},
		{"You've hit your Sonnet limit", Quota},
		{"You've reached your Fable limit for this week", Quota},
		{"Error: 401 Unauthorized", Auth},
		{"Invalid API key · Please run /login", Auth},
		{"error code: invalid_api_key", Auth},
		{"Not logged in", Auth},
		{"please run /login", Auth},
		{"prompt is too long: 213456 tokens > 200000 maximum", ContextOverflow},
		{"error code: context_length_exceeded", ContextOverflow},
		{"ran out of room in the model's context window", ContextOverflow},
		{"This model's safeguards flagged this message", Refusal},
		{"Rate limit reached", RateLimit},
		{"error type: rate_limit", RateLimit},
		{"Too Many Requests", RateLimit},
		{"Quota exceeded for quota metric per minute", RateLimit},
		{"model is overloaded", Overloaded},
		{"Selected model is at capacity", Overloaded},
		{"500 Internal Server Error", Server},
		{"error type: server_error", Server},
		{"503 Service Unavailable", Server},
		{"502 Bad Gateway", Server},
		{"API Error: Connection error.", Server},
		{"something else entirely", Other},
		{"", Other},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			assert.Equal(t, tt.want, textReason(strings.ToLower(tt.text)))
		})
	}
}

// TestCodexErrorKinds checks that every kind of CodexErrorInfo in the schema
// of the tested release has a reason: a kind added by a release would fall
// through to the text without a word.
func TestCodexErrorKinds(t *testing.T) {
	variants, err := codextest.ErrorKinds()
	require.NoError(t, err)
	for _, v := range variants {
		_, known := kinds[v]
		assert.True(t, known || connectionKinds[v], "the kind %s of Codex %s has no reason", v, codex.TestedVersion)
	}
}

// TestNewFailureKinds covers the kinds without a text: the structured signal
// decides alone.
func TestNewFailureKinds(t *testing.T) {
	tests := []struct {
		kind   string
		status int
		want   Reason
	}{
		{"usageLimitExceeded", 0, Quota},
		{"projectSpendLimitExceeded", 0, Billing},
		{"gatewaySpendLimitExceeded", 0, Billing},
		{"rateLimitExceeded", 0, RateLimit},
		{"serverOverloaded", 0, Overloaded},
		{"flexUnavailable", 0, Overloaded},
		{"internalServerError", 0, Server},
		{"unauthorized", 0, Auth},
		{"contextWindowExceeded", 0, ContextOverflow},
		{"cyberPolicy", 0, Refusal},
		{"badRequest", 0, BadRequest},
		{"modelNotFound", 0, BadRequest},
		{"sessionBudgetExceeded", 0, Other},
		{"responseStreamDisconnected", 0, Server},
		{"httpConnectionFailed", 502, Server},
		{"httpConnectionFailed", 401, Auth},
		{"provider.rate-limit", 0, RateLimit},
		{"provider.quota", 0, Billing},
		{"provider.auth", 0, Auth},
		{"provider.timeout", 0, Server},
		{"provider.content-filter", 0, Refusal},
		{"provider.no-route", 0, BadRequest},
		{"authentication_failed", 0, Auth},
		{"overloaded", 0, Overloaded},
		{"server_error", 0, Server},
		{"max_output_tokens", 0, Other},
		{"overloaded_error", 529, Overloaded},
		{"permission_error", 403, Auth},
		{"insufficient_quota", 429, Billing},
		{"insufficient_balance_error", 0, Billing}, // DeepSeek; its 402 says it too
		{"rate_limit_exceeded", 429, RateLimit},
		{"context_length_exceeded", 400, ContextOverflow},
		{"invalid_request_error", 0, BadRequest},
		{"invalid_request_error", 200, BadRequest}, // an error in a stream that began well
		{"invalid_request_error", 400, BadRequest},
		{"invalid_request_error", 401, Auth},
		{"invalid_request_error", 402, Billing},
		{"invalid_request_error", 429, RateLimit},
		{"invalid_request_error", 502, Server},
		{"model_not_found", 404, BadRequest},
		{"model_not_found", 403, Auth},
		{"a kind nobody knows", 0, Other},
		{"a kind nobody knows", 503, Server},
		{"", 402, Billing},
		{"", 408, Server},
		{"", 413, BadRequest},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%s %d", tt.kind, tt.status), func(t *testing.T) {
			assert.Equal(t, tt.want, NewFailure("", tt.kind, tt.status, "").Reason)
		})
	}

	t.Run("an empty Anthropic balance comes as a bad request", func(t *testing.T) {
		f := NewFailure("", "invalid_request_error", 400,
			"Your credit balance is too low to access the Anthropic API. Please go to Plans & Billing to upgrade or purchase credits.")
		assert.Equal(t, Billing, f.Reason)
	})

	t.Run("an empty balance under another word", func(t *testing.T) {
		for _, kind := range []string{"api_error", "overloaded_error", "permission_error", "rate_limit_error"} {
			f := NewFailure("", kind, 0, "Your credit balance is too low to access the Anthropic API.")
			assert.Equal(t, Billing, f.Reason, kind)
			assert.False(t, f.IsTransient(), kind)
		}
	})

	t.Run("a status in the text does not outweigh the kind", func(t *testing.T) {
		f := NewFailure("", "invalid_request_error", 0, "the image could not be loaded: HTTP 502")
		assert.Equal(t, BadRequest, f.Reason)
		assert.Equal(t, 502, f.Status)
	})

	t.Run("an opencode quota with a subscription's words", func(t *testing.T) {
		assert.Equal(t, Quota, NewFailure(Opencode, "provider.quota", 0, "usage limit reached").Reason)
	})

	t.Run("the status in the text is kept", func(t *testing.T) {
		f := NewFailure(Opencode, "", 0, "AI_APICallError: statusCode: 429")
		assert.Equal(t, 429, f.Status)
	})

	t.Run("Claude Code's API Error status is read by FailureFromClaude only", func(t *testing.T) {
		text := `API Error: 400 {"type":"invalid_request_error","message":"prompt is too long"}`
		assert.Zero(t, NewFailure(Claude, "", 0, text).Status)
		f := FailureFromClaude(claude.APIError{Message: text})
		assert.Equal(t, 400, f.Status)
		assert.Equal(t, ContextOverflow, f.Reason)
	})

	t.Run("the type of the API comes before the word of Claude Code", func(t *testing.T) {
		f := FailureFromClaude(claude.APIError{Kind: "server_error", Type: "overloaded_error", Status: 529, Message: "Overloaded"})
		assert.Equal(t, Overloaded, f.Reason)
		assert.Equal(t, "overloaded_error", f.Kind)
		f = FailureFromClaude(claude.APIError{Kind: "unknown", Message: "Rate limit reached"})
		assert.Equal(t, RateLimit, f.Reason, "by the text: Claude Code could not name it")
		assert.Empty(t, f.Kind)
	})

	t.Run("Claude Code behind a gateway that calls every error an invalid request", func(t *testing.T) {
		// As 2.1.358 told of a stand-in that answered so, 2026-12-25.
		f := FailureFromClaude(claude.APIError{Kind: "rate_limit", Type: "invalid_request_error", Status: 429,
			Message: "API Error: Request rejected (429) · upstream refused"})
		assert.Equal(t, RateLimit, f.Reason)
		assert.Equal(t, "invalid_request_error", f.Kind, "the word is kept")
		f = FailureFromClaude(claude.APIError{Kind: "server_error", Type: "invalid_request_error", Status: 502,
			Message: "API Error: 502 upstream refused. This is a server-side issue, usually temporary — try again in a moment."})
		assert.Equal(t, Server, f.Reason)
	})

	t.Run("the last status in the text wins", func(t *testing.T) {
		f := NewFailure(Codex, "", 0, "mcp: unexpected status 401 Unauthorized\nerror: unexpected status 400 Bad Request: invalid tool schema")
		assert.Equal(t, 400, f.Status)
		assert.Equal(t, BadRequest, f.Reason)
	})

	t.Run("a link is not an HTTP status", func(t *testing.T) {
		f := NewFailure(Codex, "", 0, "visit https://chatgpt.com/codex/settings/usage")
		assert.Zero(t, f.Status)
	})

	t.Run("the source and the message are kept as given", func(t *testing.T) {
		f := NewFailure(Codex, "usageLimitExceeded", 429, codexUsageLimit)
		assert.Equal(t, Codex, f.Harness)
		assert.Equal(t, "usageLimitExceeded", f.Kind)
		assert.Equal(t, codexUsageLimit, f.Message)
	})
}

func TestResetAt(t *testing.T) {
	msk, err := time.LoadLocation("Europe/Moscow")
	require.NoError(t, err)
	buenosAires, err := time.LoadLocation("America/Argentina/Buenos_Aires")
	require.NoError(t, err)
	now := time.Date(2026, 6, 9, 15, 0, 0, 0, msk)

	tests := []struct {
		name string
		text string
		want time.Time
	}{
		{"later today, in the zone named", "You've hit your session limit · resets 10:20pm (Europe/Moscow)",
			time.Date(2026, 6, 9, 22, 20, 0, 0, msk)},
		{"past midnight", "You've hit your weekly limit · resets 1am (Europe/Moscow)",
			time.Date(2026, 6, 10, 1, 0, 0, 0, msk)},
		{"no zone: the zone of now, an hour long past is tomorrow", "session limit · resets 1:40pm",
			time.Date(2026, 6, 10, 13, 40, 0, 0, msk)},
		{"12am is midnight", "resets 12am", time.Date(2026, 6, 10, 0, 0, 0, 0, msk)},
		{"12pm is noon", "resets 12pm (Europe/Moscow)", time.Date(2026, 6, 10, 12, 0, 0, 0, msk)},
		{"resets at", "resets at 4pm", time.Date(2026, 6, 9, 16, 0, 0, 0, msk)},
		{"UTC", "resets 3pm (UTC)", time.Date(2026, 6, 9, 15, 0, 0, 0, time.UTC)},
		{"a three-part zone", "resets 3pm (America/Argentina/Buenos_Aires)", time.Date(2026, 6, 9, 15, 0, 0, 0, buenosAires)},
		{"claude: a date", "You've hit your weekly limit · resets Jun 12, 3pm (Europe/Moscow)",
			time.Date(2026, 6, 12, 15, 0, 0, 0, msk)},
		{"claude: a date with a year", "resets Jan 2, 2027, 9am (Europe/Moscow)", time.Date(2027, 1, 2, 9, 0, 0, 0, msk)},
		{"a date passed this year is next year's", "resets Jan 2, 9am (Europe/Moscow)", time.Date(2027, 1, 2, 9, 0, 0, 0, msk)},
		{"codex", "You've hit your usage limit. … or try again at 10:17 PM.", time.Date(2026, 6, 9, 22, 17, 0, 0, msk)},
		{"codex: a date", "You've hit your usage limit. … or try again at Jun 12th, 2026 3:04 PM.",
			time.Date(2026, 6, 12, 15, 4, 0, 0, msk)},
		{"just passed is now, not tomorrow", "resets 2:59pm", time.Date(2026, 6, 9, 14, 59, 0, 0, msk)},
	}
	midnight := []struct {
		name string
		text string
		now  time.Time
		want time.Time
	}{
		{"just passed over midnight is yesterday's", "resets 11:59pm", time.Date(2026, 6, 9, 0, 0, 20, 0, msk),
			time.Date(2026, 6, 8, 23, 59, 0, 0, msk)},
		{"a date just passed over New Year is last year's", "resets Dec 31, 11:59pm", time.Date(2027, 1, 1, 0, 0, 20, 0, msk),
			time.Date(2026, 12, 31, 23, 59, 0, 0, msk)},
		{"tonight's is tonight's an hour into the day", "resets 11:59pm", time.Date(2026, 6, 9, 1, 0, 0, 0, msk),
			time.Date(2026, 6, 9, 23, 59, 0, 0, msk)},
		{"a date with a year stays", "resets Dec 31, 2026, 11:59pm", time.Date(2027, 1, 5, 0, 0, 0, 0, msk),
			time.Date(2026, 12, 31, 23, 59, 0, 0, msk)},
	}
	for _, tt := range midnight {
		t.Run(tt.name, func(t *testing.T) {
			assert.WithinDuration(t, tt.want, resetAt(tt.text, tt.now), 0)
		})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.WithinDuration(t, tt.want, resetAt(tt.text, now), 0)
		})
	}

	t.Run("the zone of the text over the zone of now", func(t *testing.T) {
		got := resetAt("resets 10:20pm (Europe/Moscow)", now.UTC())
		assert.WithinDuration(t, time.Date(2026, 6, 9, 19, 20, 0, 0, time.UTC), got, 0)
	})

	t.Run("no time", func(t *testing.T) {
		for _, text := range []string{
			"usage limit reached", "some random error", "", "resets Aug 8",
			"resets 13pm", "resets 0am", "resets 10:61pm", "resets 10 amazing",
			"resets 10pm (Nowhere/Atlantis)", // a zone named but unknown: no guess
			"resets Foo 12, 3pm",
		} {
			assert.True(t, resetAt(text, now).IsZero(), text)
		}
	})

	t.Run("a time without a date is never more than the grace in the past", func(t *testing.T) {
		for _, text := range []string{"resets 1am", "resets 11:59pm", "resets 3:30am (Europe/Moscow)", "resets 3pm"} {
			got := resetAt(text, now)
			require.False(t, got.IsZero(), text)
			assert.False(t, got.Before(now.Add(-resetGrace)), text)
		}
	})

	t.Run("only a limit gets a reset time", func(t *testing.T) {
		q := newFailure(Claude, "rate_limit", 429, "You've hit your session limit · resets 10:20pm (Europe/Moscow)", now)
		assert.Equal(t, Quota, q.Reason)
		assert.WithinDuration(t, time.Date(2026, 6, 9, 22, 20, 0, 0, msk), q.ResetAt, 0)

		other := newFailure(Claude, "server_error", 0, "API Error · resets 10:20pm", now)
		assert.True(t, other.ResetAt.IsZero())
	})
}

func TestReasonOf(t *testing.T) {
	quota := NewFailure(Claude, "rate_limit", 429, "You've hit your session limit")

	tests := []struct {
		name string
		err  error
		want Reason
	}{
		{"nil", nil, ""},
		{"a plain error", errors.New("boom"), Other},
		{"a failure in a chain", fmt.Errorf("run: %w", quota), Quota},
		{"a deadline", fmt.Errorf("run: %w", context.DeadlineExceeded), Timeout},
		{"a cancel", fmt.Errorf("run: %w", context.Canceled), Cancelled},
		{"an interrupted process", fmt.Errorf("claude: %w", &ExitError{Code: 143, Signal: true}), Cancelled},
		{"a crashed process", fmt.Errorf("claude: %w", &ExitError{Code: 1, Stderr: "boom"}), Other},
		{"the context wins over a failure", fmt.Errorf("%w: %w", context.Canceled, quota), Cancelled},
		{"an interrupt wins over a failure", fmt.Errorf("%w: %w", &ExitError{Code: 130, Signal: true}, quota), Cancelled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ReasonOf(tt.err))
		})
	}
}

func TestFailure(t *testing.T) {
	t.Run("Error says who, why and what", func(t *testing.T) {
		f := NewFailure(Claude, "rate_limit", 429, "You've hit your session limit")
		assert.Equal(t, "claude: quota (rate_limit, status 429): You've hit your session limit", f.Error())
	})

	t.Run("Error without the details it does not have", func(t *testing.T) {
		assert.Equal(t, "server", (&Failure{Reason: Server}).Error())
		assert.Equal(t, "codex: auth: no", (&Failure{Reason: Auth, Harness: Codex, Kind: "auth", Message: "no"}).Error())
	})

	t.Run("IsTransient", func(t *testing.T) {
		for r, want := range map[Reason]bool{
			RateLimit: true, Overloaded: true, Server: true,
			Billing: false, Quota: false, Auth: false, ContextOverflow: false, Refusal: false,
			BadRequest: false, Cancelled: false, Timeout: false, Other: false,
		} {
			assert.Equal(t, want, (&Failure{Reason: r}).IsTransient(), r)
		}
	})
}
