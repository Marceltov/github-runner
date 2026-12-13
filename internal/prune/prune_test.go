package prune

import (
	"context"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/Marceltov/github-runner/internal/system"
)

const d = "docker exec github-dind-a docker -H tcp://localhost:2375"

func recorder(dindPct, hostPct string) *system.Recorder {
	df := func(pct string) system.Response {
		return system.Response{Out: []byte("Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/x 100 50 50 " + pct + "% /\n")}
	}
	return &system.Recorder{Responses: map[string]system.Response{
		"docker ps -a --filter name=github-dind- --format {{.Names}}": {Out: []byte("github-dind-a\n")},
		d + " info --format {{.DockerRootDir}}":                       {Out: []byte("/var/lib/docker\n")},
		"docker exec github-dind-a df -P /var/lib/docker":             df(dindPct),
		"docker info --format {{.DockerRootDir}}":                     {Out: []byte("/host/docker\n")},
		"df -P /host/docker":                                          df(hostPct),
	}}
}

func pruneCalls(r *system.Recorder) []string {
	var out []string
	for _, c := range r.Commands() {
		if contains(c, " prune") {
			out = append(out, c)
		}
	}
	return out
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

func TestPruneBelowThreshold(t *testing.T) {
	r := recorder("40", "40")
	if err := Run(context.Background(), r, io.Discard, false, "24h", 80); err != nil {
		t.Fatal(err)
	}
	want := []string{
		d + " container prune -f --filter until=24h",
		d + " image prune -af --filter until=24h",
		d + " builder prune -af --filter until=24h",
		d + " volume prune -f",
		"docker container prune -f --filter until=24h",
		"docker image prune -af --filter until=24h",
		"docker builder prune -af --filter until=24h",
	}
	if got := pruneCalls(r); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestPruneAboveThreshold(t *testing.T) {
	r := recorder("80", "95")
	Run(context.Background(), r, io.Discard, false, "24h", 80)
	want := []string{d + " system prune -af --volumes", "docker system prune -af"}
	if got := pruneCalls(r); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q", got)
	}
}

func TestPruneDindOnlySkipsHost(t *testing.T) {
	r := recorder("95", "95")
	Run(context.Background(), r, io.Discard, true, "24h", 80)
	if got := pruneCalls(r); !reflect.DeepEqual(got, []string{d + " system prune -af --volumes"}) {
		t.Fatalf("got %q", got)
	}
}
