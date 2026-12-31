package apply

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/manifest"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/system"
)

// fake is a machine and GitHub: a recorder for commands, an httptest server for
// the runners API that keeps registrations and records deletions.
type fake struct {
	t       *testing.T
	env     runner.Env
	rec     *system.Recorder
	out     *bytes.Buffer
	mu      sync.Mutex
	remote  []github.RemoteRunner
	deleted []string
	busy    bool // GitHub refuses to delete runners
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, rec: &system.Recorder{}, out: &bytes.Buffer{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Method == http.MethodDelete && f.busy {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		if r.Method == http.MethodDelete {
			id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			for i, x := range f.remote {
				if json.Number(id).String() == jsonID(x.ID) {
					f.deleted = append(f.deleted, x.Name)
					f.remote = append(f.remote[:i], f.remote[i+1:]...)
					break
				}
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/runner-groups") {
			w.Write([]byte(`{"runner_groups":[{"id":1,"name":"Default"}]}`))
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"total_count": len(f.remote), "runners": f.remote})
	}))
	t.Cleanup(srv.Close)
	state := t.TempDir()
	os.WriteFile(filepath.Join(state, "config.env"), []byte("GH_PAT=pat\nGH_PAT_B=patb\n"), 0o600)
	f.env = runner.Env{
		State: state, Exec: f.rec, Out: f.out, Home: t.TempDir(), Hostname: "h", UID: 501, UnitDir: t.TempDir(), Executable: "/usr/bin/github-runner",
		GitHub: func(token string) *github.Client {
			c := github.New(token)
			c.BaseURL = srv.URL
			return c
		},
	}
	return f
}

func jsonID(id int64) string { b, _ := json.Marshal(id); return string(b) }

func (f *fake) file(body string) *manifest.File {
	p := filepath.Join(f.t.TempDir(), "runners.yaml")
	os.WriteFile(p, []byte(body), 0o644)
	m, err := manifest.Load(p)
	if err != nil {
		f.t.Fatal(err)
	}
	return m
}

func (f *fake) apply(m *manifest.File, check bool) error {
	f.out.Reset()
	return Apply(context.Background(), f.env, m, "linux", "amd64", check)
}

func (f *fake) local() string {
	names, _ := runner.Local(f.env)
	return strings.Join(names, " ")
}

const two = "runners:\n  - {name: a, kind: docker, org: o, labels: [docker], count: 2}\n"

func TestApplyCreatesFromEmpty(t *testing.T) {
	f := newFake(t)
	if err := f.apply(f.file(two), false); err != nil {
		t.Fatal(err)
	}
	if f.local() != "h-a-01 h-a-02" {
		t.Fatalf("local %q", f.local())
	}
	env, _ := os.ReadFile(filepath.Join(f.env.Dir("h-a-01"), ".env"))
	if !strings.Contains(string(env), `SETTINGS={"ephemeral":false,"group":"Default"`) || !strings.Contains(string(env), "ACCESS_TOKEN=pat\n") {
		t.Fatalf(".env:\n%s", env)
	}
	if !strings.Contains(f.out.String(), "+ create h-a-01") {
		t.Fatalf("out:\n%s", f.out)
	}
}

func TestApplyTwiceChangesNothing(t *testing.T) {
	f := newFake(t)
	m := f.file(two)
	if err := f.apply(m, false); err != nil {
		t.Fatal(err)
	}
	n := len(f.rec.Commands())
	if err := f.apply(m, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "Nothing to change.") {
		t.Fatalf("out:\n%s", f.out)
	}
	for _, c := range f.rec.Commands()[n:] {
		if c != "crontab -l" {
			t.Fatalf("second run ran %q", c)
		}
	}
}

func TestApplyCheckChangesNothing(t *testing.T) {
	f := newFake(t)
	f.remote = []github.RemoteRunner{{ID: 7, Name: "h-gone-01", Status: "offline"}}
	m := f.file(two + "prune: {schedule: true}\n")
	if err := f.apply(m, true); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.rec.Commands() {
		if c != "crontab -l" && c != "systemctl show --property=Version" {
			t.Fatalf("check ran %q", c)
		}
	}
	if f.local() != "" || len(f.deleted) != 0 {
		t.Fatalf("check changed: %q %q", f.local(), f.deleted)
	}
	for _, s := range []string{"+ create h-a-01", "+ create h-a-02", "- delete h-gone-01", "~ install the hourly prune", "Check only"} {
		if !strings.Contains(f.out.String(), s) {
			t.Fatalf("out lacks %q:\n%s", s, f.out)
		}
	}
}

