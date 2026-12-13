package runner

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Marceltov/github-runner/internal/github"
)

type fakeKind struct{ stopped []string }

func (f *fakeKind) Kind() string                         { return "docker" }
func (f *fakeKind) Preflight(context.Context) error      { return nil }
func (f *fakeKind) Register(context.Context, Spec) error { return nil }
func (f *fakeKind) Stop(_ context.Context, name string) error {
	f.stopped = append(f.stopped, name)
	return nil
}

type fakeGitHub struct {
	runners []github.RemoteRunner
	deleted []string
	tokens  []string
}

func (g *fakeGitHub) env(t *testing.T) Env {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.tokens = append(g.tokens, r.Header.Get("Authorization"))
		if r.Method == "DELETE" {
			g.deleted = append(g.deleted, r.URL.Path)
			w.WriteHeader(204)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"runners": g.runners})
	}))
	t.Cleanup(srv.Close)
	return Env{
		State: t.TempDir(),
		Out:   io.Discard,
		GitHub: func(token string) *github.Client {
			c := github.New(token)
			c.BaseURL = srv.URL
			return c
		},
	}
}

func writeRunner(t *testing.T, e Env, name, env string) string {
	dir := filepath.Join(e.State, "runners", name)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, ".env"), []byte(env), 0o600)
	return dir
}

func TestKindOfDefaultsToDocker(t *testing.T) {
	g := &fakeGitHub{}
	e := g.env(t)
	dir := writeRunner(t, e, "a", "ACCESS_TOKEN=x\n")
	if k, _ := KindOf(dir); k != "docker" {
		t.Fatalf("got %q", k)
	}
	dir = writeRunner(t, e, "b", "RUNNER_KIND=macos\n")
	if k, _ := KindOf(dir); k != "macos" {
		t.Fatalf("got %q", k)
	}
}

func TestDeregisterUsesRunnerEnvAndDeletesLingering(t *testing.T) {
	g := &fakeGitHub{runners: []github.RemoteRunner{{ID: 7, Name: "h-a"}, {ID: 8, Name: "h-b"}}}
	e := g.env(t)
	dir := writeRunner(t, e, "h-a", "RUNNER_SCOPE=repo\nREPO_URL=https://github.com/o/r\nACCESS_TOKEN=secret\n")
	k := &fakeKind{}
	if err := Deregister(context.Background(), e, map[string]Runner{"docker": k}, "h-a", nil, ""); err != nil {
		t.Fatal(err)
	}
	if len(k.stopped) != 1 || k.stopped[0] != "h-a" {
		t.Fatalf("stopped %v", k.stopped)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("runner dir still there")
	}
	if len(g.deleted) != 1 || g.deleted[0] != "/repos/o/r/actions/runners/7" {
		t.Fatalf("deleted %v", g.deleted)
	}
	if g.tokens[0] != "Bearer secret" {
		t.Fatalf("token %v", g.tokens)
	}
}

func TestDeregisterWithoutLocalDirNeedsScope(t *testing.T) {
	g := &fakeGitHub{}
	e := g.env(t)
	err := Deregister(context.Background(), e, nil, "nope", nil, "tok")
	if err == nil || !strings.Contains(err.Error(), "--org or --repo") {
		t.Fatalf("%v", err)
	}
}

func TestDeregisterPatternRemoteOnly(t *testing.T) {
	g := &fakeGitHub{runners: []github.RemoteRunner{{ID: 1, Name: "h-x-01"}, {ID: 2, Name: "h-x-02"}, {ID: 3, Name: "h-y-01"}}}
	e := g.env(t)
	writeRunner(t, e, "h-x-01", "RUNNER_SCOPE=org\nORG_NAME=o\nACCESS_TOKEN=t\n")
	k := &fakeKind{}
	scope := github.Scope{Org: "o"}
	err := DeregisterPattern(context.Background(), e, map[string]Runner{"docker": k}, regexp.MustCompile(`^h-x-`), &scope, "t")
	if err != nil {
		t.Fatal(err)
	}
	if len(k.stopped) != 1 || k.stopped[0] != "h-x-01" {
		t.Fatalf("stopped %v", k.stopped)
	}
	want := map[string]bool{"/orgs/o/actions/runners/1": true, "/orgs/o/actions/runners/2": true}
	if len(g.deleted) != 2 || !want[g.deleted[0]] || !want[g.deleted[1]] {
		t.Fatalf("deleted %v", g.deleted)
	}
}

func TestCommonEnvWritesSettings(t *testing.T) {
	keys, vals := CommonEnv("docker", Spec{Scope: github.Scope{Org: "o"}, Name: "h-a-01", Settings: `{"kind":"docker"}`})
	if keys[len(keys)-1] != "SETTINGS" || vals["SETTINGS"] != `{"kind":"docker"}` {
		t.Fatalf("%v %v", keys, vals)
	}
}
