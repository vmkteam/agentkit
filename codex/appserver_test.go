package codex

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/codex/codextest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serverTypes are the types the messages of the daemon decode into: a
// notification or a request by its method, an answer by "result " and the
// method of its call. A message of a method not here the client hands over
// as it is.
var serverTypes = map[string]reflect.Type{
	NotifyThreadStarted:                 reflect.TypeFor[ThreadStarted](),
	NotifyThreadStatusChanged:           reflect.TypeFor[ThreadStatusChanged](),
	NotifyThreadNameUpdated:             reflect.TypeFor[ThreadNameUpdated](),
	NotifyThreadClosed:                  reflect.TypeFor[ThreadEvent](),
	NotifyTurnStarted:                   reflect.TypeFor[TurnEvent](),
	NotifyTurnCompleted:                 reflect.TypeFor[TurnEvent](),
	NotifyItemStarted:                   reflect.TypeFor[ItemEvent](),
	NotifyItemCompleted:                 reflect.TypeFor[ItemEvent](),
	NotifyTokenUsageUpdated:             reflect.TypeFor[TokenUsageUpdated](),
	NotifyRateLimitsUpdated:             reflect.TypeFor[RateLimitsUpdated](),
	NotifyError:                         reflect.TypeFor[ErrorNotification](),
	NotifyServerRequestResolved:         reflect.TypeFor[ServerRequestResolved](),
	RequestCommandApproval:              reflect.TypeFor[CommandApproval](),
	RequestFileChangeApproval:           reflect.TypeFor[FileChangeApproval](),
	RequestPermissionsApproval:          reflect.TypeFor[PermissionsApproval](),
	RequestElicitation:                  reflect.TypeFor[Elicitation](),
	"result " + MethodInitialize:        reflect.TypeFor[InitializeResult](),
	"result " + MethodThreadStart:       reflect.TypeFor[threadResult](),
	"result " + MethodThreadResume:      reflect.TypeFor[threadResult](),
	"result " + MethodThreadLoadedList:  reflect.TypeFor[loadedList](),
	"result " + MethodThreadTurnsList:   reflect.TypeFor[turnsList](),
	"result " + MethodTurnStart:         reflect.TypeFor[turnResult](),
	"result " + MethodHooksList:         reflect.TypeFor[hooksList](),
	"result " + MethodConfigBatchWrite:  nil,
	"result " + MethodThreadUnsubscribe: nil, // the answers without a result the client reads
	"result " + MethodThreadNameSet:     nil,
	"result " + MethodThreadInjectItems: nil,
	"result " + MethodTurnSteer:         nil,
	"result " + MethodTurnInterrupt:     nil,
}

// session is a record read into the types of the protocol.
type session struct {
	threads   []Thread // of thread/start and thread/resume
	statuses  []ThreadStatus
	names     []string
	closed    []string // the threads of thread/closed
	turns     []Turn   // of turn/completed
	items     []Item   // of item/completed
	errors    []ErrorNotification
	usage     []ThreadTokenUsage
	lastTurns []Turn           // of thread/turns/list
	hookLists [][]HookMetadata // of hooks/list, the hooks of each answer
	requests  map[string][]any
	rpcErrors []*RPCError // the errors the daemon answered with
	methods   []string    // of the notifications, in order
}

// readSession decodes every message of the server in a record into its type:
// a field that does not fit fails, as it would lose what it carries.
func readSession(t *testing.T, wires []codextest.Wire) *session {
	t.Helper()
	s := &session{requests: map[string][]any{}}
	calls := map[string]string{} // the id of a call of the client → its method
	for i, w := range wires {
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *RPCError       `json:"error"`
		}
		require.NoError(t, json.Unmarshal(w.Message, &m), "line %d", i+1)
		if w.From == "client" {
			if m.Method != "" && len(m.ID) > 0 {
				calls[string(m.ID)] = m.Method
			}

			continue
		}

		key, raw := m.Method, m.Params
		switch {
		case m.Error != nil:
			s.rpcErrors = append(s.rpcErrors, m.Error)

			continue
		case m.Method == "":
			key, raw = "result "+calls[string(m.ID)], m.Result
		default:
			s.methods = append(s.methods, m.Method)
		}
		typ, ok := serverTypes[key]
		if !ok || typ == nil {
			continue
		}
		v := reflect.New(typ)
		require.NoError(t, json.Unmarshal(raw, v.Interface()), "line %d: %s", i+1, key)
		s.add(key, v.Elem().Interface())
		if m.Method != "" && len(m.ID) > 0 {
			s.requests[m.Method] = append(s.requests[m.Method], v.Elem().Interface())
		}
	}

	return s
}

