// Package docker is the Docker runner kind: a runner container from the
// myoung34/github-runner image next to its own Docker-in-Docker sidecar,
// started with Docker Compose. Docker keeps the sidecar running, a service on
// the host (Loop) the runner.
package docker

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Marceltov/github-runner/internal/config"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/service"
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
	goos  string
	image string
}

// New returns the Docker runner kind.
func New(e runner.Env, goos, image string) runner.Runner {
	return &kind{e: e, goos: goos, image: image}
}

func (k *kind) Kind() string { return "docker" }

// Preflight checks for systemd, which keeps the runners running on Linux.
func (k *kind) Preflight(ctx context.Context) error {
	if k.goos == "darwin" {
		return nil
	}
	if _, err := k.e.Exec.Output(ctx, system.Cmd{Name: "systemctl", Args: []string{"show", "--property=Version"}}); err != nil {
		return fmt.Errorf("systemctl failed (%w): Docker runners on Linux need systemd, which starts them for every job", err)
	}
	return nil
}

func container(name string) string { return "github-runner-" + name }

func compose(dir string, args ...string) system.Cmd {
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
	// Compose needs the file to mount it; Loop fills it for every job.
	if err := os.WriteFile(filepath.Join(dir, "jitconfig"), nil, 0o600); err != nil {
		return err
	}
	keys, values := runner.CommonEnv("docker", s)
	values["RUNNER_IMAGE"] = k.image
	err := config.WriteEnv(filepath.Join(dir, ".env"), append(keys, "RUNNER_IMAGE"), values)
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
	k.e.Logf("==> Creating github-dind-%s and %s", s.Name, container(s.Name))
	if err := k.e.Exec.Run(ctx, compose(dir, "up", "--no-start")); err != nil {
		return err
	}
	k.e.Logf("==> Starting the service that registers and starts %s for every job", s.Name)
	log, err := service.Install(ctx, k.e, k.goos, s.Name)
	if err != nil {
		return err
	}
	k.e.Logf("Runner %s starting. Its log: docker logs -f %s; its service's: %s", s.Name, container(s.Name), log)
	return nil
}

func (k *kind) Stop(ctx context.Context, name string) error {
	if err := service.Remove(ctx, k.e, k.goos, name); err != nil {
		return err
	}
	return k.e.Exec.Run(ctx, compose(k.e.Dir(name), "down"))
}
