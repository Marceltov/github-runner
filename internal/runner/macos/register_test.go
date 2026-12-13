package macos

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

type entry struct {
	name, body string
	typ        byte
	mode       int64
}

func tarball(t *testing.T, entries ...entry) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: e.mode, Size: int64(len(e.body))}
		if typ == tar.TypeSymlink {
			h.Linkname, h.Size = e.body, 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

type fixture struct {
	e       runner.Env
	rec     *system.Recorder
	k       *kind
	archive []byte
	sha     string
	apiHits int
}

func newFixture(t *testing.T) *fixture {
	f := &fixture{rec: &system.Recorder{}}
	f.archive = tarball(t, entry{name: "./config.sh", body: "#!/bin/sh\n", mode: 0o755}, entry{name: "bin/", typ: tar.TypeDir, mode: 0o755})
	sum := sha256.Sum256(f.archive)
	f.sha = hex.EncodeToString(sum[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".tar.gz") {
			w.Write(f.archive)
			return
		}
		f.apiHits++
		body := "<!-- BEGIN SHA osx-arm64 -->" + f.sha + "<!-- END SHA osx-arm64 -->"
		json.NewEncoder(w).Encode(map[string]string{"tag_name": "v2.330.0", "body": body})
	}))
	t.Cleanup(srv.Close)
	f.e = runner.Env{
		State: filepath.Join(t.TempDir(), "Application Support"), Exec: f.rec, Out: io.Discard, Home: t.TempDir(), UID: 501,
		Executable: "/opt/homebrew/Cellar/github-runner/0.1.0/bin/github-runner",
		GitHub: func(token string) *github.Client {
			c := github.New(token)
			c.BaseURL = srv.URL
			return c
		},
	}
	f.k = New(f.e, "", "", "arm64").(*kind)
	f.k.downloadURL = func(string) string { return srv.URL + "/runner.tar.gz" }
	return f
}

var spec = runner.Spec{Scope: github.Scope{Org: "o"}, Name: "h-xcode-01", Labels: "xcode", Group: "macos", Ephemeral: true, Token: "pat"}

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

func TestRegisterNeedsXcode(t *testing.T) {
	f := newFixture(t)
	f.rec.Responses = map[string]system.Response{"xcrun simctl": {Err: errors.New("xcrun: error: unable to find utility")}}
	err := f.k.Preflight(context.Background())
	if err == nil || !strings.Contains(err.Error(), "xcodebuild -runFirstLaunch") {
		t.Fatalf("%v", err)
	}
	if f.apiHits != 0 {
		t.Fatal("touched GitHub")
	}
}

