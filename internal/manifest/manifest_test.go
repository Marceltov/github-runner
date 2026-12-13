package manifest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	p := filepath.Join(t.TempDir(), "runners.yaml")
	os.WriteFile(p, []byte(body), 0o644)
	return p
}

const good = `runners:
  - name: spanwire
    kind: docker
    org: Spanwire
    labels: [docker]
    count: 3
    ephemeral: true
  - name: xcode
    kind: macos
    org: Spanwire
    group: macos
    labels: [xcode, ios]
    pat: GH_PAT_SPANWIRE
    simulator: "iPhone 18 Pro,iOS 27.2"
  - name: one
    kind: docker
    repo: a/b
    labels: [docker]
prune:
  schedule: true
  dind_only: true
`

func TestLoadRejectsUnknownKeyWithLine(t *testing.T) {
	_, err := Load(write(t, "runners:\n  - name: a\n    kind: docker\n    org: o\n    labels: [x]\n    lables: [y]\n"))
	if err == nil || !strings.Contains(err.Error(), "line 6") || !strings.Contains(err.Error(), "lables") {
		t.Fatalf("%v", err)
	}
}

func TestValidationNamesLine(t *testing.T) {
	entries := map[string]string{
		"org and repo":             "kind: docker\n    org: o\n    repo: a/b\n    labels: [x]",
		"group with repo":          "kind: docker\n    repo: a/b\n    group: g\n    labels: [x]",
		"image on macos":           "kind: macos\n    org: o\n    image: i\n    labels: [x]",
		"runner_version on docker": "kind: docker\n    org: o\n    runner_version: 2.1.0\n    labels: [x]",
		"bad runner_version":       "kind: macos\n    org: o\n    runner_version: latest\n    labels: [x]",
		"count 0":                  "kind: docker\n    org: o\n    count: -1\n    labels: [x]",
		"unknown kind":             "kind: vm\n    org: o\n    labels: [x]",
		"no labels":                "kind: docker\n    org: o",
		"no scope":                 "kind: docker\n    labels: [x]",
		"bad repo":                 "kind: docker\n    repo: nope\n    labels: [x]",
		"bad pat":                  "kind: docker\n    org: o\n    pat: 1X\n    labels: [x]",
	}
	for what, body := range entries {
		p := write(t, "runners:\n  - name: ok\n    kind: docker\n    org: o\n    labels: [x]\n  - name: a\n    "+body+"\n")
		_, err := Load(p)
		if err == nil || !strings.Contains(err.Error(), "line 6") {
			t.Errorf("%s: %v", what, err)
		}
	}
	if _, err := Load(write(t, "runners:\n  - name: bad name\n    kind: docker\n    org: o\n    labels: [x]\n")); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Errorf("bad name: %v", err)
	}
}

func TestDuplicateNamesRejected(t *testing.T) {
	_, err := Load(write(t, "runners:\n  - {name: a, kind: docker, org: o, labels: [x]}\n  - {name: a, kind: docker, org: p, labels: [x]}\n"))
	if err == nil || !strings.Contains(err.Error(), "line 3") {
		t.Fatalf("%v", err)
	}
}

func TestWantedNumbersAndDefaults(t *testing.T) {
	f, err := Load(write(t, good))
	if err != nil {
		t.Fatal(err)
	}
	w, err := f.Wanted("h")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, x := range w {
		names = append(names, x.Name)
	}
	if got := strings.Join(names, " "); got != "h-spanwire-01 h-spanwire-02 h-spanwire-03 h-xcode-01 h-one-01" {
		t.Fatalf("names %s", got)
	}
	if w[0].PAT != "GH_PAT" || w[0].Spec.Group != "Default" || w[0].Image != "myoung34/github-runner:ubuntu-noble" || !w[0].Spec.Ephemeral {
		t.Fatalf("defaults %+v", w[0])
	}
	if w[3].Spec.Labels != "ios,xcode" || w[3].PAT != "GH_PAT_SPANWIRE" || w[3].Spec.Scope.Org != "Spanwire" {
		t.Fatalf("xcode %+v", w[3])
	}
	if w[4].Spec.Scope.Repo != "a/b" || w[4].Spec.Group != "" {
		t.Fatalf("repo entry %+v", w[4])
	}
	if !f.Prune.Schedule || !f.Prune.DindOnly {
		t.Fatalf("prune %+v", f.Prune)
	}
}

func TestSettingsStable(t *testing.T) {
	a, _ := Load(write(t, "runners:\n  - {name: a, kind: docker, org: o, labels: [y, x]}\n"))
	b, _ := Load(write(t, "runners:\n  - {name: a, kind: docker, org: o, labels: [x, y], count: 1, group: Default, pat: GH_PAT}\n"))
	wa, _ := a.Wanted("h")
	wb, _ := b.Wanted("h")
	if wa[0].Settings != wb[0].Settings || wa[0].Settings == "" {
		t.Fatalf("%s\n%s", wa[0].Settings, wb[0].Settings)
	}
	if !strings.Contains(wa[0].Settings, `"labels":["x","y"]`) {
		t.Fatalf("%s", wa[0].Settings)
	}
}

func TestExampleFileLoads(t *testing.T) {
	f, err := Load("../../examples/runners.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if w, _ := f.Wanted("h"); len(w) != 6 {
		t.Fatalf("%d runners", len(w))
	}
}
