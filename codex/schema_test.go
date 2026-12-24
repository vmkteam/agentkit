package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/vmkteam/agentkit/codex/codextest"
	"github.com/vmkteam/agentkit/internal/schema"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var update = flag.Bool("update", false, "take the app-server schema from the installed codex")

// schemaRoots are the groups of definitions of the bundle of Codex: the
// requests of the server and initialize at the top, the rest under v2.
var schemaRoots = []string{"#/definitions/", "#/definitions/v2/"}

// protocolTypes are the types of the app-server protocol by the name of
// their definition.
var protocolTypes = map[string]any{
	"InitializeParams":                        initializeParams{},
	"InitializeResponse":                      InitializeResult{},
	"Thread":                                  Thread{},
	"ThreadStatus":                            ThreadStatus{},
	"Turn":                                    Turn{},
	"ThreadItem":                              Item{},
	"UserInput":                               UserInput{},
	"CommandAction":                           CommandAction{},
	"FileUpdateChange":                        FileUpdateChange{},
	"ErrorNotification":                       ErrorNotification{},
	"ThreadTokenUsageUpdatedNotification":     TokenUsageUpdated{},
	"ThreadTokenUsage":                        ThreadTokenUsage{},
	"TokenUsageBreakdown":                     TokenBreakdown{},
	"AccountRateLimitsUpdatedNotification":    RateLimitsUpdated{},
	"RateLimitSnapshot":                       RateLimitSnapshot{},
	"RateLimitWindow":                         RateLimitWindow{},
	"ThreadStartedNotification":               ThreadStarted{},
	"ThreadStatusChangedNotification":         ThreadStatusChanged{},
	"ThreadNameUpdatedNotification":           ThreadNameUpdated{},
	"ThreadClosedNotification":                ThreadEvent{},
	"ThreadArchivedNotification":              ThreadEvent{},
	"ThreadDeletedNotification":               ThreadEvent{},
	"TurnStartedNotification":                 TurnEvent{},
	"TurnCompletedNotification":               TurnEvent{},
	"ItemStartedNotification":                 ItemEvent{},
	"ItemCompletedNotification":               ItemEvent{},
	"ServerRequestResolvedNotification":       ServerRequestResolved{},
	"CommandExecutionRequestApprovalParams":   CommandApproval{},
	"FileChangeRequestApprovalParams":         FileChangeApproval{},
	"PermissionsRequestApprovalParams":        PermissionsApproval{},
	"McpServerElicitationRequestParams":       Elicitation{},
	"CommandExecutionRequestApprovalResponse": ApprovalResponse{},
	"FileChangeRequestApprovalResponse":       ApprovalResponse{},
	"McpServerElicitationRequestResponse":     ElicitationResponse{},
	"PermissionsRequestApprovalResponse":      PermissionsResponse{},
	"ThreadStartParams":                       ThreadStartParams{},
	"ThreadResumeParams":                      threadResumeParams{},
	"ThreadStartResponse":                     threadResult{},
	"ThreadResumeResponse":                    threadResult{},
	"ThreadUnsubscribeParams":                 threadRef{},
	"ThreadSetNameParams":                     threadNameSetParams{},
	"ThreadInjectItemsParams":                 threadInjectItemsParams{},
	"ThreadLoadedListResponse":                loadedList{},
	"ThreadTurnsListParams":                   turnsListParams{},
	"ThreadTurnsListResponse":                 turnsList{},
	"TurnStartParams":                         TurnStartParams{},
	"TurnStartResponse":                       turnResult{},
	"TurnSteerParams":                         TurnSteerParams{},
	"TurnInterruptParams":                     turnInterruptParams{},
	"HooksListParams":                         hooksListParams{},
	"HooksListResponse":                       hooksList{},
	"HooksListEntry":                          HooksListEntry{},
	"HookMetadata":                            HookMetadata{},
	"HookErrorInfo":                           HookErrorInfo{},
	"ConfigEdit":                              configEdit{},
	"ConfigBatchWriteParams":                  configBatchWriteParams{},
	"CodexErrorInfo":                          nil, // read by TurnError; the root checks its kinds
}

