package file

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	b, err := Read(path)
	require.NoError(t, err, "a file not there")
	assert.Nil(t, b)
	_, err = Read(dir)
	require.Error(t, err, "a directory")

	require.NoError(t, os.WriteFile(path, []byte("1"), 0o600))
	s, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, Snapshot{Path: path, Data: []byte("1")}, s)
	_, err = Load(dir)
	require.Error(t, err)

	t.Run("a snapshot writes over itself only", func(t *testing.T) {
		changed, err := s.Save(path, []byte("2"))
		require.NoError(t, err)
		assert.True(t, changed)
		assert.Equal(t, []byte("2"), s.Data, "what it wrote")
		changed, err = s.Save(path, []byte("2"))
		require.NoError(t, err)
		assert.False(t, changed)

		require.NoError(t, os.WriteFile(path, []byte("theirs"), 0o600))
		_, err = s.Save(path, []byte("3"))
		require.ErrorIs(t, err, ErrChanged)
		other := filepath.Join(dir, "other")
		_, err = s.Save(other, []byte("3"))
		require.NoError(t, err, "another path is not checked")
		assert.Equal(t, []byte("2"), s.Data, "nor taken")
	})
}

func TestReadRefuses(t *testing.T) {
	dir := t.TempDir()
	link := func(name, target string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.Symlink(target, path))

		return path
	}
	big := filepath.Join(dir, "big")
	f, err := os.Create(big)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(readMax+1)) // a hole: no bytes on the disk
	require.NoError(t, f.Close())
	tests := []struct{ name, path string }{
		{"a device without an end", link("zero", "/dev/zero")},
		{"over the limit", big},
		{"a directory", link("dir", dir)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Read(tt.path)
			require.Error(t, err)
			_, err = Save(tt.path, []byte("x"), false, nil)
			require.Error(t, err)
		})
	}
}

