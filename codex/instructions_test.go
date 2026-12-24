package codex

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInstructionFiles(t *testing.T) {
	// The files are those Codex 0.179 put into the request of a turn
	// (2026-12-18): of each directory from the root down, the first of
	// AGENTS.override.md, AGENTS.md and the fallback names, in their order.
	base, err := filepath.EvalSymlinks(t.TempDir()) // the files come out by their real paths
	require.NoError(t, err)
	home := filepath.Join(base, "home")
	repo := filepath.Join(base, "repo")
	tree(t, base, map[string]string{
		"AGENTS.md":                      "above the root",
		"repo/.git/":                     "",
		"repo/AGENTS.md":                 "root",
		"repo/CLAUDE.md":                 "root, after AGENTS.md",
		"repo/a/CLAUDE.md":               "a",
		"repo/a/b/AGENTS.override.md":    "b, over its AGENTS.md",
		"repo/a/b/AGENTS.md":             "b",
		"repo/a/b/c/GEMINI.md":           "c",
		"repo/a/b/c/CLAUDE.md":           "c, the second fallback",
		"repo/a/b/c/d/AGENTS.md/":        "", // a directory
		"nogit/AGENTS.md":                "above a directory outside git",
		"nogit/x/CLAUDE.md":              "x",
		"home/AGENTS.md":                 "the user's",
		"home/config.toml":               "",
		"trusted/.git/":                  "",
		"trusted/.codex/config.toml":     "project_doc_fallback_filenames = [\"NOTES.md\"]\n",
		"trusted/NOTES.md":               "notes",
		"trusted/sub/.codex/config.toml": "project_doc_max_bytes = 4096\n",
		"untrusted/.git/":                "",
		"untrusted/.codex/config.toml":   "project_doc_max_bytes = 0\n",
		"untrusted/AGENTS.md":            "untrusted",
	})
	user := func(t *testing.T, config string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0o600))
	}
	path := func(rel ...string) []string {
		out := make([]string, len(rel))
		for i, r := range rel {
			out[i] = filepath.Join(base, r)
		}

		return out
	}

	t.Run("no fallback names", func(t *testing.T) {
		user(t, "")
		got, err := instructionFiles(filepath.Join(repo, "a", "b", "c", "d"), home, noSystem(t))
		require.NoError(t, err)
		assert.Equal(t, path("repo/AGENTS.md", "repo/a/b/AGENTS.override.md"), got, "the root first, nothing above it, CLAUDE.md not read")
	})

	t.Run("the fallback names of the user, in order", func(t *testing.T) {
		user(t, "project_doc_fallback_filenames = [\"GEMINI.md\", \"CLAUDE.md\"]\n")
		got, err := instructionFiles(filepath.Join(repo, "a", "b", "c", "d"), home, noSystem(t))
		require.NoError(t, err)
		assert.Equal(t, path("repo/AGENTS.md", "repo/a/CLAUDE.md", "repo/a/b/AGENTS.override.md", "repo/a/b/c/GEMINI.md"), got)
	})

	t.Run("outside git, the directory alone", func(t *testing.T) {
		user(t, "project_doc_fallback_filenames = [\"CLAUDE.md\"]\n")
		got, err := instructionFiles(filepath.Join(base, "nogit", "x"), home, noSystem(t))
		require.NoError(t, err)
		assert.Equal(t, path("nogit/x/CLAUDE.md"), got)
	})

	t.Run("the keys of a trusted project, the nearest layer first", func(t *testing.T) {
		user(t, trust(map[string]string{filepath.Join(base, "trusted"): TrustTrusted}))
		got, err := instructionFiles(filepath.Join(base, "trusted", "sub"), home, noSystem(t))
		require.NoError(t, err)
		assert.Equal(t, path("trusted/NOTES.md"), got)
	})

	t.Run("a link to a subdirectory keeps the parent's config", func(t *testing.T) {
		user(t, trust(map[string]string{filepath.Join(base, "trusted"): TrustTrusted}))
		link := filepath.Join(base, "alias")
		require.NoError(t, os.Symlink(filepath.Join(base, "trusted", "sub"), link))
		got, err := instructionFiles(link, home, noSystem(t))
		require.NoError(t, err)
		assert.Equal(t, path("trusted/NOTES.md"), got)
	})

	t.Run("no project docs: project_doc_max_bytes = 0", func(t *testing.T) {
		user(t, "project_doc_max_bytes = 0\n")
		got, err := instructionFiles(repo, home, noSystem(t))
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("the keys of a project not trusted are not read", func(t *testing.T) {
		user(t, "")
		got, err := instructionFiles(filepath.Join(base, "untrusted"), home, noSystem(t))
		require.NoError(t, err)
		assert.Equal(t, path("untrusted/AGENTS.md"), got)
	})

	t.Run("a link to a directory: the files of the real one", func(t *testing.T) {
		user(t, "")
		link := filepath.Join(base, "link")
		require.NoError(t, os.Symlink(filepath.Join(repo, "a", "b"), link))
		got, err := instructionFiles(link, home, noSystem(t))
		require.NoError(t, err)
		assert.Equal(t, path("repo/AGENTS.md", "repo/a/b/AGENTS.override.md"), got)
	})

	t.Run("a directory not there", func(t *testing.T) {
		user(t, "")
		_, err := instructionFiles(filepath.Join(repo, "none"), home, noSystem(t))
		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("a config Codex cannot read", func(t *testing.T) {
		user(t, "project_doc_max_bytes = \n")
		_, err := instructionFiles(repo, home, noSystem(t))
		require.Error(t, err)
	})
}