// methodLists are the definitions whose variants name the methods: of the
// client, the notifications and the requests of the server.
var methodLists = map[string]string{
	"client":        "ClientRequest",
	"notifications": "ServerNotification",
	"requests":      "ServerRequest",
	"clientNotify":  "ClientNotification",
}

// The files of a release: the subset of the app-server schema the types use,
// and the schemas of the input and the output of hooks, which Codex keeps in
// its binary, one per event and side — "pre-tool-use.command.input" — under
// definitions.
const (
	schemaFile     = "schema.json"
	hookSchemaFile = "hook-schema.json"
)

// subset is the file of a release: the definitions the types use and the
// names of the methods.
type subset struct {
	Methods map[string][]string `json:"methods"`
}

func TestSchema(t *testing.T) {
	var data []byte
	var err error
	if *update {
		data = updateSchema(t) // the embedded copy is of the build, before the update
	} else {
		data, err = codextest.ReadFile(schemaFile)
		require.NoError(t, err)
	}
	b, err := schema.Load(data, schemaRoots...)
	require.NoError(t, err)

	for name, v := range protocolTypes {
		if v == nil {
			continue
		}
		t.Run(name, func(t *testing.T) {
			ref, ok := b.Find(name)
			require.True(t, ok, "no definition %s in the schema of %s", name, TestedVersion)
			assert.Empty(t, b.Check(reflect.TypeOf(v), ref))
		})
	}

	t.Run("the methods", func(t *testing.T) {
		var s subset
		require.NoError(t, json.Unmarshal(data, &s))
		for _, m := range []string{
			MethodInitialize, MethodThreadStart, MethodThreadResume, MethodThreadUnsubscribe, MethodThreadLoadedList,
			MethodThreadNameSet, MethodThreadInjectItems, MethodThreadTurnsList, MethodTurnStart, MethodTurnSteer,
			MethodTurnInterrupt, MethodHooksList, MethodConfigBatchWrite,
		} {
			assert.Contains(t, s.Methods["client"], m)
		}
		assert.Contains(t, s.Methods["clientNotify"], MethodInitialized)
		for _, n := range append([]string{
			NotifyThreadStarted, NotifyThreadStatusChanged, NotifyThreadNameUpdated, NotifyThreadClosed,
			NotifyThreadArchived, NotifyThreadDeleted, NotifyTurnStarted, NotifyTurnCompleted, NotifyItemStarted,
			NotifyItemCompleted, NotifyTokenUsageUpdated, NotifyRateLimitsUpdated, NotifyError, NotifyServerRequestResolved,
		}, DeltaNotifications()...) {
			assert.Contains(t, s.Methods["notifications"], n)
		}
		for _, r := range []string{RequestCommandApproval, RequestFileChangeApproval, RequestPermissionsApproval, RequestElicitation, RequestToolUserInput} {
			assert.Contains(t, s.Methods["requests"], r)
		}
		var kinds struct {
			Definitions struct {
				V2 struct {
					SubAgentActivityKind struct {
						Enum []string `json:"enum"`
					} `json:"SubAgentActivityKind"`
				} `json:"v2"`
			} `json:"definitions"`
		}
		require.NoError(t, json.Unmarshal(data, &kinds))
		assert.ElementsMatch(t, []string{SubAgentStarted, SubAgentInteracted, SubAgentInterrupted, SubAgentCompleted},
			kinds.Definitions.V2.SubAgentActivityKind.Enum)
	})

	t.Run("hooks", func(t *testing.T) { checkHookSchema(t, b) })

	t.Run("a field the schema lacks fails", func(t *testing.T) {
		type typo struct {
			ID     string `json:"id"`
			Stauts string `json:"stauts"`
		}
		ref, _ := b.Find("Turn")
		assert.Equal(t, []string{"typo.stauts: no such property"}, b.Check(reflect.TypeFor[typo](), ref))
	})

	t.Run("a field of another type fails", func(t *testing.T) {
		type wrong struct {
			ID    int    `json:"id"`
			Items string `json:"items"`
		}
		ref, _ := b.Find("Turn")
		assert.Equal(t, []string{
			"wrong.id: integer, the schema has string",
			"wrong.items: string, the schema has array",
		}, b.Check(reflect.TypeFor[wrong](), ref))
	})
}

