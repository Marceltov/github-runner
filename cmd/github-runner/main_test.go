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

func TestPruneCommand(t *testing.T) {
	h := newHarness(t)
	if code, _, stderr := h.run("prune", "--dind-only", "--max-age", "12h"); code != 0 {
		t.Fatalf("prune: %d %s", code, stderr)
	}
}

func TestApplyFlags(t *testing.T) {
	h := newHarness(t)
	file := filepath.Join(t.TempDir(), "runners.yaml")
	os.WriteFile(file, []byte("runners:\n  - {name: a, kind: docker, org: o, labels: [docker]}\n"), 0o644)
	for _, flag := range []string{"--check", "--dry-run"} {
		code, out, stderr := h.run("apply", file, flag)
		if code != 0 || !strings.Contains(out, "+ create h-a-01") || !strings.Contains(out, "Check only") {
			t.Fatalf("%s: code %d out %q err %q", flag, code, out, stderr)
		}
	}
	if _, err := os.Stat(filepath.Join(h.state, "runners")); !os.IsNotExist(err) {
		t.Fatal("--check created runners")
	}
	if code, out, stderr := h.run("apply", "--check", file); code != 0 || !strings.Contains(out, "Check only") {
		t.Fatalf("flag first: code %d %q", code, stderr)
	}
	if code, _, _ := h.run("apply"); code != 2 {
		t.Fatalf("no file: code %d", code)
	}
	if code, _, stderr := h.run("apply", filepath.Join(t.TempDir(), "missing.yaml")); code != 2 || !strings.Contains(stderr, "missing.yaml") {
		t.Fatalf("missing file: code %d %q", code, stderr)
	}
	if code, out, stderr := h.run("apply", file); code != 0 || !strings.Contains(out, "+ create h-a-01") {
		t.Fatalf("apply: code %d %q", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(h.state, "runners", "h-a-01", ".env")); err != nil {
		t.Fatal(err)
	}
}

func TestRemovedCommandsAreUnknown(t *testing.T) {
	h := newHarness(t)
	for _, c := range []string{"register", "deregister", "schedule"} {
		if code, _, stderr := h.run(c); code != 2 || !strings.Contains(stderr, "unknown command") {
			t.Errorf("%s: code %d %q", c, code, stderr)
		}
	}
}
