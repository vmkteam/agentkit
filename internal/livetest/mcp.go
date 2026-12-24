package livetest

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// MCPTool is the name of the one tool of the test MCP server.
const MCPTool = "secret_word"

// MCP is a streamable HTTP MCP server for a live test, with one tool that
// answers a word made for this test: an agent that says the word has called
// the tool through the server, with the token.
type MCP struct {
	URL   string // the endpoint
	Token string // the bearer token the server wants
	Word  string // what the tool answers

	calls        atomic.Int32
	unauthorized atomic.Int32
}

// NewMCP starts the server for the test.
func NewMCP(t testing.TB) *MCP {
	t.Helper()
	m := &MCP{Token: random(), Word: "kumquat-" + random()[:8]}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	m.URL = srv.URL + "/mcp"

	return m
}

// ToolCalls is how many times the tool was called.
func (m *MCP) ToolCalls() int { return int(m.calls.Load()) }

// Unauthorized is how many requests came without the token.
func (m *MCP) Unauthorized() int { return int(m.unauthorized.Load()) }

type rpcRequest struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		ProtocolVersion string `json:"protocolVersion"`
		Name            string `json:"name"`
	} `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// ServeHTTP answers JSON-RPC posts with plain JSON, which streamable HTTP
// allows; there is no stream to GET.
func (m *MCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)

		return
	}
	if r.Header.Get("Authorization") != "Bearer "+m.Token {
		m.unauthorized.Add(1)
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)

		return
	}

	var req rpcRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}
	if req.ID == nil { // a notification
		w.WriteHeader(http.StatusAccepted)

		return
	}

	var (
		result any
		rerr   *rpcError
	)
	switch req.Method {
	case "initialize":
		version := req.Params.ProtocolVersion
		if version == "" {
			version = "2025-06-18"
		}
		result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "agentkit-live", "version": "1.0.0"},
		}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		result = map[string]any{"tools": []any{map[string]any{
			"name":        MCPTool,
			"description": "Returns the secret word of this test.",
			"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
		}}}
	case "tools/call":
		if req.Params.Name != MCPTool {
			rerr = &rpcError{Code: -32602, Message: "unknown tool " + req.Params.Name}

			break
		}
		m.calls.Add(1)
		result = map[string]any{"content": []any{map[string]any{"type": "text", "text": m.Word}}}
	default:
		rerr = &rpcError{Code: -32601, Message: "method not found: " + req.Method}
	}

	resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if rerr != nil {
		resp["error"] = rerr
	} else {
		resp["result"] = result
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func random() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)

	return hex.EncodeToString(b)
}
