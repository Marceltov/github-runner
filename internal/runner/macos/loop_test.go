package macos

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

type loopFixture struct {
	loop     *Loop
	rec      *system.Recorder
	dir      string
	mu       sync.Mutex
	sleeps   []time.Duration
	requests int
	onToken  func(n int) int // returns the HTTP status for the nth token request
}

func newLoop(t *testing.T, ephemeral bool) *loopFixture {
	f := &loopFixture{rec: &system.Recorder{}, onToken: func(int) int { return 201 }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests++
		n := f.requests
		f.mu.Unlock()
		status := f.onToken(n)
		w.WriteHeader(status)
		if status < 300 {
			w.Write([]byte(`{"token":"reg"}`))
		}
	}))
	t.Cleanup(srv.Close)
	e := runner.Env{State: t.TempDir(), Home: t.TempDir(), Exec: f.rec, Out: io.Discard, GitHub: func(token string) *github.Client {
		c := github.New(token)
		c.BaseURL = srv.URL
		return c
	}}
	f.dir = e.Dir("h-xcode-01")
	os.MkdirAll(filepath.Join(f.dir, "runner"), 0o755)
	eph := ""
	if ephemeral {
		eph = "true"
	}
	os.WriteFile(filepath.Join(f.dir, ".env"), []byte("RUNNER_KIND=macos\nACCESS_TOKEN=pat\nRUNNER_SCOPE=org\nORG_NAME=o\nRUNNER_NAME=h-xcode-01\nRUNNER_GROUP=macos\nLABELS=xcode\nEPHEMERAL="+eph+"\n"), 0o600)
	f.loop = &Loop{Env: e, Name: "h-xcode-01", Sleep: func(ctx context.Context, d time.Duration) error {
		f.mu.Lock()
		f.sleeps = append(f.sleeps, d)
		f.mu.Unlock()
		return context.Canceled // end the test after the first backoff
	}}
	return f
}

func (f *loopFixture) configCalls() []string {
	var out []string
	for _, c := range f.rec.Commands() {
		if strings.Contains(c, "/config.sh ") {
			out = append(out, c)
		}
	}
	return out
}

func TestLoopRegistersEveryStart(t *testing.T) {
	f := newLoop(t, false)
	os.WriteFile(filepath.Join(f.dir, "runner", ".runner"), []byte("{}"), 0o644)
	if err := f.loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "runner", ".runner")); !os.IsNotExist(err) {
		t.Fatal(".runner not removed")
	}
	calls := f.configCalls()
	if len(calls) != 1 {
		t.Fatalf("config.sh calls %q", calls)
	}
	want := filepath.Join(f.dir, "runner", "config.sh") + " --unattended --url https://github.com/o --token reg --name h-xcode-01 --labels xcode --work " + filepath.Join(f.loop.Env.Home, ".local", "share", "github-runner", "work", "h-xcode-01") + " --replace --runnergroup macos"
	if calls[0] != want {
		t.Fatalf("got  %s\nwant %s", calls[0], want)
	}
	if f.rec.Calls[0].Dir != filepath.Join(f.dir, "runner") {
		t.Fatalf("dir %q", f.rec.Calls[0].Dir)
	}
}

func TestConfigArgsNeverDisableUpdate(t *testing.T) {
	for _, eph := range []bool{false, true} {
		f := newLoop(t, eph)
		f.onToken = func(n int) int {
			if n > 1 {
				return 500
			}
			return 201
		}
		f.loop.Run(context.Background())
		for _, c := range f.configCalls() {
			if strings.Contains(c, "disableupdate") {
				t.Fatalf("%s", c)
			}
		}
	}
}

func TestLoopEphemeralRepeats(t *testing.T) {
	f := newLoop(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	f.onToken = func(n int) int {
		if n == 3 {
			cancel()
			return 500
		}
		return 201
	}
	if err := f.loop.Run(ctx); err != nil {
		t.Fatal(err)
	}
	calls := f.configCalls()
	if len(calls) != 2 || !strings.HasSuffix(calls[0], " --ephemeral") {
		t.Fatalf("config.sh calls %q", calls)
	}
}

func TestLoopBackoffAfterFailedRegistration(t *testing.T) {
	f := newLoop(t, true)
	f.onToken = func(int) int { return 500 }
	if err := f.loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.sleeps) != 1 || f.sleeps[0] != 60*time.Second {
		t.Fatalf("sleeps %v", f.sleeps)
	}
}

func TestLoopBackoffAfterFailedRun(t *testing.T) {
	f := newLoop(t, true)
	f.rec.Responses = map[string]system.Response{filepath.Join(f.dir, "runner", "run.sh"): {Err: errors.New("exit 1")}}
	if err := f.loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.sleeps) != 1 || f.sleeps[0] != 30*time.Second {
		t.Fatalf("sleeps %v", f.sleeps)
	}
}

func TestLoopNonEphemeralReturnsRunError(t *testing.T) {
	f := newLoop(t, false)
	f.rec.Responses = map[string]system.Response{filepath.Join(f.dir, "runner", "run.sh"): {Err: errors.New("exit 1")}}
	if err := f.loop.Run(context.Background()); err == nil {
		t.Fatal("want the run's error, so launchd restarts it")
	}
}

func TestLoopForwardsTerm(t *testing.T) {
	f := newLoop(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	runSh := filepath.Join(f.dir, "runner", "run.sh")
	f.rec.Responses = map[string]system.Response{runSh: {BlockUntilSignal: true}}
	go func() { // cancel once run.sh is running, as launchd's SIGTERM would
		for {
			for _, c := range f.rec.Commands() {
				if c == runSh {
					cancel()
					return
				}
			}
			time.Sleep(time.Millisecond)
		}
	}()
	if err := f.loop.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.rec.Signals) != 1 || f.rec.Signals[0] != syscall.SIGTERM {
		t.Fatalf("signals %v", f.rec.Signals)
	}
}

// run.sh passes SIGTERM on to the runner only with RUNNER_MANUALLY_TRAP_SIG
// set; without it bash dies and leaves the runner behind, still registered.
func TestLoopAsksRunShToForwardSignals(t *testing.T) {
	f := newLoop(t, false)
	f.loop.Run(context.Background())
	runSh := filepath.Join(f.dir, "runner", "run.sh")
	for _, c := range f.rec.Calls {
		if c.Name == runSh {
			for _, kv := range c.Env {
				if kv == "RUNNER_MANUALLY_TRAP_SIG=1" {
					return
				}
			}
			t.Fatalf("run.sh env %q", c.Env)
		}
	}
	t.Fatal("run.sh not started")
}
