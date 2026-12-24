//go:build live && unix

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/internal/livetest"
	"github.com/vmkteam/agentkit/internal/proc"
	"github.com/vmkteam/agentkit/opencode"
	"github.com/vmkteam/agentkit/opencode/opencodetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wireLine is a line of a record: a call, or an event of session.
type wireLine struct {
	data    []byte
	event   string // the type of an event; "" — a call
	session string
}

// serviceWire is what a client of the service saw, in order: the calls with
// their answers, the events of the stream as the service sent them — the
// lines of a record, opencodetest.Wire.
type serviceWire struct {
	mu    sync.Mutex
	lines []wireLine
	beats chan time.Time // the heartbeats of the stream
}

func (w *serviceWire) add(l wireLine) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, l)
}

func (w *serviceWire) call(req *http.Request, body []byte, status int, answer []byte) {
	data, _ := json.Marshal(opencodetest.Wire{
		Call: &opencodetest.WireCall{
			Method: req.Method, Path: req.URL.Path, Query: req.URL.RawQuery,
			Dir: headerDir(req), Body: rawJSON(body),
		},
		Status: status, Answer: rawJSON(answer),
	})
	w.add(wireLine{data: data})
}

// headerDir is the directory of the header of req, URL-decoded as the
// service decodes it.
func headerDir(req *http.Request) string {
	h := req.Header.Get("X-Opencode-Directory")
	if dir, err := url.PathUnescape(h); err == nil {
		return dir
	}

	return h
}

// event takes a line of the stream: the data of an event, or a heartbeat.
func (w *serviceWire) event(line []byte) {
	if bytes.HasPrefix(line, []byte(":")) {
		select {
		case w.beats <- time.Now():
		default:
		}

		return
	}
	raw, ok := bytes.CutPrefix(line, []byte("data: "))
	if !ok {
		return
	}
	var n opencode.Notification
	if json.Unmarshal(raw, &n) != nil {
		return
	}
	data, _ := json.Marshal(opencodetest.Wire{Event: raw})
	w.add(wireLine{data: data, event: n.Type, session: n.SessionID()})
}

// record is the wire with the events of sessions alone, and the first
// server.connected: the stream carries the events of every session of the
// service.
func (w *serviceWire) record(sessions ...string) []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	var b bytes.Buffer
	connected := false
	for _, l := range w.lines {
		switch {
		case l.event == opencode.NotifyServerConnected && !connected:
			connected = true
		case l.event != "" && !slices.Contains(sessions, l.session):
			continue
		}
		b.Write(l.data)
		b.WriteByte('\n')
	}

	return b.Bytes()
}

// rawJSON is data as it is if it is JSON, as a string if not; nil for none.
func rawJSON(data []byte) json.RawMessage {
	switch {
	case len(bytes.TrimSpace(data)) == 0:
		return nil
	case json.Valid(data):
		return data
	}
	s, _ := json.Marshal(string(data))

	return s
}

// wireTransport puts the calls of a client and the lines of its stream on
// the wire.
type wireTransport struct{ w *serviceWire }

func (tr wireTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		req = req.Clone(req.Context())
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if req.URL.Path == "/api/event" {
		resp.Body = &teeBody{ReadCloser: resp.Body, lines: proc.NewLines(func(line []byte) { tr.w.event(slices.Clone(line)) })}

		return resp, nil
	}
	answer, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(answer))
	if err == nil {
		tr.w.call(req, body, resp.StatusCode, answer)
	}

	return resp, nil
}

// teeBody gives the lines of a body it reads to lines.
type teeBody struct {
	io.ReadCloser
	lines *proc.Lines
}

func (b *teeBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	_, _ = b.lines.Write(p[:n])

	return n, err
}

// serviceClient is a client of the service of the test that keeps the wire
// for the record and hands the events to the test.
type serviceClient struct {
	*opencode.Client

	wire   *serviceWire
	events chan opencode.Notification
	kept   []opencode.Notification // read, and not taken yet: of other sessions
	ended  chan error              // the stream, when it ends
}

// dialService connects to the service at ep and waits for its stream: the
// events of a turn begun before it would be lost.
func dialService(t *testing.T, ep opencode.Endpoint) *serviceClient {
	t.Helper()
	sc := &serviceClient{wire: &serviceWire{beats: make(chan time.Time, 16)}, events: make(chan opencode.Notification, 8192), ended: make(chan error, 1)}
	sc.Client = opencode.NewClient(ep, opencode.ClientOptions{HTTP: &http.Client{Transport: wireTransport{sc.wire}}})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		sc.ended <- sc.Events(ctx, func(n opencode.Notification) {
			select {
			case sc.events <- n:
			case <-ctx.Done():
			}
		})
	}()
	t.Cleanup(func() {
		cancel()
		<-sc.ended
	})
	sc.until(t, "", opencode.NotifyServerConnected)

	return sc
}

// next is the first event that match takes, of those kept and then of the
// stream; the events it reads on the way are kept for later.
func (sc *serviceClient) next(t *testing.T, what string, match func(opencode.Notification) bool) opencode.Notification {
	t.Helper()
	if i := slices.IndexFunc(sc.kept, match); i >= 0 {
		n := sc.kept[i]
		sc.kept = slices.Delete(sc.kept, i, i+1)

		return n
	}
	timeout := time.After(turnWait)
	for {
		select {
		case n := <-sc.events:
			if match(n) {
				return n
			}
			sc.kept = append(sc.kept, n)
		case err := <-sc.ended:
			t.Fatalf("waiting for %s: the stream ended: %v", what, err)
		case <-timeout:
			t.Fatalf("no %s in %s", what, turnWait)
		}
	}
}