func (s *session) add(key string, v any) {
	switch v := v.(type) {
	case threadResult:
		s.threads = append(s.threads, v.Thread)
	case ThreadStatusChanged:
		s.statuses = append(s.statuses, v.Status)
	case ThreadNameUpdated:
		s.names = append(s.names, v.ThreadName)
	case ThreadEvent:
		s.closed = append(s.closed, v.ThreadID)
	case TurnEvent:
		if key == NotifyTurnCompleted {
			s.turns = append(s.turns, v.Turn)
		}
	case ItemEvent:
		if key == NotifyItemCompleted {
			s.items = append(s.items, v.Item)
		}
	case ErrorNotification:
		s.errors = append(s.errors, v)
	case TokenUsageUpdated:
		s.usage = append(s.usage, v.TokenUsage)
	case turnsList:
		s.lastTurns = append(s.lastTurns, v.Data...)
	case hooksList:
		var hooks []HookMetadata
		for _, e := range v.Data {
			hooks = append(hooks, e.Hooks...)
		}
		s.hookLists = append(s.hookLists, hooks)
	}
}

// lastTurn is the one turn of a scenario that ended.
func (s *session) lastTurn(t *testing.T) Turn {
	t.Helper()
	require.Len(t, s.turns, 1)

	return s.turns[0]
}

// itemsOf are the ended items of a kind.
func (s *session) itemsOf(kind string) []Item {
	var out []Item
	for _, it := range s.items {
		if it.Type == kind {
			out = append(out, it)
		}
	}

	return out
}