func TestSaveInRepository(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "theirs")
	require.NoError(t, os.WriteFile(secret, []byte("x"), 0o600))
	mkdir := func(t *testing.T, elem ...string) string {
		t.Helper()
		dir := filepath.Join(elem...)
		require.NoError(t, os.MkdirAll(dir, 0o750))

		return dir
	}
	link := func(t *testing.T, target, at string) {
		t.Helper()
		require.NoError(t, os.Symlink(target, at))
	}
	repo := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		mkdir(t, dir, ".git")

		return dir
	}
	// worktree is a worktree of repo at dir, as git lays one out.
	worktree := func(t *testing.T, repo, dir string) string {
		t.Helper()
		mkdir(t, dir)
		meta := mkdir(t, repo, ".git", "worktrees", "wt")
		require.NoError(t, os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+meta+"\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(meta, "commondir"), []byte("../..\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(meta, "gitdir"), []byte(filepath.Join(dir, ".git")+"\n"), 0o600))

		return dir
	}
	tests := []struct {
		name string
		path func(t *testing.T) string // of the file to write
		ok   bool
	}{
		{"a file of its own", func(t *testing.T) string { return filepath.Join(repo(t), ".claude", "settings.json") }, true},
		{"a link inside", func(t *testing.T) string {
			path := filepath.Join(repo(t), "settings.json")
			link(t, "shared/s.json", path)

			return path
		}, true},
		{"a link to a file outside", func(t *testing.T) string {
			path := filepath.Join(repo(t), "settings.json")
			link(t, secret, path)

			return path
		}, false},
		{"to one not there yet", func(t *testing.T) string {
			path := filepath.Join(repo(t), "settings.json")
			link(t, filepath.Join(outside, "new"), path)

			return path
		}, false},
		{"by a relative path up", func(t *testing.T) string {
			path := filepath.Join(repo(t), "settings.json")
			link(t, "../up", path)

			return path
		}, false},
		{"a directory that is a link outside", func(t *testing.T) string {
			dir := repo(t)
			link(t, outside, filepath.Join(dir, ".claude"))

			return filepath.Join(dir, ".claude", "settings.json")
		}, false},
		{"a directory that is a link into another repository", func(t *testing.T) string {
			dir, other := repo(t), repo(t)
			link(t, other, filepath.Join(dir, ".claude"))

			return filepath.Join(dir, ".claude", "settings.json")
		}, false},
		{"through a link to a directory of the repository", func(t *testing.T) string {
			sub, at := mkdir(t, repo(t), "sub"), filepath.Join(t.TempDir(), "project")
			link(t, sub, at)
			link(t, secret, filepath.Join(sub, "settings.json"))

			return filepath.Join(at, "settings.json")
		}, false},
		{"a worktree to its main checkout", func(t *testing.T) string {
			main := repo(t)
			wt := worktree(t, main, filepath.Join(t.TempDir(), "wt"))
			link(t, mkdir(t, main, ".claude"), filepath.Join(wt, ".claude"))

			return filepath.Join(wt, ".claude", "settings.local.json")
		}, true},
		{"a worktree inside the main checkout", func(t *testing.T) string {
			main := repo(t)
			wt := worktree(t, main, filepath.Join(main, ".claude", "worktrees", "wt"))
			link(t, filepath.Join(main, ".claude", "settings.local.json"), filepath.Join(wt, "settings.local.json"))

			return filepath.Join(wt, "settings.local.json")
		}, true},
		{"a worktree to somewhere else", func(t *testing.T) string {
			wt := worktree(t, repo(t), filepath.Join(t.TempDir(), "wt"))
			link(t, secret, filepath.Join(wt, "settings.json"))

			return filepath.Join(wt, "settings.json")
		}, false},
		{"a .git file that names a repository which does not know it", func(t *testing.T) string {
			main, dir := repo(t), t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: "+mkdir(t, main, ".git", "worktrees", "x")+"\n"), 0o600))
			link(t, filepath.Join(main, "file"), filepath.Join(dir, "settings.json"))

			return filepath.Join(dir, "settings.json")
		}, false},
		{"outside git", func(t *testing.T) string {
			path := filepath.Join(t.TempDir(), "settings.json")
			link(t, filepath.Join(t.TempDir(), "dotfile"), path)

			return path
		}, true},
		{"a home directory that is a checkout itself", func(t *testing.T) string {
			home := repo(t)
			t.Setenv("HOME", home)
			link(t, filepath.Join(t.TempDir(), "dotfile"), filepath.Join(home, "settings.json"))

			return filepath.Join(home, "settings.json")
		}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Save(tt.path(t), []byte("y"), false, nil)
			if tt.ok {
				require.NoError(t, err)

				return
			}
			require.ErrorIs(t, err, ErrOutside)
			left, err := os.ReadDir(outside)
			require.NoError(t, err)
			require.Len(t, left, 1)
			b, err := os.ReadFile(secret)
			require.NoError(t, err)
			assert.Equal(t, "x", string(b))
		})
	}
}

func TestReal(t *testing.T) {
	dir := t.TempDir()
	want, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	require.NoError(t, os.Symlink(dir, filepath.Join(dir, "..", filepath.Base(dir)+"-link")))
	got, err := Real(filepath.Join(dir, "..", filepath.Base(dir)+"-link"))
	require.NoError(t, err)
	assert.Equal(t, want, got)
	_, err = Real(filepath.Join(dir, "none"))
	require.Error(t, err)
}

