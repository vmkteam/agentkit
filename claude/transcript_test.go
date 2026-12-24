package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/claude/claudetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTranscriptRecords reads the transcripts of live sessions: a turn of -p
// with a file read, a command and a subagent, a turn a person typed into the
// TUI, a prompt typed while a turn went and the turns an asyncRewake hook
// woke. The turns of Interactive have a test of their own.
func TestTranscriptRecords(t *testing.T) {
	type want struct {
		origin, prompt string // the turnOrigin and a part of the prompt
		queued         string // a part of the prompt the queue held; empty: no queue
		attached       bool   // the queued prompt as a person's attachment
		tools          bool
	}
	wants := map[string]want{
		"exec-hooks.jsonl": {origin: "sdk", prompt: "a.txt", queued: "a.txt", tools: true},
		"tui.jsonl":        {origin: "human", prompt: "OK"},
		// A prompt typed while a turn goes: the queue, then an attachment.
		"tui-queued.jsonl": {origin: "human", prompt: "agentkit-yes", queued: "QUEUED", attached: true, tools: true},
		// Turns an asyncRewake hook woke: the queue holds the notification.
		"tui-rewake.jsonl": {origin: "task_notification", prompt: "agentkit-rewake-", queued: "<task-notification>"},
	}
	names := slices.DeleteFunc(claudetest.Files("transcript"), func(n string) bool {
		return strings.HasPrefix(n, "interactive-")
	})
	require.ElementsMatch(t, slices.Collect(maps.Keys(wants)), names)
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			w, ok := wants[name]
			require.True(t, ok, "what the record holds")
			data, err := claudetest.ReadFile("transcript/" + name)
			require.NoError(t, err)
			entries, err := ReadTranscript(bytes.NewReader(data))
			require.NoError(t, err)
			require.NotEmpty(t, entries)

			assert.True(t, TurnEnded(entries))
			answers := Answers(entries)
			require.NotEmpty(t, answers)
			ids := map[string]bool{}
			for _, a := range answers {
				assert.False(t, ids[a.ID], "each answer once")
				ids[a.ID] = true
				assert.NotEmpty(t, a.Model)
				assert.Positive(t, a.Usage.OutputTokens)
			}

			var prompt, queue, attached, tools bool
			for _, e := range entries {
				assert.NotEmpty(t, e.SessionID)
				assert.False(t, e.Time().IsZero(), "%s has a time", e.Type)
				switch e.Type {
				case lineUser:
					prompt = prompt || e.TurnOrigin == w.origin && strings.Contains(e.Message.Text(), w.prompt)
				case "queue-operation":
					queue = queue || e.Operation == "enqueue" && strings.Contains(e.Content, w.queued)
				case "attachment":
					a := e.Attachment
					attached = attached || a.Type == "queued_command" && a.Origin.Kind == "human" && strings.Contains(string(a.Prompt), w.queued)
				case lineAssistant:
					tools = tools || e.Message.StopReason == "tool_use"
				}
			}
			assert.True(t, prompt, "the prompt, by its origin")
			assert.Equal(t, w.queued != "", queue, "the queue")
			assert.Equal(t, w.attached, attached, "the queued prompt attached")
			assert.Equal(t, w.tools, tools, "the answers that called tools")
		})
	}
}

func TestReadTranscript(t *testing.T) {
	in := `{"type":"user","sessionId":"s","message":{"role":"user","content":[{"type":"text","text":"a"},{"type":"tool_result","content":"x"},{"type":"text","text":"b"}]}}
not json
{"type":"assistant","message":{"id":"m1","model":"claude-haiku-5-5","content":[],"stop_reason":"end_turn","usage":{"output_tokens":"many"}}}
{"type":"assistant","message":{"id":"m1","mod`
	entries, err := ReadTranscript(strings.NewReader(in))
	require.NoError(t, err)
	require.Len(t, entries, 2, "a line that is not JSON and a cut one are skipped")
	assert.Equal(t, "a\nb", entries[0].Message.Text())
	assert.Equal(t, "end_turn", entries[1].Message.StopReason, "a field of another type does not lose the line")
	assert.Empty(t, (*EntryMessage)(nil).Text())
}

func TestTurnEnded(t *testing.T) {
	answer := func(stop string) Entry {
		return Entry{Type: "assistant", Message: &EntryMessage{ID: "m", StopReason: stop, Content: json.RawMessage(`[{"type":"text","text":"Done."}]`)}}
	}
	thinking := Entry{Type: "assistant", Message: &EntryMessage{ID: "m", StopReason: "end_turn", Content: json.RawMessage(`[{"type":"thinking","thinking":"…"}]`)}}
	duration := Entry{Type: "system", Subtype: "turn_duration", DurationMS: 1200}
	user := Entry{Type: "user", Message: &EntryMessage{Role: "user"}}
	sidechain := answer("tool_use")
	sidechain.IsSidechain = true
	tests := []struct {
		name    string
		entries []Entry
		want    bool
	}{
		{"nothing yet", nil, false},
		{"a prompt", []Entry{user}, false},
		{"an answer that called a tool", []Entry{user, answer("tool_use")}, false},
		{"the result of the tool", []Entry{user, answer("tool_use"), user}, false},
		{"the end of the turn", []Entry{user, answer("tool_use"), user, answer("end_turn")}, true},
		{"the lines of state after it", []Entry{user, answer("end_turn"), {Type: "system", Subtype: "stop_hook_summary"}, {Type: "cost-state"}}, true},
		{"a subagent's line after it", []Entry{user, answer("end_turn"), sidechain}, true},
		{"a new prompt", []Entry{user, answer("end_turn"), user}, false},
		{"the thinking of the answer: its text comes next", []Entry{user, thinking}, false},
		{"its text", []Entry{user, thinking, answer("end_turn")}, true},
		{"an answer of thinking alone, closed by the TUI", []Entry{user, thinking, duration}, true},
		{"a prompt after the end the TUI wrote", []Entry{user, answer("end_turn"), duration, user}, false},
		{"cut by the output limit", []Entry{user, answer("max_tokens")}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, TurnEnded(tt.entries))
		})
	}
}

