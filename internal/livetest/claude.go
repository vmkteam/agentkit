package livetest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/vmkteam/agentkit/internal/parse"
)

// ClaudeLine takes the machine and the account out of a line of Claude
// Code's stream-json, by the kind of line; other lines pass as they are.
//
// system/init keeps of its lists what every machine has: the built-in
// plugins, the skills, commands and agents that come with no plugin and are
// not the user's own in configDir, the tools of no MCP server but those named
// in keepMCP, and only those MCP servers. A run lists the machine's plugins
// even under --safe-mode, and their names and paths are not for a public
// record.
//
// result loses when the login expires, rate_limit_event all but the state of
// the window and its end — what the parser reads: the use of the subscription
// and its overage are the account's.
func ClaudeLine(configDir string, keepMCP ...string) func([]byte) []byte {
	own := ownNames(configDir)
	keep := make(map[string]bool, len(keepMCP))
	for _, n := range keepMCP {
		keep[n] = true
	}

	return func(line []byte) []byte {
		var m map[string]json.RawMessage
		if json.Unmarshal(line, &m) != nil {
			return line
		}

		switch string(m["type"]) {
		case `"system"`:
			if string(m["subtype"]) != `"init"` {
				return line
			}
			for _, key := range []string{"skills", "slash_commands", "terminal_slash_commands", "agents"} {
				cutList(m, key, func(s string) bool { return !strings.Contains(s, ":") && !own[s] })
			}
			cutList(m, "tools", func(s string) bool {
				server, ok := mcpServerOf(s)

				return !ok || keep[server]
			})
			cutList(m, "plugins", func(o map[string]any) bool { return o["path"] == "builtin" })
			cutList(m, "mcp_servers", func(o map[string]any) bool {
				n, _ := o["name"].(string)

				return keep[n]
			})
		case `"result"`:
			if _, ok := m["credential_expires_at"]; !ok {
				return line
			}
			delete(m, "credential_expires_at")
		case `"rate_limit_event"`:
			if m["rate_limit_info"] = keepIn(m["rate_limit_info"], "status", "resetsAt", "rateLimitType"); m["rate_limit_info"] == nil {
				return nil
			}
		default:
			return line
		}

		return parse.Encode(m)
	}
}

// mcpServerOf is the server of an MCP tool name, mcp__<server>__<tool>.
func mcpServerOf(tool string) (string, bool) {
	rest, ok := strings.CutPrefix(tool, "mcp__")
	if !ok {
		return "", false
	}
	server, _, _ := strings.Cut(rest, "__")

	return server, true
}

// ownNames are the skills, commands and agents of the user in configDir.
func ownNames(configDir string) map[string]bool {
	own := make(map[string]bool)
	for _, sub := range []string{"skills", "commands", "agents"} {
		entries, _ := os.ReadDir(filepath.Join(configDir, sub))
		for _, e := range entries {
			own[strings.TrimSuffix(e.Name(), ".md")] = true
		}
	}

	return own
}

// cutList keeps the items of the list under key that keep says to keep. A
// list of another form is dropped whole: what it holds is not known.
func cutList[T any](m map[string]json.RawMessage, key string, keep func(T) bool) {
	var list []T
	if json.Unmarshal(m[key], &list) != nil {
		delete(m, key)

		return
	}
	kept := []T{}
	for _, item := range list {
		if keep(item) {
			kept = append(kept, item)
		}
	}
	m[key] = parse.Encode(kept)
}

// keepIn is the object raw with only the keys named, nil when raw is no
// object: a whitelist that cannot read what it cuts drops it.
func keepIn(raw json.RawMessage, keys ...string) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return nil
	}
	keepOnly(m, keys...)

	return parse.Encode(m)
}

// ClaudeTranscriptLine keeps of a line of a Claude Code transcript only what
// a record needs, by a list: the lines of the conversation and the queue and
// the end of a turn, their ids, turn and time, the failed API call of a
// synthetic answer, and of a message its id, model, role, content, stop
// reason and usage. A transcript holds the account and the organization,
// the e-mail of the login, the system prompt, the user's skills and
// connectors, request ids: none of it may reach a record, and a list of what
// to drop would miss the next field Claude Code adds. A line the list cannot
// read is dropped, and so is a meta line — the output of a command, a
// reminder that may list what the user has.
func ClaudeTranscriptLine(line []byte) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(line, &m) != nil || string(m["isMeta"]) == "true" {
		return nil
	}
	var typ string
	_ = json.Unmarshal(m["type"], &typ)
	switch typ {
	case "user", "assistant", "queue-operation":
	case "system":
		var subtype string
		if json.Unmarshal(m["subtype"], &subtype) != nil || subtype != "turn_duration" {
			return nil
		}
	case "attachment":
		var a struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(m["attachment"], &a) != nil || a.Type != "queued_command" {
			return nil
		}
	default:
		return nil
	}
	keepOnly(m, "type", "subtype", "uuid", "parentUuid", "isSidechain", "isMeta", "sessionId", "timestamp", "promptId",
		"turnOrigin", "message", "operation", "content", "attachment", "cwd", "version",
		"error", "isApiErrorMessage", "apiErrorStatus", "apiErrorType", "durationMs")
	if raw, ok := m["message"]; ok {
		if m["message"] = transcriptMessage(raw); m["message"] == nil {
			return nil
		}
	}

	return parse.Encode(m)
}

