// Package config finds the state directory and reads and writes the
// KEY=value env files kept in it.
package config

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// StateDir is where runners, downloads and config.env live: flag, else
// $GITHUB_RUNNER_STATE_DIR, else the per-OS default.
func StateDir(flag, goos, home string, getenv func(string) string) string {
	if flag != "" {
		return flag
	}
	if v := getenv("GITHUB_RUNNER_STATE_DIR"); v != "" {
		return v
	}
	if goos == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "github-runner")
	}
	return "/var/lib/github-runner"
}

// ReadEnv reads KEY=value lines; comments and blank lines are skipped and the
// first occurrence of a key wins.
func ReadEnv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	s := bufio.NewScanner(f)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if _, seen := out[k]; !seen {
			out[k] = v
		}
	}
	return out, s.Err()
}

// WriteEnv writes keys in order, mode 0600, creating parent directories.
func WriteEnv(path string, keys []string, values map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s\n", k, values[k])
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		return err
	}
	return os.Chmod(path, 0o600) // WriteFile keeps an existing file's mode
}

// SetEnv replaces the value of key in an env file, in one step: a runner's
// service may be reading it.
func SetEnv(path, key, value string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, key+"=") {
			lines[i] = key + "=" + value
		}
	}
	tmp := path + ".new"
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// PAT returns the variable patName from <state>/config.env.
func PAT(stateDir, patName string) (string, error) {
	if !envName.MatchString(patName) {
		return "", fmt.Errorf("pat %q is not a valid variable name", patName)
	}
	path := filepath.Join(stateDir, "config.env")
	env, err := ReadEnv(path)
	if err != nil {
		return "", fmt.Errorf("no PAT: cannot read %s (%v); put %s=<PAT> there", path, err, patName)
	}
	if env[patName] == "" {
		return "", fmt.Errorf("no PAT: %s has no %s; add it", path, patName)
	}
	return env[patName], nil
}
