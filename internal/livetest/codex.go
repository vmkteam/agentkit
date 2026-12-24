package livetest

import (
	"bytes"
	"regexp"
)

// codexAccount are the values of an app-server message that tell the account
// or the machine, with what stands in for them: the installation, the ids of
// the account, the limits and the plan. The fields are replaced in the text
// of the line.
var codexAccount = []field{
	{regexp.MustCompile(`"(installationId|accountId|chatgptAccountId|userId|workspaceId)":"[^"]*"`), `"${1}":"00000000-0000-0000-0000-000000000000"`},
	{regexp.MustCompile(`"email":"[^"]*"`), `"email":"user@example.com"`},
	{regexp.MustCompile(`"planType":"[^"]*"`), `"planType":"plus"`},
	{regexp.MustCompile(`"usedPercent":[0-9.]+`), `"usedPercent":25`},
	{regexp.MustCompile(`"resetsAt":[0-9]+`), `"resetsAt":1800000000`},
	{regexp.MustCompile(`"balance":"[^"]*"`), `"balance":"0"`},
	// The user agent names the terminal the server was started from, after
	// the system: "name/1.0 (Mac OS 26.1; arm64) iTerm.app/3.6 (name; 1.0)".
	{regexp.MustCompile(`("userAgent":"[^" ]+ \([^)"]*\)) [^" ]+ (\([^)"]*\)")`), `${1} xterm-256color ${2}`},
}

// The host in a message of remote control: serverName there is the machine,
// in an elicitation — the MCP server, which stays.
var (
	remoteControl = []byte(`"method":"remoteControl/status/changed"`)
	serverNameRe  = regexp.MustCompile(`"serverName":"[^"]*"`)
)

// CodexAppServerLine is a line of an app-server record — a message of the
// client or of the server — without the account and the machine: the
// sanitizer takes the paths and the names out after it.
func CodexAppServerLine(line []byte) []byte {
	line = replaceFields(line, codexAccount)
	if bytes.Contains(line, remoteControl) {
		line = serverNameRe.ReplaceAll(line, []byte(`"serverName":"`+hostHolder+`"`))
	}

	return line
}