func TestDownloadMismatchLeavesNoCache(t *testing.T) {
	f := newFixture(t)
	f.sha = strings.Repeat("0", 64)
	if err := f.k.Register(context.Background(), spec); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("%v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(f.e.State, "cache"))
	if len(entries) != 0 {
		t.Fatalf("cache holds %v", entries)
	}
	if _, err := os.Stat(f.e.Dir(spec.Name)); !os.IsNotExist(err) {
		t.Fatal("runner dir left behind")
	}
}

func TestCachedArchiveWithWrongSHAIsDeleted(t *testing.T) {
	f := newFixture(t)
	cached := filepath.Join(f.e.State, "cache", "actions-runner-osx-arm64-2.330.0.tar.gz")
	os.MkdirAll(filepath.Dir(cached), 0o755)
	os.WriteFile(cached, []byte("corrupt"), 0o644)
	if err := f.k.Register(context.Background(), spec); err != nil {
		t.Fatal(err) // a bad cached file is replaced by a fresh download
	}
	b, _ := os.ReadFile(cached)
	if !bytes.Equal(b, f.archive) {
		t.Fatal("cache not replaced")
	}
}

func TestUnpackRejectsEscapingEntries(t *testing.T) {
	for _, e := range []entry{
		{name: "../evil", body: "x", mode: 0o644},
		{name: "link", body: "../../etc", typ: tar.TypeSymlink},
		{name: "abs", body: "/etc/passwd", typ: tar.TypeSymlink},
	} {
		err := unpack(bytes.NewReader(tarball(t, e)), t.TempDir())
		if err == nil {
			t.Errorf("%s: accepted", e.name)
		}
	}
}

func TestRegisterWritesFilesAndPlist(t *testing.T) {
	f := newFixture(t)
	if err := f.k.Register(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	dir := f.e.Dir(spec.Name)
	if st, err := os.Stat(filepath.Join(dir, "runner", "config.sh")); err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("config.sh: %v %v", st, err)
	}
	env, _ := os.ReadFile(filepath.Join(dir, ".env"))
	want := "RUNNER_KIND=macos\nACCESS_TOKEN=pat\nRUNNER_SCOPE=org\nORG_NAME=o\nREPO_URL=\nRUNNER_NAME=h-xcode-01\nRUNNER_GROUP=macos\nLABELS=xcode\nSETTINGS=\nEPHEMERAL=true\nRUNNER_VERSION=2.330.0\nSIMULATOR=\n"
	if string(env) != want {
		t.Fatalf(".env:\n%s", env)
	}
	jobEnv, _ := os.ReadFile(filepath.Join(dir, "runner", ".env"))
	// The state directory has a space; actions/runner can't run a hook from there.
	hooks := filepath.Join(f.e.Home, ".local", "share", "github-runner", "hooks", "h-xcode-01")
	for _, line := range []string{
		"ACTIONS_RUNNER_HOOK_JOB_STARTED=" + hooks + "/job-started.sh\n",
		"ACTIONS_RUNNER_HOOK_JOB_COMPLETED=" + hooks + "/job-completed.sh\n",
		"DERIVED_DATA_PATH=" + dir + "/DerivedData\n",
		"SIMULATOR_NAME=h-xcode-01\n",
	} {
		if !strings.Contains(string(jobEnv), line) {
			t.Fatalf("runner/.env lacks %q:\n%s", line, jobEnv)
		}
	}
	// Every run: step is a script in the work directory, run the same way.
	if _, err := os.Stat(filepath.Join(f.e.Home, ".local", "share", "github-runner", "work", "h-xcode-01")); err != nil {
		t.Fatalf("work directory: %v", err)
	}
	hook, _ := os.ReadFile(filepath.Join(hooks, "job-started.sh"))
	if !strings.Contains(string(hook), "'/opt/homebrew/bin/github-runner' hook job-started --state-dir '"+f.e.State+"' 'h-xcode-01'") {
		t.Fatalf("hook:\n%s", hook)
	}
	plistPath := filepath.Join(f.e.Home, "Library", "LaunchAgents", "com.github-runner.h-xcode-01.plist")
	plist, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		"<string>com.github-runner.h-xcode-01</string>",
		"<string>/opt/homebrew/bin/github-runner</string>\n        <string>run</string>",
		"<string>" + f.e.State + "</string>",
		"<key>ThrottleInterval</key>\n    <integer>30</integer>",
		"github-runner-h-xcode-01.log",
	} {
		if !strings.Contains(string(plist), s) {
			t.Fatalf("plist lacks %q:\n%s", s, plist)
		}
	}
	wantCmds := []string{
		"launchctl bootout gui/501 " + plistPath,
		"launchctl bootstrap gui/501 " + plistPath,
		"launchctl enable gui/501/com.github-runner.h-xcode-01",
	}
	if got := f.rec.Commands(); !reflect.DeepEqual(got, wantCmds) {
		t.Fatalf("commands %q", got)
	}
}

func TestStopBootsOut(t *testing.T) {
	f := newFixture(t)
	plistPath := filepath.Join(f.e.Home, "Library", "LaunchAgents", "com.github-runner.h-a.plist")
	os.MkdirAll(filepath.Dir(plistPath), 0o755)
	os.WriteFile(plistPath, []byte("x"), 0o644)
	if err := f.k.Stop(context.Background(), "h-a"); err != nil {
		t.Fatal(err)
	}
	if got := f.rec.Commands(); !reflect.DeepEqual(got, []string{"launchctl bootout gui/501 " + plistPath}) {
		t.Fatalf("%q", got)
	}
	if _, err := os.Stat(plistPath); !os.IsNotExist(err) {
		t.Fatal("plist still there")
	}
}

func TestStopRemovesHooksAndWork(t *testing.T) {
	f := newFixture(t)
	hooks := filepath.Join(f.e.Home, ".local", "share", "github-runner", "hooks", "h-a")
	work := filepath.Join(f.e.Home, ".local", "share", "github-runner", "work", "h-a")
	os.MkdirAll(hooks, 0o755)
	os.WriteFile(filepath.Join(hooks, "job-started.sh"), []byte("x"), 0o755)
	os.MkdirAll(filepath.Join(work, "_temp"), 0o755)
	if err := f.k.Stop(context.Background(), "h-a"); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{hooks, work} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Fatalf("%s still there", d)
		}
	}
}

func TestRegisterRefusesHooksPathWithWhitespace(t *testing.T) {
	f := newFixture(t)
	f.k.e.Home = filepath.Join(t.TempDir(), "my home")
	err := f.k.Register(context.Background(), spec)
	if err == nil || !strings.Contains(err.Error(), "whitespace") {
		t.Fatalf("err = %v", err)
	}
	if f.apiHits != 0 {
		t.Fatal("asked GitHub before refusing")
	}
}
