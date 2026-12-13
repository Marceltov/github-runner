// Package macos is the native macOS runner kind: GitHub's actions/runner on
// the Mac itself, kept running by a per-user LaunchAgent, for jobs that need
// macOS (Xcode, the simulators). Jobs run on the host without isolation;
// each runner has its own build folder and simulator.
package macos

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
	"time"

	"github.com/Marceltov/github-runner/internal/config"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

var (
	//go:embed templates/launchagent.plist.tmpl
	plistTemplate string
	//go:embed templates/hook.sh.tmpl
	hookTemplate string

	funcs = template.FuncMap{
		"xml": func(s string) string {
			var b bytes.Buffer
			xml.EscapeText(&b, []byte(s))
			return b.String()
		},
		"sh": shellQuote,
	}
	plistTmpl = template.Must(template.New("plist").Funcs(funcs).Parse(plistTemplate))
	hookTmpl  = template.Must(template.New("hook").Funcs(funcs).Parse(hookTemplate))
)

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

type kind struct {
	e         runner.Env
	version   string // actions/runner version, empty for the latest
	simulator string // "<device type>,<runtime>", empty for the newest iPhone
	platform  string
	// downloadURL maps the release's URL to the one fetched (tests point it
	// at a local server).
	downloadURL func(string) string
	http        *http.Client
}

// New returns the macOS runner kind for a Mac with the given GOARCH.
func New(e runner.Env, version, simulator, goarch string) runner.Runner {
	platform := "osx-arm64"
	if goarch == "amd64" {
		platform = "osx-x64"
	}
	return &kind{
		e: e, version: version, simulator: simulator, platform: platform,
		downloadURL: func(u string) string { return u },
		http:        &http.Client{Timeout: 10 * time.Minute},
	}
}

func (k *kind) Kind() string { return "macos" }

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

func (k *kind) label(name string) string { return "com.github-runner." + name }

func (k *kind) plistPath(name string) string {
	return filepath.Join(k.e.Home, "Library", "LaunchAgents", k.label(name)+".plist")
}

// actions/runner runs a job hook and every `run:` step as `bash -e <path>`
// without quoting the path (ScriptHandler.cs), and a step's script is written
// into the work directory's _temp. Neither path may contain whitespace, and the
// macOS state directory (~/Library/Application Support/github-runner) does: a
// runner's hooks and work directory are the two things kept outside it.
func (k *kind) hooksDir(name string) string { return hooksDir(k.e.Home, name) }

func hooksDir(home, name string) string {
	return filepath.Join(home, ".local", "share", "github-runner", "hooks", name)
}

func workDir(home, name string) string {
	return filepath.Join(home, ".local", "share", "github-runner", "work", name)
}

func (k *kind) domain() string { return fmt.Sprintf("gui/%d", k.e.UID) }

// Preflight checks that Xcode's simulators are there, before GitHub is asked
// for anything.
func (k *kind) Preflight(ctx context.Context) error {
	_, err := k.e.Exec.Output(ctx, system.Cmd{Name: "xcrun", Args: []string{"simctl", "list", "-j", "runtimes"}})
	if err != nil {
		return fmt.Errorf("xcrun simctl failed (%v): install Xcode, then run `sudo xcodebuild -license accept` and `xcodebuild -runFirstLaunch`", err)
	}
	return nil
}