func TestApplyRemovesUnlisted(t *testing.T) {
	f := newFake(t)
	if err := f.apply(f.file(two), false); err != nil {
		t.Fatal(err)
	}
	if err := f.apply(f.file("runners:\n  - {name: a, kind: docker, org: o, labels: [docker]}\n"), false); err != nil {
		t.Fatal(err)
	}
	if f.local() != "h-a-01" || !strings.Contains(f.out.String(), "- remove h-a-02") {
		t.Fatalf("local %q, out:\n%s", f.local(), f.out)
	}
}

func TestApplyRecreatesChanged(t *testing.T) {
	f := newFake(t)
	if err := f.apply(f.file(two), false); err != nil {
		t.Fatal(err)
	}
	n := len(f.rec.Commands())
	if err := f.apply(f.file(strings.Replace(two, "[docker]", "[docker, big]", 1)), false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), `~ recreate h-a-01 (labels: ["docker"] → ["big","docker"])`) {
		t.Fatalf("out:\n%s", f.out)
	}
	env, _ := os.ReadFile(filepath.Join(f.env.Dir("h-a-01"), ".env"))
	if !strings.Contains(string(env), "LABELS=big,docker\n") {
		t.Fatalf(".env:\n%s", env)
	}
	var downs int
	for _, c := range f.rec.Commands()[n:] {
		if strings.HasSuffix(c, " down") {
			downs++
		}
	}
	if downs != 2 {
		t.Fatalf("stopped %d runners: %q", downs, f.rec.Commands()[n:])
	}
}

func TestApplyDeletesGitHubLeftoversWithPrefixOnly(t *testing.T) {
	f := newFake(t)
	f.remote = []github.RemoteRunner{
		{ID: 1, Name: "h-old-01", Status: "offline"},
		{ID: 2, Name: "other-x-01", Status: "offline"},
		{ID: 3, Name: "h-busy-01", Status: "online"},
		{ID: 4, Name: "h-a-01", Status: "offline"},
	}
	if err := f.apply(f.file(two), false); err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.deleted, " ") != "h-old-01" {
		t.Fatalf("deleted %q", f.deleted)
	}
}

func TestApplyStopsBeforeChangesWhenAPATIsMissing(t *testing.T) {
	f := newFake(t)
	m := f.file(two + "  - {name: b, kind: docker, org: p, labels: [x], pat: GH_PAT_NOPE}\n")
	err := f.apply(m, false)
	if err == nil || !strings.Contains(err.Error(), "GH_PAT_NOPE") {
		t.Fatalf("err %v", err)
	}
	if len(f.rec.Commands()) != 0 || f.local() != "" {
		t.Fatalf("changed: %q %q", f.rec.Commands(), f.local())
	}
}

func TestApplyRefusesMacOSRunnersOffMacOS(t *testing.T) {
	f := newFake(t)
	err := f.apply(f.file("runners:\n  - {name: x, kind: macos, org: o, group: g, labels: [xcode]}\n"), false)
	if err == nil || !strings.Contains(err.Error(), "macOS") {
		t.Fatalf("err %v", err)
	}
}

func TestApplyRetriesAFailedCreate(t *testing.T) {
	f := newFake(t)
	dir := f.env.Dir("h-a-01")
	up := "docker compose -f " + filepath.Join(dir, "docker-compose.yaml") + " --env-file " + filepath.Join(dir, ".env") + " up --no-start"
	f.rec.Responses = map[string]system.Response{up: {Err: os.ErrPermission}}
	m := f.file("runners:\n  - {name: a, kind: docker, org: o, labels: [docker]}\n")
	if err := f.apply(m, false); err == nil || !strings.Contains(err.Error(), "create h-a-01") {
		t.Fatalf("err %v", err)
	}
	f.rec.Responses = nil
	if err := f.apply(m, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "+ create h-a-01") {
		t.Fatalf("second run did not create again:\n%s", f.out)
	}
}

