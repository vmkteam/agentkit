//go:build live && unix

package e2e

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/internal/livetest"
	"github.com/vmkteam/agentkit/internal/tomledit"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// llmKeyEnv carries the token of the stand-in model to the daemon.
const llmKeyEnv = "AGENTKIT_LIVE_LLM_KEY"

// TestLiveCodexSessionTUI runs the TUI of a person in tmux on the shared
// daemon of an empty CODEX_HOME, whose model is a stand-in of the test: no
// login, no tokens spent. The consumer starts a thread on the daemon, the TUI
// continues it with a prompt, and the consumer sees the turn: the TUI is on
// the daemon, its flags OnDaemon kept. The context the TUI shows in /status
// is ContextUsed of the tokens the consumer got.
func TestLiveCodexSessionTUI(t *testing.T) {
	for _, bin := range []string{codex.Bin, "tmux", "git"} {
		livetest.Need(t, bin)
	}
	llm := livetest.NewLLM(t)
	llm.SetUsage(livetest.Usage{Input: 40000, Cached: 30000, Output: 1000})
	home, proj := t.TempDir(), resolved(t, t.TempDir())
	git(t, proj, "init", "-q")
	writeFile(t, home, "config.toml", standInConfig(llm, proj))
	env := []string{llmKeyEnv + "=" + llm.Token}
	startDaemon(t, home, env)

	lc := dialLive(t, codex.SocketPath(home))
	ctx := t.Context()
	th, err := lc.ThreadStart(ctx, codex.ThreadStartParams{Cwd: proj, ApprovalPolicy: codex.ApprovalNever, Sandbox: codex.SandboxReadOnly})
	require.NoError(t, err)
	// The name writes the thread to disk: codex resume looks it up there.
	require.NoError(t, lc.ThreadNameSet(ctx, th.ID, "agentkit live tui"))

	const prompt = "-say the word"
	kept, dropped, rest := codex.OnDaemon([]string{"-c", "model_context_window=1000", "--profile=p", "--no-alt-screen", "--approve-for-me", "--", prompt})
	assert.Equal(t, []string{"--no-alt-screen", "--approve-for-me"}, kept)
	assert.Equal(t, []string{"-c", "model_context_window=1000", "--profile=p"}, dropped)
	assert.Equal(t, []string{prompt}, rest)
	tui := codex.TUI{Session: th.ID, Dir: proj, Extra: kept, Prompt: strings.Join(rest, " ")}
	tm := startTUI(t, proj, append([]string{codex.HomeEnv + "=" + home}, env...), append([]string{codex.Bin}, tui.Args()...))

	ofThread := func(m codex.Message) bool { return threadOf(m) == th.ID }
	lc.wait(t, codex.NotifyItemCompleted, func(m codex.Message) bool {
		var e codex.ItemEvent

		return ofThread(m) && json.Unmarshal(m.Params, &e) == nil && e.Item.Type == codex.ItemUserMessage && e.Item.UserText() == prompt
	})
	var usage codex.TokenUsageUpdated
	require.NoError(t, json.Unmarshal(lc.wait(t, codex.NotifyTokenUsageUpdated, ofThread).Params, &usage))
	u := usage.TokenUsage
	assert.Equal(t, 95000, u.ModelContextWindow, "95% of model_context_window")
	assert.Equal(t, 41000, u.Last.TotalTokens)
	assert.Contains(t, lc.turnDone(t, th.ID).Text(), llm.Word)

	left := regexp.MustCompile(`(\d+)% left`)
	tm.waitFor(time.Minute, "the answer in the TUI", func() bool { return strings.Contains(tm.screen(), llm.Word) })
	tm.typeLine("/status")
	var status []string
	tm.waitFor(30*time.Second, "the context in /status", func() bool {
		status = left.FindStringSubmatch(tm.screen())

		return status != nil
	})
	t.Logf("/status: %s; ContextUsed %.2f", status[0], u.ContextUsed())
	assert.Equal(t, strconv.Itoa(int(math.Round(100-u.ContextUsed()))), status[1])
}

