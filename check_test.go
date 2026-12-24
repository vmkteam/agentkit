package agentkit

import (
	"context"
	"io"
	"os/exec"
	"testing"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/opencode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStateOf(t *testing.T) {
	for _, tt := range []struct {
		h     Harness
		v     string
		state InstallState
	}{
		{Codex, codex.TestedVersion, Tested},
		{Codex, "0.180.1", Untested},
		{Codex, "0.177.4", Tested},
		{Codex, "0.162.1", Outdated},
		{Opencode, "v" + opencode.TestedVersion, Tested},
		{Codex, "", Missing},
		{Codex, "0.180.0 (Mac OS 26.6.0; arm64)", Missing},
		{Codex, "codex-cli 0.180.0", Missing},
		{"aider", "1.0.0", Missing},
	} {
		assert.Equal(t, tt.state, StateOf(tt.h, tt.v), "%s %s", tt.h, tt.v)
	}
}

func TestCheck(t *testing.T) {
	tests := []struct {
		name    string
		h       Harness
		out     string
		version string
		state   InstallState
	}{
		{"claude, the tested release", Claude, claude.TestedVersion + " (Claude Code)\n", claude.TestedVersion, Tested},
		{"claude, newer", Claude, "2.2.0 (Claude Code)\n", "2.2.0", Untested},
		{"claude, between the oldest and the tested", Claude, "2.1.300 (Claude Code)\n", "2.1.300", Tested},
		{"claude, too old", Claude, "2.1.100 (Claude Code)\n", "2.1.100", Outdated},
		{"codex", Codex, "codex-cli " + codex.TestedVersion + "\n", codex.TestedVersion, Tested},
		{"codex, newer", Codex, "codex-cli 1.2.0\n", "1.2.0", Untested},
		{"codex, between the oldest and the tested", Codex, "codex-cli 0.177.4\n", "0.177.4", Tested},
		{"opencode", Opencode, "opencode v" + opencode.TestedVersion + "\n", opencode.TestedVersion, Tested},
		{"opencode before its service was checked", Opencode, "opencode v2.4.3\n", "2.4.3", Outdated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hi, _ := infoOf(tt.h)
			fake := fakebin.Install(t, hi.bin, fakebin.Reply{Stdout: []byte(tt.out)})
			in := Check(t.Context(), tt.h, nil)
			require.NoError(t, in.Err)
			want := Install{Harness: tt.h, Path: fake.Path(), Version: tt.version, State: tt.state}
			if tt.state == Outdated {
				want.Hint = hi.hint
			}
			assert.Equal(t, want, in)
			assert.Equal(t, []string{"--version"}, fake.Last().Args)
		})
	}

	t.Run("not found", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		in := Check(t.Context(), Claude, Host{})
		assert.Equal(t, Missing, in.State)
		assert.Empty(t, in.Path)
		require.ErrorIs(t, in.Err, exec.ErrNotFound)
		assert.Equal(t, claude.InstallHint, in.Hint)
	})

	t.Run("exit 127, as a shell or a container says not found", func(t *testing.T) {
		fakebin.Install(t, "codex", fakebin.Reply{Stderr: []byte("codex: not found\n"), Exit: 127})
		in := Check(t.Context(), Codex, nil)
		assert.Equal(t, Missing, in.State)
		var ee *ExitError
		require.ErrorAs(t, in.Err, &ee)
		assert.Equal(t, 127, ee.Code)
		assert.Equal(t, codex.InstallHint, in.Hint)
	})

	t.Run("a harness that fails: installing would not help", func(t *testing.T) {
		fakebin.Install(t, "codex", fakebin.Reply{Stderr: []byte("codex: cannot read config.toml\n"), Exit: 1})
		in := Check(t.Context(), Codex, nil)
		assert.Equal(t, Missing, in.State)
		require.Error(t, in.Err)
		assert.Empty(t, in.Hint)
	})

	t.Run("no version in the output", func(t *testing.T) {
		fakebin.Install(t, "opencode", fakebin.Reply{Stdout: []byte("usage: opencode …\n")})
		in := Check(t.Context(), Opencode, nil)
		assert.Equal(t, Missing, in.State)
		require.Error(t, in.Err)
		assert.Empty(t, in.Hint)
	})

	t.Run("an unknown harness", func(t *testing.T) {
		in := Check(t.Context(), "aider", nil)
		assert.Equal(t, Missing, in.State)
		require.Error(t, in.Err)
		assert.Empty(t, in.Hint)
	})

	t.Run("an executor elsewhere has no path here", func(t *testing.T) {
		in := Check(t.Context(), Claude, elsewhere{version: claude.TestedVersion + " (Claude Code)"})
		assert.Equal(t, Install{Harness: Claude, Version: claude.TestedVersion, State: Tested}, in)
	})
}

// elsewhere is an Executor of another machine: it answers without a binary
// here.
type elsewhere struct{ version string }

func (e elsewhere) Exec(_ context.Context, _ Cmd, stdout io.Writer) error {
	_, err := io.WriteString(stdout, e.version+"\n")

	return err
}

func TestEfforts(t *testing.T) {
	assert.Equal(t, claude.Efforts(), Efforts(Claude))
	assert.Equal(t, codex.Efforts(), Efforts(Codex))
	assert.Equal(t, opencode.Efforts(), Efforts(Opencode))
	assert.Nil(t, Efforts("aider"))
}
