//go:build unix

package testkit

import (
	"bytes"
	"io"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Lines is a stdout that sends each line of a run as it comes.
func Lines() (io.Writer, chan string) {
	w := &lineWriter{ch: make(chan string, 16)}

	return w, w.ch
}

type lineWriter struct {
	buf []byte // the line so far
	ch  chan string
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		line, rest, ok := bytes.Cut(w.buf, []byte("\n"))
		if !ok {
			return len(p), nil
		}
		w.ch <- string(line)
		w.buf = rest
	}
}

// NextLine waits for the next line.
func NextLine(t testing.TB, ch chan string) string {
	t.Helper()
	select {
	case line := <-ch:
		return line
	case <-time.After(10 * time.Second):
		t.Fatal("no line from the process")

		return ""
	}
}

// ReadPID reads the pid a script wrote to path; the process is killed at the
// end of the test.
func ReadPID(t testing.TB, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })

	return pid
}

// Gone reports that the process ended: a condition to wait for.
func Gone(pid int) func() bool {
	return func() bool { return syscall.Kill(pid, 0) != nil }
}