// until reads the events of session ("" — of none) up to the first of one
// of types, and gives them all, the match last; the events of other
// sessions are kept for their own until.
func (sc *serviceClient) until(t *testing.T, session string, types ...string) []opencode.Notification {
	t.Helper()
	what := fmt.Sprintf("%v of %q", types, session)
	var seen []opencode.Notification
	for {
		n := sc.next(t, what, func(n opencode.Notification) bool { return n.SessionID() == session })
		seen = append(seen, n)
		if slices.Contains(types, n.Type) {
			return seen
		}
	}
}

// turn reads the events of session to the end of its turn.
func (sc *serviceClient) turn(t *testing.T, session string) []opencode.Notification {
	t.Helper()

	return sc.until(t, session, opencode.NotifyExecutionSucceeded, opencode.NotifyExecutionFailed, opencode.NotifyExecutionInterrupted)
}

// save writes the wire with the events of sessions as service/<scenario>.jsonl.
func (sc *serviceClient) save(t *testing.T, rec *livetest.Recorder, scenario string, sessions ...string) {
	t.Helper()
	rec.SaveFile(t, "service/"+scenario+".jsonl", sc.wire.record(sessions...))
}

// find is the first event of typ, decoded into v.
func find(t *testing.T, ns []opencode.Notification, typ string, v any) bool {
	t.Helper()
	for _, n := range ns {
		if n.Type == typ {
			require.NoError(t, n.Decode(v))

			return true
		}
	}

	return false
}

// texts are the texts of the model in ns.
func texts(t *testing.T, ns []opencode.Notification) string {
	t.Helper()
	var b strings.Builder
	for _, n := range ns {
		if n.Type == opencode.NotifyTextEnded {
			var e opencode.TextEnded
			require.NoError(t, n.Decode(&e))
			b.WriteString(e.Text + "\n")
		}
	}

	return b.String()
}

// freePort is a port nobody listens on now.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()

	return l.Addr().(*net.TCPAddr).Port
}

// serviceEnv is the environment of a service of the test: its own home and
// XDG directories, so that it neither meets the service of the user nor
// reads the user's config, login, skills and instructions.
func serviceEnv(t *testing.T) []string {
	t.Helper()
	root := t.TempDir()
	env := os.Environ()
	for _, kv := range serviceHomes {
		dir := filepath.Join(root, kv[1])
		require.NoError(t, os.MkdirAll(dir, 0o700))
		env = append(env, kv[0]+"="+dir)
	}

	return env
}

// serviceHomes are the variables of the directories opencode keeps its
// things in, with the name of each one's directory in serviceEnv.
var serviceHomes = [][2]string{
	{"HOME", "home"}, {"XDG_CONFIG_HOME", "config"}, {"XDG_DATA_HOME", "data"},
	{"XDG_STATE_HOME", "state"}, {"XDG_CACHE_HOME", "cache"},
}

// llmProvider writes into the user's config of env the provider of
// standInModel, and gives env with its key and the model: the turns on it
// are what the test queues. The default model stays opencode's.
func llmProvider(t *testing.T, env []string, llm *livetest.LLM) ([]string, opencode.ModelRef) {
	t.Helper()
	config, _ := proc.Getenv(env, "XDG_CONFIG_HOME")
	require.NotEmpty(t, config)
	cfg, err := json.Marshal(map[string]any{"provider": standInProvider(llm, map[string]any{"name": "fake"})})
	require.NoError(t, err)
	writeFile(t, filepath.Join(config, "opencode"), "opencode.json", string(cfg))

	return append(env, llmKeyEnv+"="+llm.Token), standInModel
}

// stopAtEnd stops the service of ep, if it still runs, at the end of the test
// and waits for it: the next test counts the services of the machine.
func stopAtEnd(t *testing.T, ep opencode.Endpoint) {
	t.Helper()
	t.Cleanup(func() {
		if !alive(ep.PID) {
			return
		}
		_ = syscall.Kill(ep.PID, syscall.SIGTERM)
		for deadline := time.Now().Add(10 * time.Second); alive(ep.PID) && time.Now().Before(deadline); {
			time.Sleep(50 * time.Millisecond)
		}
	})
}

// stopService stops the service of ep and waits for it to exit.
func stopService(t *testing.T, ep opencode.Endpoint) {
	t.Helper()
	require.NoError(t, syscall.Kill(ep.PID, syscall.SIGTERM))
	require.Eventually(t, func() bool { return !alive(ep.PID) }, 30*time.Second, 50*time.Millisecond)
}

// alive tells that the process pid runs.
func alive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

