//go:build live && unix

package e2e

import (
	"encoding/json"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/internal/livetest"
	"github.com/vmkteam/agentkit/internal/proc"
	"github.com/vmkteam/agentkit/opencode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// standInContext is the context the config gives the model of the stand-in.
const standInContext = 100000

// standInModel is the model of the stand-in, as the config of standInService
// names it.
var standInModel = opencode.ModelRef{ProviderID: "agentkit", ID: livetest.LLMModel}

// standInService starts a service of the test whose model is a stand-in of
// the test: no login, no tokens spent. The config goes to the service's
// XDG_CONFIG_HOME; env is the service's, with more on top.
func standInService(t *testing.T, llm *livetest.LLM, more ...string) (opencode.Endpoint, []string) {
	t.Helper()
	env := append(serviceEnv(t), llmKeyEnv+"="+llm.Token)
	env = append(env, more...)
	cfg, _ := proc.Getenv(env, "XDG_CONFIG_HOME")
	config, err := json.Marshal(map[string]any{
		"model": standInModel.String(), "autoupdate": false, "share": "disabled",
		"provider": standInProvider(llm, map[string]any{
			"name": "fake", "limit": map[string]any{"context": standInContext, "output": 8000},
		}),
	})
	require.NoError(t, err)
	writeFile(t, filepath.Join(cfg, "opencode"), "opencode.json", string(config))

	return startService(t, env), env
}

// standInProvider is the provider of standInModel in a config of opencode:
// llm with its one model, the key by {env:llmKeyEnv}.
func standInProvider(llm *livetest.LLM, model map[string]any) map[string]any {
	return map[string]any{standInModel.ProviderID: map[string]any{
		"npm": "@ai-sdk/openai-compatible", "name": "agentkit",
		"options": map[string]any{"baseURL": llm.URL, "apiKey": "{env:" + llmKeyEnv + "}"},
		"models":  map[string]any{standInModel.ID: model},
	}}
}

// startService starts the service of env on a port of its own and stops it
// at the end of the test.
func startService(t *testing.T, env []string) opencode.Endpoint {
	t.Helper()
	ep, err := opencode.StartService(t.Context(), env, opencode.ServiceOptions{Port: freePort(t)})
	require.NoError(t, err)
	stopAtEnd(t, ep)

	return ep
}

// TestLiveOpencodeSessionTUI runs the TUI of a person in tmux on a session a
// consumer made in the service, whose model is a stand-in. The person sends
// the prompt the TUI was given, and the consumer sees the turn: the TUI is on
// the service, its flags OnService kept. The context the TUI shows is
// ContextUsed of the tokens of the step the consumer got.
func TestLiveOpencodeSessionTUI(t *testing.T) {
	for _, bin := range []string{opencode.Bin, "tmux", "git"} {
		livetest.Need(t, bin)
	}
	before := servicePIDs(t)
	llm := livetest.NewLLM(t)
	llm.SetUsage(livetest.Usage{Input: 40000, Cached: 30000, Output: 1000})
	ep, env := standInService(t, llm)
	proj := resolved(t, t.TempDir())
	git(t, proj, "init", "-q")

	sc := dialService(t, ep)
	ctx := t.Context()
	s, err := sc.CreateSession(ctx, opencode.SessionCreate{Title: "agentkit live tui", Model: &standInModel, Location: &opencode.Location{Directory: proj}})
	require.NoError(t, err)

	kept, dropped, prompt := opencode.OnService([]string{"--auto", "--log-level", "error", "-s", "ses_other", "--prompt=-say the word", "--standalone", "/elsewhere"})
	assert.Equal(t, []string{"--log-level", "error"}, kept)
	assert.Equal(t, []string{"--auto", "-s", "ses_other", "--standalone", "/elsewhere"}, dropped)
	assert.Equal(t, "-say the word", prompt, "a dash in it: Args joins it to its flag")
	tui := opencode.TUI{Session: s.ID, Server: ep.URL, Prompt: prompt, Extra: kept}
	tuiEnv := make([]string, 0, len(serviceHomes)+1)
	tuiEnv = append(tuiEnv, opencode.PasswordEnv+"="+ep.Password)
	for _, kv := range serviceHomes {
		v, _ := proc.Getenv(env, kv[0])
		tuiEnv = append(tuiEnv, kv[0]+"="+v)
	}
	tm := startTUI(t, t.TempDir(), tuiEnv, append([]string{opencode.Bin}, tui.Args()...))

	// With a session the prompt waits in the input: the person sends it. An
	// Enter before the TUI is ready is lost, and one on the empty input after
	// the prompt went does nothing: Enter again until the answer comes. The
	// screen before the events: it shows why, if the turn never comes.
	used := regexp.MustCompile(`(\d+)% used`)
	var shown []string
	var sent time.Time
	tm.waitFor(time.Minute, "the answer and the context in the TUI", func() bool {
		screen := tm.screen()
		shown = used.FindStringSubmatch(screen)
		if strings.Contains(screen, llm.Word) && shown != nil {
			return true
		}
		if strings.Contains(screen, prompt) && time.Since(sent) > 2*time.Second {
			tm.keys("Enter")
			sent = time.Now()
		}

		return false
	})

	ns := sc.turn(t, s.ID)
	require.Equal(t, opencode.NotifyExecutionSucceeded, ns[len(ns)-1].Type, "the turn of the TUI's prompt")
	var in opencode.InboxEnqueued
	require.True(t, find(t, ns, opencode.NotifyInboxEnqueued, &in))
	assert.Equal(t, opencode.InputUser, in.Item.Type)
	assert.Equal(t, prompt, in.Item.Payload.Text)
	assert.Contains(t, texts(t, ns), llm.Word)
	var step opencode.StepEnded
	require.True(t, find(t, ns, opencode.NotifyStepEnded, &step))
	assert.Equal(t, 41000, step.Tokens.Total(), "the input with the cache and the output")
	models, err := sc.Models(ctx, proj)
	require.NoError(t, err)
	i := slices.IndexFunc(models, func(m opencode.Model) bool { return m.ProviderID == standInModel.ProviderID && m.ID == standInModel.ID })
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, standInContext, models[i].Limit.Context)
	want := int(math.Round(step.Tokens.ContextUsed(models[i].Limit.Context)))
	assert.Equal(t, 41, want)

	got, err := strconv.Atoi(shown[1])
	require.NoError(t, err)
	assert.Equal(t, want, got, "ContextUsed is what the TUI shows")
	// The TUI shortens a long path to its last two names.
	tail := filepath.Join(filepath.Base(filepath.Dir(proj)), filepath.Base(proj))
	assert.Contains(t, tm.screen(), tail+":", "the TUI is in the directory of the session, not its own")

	tm.kill()
	stopService(t, ep)
	assert.ElementsMatch(t, before, servicePIDs(t), "the TUI started no service of its own")
}

