package proc

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLines(t *testing.T) {
	tests := []struct {
		name   string
		writes []string
		want   []string
	}{
		{"one write, many lines", []string{"a\nb\nc\n"}, []string{"a", "b", "c"}},
		{"a line split across writes", []string{"{\"ty", "pe\":1}\n{", "}\n"}, []string{`{"type":1}`, "{}"}},
		{"empty lines are lines", []string{"a\n\nb\n"}, []string{"a", "", "b"}},
		{"the last line without a newline waits for Flush", []string{"a\nb"}, []string{"a", "b"}},
		{"nothing", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			l := NewLines(func(line []byte) { got = append(got, string(line)) })
			for _, w := range tt.writes {
				n, err := l.Write([]byte(w))
				require.NoError(t, err)
				assert.Equal(t, len(w), n)
			}
			l.Flush()
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("a line comes as soon as its newline does", func(t *testing.T) {
		var got []string
		l := NewLines(func(line []byte) { got = append(got, string(line)) })
		_, _ = l.Write([]byte("a\nb"))
		assert.Equal(t, []string{"a"}, got)
	})
}

func TestLinesMax(t *testing.T) {
	tests := []struct {
		name   string
		writes []string
		want   []string
	}{
		{"a line that outgrows the limit is dropped, the next one comes", []string{"0123", "45678", "9\nok\n"}, []string{"ok"}},
		{"its end and the next line in one write", []string{"012345678", "9\na\nb"}, []string{"a", "b"}},
		{"its end cut off by the end of the process", []string{"0123456789", "0123"}, nil},
		{"complete oversized line", []string{"a\n123456789\nok\n"}, []string{"a", "ok"}},
		{"last byte and newline together", []string{"12345678", "9\nok\n"}, []string{"ok"}},
		{"a line of the limit is kept", []string{"01234567", "\n"}, []string{"01234567"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			l := NewLines(func(line []byte) { got = append(got, string(line)) })
			l.max = 8
			for _, w := range tt.writes {
				n, err := l.Write([]byte(w))
				require.NoError(t, err)
				assert.Equal(t, len(w), n)
				assert.LessOrEqual(t, len(l.buf), l.max)
			}
			l.Flush()
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestQueue(t *testing.T) {
	t.Run("the reader waits while too much waits for the consumer", func(t *testing.T) {
		q := newQueue(4)
		_, _ = q.Write([]byte("0123"))
		wrote := make(chan struct{})
		go func() {
			_, _ = q.Write([]byte("45"))
			q.close()
			close(wrote)
		}()
		select {
		case <-wrote:
			require.FailNow(t, "the write did not wait")
		case <-time.After(50 * time.Millisecond):
		}

		var out strings.Builder
		require.NoError(t, q.drain(&out))
		<-wrote
		assert.Equal(t, "012345", out.String())
	})

	t.Run("not once the process is gone", func(t *testing.T) {
		q := newQueue(4)
		_, _ = q.Write([]byte("0123"))
		wrote := make(chan struct{})
		go func() {
			_, _ = q.Write([]byte("45"))
			close(wrote)
		}()
		q.unlimit()
		<-wrote
	})

	t.Run("nor for a consumer that failed", func(t *testing.T) {
		q := newQueue(4)
		_, _ = q.Write([]byte("0123"))
		wrote := make(chan struct{})
		go func() {
			_, _ = q.Write([]byte("45"))
			close(wrote)
		}()
		require.Error(t, q.drain(brokenWriter{}))
		<-wrote
	})
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("the consumer broke") }

func TestTail(t *testing.T) {
	t.Run("keeps everything under the limit", func(t *testing.T) {
		tail := NewTail(10)
		_, _ = tail.Write([]byte("  boom\n"))
		assert.Equal(t, "boom", tail.String())
	})

	t.Run("keeps the last bytes across writes", func(t *testing.T) {
		tail := NewTail(10)
		for _, w := range []string{"0123456789", "abc", "defgh"} {
			n, err := tail.Write([]byte(w))
			require.NoError(t, err)
			assert.Equal(t, len(w), n)
		}
		assert.Equal(t, "89abcdefgh", tail.String())
	})

	t.Run("one write longer than the limit", func(t *testing.T) {
		tail := NewTail(5)
		_, _ = tail.Write([]byte(strings.Repeat("x", 100) + "final"))
		assert.Equal(t, "final", tail.String())
	})

	t.Run("a character cut in half is dropped", func(t *testing.T) {
		tail := NewTail(5)
		_, _ = tail.Write([]byte("ошибка")) // two bytes a letter: the cut falls inside one
		assert.Equal(t, "ка", tail.String())
	})
}

func TestLinesConcurrentWrites(t *testing.T) {
	var got []string // no lock: Lines hands one line at a time
	l := NewLines(func(line []byte) { got = append(got, string(line)) })
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 100 {
				_, _ = l.Write([]byte("x\n"))
			}
		})
	}
	wg.Wait()
	l.Flush()
	assert.Len(t, got, 800)
}

func TestGetenv(t *testing.T) {
	env := []string{"A=1", "B=", "A=3", "NOEQ"}
	tests := []struct {
		key, want string
		ok        bool
	}{
		{"A", "3", true},
		{"B", "", true},
		{"C", "", false},
		{"NOEQ", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			v, ok := Getenv(env, tt.key)
			assert.Equal(t, tt.want, v)
			assert.Equal(t, tt.ok, ok)
		})
	}
}

func TestOutputMax(t *testing.T) {
	out := Output{max: 4}
	_, err := out.Write([]byte("abcd"))
	require.NoError(t, err)
	n, err := out.Write([]byte("e"))
	require.ErrorContains(t, err, "over 4 bytes")
	assert.Zero(t, n)
	assert.Equal(t, "abcd", out.String())
}
