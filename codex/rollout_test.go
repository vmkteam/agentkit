package codex

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vmkteam/agentkit/codex/codextest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const thread = "01a2604f-10fc-7ac3-a2b1-7c2a84223693"

// rollout writes a rollout file of the thread under home, on a day.
func rollout(t *testing.T, home, day, thread string, lines ...string) {
	t.Helper()
	dir := filepath.Join(home, "sessions", day)
	require.NoError(t, os.MkdirAll(dir, 0o750))
	var b bytes.Buffer
	for _, l := range lines {
		b.WriteString(l + "\n")
	}
	name := "rollout-" + filepath.Base(day) + "T10-00-00-" + thread + ".jsonl"
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), b.Bytes(), 0o600))
}

func turnContext(model string) string {
	return `{"timestamp":"2026-12-12T10:00:00Z","type":"turn_context","payload":{"cwd":"/work","model":"` + model + `"}}`
}

// shell runs the command of Rollout with CODEX_HOME, if any, and HOME.
func shell(t *testing.T, codexHome, home string) string {
	t.Helper()
	args, err := RolloutArgs(thread)
	require.NoError(t, err)
	cmd := exec.CommandContext(t.Context(), Shell, args...)
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	if codexHome != "" {
		cmd.Env = append(cmd.Env, "CODEX_HOME="+codexHome)
	}
	out, _ := cmd.Output() // no file is exit 1 and no output

	return string(out)
}

func TestRollout(t *testing.T) {
	t.Run("the thread is an argument of the script", func(t *testing.T) {
		args, err := RolloutArgs(thread)
		require.NoError(t, err)
		assert.Equal(t, []string{"-c", rolloutScript, Shell, thread}, args)
	})

	t.Run("not a thread id", func(t *testing.T) {
		for _, id := range []string{"", "--last", "x; rm -rf ~", "../" + thread, thread + "*"} {
			_, err := RolloutArgs(id)
			require.ErrorIs(t, err, ErrThreadID, id)
		}
	})

	t.Run("the last turn context of the latest file of the thread", func(t *testing.T) {
		home := t.TempDir()
		rollout(t, home, "2026/12/11", thread, turnContext("gpt-old"))
		rollout(t, home, "2026/12/12", thread,
			`{"type":"session_meta","payload":{"model_provider":"openai"}}`,
			turnContext("gpt-6-luna"),
			`{"type":"event_msg","payload":{"type":"agent_message"}}`,
			turnContext("gpt-6-sol"))
		rollout(t, home, "2026/12/13", "01a2604f-10fc-7ac3-a2b1-000000000000", turnContext("gpt-other"))

		model, err := RolloutModel([]byte(shell(t, home, t.TempDir())))
		require.NoError(t, err)
		assert.Equal(t, "gpt-6-sol", model, "a turn may switch the model: the last one")
	})

	t.Run("without CODEX_HOME, under the home", func(t *testing.T) {
		home := t.TempDir()
		rollout(t, filepath.Join(home, ".codex"), "2026/12/12", thread, turnContext("gpt-6-luna"))
		model, err := RolloutModel([]byte(shell(t, "", home)))
		require.NoError(t, err)
		assert.Equal(t, "gpt-6-luna", model)
	})

	t.Run("no rollout: nothing", func(t *testing.T) {
		assert.Empty(t, shell(t, t.TempDir(), t.TempDir()))
	})
}

func TestRolloutModel(t *testing.T) {
	t.Run("the turn context of a live run", func(t *testing.T) {
		rec, err := codextest.Load("exec-default-rollout")
		require.NoError(t, err)
		model, err := RolloutModel(rec.Stdout)
		require.NoError(t, err)
		assert.Equal(t, "gpt-6.3-astra", model, "the default of 0.180.0 without a user config")
	})

	model, err := RolloutModel([]byte(turnContext("gpt-6-luna") + "\n"))
	require.NoError(t, err)
	assert.Equal(t, "gpt-6-luna", model)

	for name, out := range map[string]string{
		"nothing":            "",
		"not JSON":           "grep: no such file",
		"not a turn context": `{"type":"session_meta","payload":{"model":"gpt-6-luna"}}`,
		"no model":           `{"type":"turn_context","payload":{"cwd":"/work"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := RolloutModel([]byte(out))
			require.Error(t, err)
		})
	}
}
