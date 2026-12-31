// Package service keeps `github-runner run <name>` running for a runner: a
// per-user LaunchAgent on macOS, a systemd unit on Linux.
package service

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"

	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

var (
	//go:embed templates/launchagent.plist.tmpl
	plistTemplate string
	//go:embed templates/runner.service.tmpl
	unitTemplate string

	plistTmpl = template.Must(template.New("plist").Funcs(template.FuncMap{
		"xml": func(s string) string {
			var b bytes.Buffer
			xml.EscapeText(&b, []byte(s))
			return b.String()
		},
	}).Parse(plistTemplate))
	unitTmpl = template.Must(template.New("unit").Funcs(template.FuncMap{"quote": unitQuote}).Parse(unitTemplate))
)

// unitQuote quotes one word for a systemd unit, where % and $ expand.
func unitQuote(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`).Replace(s) + `"`
}

// A formula's Cellar/github-runner/<version>/bin/ or the cask's
// Caskroom/github-runner/<version>/: both go with the next upgrade.
var cellar = regexp.MustCompile(`^(.*)/(?:Cellar/github-runner/[^/]+/bin|Caskroom/github-runner/[^/]+)/github-runner$`)

// StableExecutable turns a Homebrew Cellar or Caskroom path, which changes
// with every upgrade, into the link Homebrew keeps in its bin directory.
func StableExecutable(path string) string {
	if m := cellar.FindStringSubmatch(path); m != nil {
		return m[1] + "/bin/github-runner"
	}
	return path
}

func label(name string) string { return "com.github-runner." + name }

// Unit is the systemd unit of a runner.
func Unit(name string) string { return "github-runner-" + name + ".service" }

func path(e runner.Env, goos, name string) string {
	if goos == "darwin" {
		return filepath.Join(e.Home, "Library", "LaunchAgents", label(name)+".plist")
	}
	return filepath.Join(e.UnitDir, Unit(name))
}

// Install starts the service of a runner, now and at every boot (macOS: login),
// and returns the command or file that shows its log.
func Install(ctx context.Context, e runner.Env, goos, name string) (string, error) {
	state, err := filepath.Abs(e.State)
	if err != nil {
		return "", err
	}
	args := []string{StableExecutable(e.Executable), "run", "--state-dir", state, name}
	file := path(e, goos, name)
	var b bytes.Buffer
	if goos != "darwin" {
		if err := unitTmpl.Execute(&b, map[string]any{"Name": name, "Home": e.Home, "Args": args}); err != nil {
			return "", err
		}
		if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
			return "", err
		}
		if err := e.Exec.Run(ctx, system.Cmd{Name: "systemctl", Args: []string{"daemon-reload"}}); err != nil {
			return "", err
		}
		return "journalctl -fu " + Unit(name), e.Exec.Run(ctx, system.Cmd{Name: "systemctl", Args: []string{"enable", "--now", Unit(name)}})
	}

	log := filepath.Join(e.Home, "Library", "Logs", "github-runner-"+name+".log")
	if err := plistTmpl.Execute(&b, map[string]any{"Label": label(name), "Args": args, "Log": log}); err != nil {
		return "", err
	}
	for _, f := range []string{file, log} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			return "", err
		}
	}
	if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
		return "", err
	}
	domain := fmt.Sprintf("gui/%d", e.UID)
	_, _ = e.Exec.Output(ctx, system.Cmd{Name: "launchctl", Args: []string{"bootout", domain, file}}) // fails, noisily, when not loaded
	if err := e.Exec.Run(ctx, system.Cmd{Name: "launchctl", Args: []string{"bootstrap", domain, file}}); err != nil {
		os.Remove(file)
		return "", err
	}
	return log, e.Exec.Run(ctx, system.Cmd{Name: "launchctl", Args: []string{"enable", domain + "/" + label(name)}})
}

// Remove stops a runner's service and removes it. A runner without one is fine.
func Remove(ctx context.Context, e runner.Env, goos, name string) error {
	file := path(e, goos, name)
	if _, err := os.Stat(file); os.IsNotExist(err) {
		return nil
	}
	if goos == "darwin" {
		_, _ = e.Exec.Output(ctx, system.Cmd{Name: "launchctl", Args: []string{"bootout", fmt.Sprintf("gui/%d", e.UID), file}}) // fails, noisily, when not loaded
		return os.Remove(file)
	}
	if err := e.Exec.Run(ctx, system.Cmd{Name: "systemctl", Args: []string{"disable", "--now", Unit(name)}}); err != nil {
		return err
	}
	if err := os.Remove(file); err != nil {
		return err
	}
	return e.Exec.Run(ctx, system.Cmd{Name: "systemctl", Args: []string{"daemon-reload"}})
}
