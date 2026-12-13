package macos

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/Marceltov/github-runner/internal/config"
	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

const (
	registerBackoff = 60 * time.Second
	runBackoff      = 30 * time.Second
)

// Loop is what launchd runs for a macOS runner (`github-runner run <name>`):
// register, run, and for an ephemeral runner register again after every job.
// It does what the myoung34 image does inside a Docker runner.
type Loop struct {
	Env   runner.Env
	Name  string
	Sleep func(ctx context.Context, d time.Duration) error
}

// Sleep waits d or until ctx ends.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (l *Loop) logf(format string, args ...any) {
	l.Env.Logf("%s %s", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
}

// Run returns nil when ctx ends (launchd's SIGTERM), after passing the signal
// on to the runner. A non-ephemeral runner returns when run.sh exits, so that
// launchd restarts it after its throttle instead of this spinning.
func (l *Loop) Run(ctx context.Context) error {
	dir := l.Env.Dir(l.Name)
	env, err := config.ReadEnv(filepath.Join(dir, ".env"))
	if err != nil {
		return err
	}
	scope := runner.ScopeOf(env)
	ephemeral := env["EPHEMERAL"] != ""
	runnerDir := filepath.Join(dir, "runner")

	for {
		if ctx.Err() != nil {
			return nil
		}
		// Register on every start: --replace takes over the name, and a
		// registration GitHub dropped (offline for 14 days, deleted in the UI)
		// comes back by itself.
		if err := l.configure(ctx, env, scope, runnerDir, dir, ephemeral); err != nil {
			l.logf("Registering %s failed: %v. Retrying in %s (check the PAT in %s and the network).", l.Name, err, registerBackoff, filepath.Join(dir, ".env"))
			if l.Sleep(ctx, registerBackoff) != nil {
				return nil
			}
			continue
		}

		l.logf("Starting %s", l.Name)
		// Without RUNNER_MANUALLY_TRAP_SIG, run.sh doesn't pass SIGTERM on: bash
		// dies and the runner is left behind, still registered.
		p, err := l.Env.Exec.Start(ctx, system.Cmd{
			Name: filepath.Join(runnerDir, "run.sh"), Dir: runnerDir,
			Env: []string{"RUNNER_MANUALLY_TRAP_SIG=1"},
		})
		if err != nil {
			return err
		}
		done := make(chan error, 1)
		go func() { done <- p.Wait() }()
		select {
		case <-ctx.Done():
			l.logf("Stopping %s", l.Name)
			_ = p.Signal(syscall.SIGTERM) // run.sh deregisters when idle
			<-done
			return nil
		case err = <-done:
		}
		l.logf("Runner exited: %v", err)
		if !ephemeral {
			return err
		}
		if err != nil {
			if l.Sleep(ctx, runBackoff) != nil {
				return nil
			}
		}
	}
}

func (l *Loop) configure(ctx context.Context, env map[string]string, scope github.Scope, runnerDir, dir string, ephemeral bool) error {
	// config.sh refuses to run over an earlier registration's files.
	for _, f := range []string{".runner", ".credentials", ".credentials_rsaparams"} {
		os.Remove(filepath.Join(runnerDir, f))
	}
	token, err := l.Env.GitHub(env["ACCESS_TOKEN"]).RegistrationToken(ctx, scope)
	if err != nil {
		return err
	}
	l.logf("Registering %s with %s", l.Name, scope.URL())
	args := []string{"--unattended", "--url", scope.URL(), "--token", token, "--name", l.Name,
		"--labels", env["LABELS"], "--work", filepath.Join(dir, "work"), "--replace"}
	if scope.IsOrg() {
		args = append(args, "--runnergroup", env["RUNNER_GROUP"])
	}
	if ephemeral {
		args = append(args, "--ephemeral")
	}
	return l.Env.Exec.Run(ctx, system.Cmd{Name: filepath.Join(runnerDir, "config.sh"), Args: args, Dir: runnerDir})
}