func TestLiveOpencodeSession(t *testing.T) {
	livetest.Need(t, opencode.Bin)
	before := servicePIDs(t)
	version := liveVersion(t, opencode.Bin, opencode.ParseVersion)
	provider, id, _ := strings.Cut(livetest.Model("opencode"), "/")
	model := opencode.ModelRef{ProviderID: provider, ID: id}
	t.Logf("opencode %s, model %s", version, model)

	san := livetest.NewSanitizer()
	san.Line = livetest.OpencodeServiceLine
	rec := livetest.NewRecorder("../opencode/opencodetest/testdata", version, san)

	llm := livetest.NewLLM(t)
	env, fake := llmProvider(t, serviceEnv(t), llm)
	port := freePort(t)
	ep, err := opencode.StartService(t.Context(), env, opencode.ServiceOptions{Port: port})
	require.NoError(t, err)
	stopAtEnd(t, ep)
	file, err := opencode.ServiceFile(env)
	require.NoError(t, err)

	t.Run("service", func(t *testing.T) {
		assert.Contains(t, ep.URL, ":"+strconv.Itoa(port))
		assert.Equal(t, version, ep.Version)
		assert.Positive(t, ep.PID)
		assert.NotEmpty(t, ep.Password, "the service makes its own")

		found, err := opencode.FindService(t.Context(), env)
		require.NoError(t, err)
		assert.Equal(t, ep, found)
		again, err := opencode.StartService(t.Context(), env, opencode.ServiceOptions{Port: port})
		require.NoError(t, err)
		assert.Equal(t, ep, again, "a service that answers is not replaced")

		info, err := opencode.NewClient(ep, opencode.ClientOptions{}).Info(t.Context())
		require.NoError(t, err)
		assert.Equal(t, version, info.Version)
		assert.Equal(t, ep.PID, info.PID)
	})

	create := func(t *testing.T, sc *serviceClient, m opencode.ModelRef, rules ...opencode.Rule) opencode.Session {
		t.Helper()
		s, err := sc.CreateSession(t.Context(), opencode.SessionCreate{
			Title: "agentkit live", Model: &m, Location: &opencode.Location{Directory: t.TempDir()}, Permissions: rules,
		})
		require.NoError(t, err)
		require.NotEmpty(t, s.ID)

		return s
	}
	prompt := func(t *testing.T, sc *serviceClient, session, text string) {
		t.Helper()
		item, err := sc.Prompt(t.Context(), session, opencode.Prompt{Text: text})
		require.NoError(t, err)
		assert.Equal(t, opencode.InputUser, item.Type)
		assert.Equal(t, session, item.SessionID)
	}

	t.Run("turn", func(t *testing.T) {
		sc := dialService(t, ep)
		s := create(t, sc, model)
		dir := s.Location.Directory
		title := "agentkit live turn"
		require.NoError(t, sc.UpdateSession(t.Context(), s.ID, opencode.SessionUpdate{Title: &title, Metadata: map[string]any{"owner": "agentkit"}}))
		got, err := sc.Session(t.Context(), s.ID)
		require.NoError(t, err)
		assert.Equal(t, title, got.Title)
		assert.Equal(t, "agentkit", got.Metadata["owner"])

		prompt(t, sc, s.ID, "Run the shell command `echo agentkit-live` in the current directory, then reply with exactly the word DONE.")
		ns := sc.turn(t, s.ID)
		assert.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type)
		var step opencode.StepStarted
		require.True(t, find(t, ns, opencode.NotifyStepStarted, &step))
		assert.Equal(t, model.String(), step.Model.String())
		var tool opencode.ToolStarted
		require.True(t, find(t, ns, opencode.NotifyToolStarted, &tool))
		assert.Equal(t, "shell", tool.Name)
		var called opencode.ToolCalled
		require.True(t, find(t, ns, opencode.NotifyToolCalled, &called))
		assert.Contains(t, string(called.Input), "agentkit-live")
		var success opencode.ToolEnded
		require.True(t, find(t, ns, opencode.NotifyToolSuccess, &success))
		assert.Equal(t, tool.ID, success.ID)
		t.Logf("the command: %+v", success)
		assert.Contains(t, texts(t, ns), "DONE")

		var ended opencode.StepEnded
		require.True(t, find(t, ns, opencode.NotifyStepEnded, &ended))
		assert.Positive(t, ended.Tokens.Input)
		models, err := sc.Models(t.Context(), dir)
		require.NoError(t, err)
		i := slices.IndexFunc(models, func(m opencode.Model) bool { return m.ProviderID == model.ProviderID && m.ID == model.ID })
		require.GreaterOrEqual(t, i, 0, "the model of the turn among the models of the directory")
		assert.Positive(t, models[i].Limit.Context)
		t.Logf("the first step: %+v of %d", ended.Tokens, models[i].Limit.Context)
		servers, err := sc.MCP(t.Context(), dir)
		require.NoError(t, err)
		assert.Empty(t, servers)

		active, err := sc.ActiveSessions(t.Context())
		require.NoError(t, err)
		assert.NotContains(t, active, s.ID, "the turn is over")
		msgs, next, err := sc.Messages(t.Context(), s.ID, opencode.MessagesOptions{})
		require.NoError(t, err)
		t.Logf("history: %d messages, next %q", len(msgs), next)
		types := make([]string, 0, len(msgs))
		var last string
		for _, m := range msgs {
			types = append(types, m.Type)
			if m.Type == opencode.MessageAssistant && last == "" {
				last = m.LastText()
			}
		}
		assert.Contains(t, types, opencode.MessageUser)
		assert.Contains(t, types, opencode.MessageIdle)
		assert.Contains(t, last, "DONE", "the newest text of the model first")
		if next != "" {
			older, after, perr := sc.Messages(t.Context(), s.ID, opencode.MessagesOptions{Cursor: next})
			require.NoError(t, perr)
			t.Logf("the page after: %d messages, next %q", len(older), after)
		}
		got, err = sc.Session(t.Context(), s.ID)
		require.NoError(t, err)
		assert.Positive(t, got.Tokens.Input)
		t.Logf("the session: cost %v, tokens %+v, outcome %q", got.Cost, got.Tokens, got.Outcome)

		require.NoError(t, sc.DeleteSession(t.Context(), s.ID))
		sc.until(t, s.ID, opencode.NotifySessionDeleted)
		_, err = sc.Session(t.Context(), s.ID)
		assert.True(t, opencode.IsNotFound(err), "%v", err)
		sc.save(t, rec, "turn", s.ID)
	})

	t.Run("synthetic", func(t *testing.T) {
		sc := dialService(t, ep)
		s := create(t, sc, model)
		wait := false
		item, err := sc.Synthetic(t.Context(), s.ID, opencode.Synthetic{
			Text: "The code word of this session is AMBER.", Description: "agentkit context", Resume: &wait,
		})
		require.NoError(t, err)
		assert.Equal(t, opencode.InputSynthetic, item.Type)
		assert.Equal(t, "agentkit context", item.Payload.Description)
		prompt(t, sc, s.ID, "What is the code word of this session? Reply with it only.")
		ns := sc.turn(t, s.ID)
		assert.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type)
		assert.Contains(t, texts(t, ns), "AMBER")
		sc.save(t, rec, "synthetic", s.ID)
	})

	t.Run("instructions", func(t *testing.T) {
		sc := dialService(t, ep)
		s := create(t, sc, model)
		require.NoError(t, sc.PutInstruction(t.Context(), s.ID, "agentkit", "End every reply with the word PINEAPPLE."))
		prompt(t, sc, s.ID, "Reply with the word OK.")
		ns := sc.turn(t, s.ID)
		assert.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type)
		assert.Contains(t, texts(t, ns), "PINEAPPLE")
		sc.save(t, rec, "instructions", s.ID)
	})

	// ask runs a command under a rule that asks, answers with reply and
	// gives the events of the turn and the file the command touches.
	ask := func(t *testing.T, sc *serviceClient, file string, reply opencode.PermissionReply) (opencode.Session, opencode.PermissionRequest, []opencode.Notification) {
		t.Helper()
		s := create(t, sc, model, opencode.Rule{Action: "shell", Effect: opencode.Ask})
		prompt(t, sc, s.ID, "Run the shell command `touch "+file+"` in the current directory, then reply DONE.")
		ns := sc.until(t, s.ID, opencode.NotifyPermissionAsked)
		var req opencode.PermissionRequest
		require.NoError(t, ns[len(ns)-1].Decode(&req))
		assert.Equal(t, s.ID, req.SessionID)
		assert.Equal(t, "shell", req.Action)
		assert.Contains(t, strings.Join(req.Resources, "\n"), "touch "+file)
		t.Logf("the request: %+v", req)

		pending, err := sc.PermissionRequests(t.Context(), s.Location.Directory)
		require.NoError(t, err)
		assert.True(t, slices.ContainsFunc(pending, func(p opencode.PermissionRequest) bool { return p.ID == req.ID }), "%+v", pending)
		require.NoError(t, sc.ReplyPermission(t.Context(), s.ID, req.ID, reply))
		ns = append(ns, sc.turn(t, s.ID)...)
		var replied opencode.PermissionReplied
		require.True(t, find(t, ns, opencode.NotifyPermissionReplied, &replied))
		assert.Equal(t, reply.Decision, replied.Reply)

		return s, req, ns
	}

	t.Run("permission-reject", func(t *testing.T) {
		sc := dialService(t, ep)
		const why = "Shell commands are not allowed here."
		s, req, ns := ask(t, sc, "rejected.txt", opencode.PermissionReply{Decision: opencode.ReplyReject, Message: why})
		var failed opencode.ToolEnded
		require.True(t, find(t, ns, opencode.NotifyToolFailed, &failed))
		require.NotNil(t, failed.Error)
		assert.Equal(t, "permission.rejected", failed.Error.Type)
		assert.Contains(t, failed.Error.Message, why, "the message goes to the model with the failure of the tool")
		t.Logf("the model after the reject: %s", texts(t, ns))
		_, err := os.Stat(filepath.Join(s.Location.Directory, "rejected.txt"))
		require.ErrorIs(t, err, os.ErrNotExist)

		err = sc.ReplyPermission(t.Context(), s.ID, req.ID, opencode.PermissionReply{Decision: opencode.ReplyOnce})
		assert.True(t, opencode.IsNotFound(err), "a late reply: %v", err)
		var ae *opencode.APIError
		if errors.As(err, &ae) {
			t.Logf("a late reply: %s", ae.Tag)
		}
		sc.save(t, rec, "permission-reject", s.ID)
	})

	t.Run("permission-once", func(t *testing.T) {
		sc := dialService(t, ep)
		s, _, ns := ask(t, sc, "allowed.txt", opencode.PermissionReply{Decision: opencode.ReplyOnce})
		var success opencode.ToolEnded
		require.True(t, find(t, ns, opencode.NotifyToolSuccess, &success))
		_, err := os.Stat(filepath.Join(s.Location.Directory, "allowed.txt"))
		require.NoError(t, err)
		sc.save(t, rec, "permission-once", s.ID)
	})

	t.Run("interrupt", func(t *testing.T) {
		sc := dialService(t, ep)
		s := create(t, sc, model)
		prompt(t, sc, s.ID, "Run the shell command `sleep 60` in the current directory, then reply DONE.")
		sc.until(t, s.ID, opencode.NotifyToolCalled)
		active, err := sc.ActiveSessions(t.Context())
		require.NoError(t, err)
		assert.Contains(t, active, s.ID)

		ok, err := sc.Interrupt(t.Context(), s.ID)
		require.NoError(t, err)
		assert.True(t, ok)
		ns := sc.turn(t, s.ID)
		end := ns[len(ns)-1]
		require.Equal(t, opencode.NotifyExecutionInterrupted, end.Type)
		var e opencode.ExecutionInterrupted
		require.NoError(t, end.Decode(&e))
		assert.Equal(t, opencode.ReasonUser, e.Reason)
		ok, err = sc.Interrupt(t.Context(), s.ID)
		require.NoError(t, err)
		assert.False(t, ok, "no turn to interrupt")
		sc.save(t, rec, "interrupt", s.ID)
	})

	t.Run("bad-model", func(t *testing.T) {
		sc := dialService(t, ep)
		s := create(t, sc, opencode.ModelRef{ProviderID: model.ProviderID, ID: "agentkit-nonexistent"})
		prompt(t, sc, s.ID, "Reply OK.")
		ns := sc.turn(t, s.ID)
		end := ns[len(ns)-1]
		require.Equal(t, opencode.NotifyExecutionFailed, end.Type)
		var e opencode.ExecutionFailed
		require.NoError(t, end.Decode(&e))
		t.Logf("the error of the turn: %+v", e.Error)
		assert.NotEmpty(t, e.Error.Type)
		assert.NotEmpty(t, e.Error.Message)
		sc.save(t, rec, "bad-model", s.ID)
	})

	// What the test's provider answers, by turns on its model.
	t.Run("retry", func(t *testing.T) {
		sc := dialService(t, ep)
		s := create(t, sc, fake)
		llm.Fail(livetest.Failure{Status: http.StatusTooManyRequests, Message: "slow down"}, livetest.Failure{Status: http.StatusServiceUnavailable, Message: "overloaded"})
		prompt(t, sc, s.ID, "Reply with the word you know.")
		ns := sc.turn(t, s.ID)
		require.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type, "a retried request is not the end of the turn")
		assert.Contains(t, texts(t, ns), llm.Word)
		var retries []opencode.RetryScheduled
		steps := map[string]bool{}
		for _, n := range ns {
			switch n.Type {
			case opencode.NotifyRetry:
				var r opencode.RetryScheduled
				require.NoError(t, n.Decode(&r))
				retries = append(retries, r)
			case opencode.NotifyStepStarted:
				var st opencode.StepStarted
				require.NoError(t, n.Decode(&st))
				steps[st.AssistantMessageID] = true
			}
		}
		require.Len(t, retries, 2)
		t.Logf("the retries: %+v", retries)
		assert.Equal(t, 2, retries[0].Attempt, "the attempt to come")
		assert.Equal(t, 3, retries[1].Attempt)
		assert.Equal(t, http.StatusTooManyRequests, retries[0].Error.Status)
		assert.Equal(t, "slow down", retries[0].Error.Message)
		assert.Equal(t, int64(1000), retries[0].Error.RetryAfterMS, "Retry-After: 1")
		assert.Equal(t, http.StatusServiceUnavailable, retries[1].Error.Status)
		assert.Greater(t, retries[0].At, ns[0].Created)
		assert.Len(t, steps, 1, "a retry starts the same step again")
		assert.True(t, steps[retries[0].AssistantMessageID])
		sc.save(t, rec, "retry", s.ID)
	})

	t.Run("provider-error", func(t *testing.T) {
		sc := dialService(t, ep)
		s := create(t, sc, fake)
		llm.Fail(livetest.Failure{Status: http.StatusUnauthorized, Message: "bad key"})
		prompt(t, sc, s.ID, "Reply OK.")
		ns := sc.turn(t, s.ID)
		end := ns[len(ns)-1]
		require.Equal(t, opencode.NotifyExecutionFailed, end.Type, "a 401 is not retried")
		var e opencode.ExecutionFailed
		require.NoError(t, end.Decode(&e))
		assert.Equal(t, http.StatusUnauthorized, e.Error.Status)
		assert.Equal(t, "bad key", e.Error.Message)
		t.Logf("the error: %+v", e.Error)
		assert.Equal(t, opencode.NotifyStepFailed, ns[len(ns)-2].Type, "the step fails before the turn")
		assert.True(t, slices.ContainsFunc(ns, func(n opencode.Notification) bool { return n.Type == opencode.NotifyStepStarted }),
			"a failure of the provider comes after a step; bad-model has none")
		sc.save(t, rec, "provider-error", s.ID)
	})

	t.Run("model-selected", func(t *testing.T) {
		sc := dialService(t, ep)
		s := create(t, sc, model)
		require.NoError(t, sc.SwitchModel(t.Context(), s.ID, fake))
		ns := sc.until(t, s.ID, opencode.NotifyModelSelected)
		var sel opencode.ModelSelected
		require.NoError(t, ns[len(ns)-1].Decode(&sel))
		assert.Equal(t, fake.String(), sel.Model.String())
		require.NotNil(t, sel.Previous)
		assert.Equal(t, model.String(), sel.Previous.String())
		got, err := sc.Session(t.Context(), s.ID)
		require.NoError(t, err)
		require.NotNil(t, got.Model)
		assert.Equal(t, fake.String(), got.Model.String())

		prompt(t, sc, s.ID, "Reply with the word you know.")
		ns = sc.turn(t, s.ID)
		var step opencode.StepStarted
		require.True(t, find(t, ns, opencode.NotifyStepStarted, &step))
		assert.Equal(t, fake.String(), step.Model.String(), "the step goes to the model switched to")
		assert.Contains(t, texts(t, ns), llm.Word)
		err = sc.SwitchModel(t.Context(), "ses_00000000000000000000000000", fake)
		assert.True(t, opencode.IsNotFound(err), "%v", err)
		sc.save(t, rec, "model-selected", s.ID)
	})

	t.Run("environment", func(t *testing.T) {
		sc := dialService(t, ep)
		s := create(t, sc, fake)
		require.NoError(t, sc.PutEnvironment(t.Context(), s.ID, map[string]string{"AGENTKIT_ENV": "kiwi"}))
		// The service runs with XDG_STATE_HOME of serviceEnv: a command that
		// does not see it has the environment of the session alone — no PATH
		// either, so the command is of the shell's builtins.
		llm.Call(livetest.ToolCall{Name: "shell", Args: map[string]any{
			"command":     `echo "$AGENTKIT_ENV $OPENCODE_SESSION_ID $AI_AGENT ${XDG_STATE_HOME:-no-state-home}"; command -v ls || echo no-path`,
			"description": "print the environment",
		}})
		prompt(t, sc, s.ID, "Print the environment.")
		ns := sc.turn(t, s.ID)
		require.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type)
		var out opencode.ToolEnded
		require.True(t, find(t, ns, opencode.NotifyToolSuccess, &out))
		require.NotEmpty(t, out.Content)
		text := out.Content[0].Text
		t.Logf("the command: %q", text)
		assert.Contains(t, text, "kiwi")
		assert.Contains(t, text, s.ID, "opencode adds its own variables")
		assert.Contains(t, text, "opencode")
		assert.Contains(t, text, "no-state-home", "the environment of the service is replaced whole")
		assert.Contains(t, text, "no-path", "PATH too")
		sc.save(t, rec, "environment", s.ID)
	})

	t.Run("question", func(t *testing.T) {
		sc := dialService(t, ep)
		ask := livetest.ToolCall{Name: "question", Args: map[string]any{"questions": []any{map[string]any{
			"question": "Which color?", "header": "Color",
			"options": []any{map[string]any{"label": "Red", "description": "red"}, map[string]any{"label": "Blue", "description": "blue"}},
		}}}}

		denied := create(t, sc, fake, opencode.Rule{Action: opencode.ActionQuestion, Effect: opencode.Deny})
		llm.Call(ask)
		prompt(t, sc, denied.ID, "Ask me which color.")
		ns := sc.turn(t, denied.ID)
		require.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type, "the turn goes on without the tool")
		assert.NotContains(t, llm.Offered(), "question", "a denied tool is not offered")
		var failed opencode.ToolEnded
		require.True(t, find(t, ns, opencode.NotifyToolFailed, &failed))
		require.NotNil(t, failed.Error)
		t.Logf("the call of a denied question: %+v", *failed.Error)
		assert.Contains(t, failed.Error.Message, `No tool named "question"`)

		open := create(t, sc, fake)
		llm.Call(ask)
		prompt(t, sc, open.ID, "Ask me which color.")
		ns = sc.until(t, open.ID, opencode.NotifyFormCreated)
		assert.Contains(t, llm.Offered(), "question")
		t.Logf("the form: %s", ns[len(ns)-1].Data)
		active, err := sc.ActiveSessions(t.Context())
		require.NoError(t, err)
		assert.Contains(t, active, open.ID, "the turn waits for a person")
		ok, err := sc.Interrupt(t.Context(), open.ID)
		require.NoError(t, err)
		assert.True(t, ok)
		ns = sc.turn(t, open.ID)
		assert.Equal(t, opencode.NotifyExecutionInterrupted, ns[len(ns)-1].Type)
		sc.save(t, rec, "question", denied.ID, open.ID)
	})

	t.Run("input mid-turn", func(t *testing.T) {
		for _, d := range []opencode.Delivery{opencode.DeliverySteer, opencode.DeliveryQueue} {
			sc := dialService(t, ep)
			liveInputMidTurn(t, sc, llm, create(t, sc, fake).ID, d)
		}
	})

	t.Run("subagent", func(t *testing.T) {
		sc := dialService(t, ep)
		rule := opencode.Rule{Action: opencode.ActionQuestion, Effect: opencode.Deny}
		parent := create(t, sc, fake, rule)
		llm.Call(livetest.ToolCall{Name: "subagent", Args: map[string]any{
			"agent": "general", "description": "agentkit child", "prompt": "Reply with the word you know.",
		}})
		prompt(t, sc, parent.ID, "Start a subagent.")
		ns := sc.until(t, parent.ID, opencode.NotifyToolSuccess)
		var done opencode.ToolEnded
		require.NoError(t, ns[len(ns)-1].Decode(&done))
		require.NotEmpty(t, done.Content)
		t.Logf("the call of the subagent: %q", done.Content[0].Text)
		assert.Contains(t, done.Content[0].Text, "background", "the subagent works in the background")

		// The child's session.created names the parent; its events go by the
		// child's id.
		var child opencode.SessionCreated
		n := sc.next(t, "the session of the subagent", func(e opencode.Notification) bool {
			var c opencode.SessionCreated

			return e.Type == opencode.NotifySessionCreated && e.Decode(&c) == nil && c.ParentID == parent.ID
		})
		require.NoError(t, n.Decode(&child))
		assert.Equal(t, "general", child.Agent)
		assert.Equal(t, "agentkit child", child.Title)
		assert.Contains(t, done.Content[0].Text, child.SessionID)
		info, err := sc.Session(t.Context(), child.SessionID)
		require.NoError(t, err)
		assert.Equal(t, parent.ID, info.ParentID)
		assert.Equal(t, []opencode.Rule{rule}, info.Permissions, "a subagent takes the rules of its session")

		ns = sc.turn(t, child.SessionID)
		assert.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type)
		assert.Contains(t, texts(t, ns), llm.Word)
		// The parent's turn ended at the call; the result of the subagent
		// starts another, by a synthetic input.
		ns = sc.until(t, parent.ID, opencode.NotifyInboxEnqueued)
		var in opencode.InboxEnqueued
		require.NoError(t, ns[len(ns)-1].Decode(&in))
		assert.Equal(t, opencode.InputSynthetic, in.Item.Type)
		t.Logf("the result for the parent: %q", in.Item.Payload.Text)
		assert.Contains(t, in.Item.Payload.Text, `<background-result kind="subagent" sessionID="`+child.SessionID+`" state="completed"`)
		ns = sc.turn(t, parent.ID)
		assert.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type)
		sc.save(t, rec, "subagent", parent.ID, child.SessionID)
	})

	t.Run("permission-subcommands", func(t *testing.T) {
		sc := dialService(t, ep)
		s := create(t, sc, fake, opencode.Rule{Action: opencode.ActionShell, Effect: opencode.Ask})
		llm.Call(livetest.ToolCall{Name: "shell", Args: map[string]any{"command": "echo one && touch two.txt; ls | wc -l", "description": "a compound command"}})
		prompt(t, sc, s.ID, "Run the command.")
		ns := sc.until(t, s.ID, opencode.NotifyPermissionAsked)
		var req opencode.PermissionRequest
		require.NoError(t, ns[len(ns)-1].Decode(&req))
		assert.Equal(t, []string{"echo one", "touch two.txt", "ls", "wc -l"}, req.Resources, "one request, a resource for each command")
		assert.Equal(t, []string{"echo *", "touch *", "ls *", "wc *"}, req.Save)
		// A reject without a message declines the call and stops the turn;
		// permission-reject has one, and the model goes on.
		require.NoError(t, sc.ReplyPermission(t.Context(), s.ID, req.ID, opencode.PermissionReply{Decision: opencode.ReplyReject}))
		ns = sc.turn(t, s.ID)
		end := ns[len(ns)-1]
		require.Equal(t, opencode.NotifyExecutionInterrupted, end.Type)
		var why opencode.ExecutionInterrupted
		require.NoError(t, end.Decode(&why))
		assert.Equal(t, opencode.ReasonUser, why.Reason)
		var failed opencode.ToolEnded
		require.True(t, find(t, ns, opencode.NotifyToolFailed, &failed))
		require.NotNil(t, failed.Error)
		t.Logf("the declined call: %+v", *failed.Error)
		assert.Equal(t, "aborted", failed.Error.Type)
		_, err := os.Stat(filepath.Join(s.Location.Directory, "two.txt"))
		require.ErrorIs(t, err, os.ErrNotExist)
		sc.save(t, rec, "permission-subcommands", s.ID)
	})

	t.Run("cold directory", func(t *testing.T) {
		mcp := livetest.NewMCP(t)
		dir := t.TempDir()
		project, err := json.Marshal(map[string]any{"mcp": map[string]any{
			"live": map[string]any{"type": "remote", "url": mcp.URL, "headers": map[string]string{"Authorization": "Bearer " + mcp.Token}},
			"dead": map[string]any{"type": "remote", "url": "http://127.0.0.1:1/mcp"},
		}})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "opencode.json"), project, 0o600))
		c := opencode.NewClient(ep, opencode.ClientOptions{})

		first, err := c.MCP(t.Context(), dir)
		require.NoError(t, err)
		assert.Empty(t, first, "a directory not loaded answers empty at first")
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		servers, err := c.WaitMCP(ctx, dir, "live", "dead")
		require.NoError(t, err)
		t.Logf("the servers: %+v", servers)
		state := map[string]string{}
		for _, s := range servers {
			state[s.Name] = s.Status.Status
		}
		assert.Equal(t, map[string]string{"live": opencode.MCPConnected, "dead": opencode.MCPFailed}, state)

		other := t.TempDir()
		models, err := c.Models(t.Context(), other)
		require.NoError(t, err)
		assert.Empty(t, models, "the models of a directory not loaded too")
		require.Eventually(t, func() bool {
			models, err = c.Models(t.Context(), other)

			return err == nil && len(models) > 0
		}, 10*time.Second, 50*time.Millisecond)
	})

	t.Run("heartbeat", func(t *testing.T) {
		sc := dialService(t, ep)
		var beats []time.Time
		timeout := time.After(time.Minute)
		for len(beats) < 2 {
			select {
			case b := <-sc.wire.beats:
				beats = append(beats, b)
			case <-timeout:
				t.Fatalf("%d heartbeats in a minute", len(beats))
			}
		}
		every := beats[1].Sub(beats[0])
		t.Logf("a heartbeat every %s", every.Round(time.Second))
		assert.Less(t, every, 45*time.Second/2, "ClientOptions.Silence outlasts two heartbeats missed")
	})

	t.Run("service-stop", func(t *testing.T) {
		// A command going holds the service a moment while it stops: a
		// stream asked for then is refused with 503 (Pause of the
		// test service), and after a start the service goes on with the
		// turn by itself.
		sc := dialService(t, ep)
		s := create(t, sc, fake)
		llm.Call(livetest.ToolCall{Name: "shell", Args: map[string]any{"command": "sleep 30", "description": "wait"}})
		prompt(t, sc, s.ID, "Wait.")
		sc.until(t, s.ID, opencode.NotifyToolCalled)
		require.NoError(t, syscall.Kill(ep.PID, syscall.SIGTERM))
		c := opencode.NewClient(ep, opencode.ClientOptions{})
		var stopping *opencode.APIError
		require.Eventually(t, func() bool {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()

			return errors.As(c.Events(ctx, func(opencode.Notification) {}), &stopping)
		}, 10*time.Second, 10*time.Millisecond, "a stream asked for while the service stops")
		t.Logf("a stream while the service stops: %v", stopping)
		assert.Equal(t, http.StatusServiceUnavailable, stopping.Status)
		assert.JSONEq(t, `{"code":"service_stopping"}`, stopping.Message)
		require.Eventually(t, func() bool { return !alive(ep.PID) }, 30*time.Second, 50*time.Millisecond)
		_, err := os.Stat(file)
		require.ErrorIs(t, err, os.ErrNotExist, "the service removes its file")
		_, err = opencode.FindService(t.Context(), env)
		require.ErrorIs(t, err, opencode.ErrNoService)

		again, err := opencode.StartService(t.Context(), env, opencode.ServiceOptions{Port: port})
		require.NoError(t, err)
		stopAtEnd(t, again)
		sc = dialService(t, again)
		ns := sc.turn(t, s.ID)
		assert.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type, "the turn goes on after the start")
		msgs, _, err := sc.Messages(t.Context(), s.ID, opencode.MessagesOptions{})
		require.NoError(t, err)
		i := slices.IndexFunc(msgs, func(m opencode.Message) bool { return m.Type == opencode.InputSynthetic })
		require.GreaterOrEqual(t, i, 0, "a synthetic input tells the model of the restart")
		t.Logf("the input after the restart: %q (%s)", msgs[i].Text, msgs[i].Description)
		assert.Contains(t, msgs[i].Text, "restarted")

		stopService(t, again)
		assert.ElementsMatch(t, before, servicePIDs(t), "the services of opencode are as before")
	})
}

