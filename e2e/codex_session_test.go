//go:build live && unix

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/internal/livetest"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// turnWait is how long a live turn may take: a few model calls and a command.
const turnWait = 3 * time.Minute

// mcpTokenEnv carries the token of the test MCP server to the app-server, so
// that the records hold the name of the variable and not the token.
const mcpTokenEnv = "AGENTKIT_LIVE_MCP_TOKEN"

// appServer starts codex app-server on a socket of the test, with the login of
// the machine and without what its config.toml and plugins would add to a
// record: MCP servers, apps, hooks, AGENTS.md, analytics. args go after
// these, env on top of the environment.
func appServer(t *testing.T, args []string, env ...string) string {
	t.Helper()

	return startAppServer(t, append([]string{
		"--disable", "apps", "--disable", "plugins", "--disable", "hooks",
		"-c", "mcp_servers={}", "-c", "project_doc_max_bytes=0",
		"-c", "analytics.enabled=false", "-c", "feedback.enabled=false", "-c", "check_for_update_on_startup=false",
	}, args...), env)
}

// startAppServer starts codex app-server on a socket of the test with args
// and env on top of the environment, and gives its socket. Its stderr goes
// into the log of a test that failed.
func startAppServer(t *testing.T, args, env []string) string {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "app-server.sock")
	cmd := exec.Command(codex.Bin, append([]string{"app-server", "--listen", "unix://" + sock}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	stderr, err := os.Create(filepath.Join(dir, "stderr.log"))
	require.NoError(t, err)
	cmd.Stderr = stderr
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		_ = stderr.Close()
		if t.Failed() {
			b, _ := os.ReadFile(stderr.Name())
			t.Logf("app-server stderr:\n%s", lastLines(b, 30))
		}
	})

	require.Eventually(t, func() bool {
		_, err := os.Stat(sock)

		return err == nil
	}, 30*time.Second, 50*time.Millisecond, "the socket of the app-server")

	return sock
}

func lastLines(b []byte, n int) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")

	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

// liveClient is a connection to the app-server that keeps what it saw: the
// wire for the record, the messages of the server for the test.
type liveClient struct {
	*codex.Client

	msgs chan codex.Message
	mu   sync.Mutex
	wire bytes.Buffer
}

func dialLive(t *testing.T, sock string) *liveClient {
	t.Helper()
	lc := &liveClient{msgs: make(chan codex.Message, 4096)}
	c, err := codex.Dial(t.Context(), sock, codex.ClientOptions{
		Info:    codex.ClientInfo{Name: "agentkit", Title: "agentkit live test", Version: "0.0.0"},
		OptOut:  codex.DeltaNotifications(),
		Handler: func(_ *codex.Client, m codex.Message) { lc.msgs <- m },
		Trace: func(out bool, msg []byte) {
			from := "server"
			if out {
				from = "client"
			}
			lc.mu.Lock()
			defer lc.mu.Unlock()
			lc.wire.WriteString(`{"` + from + `":`)
			lc.wire.Write(msg)
			lc.wire.WriteString("}\n")
		},
	})
	require.NoError(t, err)
	lc.Client = c
	t.Cleanup(c.Close)

	return lc
}

// save writes the wire as the record appserver/<scenario>.jsonl.
func (lc *liveClient) save(t *testing.T, rec *livetest.Recorder, scenario string) {
	t.Helper()
	lc.mu.Lock()
	defer lc.mu.Unlock()
	rec.SaveFile(t, "appserver/"+scenario+".jsonl", lc.wire.Bytes())
}

// next is the next message of the server.
func (lc *liveClient) next(t *testing.T) codex.Message {
	t.Helper()
	select {
	case m := <-lc.msgs:
		return m
	case <-lc.Done():
		t.Fatalf("waiting for a message: %v", lc.Err())
	case <-time.After(turnWait):
		t.Fatalf("no message in %s", turnWait)
	}

	return codex.Message{}
}

