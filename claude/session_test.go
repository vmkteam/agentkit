package claude

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSessionFromEnv(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		want Session
		ok   bool
	}{
		{"a hook", []string{"CLAUDE_CODE_SESSION_ID=s1", "CLAUDE_PID=4242", "CLAUDE_PROJECT_DIR=/p"}, Session{ID: "s1", PID: 4242, ProjectDir: "/p"}, true},
		{"a command of the model: no project dir", []string{"CLAUDE_CODE_SESSION_ID=s1", "CLAUDE_PID=4242"}, Session{ID: "s1", PID: 4242}, true},
		{"the last value wins, as for the process", []string{"CLAUDE_CODE_SESSION_ID=old", "CLAUDE_CODE_SESSION_ID=s2"}, Session{ID: "s2"}, true},
		{"a PID that is not a number", []string{"CLAUDE_CODE_SESSION_ID=s1", "CLAUDE_PID=x"}, Session{ID: "s1"}, true},
		{"a PID below 1", []string{"CLAUDE_CODE_SESSION_ID=s1", "CLAUDE_PID=-1"}, Session{ID: "s1"}, true},
		{"not under Claude Code", []string{"CLAUDE_PID=4242", "HOME=/h"}, Session{}, false},
		{"an empty id", []string{"CLAUDE_CODE_SESSION_ID="}, Session{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, ok := SessionFromEnv(tt.env)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, s)
		})
	}
}

func TestSessionVars(t *testing.T) {
	assert.True(t, slices.IsSorted(SessionVars()))
	assert.Contains(t, SessionVars(), "CLAUDE_CODE_MESSAGING_TOKEN")
}