func TestApplyLeavesThePruneAloneWithoutAPruneKey(t *testing.T) {
	f := newFake(t)
	f.rec.Responses = map[string]system.Response{"crontab -l": {Out: []byte("0 * * * * '/usr/bin/github-runner' prune >> /var/log/prune-github-runner.log 2>&1\n")}}
	if err := f.apply(f.file(two), false); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.rec.Commands() {
		if strings.HasPrefix(c, "crontab") {
			t.Fatalf("touched the crontab: %q", c)
		}
	}
	if err := f.apply(f.file(two+"prune: {schedule: false}\n"), true); err != nil || !strings.Contains(f.out.String(), "~ remove the hourly prune") {
		t.Fatalf("%v\n%s", err, f.out)
	}
}

func TestApplyWarnsWhenTheFileListsNoRunners(t *testing.T) {
	f := newFake(t)
	if err := f.apply(f.file(two), false); err != nil {
		t.Fatal(err)
	}
	if err := f.apply(f.file("prune: {schedule: false}\n"), true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "Warning: the file lists no runners: apply removes all 2 runners here") {
		t.Fatalf("out:\n%s", f.out)
	}
	if err := f.apply(f.file(two), true); err != nil || strings.Contains(f.out.String(), "Warning") {
		t.Fatalf("%v\n%s", err, f.out)
	}
}

// A runner an older version made has the PAT in its container: apply replaces it.
func TestApplyRecreatesRunnersMadeWithThePAT(t *testing.T) {
	f := newFake(t)
	m := f.file("runners:\n  - {name: a, kind: docker, org: o, labels: [docker]}\n")
	if err := f.apply(m, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.env.Dir("h-a-01"), ".env")
	b, _ := os.ReadFile(path)
	os.WriteFile(path, []byte(strings.Replace(string(b), `"registration":"jit",`, "", 1)), 0o600)
	f.remote = []github.RemoteRunner{{ID: 4, Name: "h-a-01", Status: "online"}}
	if err := f.apply(m, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), `~ recreate h-a-01 (registration: (none) → "jit")`) || strings.Join(f.deleted, " ") != "h-a-01" {
		t.Fatalf("deleted %q, out:\n%s", f.deleted, f.out)
	}
}

// GitHub refuses to delete a runner it thinks is busy; the machine still gets
// its runner back.
func TestApplyRecreatesABusyRunner(t *testing.T) {
	f := newFake(t)
	if err := f.apply(f.file(two), false); err != nil {
		t.Fatal(err)
	}
	f.remote, f.busy = []github.RemoteRunner{{ID: 4, Name: "h-a-01", Status: "online"}}, true
	err := f.apply(f.file(strings.Replace(two, "[docker]", "[big]", 1)), false)
	if err == nil || !strings.Contains(err.Error(), "recreate h-a-01") {
		t.Fatalf("err %v", err)
	}
	env, _ := os.ReadFile(filepath.Join(f.env.Dir("h-a-01"), ".env"))
	if !strings.Contains(string(env), "LABELS=big\n") {
		t.Fatalf("not recreated: %q", env)
	}
}

func TestApplyStopsBeforeChangesWhenTheGroupIsUnknown(t *testing.T) {
	f := newFake(t)
	err := f.apply(f.file("runners:\n  - {name: a, kind: docker, org: o, group: nope, labels: [docker]}\n"), false)
	if err == nil || !strings.Contains(err.Error(), `no runner group "nope"`) || f.local() != "" {
		t.Fatalf("err %v, local %q", err, f.local())
	}
}

func TestApplyReplacesThePATInPlace(t *testing.T) {
	f := newFake(t)
	m := f.file(two)
	if err := f.apply(m, false); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(f.env.State, "config.env"), []byte("GH_PAT=new\n"), 0o600)
	n := len(f.rec.Commands())
	if err := f.apply(m, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(f.env.Dir("h-a-01"), ".env")
	env, _ := os.ReadFile(path)
	st, _ := os.Stat(path)
	if !strings.Contains(string(env), "ACCESS_TOKEN=new\n") || !strings.Contains(string(env), "LABELS=docker\n") || st.Mode().Perm() != 0o600 {
		t.Fatalf(".env %v:\n%s", st.Mode(), env)
	}
	if got := f.rec.Commands()[n:]; len(got) != 0 {
		t.Fatalf("ran %q", got)
	}
	if err := f.apply(m, false); err != nil || !strings.Contains(f.out.String(), "Nothing to change.") {
		t.Fatalf("%v\n%s", err, f.out)
	}
}