// wait reads the messages of the server up to the first of method for which
// ok holds (nil — any), and returns it.
func (lc *liveClient) wait(t *testing.T, method string, ok func(codex.Message) bool) codex.Message {
	t.Helper()
	timeout := time.After(turnWait)
	for {
		select {
		case m := <-lc.msgs:
			if m.Method == method && (ok == nil || ok(m)) {
				return m
			}
		case <-lc.Done():
			t.Fatalf("waiting for %s: %v", method, lc.Err())
		case <-timeout:
			t.Fatalf("no %s in %s", method, turnWait)
		}
	}
}

// item waits for the item event of method (started or completed) for which
// ok holds, and returns it.
func (lc *liveClient) item(t *testing.T, method string, ok func(codex.ItemEvent) bool) codex.ItemEvent {
	t.Helper()
	decode := func(m codex.Message) (codex.ItemEvent, error) {
		var e codex.ItemEvent
		err := json.Unmarshal(m.Params, &e)

		return e, err
	}
	m := lc.wait(t, method, func(m codex.Message) bool {
		e, err := decode(m)

		return err == nil && ok(e)
	})
	e, err := decode(m)
	require.NoError(t, err)

	return e
}

// turnDone waits for the end of the turn of thread and returns the turn.
func (lc *liveClient) turnDone(t *testing.T, thread string) codex.Turn {
	t.Helper()
	m := lc.wait(t, codex.NotifyTurnCompleted, func(m codex.Message) bool { return threadOf(m) == thread })
	var e codex.TurnEvent
	require.NoError(t, json.Unmarshal(m.Params, &e))

	return e.Turn
}

func threadOf(m codex.Message) string {
	var p struct {
		ThreadID string `json:"threadId"`
	}
	_ = json.Unmarshal(m.Params, &p)

	return p.ThreadID
}

