package opencode

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInstructionFiles(t *testing.T) {
	// The files are those opencode 2.5.1 put into the system prompt of a run
	// (2026-12-18): of each directory from the root of git down, AGENTS.md,
	// or CLAUDE.md without it; nothing above the root, nothing under the
	// switches of the project.
	base, err := filepath.EvalSymlinks(t.TempDir()) // the files come out by their real paths
	require.NoError(t, err)
	for rel, content := range map[string]string{
		"AGENTS.md":              "above the root",
		"repo/.git/HEAD":         "",
		"repo/CLAUDE.md":         "root",
		"repo/a/AGENTS.md":       "a",
		"repo/a/CLAUDE.md":       "a, after AGENTS.md",
		"repo/a/b/CONTEXT.md":    "not read",
		"repo/a/b/c/AGENTS.md/x": "a directory of that name",
		"nogit/AGENTS.md":        "above a directory outside git",
		"nogit/x/CLAUDE.md":      "x",
	} {
		path := filepath.Join(base, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	path := func(rel ...string) []string {
		out := make([]string, len(rel))
		for i, r := range rel {
			out[i] = filepath.Join(base, r)
		}

		return out
	}
	deep := filepath.Join(base, "repo", "a", "b", "c")

	for _, tt := range []struct {
		name string
		dir  string
		env  []string
		want []string
	}{
		{"the root first, CLAUDE.md without AGENTS.md", deep, []string{}, path("repo/CLAUDE.md", "repo/a/AGENTS.md")},
		{"the switch of Claude Code", deep, []string{"OPENCODE_DISABLE_CLAUDE_CODE=1"}, path("repo/a/AGENTS.md")},
		{"the switch of its prompt", deep, []string{"OPENCODE_DISABLE_CLAUDE_CODE_PROMPT=TRUE"}, path("repo/a/AGENTS.md")},
		{"a switch that is not on", deep, []string{"OPENCODE_DISABLE_CLAUDE_CODE=0", "OPENCODE_DISABLE_CLAUDE_CODE_PROMPT=yes"},
			path("repo/CLAUDE.md", "repo/a/AGENTS.md")},
		{"the last of a key wins", deep, []string{"OPENCODE_DISABLE_CLAUDE_CODE=1", "OPENCODE_DISABLE_CLAUDE_CODE=0"},
			path("repo/CLAUDE.md", "repo/a/AGENTS.md")},
		{"no files of the project, as under Isolated", deep, (Exec{Isolated: true}).Env()[1:], nil},
		{"the old name of the switch", deep, []string{"OPENCODE_DISABLE_PROJECT_CONFIG=true"}, nil},
		{"outside git, the directory alone", filepath.Join(base, "nogit", "x"), []string{}, path("nogit/x/CLAUDE.md")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := InstructionFiles(tt.dir, tt.env)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("a link to a directory: the files of the real one", func(t *testing.T) {
		link := filepath.Join(base, "link")
		require.NoError(t, os.Symlink(deep, link))
		got, err := InstructionFiles(link, []string{})
		require.NoError(t, err)
		assert.Equal(t, path("repo/CLAUDE.md", "repo/a/AGENTS.md"), got)
	})

	t.Run("a directory not there", func(t *testing.T) {
		_, err := InstructionFiles(filepath.Join(base, "none"), []string{})
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("the environment of the process", func(t *testing.T) {
		t.Setenv("OPENCODE_DISABLE_CLAUDE_CODE", "true")
		got, err := InstructionFiles(deep, nil)
		require.NoError(t, err)
		assert.Equal(t, path("repo/a/AGENTS.md"), got)
	})
}