// TestLiveOpencodeSessionSkills writes a skill of one name in two of the
// directories opencode reads, for each pair in the order SkillDir tells, and
// checks by GET /api/skill which one wins; then that
// OPENCODE_DISABLE_CLAUDE_CODE takes off those of .claude. The service has
// a home of its own: the skills of the user's are not read.
func TestLiveOpencodeSessionSkills(t *testing.T) {
	livetest.Need(t, opencode.Bin)
	env := serviceEnv(t)
	home, _ := proc.Getenv(env, "HOME")
	user, err := opencode.UserSkillDir(env)
	require.NoError(t, err)
	proj := resolved(t, t.TempDir())
	dirs := []string{
		opencode.SkillDir(proj),
		filepath.Join(proj, ".opencode", "skill"),
		user,
		filepath.Join(proj, ".agents", "skills"),
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(proj, ".claude", "skills"),
		filepath.Join(home, ".claude", "skills"),
	}
	// skill writes a skill and gives the real path of its SKILL.md, as the
	// service gives it.
	skill := func(dir, name string) string {
		writeFile(t, filepath.Join(dir, name), "SKILL.md", "---\nname: "+name+"\ndescription: agentkit live\n---\nThe body.\n")

		return resolvedOr(filepath.Join(dir, name, "SKILL.md"))
	}
	want := map[string]string{} // the skill of each name, by where it is
	for i := range len(dirs) - 1 {
		name := "pair-" + strconv.Itoa(i)
		want[name] = skill(dirs[i], name)
		skill(dirs[i+1], name)
	}
	want["last"] = skill(dirs[len(dirs)-1], "last")

	// read waits for the list to have as many skills as expect: the service
	// fills it in the background.
	read := func(t *testing.T, env []string, expect map[string]string) map[string]string {
		t.Helper()
		ep := startService(t, env)
		sc := opencode.NewClient(ep, opencode.ClientOptions{})
		got := map[string]string{}
		assert.EventuallyWithT(t, func(c *assert.CollectT) {
			skills, err := sc.Skills(t.Context(), proj)
			require.NoError(c, err)
			clear(got)
			for _, s := range skills {
				if !s.Builtin() {
					got[s.ID] = resolvedOr(s.Path)
				}
			}
			assert.GreaterOrEqual(c, len(got), len(expect))
		}, 10*time.Second, 100*time.Millisecond, "the skills of the directory")

		return got
	}

	t.Run("the order", func(t *testing.T) {
		assert.Equal(t, want, read(t, env, want))
	})

	t.Run("without the skills of Claude Code", func(t *testing.T) {
		noClaude := maps.Clone(want)
		delete(noClaude, "last")
		delete(noClaude, "pair-5") // both in .claude
		state := t.TempDir()       // a service of its own, not the one above
		got := read(t, append(slices.Clone(env), "XDG_STATE_HOME="+state, "OPENCODE_DISABLE_CLAUDE_CODE=1"), noClaude)
		for name, path := range got {
			assert.NotContains(t, path, string(os.PathSeparator)+".claude"+string(os.PathSeparator), name)
		}
		assert.Equal(t, noClaude, got)
	})
}