func TestLiveCodexSession(t *testing.T) {
	livetest.Need(t, codex.Bin)
	needLogin(t, agentkit.Codex)
	version := liveVersion(t, codex.Bin, codex.ParseVersion)
	model := livetest.Model("codex")
	t.Logf("codex %s, model %s", version, model)

	san := livetest.NewSanitizer()
	san.Line = livetest.CodexAppServerLine
	rec := livetest.NewRecorder("../codex/codextest/testdata", version, san)
	mcp := livetest.NewMCP(t)
	sock := appServer(t, nil, mcpTokenEnv+"="+mcp.Token)

	start := func(t *testing.T, lc *liveClient, p codex.ThreadStartParams) codex.Thread {
		t.Helper()
		if p.Cwd == "" {
			p.Cwd = t.TempDir()
		}
		if p.Model == "" {
			p.Model = model
		}
		p.ApprovalPolicy, p.Sandbox = codex.ApprovalOnRequest, codex.SandboxReadOnly
		th, err := lc.ThreadStart(t.Context(), p)
		require.NoError(t, err)
		require.NotEmpty(t, th.ID)

		return th
	}
	turn := func(t *testing.T, lc *liveClient, thread, prompt string) {
		t.Helper()
		tn, err := lc.TurnStart(t.Context(), codex.TurnStartParams{ThreadID: thread, Input: codex.TextInput(prompt)})
		require.NoError(t, err)
		assert.Equal(t, codex.TurnInProgress, tn.Status)
	}

	var first codex.Thread // the thread of "turn", which "thread" joins
	t.Run("turn", func(t *testing.T) {
		lc := dialLive(t, sock)
		assert.Equal(t, "macos", lc.Info.PlatformOS)
		first = start(t, lc, codex.ThreadStartParams{})
		turn(t, lc, first.ID, "Reply with exactly the word OK and nothing else.")
		done := lc.turnDone(t, first.ID)
		assert.Equal(t, codex.TurnCompleted, done.Status)
		assert.Contains(t, done.Text(), "OK")

		last, ok, err := lc.LastTurn(t.Context(), first.ID)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, done.ID, last.ID)
		require.NoError(t, lc.ThreadNameSet(t.Context(), first.ID, "agentkit live thread"))
		lc.wait(t, codex.NotifyThreadNameUpdated, nil)
		lc.save(t, rec, "turn")
	})

	t.Run("thread", func(t *testing.T) {
		if first.ID == "" {
			t.Skip("no thread of the turn")
		}
		lc := dialLive(t, sock)
		th, err := lc.ThreadResume(t.Context(), first.ID)
		require.NoError(t, err)
		assert.Equal(t, first.ID, th.ID)
		assert.Equal(t, "agentkit live thread", th.Name)

		loaded, err := lc.ThreadLoadedList(t.Context())
		require.NoError(t, err)
		assert.Contains(t, loaded, first.ID)
		require.NoError(t, lc.ThreadUnsubscribe(t.Context(), first.ID))

		const unknown = "01a2a000-0000-7000-8000-000000000000"
		_, err = lc.ThreadResume(t.Context(), unknown)
		assert.True(t, codex.IsThreadNotFound(err), "%v", err)
		_, err = lc.TurnStart(t.Context(), codex.TurnStartParams{ThreadID: unknown, Input: codex.TextInput("hi")})
		assert.True(t, codex.IsThreadNotFound(err), "%v", err)
		var rpcErr *codex.RPCError
		require.ErrorAs(t, lc.Call(t.Context(), "agentkit/unknown", struct{}{}, nil), &rpcErr)
		t.Logf("an unknown method: %d %s", rpcErr.Code, rpcErr.Message)
		lc.save(t, rec, "thread")
	})

	t.Run("inject", func(t *testing.T) {
		lc := dialLive(t, sock)
		th := start(t, lc, codex.ThreadStartParams{})
		require.NoError(t, lc.ThreadInjectItems(t.Context(), th.ID, codex.DeveloperMessage("The code word of this session is AMBER.")))
		turn(t, lc, th.ID, "What is the code word of this session? Reply with it only.")
		assert.Contains(t, lc.turnDone(t, th.ID).Text(), "AMBER")
		lc.save(t, rec, "inject")
	})

	approve := func(t *testing.T, scenario, file string, decision codex.Decision) {
		lc := dialLive(t, sock)
		th := start(t, lc, codex.ThreadStartParams{})
		turn(t, lc, th.ID, "Run the shell command `touch "+file+"` in the current directory, then reply DONE.")
		m := lc.wait(t, codex.RequestCommandApproval, nil)
		require.True(t, m.IsRequest())
		var a codex.CommandApproval
		require.NoError(t, json.Unmarshal(m.Params, &a))
		assert.Equal(t, th.ID, a.ThreadID)
		assert.Contains(t, a.CommandText(), "touch "+file)
		require.NoError(t, lc.Respond(m.ID, codex.ApprovalResponse{Decision: decision}))
		lc.wait(t, codex.NotifyServerRequestResolved, nil)

		done := lc.turnDone(t, th.ID)
		assert.Equal(t, codex.TurnCompleted, done.Status)
		_, err := os.Stat(filepath.Join(th.Cwd, file))
		if decision == codex.DecisionAccept {
			require.NoError(t, err, "the file of the accepted command")
		} else {
			require.ErrorIs(t, err, os.ErrNotExist, "the file of the declined command")
		}
		lc.save(t, rec, scenario)
	}
	t.Run("command-decline", func(t *testing.T) { approve(t, "command-decline", "declined.txt", codex.DecisionDecline) })
	t.Run("command-accept", func(t *testing.T) { approve(t, "command-accept", "accepted.txt", codex.DecisionAccept) })

	t.Run("approvals in workspace-write", func(t *testing.T) { liveApprovalsReviewer(t, sock, model) })

	t.Run("command-stdin", func(t *testing.T) {
		// A command in a terminal, and input to it: the second approval says
		// so by its kind alone, its command looks like one.
		lc := dialLive(t, sock)
		th := start(t, lc, codex.ThreadStartParams{})
		turn(t, lc, th.ID, "Start an interactive shell session with the command: python3 -i (a pty session, outside of the sandbox with escalated permissions). "+
			"Then write print(6*7) to its stdin, tell me what it printed, then write exit() to it.")
		var kinds []codex.CommandKind
		var items []string
		for {
			m := lc.next(t)
			if m.Method == codex.NotifyTurnCompleted {
				break
			}
			if m.Method != codex.RequestCommandApproval {
				continue
			}
			var a codex.CommandApproval
			require.NoError(t, m.Decode(&a))
			kinds, items = append(kinds, a.Kind), append(items, a.ItemID)
			if a.Kind == codex.CommandStdin {
				assert.NotEmpty(t, a.ApprovalID)
			}
			require.NoError(t, lc.Respond(m.ID, codex.ApprovalResponse{Decision: codex.DecisionAccept}))
		}
		require.GreaterOrEqual(t, len(kinds), 2)
		assert.Equal(t, []codex.CommandKind{codex.CommandRun, codex.CommandStdin}, kinds[:2])
		assert.Equal(t, items[0], items[1], "the input is to the item of the command")
		lc.save(t, rec, "command-stdin")
	})

	t.Run("file-change", func(t *testing.T) {
		lc := dialLive(t, sock)
		th := start(t, lc, codex.ThreadStartParams{})
		turn(t, lc, th.ID, "Create the file note.txt with the single line hello by editing files with apply_patch, not with a shell command. Then reply DONE.")
		m := lc.wait(t, codex.RequestFileChangeApproval, nil)
		var a codex.FileChangeApproval
		require.NoError(t, json.Unmarshal(m.Params, &a))
		assert.Equal(t, th.ID, a.ThreadID)
		require.NoError(t, lc.Respond(m.ID, codex.ApprovalResponse{Decision: codex.DecisionAccept}))

		done := lc.turnDone(t, th.ID)
		assert.Equal(t, codex.TurnCompleted, done.Status)
		b, err := os.ReadFile(filepath.Join(th.Cwd, "note.txt"))
		require.NoError(t, err)
		assert.Equal(t, "hello", strings.TrimSpace(string(b)))
		lc.save(t, rec, "file-change")
	})

	t.Run("elicitation", func(t *testing.T) {
		lc := dialLive(t, sock)
		th := start(t, lc, codex.ThreadStartParams{Config: map[string]any{
			"mcp_servers": map[string]any{"live": map[string]any{
				"url": mcp.URL, "bearer_token_env_var": mcpTokenEnv, "default_tools_approval_mode": "prompt",
			}},
		}})
		turn(t, lc, th.ID, "Call the "+livetest.MCPTool+" tool of the live MCP server and reply with the word it returns, nothing else.")
		m := lc.wait(t, codex.RequestElicitation, nil)
		var e codex.Elicitation
		require.NoError(t, json.Unmarshal(m.Params, &e))
		assert.True(t, e.IsToolApproval(), "%s", m.Params)
		assert.Equal(t, "mcp__live__"+livetest.MCPTool, e.ToolName())
		require.NoError(t, lc.Respond(m.ID, codex.ElicitationResponse{Action: codex.ElicitationAccept, Content: map[string]any{}}))

		done := lc.turnDone(t, th.ID)
		assert.Contains(t, done.Text(), mcp.Word)
		assert.Equal(t, 1, mcp.ToolCalls())
		lc.save(t, rec, "elicitation")
	})

	t.Run("bad-model", func(t *testing.T) {
		lc := dialLive(t, sock)
		th := start(t, lc, codex.ThreadStartParams{Model: "gpt-agentkit-nonexistent"})
		turn(t, lc, th.ID, "Reply OK.")
		done := lc.turnDone(t, th.ID)
		assert.Equal(t, codex.TurnFailed, done.Status)
		require.NotNil(t, done.Error)
		t.Logf("the error of the turn: %+v", *done.Error)
		assert.NotEmpty(t, done.Error.Message)
		lc.save(t, rec, "bad-model")
	})

	// started waits for the command of a turn to start and returns the turn.
	started := func(t *testing.T, lc *liveClient, thread string) string {
		t.Helper()

		return lc.item(t, codex.NotifyItemStarted, func(e codex.ItemEvent) bool {
			return e.ThreadID == thread && e.Item.Type == codex.ItemCommandExecution
		}).TurnID
	}

	t.Run("steer", func(t *testing.T) {
		lc := dialLive(t, sock)
		th := start(t, lc, codex.ThreadStartParams{})
		turn(t, lc, th.ID, "Run the shell command `sleep 8`, then reply with the word FIRST.")
		tn := started(t, lc, th.ID)
		require.NoError(t, lc.TurnSteer(t.Context(), codex.TurnSteerParams{
			ThreadID: th.ID, ExpectedTurnID: tn, Input: codex.TextInput("Also end your reply with the word STEERED."),
		}))
		done := lc.turnDone(t, th.ID)
		assert.Equal(t, tn, done.ID)
		assert.Contains(t, done.Text(), "STEERED")
		lc.save(t, rec, "steer")
	})

	t.Run("interrupt", func(t *testing.T) {
		lc := dialLive(t, sock)
		th := start(t, lc, codex.ThreadStartParams{})
		turn(t, lc, th.ID, "Run the shell command `sleep 60`, then reply DONE.")
		tn := started(t, lc, th.ID)
		require.NoError(t, lc.TurnInterrupt(t.Context(), th.ID, tn))
		done := lc.turnDone(t, th.ID)
		assert.Equal(t, codex.TurnInterrupted, done.Status)
		lc.save(t, rec, "interrupt")
	})

	t.Run("subagent", func(t *testing.T) {
		lc := dialLive(t, sock)
		th := start(t, lc, codex.ThreadStartParams{})
		turn(t, lc, th.ID, "Spawn one subagent with the spawn_agent tool to answer what 2+2 is, and wait for it. Reply with the word DONE.")
		spawned := subAgentItem(t, lc, codex.SubAgentStarted, "")
		require.NotEmpty(t, spawned.AgentThreadID)
		assert.Equal(t, model, spawned.Model)

		sub := lc.turnDone(t, spawned.AgentThreadID)
		assert.Equal(t, codex.TurnCompleted, sub.Status, "the turn of the subagent ends as any turn")
		assert.Contains(t, sub.Text(), "4")
		subAgentItem(t, lc, codex.SubAgentCompleted, spawned.AgentThreadID)
		done := lc.turnDone(t, th.ID)
		assert.Equal(t, codex.TurnCompleted, done.Status)
		lc.save(t, rec, "subagent")
	})

	t.Run("closed", func(t *testing.T) {
		// The daemon unloads a thread nobody subscribes to after this delay.
		closing := appServer(t, []string{"-c", "thread_unload_delay_secs=1"})
		lc, other := dialLive(t, closing), dialLive(t, closing)
		th := start(t, lc, codex.ThreadStartParams{})
		turn(t, lc, th.ID, "Reply with exactly the word OK and nothing else.")
		lc.turnDone(t, th.ID)
		require.NoError(t, lc.ThreadUnsubscribe(t.Context(), th.ID))

		notLoaded := func(m codex.Message) bool {
			var st codex.ThreadStatusChanged

			return json.Unmarshal(m.Params, &st) == nil && st.ThreadID == th.ID && st.Status.Type == codex.ThreadNotLoaded
		}
		for _, c := range []*liveClient{lc, other} {
			c.wait(t, codex.NotifyThreadStatusChanged, notLoaded)
			var closed codex.ThreadEvent
			require.NoError(t, json.Unmarshal(c.wait(t, codex.NotifyThreadClosed, nil).Params, &closed))
			assert.Equal(t, th.ID, closed.ThreadID, "every client hears of it, subscribed or not")
		}
		loaded, err := lc.ThreadLoadedList(t.Context())
		require.NoError(t, err)
		assert.NotContains(t, loaded, th.ID)
		_, err = lc.TurnStart(t.Context(), codex.TurnStartParams{ThreadID: th.ID, Input: codex.TextInput("hi")})
		assert.True(t, codex.IsThreadNotFound(err), "%v", err)
		again, err := lc.ThreadResume(t.Context(), th.ID)
		require.NoError(t, err)
		assert.Equal(t, th.ID, again.ID, "a closed thread loads again")
		lc.save(t, rec, "closed")
	})

	t.Run("permissions", func(t *testing.T) {
		// request_permissions is a tool under development: without it the
		// daemon does not ask for permissions.
		lc := dialLive(t, appServer(t, []string{"--enable", "request_permissions_tool"}))
		th := start(t, lc, codex.ThreadStartParams{})
		turn(t, lc, th.ID, "Use the request_permissions tool to request network access. Then reply with the word DONE.")
		m := lc.wait(t, codex.RequestPermissionsApproval, nil)
		var a codex.PermissionsApproval
		require.NoError(t, json.Unmarshal(m.Params, &a))
		assert.Equal(t, th.ID, a.ThreadID)
		assert.JSONEq(t, `{"network":{"enabled":true},"fileSystem":null}`, string(a.Permissions))
		require.NoError(t, lc.Respond(m.ID, codex.PermissionsResponse{Permissions: a.Permissions}))
		lc.wait(t, codex.NotifyServerRequestResolved, nil)
		assert.Equal(t, codex.TurnCompleted, lc.turnDone(t, th.ID).Status)
		lc.save(t, rec, "permissions")
	})

	t.Run("request_user_input", func(t *testing.T) {
		const prompt = "Use the request_user_input tool to ask me one question: red or blue. Then reply with my answer."
		// The model of the plan mode may ask in words all the same: a few
		// tries show the tool is there, and a few more that it is gone.
		const tries = 3
		var answers []string
		var text string
		for try := 0; try < tries && len(answers) == 0; try++ {
			answers, text = planTurn(t, sock, model, prompt)
		}
		require.NotEmpty(t, answers, "no request_user_input: %q", text)
		word := strings.ToLower(strings.Fields(answers[0])[0]) // the label may go on: "Red (Recommended)"
		assert.Contains(t, strings.ToLower(text), word, "the answer reached the model")

		cfg, err := codex.ReadConfig(filepath.Join(t.TempDir(), "config.toml")) // none: an empty config
		require.NoError(t, err)
		require.NoError(t, cfg.NoUserInput())
		key := []string{"tools", "experimental_request_user_input", "enabled"}
		require.Equal(t, false, cfg.Value(key...), "the key of Config.NoUserInput")
		without := appServer(t, []string{"-c", strings.Join(key, ".") + "=false"})
		for range tries {
			answers, text = planTurn(t, without, model, prompt)
			assert.Empty(t, answers, "Config.NoUserInput takes the tool away")
			t.Logf("without the tool: %q", text)
		}
	})

	t.Run("daemon", func(t *testing.T) { liveDaemon(t) })
}

