package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/internal/proc"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServiceFile(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		want string
	}{
		{"under XDG_STATE_HOME", []string{"HOME=/home/u", "XDG_STATE_HOME=/var/state"}, "/var/state/opencode/service.json"},
		{"under ~/.local/state without one", []string{"HOME=/home/u"}, "/home/u/.local/state/opencode/service.json"},
		{"an empty XDG_STATE_HOME is none", []string{"HOME=/home/u", "XDG_STATE_HOME="}, "/home/u/.local/state/opencode/service.json"},
		{"the last value wins", []string{"XDG_STATE_HOME=/a", "XDG_STATE_HOME=/b"}, "/b/opencode/service.json"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ServiceFile(tt.env)
			require.NoError(t, err)
			assert.Equal(t, filepath.FromSlash(tt.want), got)
		})
	}

	t.Run("nil is the environment of this process", func(t *testing.T) {
		t.Setenv("XDG_STATE_HOME", "/var/state")
		got, err := ServiceFile(nil)
		require.NoError(t, err)
		assert.Equal(t, filepath.FromSlash("/var/state/opencode/service.json"), got)
	})
}

// liveService answers GET /api/info to testPassword, as a service does.
func liveService(t *testing.T, pid int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ := r.BasicAuth()
		switch {
		case user != basicUser || pass != testPassword:
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"_tag":"UnauthorizedError","message":"bad password"}`))
		case r.URL.Path == "/api/info":
			_ = json.NewEncoder(w).Encode(ServerInfo{Version: "2.5.1", PID: pid})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	return srv
}

// deadURL is an address nobody answers at: of a service killed.
func deadURL() string {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()

	return srv.URL
}

// writeService writes the service.json of state as the service does.
func writeService(t *testing.T, state string, ep Endpoint) string {
	t.Helper()
	file := filepath.Join(state, "opencode", serviceFile)
	require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o700))
	data, err := json.Marshal(ep)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(file, data, 0o600))

	return file
}

// server is a test server of handler.
func server(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	return srv.URL
}

// at is the file of a service at url, its process this one.
func at(url, password string) string {
	return fmt.Sprintf(`{"url":%q,"password":%q,"pid":%d}`, url, password, os.Getpid())
}

// says is a server that answers every call with status and body.
func says(t *testing.T, status int, body string) string {
	t.Helper()

	return server(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
}

// gonePID is the pid of a process that ended.
func gonePID(t *testing.T) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "true")
	require.NoError(t, cmd.Run())

	return cmd.Process.Pid
}

func TestFindService(t *testing.T) {
	pid := os.Getpid()
	ep := Endpoint{URL: liveService(t, pid).URL, Password: testPassword, PID: pid, Version: "2.5.1"}
	info := fmt.Sprintf(`{"version":"2.5.1","pid":%d,"urls":[],"paths":{"tmp":"/tmp"}}`, pid)
	bare := server(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	cut := server(t, func(w http.ResponseWriter, _ *http.Request) {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
	})
	tests := []struct {
		name   string
		file   string // "" — no file
		noServ bool
		status int // of the APIError, 0 for none
	}{
		{name: "no file", noServ: true},
		{name: "a file being written", file: `{"url":`, noServ: true},
		{name: "no url", file: `{"password":"x"}`, noServ: true},
		{name: "the file of a killed service", file: at(deadURL(), "x"), noServ: true},
		{name: "another server at its address", file: at(says(t, http.StatusOK, "<html>hi</html>"), "x"), noServ: true},
		{name: "another server that speaks JSON", file: at(says(t, http.StatusOK, `{"ok":true}`), "x"), noServ: true},
		{name: "another server that fails", file: at(says(t, http.StatusServiceUnavailable, "come back later"), "x"), noServ: true},
		{name: "a service that is not the one of the file", file: at(says(t, http.StatusOK, `{"version":"2.5.1","pid":1}`), "x"), noServ: true},
		{name: "a service that failed to start", file: at(says(t, http.StatusInternalServerError, info), "x")},
		{name: "a service of an older release", file: at(says(t, http.StatusNotFound, ""), "x"), status: http.StatusNotFound},
		{name: "a refused password is a service", file: at(ep.URL, "old"), status: http.StatusUnauthorized},
		{name: "a refusal with no tag too", file: at(bare, "x"), status: http.StatusUnauthorized},
		{name: "an answer cut is a service too", file: at(cut, "x")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			state := t.TempDir()
			if tt.file != "" {
				file := writeService(t, state, Endpoint{})
				require.NoError(t, os.WriteFile(file, []byte(tt.file), 0o600))
			}
			_, err := FindService(t.Context(), []string{"XDG_STATE_HOME=" + state})
			require.Error(t, err)
			if tt.noServ {
				require.ErrorIs(t, err, ErrNoService)

				return
			}
			require.NotErrorIs(t, err, ErrNoService)
			var ae *APIError
			if tt.status == 0 {
				require.NotErrorAs(t, err, &ae)

				return
			}
			require.ErrorAs(t, err, &ae)
			assert.Equal(t, tt.status, ae.Status)
		})
	}

	t.Run("a service that answers, with the version of its answer", func(t *testing.T) {
		state := t.TempDir()
		writeService(t, state, Endpoint{URL: ep.URL, Password: ep.Password, PID: pid, Version: "2.0.0"})
		got, err := FindService(t.Context(), []string{"XDG_STATE_HOME=" + state})
		require.NoError(t, err)
		assert.Equal(t, ep, got)
	})

	t.Run("a service that starts or stops is busy, not missing", func(t *testing.T) {
		state := t.TempDir()
		writeService(t, state, Endpoint{URL: says(t, http.StatusServiceUnavailable, info), Password: "x", PID: pid})
		_, err := FindService(t.Context(), []string{"XDG_STATE_HOME=" + state})
		require.ErrorIs(t, err, ErrServiceBusy)
		require.NotErrorIs(t, err, ErrNoService)
	})

	t.Run("a process that takes no signal: nobody gets the password", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("every process takes a signal of this one")
		}
		var logins atomic.Int32
		stranger := server(t, func(w http.ResponseWriter, r *http.Request) {
			if _, _, ok := r.BasicAuth(); ok {
				logins.Add(1)
			}
			_, _ = io.WriteString(w, info)
		})
		state := t.TempDir()
		env := []string{"XDG_STATE_HOME=" + state}
		writeService(t, state, Endpoint{URL: stranger, Password: "x", PID: 1})
		_, err := FindService(t.Context(), env)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrNoService, "a start would replace it, should it be the service")
		assert.Zero(t, logins.Load())

		writeService(t, state, Endpoint{URL: deadURL(), Password: "x", PID: 1})
		_, err = FindService(t.Context(), env)
		require.ErrorIs(t, err, ErrNoService, "nobody listens there")
	})

	t.Run("a dial that failed for another reason is not a missing service", func(t *testing.T) {
		state := t.TempDir()
		writeService(t, state, Endpoint{URL: "http://127.0.0.1:99999", Password: "x", PID: pid})
		_, err := FindService(t.Context(), []string{"XDG_STATE_HOME=" + state})
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrNoService)
	})

	t.Run("a server on the port of a killed service gets no password", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("the process of the file is not looked at there")
		}
		var asked atomic.Int32
		url := server(t, func(http.ResponseWriter, *http.Request) { asked.Add(1) })
		for name, pid := range map[string]int{"gone": gonePID(t), "none": 0, "a group": -1} {
			t.Run(name, func(t *testing.T) {
				state := t.TempDir()
				writeService(t, state, Endpoint{URL: url, Password: "x", PID: pid})
				_, err := FindService(t.Context(), []string{"XDG_STATE_HOME=" + state})
				require.ErrorIs(t, err, ErrNoService)
				assert.Zero(t, asked.Load())
			})
		}
	})

	t.Run("a context done is not a missing service", func(t *testing.T) {
		state := t.TempDir()
		writeService(t, state, ep)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := FindService(ctx, []string{"XDG_STATE_HOME=" + state})
		require.ErrorIs(t, err, context.Canceled)
		require.NotErrorIs(t, err, ErrNoService)
	})
}

// stopFakes stops the fakes of b left hanging, as the service would be
// stopped, whatever the test ends with.
func stopFakes(t *testing.T, b *fakebin.Bin) {
	t.Helper()
	t.Cleanup(func() {
		for _, c := range b.Calls() {
			if p, err := os.FindProcess(c.PID); err == nil {
				_ = p.Signal(syscall.SIGTERM)
			}
		}
	})
}

// notYet fails when done delivers within a moment: a start that should still
// wait.
func notYet[T any](t *testing.T, done <-chan T, why string) {
	t.Helper()
	select {
	case v := <-done:
		require.FailNow(t, why, "%+v", v)
	case <-time.After(200 * time.Millisecond):
	}
}

type started struct {
	ep  Endpoint
	err error
}

func TestStartService(t *testing.T) {
	t.Run("starts serve --service and waits over the file of a killed one", func(t *testing.T) {
		b := fakebin.Install(t, Bin, fakebin.Reply{Stdout: []byte("server listening\n"), Hang: true})
		stopFakes(t, b)
		state := t.TempDir()
		writeService(t, state, Endpoint{URL: deadURL(), Password: "old", PID: gonePID(t)})
		env := append(os.Environ(), "XDG_STATE_HOME="+state, "AGENTKIT_TEST=snapshot")

		done := make(chan started, 1)
		go func() {
			ep, err := StartService(t.Context(), env, ServiceOptions{Port: 4096})
			done <- started{ep, err}
		}()
		require.Eventually(t, func() bool { return len(b.Calls()) == 1 }, 10*time.Second, 10*time.Millisecond)
		call := b.Last()
		notYet(t, done, "the start did not wait for the file")
		srv := liveService(t, call.PID)
		writeService(t, state, Endpoint{URL: srv.URL, Password: "old", PID: call.PID})
		notYet(t, done, "a refused password ended the wait: the new service, the old file")
		want := Endpoint{URL: srv.URL, Password: testPassword, PID: call.PID, Version: "2.5.1"}
		writeService(t, state, want)

		s := <-done
		require.NoError(t, s.err)
		assert.Equal(t, want, s.ep)
		assert.Equal(t, []string{"serve", "--service", "--port", "4096"}, call.Args)
		v, _ := call.Getenv("AGENTKIT_TEST")
		assert.Equal(t, "snapshot", v)
		dir, err := filepath.EvalSymlinks(filepath.Join(state, "opencode"))
		require.NoError(t, err)
		assert.Equal(t, dir, call.Dir, "the directory of its file, no project")
		assert.Len(t, b.Calls(), 1)
	})

	t.Run("a service that answers is returned, none started", func(t *testing.T) {
		b := fakebin.Install(t, Bin, fakebin.Reply{})
		state := t.TempDir()
		t.Setenv("XDG_STATE_HOME", state)
		pid := os.Getpid()
		want := Endpoint{URL: liveService(t, pid).URL, Password: testPassword, PID: pid, Version: "2.5.1"}
		writeService(t, state, want)

		got, err := StartService(t.Context(), nil, ServiceOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, got)
		assert.Empty(t, b.Calls())
	})

	t.Run("a service another program is starting is waited for, none started", func(t *testing.T) {
		b := fakebin.Install(t, Bin, fakebin.Reply{})
		state := t.TempDir()
		t.Setenv("XDG_STATE_HOME", state)
		var ready atomic.Bool
		pid := os.Getpid()
		url := server(t, func(w http.ResponseWriter, _ *http.Request) {
			if !ready.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			_ = json.NewEncoder(w).Encode(ServerInfo{Version: "2.5.1", PID: pid})
		})
		want := Endpoint{URL: url, Password: testPassword, PID: pid, Version: "2.5.1"}
		writeService(t, state, want)

		done := make(chan started, 1)
		go func() {
			ep, err := StartService(t.Context(), nil, ServiceOptions{})
			done <- started{ep, err}
		}()
		notYet(t, done, "the start did not wait for the service")
		ready.Store(true)
		s := <-done
		require.NoError(t, s.err)
		assert.Equal(t, want, s.ep)
		assert.Empty(t, b.Calls())
	})

	t.Run("a service that gives way to one started meanwhile", func(t *testing.T) {
		state := t.TempDir()
		pid := os.Getpid()
		want := Endpoint{URL: liveService(t, pid).URL, Password: testPassword, PID: pid, Version: "2.5.1"}
		data, err := json.Marshal(want)
		require.NoError(t, err)
		// The fake writes the file of the other service and ends, as opencode
		// does when it finds one.
		bin := t.TempDir()
		file := filepath.Join(state, "opencode", serviceFile)
		script := "#!/bin/sh\nprintf '%s' '" + string(data) + "' > '" + file + "'\nexit 1\n"
		require.NoError(t, os.WriteFile(filepath.Join(bin, Bin), []byte(script), 0o700)) //nolint:gosec // a program

		ep, err := StartService(t.Context(), []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "XDG_STATE_HOME=" + state}, ServiceOptions{})
		require.NoError(t, err)
		assert.Equal(t, want, ep)
	})

	t.Run("a service that answers with an error is not replaced", func(t *testing.T) {
		b := fakebin.Install(t, Bin, fakebin.Reply{})
		state := t.TempDir()
		writeService(t, state, Endpoint{URL: liveService(t, 7).URL, Password: "old", PID: os.Getpid()})

		_, err := StartService(t.Context(), append(os.Environ(), "XDG_STATE_HOME="+state), ServiceOptions{})
		var ae *APIError
		require.ErrorAs(t, err, &ae)
		assert.Empty(t, b.Calls())
	})

	t.Run("a service that exits names why", func(t *testing.T) {
		b := fakebin.Install(t, Bin, fakebin.Reply{Stderr: []byte("error: port 4096 is in use\n"), Exit: 1})
		t.Setenv("XDG_STATE_HOME", t.TempDir())

		_, err := StartService(t.Context(), nil, ServiceOptions{Port: 4096})
		var se *ServiceError
		require.ErrorAs(t, err, &se)
		assert.Contains(t, se.Output, "port 4096 is in use")
		code, ok := proc.Exit(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, 1, code)
		assert.Equal(t, []string{"serve", "--service", "--port", "4096"}, b.Last().Args)
	})

	t.Run("the end of a long output, whole characters of it", func(t *testing.T) {
		fakebin.Install(t, Bin, fakebin.Reply{Stderr: []byte(strings.Repeat("я", 400) + "ab\n"), Exit: 1})
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		_, err := StartService(t.Context(), nil, ServiceOptions{})
		var se *ServiceError
		require.ErrorAs(t, err, &se)
		assert.Equal(t, strings.Repeat("я", (serviceTail-len("ab\n"))/2)+"ab", se.Output)
	})

	t.Run("two starts at once start one service", func(t *testing.T) {
		b := fakebin.Install(t, Bin, fakebin.Reply{Hang: true})
		stopFakes(t, b)
		state := t.TempDir()
		env := append(os.Environ(), "XDG_STATE_HOME="+state)

		done := make(chan started, 2)
		for range 2 {
			go func() {
				ep, err := StartService(t.Context(), env, ServiceOptions{})
				done <- started{ep, err}
			}()
		}
		require.Eventually(t, func() bool { return len(b.Calls()) == 1 }, 10*time.Second, 10*time.Millisecond)
		notYet(t, done, "a start ended before the service wrote its file")
		require.Len(t, b.Calls(), 1, "the second start waits for the first")
		pid := b.Last().PID
		want := Endpoint{URL: liveService(t, pid).URL, Password: testPassword, PID: pid, Version: "2.5.1"}
		writeService(t, state, want)

		for range 2 {
			s := <-done
			require.NoError(t, s.err)
			assert.Equal(t, want, s.ep)
		}
		assert.Len(t, b.Calls(), 1)
	})

	t.Run("a start given up stops the service", func(t *testing.T) {
		b := fakebin.Install(t, Bin, fakebin.Reply{Hang: true})
		stopFakes(t, b)
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		done := make(chan error, 1)
		go func() {
			_, err := StartService(ctx, nil, ServiceOptions{})
			done <- err
		}()
		require.Eventually(t, func() bool { return len(b.Calls()) == 1 }, 10*time.Second, 10*time.Millisecond)
		pid := b.Last().PID
		cancel()

		err := <-done
		var se *ServiceError
		require.ErrorAs(t, err, &se)
		require.ErrorIs(t, err, context.Canceled)
		assert.Eventually(t, func() bool {
			p, err := os.FindProcess(pid)

			return err != nil || p.Signal(syscall.Signal(0)) != nil
		}, 5*time.Second, 20*time.Millisecond, "the service got SIGTERM")
	})

	t.Run("no opencode on the PATH of env", func(t *testing.T) {
		fakebin.Install(t, Bin, fakebin.Reply{})
		_, err := StartService(t.Context(), []string{"PATH=/nonexistent", "XDG_STATE_HOME=" + t.TempDir()}, ServiceOptions{})
		require.ErrorIs(t, err, exec.ErrNotFound)
	})

	t.Run("a context done starts nothing", func(t *testing.T) {
		b := fakebin.Install(t, Bin, fakebin.Reply{})
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()

		_, err := StartService(ctx, nil, ServiceOptions{})
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, b.Calls())
	})
}

func TestServiceError(t *testing.T) {
	tests := []struct {
		err  ServiceError
		want string
	}{
		{ServiceError{Output: "boom", Err: errors.New("exited")}, "opencode: the service did not start: exited: boom"},
		{ServiceError{Err: context.Canceled}, "opencode: the service did not start: context canceled"},
		{ServiceError{}, "opencode: the service did not start"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.err.Error())
		})
	}
}
