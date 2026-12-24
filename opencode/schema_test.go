package opencode

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/internal/schema"
	"github.com/vmkteam/agentkit/opencode/opencodetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "take the OpenAPI document of the service from the installed opencode")

// protocolTypes are the types of the API of the service by the name of their
// schema; a type of several schemas fits their union, the names joined by
// commas. The bodies of requests are inline in their operations: the update
// puts each in the components as <operationId>.body (requestBodies).
var protocolTypes = map[string]any{
	"ServerInfo":         ServerInfo{},
	"Session.Info":       Session{},
	"Model.Ref":          ModelRef{},
	"Location.PublicRef": Location{},
	"Permission.Rule":    Rule{},
	"Session.Inbox.User,Session.Inbox.Synthetic":       InboxItem{},
	"Session.Inbox.Item":                               InboxEntry{},
	"Session.Message.Info":                             Message{},
	"SessionMessagesResponse":                          messagesPage{},
	"Permission.Request":                               PermissionRequest{},
	"Model.Info":                                       Model{},
	"Mcp.Server":                                       MCPServerState{},
	"Skill.Info":                                       Skill{},
	"SessionInterruptResponse":                         interrupted{},
	"TokenUsage.Info":                                  Tokens{},
	"Session.StructuredError":                          Error{},
	"session.create.body":                              SessionCreate{},
	"session.update.body":                              SessionUpdate{},
	"session.prompt.body":                              Prompt{},
	"session.synthetic.body":                           Synthetic{},
	"session.permission.reply.body":                    PermissionReply{},
	"session.switchModel.body":                         switchModel{},
	"session.environment.body":                         environment{},
	"experimental.session.instructions.entry.put.body": instructionEntry{},
}

// requestBodies are the operations whose bodies the types write.
var requestBodies = []string{
	"session.create", "session.update", "session.prompt", "session.synthetic", "session.permission.reply",
	"session.switchModel", "session.environment", "experimental.session.instructions.entry.put",
}

// eventData wraps the data of an event, to check it against the schema of
// the whole event.
type eventData[T any] struct {
	Type string `json:"type"`
	Data T      `json:"data"`
}

// formCreated is what Notification.SessionID reads of form.created.
type formCreated struct {
	Form SessionRef `json:"form"`
}

// eventTypes are the data of the events by the events that carry them: one
// type of several events fits their union.
var eventTypes = []struct {
	events []string
	data   any
}{
	{[]string{NotifySessionCreated}, eventData[SessionCreated]{}},
	{[]string{NotifySessionDeleted, NotifyExecutionStarted, NotifyExecutionSucceeded, NotifyIdle}, eventData[SessionRef]{}},
	{[]string{NotifyModelSelected}, eventData[ModelSelected]{}},
	{[]string{NotifyExecutionFailed}, eventData[ExecutionFailed]{}},
	{[]string{NotifyExecutionInterrupted}, eventData[ExecutionInterrupted]{}},
	{[]string{NotifyStepStarted}, eventData[StepStarted]{}},
	{[]string{NotifyStepEnded}, eventData[StepEnded]{}},
	{[]string{NotifyUsageUpdated}, eventData[UsageUpdated]{}},
	{[]string{NotifyStepFailed, NotifyFormReplied, NotifyFormCancelled}, eventData[SessionRef]{}},
	{[]string{NotifyFormCreated}, eventData[formCreated]{}},
	{[]string{NotifyTextEnded}, eventData[TextEnded]{}},
	{[]string{NotifyRetry}, eventData[RetryScheduled]{}},
	{[]string{NotifyToolStarted}, eventData[ToolStarted]{}},
	{[]string{NotifyToolCalled}, eventData[ToolCalled]{}},
	{[]string{NotifyToolSuccess, NotifyToolFailed}, eventData[ToolEnded]{}},
	{[]string{NotifyInboxEnqueued}, eventData[InboxEnqueued]{}},
	{[]string{NotifyInboxDelivered}, eventData[InboxDelivered]{}},
	{[]string{NotifyPermissionAsked}, eventData[PermissionRequest]{}},
	{[]string{NotifyPermissionReplied}, eventData[PermissionReplied]{}},
}

