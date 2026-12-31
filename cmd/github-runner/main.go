// Command github-runner keeps the GitHub Actions self-hosted runners on this
// machine as a runners file describes them: Docker runners with their own
// Docker-in-Docker, and native macOS runners for Xcode jobs.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/Marceltov/github-runner/internal/apply"
	"github.com/Marceltov/github-runner/internal/config"
	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/manifest"
	"github.com/Marceltov/github-runner/internal/naming"
	"github.com/Marceltov/github-runner/internal/prune"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/runner/docker"
	"github.com/Marceltov/github-runner/internal/runner/macos"
	"github.com/Marceltov/github-runner/internal/system"
)

var version = "dev"

// goos is runtime.GOOS; tests change it.
var goos = runtime.GOOS

const usage = `usage: github-runner <command> [flags]

  apply <file> [--check]  make this machine's runners what the file says
                          (--check, --dry-run: print the changes, make none)
  list                    local runners and what GitHub says about them
  run <name>              keep a runner registered and running (launchd or systemd runs this)
  hook job-started|job-completed <name>
                          a macos runner's fresh simulator per job (the runner runs this)
  prune [--dind-only]     prune the Docker runners' disks (and the host's)
  version

Run "github-runner <command> -h" for a command's flags.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	home, _ := os.UserHomeDir()
	host, _ := os.Hostname()
	exe, _ := os.Executable()
	e := runner.Env{
		Exec:       system.Real(),
		GitHub:     github.New,
		Home:       home,
		Hostname:   naming.HostSlug(host),
		Executable: exe,
		UID:        os.Getuid(),
		UnitDir:    "/etc/systemd/system",
	}
	os.Exit(run(ctx, os.Args[1:], e, os.Stdout, os.Stderr))
}

// errUsage marks errors in how the command was called (exit 2).
type errUsage struct{ msg string }

func (e errUsage) Error() string { return e.msg }

func usagef(format string, args ...any) error { return errUsage{fmt.Sprintf(format, args...)} }

// run is main without the process: it returns the exit code.
func run(ctx context.Context, args []string, e runner.Env, stdout, stderr io.Writer) int {
	e.Out = stdout
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	var err error
	switch args[0] {
	case "apply":
		err = cmdApply(ctx, args[1:], e)
	case "list":
		err = cmdList(ctx, args[1:], e)
	case "run":
		err = cmdRun(ctx, args[1:], e)
	case "prune":
		err = cmdPrune(ctx, args[1:], e)
	case "hook":
		// A hook never fails the job: report and exit 0.
		if err := cmdHook(ctx, args[1:], e); err != nil {
			fmt.Fprintln(stderr, "github-runner hook: "+err.Error())
		}
		return 0
	case "version":
		fmt.Fprintln(stdout, "github-runner "+version)
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
	default:
		err = usagef("unknown command %q\n\n%s", args[0], usage)
	}
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return 0
	}
	fmt.Fprintln(stderr, "github-runner: "+err.Error())
	var u errUsage
	if errors.As(err, &u) {
		return 2
	}
	return 1
}

// newFlags makes a FlagSet with --state-dir; finish sets e.State after Parse.
func newFlags(name string, e *runner.Env) (*flag.FlagSet, func()) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	stateDir := fs.String("state-dir", "", "state directory (default: $GITHUB_RUNNER_STATE_DIR, else per OS)")
	return fs, func() { e.State = config.StateDir(*stateDir, goos, e.Home, os.Getenv) }
}

func parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(os.Stdout)
			fs.PrintDefaults()
			return err
		}
		return usagef("%s: %v", fs.Name(), err)
	}
	return nil
}

func cmdApply(ctx context.Context, args []string, e runner.Env) error {
	fs, finish := newFlags("apply", &e)
	check := fs.Bool("check", false, "print the changes, make none")
	fs.BoolVar(check, "dry-run", false, "the same as --check")
	file, err := argAndFlags(fs, args, "the runners file")
	if err != nil {
		return err
	}
	finish()
	f, err := manifest.Load(file)
	if err != nil {
		return usagef("%v", err)
	}
	return apply.Apply(ctx, e, f, goos, runtime.GOARCH, *check)
}

func cmdList(ctx context.Context, args []string, e runner.Env) error {
	fs, finish := newFlags("list", &e)
	if err := parse(fs, args); err != nil {
		return err
	}
	finish()
	names, err := runner.Local(e)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(e.Out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tKIND\tGITHUB")
	remote := map[string]map[string]string{} // scope → name → status
	for _, n := range names {
		kind, _ := runner.KindOf(e.Dir(n))
		env, _ := config.ReadEnv(filepath.Join(e.Dir(n), ".env"))
		s := runner.ScopeOf(env)
		statuses, ok := remote[s.String()]
		if !ok {
			statuses = map[string]string{}
			if rs, err := e.GitHub(env["ACCESS_TOKEN"]).ListRunners(ctx, s); err == nil {
				for _, r := range rs {
					statuses[r.Name] = r.Status
				}
			} else {
				statuses = nil
			}
			remote[s.String()] = statuses
		}
		status := "missing"
		if statuses == nil {
			status = "unknown (GitHub API failed)"
		} else if st, ok := statuses[n]; ok {
			status = st
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", n, kind, status)
	}
	return w.Flush()
}

// nameAndFlags parses a command that takes one runner name, before or after
// its flags.
func nameAndFlags(fs *flag.FlagSet, args []string) (string, error) {
	return argAndFlags(fs, args, "a runner name")
}

// argAndFlags parses a command that takes one argument, before or after its
// flags.
func argAndFlags(fs *flag.FlagSet, args []string, what string) (string, error) {
	var name string
	for {
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			if name != "" {
				return "", usagef("%s takes one argument, got %q and %q", fs.Name(), name, args[0])
			}
			name, args = args[0], args[1:]
		}
		if err := parse(fs, args); err != nil {
			return "", err
		}
		if args = fs.Args(); len(args) == 0 {
			break
		}
	}
	if name == "" {
		return "", usagef("%s needs %s", fs.Name(), what)
	}
	return name, nil
}

func cmdRun(ctx context.Context, args []string, e runner.Env) error {
	fs, finish := newFlags("run", &e)
	name, err := nameAndFlags(fs, args)
	if err != nil {
		return err
	}
	finish()
	kind, err := runner.KindOf(e.Dir(name))
	if err != nil {
		return err
	}
	if kind == "macos" {
		return (&macos.Loop{Env: e, Name: name, Sleep: runner.Sleep}).Run(ctx)
	}
	return (&docker.Loop{Env: e, Name: name, GOARCH: runtime.GOARCH, Sleep: runner.Sleep}).Run(ctx)
}

func cmdHook(ctx context.Context, args []string, e runner.Env) error {
	if len(args) == 0 {
		return usagef("hook needs job-started or job-completed")
	}
	event := args[0]
	fs, finish := newFlags("hook "+event, &e)
	name, err := nameAndFlags(fs, args[1:])
	if err != nil {
		return err
	}
	finish()
	switch event {
	case "job-started":
		return macos.JobStarted(ctx, e, name)
	case "job-completed":
		return macos.JobCompleted(ctx, e, name)
	}
	return usagef("unknown hook %q: job-started or job-completed", event)
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func cmdPrune(ctx context.Context, args []string, e runner.Env) error {
	fs, finish := newFlags("prune", &e)
	defer finish()
	dindOnly := fs.Bool("dind-only", false, "only the github-dind-* sidecars, not the host (a machine used for other work)")
	maxAge := fs.String("max-age", envOr("PRUNE_MAX_AGE", "24h"), "keep what is newer ($PRUNE_MAX_AGE)")
	threshold, _ := strconv.Atoi(envOr("PRUNE_DISK_THRESHOLD_PCT", "80"))
	pct := fs.Int("threshold", threshold, "full sweep at or above this disk use in % ($PRUNE_DISK_THRESHOLD_PCT)")
	if err := parse(fs, args); err != nil {
		return err
	}
	return prune.Run(ctx, e.Exec, e.Out, *dindOnly, *maxAge, *pct)
}