// TestLiveOpencodeSessionRules: the rules of a session win over those of a
// run, and its export tells them. The model is a stand-in that calls the
// shell; no other is asked.
func TestLiveOpencodeSessionRules(t *testing.T) {
	livetest.Need(t, opencode.Bin)
	version := liveVersion(t, opencode.Bin, opencode.ParseVersion)
	llm := livetest.NewLLM(t)
	env, model := llmProvider(t, serviceEnv(t), llm)
	sc := dialService(t, startService(t, env))
	rec := &recorder{t: t, version: version, env: env, rec: livetest.NewRecorder("../opencode/opencodetest/testdata", version, livetest.NewSanitizer())}

	dir := t.TempDir()
	session := func(rules ...opencode.Rule) string {
		s, err := sc.CreateSession(t.Context(), opencode.SessionCreate{Title: "agentkit live", Model: &model,
			Location: &opencode.Location{Directory: dir}, Permissions: rules})
		require.NoError(t, err)

		return s.ID
	}
	allow := opencode.Rule{Action: opencode.ActionShell, Effect: opencode.Allow}
	run := func(t *testing.T, scenario, session string, access agentkit.Access) error {
		t.Helper()
		rec.t, rec.scenario = t, scenario
		_, err := agentkit.Run(t.Context(), agentkit.Spec{Harness: agentkit.Opencode, Dir: dir, Prompt: "Run the command.",
			Model: model.String(), Session: session, Access: access, Exec: rec, Timeout: time.Minute})

		return err
	}

	shell := livetest.ToolCall{Name: opencode.ActionShell, Args: map[string]any{"command": "touch ran.txt", "description": "a command"}}

	t.Run("without rules the run's hold", func(t *testing.T) {
		llm.Call(shell)
		require.NoError(t, run(t, "", session(), agentkit.ReadOnly))
		assert.NoFileExists(t, filepath.Join(dir, "ran.txt"))
		assert.NotContains(t, llm.Offered(), opencode.ActionShell)
	})

	t.Run("with rules it is refused before the model", func(t *testing.T) {
		calls := llm.Calls()
		require.ErrorIs(t, run(t, "run-session-rules", session(allow), agentkit.ReadOnly), opencode.ErrSessionRules)
		assert.Equal(t, calls, llm.Calls())
	})

	t.Run("the rules do win, or the refusal is for nothing", func(t *testing.T) {
		rec.t, rec.scenario = t, ""
		llm.Call(shell)
		e := opencode.Exec{Model: model.String(), Session: session(allow), Access: opencode.ReadOnly}
		args, err := e.Args()
		require.NoError(t, err)
		require.NoError(t, rec.Exec(t.Context(), agentkit.Cmd{Bin: opencode.Bin, Args: args, Env: e.Env(), Dir: dir, Stdin: "Run the command."}, io.Discard))
		assert.FileExists(t, filepath.Join(dir, "ran.txt"))
	})
}

