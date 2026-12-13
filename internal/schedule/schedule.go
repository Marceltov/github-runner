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

// Install adds the hourly prune, or with remove takes it away. Idempotent.
func Install(ctx context.Context, e runner.Env, goos string, remove bool) error {
	exe := macos.StableExecutable(e.Executable)
	if goos == "darwin" {
		return installLaunchd(ctx, e, exe, remove)
	}
	return installCron(ctx, e, exe, remove)
}

func installCron(ctx context.Context, e runner.Env, exe string, remove bool) error {
	cmd := "'" + strings.ReplaceAll(exe, "'", `'\''`) + "' prune >> /var/log/prune-github-runner.log 2>&1"
	line := "0 * * * * " + cmd
	current, _ := e.Exec.Output(ctx, system.Cmd{Name: "crontab", Args: []string{"-l"}}) // fails when there is none
	var keep []string
	present := false
	for _, l := range strings.Split(strings.TrimRight(string(current), "\n"), "\n") {
		if l == "" {
			continue
		}
		if strings.Contains(l, cmd) {
			present = true
			if remove {
				continue
			}
		}
		keep = append(keep, l)
	}
	switch {
	case remove && !present:
		e.Logf("No prune line in the crontab: nothing to remove.")
		return nil
	case !remove && present:
		e.Logf("Already installed: %s", line)
		return nil
	case !remove:
		keep = append(keep, line)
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
	if remove {
		e.Logf("Removed the prune line from the crontab.")
	} else {
		e.Logf("Installed: %s (log: /var/log/prune-github-runner.log)", line)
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
        <string>prune</string>
        <string>--dind-only</string>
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

func installLaunchd(ctx context.Context, e runner.Env, exe string, remove bool) error {
	plist := filepath.Join(e.Home, "Library", "LaunchAgents", label+".plist")
	domain := fmt.Sprintf("gui/%d", e.UID)
	_ = e.Exec.Run(ctx, system.Cmd{Name: "launchctl", Args: []string{"bootout", domain, plist}})
	if remove {
		if err := os.Remove(plist); err != nil && !os.IsNotExist(err) {
			return err
		}
		e.Logf("Removed LaunchAgent %s.", label)
		return nil
	}
	log := filepath.Join(e.Home, "Library", "Logs", "prune-github-runner.log")
	var b bytes.Buffer
	plistTmpl.Execute(&b, map[string]string{"Label": label, "Exe": exe, "Log": log})
	for _, d := range []string{filepath.Dir(plist), filepath.Dir(log)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if err := os.WriteFile(plist, b.Bytes(), 0o644); err != nil {
		return err
	}
	if err := e.Exec.Run(ctx, system.Cmd{Name: "launchctl", Args: []string{"bootstrap", domain, plist}}); err != nil {
		return err
	}
	e.Logf("Installed LaunchAgent %s: hourly `github-runner prune --dind-only` (log: %s)", label, log)
	return nil
}