// eventUnion is the schema of the data of an event of the stream: the union
// of the events, each named by its type.
const eventUnion = "V2Event"

// schemaFile is the file of a release: the subset of the OpenAPI document of
// the service the types use, with the types of the events of the stream.
const schemaFile = "openapi.json"

// subset is the file of a release: the schemas the types use and the
// schemas of the events of the stream by their type.
type subset struct {
	Events map[string]string `json:"events"`
}

func TestSchema(t *testing.T) {
	var data []byte
	var err error
	if *update {
		data = updateSchema(t) // the embedded copy is of the build, before the update
	} else {
		data, err = opencodetest.ReadFile(schemaFile)
		require.NoError(t, err)
	}
	b, err := schema.LoadOpenAPI(data)
	require.NoError(t, err)

	for names, v := range protocolTypes {
		t.Run(names, func(t *testing.T) {
			refs := refsOf(t, TestedVersion, "schema", strings.Split(names, ","), b.Find)
			assert.Empty(t, b.Check(reflect.TypeOf(v), refs...))
		})
	}

	var s subset
	require.NoError(t, json.Unmarshal(data, &s))
	for _, e := range eventTypes {
		t.Run(strings.Join(e.events, ","), func(t *testing.T) {
			refs := refsOf(t, TestedVersion, "event", e.events, in(s.Events))
			assert.Empty(t, b.Check(reflect.TypeOf(e.data), refs...))
		})
	}

	t.Run("the envelope of an event", func(t *testing.T) {
		refs := make([]string, 0, len(s.Events))
		for _, e := range eventTypes {
			for _, name := range e.events {
				refs = append(refs, s.Events[name])
			}
		}
		assert.Empty(t, b.Check(reflect.TypeFor[Notification](), refs...))
	})

	t.Run("an event the release lacks fails", func(t *testing.T) {
		assert.NotContains(t, s.Events, "session.step.endded")
		assert.Contains(t, s.Events, NotifyServerConnected, "a variant named otherwise than its type")
	})

	t.Run("a field the schema lacks fails", func(t *testing.T) {
		type typo struct {
			Type    string `json:"type"`
			Mesage  string `json:"mesage"`
			RetryMs int64  `json:"retryAfterMs"`
		}
		ref, _ := b.Find("Session.StructuredError")
		assert.Equal(t, []string{"typo.mesage: no such property"}, b.Check(reflect.TypeFor[typo](), ref))
	})

	t.Run("a field of another type fails", func(t *testing.T) {
		type wrong struct {
			Input string `json:"input"`
			Cache int    `json:"cache"`
		}
		ref, _ := b.Find("TokenUsage.Info")
		assert.Equal(t, []string{
			"wrong.cache: integer, the schema has object",
			"wrong.input: string, the schema has number",
		}, b.Check(reflect.TypeFor[wrong](), ref))
	})
}

// updateSchema takes the OpenAPI document of the service of the installed
// opencode and writes the subset the types use, with the types of the
// events, into the testdata of its release.
func updateSchema(t *testing.T) []byte {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), Bin, "--version").Output()
	require.NoError(t, err)
	version, err := ParseVersion(string(out))
	require.NoError(t, err)

	b, err := schema.LoadOpenAPI(withBodies(t, serviceOpenAPI(t)))
	require.NoError(t, err)
	refs := make([]string, 0, len(protocolTypes)+len(eventTypes))
	for names := range protocolTypes {
		refs = append(refs, refsOf(t, version, "schema", strings.Split(names, ","), b.Find)...)
	}
	ref, ok := b.Find(eventUnion)
	require.True(t, ok, eventUnion)
	union, _ := b.Def(ref)
	events := eventRefs(b, union)
	require.NotEmpty(t, events, eventUnion)
	for _, e := range eventTypes {
		refs = append(refs, refsOf(t, version, "event", e.events, in(events))...)
	}
	sub, err := b.Subset(refs...)
	require.NoError(t, err)

	var doc map[string]any
	require.NoError(t, json.Unmarshal(sub, &doc))
	doc["events"] = events
	sub, err = json.MarshalIndent(doc, "", " ")
	require.NoError(t, err)

	path := filepath.Join("opencodetest", "testdata", version, schemaFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, append(sub, '\n'), 0o644)) //nolint:gosec // testdata of the repository
	t.Logf("wrote %s: %d bytes", path, len(sub))

	return sub
}