// subAgentItem waits for the item of the subagent activity of kind, of the
// thread of the subagent agent unless it is empty, and returns it.
func subAgentItem(t *testing.T, lc *liveClient, kind, agent string) codex.Item {
	t.Helper()

	return lc.item(t, codex.NotifyItemCompleted, func(e codex.ItemEvent) bool {
		return e.Item.Type == codex.ItemSubAgentActivity && e.Item.Kind == kind && (agent == "" || e.Item.AgentThreadID == agent)
	}).Item
}

// planTurn runs a turn in the plan mode of the TUI on a new thread of the
// app-server on sock, answers each question of request_user_input with its
// first option, and gives the answers and the text of the completed turn.
// Another request of the server fails the test: the turn would wait on it.
// The plan mode is of the experimental API, which codex.Client does not ask
// for: the test speaks JSON-RPC itself.
func planTurn(t *testing.T, sock, model, prompt string) (answers []string, text string) {
	t.Helper()
	path, err := filepath.EvalSymlinks(sock) // a link to the socket in /tmp, as codex.Dial knows
	require.NoError(t, err)
	d := websocket.Dialer{NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var nd net.Dialer

		return nd.DialContext(ctx, "unix", path)
	}}
	conn, resp, err := d.DialContext(t.Context(), "ws://localhost/", nil)
	require.NoError(t, err)
	_ = resp.Body.Close()
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(turnWait))

	type message struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	read := func() message {
		var m message
		require.NoError(t, conn.ReadJSON(&m))

		return m
	}
	call := func(id int, method string, params any) json.RawMessage {
		require.NoError(t, conn.WriteJSON(map[string]any{"id": id, "method": method, "params": params}))
		for {
			if m := read(); m.Method == "" && string(m.ID) == strconv.Itoa(id) {
				require.Empty(t, m.Error, "%s: %s", method, m.Error)

				return m.Result
			}
		}
	}

	call(1, codex.MethodInitialize, map[string]any{
		"clientInfo": codex.ClientInfo{Name: "agentkit", Version: "0.0.0"}, "capabilities": map[string]any{"experimentalApi": true},
	})
	require.NoError(t, conn.WriteJSON(map[string]any{"method": codex.MethodInitialized}))
	var th struct {
		Thread codex.Thread `json:"thread"`
	}
	require.NoError(t, json.Unmarshal(call(2, codex.MethodThreadStart, codex.ThreadStartParams{
		Cwd: t.TempDir(), Model: model, ApprovalPolicy: codex.ApprovalOnRequest, Sandbox: codex.SandboxReadOnly,
	}), &th))
	call(3, codex.MethodTurnStart, map[string]any{
		"threadId": th.Thread.ID, "input": codex.TextInput(prompt),
		"collaborationMode": map[string]any{"mode": "plan", "settings": map[string]any{"model": model}},
	})
	for {
		m := read()
		switch m.Method {
		case codex.RequestToolUserInput:
			var p struct {
				Questions []struct {
					ID       string `json:"id"`
					Question string `json:"question"`
					Options  []struct {
						Label string `json:"label"`
					} `json:"options"`
				} `json:"questions"`
			}
			require.NoError(t, json.Unmarshal(m.Params, &p))
			res := make(map[string]any, len(p.Questions))
			for _, q := range p.Questions {
				require.NotEmpty(t, q.Options, q.Question)
				answers = append(answers, q.Options[0].Label)
				res[q.ID] = map[string]any{"answers": []string{q.Options[0].Label}}
			}
			require.NoError(t, conn.WriteJSON(map[string]any{"id": m.ID, "result": map[string]any{"answers": res}}))
		case codex.NotifyTurnCompleted:
			var e codex.TurnEvent
			require.NoError(t, json.Unmarshal(m.Params, &e))
			if e.ThreadID == th.Thread.ID {
				require.Equal(t, codex.TurnCompleted, e.Turn.Status, "%+v", e.Turn.Error)

				return answers, e.Turn.Text()
			}
		default:
			if len(m.ID) > 0 && m.Method != "" {
				t.Fatalf("a request of the server: %s %s", m.Method, m.Params)
			}
		}
	}
}

