// Package manifest reads the runners file: every runner this machine should have,
// and whether the hourly prune is installed. It is the only way runners are
// created and removed (`github-runner apply`).
package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/Marceltov/github-runner/internal/github"
	"github.com/Marceltov/github-runner/internal/runner"
	"github.com/Marceltov/github-runner/internal/runner/docker"
)

// File is the runners file.
type File struct {
	Runners []Entry `yaml:"runners"`
	Prune   *Prune  `yaml:"prune"` // nil: the file leaves the schedule alone
}

// Prune says whether the hourly prune is installed, and whether it prunes only
// the runners' Docker-in-Docker daemons.
type Prune struct {
	Schedule bool `yaml:"schedule"`
	DindOnly bool `yaml:"dind_only"`
}

// Entry is one entry under runners: Count runners of one kind and settings.
type Entry struct {
	Name          string   `yaml:"name"`
	Kind          string   `yaml:"kind"`
	Org           string   `yaml:"org"`
	Repo          string   `yaml:"repo"`
	Labels        []string `yaml:"labels"`
	Count         int      `yaml:"-"`
	RawCount      *int     `yaml:"count"`
	Group         string   `yaml:"group"`
	Ephemeral     bool     `yaml:"ephemeral"`
	PAT           string   `yaml:"pat"`
	Image         string   `yaml:"image"`
	RunnerVersion string   `yaml:"runner_version"`
	Simulator     string   `yaml:"simulator"`
	Line          int      `yaml:"-"`
}

// Wanted is one runner the file asks for, with every default filled in.
type Wanted struct {
	Name, Kind, PAT, Image, RunnerVersion, Simulator string
	Spec                                             runner.Spec // Token empty
	Settings                                         string      // canonical JSON, stored as SETTINGS
}

var (
	nameRe    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
	repoRe    = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	patRe     = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	versionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
)

// Load reads and checks the file. Unknown keys and invalid entries fail with
// their line, before anything is changed.
func Load(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			return &File{}, nil
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	lines := entryLines(&doc)
	seen := map[string]int{}
	for i := range f.Runners {
		e := &f.Runners[i]
		if i < len(lines) {
			e.Line = lines[i]
		}
		if err := e.check(); err != nil {
			return nil, fmt.Errorf("%s: line %d: runner %q: %w", path, e.Line, e.Name, err)
		}
		if first, ok := seen[e.Name]; ok {
			return nil, fmt.Errorf("%s: line %d: runner %q is already defined on line %d", path, e.Line, e.Name, first)
		}
		seen[e.Name] = e.Line
	}
	return &f, nil
}

// entryLines returns the line of each item under runners.
func entryLines(doc *yaml.Node) []int {
	if len(doc.Content) == 0 {
		return nil
	}
	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "runners" {
			var lines []int
			for _, item := range root.Content[i+1].Content {
				lines = append(lines, item.Line)
			}
			return lines
		}
	}
	return nil
}

func (e *Entry) check() error {
	if !nameRe.MatchString(e.Name) {
		return errors.New("name must be lowercase letters, digits and dashes")
	}
	switch e.Kind {
	case "docker":
		if e.RunnerVersion != "" || e.Simulator != "" {
			return errors.New("runner_version and simulator are for kind macos")
		}
	case "macos":
		if e.Image != "" {
			return errors.New("image is for kind docker")
		}
		if e.RunnerVersion != "" && !versionRe.MatchString(e.RunnerVersion) {
			return fmt.Errorf("runner_version %q is not a version like 2.330.0", e.RunnerVersion)
		}
	case "":
		return errors.New("kind is missing (docker or macos)")
	default:
		return fmt.Errorf("unknown kind %q (docker or macos)", e.Kind)
	}
	switch {
	case e.Org != "" && e.Repo != "":
		return errors.New("org and repo: give one")
	case e.Org == "" && e.Repo == "":
		return errors.New("org or repo is missing")
	case e.Repo != "" && !repoRe.MatchString(e.Repo):
		return fmt.Errorf("repo %q is not owner/name", e.Repo)
	case e.Repo != "" && e.Group != "":
		return errors.New("group is for org runners only")
	}
	if len(e.Labels) == 0 {
		return errors.New("labels are missing")
	}
	for _, l := range e.Labels {
		if l == "" || strings.ContainsAny(l, ", ") {
			return fmt.Errorf("label %q: no commas or spaces", l)
		}
	}
	if e.PAT != "" && !patRe.MatchString(e.PAT) {
		return fmt.Errorf("pat %q is not a variable name", e.PAT)
	}
	e.Count = 1
	if e.RawCount != nil {
		if *e.RawCount < 1 {
			return errors.New("count must be at least 1")
		}
		e.Count = *e.RawCount
	}
	return nil
}

// Wanted lists every runner the file asks for on the host, named
// <host>-<name>-NN, in file order.
func (f *File) Wanted(host string) ([]Wanted, error) {
	var out []Wanted
	for _, e := range f.Runners {
		labels := append([]string(nil), e.Labels...)
		sort.Strings(labels)
		scope := github.Scope{Org: e.Org, Repo: e.Repo}
		group := e.Group
		if group == "" && scope.IsOrg() {
			group = "Default"
		}
		pat := e.PAT
		if pat == "" {
			pat = "GH_PAT"
		}
		image := e.Image
		if image == "" && e.Kind == "docker" {
			image = docker.DefaultImage
		}
		fields := map[string]any{
			"kind": e.Kind, "org": e.Org, "repo": e.Repo, "labels": labels, "group": group,
			"ephemeral": e.Ephemeral, "pat": pat, "image": image,
			"runner_version": e.RunnerVersion, "simulator": e.Simulator,
		}
		if e.Kind == "docker" {
			// Recreates the runners of versions that gave the container the PAT.
			fields["registration"] = "jit"
		}
		settings, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		width := 2
		if w := len(fmt.Sprint(e.Count)); w > width {
			width = w
		}
		for i := 1; i <= e.Count; i++ {
			name := fmt.Sprintf("%s-%s-%0*d", host, e.Name, width, i)
			out = append(out, Wanted{
				Name: name, Kind: e.Kind, PAT: pat, Image: image,
				RunnerVersion: e.RunnerVersion, Simulator: e.Simulator, Settings: string(settings),
				Spec: runner.Spec{Scope: scope, Name: name, Labels: strings.Join(labels, ","), Group: group, Ephemeral: e.Ephemeral, Settings: string(settings)},
			})
		}
	}
	return out, nil
}