// updateSchema takes the schema of the installed codex and writes the subset
// the types use into the testdata of its release.
func updateSchema(t *testing.T) []byte {
	t.Helper()
	ctx := context.Background()
	out, err := exec.CommandContext(ctx, Bin, "--version").Output()
	require.NoError(t, err)
	version, err := ParseVersion(string(out))
	require.NoError(t, err)

	dir := t.TempDir()
	gen := exec.CommandContext(ctx, Bin, "app-server", "generate-json-schema", "--out", dir)
	gen.Env = append(os.Environ(), HomeEnv+"="+t.TempDir())
	out, err = gen.CombinedOutput()
	require.NoError(t, err, "%s", out)
	data, err := os.ReadFile(filepath.Join(dir, "codex_app_server_protocol.schemas.json"))
	require.NoError(t, err)
	b, err := schema.Load(data, schemaRoots...)
	require.NoError(t, err)

	refs := make([]string, 0, len(protocolTypes))
	for name := range protocolTypes {
		ref, ok := b.Find(name)
		require.True(t, ok, "no definition %s in the schema of %s", name, version)
		refs = append(refs, ref)
	}
	sub, err := b.Subset(refs...)
	require.NoError(t, err)

	var doc map[string]any
	require.NoError(t, json.Unmarshal(sub, &doc))
	methods := map[string][]string{}
	for list, def := range methodLists {
		ref, ok := b.Find(def)
		require.True(t, ok, def)
		d, _ := b.Def(ref)
		methods[list] = variantMethods(d)
		require.NotEmpty(t, methods[list], def)
	}
	doc["methods"] = methods
	sub, err = json.MarshalIndent(doc, "", " ")
	require.NoError(t, err)

	path := filepath.Join("codextest", "testdata", version, schemaFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, append(sub, '\n'), 0o644)) //nolint:gosec // testdata of the repository
	t.Logf("wrote %s: %d bytes", path, len(sub))

	return sub
}

