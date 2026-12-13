// Command github-runner registers GitHub Actions self-hosted runners on this
// machine: Docker runners with their own Docker-in-Docker, and native macOS
// runners for Xcode jobs.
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
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"

	"github.com/Marceltov/github-runner/internal/config"
	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/naming"
	"github.com/Marceltov/github-runner/internal/prune"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/runner/docker"
	"github.com/Marceltov/github-runner/internal/runner/macos"
	"github.com/Marceltov/github-runner/internal/schedule"
	"github.com/Marceltov/github-runner/internal/system"
)

var version = "dev"

// goos is runtime.GOOS; tests change it.
var goos = runtime.GOOS

const usage = `usage: github-runner <command> [flags]

  register docker|macos   register runners on this machine
  deregister <name>       stop a runner and remove its registration
  deregister --pattern R  the same for every runner whose name matches R
  list                    local runners and what GitHub says about them
  run <name>              keep a macos runner registered and running (launchd runs this)
  hook job-started|job-completed <name>
                          a macos runner's fresh simulator per job (the runner runs this)
  prune [--dind-only]     prune the Docker runners' disks (and the host's)
  schedule [--remove]     run prune hourly (cron on Linux, a LaunchAgent on macOS)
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
		Hostname:   strings.Split(host, ".")[0],
		Executable: exe,
		UID:        os.Getuid(),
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
	case "register":
		err = cmdRegister(ctx, args[1:], e)
	case "deregister":
		err = cmdDeregister(ctx, args[1:], e)
	case "list":
		err = cmdList(ctx, args[1:], e)
	case "run":
		err = cmdRun(ctx, args[1:], e)
	case "prune":
		err = cmdPrune(ctx, args[1:], e)
	case "schedule":
		err = cmdSchedule(ctx, args[1:], e)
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

// scopeFlags adds --org and --repo and returns a getter for the Scope.
func scopeFlags(fs *flag.FlagSet) func(required bool) (*github.Scope, error) {
	org := fs.String("org", "", "organization to register in")
	repo := fs.String("repo", "", "repository (owner/name) to register in")
	return func(required bool) (*github.Scope, error) {
		switch {
		case *org != "" && *repo != "":
			return nil, usagef("pass --org or --repo, not both")
		case *org != "":
			return &github.Scope{Org: *org}, nil
		case *repo != "":
			if !regexp.MustCompile(`^[\w.-]+/[\w.-]+$`).MatchString(*repo) {
				return nil, usagef("--repo must be owner/name, got %q", *repo)
			}
			return &github.Scope{Repo: *repo}, nil
		case required:
			return nil, usagef("pass --org or --repo")
		}
		return nil, nil
	}
}

// kinds returns every runner kind, for deregister and list.
func kinds(e runner.Env) map[string]runner.Runner {
	return map[string]runner.Runner{
		"docker": docker.New(e, docker.DefaultImage),
		"macos":  macos.New(e, "", "", runtime.GOARCH),
	}
}

var validName = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

func cmdRegister(ctx context.Context, args []string, e runner.Env) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return usagef("register needs a kind: docker or macos")
	}
	kindName := args[0]
	fs, finish := newFlags("register "+kindName, &e)
	scope := scopeFlags(fs)
	name := fs.String("name", "", "runner name, prefixed with this machine's hostname; with --count a prefix")
	labels := fs.String("labels", "", "comma-separated labels")
	count := fs.Int("count", 0, "register N runners, numbered after the highest existing <hostname>-<name>-NN")
	group := fs.String("group", "Default", "runner group (--org only)")
	ephemeral := fs.Bool("ephemeral", false, "one job per registration")
	token := fs.String("token", "", "PAT to use instead of config.env")
	patName := fs.String("pat-name", "GH_PAT", "config.env variable holding the PAT")
	image := fs.String("image", docker.DefaultImage, "runner image (docker)")
	runnerVersion := fs.String("runner-version", "", "actions/runner release, X.Y.Z (macos; default: the latest)")
	simulator := fs.String("simulator", "", `simulator per job, "<device type>,<runtime>" (macos; default: the newest iPhone and iOS)`)
	if err := parse(fs, args[1:]); err != nil {
		return err
	}
	finish()
	s, err := scope(true)
	if err != nil {
		return err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	switch {
	case *name == "":
		return usagef("pass --name")
	case !validName.MatchString(*name):
		return usagef("--name may contain only letters, digits, - and _")
	case set["count"] && *count < 1:
		return usagef("--count must be a positive number")
	case set["group"] && !s.IsOrg():
		return usagef("--group needs --org: repositories have no runner groups")
	case *labels == "":
		return usagef("pass --labels")
	}

	var k runner.Runner
	switch kindName {
	case "docker":
		if set["runner-version"] || set["simulator"] {
			return usagef("--runner-version and --simulator are only for macos runners")
		}
		k = docker.New(e, *image)
	case "macos":
		switch {
		case goos != "darwin":
			return usagef("macos runners run on macOS only")
		case set["image"]:
			return usagef("--image is only for docker runners")
		case set["runner-version"] && !regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`).MatchString(*runnerVersion):
			return usagef("--runner-version must look like 2.330.0")
		}
		if s.IsOrg() && *group == "Default" {
			e.Logf("Warning: runner group Default. Jobs run on this Mac without isolation; put macOS runners in a group limited to the repositories that need them (--group), not one public repositories can use.")
		}
		k = macos.New(e, *runnerVersion, *simulator, runtime.GOARCH)
	default:
		return usagef("unknown runner kind %q: docker or macos", kindName)
	}

	if err := k.Preflight(ctx); err != nil {
		return err
	}
	pat, err := config.PAT(e.State, *token, *patName)
	if err != nil {
		return err
	}
	e.Logf("==> Checking the PAT against the %s", s)
	existing, err := e.GitHub(pat).ListRunners(ctx, *s)
	if err != nil {
		return err
	}
	var taken []string
	for _, r := range existing {
		taken = append(taken, r.Name)
	}
	for _, n := range naming.Names(e.Hostname, *name, *count, taken) {
		spec := runner.Spec{Scope: *s, Name: n, Labels: *labels, Group: *group, Ephemeral: *ephemeral, Token: pat}
		if err := k.Register(ctx, spec); err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
		e.Logf("Remove it later with: github-runner deregister %s", n)
	}
	return nil
}

