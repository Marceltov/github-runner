package naming

import (
	"testing"
)

func TestHostSlug(t *testing.T) {
	cases := map[string]string{
		"CQLM-197.fritz.box": "cqlm-197",
		"github-runner":      "github-runner",
		"My_Host..x":         "my-host",
		"--a__b--":           "a-b",
	}
	for in, want := range cases {
		if got := HostSlug(in); got != want {
			t.Errorf("HostSlug(%q) = %q, want %q", in, got, want)
		}
	}
}