// refsOf are the schemas of names, found by find; the test fails on a name
// the OpenAPI of version lacks, what — a schema, an event.
func refsOf(t *testing.T, version, what string, names []string, find func(string) (string, bool)) []string {
	t.Helper()
	refs := make([]string, 0, len(names))
	for _, name := range names {
		ref, ok := find(name)
		require.True(t, ok, "no %s %s in the OpenAPI of %s", what, name, version)
		refs = append(refs, ref)
	}

	return refs
}

// in finds a name in m.
func in(m map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		ref, ok := m[name]

		return ref, ok
	}
}

// eventRefs are the schemas of the events of the union by their type: each
// variant refers to the schema of one event, whose type is an enum of one.
// The name of the schema is mostly the type, not always: server.connected is
// V2Event.server.connected.
func eventRefs(b *schema.Bundle, union map[string]any) map[string]string {
	out := map[string]string{}
	list, _ := union["anyOf"].([]any)
	for _, v := range list {
		m, _ := v.(map[string]any)
		ref, _ := m["$ref"].(string)
		def, _ := b.Def(ref)
		props, _ := def["properties"].(map[string]any)
		typ, _ := props["type"].(map[string]any)
		enum, _ := typ["enum"].([]any)
		for _, e := range enum {
			if s, ok := e.(string); ok {
				out[s] = ref
			}
		}
	}

	return out
}

// withBodies is the OpenAPI document with the inline bodies of the requests
// the types write put in the components, as <operationId>.body.
func withBodies(t *testing.T, data []byte) []byte {
	t.Helper()
	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]json.RawMessage `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(data, &doc))
	for _, methods := range doc.Paths {
		for _, raw := range methods {
			var op struct {
				OperationID string `json:"operationId"`
				RequestBody struct {
					Content map[string]struct {
						Schema json.RawMessage `json:"schema"`
					} `json:"content"`
				} `json:"requestBody"`
			}
			if json.Unmarshal(raw, &op) != nil || !slices.Contains(requestBodies, op.OperationID) {
				continue
			}
			body, ok := op.RequestBody.Content["application/json"]
			require.True(t, ok, "no JSON body of %s", op.OperationID)
			doc.Components.Schemas[op.OperationID+".body"] = body.Schema
		}
	}
	out, err := json.Marshal(map[string]any{"components": doc.Components})
	require.NoError(t, err)

	return out
}

// serviceOpenAPI is the OpenAPI document of a private service of the
// installed opencode: its own port, password and directories, so the
// service of the user is not touched.
func serviceOpenAPI(t *testing.T) []byte {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())
	password := rand.Text()

	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, Bin, "serve", "--port", strconv.Itoa(port))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "OPENCODE_PASSWORD="+password)
	for _, v := range []string{"XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		cmd.Env = append(cmd.Env, v+"="+filepath.Join(dir, v))
	}
	require.NoError(t, cmd.Start())
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})

	url := "http://127.0.0.1:" + strconv.Itoa(port) + "/openapi.json"
	var data []byte
	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		if err != nil {
			return false
		}
		req.SetBasicAuth(basicUser, password)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		data, err = io.ReadAll(resp.Body)

		return err == nil && resp.StatusCode == http.StatusOK
	}, 60*time.Second, 200*time.Millisecond, "the OpenAPI document of %s", url)

	return data
}
