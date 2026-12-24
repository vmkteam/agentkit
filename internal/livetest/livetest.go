// Package livetest is what the live tests share: the model of each harness,
// skipping when a harness or a key is missing, writing the outputs of real
// runs into testdata with the machine taken out of them, and an MCP server
// for an agent to call.
//
// A record is two files in <harness>/<harness>test/testdata/<version>/: the
// stdout of the harness as <scenario>.jsonl and <scenario>.meta.json with the
// arguments, the exit code and the tail of stderr (record.Meta). The fake
// binaries of the test packages play them back.
package livetest

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/internal/record"
)

// models are cheap ones each harness reaches with a maintainer's login or key.
// opencode runs a free model, which needs no key: the cost of a paid one is
// checked by a scenario of its own (PaidModel).
var models = map[string]string{
	"claude":   "claude-haiku-5-5",
	"codex":    "gpt-6-luna",
	"opencode": "opencode/deepseek-v4.1-flash-free",
}

// PaidModel is a paid model of opencode by DEEPSEEK_API_KEY, for the meaning
// of its reported cost and for a failure of the account.
const PaidModel = "deepseek/deepseek-flash"

// Model is the model of the live runs of a harness: AGENTKIT_<HARNESS>_MODEL,
// or a cheap default.
func Model(harness string) string {
	if m := os.Getenv("AGENTKIT_" + strings.ToUpper(harness) + "_MODEL"); m != "" {
		return m
	}

	return models[harness]
}

// Need skips the test when bin is not on PATH, and returns its path.
func Need(t testing.TB, bin string) string {
	t.Helper()
	path, err := exec.LookPath(bin)
	if err != nil {
		t.Skipf("%s is not installed", bin)
	}

	return path
}

// NeedEnv skips the test when the environment has no key, and returns its value.
func NeedEnv(t testing.TB, key string) string {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		t.Skipf("%s is not set", key)
	}

	return v
}

// Recorder writes the outputs of live runs of one harness version.
type Recorder struct {
	dir string
	on  bool
	san *Sanitizer
}

// NewRecorder writes records into testdata/<version> when AGENTKIT_RECORD=1
// and does nothing otherwise, so a live test records only when asked.
func NewRecorder(testdata, version string, s *Sanitizer) *Recorder {
	return &Recorder{
		dir: filepath.Join(testdata, version),
		on:  os.Getenv("AGENTKIT_RECORD") == "1",
		san: s,
	}
}

// Save writes the stdout of a run and its meta as the scenario, sanitized.
func (r *Recorder) Save(t testing.TB, scenario string, stdout []byte, m record.Meta) {
	t.Helper()
	if !r.on {
		return
	}
	args := make([]string, 0, len(m.Args))
	for _, a := range m.Args {
		args = append(args, r.san.String(a))
	}
	m.Args, m.Stderr = args, r.san.String(m.Stderr)
	meta, err := json.MarshalIndent(m, "", "\t")
	if err != nil {
		t.Fatalf("livetest: %v", err)
	}

	base := filepath.Join(r.dir, scenario)
	write(t, base+".jsonl", r.san.Lines(stdout))
	write(t, base+".meta.json", append(meta, '\n'))
	t.Logf("recorded %s", base)
}

// SaveFile writes content, sanitized line by line, as rel under the
// version's directory: the input of a hook, a statusline, a transcript. A
// sanitizer that drops every line fails the test: an empty record would fail
// the tests that read it, far from the cause.
func (r *Recorder) SaveFile(t testing.TB, rel string, content []byte) {
	t.Helper()
	if !r.on {
		return
	}
	path := filepath.Join(r.dir, rel)
	data := r.san.Lines(content)
	if len(data) == 0 && len(bytes.TrimSpace(content)) > 0 {
		t.Fatalf("livetest: the sanitizer dropped every line of %s", rel)

		return
	}
	write(t, path, data)
	t.Logf("recorded %s", path)
}

func write(t testing.TB, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("livetest: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("livetest: %v", err)
	}
}
