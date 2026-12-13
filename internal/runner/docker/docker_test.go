package docker

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

func setup(t *testing.T) (runner.Env, *system.Recorder) {
	rec := &system.Recorder{}
	return runner.Env{State: t.TempDir(), Exec: rec, Out: io.Discard}, rec
}

var orgSpec = runner.Spec{Scope: github.Scope{Org: "o"}, Name: "h-a", Labels: "docker", Group: "Default", Token: "pat"}

func TestRegisterWritesRunnerDir(t *testing.T) {
	e, _ := setup(t)
	if err := New(e, "img:1").Register(context.Background(), orgSpec); err != nil {
		t.Fatal(err)
	}
	dir := e.Dir("h-a")
	env, _ := os.ReadFile(filepath.Join(dir, ".env"))
	want := "RUNNER_KIND=docker\nACCESS_TOKEN=pat\nRUNNER_SCOPE=org\nORG_NAME=o\nREPO_URL=\nRUNNER_NAME=h-a\nRUNNER_GROUP=Default\nLABELS=docker\nSETTINGS=\nRUNNER_IMAGE=img:1\nEPHEMERAL=\n"
	if string(env) != want {
		t.Fatalf(".env:\n%s", env)
	}
	for _, f := range []string{"docker-compose.yaml", "job-completed-hook.sh", "data"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	st, _ := os.Stat(filepath.Join(dir, "job-completed-hook.sh"))
	if st.Mode().Perm() != 0o755 {
		t.Fatalf("hook mode %v", st.Mode().Perm())
	}
	if b, _ := os.ReadFile(filepath.Join(e.State, "compose.yaml")); !strings.Contains(string(b), "registry-mirror") {
		t.Fatal("shared compose.yaml missing")
	}
}

func TestRegisterRepoEphemeral(t *testing.T) {
	e, _ := setup(t)
	s := runner.Spec{Scope: github.Scope{Repo: "a/b"}, Name: "h-a", Labels: "docker", Ephemeral: true, Token: "pat"}
	if err := New(e, "img").Register(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	env, _ := os.ReadFile(filepath.Join(e.Dir("h-a"), ".env"))
	for _, line := range []string{"RUNNER_SCOPE=repo\n", "REPO_URL=https://github.com/a/b\n", "EPHEMERAL=true\n", "ORG_NAME=\n"} {
		if !strings.Contains(string(env), line) {
			t.Fatalf("missing %q in\n%s", line, env)
		}
	}
}

func TestRegisterRunsCompose(t *testing.T) {
	e, rec := setup(t)
	New(e, "img").Register(context.Background(), orgSpec)
	dir := e.Dir("h-a")
	want := []string{
		"docker compose -f " + filepath.Join(e.State, "compose.yaml") + " up -d",
		"docker compose -f " + dir + "/docker-compose.yaml --env-file " + dir + "/.env up -d",
	}
	if got := rec.Commands(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestRegisterRefusesExistingDir(t *testing.T) {
	e, rec := setup(t)
	os.MkdirAll(e.Dir("h-a"), 0o755)
	if err := New(e, "img").Register(context.Background(), orgSpec); err == nil {
		t.Fatal("expected an error")
	}
	if len(rec.Calls) != 0 {
		t.Fatal("ran commands anyway")
	}
}

func TestStopRunsDown(t *testing.T) {
	e, rec := setup(t)
	New(e, "img").Stop(context.Background(), "h-a")
	dir := e.Dir("h-a")
	want := []string{"docker compose -f " + dir + "/docker-compose.yaml --env-file " + dir + "/.env down"}
	if got := rec.Commands(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}
