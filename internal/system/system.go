// Package system is the only place that runs other programs (docker,
// launchctl, xcrun, crontab, the runner's own scripts), so tests can replace
// it with a Recorder.
package system

import (
	"context"
	"os"
	"os/exec"
)

// Cmd is one program invocation.
type Cmd struct {
	Name string
	Args []string
	Dir  string
	Env  []string // added to the current environment
}

// Process is a started program.
type Process interface {
	Wait() error
	Signal(os.Signal) error
}

// Exec runs programs.
type Exec interface {
	// Output runs c and returns its stdout; stderr goes to ours.
	Output(ctx context.Context, c Cmd) ([]byte, error)
	// Run runs c with stdout and stderr going to ours.
	Run(ctx context.Context, c Cmd) error
	// Start starts c with stdout and stderr going to ours.
	Start(ctx context.Context, c Cmd) (Process, error)
}

// Real returns the Exec that runs programs for real.
func Real() Exec { return realExec{} }

type realExec struct{}

func command(ctx context.Context, c Cmd) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...)
	cmd.Dir = c.Dir
	if len(c.Env) > 0 {
		cmd.Env = append(os.Environ(), c.Env...)
	}
	cmd.Stderr = os.Stderr
	return cmd
}

func (realExec) Output(ctx context.Context, c Cmd) ([]byte, error) {
	return command(ctx, c).Output()
}

func (realExec) Run(ctx context.Context, c Cmd) error {
	cmd := command(ctx, c)
	cmd.Stdout = os.Stdout
	return cmd.Run()
}

func (realExec) Start(_ context.Context, c Cmd) (Process, error) {
	// Not CommandContext: the caller decides how to stop it (a signal it
	// forwards), and a killed context must not SIGKILL the runner mid-job.
	cmd := command(context.Background(), c)
	cmd.Stdout = os.Stdout
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return realProcess{cmd}, nil
}

type realProcess struct{ cmd *exec.Cmd }

func (p realProcess) Wait() error              { return p.cmd.Wait() }
func (p realProcess) Signal(s os.Signal) error { return p.cmd.Process.Signal(s) }