// TestLiveCodexSessionSkills checks the directories of skills on an
// app-server of an empty CODEX_HOME and HOME: those of SkillDir from the
// root of the repository down and of UserSkillDir.
func TestLiveCodexSessionSkills(t *testing.T) {
	livetest.Need(t, codex.Bin)
	livetest.Need(t, "git")
	home, repo := resolved(t, t.TempDir()), resolved(t, t.TempDir())
	sub := filepath.Join(repo, "sub")
	git(t, repo, "init", "-q")
	skill := func(dir, name string) {
		writeFile(t, dir, name+"/SKILL.md", "---\nname: "+name+"\ndescription: The skill "+name+".\n---\nNothing.\n")
	}
	skill(codex.SkillDir(repo), "agentkit-repo")
	skill(codex.SkillDir(sub), "agentkit-sub")
	skill(filepath.Join(repo, ".claude", "skills"), "agentkit-claude")
	skill(codex.UserSkillDir(home), "agentkit-user")

	// HOME apart: ~/.agents/skills of the machine is read too
	lc := dialLive(t, configServer(t, home, "HOME="+t.TempDir()))
	var res struct {
		Data []struct {
			Cwd    string `json:"cwd"`
			Skills []struct {
				Name  string `json:"name"`
				Path  string `json:"path"`
				Scope string `json:"scope"`
			} `json:"skills"`
		} `json:"data"`
	}
	require.NoError(t, lc.Call(t.Context(), "skills/list", map[string]any{"cwds": []string{repo, sub}, "forceReload": true}, &res))
	require.Len(t, res.Data, 2)
	want := map[string][2]string{
		"agentkit-repo": {"repo", filepath.Join(codex.SkillDir(repo), "agentkit-repo", "SKILL.md")},
		"agentkit-user": {"user", filepath.Join(codex.UserSkillDir(home), "agentkit-user", "SKILL.md")},
	}
	for i, e := range res.Data {
		got := make(map[string][2]string)
		for _, s := range e.Skills {
			path := resolvedOr(s.Path)
			if s.Scope != "system" && (strings.HasPrefix(path, repo) || strings.HasPrefix(path, home)) { // not those of /etc/codex
				got[s.Name] = [2]string{s.Scope, path}
			}
		}
		if i == 1 {
			want["agentkit-sub"] = [2]string{"repo", filepath.Join(codex.SkillDir(sub), "agentkit-sub", "SKILL.md")}
		}
		assert.Equal(t, want, got, "the skills of %s; not .claude/skills", e.Cwd)
	}
}

// resolvedOr is path with its links resolved, or as it is.
func resolvedOr(path string) string {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}

	return path
}

// standInConfig is config.toml of a CODEX_HOME whose model is the stand-in
// llm, with a window of 100000, that trusts proj and keeps the daemon off
// the network: no updates, plugins or analytics.
func standInConfig(llm *livetest.LLM, proj string) string {
	return "check_for_update_on_startup = false\n" +
		"model = " + tomledit.String(livetest.LLMModel) + "\n" +
		"model_provider = \"agentkit\"\n" +
		"model_context_window = 100000\n" +
		"[model_providers.agentkit]\n" +
		"name = \"agentkit\"\n" +
		"base_url = " + tomledit.String(llm.URL) + "\n" +
		"wire_api = \"responses\"\n" +
		"env_key = \"" + llmKeyEnv + "\"\n" +
		"[analytics]\nenabled = false\n" +
		"[feedback]\nenabled = false\n" +
		"[features]\ndaemon_updates = false\nplugins = false\n" +
		"[projects." + tomledit.String(proj) + "]\ntrust_level = \"trusted\"\n"
}

// startDaemon starts the daemon of home with env over that of the test, and
// stops it at the end.
func startDaemon(t *testing.T, home string, env []string) {
	t.Helper()
	t.Cleanup(func() { stopDaemon(t, home) })
	d, err := codex.StartDaemon(t.Context(), home, append(os.Environ(), env...))
	require.NoError(t, err)
	require.True(t, d.IsRunning(), "%+v", d)
}
