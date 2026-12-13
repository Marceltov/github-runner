// Package runner holds what every kind of runner shares: the Runner
// interface, the runner directory and deregistering.
package runner

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/Marceltov/github-runner/internal/config"
	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/system"
)

// Spec is one runner to register.
type Spec struct {
	Scope     github.Scope
	Name      string // final name, hostname prefix included
	Labels    string
	Group     string
	Ephemeral bool
	Token     string // the PAT
	Settings  string // the runners file's settings for this runner, canonical JSON
}

// Runner is one kind of runner (docker, macos).
type Runner interface {
	Kind() string
	// Preflight checks the machine before anything is registered.
	Preflight(ctx context.Context) error
	// Register creates runners/<name> and starts the runner.
	Register(ctx context.Context, s Spec) error
	// Stop stops the local runner without touching GitHub.
	Stop(ctx context.Context, name string) error
}

// Env is what every kind needs from its surroundings.
type Env struct {
	State      string
	Exec       system.Exec
	GitHub     func(token string) *github.Client
	Out        io.Writer
	Home       string
	Executable string // this program, as other programs should call it
	UID        int
	Hostname   string // prefix of every runner name
}

// Dir is runners/<name> in the state directory.
func (e Env) Dir(name string) string { return filepath.Join(e.State, "runners", name) }

// Logf prints a line to Out.
func (e Env) Logf(format string, args ...any) { fmt.Fprintf(e.Out, format+"\n", args...) }

// KindOf reads RUNNER_KIND from a runner directory's .env; runners made by the
// shell scripts have none and are Docker runners.
func KindOf(dir string) (string, error) {
	env, err := config.ReadEnv(filepath.Join(dir, ".env"))
	if err != nil {
		return "", err
	}
	if env["RUNNER_KIND"] == "" {
		return "docker", nil
	}
	return env["RUNNER_KIND"], nil
}

// Local lists the runner directories in the state directory.
func Local(e Env) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(e.State, "runners"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, d := range entries {
		if d.IsDir() && !strings.HasPrefix(d.Name(), ".") {
			names = append(names, d.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// ScopeOf reads a runner's scope and PAT from its .env.
func ScopeOf(env map[string]string) github.Scope {
	if env["RUNNER_SCOPE"] == "org" {
		return github.Scope{Org: env["ORG_NAME"]}
	}
	return github.Scope{Repo: strings.TrimPrefix(env["REPO_URL"], "https://github.com/")}
}

// Deregister stops and removes runners/<name> if it exists, then removes the
// registration from GitHub if it is still there. scope and token default to
// the runner's own .env.
func Deregister(ctx context.Context, e Env, kinds map[string]Runner, name string, scope *github.Scope, token string) error {
	dir := e.Dir(name)
	if _, err := os.Stat(dir); err == nil {
		env, err := config.ReadEnv(filepath.Join(dir, ".env"))
		if err != nil {
			return err
		}
		if scope == nil {
			s := ScopeOf(env)
			scope = &s
		}
		if token == "" {
			token = env["ACCESS_TOKEN"]
		}
		kind, _ := KindOf(dir)
		k, ok := kinds[kind]
		if !ok {
			return fmt.Errorf("%s: unknown runner kind %q", dir, kind)
		}
		e.Logf("==> Stopping %s (%s)", name, kind)
		if err := k.Stop(ctx, name); err != nil {
			return err
		}
		e.Logf("==> Removing %s", dir)
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	} else if scope == nil {
		return fmt.Errorf("no runner %s here; pass --org or --repo to remove its registration from GitHub", name)
	}
	return removeRemote(ctx, e, *scope, token, func(n string) bool { return n == name }, name)
}

func removeRemote(ctx context.Context, e Env, s github.Scope, token string, match func(string) bool, what string) error {
	if token == "" {
		return fmt.Errorf("no PAT to check GitHub for %s; pass --token or set one in config.env", what)
	}
	gh := e.GitHub(token)
	runners, err := gh.ListRunners(ctx, s)
	if err != nil {
		return err
	}
	found := false
	for _, r := range runners {
		if !match(r.Name) {
			continue
		}
		found = true
		e.Logf("==> %s is still registered on GitHub (id %d); removing it", r.Name, r.ID)
		if err := gh.DeleteRunner(ctx, s, r.ID); err != nil {
			return err
		}
	}
	if !found {
		e.Logf("No registration for %s on GitHub: already clean.", what)
	}
	return nil
}

// DeregisterPattern deregisters every local runner whose name matches, then,
// with a scope, removes every matching registration left on GitHub.
func DeregisterPattern(ctx context.Context, e Env, kinds map[string]Runner, pattern *regexp.Regexp, scope *github.Scope, token string) error {
	names, err := Local(e)
	if err != nil {
		return err
	}
	handled := map[string]bool{}
	for _, n := range names {
		if pattern.MatchString(n) {
			if err := Deregister(ctx, e, kinds, n, scope, token); err != nil {
				return err
			}
			handled[n] = true
		}
	}
	if scope == nil {
		return nil
	}
	// Only registrations with no local runner: the ones above are done.
	match := func(n string) bool { return pattern.MatchString(n) && !handled[n] }
	return removeRemote(ctx, e, *scope, token, match, "/"+pattern.String()+"/")
}

// CommonEnv is the start of every runner's .env: its kind, PAT, scope, name,
// group and labels, in this order. Kinds append their own keys.
func CommonEnv(kind string, s Spec) ([]string, map[string]string) {
	scope, org, repoURL := "repo", "", ""
	if s.Scope.IsOrg() {
		scope, org = "org", s.Scope.Org
	} else {
		repoURL = s.Scope.URL()
	}
	keys := []string{"RUNNER_KIND", "ACCESS_TOKEN", "RUNNER_SCOPE", "ORG_NAME", "REPO_URL", "RUNNER_NAME", "RUNNER_GROUP", "LABELS", "SETTINGS"}
	return keys, map[string]string{
		"RUNNER_KIND": kind, "ACCESS_TOKEN": s.Token, "RUNNER_SCOPE": scope, "ORG_NAME": org,
		"REPO_URL": repoURL, "RUNNER_NAME": s.Name, "RUNNER_GROUP": s.Group, "LABELS": s.Labels,
		"SETTINGS": s.Settings,
	}
}

// EphemeralValue is EPHEMERAL's value: empty unless set, because the Docker image
// checks -n $EPHEMERAL.
func (s Spec) EphemeralValue() string {
	if s.Ephemeral {
		return "true"
	}
	return ""
}