func TestAnswers(t *testing.T) {
	entries := []Entry{
		{Type: "assistant", Message: &EntryMessage{ID: "m1", Model: "a", Usage: Usage{OutputTokens: 1}}},
		{Type: "assistant", Message: &EntryMessage{ID: "m2", Model: "a", Usage: Usage{OutputTokens: 5}}},
		{Type: "assistant", Message: &EntryMessage{ID: "m1", Model: "a", Usage: Usage{OutputTokens: 3}}},
		{Type: "assistant", Message: &EntryMessage{ID: "m3", Model: synthetic}},
		{Type: "user", Message: &EntryMessage{ID: "m4"}},
	}
	assert.Equal(t, []Message{{ID: "m1", Model: "a", Usage: Usage{OutputTokens: 3}}, {ID: "m2", Model: "a", Usage: Usage{OutputTokens: 5}}}, Answers(entries))
}

func TestTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	var (
		mu  sync.Mutex
		got []string
	)
	seen := func() []string {
		mu.Lock()
		defer mu.Unlock()

		return append([]string(nil), got...)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan int64)
	go func() {
		offset, err := Tail(ctx, path, 0, func(e Entry) {
			mu.Lock()
			got = append(got, e.UUID)
			mu.Unlock()
		})
		assert.ErrorIs(t, err, context.Canceled)
		done <- offset
	}()

	time.Sleep(3 * tailEvery) // the file is not there yet: Tail waits
	f, err := os.Create(path)
	require.NoError(t, err)
	defer f.Close()
	_, err = f.WriteString(`{"type":"user","uuid":"u1"}` + "\n" + `{"type":"assistant","uuid":"u2"`)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(seen()) == 1 }, 5*time.Second, 10*time.Millisecond)
	time.Sleep(3 * tailEvery)
	assert.Equal(t, []string{"u1"}, seen(), "a cut line waits until it is whole")

	_, err = f.WriteString(`}` + "\n")
	require.NoError(t, err)
	require.Eventually(t, func() bool { return len(seen()) == 2 }, 5*time.Second, 10*time.Millisecond)
	assert.Equal(t, []string{"u1", "u2"}, seen())

	cancel()
	offset := <-done
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, info.Size(), offset, "the offset after the last whole line")

	t.Run("a later Tail goes on from the offset; a file written anew from the top", func(t *testing.T) {
		var lines []string
		ctx, cancel := context.WithTimeout(t.Context(), 3*tailEvery)
		defer cancel()
		_, err := Tail(ctx, path, offset, func(e Entry) { lines = append(lines, e.UUID) })
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Empty(t, lines)

		require.NoError(t, os.WriteFile(path, []byte(`{"type":"user","uuid":"n1"}`+"\n"), 0o600))
		ctx, cancel = context.WithTimeout(t.Context(), 3*tailEvery)
		defer cancel()
		_, err = Tail(ctx, path, offset, func(e Entry) { lines = append(lines, e.UUID) })
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, []string{"n1"}, lines)
	})
}

// TestTurnEndedRecords asks after each line of a live transcript, as a
// consumer that follows one does: the first time the turn is over, its last
// answer has been read.
func TestTurnEndedRecords(t *testing.T) {
	for name, want := range map[string]string{"exec-hooks": "DONE", "tui-rewake": "AWAKE", "interactive-ok": "PONG"} {
		t.Run(name, func(t *testing.T) {
			data, err := claudetest.ReadFile("transcript/" + name + ".jsonl")
			require.NoError(t, err)
			entries, err := ReadTranscript(bytes.NewReader(data))
			require.NoError(t, err)
			for i := range entries {
				if TurnEnded(entries[:i+1]) {
					assert.Equal(t, want, entries[i].Message.Text())

					return
				}
			}
			t.Fatal("the turn never ended")
		})
	}
}

func TestTailLongLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	f, err := os.Create(path)
	require.NoError(t, err)
	defer f.Close()
	first := `{"type":"user","uuid":"u1"}` + "\n"
	_, err = f.WriteString(first)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(int64(len(first))+lineMax+2)) // a line of NULs over the limit

	var got []string
	offset, err := Tail(t.Context(), path, 0, func(e Entry) { got = append(got, e.UUID) })
	require.ErrorIs(t, err, bufio.ErrTooLong)
	assert.Equal(t, []string{"u1"}, got)
	assert.Equal(t, int64(len(first)), offset)

	// A long line under it, over the buffer of the reader.
	long := `{"type":"user","uuid":"` + strings.Repeat("u", 1<<20) + `"}` + "\n"
	require.NoError(t, os.WriteFile(path, []byte(first+long), 0o600))
	got = nil
	ctx, cancel := context.WithTimeout(t.Context(), tailEvery)
	defer cancel()
	_, err = Tail(ctx, path, 0, func(e Entry) { got = append(got, e.UUID) })
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Len(t, got, 2)
	assert.Len(t, got[1], 1<<20)
}