// appServerScenarios are what each recorded scenario means, whatever release
// recorded it: the live test of the session asserted the same while it
// recorded.
var appServerScenarios = map[string]func(t *testing.T, s *session){
	"turn": func(t *testing.T, s *session) {
		turn := s.lastTurn(t)
		assert.Equal(t, TurnCompleted, turn.Status)
		assert.Contains(t, turn.Text(), "OK")
		require.Len(t, s.lastTurns, 1)
		assert.Equal(t, turn.ID, s.lastTurns[0].ID, "thread/turns/list: the last turn")
		assert.Equal(t, []string{"agentkit live thread"}, s.names)
		require.NotEmpty(t, s.usage)
		last := s.usage[len(s.usage)-1]
		assert.Positive(t, last.Last.TotalTokens)
		assert.Positive(t, last.ModelContextWindow, "the window ContextUsed counts in")
		require.Len(t, s.threads, 1)
		assert.Equal(t, ThreadIdle, s.threads[0].Status.Type)
	},
	"thread": func(t *testing.T, s *session) {
		require.Len(t, s.threads, 1)
		assert.Equal(t, "agentkit live thread", s.threads[0].Name)
		require.Len(t, s.rpcErrors, 3)
		assert.True(t, IsThreadNotFound(s.rpcErrors[0]), "thread/resume of a thread not on disk: %v", s.rpcErrors[0])
		assert.True(t, IsThreadNotFound(s.rpcErrors[1]), "turn/start of a thread not loaded: %v", s.rpcErrors[1])
		assert.False(t, IsThreadNotFound(s.rpcErrors[2]), "an unknown method")
		assert.Equal(t, codeInvalidRequest, s.rpcErrors[2].Code)
	},
	"inject": func(t *testing.T, s *session) {
		assert.Contains(t, s.lastTurn(t).Text(), "AMBER")
	},
	"command-decline": func(t *testing.T, s *session) {
		approvals := s.requests[RequestCommandApproval]
		require.Len(t, approvals, 1)
		assert.Contains(t, approvals[0].(CommandApproval).CommandText(), "touch declined.txt")
		commands := s.itemsOf(ItemCommandExecution)
		require.Len(t, commands, 1)
		assert.Equal(t, ItemDeclined, commands[0].Status)
		assert.Nil(t, commands[0].ExitCode)
		assert.Equal(t, TurnCompleted, s.lastTurn(t).Status, "a decline does not end the turn")
	},
	"command-accept": func(t *testing.T, s *session) {
		require.Len(t, s.requests[RequestCommandApproval], 1)
		commands := s.itemsOf(ItemCommandExecution)
		require.Len(t, commands, 1)
		assert.Equal(t, ItemCompleted, commands[0].Status)
		require.NotNil(t, commands[0].ExitCode)
		assert.Equal(t, 0, *commands[0].ExitCode)
		assert.Equal(t, ToolBash, commands[0].ToolName())
	},
	"command-stdin": func(t *testing.T, s *session) {
		approvals := s.requests[RequestCommandApproval]
		require.GreaterOrEqual(t, len(approvals), 2)
		run, input := approvals[0].(CommandApproval), approvals[1].(CommandApproval)
		assert.Equal(t, CommandRun, run.Kind)
		assert.Empty(t, run.ApprovalID)
		assert.Contains(t, run.Command, "python3 -i")
		assert.Equal(t, CommandStdin, input.Kind)
		assert.NotEmpty(t, input.ApprovalID)
		assert.Equal(t, run.ItemID, input.ItemID)
		assert.Contains(t, input.Command, "print(6*7)", "what is typed is in the command")
		assert.Equal(t, TurnCompleted, s.lastTurn(t).Status)
	},
	"file-change": func(t *testing.T, s *session) {
		require.Len(t, s.requests[RequestFileChangeApproval], 1)
		changes := s.itemsOf(ItemFileChange)
		require.Len(t, changes, 1)
		assert.Equal(t, ItemCompleted, changes[0].Status)
		require.Len(t, changes[0].Paths(), 1)
		assert.Contains(t, changes[0].Paths()[0], "note.txt")
		assert.Equal(t, s.requests[RequestFileChangeApproval][0].(FileChangeApproval).ItemID, changes[0].ID)
	},
	"elicitation": func(t *testing.T, s *session) {
		reqs := s.requests[RequestElicitation]
		require.Len(t, reqs, 1)
		e := reqs[0].(Elicitation)
		assert.True(t, e.IsToolApproval())
		assert.Equal(t, "mcp__live__secret_word", e.ToolName())
		assert.Equal(t, "secret_word", e.Meta.ToolName, "the tool is in _meta")
		calls := s.itemsOf(ItemMCPToolCall)
		require.Len(t, calls, 1)
		assert.Equal(t, e.ToolName(), calls[0].ToolName())
		assert.Equal(t, ItemCompleted, calls[0].Status)
	},
	"bad-model": func(t *testing.T, s *session) {
		turn := s.lastTurn(t)
		assert.Equal(t, TurnFailed, turn.Status)
		require.NotNil(t, turn.Error)
		assert.Equal(t, "modelNotFound", turn.Error.Kind)
		require.Len(t, s.errors, 1)
		assert.False(t, s.errors[0].WillRetry)
		assert.Equal(t, *turn.Error, s.errors[0].Error)
		// The order the test daemon plays back: systemError, error, turn/completed.
		require.GreaterOrEqual(t, len(s.methods), 3)
		assert.Equal(t, []string{NotifyThreadStatusChanged, NotifyError, NotifyTurnCompleted}, s.methods[len(s.methods)-3:])
		assert.Equal(t, ThreadSystemError, s.statuses[len(s.statuses)-1].Type)
	},
	"steer": func(t *testing.T, s *session) {
		turn := s.lastTurn(t)
		assert.Contains(t, turn.Text(), "STEERED")
		users := s.itemsOf(ItemUserMessage)
		require.Len(t, users, 2, "the prompt and the steer, in one turn")
		assert.Contains(t, users[1].UserText(), "STEERED")
	},
	"interrupt": func(t *testing.T, s *session) {
		assert.Equal(t, TurnInterrupted, s.lastTurn(t).Status)
	},
	"subagent": func(t *testing.T, s *session) {
		activity := s.itemsOf(ItemSubAgentActivity)
		require.Len(t, activity, 2)
		assert.Equal(t, []string{SubAgentStarted, SubAgentCompleted}, []string{activity[0].Kind, activity[1].Kind})
		assert.NotEmpty(t, activity[0].AgentThreadID)
		assert.Equal(t, activity[0].AgentThreadID, activity[1].AgentThreadID)
		assert.NotEmpty(t, activity[0].Model, "the start names the model of the subagent")
		// The client of the thread hears the turn of the subagent too: it
		// ends first, as any turn.
		require.Len(t, s.turns, 2)
		assert.Equal(t, TurnCompleted, s.turns[0].Status)
		assert.Contains(t, s.turns[0].Text(), "4")
		assert.Contains(t, s.turns[1].Text(), "DONE")
	},
	"closed": func(t *testing.T, s *session) {
		require.Len(t, s.threads, 2, "thread/start, and thread/resume after the close")
		assert.Equal(t, []string{s.threads[0].ID}, s.closed, "to the client that unsubscribed")
		i := slices.Index(s.methods, NotifyThreadClosed)
		require.Positive(t, i)
		assert.Equal(t, NotifyThreadStatusChanged, s.methods[i-1], "notLoaded before thread/closed")
		assert.Contains(t, s.statuses, ThreadStatus{Type: ThreadNotLoaded})
		require.Len(t, s.rpcErrors, 1)
		assert.True(t, IsThreadNotFound(s.rpcErrors[0]), "turn/start of a closed thread: %v", s.rpcErrors[0])
		assert.Equal(t, s.threads[0].ID, s.threads[1].ID, "a closed thread loads again")
	},
	"permissions": func(t *testing.T, s *session) {
		reqs := s.requests[RequestPermissionsApproval]
		require.Len(t, reqs, 1)
		assert.JSONEq(t, `{"network":{"enabled":true},"fileSystem":null}`, string(reqs[0].(PermissionsApproval).Permissions))
		assert.True(t, slices.ContainsFunc(s.statuses, ThreadStatus.WaitsHuman), "the thread waits on approval")
		for _, it := range s.items {
			assert.Contains(t, []string{ItemUserMessage, ItemReasoning, ItemAgentMessage}, it.Type, "no item for the request")
		}
		assert.Equal(t, TurnCompleted, s.lastTurn(t).Status)
	},
	"trust": func(t *testing.T, s *session) {
		assert.Empty(t, s.rpcErrors)
		require.NotEmpty(t, s.hookLists)
		assert.Empty(t, s.hookLists[0], "a project not trusted lists no hooks")
		statuses := map[string]bool{}
		for _, hooks := range s.hookLists {
			for _, h := range hooks {
				statuses[h.TrustStatus] = true
				assert.True(t, strings.HasPrefix(h.Key, h.SourcePath+":"), h.Key)
				assert.True(t, strings.HasPrefix(h.CurrentHash, "sha256:"), h.CurrentHash)
				assert.Positive(t, h.TimeoutSec)
			}
		}
		assert.Equal(t, map[string]bool{TrustUntrusted: true, TrustTrusted: true, TrustModified: true}, statuses)
	},
}

// TestAppServerRecords reads every message of the daemon in the app-server
// records into the types of the protocol, and checks what
// each scenario means.
func TestAppServerRecords(t *testing.T) {
	files := codextest.Files("appserver")
	require.NotEmpty(t, files)
	for _, file := range files {
		name := strings.TrimSuffix(file, ".jsonl")
		t.Run(name, func(t *testing.T) {
			wires, err := codextest.LoadAppServer(name)
			require.NoError(t, err)
			s := readSession(t, wires)
			check, ok := appServerScenarios[name]
			require.True(t, ok, "no expectations for the scenario %s", name)
			check(t, s)
		})
	}
}