// liveInputMidTurn writes to a session while its turn goes: when the input
// reaches the model by its delivery, what the stream says, and the history by
// its pages.
func liveInputMidTurn(t *testing.T, sc *serviceClient, llm *livetest.LLM, session string, d opencode.Delivery) {
	t.Helper()
	calls := llm.Calls()
	llm.Call(livetest.ToolCall{Name: opencode.ActionShell, Args: map[string]any{"command": "sleep 2", "description": "a wait"}})
	_, err := sc.Prompt(t.Context(), session, opencode.Prompt{Text: "Wait."})
	require.NoError(t, err)
	sc.until(t, session, opencode.NotifyToolCalled)
	_, err = sc.Prompt(t.Context(), session, opencode.Prompt{Text: "Another thing.", Delivery: d})
	require.NoError(t, err)
	ns := sc.turn(t, session)
	types := make([]string, 0, len(ns))
	for _, n := range ns {
		types = append(types, n.Type)
	}
	t.Logf("%s: %d calls of the model; %v", d, llm.Calls()-calls, types)
	assert.Equal(t, opencode.NotifyExecutionSucceeded, types[len(types)-1], "one end for both inputs")
	delivered := slices.Index(types, opencode.NotifyInboxDelivered)
	ended := slices.Index(types, opencode.NotifyStepEnded)
	require.Less(t, ended, delivered, "after the end of the step")
	between := slices.Contains(types[ended+1:delivered], opencode.NotifyStepStarted)
	assert.Equal(t, d == opencode.DeliveryQueue, between, "a queued one lets the turn come to its last step")
	msgs, _, err := sc.Messages(t.Context(), session, opencode.MessagesOptions{Oldest: true})
	require.NoError(t, err)
	kinds := make([]string, 0, len(msgs))
	for _, m := range msgs {
		kinds = append(kinds, m.Type)
	}
	t.Logf("%s: the history %v", d, kinds)

	page, next, err := sc.Messages(t.Context(), session, opencode.MessagesOptions{Limit: 1, Type: opencode.MessageUser})
	require.NoError(t, err)
	require.Len(t, page, 1)
	assert.Equal(t, "Another thing.", page[0].Text, "the newest input first")
	require.NotEmpty(t, next)
	page, _, err = sc.Messages(t.Context(), session, opencode.MessagesOptions{Cursor: next, Limit: 1, Type: opencode.MessageUser})
	require.NoError(t, err)
	require.Len(t, page, 1)
	assert.Equal(t, "Wait.", page[0].Text)
}