// transcriptMessage is the message of a transcript line with only the fields
// a record needs; nil for one it cannot read.
func transcriptMessage(raw json.RawMessage) json.RawMessage {
	var msg map[string]json.RawMessage
	if json.Unmarshal(raw, &msg) != nil || msg == nil {
		return nil
	}
	keepOnly(msg, "id", "model", "role", "type", "content", "stop_reason", "usage")
	if u, ok := msg["usage"]; ok {
		if msg["usage"] = keepIn(u, "input_tokens", "output_tokens", "cache_creation_input_tokens",
			"cache_read_input_tokens", "cache_creation", "server_tool_use"); msg["usage"] == nil {
			delete(msg, "usage")
		}
	}
	if msg["content"] = contentBlocks(msg["content"]); msg["content"] == nil {
		return nil
	}

	return parse.Encode(msg)
}

// keepOnly deletes the keys of m but those named.
func keepOnly(m map[string]json.RawMessage, keys ...string) {
	for k := range m {
		if !slices.Contains(keys, k) {
			delete(m, k)
		}
	}
}

// contentBlocks is the content of a message without thinking — a signature
// of the account's request — and with only the fields of each block a record
// needs; a string stays, and content of another form is nil.
func contentBlocks(raw json.RawMessage) json.RawMessage {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return raw
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(raw, &blocks) != nil || blocks == nil {
		return nil
	}
	out := make([]map[string]json.RawMessage, 0, len(blocks))
	for _, b := range blocks {
		var typ string
		if json.Unmarshal(b["type"], &typ) != nil || typ == "thinking" || typ == "redacted_thinking" {
			continue
		}
		keepOnly(b, "type", "text", "id", "name", "input", "tool_use_id", "content", "is_error")
		out = append(out, b)
	}

	return parse.Encode(out)
}

// ClaudeStatusLine keeps of a statusline input what a record needs, by a
// list, with made-up numbers in place of the rate limits: how much of its
// subscription an account used is its own, and so are the repository and the
// pull request Claude Code finds in the directory. A window not known is
// dropped.
func ClaudeStatusLine(line []byte) []byte {
	var m map[string]json.RawMessage
	if json.Unmarshal(line, &m) != nil {
		return nil
	}
	keepOnly(m, "session_id", "session_name", "prompt_id", "transcript_path", "cwd", "version", "model", "effort",
		"workspace", "output_style", "cost", "context_window", "exceeds_200k_tokens", "prompt_cache", "fast_mode",
		"thinking", "rate_limits")
	if raw, ok := m["workspace"]; ok {
		if m["workspace"] = keepIn(raw, "current_dir", "project_dir", "added_dirs"); m["workspace"] == nil {
			return nil
		}
	}
	if raw, ok := m["rate_limits"]; ok {
		var windows map[string]json.RawMessage
		if json.Unmarshal(raw, &windows) != nil {
			return nil
		}
		for name := range windows {
			switch name {
			case "five_hour":
				windows[name] = json.RawMessage(`{"used_percentage":23.5,"resets_at":1738425600}`)
			case "seven_day":
				windows[name] = json.RawMessage(`{"used_percentage":100,"resets_at":1738857600}`)
			default:
				delete(windows, name)
			}
		}
		m["rate_limits"] = parse.Encode(windows)
	}

	return parse.Encode(m)
}

// claudeHook are the fields of a hook input a record does not keep, with what
// stands in for them: the summary of /compact retells the whole context, the
// system prompt and what the person keeps in memory with it.
var claudeHook = []field{
	{regexp.MustCompile(`"compact_summary":"(?:[^"\\]|\\.)*"`), `"compact_summary":"<summary>\nA summary of the conversation the record does not keep.\n</summary>"`},
}

// ClaudeHookLine is the input of a hook without what retells the context;
// the sanitizer takes the paths and the names out after it.
func ClaudeHookLine(line []byte) []byte { return replaceFields(line, claudeHook) }
