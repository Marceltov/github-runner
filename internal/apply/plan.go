// Package apply converges the runners on this machine to the runners file.
package apply

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/Marceltov/github-runner/internal/manifest"
)

// Op is what apply does with one runner.
type Op string

const (
	OpRemove   Op = "remove"
	OpRecreate Op = "recreate"
	OpCreate   Op = "create"
	OpKeep     Op = "keep"
)

var opOrder = map[Op]int{OpRemove: 0, OpRecreate: 1, OpCreate: 2, OpKeep: 3}

// Action is one runner's step. Want is nil for remove; Changes lists what differs
// for recreate.
type Action struct {
	Op      Op
	Name    string
	Want    *manifest.Wanted
	Changes []string
}

// Plan compares the local runners (name → stored SETTINGS, "" when the runner has
// none) with the wanted ones: remove, recreate, create, keep, each by name.
func Plan(local map[string]string, wanted []manifest.Wanted) []Action {
	var out []Action
	isWanted := map[string]bool{}
	for i := range wanted {
		w := &wanted[i]
		isWanted[w.Name] = true
		have, ok := local[w.Name]
		switch {
		case !ok:
			out = append(out, Action{Op: OpCreate, Name: w.Name, Want: w})
		case have == "":
			out = append(out, Action{Op: OpRecreate, Name: w.Name, Want: w, Changes: []string{"settings unknown"}})
		case have != w.Settings:
			out = append(out, Action{Op: OpRecreate, Name: w.Name, Want: w, Changes: changes(have, w.Settings)})
		default:
			out = append(out, Action{Op: OpKeep, Name: w.Name, Want: w})
		}
	}
	for name := range local {
		if !isWanted[name] {
			out = append(out, Action{Op: OpRemove, Name: name})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Op != out[j].Op {
			return opOrder[out[i].Op] < opOrder[out[j].Op]
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// changes lists the fields that differ between two SETTINGS values, as
// `field: old → new`.
func changes(have, want string) []string {
	var a, b map[string]json.RawMessage
	if json.Unmarshal([]byte(have), &a) != nil || json.Unmarshal([]byte(want), &b) != nil {
		return []string{"settings changed"}
	}
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	var sorted []string
	for k := range keys {
		sorted = append(sorted, k)
	}
	sort.Strings(sorted)
	var out []string
	for _, k := range sorted {
		if string(a[k]) != string(b[k]) {
			out = append(out, fmt.Sprintf("%s: %s → %s", k, show(a[k]), show(b[k])))
		}
	}
	if len(out) == 0 {
		return []string{"settings changed"}
	}
	return out
}

func show(v json.RawMessage) string {
	if v == nil {
		return "(none)"
	}
	return string(v)
}