func (k *kind) Register(ctx context.Context, s runner.Spec) (err error) {
	dir := k.e.Dir(s.Name)
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s already exists: pick another --name, or deregister %s first", dir, s.Name)
	}
	hooks, work := k.hooksDir(s.Name), workDir(k.e.Home, s.Name)
	for _, d := range []string{hooks, work} {
		if strings.ContainsAny(d, " \t\n") {
			return fmt.Errorf("%s contains whitespace, which actions/runner cannot run a job's scripts from", d)
		}
	}
	release, err := k.e.GitHub(s.Token).RunnerRelease(ctx, k.version, k.platform)
	if err != nil {
		return err
	}
	archive, err := k.fetch(ctx, release.Version, release.URL, release.SHA256)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
			os.RemoveAll(hooks)
			os.RemoveAll(work)
		}
	}()
	k.e.Logf("==> Unpacking actions/runner v%s into %s", release.Version, dir)
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := unpack(f, filepath.Join(dir, "runner")); err != nil {
		return err
	}

	keys, values := runner.CommonEnv("macos", s)
	values["EPHEMERAL"], values["RUNNER_VERSION"], values["SIMULATOR"] = s.EphemeralValue(), release.Version, k.simulator
	if err := config.WriteEnv(filepath.Join(dir, ".env"), append(keys, "EPHEMERAL", "RUNNER_VERSION", "SIMULATOR"), values); err != nil {
		return err
	}
	// actions/runner reads runner/.env and passes it to every job.
	err = config.WriteEnv(filepath.Join(dir, "runner", ".env"),
		[]string{"ACTIONS_RUNNER_HOOK_JOB_STARTED", "ACTIONS_RUNNER_HOOK_JOB_COMPLETED", "DERIVED_DATA_PATH", "SIMULATOR_NAME"},
		map[string]string{
			"ACTIONS_RUNNER_HOOK_JOB_STARTED":   filepath.Join(hooks, "job-started.sh"),
			"ACTIONS_RUNNER_HOOK_JOB_COMPLETED": filepath.Join(hooks, "job-completed.sh"),
			"DERIVED_DATA_PATH":                 filepath.Join(dir, "DerivedData"),
			"SIMULATOR_NAME":                    s.Name,
		})
	if err != nil {
		return err
	}
	exe := StableExecutable(k.e.Executable)
	for _, event := range []string{"job-started", "job-completed"} {
		var b bytes.Buffer
		hookTmpl.Execute(&b, map[string]string{"Exe": exe, "Event": event, "State": k.e.State, "Name": s.Name})
		path := filepath.Join(hooks, event+".sh")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, b.Bytes(), 0o755); err != nil {
			return err
		}
	}
	for _, d := range []string{work, filepath.Join(dir, "DerivedData"), filepath.Join(k.e.Home, "Library", "Logs")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}

	log := filepath.Join(k.e.Home, "Library", "Logs", "github-runner-"+s.Name+".log")
	var b bytes.Buffer
	plistTmpl.Execute(&b, map[string]any{
		"Label": k.label(s.Name),
		"Args":  []string{exe, "run", "--state-dir", k.e.State, s.Name},
		"Log":   log,
	})
	plist := k.plistPath(s.Name)
	if err := os.MkdirAll(filepath.Dir(plist), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(plist, b.Bytes(), 0o644); err != nil {
		return err
	}
	k.e.Logf("==> Starting LaunchAgent %s", k.label(s.Name))
	_, _ = k.e.Exec.Output(ctx, system.Cmd{Name: "launchctl", Args: []string{"bootout", k.domain(), plist}}) // fails, noisily, when not loaded
	if err := k.e.Exec.Run(ctx, system.Cmd{Name: "launchctl", Args: []string{"bootstrap", k.domain(), plist}}); err != nil {
		os.Remove(plist)
		return err
	}
	if err := k.e.Exec.Run(ctx, system.Cmd{Name: "launchctl", Args: []string{"enable", k.domain() + "/" + k.label(s.Name)}}); err != nil {
		return err
	}
	k.e.Logf("Runner %s starting (native macOS). Its log: %s", s.Name, log)
	return nil
}

func (k *kind) Stop(ctx context.Context, name string) error {
	plist := k.plistPath(name)
	_, _ = k.e.Exec.Output(ctx, system.Cmd{Name: "launchctl", Args: []string{"bootout", k.domain(), plist}}) // fails, noisily, when not loaded
	if err := os.Remove(plist); err != nil && !os.IsNotExist(err) {
		return err
	}
	os.RemoveAll(workDir(k.e.Home, name))
	return os.RemoveAll(k.hooksDir(name))
}

// fetch returns the path of the verified archive in cache/, downloading it
// when it isn't there or doesn't match. Only a verified file is ever left in
// cache/ under its final name.
func (k *kind) fetch(ctx context.Context, version, url, wantSHA string) (string, error) {
	cache := filepath.Join(k.e.State, "cache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return "", err
	}
	final := filepath.Join(cache, fmt.Sprintf("actions-runner-%s-%s.tar.gz", k.platform, version))
	if got, err := fileSHA(final); err == nil {
		if got == wantSHA {
			return final, nil
		}
		k.e.Logf("==> %s does not match its SHA-256; downloading it again", final)
		os.Remove(final)
	}
	k.e.Logf("==> Downloading actions/runner v%s (%s)", version, k.platform)
	part := final + ".part"
	defer os.Remove(part)
	if err := k.download(ctx, k.downloadURL(url), part); err != nil {
		return "", err
	}
	got, err := fileSHA(part)
	if err != nil {
		return "", err
	}
	if got != wantSHA {
		return "", fmt.Errorf("SHA-256 mismatch for actions/runner v%s (%s): release notes say %s, the download is %s", version, k.platform, wantSHA, got)
	}
	return final, os.Rename(part, final)
}

func (k *kind) download(ctx context.Context, url, dst string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	resp, err := k.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("download %s: %s", url, resp.Status)
	}
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func fileSHA(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// inside reports whether path, cleaned, stays within root.
func inside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// unpack extracts a .tar.gz into dst, keeping modes and refusing entries
// (or symlinks) that would land outside dst.
func unpack(r io.Reader, dst string) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		target := filepath.Join(dst, h.Name)
		if !inside(dst, target) {
			return fmt.Errorf("archive entry %q points outside %s", h.Name, dst)
		}
		mode := os.FileMode(h.Mode).Perm()
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			if _, err := io.Copy(f, tr); err != nil {
				f.Close()
				return err
			}
			if err := f.Close(); err != nil {
				return err
			}
			if err := os.Chmod(target, mode); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if filepath.IsAbs(h.Linkname) || !inside(dst, filepath.Join(filepath.Dir(target), h.Linkname)) {
				return fmt.Errorf("archive symlink %q → %q points outside %s", h.Name, h.Linkname, dst)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(h.Linkname, target); err != nil {
				return err
			}
		}
	}
}