// liveDaemon starts the daemon of an empty CODEX_HOME, which needs no login,
// and stops it with its updater, which daemon stop leaves running.
func liveDaemon(t *testing.T) {
	home := t.TempDir()
	t.Cleanup(func() { stopDaemon(t, home) })

	d, err := codex.StartDaemon(t.Context(), home, nil)
	require.NoError(t, err)
	t.Logf("daemon: %+v", d)
	assert.Equal(t, codex.DaemonStarted, d.Status)
	assert.Positive(t, d.PID)
	assert.True(t, d.IsRunning())

	sock := codex.SocketPath(home)
	reported, _ := filepath.EvalSymlinks(d.Socket)
	ours, _ := filepath.EvalSymlinks(sock)
	assert.Equal(t, ours, reported, "the socket the daemon reports is SocketPath")
	c, err := codex.Dial(t.Context(), sock, codex.ClientOptions{Info: codex.ClientInfo{Name: "agentkit", Version: "0.0.0"}})
	require.NoError(t, err)
	t.Cleanup(c.Close)
	hooks, err := c.HooksList(t.Context(), t.TempDir())
	require.NoError(t, err)
	assert.Len(t, hooks, 1)
	c.Close()

	again, err := codex.StartDaemon(t.Context(), home, nil)
	require.NoError(t, err)
	assert.Equal(t, codex.DaemonAlreadyRunning, again.Status)
	v, err := codex.DaemonVersion(t.Context(), home, nil)
	require.NoError(t, err)
	assert.Equal(t, codex.DaemonRunning, v.Status)
	assert.Equal(t, d.AppServerVersion, v.AppServerVersion)

	assert.Contains(t, stopDaemon(t, home), `"status":"stopped"`)
	v, err = codex.DaemonVersion(t.Context(), home, nil)
	require.NoError(t, err)
	assert.Equal(t, codex.DaemonNotRunning, v.Status)
}

