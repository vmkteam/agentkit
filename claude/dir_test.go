package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProjectName(t *testing.T) {
	// The long cases are live runs of 2.1.346: real paths over 200 characters
	// and the names Claude Code gave their sessions. The hash of the second is
	// negative: the name has its absolute value.
	long := "/private/tmp/akt.KG7V/a_b c.d-é/" + strings.Repeat("x", 120) + "/" + strings.Repeat("y", 80)
	longName := ("-private-tmp-akt-KG7V-a-b-c-d---" + strings.Repeat("x", 120) + "-" + strings.Repeat("y", 80))[:200] + "-ddlbj0"
	negative := "/private/tmp/akt-neg/" + strings.Repeat("n", 200) + "a"
	negativeName := ("-private-tmp-akt-neg-" + strings.Repeat("n", 200))[:200] + "-ggj06s"
	at200 := "/" + strings.Repeat("z", 199)
	tests := []struct{ name, dir, want string }{
		{"a plain path", "/Users/dev/Projects/Go/agentkit", "-Users-dev-Projects-Go-agentkit"},
		{"what is not a letter or a digit", "/tmp/a_b c.d-é~", "-tmp-a-b-c-d---"},
		{"a character of two UTF-16 units", "/tmp/😀", "-tmp---"},
		{"200 characters stay", at200, "-" + strings.Repeat("z", 199)},
		{"over 200: cut, with the hash of the path", long, longName},
		{"a negative hash: its absolute value", negative, negativeName},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, projectName(tt.dir))
		})
	}
	assert.Len(t, projectName(long), 207)
}

func TestConfigDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(ConfigDirEnv, "/of/this/process")
	tests := []struct {
		name        string
		env         []string // nil — this process's
		dir, global string
	}{
		{"this process's", nil, "/of/this/process", "/of/this/process/.claude.json"},
		{"by default: ~/.claude, and .claude.json beside it", []string{"HOME=/home/agent"},
			"/home/agent/.claude", "/home/agent/.claude.json"},
		{"CLAUDE_CONFIG_DIR: both in it", []string{"HOME=/home/agent", ConfigDirEnv + "=/srv/claude"},
			"/srv/claude", "/srv/claude/.claude.json"},
		{"an empty CLAUDE_CONFIG_DIR is none", []string{ConfigDirEnv + "=", "HOME=/home/agent"},
			"/home/agent/.claude", "/home/agent/.claude.json"},
		{"no HOME: this user's", []string{}, filepath.Join(home, ".claude"), filepath.Join(home, ".claude.json")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, err := ConfigDir(tt.env)
			require.NoError(t, err)
			assert.Equal(t, tt.dir, dir)
			global, err := GlobalConfigPath(tt.env)
			require.NoError(t, err)
			assert.Equal(t, tt.global, global)
		})
	}
}

func TestTranscriptPath(t *testing.T) {
	resolved, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	project := filepath.Join(resolved, "my_project")
	require.NoError(t, os.Mkdir(project, 0o750))
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(project, link))

	t.Run("the real path of the directory", func(t *testing.T) {
		for _, dir := range []string{project, link} {
			got, err := TranscriptPath("/cfg", dir, "d74516fa-f99d-4b9d-bef1-226f907a314a")
			require.NoError(t, err)
			assert.Equal(t, filepath.Join("/cfg", "projects", projectName(project), "d74516fa-f99d-4b9d-bef1-226f907a314a.jsonl"), got, dir)
		}
	})

	t.Run("a session that would not stay a file name", func(t *testing.T) {
		for _, s := range []string{"", ".", "..", "../x", `a\b`} {
			_, err := TranscriptPath("/cfg", project, s)
			require.ErrorIs(t, err, ErrSessionID, s)
		}
	})

	t.Run("no such directory", func(t *testing.T) {
		_, err := TranscriptPath("/cfg", filepath.Join(resolved, "gone"), "s")
		require.ErrorIs(t, err, os.ErrNotExist)
	})
}

func TestSkillDir(t *testing.T) {
	assert.Equal(t, "/p/.claude/skills", SkillDir("/p"))
	assert.Equal(t, "/cfg/skills", UserSkillDir("/cfg"))
}
