// Package schedule installs the hourly prune: a root crontab line on Linux, a
// LaunchAgent on macOS (cron on recent macOS needs Full Disk Access and
// silently doesn't run without it).
package schedule

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/runner/macos"
	"github.com/Marceltov/github-runner/internal/system"
)

const label = "com.github-runner.prune-dind"

const cronLog = "/var/log/prune-github-runner.log"

// Change says what Converge would change, or "" when the schedule is as wanted.
// It only reads.
func Change(ctx context.Context, e runner.Env, goos string, on, dindOnly bool) (string, error) {
	cur, want, err := state(ctx, e, goos, on, dindOnly)
	if err != nil || cur == want {
		return "", err
	}
	what := "the hourly prune"
	if dindOnly {
		what += " (--dind-only)"
	}
	switch {
	case !on:
		return "remove the hourly prune", nil
	case cur == "":
		return "install " + what, nil
	}
	return "update " + what, nil
}

// Converge installs, updates or removes the hourly prune so that it matches on
// and dindOnly. Idempotent.
func Converge(ctx context.Context, e runner.Env, goos string, on, dindOnly bool) error {
	cur, want, err := state(ctx, e, goos, on, dindOnly)
	if err != nil || cur == want {
		return err
	}
	if goos == "darwin" {
		return convergeLaunchd(ctx, e, want)
	}
	return convergeCron(ctx, e, want)
}

// state returns the installed entry (a crontab line, or the LaunchAgent's
// plist) and the wanted one, each "" when absent.
func state(ctx context.Context, e runner.Env, goos string, on, dindOnly bool) (string, string, error) {
	exe := macos.StableExecutable(e.Executable)
	if goos == "darwin" {
		cur, err := os.ReadFile(plistPath(e))
		if err != nil && !os.IsNotExist(err) {
			return "", "", err
		}
		want := ""
		if on {
			var b bytes.Buffer
			plistTmpl.Execute(&b, map[string]any{"Label": label, "Exe": exe, "Log": launchdLog(e), "DindOnly": dindOnly})
			want = b.String()
		}
		return string(cur), want, nil
	}
	cur := ""
	for _, l := range cronLines(ctx, e) {
		if strings.Contains(l, cronLog) {
			cur = l
		}
	}
	want := ""
	if on {
		args := " prune"
		if dindOnly {
			args += " --dind-only"
		}
		want = "0 * * * * '" + strings.ReplaceAll(exe, "'", `'\''`) + "'" + args + " >> " + cronLog + " 2>&1"
	}
	return cur, want, nil
}

func cronLines(ctx context.Context, e runner.Env) []string {
	current, _ := e.Exec.Output(ctx, system.Cmd{Name: "crontab", Args: []string{"-l"}}) // fails when there is none
	var out []string
	for _, l := range strings.Split(strings.TrimRight(string(current), "\n"), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func convergeCron(ctx context.Context, e runner.Env, want string) error {
	var keep []string
	for _, l := range cronLines(ctx, e) {
		if !strings.Contains(l, cronLog) {
			keep = append(keep, l)
		}
	}
	if want != "" {
		keep = append(keep, want)
	}
	tmp, err := os.CreateTemp("", "crontab-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	tmp.WriteString(strings.Join(keep, "\n") + "\n")
	tmp.Close()
	if err := e.Exec.Run(ctx, system.Cmd{Name: "crontab", Args: []string{tmp.Name()}}); err != nil {
		return err
	}
	if want == "" {
		e.Logf("Removed the prune line from the crontab.")
	} else {
		e.Logf("Installed: %s", want)
	}
	return nil
}

var plistTmpl = template.Must(template.New("prune").Parse(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
    <key>Label</key>
    <string>{{.Label}}</string>
    <key>ProgramArguments</key>
    <array>
        <string>{{.Exe}}</string>
        <string>prune</string>{{if .DindOnly}}
        <string>--dind-only</string>{{end}}
    </array>
    <key>EnvironmentVariables</key>
    <dict>
        <key>PATH</key>
        <string>/usr/local/bin:/opt/homebrew/bin:/Applications/Docker.app/Contents/Resources/bin:/usr/bin:/bin:/usr/sbin:/sbin</string>
    </dict>
    <key>StartCalendarInterval</key>
    <dict>
        <key>Minute</key>
        <integer>0</integer>
    </dict>
    <key>RunAtLoad</key>
    <true/>
    <key>StandardOutPath</key>
    <string>{{.Log}}</string>
    <key>StandardErrorPath</key>
    <string>{{.Log}}</string>
</dict>
</plist>
`))

func plistPath(e runner.Env) string {
	return filepath.Join(e.Home, "Library", "LaunchAgents", label+".plist")
}

func launchdLog(e runner.Env) string {
	return filepath.Join(e.Home, "Library", "Logs", "prune-github-runner.log")
}

func convergeLaunchd(ctx context.Context, e runner.Env, want string) error {
	plist := plistPath(e)
	domain := fmt.Sprintf("gui/%d", e.UID)
	_, _ = e.Exec.Output(ctx, system.Cmd{Name: "launchctl", Args: []string{"bootout", domain, plist}}) // fails, noisily, when not loaded
	if want == "" {
		if err := os.Remove(plist); err != nil && !os.IsNotExist(err) {
			return err
		}
		e.Logf("Removed LaunchAgent %s.", label)
		return nil
	}
	for _, d := range []string{filepath.Dir(plist), filepath.Dir(launchdLog(e))} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(plist, []byte(want), 0o644); err != nil {
		return err
	}
	if err := e.Exec.Run(ctx, system.Cmd{Name: "launchctl", Args: []string{"bootstrap", domain, plist}}); err != nil {
		return err
	}
	e.Logf("Installed LaunchAgent %s: hourly `github-runner prune` (log: %s)", label, launchdLog(e))
	return nil
}