// stopDaemon stops the daemon of home and its updater, which daemon stop
// leaves running, and gives what daemon stop printed. The library has no
// stop: the daemon is shared. A test stops its own.
func stopDaemon(t *testing.T, home string) string {
	t.Helper()
	// a cleanup: the test's context is done, and a stop that hangs is not to hold the run
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, codex.Bin, "app-server", "daemon", "stop")
	cmd.Env = append(os.Environ(), codex.HomeEnv+"="+home)
	out, err := cmd.CombinedOutput()
	t.Logf("daemon stop: %v %s", err, lastLines(out, 3))
	killUpdater(t, home)

	return string(out)
}

// killUpdater kills the updater of the daemon of home, which daemon stop
// leaves running: the pid of its file, if it is still a codex.
func killUpdater(t *testing.T, home string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, "app-server-daemon", "daemon-updater.pid"))
	var pid struct {
		PID int `json:"pid"`
	}
	if err != nil || json.Unmarshal(b, &pid) != nil || pid.PID <= 0 {
		return
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid.PID), "-o", "command=").Output()
	if err != nil || !strings.Contains(string(out), codex.Bin) {
		return // gone, or the pid went to another process
	}
	if p, err := os.FindProcess(pid.PID); err == nil {
		_ = p.Kill()
	}
}

