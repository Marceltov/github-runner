// Package prune keeps the Docker runners' disks in check: every
// github-dind-* sidecar's daemon and, unless dindOnly, the host's.
//
// Age-based by default: only what is older than maxAge goes, so an image a
// job just pulled survives until the next job on that runner. A daemon whose
// data root is at or above thresholdPct full gets a full sweep instead. The
// registry mirror's volume is never touched.
package prune

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/Marceltov/github-runner/internal/system"
)

// Run prunes. dindOnly skips the host, for a machine also used for other work
// (a Mac), where a host-wide prune would wipe unrelated projects' images.
func Run(ctx context.Context, x system.Exec, out io.Writer, dindOnly bool, maxAge string, thresholdPct int) error {
	names, err := x.Output(ctx, system.Cmd{Name: "docker", Args: []string{"ps", "-a", "--filter", "name=github-dind-", "--format", "{{.Names}}"}})
	if err != nil {
		return fmt.Errorf("docker ps: %w", err)
	}
	var failed []string
	for _, c := range strings.Fields(string(names)) {
		docker := []string{"exec", c, "docker", "-H", "tcp://localhost:2375"}
		dfPrefix := []string{"exec", c}
		if err := prune(ctx, x, out, c, docker, dfPrefix, maxAge, thresholdPct, true); err != nil {
			failed = append(failed, c)
		}
	}
	if dindOnly {
		fmt.Fprintln(out, "==> --dind-only: skipping the host")
	} else if err := prune(ctx, x, out, "the host", nil, nil, maxAge, thresholdPct, false); err != nil {
		failed = append(failed, "the host")
	}
	if len(failed) > 0 {
		return fmt.Errorf("pruning failed for %s", strings.Join(failed, ", "))
	}
	return nil
}

func dockerCmd(prefix []string, args ...string) system.Cmd {
	return system.Cmd{Name: "docker", Args: append(append([]string{}, prefix...), args...)}
}

// usedPct is the Capacity column of `df -P <root>`, run on the host or, with
// dfPrefix, inside the sidecar; -1 when unknown.
func usedPct(ctx context.Context, x system.Exec, docker, dfPrefix []string) int {
	root, err := x.Output(ctx, dockerCmd(docker, "info", "--format", "{{.DockerRootDir}}"))
	if err != nil {
		return -1
	}
	df := system.Cmd{Name: "df", Args: []string{"-P", strings.TrimSpace(string(root))}}
	if dfPrefix != nil {
		df = dockerCmd(dfPrefix, "df", "-P", strings.TrimSpace(string(root)))
	}
	b, err := x.Output(ctx, df)
	if err != nil {
		return -1
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) < 2 {
		return -1
	}
	fields := strings.Fields(lines[1])
	if len(fields) < 5 {
		return -1
	}
	pct, err := strconv.Atoi(strings.TrimSuffix(fields[4], "%"))
	if err != nil {
		return -1
	}
	return pct
}

func prune(ctx context.Context, x system.Exec, out io.Writer, what string, docker, dfPrefix []string, maxAge string, thresholdPct int, volumes bool) error {
	pct := usedPct(ctx, x, docker, dfPrefix)
	shown := "unknown"
	if pct >= 0 {
		shown = strconv.Itoa(pct) + "%"
	}
	var cmds [][]string
	if pct >= thresholdPct {
		fmt.Fprintf(out, "==> Pruning %s (disk at %s, full sweep)\n", what, shown)
		if volumes {
			cmds = [][]string{{"system", "prune", "-af", "--volumes"}}
		} else {
			cmds = [][]string{{"system", "prune", "-af"}}
		}
	} else {
		fmt.Fprintf(out, "==> Pruning %s (disk at %s, keeping the last %s)\n", what, shown, maxAge)
		until := "until=" + maxAge
		cmds = [][]string{
			{"container", "prune", "-f", "--filter", until},
			{"image", "prune", "-af", "--filter", until},
			{"builder", "prune", "-af", "--filter", until},
		}
		if volumes {
			cmds = append(cmds, []string{"volume", "prune", "-f"})
		}
	}
	var firstErr error
	for _, c := range cmds {
		if err := x.Run(ctx, dockerCmd(docker, c...)); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
