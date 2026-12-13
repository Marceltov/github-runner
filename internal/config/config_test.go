package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStateDirPrecedence(t *testing.T) {
	env := map[string]string{"GITHUB_RUNNER_STATE_DIR": "/from/env"}
	get := func(k string) string { return env[k] }
	none := func(string) string { return "" }
	cases := []struct {
		flag, goos string
		getenv     func(string) string
		want       string
	}{
		{"/from/flag", "linux", get, "/from/flag"},
		{"", "linux", get, "/from/env"},
		{"", "linux", none, "/var/lib/github-runner"},
		{"", "darwin", none, "/Users/m/Library/Application Support/github-runner"},
	}
	for _, c := range cases {
		if got := StateDir(c.flag, c.goos, "/Users/m", c.getenv); got != c.want {
			t.Errorf("StateDir(%q, %q) = %q, want %q", c.flag, c.goos, got, c.want)
		}
	}
}

func TestReadEnvFirstWinsAndKeepsEquals(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(p, []byte("# comment\n\nA=1\nA=2\nB=x=y\n"), 0o600)
	got, err := ReadEnv(p)
	if err != nil {
		t.Fatal(err)
	}
	if got["A"] != "1" || got["B"] != "x=y" || len(got) != 2 {
		t.Fatalf("got %v", got)
	}
}

func TestWriteEnvMode0600(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", ".env")
	if err := WriteEnv(p, []string{"B", "A"}, map[string]string{"A": "1", "B": ""}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if string(b) != "B=\nA=1\n" {
		t.Fatalf("content %q", b)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode().Perm())
	}
}

func TestPATErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := PAT(dir, "", "GH_PAT"); err == nil || !strings.Contains(err.Error(), "config.env") {
		t.Fatalf("missing file: %v", err)
	}
	os.WriteFile(filepath.Join(dir, "config.env"), []byte("OTHER=x\n"), 0o600)
	if _, err := PAT(dir, "", "GH_PAT"); err == nil || !strings.Contains(err.Error(), "GH_PAT") {
		t.Fatalf("missing var: %v", err)
	}
	if _, err := PAT(dir, "", "1BAD"); err == nil {
		t.Fatal("bad name accepted")
	}
}

func TestPAT(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "config.env"), []byte("GH_PAT_X=secret\n"), 0o600)
	if got, _ := PAT(dir, "", "GH_PAT_X"); got != "secret" {
		t.Fatalf("got %q", got)
	}
	if got, _ := PAT(dir, "direct", "GH_PAT_X"); got != "direct" {
		t.Fatalf("token should win, got %q", got)
	}
}