func TestGitRoot(t *testing.T) {
	dir := t.TempDir()
	if root, ok := GitRoot(dir); ok {
		t.Skipf("the temporary directory is in a git checkout at %s", root)
	}
	repo := filepath.Join(dir, "repo")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(repo, "a", "b"), 0o700))
	worktree := filepath.Join(repo, "a", "wt")
	require.NoError(t, Replace(filepath.Join(worktree, ".git"), []byte("gitdir: ../../.git/worktrees/wt\n"), 0o600))

	for _, tt := range []struct {
		name, dir, root string
	}{
		{"the root itself", repo, repo},
		{"a directory deep in it", filepath.Join(repo, "a", "b"), repo},
		{"a worktree in it, .git a file", worktree, worktree},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root, ok := GitRoot(tt.dir)
			assert.True(t, ok)
			assert.Equal(t, tt.root, root)
		})
	}

	t.Run("outside git", func(t *testing.T) {
		root, ok := GitRoot(dir)
		assert.False(t, ok)
		assert.Empty(t, root)
	})
}

func TestFirstOf(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{"A.md", "B.md", "x/B.md", "x/y/A.md/dir", "x/y/z/C.md"} {
		require.NoError(t, Replace(filepath.Join(root, rel), []byte("."), 0o600))
	}
	deep := filepath.Join(root, "x", "y", "z")
	names := []string{"A.md", "B.md"}

	assert.Equal(t, []string{filepath.Join(root, "A.md"), filepath.Join(root, "x", "B.md")}, FirstOf(deep, root, names),
		"the root first, the first name there, a directory of that name not a file")
	assert.Equal(t, []string{filepath.Join(root, "x", "B.md")}, FirstOf(deep, filepath.Join(root, "x"), names), "nothing above root")
	assert.Equal(t, []string{filepath.Join(deep, "C.md")}, FirstOf(deep, deep, []string{"C.md"}), "dir alone")
	assert.Empty(t, FirstOf(deep, root, nil))
}

func TestSave(t *testing.T) {
	t.Run("new, then equal, then changed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "a", "f")
		changed, err := Save(path, []byte("1"), true, nil)
		require.NoError(t, err, "nothing read, nothing there")
		assert.True(t, changed)

		changed, err = Save(path, []byte("1"), true, []byte("1"))
		require.NoError(t, err)
		assert.False(t, changed, "an equal file is left alone")

		changed, err = Save(path, []byte("2"), true, []byte("1"))
		require.NoError(t, err)
		assert.True(t, changed)
		b, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "2", string(b))
	})

	t.Run("written since it was read", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "f")
		require.NoError(t, os.WriteFile(path, []byte("theirs"), 0o600))
		_, err := Save(path, []byte("ours"), true, []byte("old"))
		require.ErrorIs(t, err, ErrChanged)
		_, err = Save(path, []byte("ours"), true, nil)
		require.ErrorIs(t, err, ErrChanged, "made since it was read missing")

		changed, err := Save(path, []byte("ours"), false, nil)
		require.NoError(t, err, "without the check")
		assert.True(t, changed)
	})

	t.Run("through a chain of links, the mode kept", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "real")
		require.NoError(t, os.WriteFile(target, []byte("x"), 0o640))
		require.NoError(t, os.Symlink("real", filepath.Join(dir, "l1")))
		require.NoError(t, os.Symlink("l1", filepath.Join(dir, "l2")))
		assert.Equal(t, target, Target(filepath.Join(dir, "l2")))

		_, err := Save(filepath.Join(dir, "l2"), []byte("y"), false, nil)
		require.NoError(t, err)
		info, err := os.Lstat(filepath.Join(dir, "l2"))
		require.NoError(t, err)
		assert.Equal(t, os.ModeSymlink, info.Mode().Type())
		info, err = os.Stat(target)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o640), info.Mode().Perm())
	})

	t.Run("a directory that cannot be made", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(blocker, nil, 0o600))
		_, err := Save(filepath.Join(blocker, "f"), []byte("x"), false, nil)
		require.Error(t, err)
	})
}

func TestRemoveChanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	require.NoError(t, os.WriteFile(path, []byte("new"), 0o600))
	require.ErrorIs(t, Remove(path, []byte("old")), ErrChanged)
	assert.FileExists(t, path)
}
