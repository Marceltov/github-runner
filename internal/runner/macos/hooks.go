package macos

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/Marceltov/github-runner/internal/config"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

// The hooks give every job a fresh simulator named after the runner
// ($SIMULATOR_NAME in the job), so jobs on several runners never share one.

type simList struct {
	Runtimes []struct {
		Identifier           string `json:"identifier"`
		Name                 string `json:"name"`
		Version              string `json:"version"`
		Platform             string `json:"platform"`
		IsAvailable          bool   `json:"isAvailable"`
		SupportedDeviceTypes []struct {
			Identifier    string `json:"identifier"`
			Name          string `json:"name"`
			ProductFamily string `json:"productFamily"`
		} `json:"supportedDeviceTypes"`
	} `json:"runtimes"`
	Devices map[string][]struct {
		UDID  string `json:"udid"`
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"devices"`
}

// newer compares dotted versions numerically.
func newer(a, b string) bool {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < max(len(as), len(bs)); i++ {
		var x, y int
		if i < len(as) {
			x, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			y, _ = strconv.Atoi(bs[i])
		}
		if x != y {
			return x > y
		}
	}
	return false
}

// pickSimulator returns the device type and runtime identifiers for want:
// empty for the newest available iOS runtime (the one supporting the most
// device types when several share a version) and its first iPhone, which
// simctl lists newest first; or "<device type name>,<runtime name>".
func pickSimulator(listJSON []byte, want string) (deviceType, runtimeID string, err error) {
	var l simList
	if err := json.Unmarshal(listJSON, &l); err != nil {
		return "", "", fmt.Errorf("reading `xcrun simctl list -j`: %w", err)
	}
	if want == "" {
		best := -1
		for i, r := range l.Runtimes {
			if r.Platform != "iOS" || !r.IsAvailable {
				continue
			}
			if best < 0 || newer(r.Version, l.Runtimes[best].Version) ||
				(r.Version == l.Runtimes[best].Version && len(r.SupportedDeviceTypes) > len(l.Runtimes[best].SupportedDeviceTypes)) {
				best = i
			}
		}
		if best < 0 {
			return "", "", fmt.Errorf("no iOS simulator runtime installed: install one in Xcode → Settings → Components")
		}
		r := l.Runtimes[best]
		for _, d := range r.SupportedDeviceTypes {
			if d.ProductFamily == "iPhone" {
				return d.Identifier, r.Identifier, nil
			}
		}
		return "", "", fmt.Errorf("%s supports no iPhone", r.Name)
	}
	devName, rtName, ok := strings.Cut(want, ",")
	if !ok {
		return "", "", fmt.Errorf(`simulator %q: want "<device type>,<runtime>", e.g. "iPhone 17,iOS 26.1"`, want)
	}
	devName, rtName = strings.TrimSpace(devName), strings.TrimSpace(rtName)
	for _, r := range l.Runtimes {
		if r.Name != rtName || !r.IsAvailable {
			continue
		}
		for _, d := range r.SupportedDeviceTypes {
			if d.Name == devName {
				return d.Identifier, r.Identifier, nil
			}
		}
	}
	return "", "", fmt.Errorf("simulator %q: no available runtime %q with device type %q (see `xcrun simctl list`)", want, rtName, devName)
}

func simctl(args ...string) system.Cmd {
	return system.Cmd{Name: "xcrun", Args: append([]string{"simctl"}, args...)}
}

// deleteNamed shuts down and deletes every simulator named name.
func deleteNamed(ctx context.Context, e runner.Env, name string) ([]byte, error) {
	out, err := e.Exec.Output(ctx, simctl("list", "-j"))
	if err != nil {
		return nil, fmt.Errorf("xcrun simctl list: %w", err)
	}
	var l simList
	if err := json.Unmarshal(out, &l); err != nil {
		return nil, fmt.Errorf("reading `xcrun simctl list -j`: %w", err)
	}
	running := map[string]bool{}
	var udids []string
	for _, devs := range l.Devices {
		for _, d := range devs {
			if d.Name == name {
				udids = append(udids, d.UDID)
				running[d.UDID] = d.State != "Shutdown"
			}
		}
	}
	sort.Strings(udids)
	for _, u := range udids {
		if running[u] {
			_ = e.Exec.Run(ctx, simctl("shutdown", u)) // it may have stopped meanwhile
		}
		if err := e.Exec.Run(ctx, simctl("delete", u)); err != nil {
			return nil, fmt.Errorf("deleting simulator %s: %w", u, err)
		}
	}
	return out, nil
}

// JobStarted replaces the runner's simulator with a fresh one.
func JobStarted(ctx context.Context, e runner.Env, name string) error {
	env, err := config.ReadEnv(filepath.Join(e.Dir(name), ".env"))
	if err != nil {
		return err
	}
	list, err := deleteNamed(ctx, e, name)
	if err != nil {
		return err
	}
	dt, rt, err := pickSimulator(list, env["SIMULATOR"])
	if err != nil {
		return err
	}
	e.Logf("==> Creating simulator %s (%s, %s)", name, dt, rt)
	return e.Exec.Run(ctx, simctl("create", name, dt, rt))
}

// JobCompleted removes the runner's simulator.
func JobCompleted(ctx context.Context, e runner.Env, name string) error {
	_, err := deleteNamed(ctx, e, name)
	return err
}
