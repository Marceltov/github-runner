// Package docker is the Docker runner kind: a runner container from the
// myoung34/github-runner image next to its own Docker-in-Docker sidecar,
// started with Docker Compose. Docker keeps both running.
package docker

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Marceltov/github-runner/internal/config"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

// DefaultImage is the runner image unless --image says otherwise.
const DefaultImage = "myoung34/github-runner:ubuntu-noble"

var (
	//go:embed templates/compose.yaml
	sharedCompose []byte
	//go:embed templates/runner-compose.yaml
	runnerCompose []byte
	//go:embed templates/job-completed-hook.sh
	jobCompletedHook []byte
)

type kind struct {
	e     runner.Env
	image string
}

// New returns the Docker runner kind.
func New(e runner.Env, image string) runner.Runner { return &kind{e: e, image: image} }

func (k *kind) Kind() string { return "docker" }

func (k *kind) Preflight(context.Context) error { return nil }

func (k *kind) compose(dir string, args ...string) system.Cmd {
	base := []string{"compose", "-f", filepath.Join(dir, "docker-compose.yaml"), "--env-file", filepath.Join(dir, ".env")}
	return system.Cmd{Name: "docker", Args: append(base, args...)}
}

func (k *kind) Register(ctx context.Context, s runner.Spec) error {
	dir := k.e.Dir(s.Name)
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s already exists: pick another --name, or deregister %s first", dir, s.Name)
	}
	k.e.Logf("==> Creating %s", dir)
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "docker-compose.yaml"), runnerCompose, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "job-completed-hook.sh"), jobCompletedHook, 0o755); err != nil {
		return err
	}
	scope, org, repoURL := "repo", "", ""
	if s.Scope.IsOrg() {
		scope, org = "org", s.Scope.Org
	} else {
		repoURL = s.Scope.URL()
	}
	ephemeral := ""
	if s.Ephemeral {
		ephemeral = "true" // the image checks -n $EPHEMERAL, so non-ephemeral must be empty
	}
	err := config.WriteEnv(filepath.Join(dir, ".env"),
		[]string{"RUNNER_KIND", "ACCESS_TOKEN", "RUNNER_SCOPE", "ORG_NAME", "REPO_URL", "RUNNER_NAME", "RUNNER_GROUP", "LABELS", "RUNNER_IMAGE", "EPHEMERAL"},
		map[string]string{
			"RUNNER_KIND": "docker", "ACCESS_TOKEN": s.Token, "RUNNER_SCOPE": scope, "ORG_NAME": org,
			"REPO_URL": repoURL, "RUNNER_NAME": s.Name, "RUNNER_GROUP": s.Group, "LABELS": s.Labels,
			"RUNNER_IMAGE": k.image, "EPHEMERAL": ephemeral,
		})
	if err != nil {
		return err
	}

	shared := filepath.Join(k.e.State, "compose.yaml")
	if err := os.WriteFile(shared, sharedCompose, 0o644); err != nil {
		return err
	}
	k.e.Logf("==> Ensuring the shared network and registry mirror are up")
	if err := k.e.Exec.Run(ctx, system.Cmd{Name: "docker", Args: []string{"compose", "-f", shared, "up", "-d"}}); err != nil {
		return err
	}
	k.e.Logf("==> Starting github-dind-%s and github-runner-%s", s.Name, s.Name)
	if err := k.e.Exec.Run(ctx, k.compose(dir, "up", "-d")); err != nil {
		return err
	}
	k.e.Logf("Runner %s starting. Its log: docker logs -f github-runner-%s", s.Name, s.Name)
	return nil
}

func (k *kind) Stop(ctx context.Context, name string) error {
	return k.e.Exec.Run(ctx, k.compose(k.e.Dir(name), "down"))
}
