package docker

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

type loopFixture struct {
	loop   *Loop
	rec    *system.Recorder
	dir    string
	calls  []string       // requests that change something on GitHub
	jit    map[string]any // the last request for a configuration
	sleeps []time.Duration
}

// newLoop is a runner h-a in group deploy, and a GitHub that knows the groups
// Default and deploy and still has registrations for h-a and h-b. The loop
// ends at its first backoff.
func newLoop(t *testing.T) *loopFixture {
	f := &loopFixture{rec: &system.Recorder{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		}
		switch {
		case r.Method == "DELETE":
			w.WriteHeader(204)
		case r.Method == "POST":
			json.NewDecoder(r.Body).Decode(&f.jit)
			w.WriteHeader(201)
			w.Write([]byte(`{"encoded_jit_config":"Y29uZmln"}`))
		case strings.HasSuffix(r.URL.Path, "/runner-groups"):
			w.Write([]byte(`{"runner_groups":[{"id":1,"name":"Default"},{"id":5,"name":"deploy"}]}`))
		default:
			w.Write([]byte(`{"runners":[{"id":7,"name":"h-a"},{"id":8,"name":"h-b"}]}`))
		}
	}))
	t.Cleanup(srv.Close)
	e := runner.Env{State: t.TempDir(), Exec: f.rec, Out: io.Discard, GitHub: func(token string) *github.Client {
		c := github.New(token)
		c.BaseURL = srv.URL
		return c
	}}
	f.dir = e.Dir("h-a")
	os.MkdirAll(f.dir, 0o755)
	f.env(t, "deploy")
	f.loop = &Loop{Env: e, Name: "h-a", GOARCH: "amd64", Sleep: func(_ context.Context, d time.Duration) error {
		f.sleeps = append(f.sleeps, d)
		return context.Canceled
	}}
	return f
}

func (f *loopFixture) env(t *testing.T, group string) {
	if err := os.WriteFile(filepath.Join(f.dir, ".env"), []byte("ACCESS_TOKEN=pat\nRUNNER_SCOPE=org\nORG_NAME=o\nRUNNER_GROUP="+group+"\nLABELS=big,docker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoopRegistersForOneJob(t *testing.T) {
	f := newLoop(t)
	if err := f.loop.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := []string{"DELETE /orgs/o/actions/runners/7", "POST /orgs/o/actions/runners/generate-jitconfig"}; !reflect.DeepEqual(f.calls, want) {
		t.Fatalf("GitHub calls %q", f.calls)
	}
	want := map[string]any{"name": "h-a", "runner_group_id": 5.0, "work_folder": "/runner/work", "labels": []any{"self-hosted", "Linux", "X64", "big", "docker"}}
	if !reflect.DeepEqual(f.jit, want) {
		t.Fatalf("request %v", f.jit)
	}
	file := filepath.Join(f.dir, "jitconfig")
	b, _ := os.ReadFile(file)
	if st, err := os.Stat(file); err != nil || string(b) != "Y29uZmln" || st.Mode().Perm() != 0o600 {
		t.Fatalf("jitconfig %q %v %v", b, st, err)
	}
	cmds := []string{
		"docker ps -q --filter name=^github-runner-h-a$",
		"docker compose -f " + f.dir + "/docker-compose.yaml --env-file " + f.dir + "/.env up -d",
		"docker wait github-runner-h-a",
	}
	if got := f.rec.Commands(); !reflect.DeepEqual(got, cmds) {
		t.Fatalf("commands %q", got)
	}
	if !reflect.DeepEqual(f.sleeps, []time.Duration{minBackoff}) { // it ended at once: no hot loop
		t.Fatalf("sleeps %v", f.sleeps)
	}
}

func TestLoopNeverFallsBackToAnotherGroup(t *testing.T) {
	f := newLoop(t)
	f.env(t, "nope")
	f.loop.Run(context.Background())
	if len(f.calls) != 0 || len(f.rec.Commands()) != 1 {
		t.Fatalf("GitHub calls %q, commands %q", f.calls, f.rec.Commands())
	}
}

// A restarted service must not touch the job that is running.
func TestLoopWaitsForARunningContainer(t *testing.T) {
	f := newLoop(t)
	f.rec.Responses = map[string]system.Response{"docker ps": {Out: []byte("abc123\n")}}
	f.loop.Run(context.Background())
	if got := f.rec.Commands(); len(f.calls) != 0 || len(got) != 2 || got[1] != "docker wait github-runner-h-a" {
		t.Fatalf("GitHub calls %q, commands %q", f.calls, got)
	}
}

func TestLoopBacksOffLonger(t *testing.T) {
	f := newLoop(t)
	f.rec.Responses = map[string]system.Response{"docker ps": {Err: os.ErrPermission}}
	f.loop.Sleep = func(_ context.Context, d time.Duration) error {
		if f.sleeps = append(f.sleeps, d); len(f.sleeps) == 8 {
			return context.Canceled
		}
		return nil
	}
	f.loop.Run(context.Background())
	if f.sleeps[1] != 2*minBackoff || f.sleeps[7] != maxBackoff {
		t.Fatalf("sleeps %v", f.sleeps)
	}
}
