// Package testkit is what the tests of several packages share: a testing.TB
// for a testable example, which has none and needs one for the fakes of the
// test packages, and on Unix the lines of a process as they come and whether
// one it started still runs. It imports no package of agentkit, so the tests
// of any may use it.
package testkit

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"testing"
)

// SkipWithout skips the examples a regular expression matches on a machine
// without the program bin: an example cannot skip itself. It is for a
// TestMain, before m.Run.
func SkipWithout(bin, examples string) {
	flag.Parse()
	if _, err := exec.LookPath(bin); err == nil {
		return
	}
	skip := flag.Lookup("test.skip").Value.String()
	if skip != "" {
		examples = skip + "|" + examples
	}
	if err := flag.Set("test.skip", examples); err != nil {
		panic(err)
	}
	fmt.Fprintf(os.Stderr, "no %s: skipping %s\n", bin, examples)
}

// TB is a testing.TB outside of a test. It has what the fakes call; anything
// else of the interface panics.
type TB struct {
	testing.TB

	cleanups []func()
}

// NewTB is a TB; Close ends it.
func NewTB() *TB { return &TB{} }

// Close runs what a test runs at its end, the last first.
func (tb *TB) Close() {
	for _, fn := range slices.Backward(tb.cleanups) {
		fn()
	}
	tb.cleanups = nil
}

// Helper does nothing: there is no line to report.
func (tb *TB) Helper() {}

// Cleanup leaves fn for Close.
func (tb *TB) Cleanup(fn func()) { tb.cleanups = append(tb.cleanups, fn) }

// TempDir is a directory of its own, removed by Close.
func (tb *TB) TempDir() string {
	dir, err := os.MkdirTemp("", "agentkit-example-*")
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = os.RemoveAll(dir) })

	return dir
}

// Setenv sets key until Close.
func (tb *TB) Setenv(key, value string) {
	old, ok := os.LookupEnv(key)
	if err := os.Setenv(key, value); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if ok {
			_ = os.Setenv(key, old)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

// Fatal ends the example: a panic fails the run of the tests.
func (tb *TB) Fatal(args ...any) { panic(fmt.Sprint(args...)) }

// Fatalf is Fatal with a format.
func (tb *TB) Fatalf(format string, args ...any) { panic(fmt.Sprintf(format, args...)) }

// Errorf is Fatalf: an example has no way to fail and go on.
func (tb *TB) Errorf(format string, args ...any) { tb.Fatalf(format, args...) }
