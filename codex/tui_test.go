package codex

import (
	"strings"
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
		{"a new session", TUI{Model: "o3", Sandbox: SandboxReadOnly, Approval: ApprovalOnRequest, Dir: "/p", Prompt: "hi"},
			[]string{"--model=o3", "--sandbox=read-only", "--ask-for-approval=on-request", "--cd=/p", "--", "hi"}},
		{"a prompt that looks like a flag", TUI{Prompt: "--help"}, []string{"--", "--help"}},
		{"a thread", TUI{Session: "th"}, []string{"resume", "--", "th"}},
		{"a thread with a prompt and more", TUI{Session: "-th", Extra: []string{"--search"}, Prompt: "-go"},
			[]string{"resume", "--search", "--", "-th", "-go"}},
		{"more alone", TUI{Extra: []string{"--no-alt-screen"}}, []string{"--no-alt-screen"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.tui.Args())
		})
	}
}

func TestOnDaemon(t *testing.T) {
	tests := []struct {
		name                string
		args                []string
		kept, dropped, rest []string
	}{
		{"nothing", nil, nil, nil, nil},
		{"all stay", []string{"--model", "o3", "-s", "read-only", "-a", "never", "-C", "/p", "--worktree",
			"--dangerously-bypass-approvals-and-sandbox", "--approve-for-me", "--search", "--no-alt-screen"},
			[]string{"--model", "o3", "-s", "read-only", "-a", "never", "-C", "/p", "--worktree",
				"--dangerously-bypass-approvals-and-sandbox", "--approve-for-me", "--search", "--no-alt-screen"}, nil, nil},
		{"a config", []string{"-c", "model=o3", "--config", "x=1", "--config=y=2", "-cz=3", "--search"},
			[]string{"--search"}, []string{"-c", "model=o3", "--config", "x=1", "--config=y=2", "-cz=3"}, nil},
		{"a profile", []string{"-p", "fast", "--profile=slow", "-pq"}, nil, []string{"-p", "fast", "--profile=slow", "-pq"}, nil},
		{"features", []string{"--enable", "web_search", "--disable=apps"}, nil, []string{"--enable", "web_search", "--disable=apps"}, nil},
		{"another server", []string{"--remote", "unix://", "--remote-auth-token-env", "T", "--no-daemon", "--cloud", "--env", "e1"},
			nil, []string{"--remote", "unix://", "--remote-auth-token-env", "T", "--no-daemon", "--cloud", "--env", "e1"}, nil},
		{"a local provider", []string{"--oss", "--local-provider", "ollama"}, nil, []string{"--oss", "--local-provider", "ollama"}, nil},
		{"strict config and hooks", []string{"--strict-config", "--dangerously-bypass-hook-trust"},
			nil, []string{"--strict-config", "--dangerously-bypass-hook-trust"}, nil},
		// clap refuses such a value: the TUI does not start, rather than leave the daemon
		{"a value that starts with - stays with its flag", []string{"--model", "-c", "--cd=-p", "-m", "--oss"},
			[]string{"--model", "-c", "--cd=-p", "-m", "--oss"}, nil, nil},
		{"words of a prompt and a subcommand", []string{"resume", "--search", "fix tests", "th"},
			[]string{"--search"}, nil, []string{"resume", "fix tests", "th"}},
		{"after --", []string{"-c", "x=1", "go", "--", "-c", "--oss"}, nil, []string{"-c", "x=1"}, []string{"go", "-c", "--oss"}},
		{"images: all the arguments up to the next flag", []string{"-i", "a.png", "b.png", "--search", "--image", "c.png", "--", "go"},
			[]string{"-i", "a.png", "b.png", "--search", "--image", "c.png"}, nil, []string{"go"}},
		{"an image joined is one", []string{"-ia.png", "what", "--image=b.png", "is it"}, []string{"-ia.png", "--image=b.png"}, nil, []string{"what", "is it"}},
		{"-- is no value", []string{"-m", "--", "-c", "x=1"}, []string{"-m"}, nil, []string{"-c", "x=1"}},
		{"a flag without its value", []string{"--search", "-c"}, []string{"--search"}, []string{"-c"}, nil},
		{"unknown and lone", []string{"-x", "-", "--new-flag", "-h"}, []string{"-x", "--new-flag", "-h"}, nil, []string{"-"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			kept, dropped, rest := OnDaemon(tt.args)
			assert.Equal(t, tt.kept, kept)
			assert.Equal(t, tt.dropped, dropped)
			assert.Equal(t, tt.rest, rest)
		})
	}

	t.Run("into a TUI", func(t *testing.T) {
		kept, _, rest := OnDaemon([]string{"-c", "x=1", "--search", "fix tests"})
		tui := TUI{Session: "th", Extra: kept, Prompt: strings.Join(rest, " ")}
		assert.Equal(t, []string{"resume", "--search", "--", "th", "fix tests"}, tui.Args())
	})
}

func TestSkillDirs(t *testing.T) {
	tests := []struct{ name, got, want string }{
		{"a project's", SkillDir("/p"), "/p/.agents/skills"},
		{"the user's", UserSkillDir("/h"), "/h/skills"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.got)
		})
	}
}
