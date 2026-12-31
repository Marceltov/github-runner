package service

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

func TestStableExecutable(t *testing.T) {
	cases := map[string]string{
		"/opt/homebrew/Cellar/github-runner/0.1.0/bin/github-runner": "/opt/homebrew/bin/github-runner",
		"/usr/local/Cellar/github-runner/0.2.0/bin/github-runner":    "/usr/local/bin/github-runner",
		"/usr/local/bin/github-runner":                               "/usr/local/bin/github-runner",
		"/opt/homebrew/Caskroom/github-runner/0.1.0/github-runner":   "/opt/homebrew/bin/github-runner",
	}
	for in, want := range cases {
		if got := StableExecutable(in); got != want {
			t.Errorf("StableExecutable(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSystemdUnit(t *testing.T) {
	rec := &system.Recorder{}
	e := runner.Env{State: "/srv/a b/100%", Exec: rec, Out: io.Discard, Home: "/root", Executable: "/usr/bin/github-runner", UnitDir: t.TempDir()}
	if _, err := Install(context.Background(), e, "linux", "h-a-01"); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(e.UnitDir, "github-runner-h-a-01.service")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`ExecStart="/usr/bin/github-runner" "run" "--state-dir" "/srv/a b/100%%" "h-a-01"` + "\n",
		`Environment="HOME=/root"` + "\n",
	} {
		if !strings.Contains(string(b), s) {
			t.Fatalf("unit lacks %q:\n%s", s, b)
		}
	}
	for range 2 { // the second time there is nothing to remove
		if err := Remove(context.Background(), e, "linux", "h-a-01"); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"systemctl daemon-reload", "systemctl enable --now github-runner-h-a-01.service", "systemctl disable --now github-runner-h-a-01.service", "systemctl daemon-reload"}
	if got := rec.Commands(); !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatal("unit still there")
	}
}
