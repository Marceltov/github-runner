package apply

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Marceltov/github-runner/internal/manifest"
)

func want(name, settings string) manifest.Wanted {
	return manifest.Wanted{Name: name, Settings: settings}
}

func ops(a []Action) string {
	var s []string
	for _, x := range a {
		s = append(s, string(x.Op)+" "+x.Name)
	}
	return strings.Join(s, ", ")
}

func TestPlanCreateRemoveKeep(t *testing.T) {
	got := Plan(map[string]string{"h-a-01": `{"x":1}`, "h-old-01": `{"x":1}`},
		[]manifest.Wanted{want("h-a-01", `{"x":1}`), want("h-b-01", `{"x":1}`)})
	if ops(got) != "remove h-old-01, create h-b-01, keep h-a-01" {
		t.Fatal(ops(got))
	}
	if got[1].Want == nil || got[1].Want.Name != "h-b-01" || got[0].Want != nil {
		t.Fatalf("%+v", got)
	}
}

func TestPlanRecreateShowsChangedFields(t *testing.T) {
	got := Plan(map[string]string{"h-a-01": `{"group":"Default","labels":["xcode"]}`},
		[]manifest.Wanted{want("h-a-01", `{"group":"Default","labels":["ios","xcode"]}`)})
	if ops(got) != "recreate h-a-01" {
		t.Fatal(ops(got))
	}
	if !reflect.DeepEqual(got[0].Changes, []string{`labels: ["xcode"] → ["ios","xcode"]`}) {
		t.Fatalf("%q", got[0].Changes)
	}
}

func TestPlanMissingSettingsRecreates(t *testing.T) {
	got := Plan(map[string]string{"h-a-01": ""}, []manifest.Wanted{want("h-a-01", `{"x":1}`)})
	if ops(got) != "recreate h-a-01" || !reflect.DeepEqual(got[0].Changes, []string{"settings unknown"}) {
		t.Fatalf("%s %q", ops(got), got[0].Changes)
	}
}

func TestPlanOrder(t *testing.T) {
	got := Plan(map[string]string{"h-z-01": "1", "h-y-01": "1", "h-c-01": "1", "h-k-01": "2"},
		[]manifest.Wanted{want("h-k-01", "3"), want("h-b-01", "1"), want("h-a-01", "1"), want("h-c-01", "1")})
	if ops(got) != "remove h-y-01, remove h-z-01, recreate h-k-01, create h-a-01, create h-b-01, keep h-c-01" {
		t.Fatal(ops(got))
	}
}
