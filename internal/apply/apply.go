package apply

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Marceltov/github-runner/internal/config"
	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/manifest"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/runner/docker"
	"github.com/Marceltov/github-runner/internal/runner/macos"
	"github.com/Marceltov/github-runner/internal/schedule"
)

// leftover is a registration on GitHub with this machine's prefix, offline,
// with no runner here and none in the file.
type leftover struct {
	scope github.Scope
	token string
	r     github.RemoteRunner
}

// Apply converges this machine to the runners file. Every PAT is resolved and
// every preflight runs before the first change; with check it prints the plan
// and changes nothing.
func Apply(ctx context.Context, e runner.Env, f *manifest.File, goos, goarch string, check bool) error {
	wanted, err := f.Wanted(e.Hostname)
	if err != nil {
		return err
	}
	tokens := map[string]string{}
	for i := range wanted {
		w := &wanted[i]
		if w.Kind == "macos" && goos != "darwin" {
			return fmt.Errorf("%s: macos runners run on macOS only", w.Name)
		}
		if _, ok := tokens[w.PAT]; !ok {
			pat, err := config.PAT(e.State, w.PAT)
			if err != nil {
				return fmt.Errorf("%s: %w", w.Name, err)
			}
			tokens[w.PAT] = pat
		}
		w.Spec.Token = tokens[w.PAT]
	}

	names, err := runner.Local(e)
	if err != nil {
		return err
	}
	local := map[string]string{}
	for _, n := range names {
		env, err := config.ReadEnv(filepath.Join(e.Dir(n), ".env"))
		if err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
		local[n] = env["SETTINGS"]
	}
	actions := Plan(local, wanted)

	checked := map[string]bool{}
	for _, a := range actions {
		if (a.Op == OpCreate || a.Op == OpRecreate) && !checked[a.Want.Kind] {
			checked[a.Want.Kind] = true
			if err := kindFor(e, a.Want, goarch).Preflight(ctx); err != nil {
				return err
			}
		}
	}
	leftovers, err := findLeftovers(ctx, e, wanted, local)
	if err != nil {
		return err
	}
	pruneChange := ""
	if f.Prune != nil {
		if pruneChange, err = schedule.Change(ctx, e, goos, f.Prune.Schedule, f.Prune.DindOnly); err != nil {
			return err
		}
	}

	if len(wanted) == 0 && len(local) > 0 {
		e.Logf("Warning: the file lists no runners: apply removes all %d runners here.", len(local))
	}
	if !printPlan(e, actions, leftovers, pruneChange) {
		e.Logf("Nothing to change.")
		return nil
	}
	if check {
		e.Logf("Check only: nothing changed.")
		return nil
	}
	for _, a := range actions {
		if a.Op == OpCreate || a.Op == OpRecreate {
			warnDefaultGroup(e, a.Want)
		}
	}

	stop := map[string]runner.Runner{"docker": docker.New(e, docker.DefaultImage), "macos": macos.New(e, "", "", goarch)}
	var errs []error
	for _, a := range actions {
		var err error
		switch a.Op {
		case OpRemove:
			err = runner.Deregister(ctx, e, stop, a.Name)
		case OpRecreate:
			if err = runner.Deregister(ctx, e, stop, a.Name); err == nil {
				err = kindFor(e, a.Want, goarch).Register(ctx, a.Want.Spec)
			}
		case OpCreate:
			err = kindFor(e, a.Want, goarch).Register(ctx, a.Want.Spec)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s %s: %w", a.Op, a.Name, err))
			if a.Op != OpRemove {
				cleanUp(ctx, e, stop, a.Name)
			}
		}
	}
	for _, l := range leftovers {
		e.Logf("==> Deleting the registration %s from %s", l.r.Name, l.scope)
		if err := e.GitHub(l.token).DeleteRunner(ctx, l.scope, l.r.ID); err != nil {
			errs = append(errs, fmt.Errorf("delete %s: %w", l.r.Name, err))
		}
	}
	if pruneChange != "" {
		if err := schedule.Converge(ctx, e, goos, f.Prune.Schedule, f.Prune.DindOnly); err != nil {
			errs = append(errs, fmt.Errorf("prune schedule: %w", err))
		}
	}
	return errors.Join(errs...)
}

// cleanUp removes what a failed create left, so the next apply creates the
// runner again instead of keeping a half-made one.
func cleanUp(ctx context.Context, e runner.Env, stop map[string]runner.Runner, name string) {
	if _, err := os.Stat(e.Dir(name)); err != nil {
		return
	}
	e.Logf("==> Cleaning up %s after the failure", name)
	if err := runner.Deregister(ctx, e, stop, name); err != nil {
		e.Logf("Cleaning up %s failed too: %v; remove %s by hand", name, err, e.Dir(name))
	}
}

func kindFor(e runner.Env, w *manifest.Wanted, goarch string) runner.Runner {
	if w.Kind == "macos" {
		return macos.New(e, w.RunnerVersion, w.Simulator, goarch)
	}
	return docker.New(e, w.Image)
}

func warnDefaultGroup(e runner.Env, w *manifest.Wanted) {
	if w.Kind == "macos" && w.Spec.Scope.IsOrg() && w.Spec.Group == "Default" {
		e.Logf("Warning: %s is in runner group Default. Jobs run on this Mac without isolation; put macOS runners in a group limited to the repositories that need them, not one public repositories can use.", w.Name)
	}
}

// findLeftovers lists, for every scope in the file, the offline registrations
// named <host>-… that are neither wanted nor here. Online ones are left alone:
// another machine whose hostname starts with this one's may own them.
func findLeftovers(ctx context.Context, e runner.Env, wanted []manifest.Wanted, local map[string]string) ([]leftover, error) {
	keep := map[string]bool{}
	for n := range local {
		keep[n] = true
	}
	type scoped struct {
		scope github.Scope
		token string
	}
	scopes := map[string]scoped{}
	for _, w := range wanted {
		keep[w.Name] = true
		scopes[w.Spec.Scope.String()] = scoped{w.Spec.Scope, w.Spec.Token}
	}
	keys := make([]string, 0, len(scopes))
	for k := range scopes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []leftover
	for _, k := range keys {
		s := scopes[k]
		rs, err := e.GitHub(s.token).ListRunners(ctx, s.scope)
		if err != nil {
			return nil, err
		}
		for _, r := range rs {
			if strings.HasPrefix(r.Name, e.Hostname+"-") && !keep[r.Name] && r.Status == "offline" {
				out = append(out, leftover{s.scope, s.token, r})
			}
		}
	}
	return out, nil
}

// printPlan prints what apply will do and reports whether there is anything.
func printPlan(e runner.Env, actions []Action, leftovers []leftover, pruneChange string) bool {
	changed, kept := false, 0
	for _, a := range actions {
		switch a.Op {
		case OpRemove:
			e.Logf("  - remove %s", a.Name)
		case OpRecreate:
			e.Logf("  ~ recreate %s (%s)", a.Name, strings.Join(a.Changes, "; "))
		case OpCreate:
			e.Logf("  + create %s", a.Name)
		case OpKeep:
			kept++
			continue
		}
		changed = true
	}
	for _, l := range leftovers {
		e.Logf("  - delete %s from %s (offline, no runner here)", l.r.Name, l.scope)
		changed = true
	}
	if pruneChange != "" {
		e.Logf("  ~ %s", pruneChange)
		changed = true
	}
	if changed && kept > 0 {
		e.Logf("  (%d unchanged)", kept)
	}
	return changed
}