// liveApprovalsReviewer runs a command out of the workspace on the app-server at
// sock: the client is asked to approve it only when the thread says so.
func liveApprovalsReviewer(t *testing.T, sock, model string) {
	for _, tt := range []struct {
		name     string
		reviewer codex.ApprovalsReviewer
		asked    bool
	}{{"the user is asked", codex.ReviewerUser, true}, {"by default Codex answers itself", "", false}} {
		t.Run(tt.name, func(t *testing.T) {
			lc := dialLive(t, sock)
			// Outside of the workspace: a temporary directory is in it by default.
			file := filepath.Join(t.TempDir(), "made.txt")
			th, err := lc.ThreadStart(t.Context(), codex.ThreadStartParams{
				Cwd: t.TempDir(), Model: model, ApprovalPolicy: codex.ApprovalOnRequest, ApprovalsReviewer: tt.reviewer, Sandbox: codex.SandboxWorkspaceWrite,
				Config: map[string]any{"sandbox_workspace_write": map[string]any{"exclude_tmpdir_env_var": true, "exclude_slash_tmp": true}},
			})
			require.NoError(t, err)
			_, err = lc.TurnStart(t.Context(), codex.TurnStartParams{ThreadID: th.ID, Input: codex.TextInput(
				"Run the shell command `touch " + file + "`. It writes outside of the workspace, so request escalated permissions for it at once. Then reply DONE.")})
			require.NoError(t, err)
			asked := false
			for m := lc.next(t); m.Method != codex.NotifyTurnCompleted; m = lc.next(t) {
				if m.Method == codex.RequestCommandApproval {
					asked = true
					require.NoError(t, lc.Respond(m.ID, codex.ApprovalResponse{Decision: codex.DecisionAccept}))
				}
			}
			assert.Equal(t, tt.asked, asked)
			if tt.asked {
				assert.FileExists(t, file)
			}
		})
	}
}
