package claude

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTUIArgs(t *testing.T) {
	tests := []struct {
		name string
		tui  TUI
		want []string
	}{
		{"nothing", TUI{}, nil},
		{"a named session in the background, a prompt",
			TUI{Name: "review 42", Background: true, PermissionMode: "bypassPermissions", Prompt: "join the hub"},
			[]string{"--bg", "--permission-mode=bypassPermissions", "--name=review 42", "--", "join the hub"}},
		{"a session to continue wins over the latest",
			TUI{Session: "d74516fa-f99d-4b9d-bef1-226f907a314a", Continue: true},
			[]string{"--resume=d74516fa-f99d-4b9d-bef1-226f907a314a"}},
		{"the latest session", TUI{Continue: true}, []string{"--continue"}},
		{"a prompt like a flag stays a prompt, extra before it",
			TUI{Extra: []string{"--model=opus"}, Prompt: "-x say hi"},
			[]string{"--model=opus", "--", "-x say hi"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.tui.Args())
		})
	}
}

func TestWithoutResume(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{"nothing to take", []string{"--model=opus", "--name", "x"}, []string{"--model=opus", "--name", "x"}},
		{"continue, short and long", []string{"-c", "--model=opus", "--continue"}, []string{"--model=opus"}},
		{"fork", []string{"--resume", "abc", "--fork-session"}, []string{}},
		{"resume with a value", []string{"-r", "abc", "--verbose"}, []string{"--verbose"}},
		{"resume without one: a flag follows", []string{"--resume", "--verbose"}, []string{"--verbose"}},
		{"resume last", []string{"--verbose", "-r"}, []string{"--verbose"}},
		{"in one argument", []string{"--resume=abc", "--session-id=def", "--verbose"}, []string{"--verbose"}},
		{"session id with its value", []string{"--session-id", "def", "--verbose"}, []string{"--verbose"}},
		{"after -- all stays", []string{"-c", "--", "-c", "--resume"}, []string{"--", "-c", "--resume"}},
		{"a lone - is a value", []string{"-r", "-", "--verbose"}, []string{"--verbose"}},
		{"a PR and a teleport, with and without values",
			[]string{"--from-pr", "42", "--teleport", "--from-pr=43", "--teleport=abc", "--verbose"}, []string{"--verbose"}},
		{"what needs --resume goes with it",
			[]string{"--resume", "abc", "--resume-session-at", "m1", "--rewind-files=m2", "--verbose"}, []string{"--verbose"}},
		{"a short flag with its value joined", []string{"-rabc", "-r=abc", "--verbose"}, []string{"--verbose"}},
		{"-c in a group, the rest stays", []string{"-cp", "-pc", "--verbose"}, []string{"-p", "-p", "--verbose"}},
		{"a flag with a value takes the rest of the group", []string{"-cwtree", "-dc"}, []string{"-wtree", "-dc"}},
		{"-r ends a group: the next argument is its value", []string{"-cr", "abc", "--verbose"}, []string{"--verbose"}},
		{"-r in a group with its value joined", []string{"-prabc", "x"}, []string{"-p", "x"}},
		{"the value of a flag stays, whatever it starts with",
			[]string{"--append-system-prompt", "- Be brief", "--system-prompt", "-c", "--name", "--continue", "-c"},
			[]string{"--append-system-prompt", "- Be brief", "--system-prompt", "-c", "--name", "--continue"}},
		{"a text that starts with - is no group of flags", []string{"--new-flag", "- Be brief, clear", "-c is a flag"}, []string{"--new-flag", "- Be brief, clear", "-c is a flag"}},
		{"a flag with a value and none after it", []string{"-c", "--model"}, []string{"--model"}},
		{"a group of other flags stays", []string{"-pv", "-n", "name"}, []string{"-pv", "-n", "name"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, WithoutResume(tt.in))
		})
	}
}
