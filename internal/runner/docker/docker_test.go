package docker

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

func setup(t *testing.T) (runner.Env, *system.Recorder) {
	rec := &system.Recorder{}
	return runner.Env{State: t.TempDir(), Exec: rec, Out: io.Discard, UnitDir: t.TempDir()}, rec
}

var orgSpec = runner.Spec{Scope: github.Scope{Org: "o"}, Name: "h-a", Labels: "docker", Group: "Default", Token: "pat"}

func TestRegisterWritesRunnerDir(t *testing.T) {
	e, _ := setup(t)
	if err := New(e, "linux", "img:1").Register(context.Background(), orgSpec); err != nil {
		t.Fatal(err)
	}
	dir := e.Dir("h-a")
	env, _ := os.ReadFile(filepath.Join(dir, ".env"))
	want := "RUNNER_KIND=docker\nACCESS_TOKEN=pat\nRUNNER_SCOPE=org\nORG_NAME=o\nREPO_URL=\nRUNNER_NAME=h-a\nRUNNER_GROUP=Default\nLABELS=docker\nSETTINGS=\nRUNNER_IMAGE=img:1\n"
	if string(env) != want {
		t.Fatalf(".env:\n%s", env)
	}
	for _, f := range []string{"docker-compose.yaml", "job-completed-hook.sh", "jitconfig", "data"} {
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
	if err := New(e, "linux", "img").Register(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	env, _ := os.ReadFile(filepath.Join(e.Dir("h-a"), ".env"))
	for _, line := range []string{"RUNNER_SCOPE=repo\n", "REPO_URL=https://github.com/a/b\n", "ORG_NAME=\n"} {
		if !strings.Contains(string(env), line) {
			t.Fatalf("missing %q in\n%s", line, env)
		}
	}
}

func TestRegisterRunsCompose(t *testing.T) {
	e, rec := setup(t)
	New(e, "linux", "img").Register(context.Background(), orgSpec)
	dir := e.Dir("h-a")
	want := []string{
		"docker compose -f " + filepath.Join(e.State, "compose.yaml") + " up -d",
		"docker compose -f " + dir + "/docker-compose.yaml --env-file " + dir + "/.env up --no-start",
		"systemctl daemon-reload",
		"systemctl enable --now github-runner-h-a.service",
	}
	if got := rec.Commands(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestRegisterRefusesExistingDir(t *testing.T) {
	e, rec := setup(t)
	os.MkdirAll(e.Dir("h-a"), 0o755)
	if err := New(e, "linux", "img").Register(context.Background(), orgSpec); err == nil {
		t.Fatal("expected an error")
	}
	if len(rec.Calls) != 0 {
		t.Fatal("ran commands anyway")
	}
}

func TestStopRunsDown(t *testing.T) {
	e, rec := setup(t)
	New(e, "linux", "img").Stop(context.Background(), "h-a")
	dir := e.Dir("h-a")
	want := []string{"docker compose -f " + dir + "/docker-compose.yaml --env-file " + dir + "/.env down"}
	if got := rec.Commands(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

// What a job can read: the compose file's environment and mounts, resolved with
// everything in .env.
func TestContainersGetNoPAT(t *testing.T) {
	var f struct {
		Services map[string]struct {
			Environment map[string]string
			Volumes     []string
			EnvFile     any `yaml:"env_file"`
		}
	}
	if err := yaml.Unmarshal(runnerCompose, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Services) != 2 {
		t.Fatalf("services %v", f.Services)
	}
	allowed := map[string]bool{"./data": true, "./jitconfig": true, "./job-completed-hook.sh": true}
	for name, s := range f.Services {
		if s.EnvFile != nil {
			t.Errorf("%s: env_file %v", name, s.EnvFile)
		}
		for k, v := range s.Environment {
			if strings.Contains(k+v, "TOKEN") {
				t.Errorf("%s: %s=%s", name, k, v)
			}
		}
		for _, v := range s.Volumes {
			if host, _, _ := strings.Cut(v, ":"); !allowed[host] {
				t.Errorf("%s mounts %s", name, v)
			}
		}
	}
	if strings.Contains(string(runnerCompose), "${ACCESS_TOKEN") {
		t.Error("the compose file uses the PAT")
	}
}

func TestPreflightNeedsSystemdOnLinux(t *testing.T) {
	e, rec := setup(t)
	rec.Responses = map[string]system.Response{"systemctl": {Err: os.ErrNotExist}}
	if err := New(e, "linux", "img").Preflight(context.Background()); err == nil {
		t.Fatal("expected an error")
	}
	if err := New(e, "darwin", "img").Preflight(context.Background()); err != nil {
		t.Fatal(err)
	}
}