func cmdDeregister(ctx context.Context, args []string, e runner.Env) error {
	var name string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	fs, finish := newFlags("deregister", &e)
	scope := scopeFlags(fs)
	pattern := fs.String("pattern", "", "regular expression: every runner whose name matches")
	token := fs.String("token", "", "PAT to use instead of the runner's own or config.env's")
	patName := fs.String("pat-name", "GH_PAT", "config.env variable holding the PAT")
	if err := parse(fs, args); err != nil {
		return err
	}
	finish()
	if name == "" && fs.NArg() > 0 {
		name = fs.Arg(0)
	}
	if (name == "") == (*pattern == "") {
		return usagef("deregister needs a runner name or --pattern, not both")
	}
	s, err := scope(false)
	if err != nil {
		return err
	}
	pat := *token
	if pat == "" && s != nil {
		pat, _ = config.PAT(e.State, "", *patName) // a runner's own PAT may still do
	}
	if name != "" {
		return runner.Deregister(ctx, e, kinds(e), name, s, pat)
	}
	re, err := regexp.Compile(*pattern)
	if err != nil {
		return usagef("--pattern: %v", err)
	}
	return runner.DeregisterPattern(ctx, e, kinds(e), re, s, pat)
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
	var name string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		name, args = args[0], args[1:]
	}
	if err := parse(fs, args); err != nil {
		return "", err
	}
	if name == "" && fs.NArg() > 0 {
		name = fs.Arg(0)
	}
	if name == "" {
		return "", usagef("%s needs a runner name", fs.Name())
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
	if kind, err := runner.KindOf(e.Dir(name)); err != nil {
		return err
	} else if kind != "macos" {
		return fmt.Errorf("%s is not a macos runner (it is %s); Docker keeps Docker runners running", name, kind)
	}
	l := &macos.Loop{Env: e, Name: name, Sleep: macos.Sleep}
	return l.Run(ctx)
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

func cmdSchedule(ctx context.Context, args []string, e runner.Env) error {
	fs, finish := newFlags("schedule", &e)
	defer finish()
	remove := fs.Bool("remove", false, "remove the hourly prune")
	if err := parse(fs, args); err != nil {
		return err
	}
	return schedule.Install(ctx, e, goos, *remove)
}