// variantMethods are the method names of the variants of a union of
// messages: properties.method.enum of each.
func variantMethods(def map[string]any) []string {
	var out []string
	list, _ := def["oneOf"].([]any)
	for _, v := range list {
		m, _ := v.(map[string]any)
		props, _ := m["properties"].(map[string]any)
		method, _ := props["method"].(map[string]any)
		enum, _ := method["enum"].([]any)
		for _, e := range enum {
			if s, ok := e.(string); ok && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	slices.Sort(out)

	return out
}

// modelRequestFields are the fields of HookInput that only PreModelRequest
// and PostModelRequest have: Codex 0.179 keeps no schema of them, the
// records of hooks are their source.
var modelRequestFields = []string{"thread_id", "kind", "request_id", "attempt_number", "status", "error", "response_id", "token_usage"}

// checkHookSchema checks the types of hooks against the schemas Codex keeps
// in its binary: a field of HookInput is in the input of an event at least,
// a field of HookOutput in an output; the events are those of the
// app-server.
func checkHookSchema(t *testing.T, app *schema.Bundle) {
	t.Helper()
	var data []byte
	var err error
	if *update {
		data = updateHookSchema(t)
	} else {
		data, err = codextest.ReadFile(hookSchemaFile)
		require.NoError(t, err)
	}
	var doc struct {
		Definitions map[string]any `json:"definitions"`
	}
	require.NoError(t, json.Unmarshal(data, &doc))

	// The union of the events of each side, for a field to be in one.
	sides := map[string][]any{}
	for name := range doc.Definitions {
		for _, side := range []string{"input", "output"} {
			if strings.HasSuffix(name, ".command."+side) {
				sides[side] = append(sides[side], map[string]any{"$ref": "#/definitions/" + name})
			}
		}
	}
	doc.Definitions["HookInput"] = map[string]any{"oneOf": sides["input"]}
	doc.Definitions["HookOutput"] = map[string]any{"oneOf": sides["output"]}
	data, err = json.Marshal(doc)
	require.NoError(t, err)
	b, err := schema.Load(data, "#/definitions/")
	require.NoError(t, err)

	problems := slices.DeleteFunc(b.Check(reflect.TypeFor[HookInput](), "#/definitions/HookInput"), func(p string) bool {
		field, _, _ := strings.Cut(strings.TrimPrefix(p, "HookInput."), ":")

		return slices.Contains(modelRequestFields, field) && strings.HasSuffix(p, "no such property")
	})
	assert.Empty(t, problems, "the input")
	assert.Empty(t, b.Check(reflect.TypeFor[HookOutput](), "#/definitions/HookOutput"), "the output")
	type typo struct {
		ToolName string `json:"tool_nmae"`
		Prompt   int    `json:"prompt"`
	}
	assert.Equal(t, []string{"typo.prompt: integer, the schema has string", "typo.tool_nmae: no such property"},
		b.Check(reflect.TypeFor[typo](), "#/definitions/HookInput"), "the check is not empty")

	ref, ok := app.Find("HookEventName")
	require.True(t, ok)
	def, _ := app.Def(ref)
	enum, _ := def["enum"].([]any)
	names := make([]any, 0, len(HookEvents()))
	for _, e := range HookEvents() {
		names = append(names, strings.ToLower(string(e[:1]))+string(e[1:]))
		if e != HookPreModelRequest && e != HookPostModelRequest {
			assert.Contains(t, doc.Definitions, kebab(string(e))+".command.input", e)
		}
	}
	assert.Equal(t, enum, names, "the events of the app-server, in its order")
}

// kebab is PreToolUse as Codex names its schema: pre-tool-use.
func kebab(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('-')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}

	return b.String()
}

// hookSchemaMarker begins each JSON schema Codex keeps in its binary.
const hookSchemaMarker = `"$schema": "http://json-schema.org/draft-07/schema#"`

// updateHookSchema takes the schemas of hooks out of the binary of the
// installed codex — the input and the output of each event — and writes
// them with their definitions into the testdata of its release.
func updateHookSchema(t *testing.T) []byte {
	t.Helper()
	ctx := context.Background()
	out, err := exec.CommandContext(ctx, Bin, "--version").Output()
	require.NoError(t, err)
	version, err := ParseVersion(string(out))
	require.NoError(t, err)
	bin, err := exec.LookPath(Bin)
	require.NoError(t, err)
	bin, err = filepath.EvalSymlinks(bin)
	require.NoError(t, err)
	data, err := os.ReadFile(bin) //nolint:gosec // the installed codex
	require.NoError(t, err)

	defs := map[string]any{}
	for i := 0; ; {
		j := bytes.Index(data[i:], []byte(hookSchemaMarker))
		if j < 0 {
			break
		}
		j += i
		i = j + 1
		var s map[string]any
		start := bytes.LastIndexByte(data[:j], '{')
		if start < 0 || json.NewDecoder(bytes.NewReader(data[start:])).Decode(&s) != nil {
			continue
		}
		title, _ := s["title"].(string)
		if !strings.HasSuffix(title, ".command.input") && !strings.HasSuffix(title, ".command.output") {
			continue
		}
		own, _ := s["definitions"].(map[string]any)
		for name, def := range own {
			if have, ok := defs[name]; ok {
				require.Equal(t, have, def, "two definitions %s", name)
			}
			defs[name] = def
		}
		delete(s, "definitions")
		delete(s, "$schema")
		defs[title] = s
	}
	require.NotEmpty(t, defs, "no schemas of hooks in %s", bin)

	sub, err := json.MarshalIndent(map[string]any{"definitions": defs}, "", " ")
	require.NoError(t, err)
	path := filepath.Join("codextest", "testdata", version, hookSchemaFile)
	require.NoError(t, os.WriteFile(path, append(sub, '\n'), 0o644)) //nolint:gosec // testdata of the repository
	t.Logf("wrote %s: %d schemas", path, len(defs))

	return sub
}
