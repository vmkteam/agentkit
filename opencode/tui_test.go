package opencode

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTUIArgs(t *testing.T) {
	for _, tt := range []struct {
		name string
		tui  TUI
		want []string
	}{
		{"nothing: the TUI of the service of the environment", TUI{}, nil},
		{"a session of the service", TUI{Session: "ses_1"}, []string{"--session=ses_1"}},
		{"another service, a new session in a directory, a prompt",
			TUI{Server: "http://127.0.0.1:4096", Session: "ses_new", Dir: "/p", Prompt: "fix it"},
			[]string{"--server=http://127.0.0.1:4096", "--session=ses_new", "--prompt=fix it", "--", "/p"}},
		{"a prompt and a directory that start with -", TUI{Prompt: "-v", Dir: "-d"}, []string{"--prompt=-v", "--", "-d"}},
		{"the extra flags after", TUI{Session: "ses_1", Extra: []string{"--print-logs"}}, []string{"--session=ses_1", "--print-logs"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.tui.Args())
		})
	}
}

func TestOnService(t *testing.T) {
	for _, tt := range []struct {
		name          string
		args          []string
		kept, dropped []string
		prompt        string
	}{
		{"nothing", nil, nil, nil, ""},
		{"the flags that keep the TUI on the session", []string{"--print-logs", "--log-level", "debug", "--log-level=warn"},
			[]string{"--print-logs", "--log-level", "debug", "--log-level=warn"}, nil, ""},
		{"the prompt, its value next", []string{"-p", "hi there"}, nil, nil, "hi there"},
		{"the prompt, its value joined, a dash in it", []string{"--prompt=-say it"}, nil, nil, "-say it"},
		{"a second prompt would fail the TUI", []string{"-p", "one", "--prompt", "two"}, nil, []string{"--prompt", "two"}, "one"},
		{"another session, with its value",
			[]string{"-s", "ses_2", "--session", "ses_3", "--session=ses_4", "-s=ses_5"},
			nil, []string{"-s", "ses_2", "--session", "ses_3", "--session=ses_4", "-s=ses_5"}, ""},
		{"another server, a private one, the last session",
			[]string{"--server", "http://x", "--server=http://y", "--standalone", "-c", "--continue"},
			nil, []string{"--server", "http://x", "--server=http://y", "--standalone", "-c", "--continue"}, ""},
		{"auto approval: it would approve the asks of a plugin", []string{"--auto", "--print-logs"},
			[]string{"--print-logs"}, []string{"--auto"}, ""},
		{"a value never starts with a dash: -c is a flag", []string{"-p", "-c"}, nil, []string{"-p", "-c"}, ""},
		{"a flag without its value", []string{"--session", "--print-logs", "--log-level"},
			[]string{"--print-logs"}, []string{"--session", "--log-level"}, ""},
		{"short flags run together: -pc is -p -c, -sID is -s -I -D", []string{"-pc", "-sses_6", "-phi"},
			nil, []string{"-pc", "-sses_6", "-phi"}, ""},
		{"a flag opencode does not know would fail it", []string{"--model", "x/y", "--print-logs=true"},
			nil, []string{"--model", "x/y", "--print-logs=true"}, ""},
		{"a directory, and all after --", []string{"/elsewhere", "--print-logs", "--", "-x", "/p"},
			[]string{"--print-logs"}, []string{"/elsewhere", "--", "-x", "/p"}, ""},
		{"a flag that takes a value before --", []string{"-s", "--", "/p"}, nil, []string{"-s", "--", "/p"}, ""},
		{"a lone dash is a word", []string{"-"}, nil, []string{"-"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			kept, dropped, prompt := OnService(tt.args)
			assert.Equal(t, tt.kept, kept)
			assert.Equal(t, tt.dropped, dropped)
			assert.Equal(t, tt.prompt, prompt)
		})
	}
}

func TestContextUsed(t *testing.T) {
	// The TUI of 2.5.1 showed "8,173 tokens, 4% used" for this step of the
	// free model, whose limit.context is 200000.
	step := Tokens{Input: 65, Output: 44}
	step.Cache.Read = 8064
	assert.Equal(t, 8173, step.Total())
	assert.InDelta(t, 4.0865, step.ContextUsed(200000), 1e-9)

	full := Tokens{Input: 150000, Output: 60000, Reasoning: 1}
	full.Cache.Write = 10
	assert.InDelta(t, 100.0, full.ContextUsed(200000), 0, "no more than the whole")
	assert.Zero(t, step.ContextUsed(0), "an unknown limit")
	assert.Zero(t, Tokens{}.ContextUsed(200000))
}

func TestSkillDir(t *testing.T) {
	assert.Equal(t, filepath.Join("/p", ".opencode", "skills"), SkillDir("/p"))

	for _, tt := range []struct {
		name string
		env  []string
		want string
	}{
		{"the config home", []string{"XDG_CONFIG_HOME=/cfg", "HOME=/h"}, filepath.Join("/cfg", "opencode", "skills")},
		{"the home without one", []string{"HOME=/h"}, filepath.Join("/h", ".config", "opencode", "skills")},
		{"an empty config home is none", []string{"XDG_CONFIG_HOME=", "HOME=/h"}, filepath.Join("/h", ".config", "opencode", "skills")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := UserSkillDir(tt.env)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
