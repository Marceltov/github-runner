package docker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Marceltov/github-runner/internal/config"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

const (
	minBackoff = 5 * time.Second
	maxBackoff = 5 * time.Minute
	// A container that ends sooner took no job: its start failed.
	minRun = 10 * time.Second
)

// Loop is what the host's service manager runs for a Docker runner
// (`github-runner run <name>`): register the runner for one job, start its
// container with only that registration, wait for it to end, repeat. The PAT
// stays on this side: a job is root in the container and reads all it has.
type Loop struct {
	Env    runner.Env
	Name   string
	GOARCH string
	Sleep  func(ctx context.Context, d time.Duration) error
}

func (l *Loop) logf(format string, args ...any) {
	l.Env.Logf("%s %s", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

// Run returns nil when ctx ends (the service was stopped). The container goes
// on with its job then, and the next Run waits for it.
func (l *Loop) Run(ctx context.Context) error {
	backoff := minBackoff
	for ctx.Err() == nil {
		start := time.Now()
		err := l.once(ctx)
		if ctx.Err() != nil {
			break
		}
		if err == nil && time.Since(start) >= minRun {
			backoff = minBackoff
			continue
		}
		if err == nil {
			err = fmt.Errorf("the container ended at once, see docker logs %s", container(l.Name))
		}
		l.logf("%s: %v. Retrying in %s.", l.Name, err, backoff)
		if l.Sleep(ctx, backoff) != nil {
			break
		}
		backoff = min(2*backoff, maxBackoff)
	}
	return nil
}

func (l *Loop) once(ctx context.Context) error {
	running, err := l.Env.Exec.Output(ctx, system.Cmd{Name: "docker", Args: []string{"ps", "-q", "--filter", "name=^" + container(l.Name) + "$"}})
	if err != nil {
		return fmt.Errorf("docker ps: %w", err)
	}
	if strings.TrimSpace(string(running)) == "" {
		dir := l.Env.Dir(l.Name)
		cfg, err := l.register(ctx, dir)
		if err != nil {
			return fmt.Errorf("registering failed (check the PAT, the runner group and the network): %w", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "jitconfig"), []byte(cfg), 0o600); err != nil {
			return err
		}
		l.logf("Starting %s for one job", l.Name)
		// Starts the container that is there, so its filesystem stays between jobs.
		if err := l.Env.Exec.Run(ctx, compose(dir, "up", "-d")); err != nil {
			return err
		}
	}
	code, err := l.Env.Exec.Output(ctx, system.Cmd{Name: "docker", Args: []string{"wait", container(l.Name)}})
	if err != nil {
		return fmt.Errorf("docker wait: %w", err)
	}
	l.logf("%s ended with exit code %s", l.Name, strings.TrimSpace(string(code)))
	return nil
}

// register returns a new just-in-time configuration. GitHub refuses a name that
// is taken, so a registration left by a container that got no job goes first.
func (l *Loop) register(ctx context.Context, dir string) (string, error) {
	// Read every time: apply replaces the PAT there without a restart.
	env, err := config.ReadEnv(filepath.Join(dir, ".env"))
	if err != nil {
		return "", err
	}
	scope, gh := runner.ScopeOf(env), l.Env.GitHub(env["ACCESS_TOKEN"])
	group, err := gh.RunnerGroupID(ctx, scope, env["RUNNER_GROUP"])
	if err != nil {
		return "", err
	}
	remote, err := gh.ListRunners(ctx, scope)
	if err != nil {
		return "", err
	}
	for _, r := range remote {
		if r.Name == l.Name {
			if err := gh.DeleteRunner(ctx, scope, r.ID); err != nil {
				return "", err
			}
		}
	}
	arch := "X64"
	if l.GOARCH == "arm64" {
		arch = "ARM64"
	}
	labels := append([]string{"self-hosted", "Linux", arch}, strings.Split(env["LABELS"], ",")...)
	return gh.JITConfig(ctx, scope, l.Name, group, labels, "/runner/work")
}
