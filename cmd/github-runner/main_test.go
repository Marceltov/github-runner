package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

type harness struct {
	env    runner.Env
	rec    *system.Recorder
	state  string
	remote []github.RemoteRunner
}

func newHarness(t *testing.T) *harness {
	h := &harness{rec: &system.Recorder{}, state: t.TempDir()}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"runners": h.remote})
	}))
	t.Cleanup(srv.Close)
	h.env = runner.Env{
		Exec:     h.rec,
		Home:     t.TempDir(),
		Hostname: "h",
		GitHub: func(token string) *github.Client {
			c := github.New(token)
			c.BaseURL = srv.URL
			return c
		},
	}
	os.WriteFile(filepath.Join(h.state, "config.env"), []byte("GH_PAT=pat\n"), 0o600)
	return h
}

func (h *harness) run(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	args = append(args, "--state-dir", h.state)
	code := run(context.Background(), args, h.env, &out, &errb)
	return code, out.String(), errb.String()
}

func TestRegisterFlagErrors(t *testing.T) {
	cases := [][]string{
		{"register", "docker", "--org", "o", "--repo", "a/b", "--name", "x", "--labels", "l"},
		{"register", "docker", "--repo", "nope", "--name", "x", "--labels", "l"},
		{"register", "docker", "--org", "o", "--name", "bad name", "--labels", "l"},
		{"register", "docker", "--org", "o", "--name", "x", "--labels", "l", "--count", "0"},
		{"register", "docker", "--repo", "a/b", "--name", "x", "--labels", "l", "--group", "g"},
		{"register", "docker", "--org", "o", "--labels", "l"},
		{"register", "vm", "--org", "o", "--name", "x", "--labels", "l"},
		{"register"},
	}
	for _, c := range cases {
		h := newHarness(t)
		code, _, stderr := h.run(c...)
		if code != 2 || stderr == "" {
			t.Errorf("%v: code %d, stderr %q", c, code, stderr)
		}
		if len(h.rec.Calls) != 0 {
			t.Errorf("%v ran commands", c)
		}
	}
}

func TestRegisterDockerEndToEnd(t *testing.T) {
	h := newHarness(t)
	h.remote = []github.RemoteRunner{{ID: 1, Name: "h-spanwire-01"}}
	code, _, stderr := h.run("register", "docker", "--org", "Spanwire", "--name", "spanwire", "--labels", "docker", "--count", "2", "--ephemeral")
	if code != 0 {
		t.Fatalf("code %d: %s", code, stderr)
	}
	for _, n := range []string{"h-spanwire-02", "h-spanwire-03"} {
		env, err := os.ReadFile(filepath.Join(h.state, "runners", n, ".env"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(env), "ACCESS_TOKEN=pat\n") || !strings.Contains(string(env), "EPHEMERAL=true\n") {
			t.Fatalf("%s:\n%s", n, env)
		}
	}
}

func TestListShowsMissing(t *testing.T) {
	h := newHarness(t)
	h.remote = []github.RemoteRunner{{ID: 1, Name: "h-a", Status: "online"}}
	for _, n := range []string{"h-a", "h-b"} {
		dir := filepath.Join(h.state, "runners", n)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, ".env"), []byte("RUNNER_SCOPE=org\nORG_NAME=o\nACCESS_TOKEN=t\n"), 0o600)
	}
	code, out, stderr := h.run("list")
	if code != 0 {
		t.Fatalf("code %d: %s", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], "h-a") || !strings.Contains(lines[1], "online") ||
		!strings.Contains(lines[2], "h-b") || !strings.Contains(lines[2], "missing") {
		t.Fatalf("output:\n%s", out)
	}
}

func TestDeregisterNameBeforeFlags(t *testing.T) {
	h := newHarness(t)
	code, out, stderr := h.run("deregister", "h-gone", "--org", "o")
	if code != 0 || !strings.Contains(out, "already clean") {
		t.Fatalf("code %d out %q err %q", code, out, stderr)
	}
}

func TestRegisterMacOSFlagErrors(t *testing.T) {
	defer func(g string) { goos = g }(goos)
	cases := []struct {
		os   string
		args []string
	}{
		{"linux", []string{"register", "macos", "--org", "o", "--name", "x", "--labels", "xcode"}},
		{"darwin", []string{"register", "macos", "--org", "o", "--name", "x", "--labels", "xcode", "--image", "i"}},
		{"darwin", []string{"register", "macos", "--org", "o", "--name", "x", "--labels", "xcode", "--runner-version", "latest"}},
		{"darwin", []string{"register", "docker", "--org", "o", "--name", "x", "--labels", "l", "--runner-version", "2.1.0"}},
	}
	for _, c := range cases {
		goos = c.os
		h := newHarness(t)
		if code, _, stderr := h.run(c.args...); code != 2 {
			t.Errorf("%s %v: code %d, stderr %q", c.os, c.args, code, stderr)
		}
	}
}

func TestRegisterMacOSWarnsAboutDefaultGroup(t *testing.T) {
	defer func(g string) { goos = g }(goos)
	goos = "darwin"
	h := newHarness(t)
	h.rec.Responses = map[string]system.Response{"xcrun": {Err: os.ErrNotExist}} // stop after the warning
	_, out, _ := h.run("register", "macos", "--org", "o", "--name", "x", "--labels", "xcode")
	if !strings.Contains(out, "runner group Default") {
		t.Fatalf("no warning in %q", out)
	}
}

func TestRunNeedsAMacOSRunner(t *testing.T) {
	h := newHarness(t)
	if code, _, _ := h.run("run"); code != 2 {
		t.Fatalf("no name: code %d", code)
	}
	dir := filepath.Join(h.state, "runners", "h-d")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, ".env"), []byte("RUNNER_KIND=docker\n"), 0o600)
	if code, _, stderr := h.run("run", "h-d"); code != 1 || !strings.Contains(stderr, "not a macos runner") {
		t.Fatalf("docker runner: code %d %q", code, stderr)
	}
}

func TestHookCommandExitsZeroOnError(t *testing.T) {
	h := newHarness(t)
	h.rec.Responses = map[string]system.Response{"xcrun": {Err: os.ErrNotExist}}
	dir := filepath.Join(h.state, "runners", "h-x")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, ".env"), []byte("RUNNER_KIND=macos\n"), 0o600)
	for _, event := range []string{"job-started", "job-completed", "bogus"} {
		code, _, stderr := h.run("hook", event, "h-x")
		if code != 0 || !strings.Contains(stderr, "hook") {
			t.Errorf("%s: code %d stderr %q", event, code, stderr)
		}
	}
}

func TestPruneAndScheduleCommands(t *testing.T) {
	defer func(g string) { goos = g }(goos)
	goos = "darwin"
	h := newHarness(t)
	h.env.Executable = "/usr/local/bin/github-runner"
	if code, _, stderr := h.run("prune", "--dind-only", "--max-age", "12h"); code != 0 {
		t.Fatalf("prune: %d %s", code, stderr)
	}
	if code, _, stderr := h.run("schedule"); code != 0 {
		t.Fatalf("schedule: %d %s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(h.env.Home, "Library", "LaunchAgents", "com.github-runner.prune-dind.plist")); err != nil {
		t.Fatal(err)
	}
}
