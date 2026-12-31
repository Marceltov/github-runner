package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func client(t *testing.T, h http.HandlerFunc) *Client {
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New("tok")
	c.BaseURL = srv.URL
	return c
}

var org = Scope{Org: "o"}

func TestListRunnersFollowsPages(t *testing.T) {
	var base string
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("auth header %q", r.Header.Get("Authorization"))
		}
		page := r.URL.Query().Get("page")
		start, n := 0, 100
		if page == "2" {
			start, n = 100, 50
		} else {
			w.Header().Set("Link", fmt.Sprintf(`<%s/orgs/o/actions/runners?per_page=100&page=2>; rel="next"`, base))
		}
		var rs []map[string]any
		for i := start; i < start+n; i++ {
			rs = append(rs, map[string]any{"id": i, "name": fmt.Sprintf("r%d", i), "status": "online"})
		}
		json.NewEncoder(w).Encode(map[string]any{"total_count": 150, "runners": rs})
	})
	base = c.BaseURL
	got, err := c.ListRunners(context.Background(), org)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 150 || got[149].Name != "r149" {
		t.Fatalf("got %d runners", len(got))
	}
}

func TestPermissionErrorNamesPermission(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) })
	_, err := c.ListRunners(context.Background(), org)
	if err == nil || !strings.Contains(err.Error(), "Self-hosted runners: Read and write") {
		t.Fatalf("org: %v", err)
	}
	_, err = c.ListRunners(context.Background(), Scope{Repo: "a/b"})
	if err == nil || !strings.Contains(err.Error(), "Administration: Read and write") {
		t.Fatalf("repo: %v", err)
	}
}

func TestRegistrationToken(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/repos/a/b/actions/runners/registration-token" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(201)
		w.Write([]byte(`{"token":"reg"}`))
	})
	got, err := c.RegistrationToken(context.Background(), Scope{Repo: "a/b"})
	if err != nil || got != "reg" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestRunnerGroupIDReadsEveryPage(t *testing.T) {
	var base string
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			w.Write([]byte(`{"runner_groups":[{"id":5,"name":"deploy"}]}`))
			return
		}
		w.Header().Set("Link", fmt.Sprintf(`<%s/orgs/o/actions/runner-groups?per_page=100&page=2>; rel="next"`, base))
		w.Write([]byte(`{"runner_groups":[{"id":1,"name":"Default"}]}`))
	})
	base = c.BaseURL
	if id, err := c.RunnerGroupID(context.Background(), org, "deploy"); err != nil || id != 5 {
		t.Fatalf("%d %v", id, err)
	}
	if id, err := c.RunnerGroupID(context.Background(), org, "nope"); err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Fatalf("%d %v", id, err)
	}
}

func TestDeleteRunner(t *testing.T) {
	called := false
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		called = r.Method == "DELETE" && r.URL.Path == "/orgs/o/actions/runners/7"
		w.WriteHeader(204)
	})
	if err := c.DeleteRunner(context.Background(), org, 7); err != nil || !called {
		t.Fatalf("%v called=%v", err, called)
	}
}

const sha = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestRunnerReleaseParsesSHA(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/actions/runner/releases/latest" {
			t.Errorf("path %s", r.URL.Path)
		}
		body := "x <!-- BEGIN SHA osx-x64 -->ffff<!-- END SHA osx-x64 -->\n<!-- BEGIN SHA osx-arm64 -->" + sha + "<!-- END SHA osx-arm64 -->"
		json.NewEncoder(w).Encode(map[string]string{"tag_name": "v2.330.0", "body": body})
	})
	got, err := c.RunnerRelease(context.Background(), "", "osx-arm64")
	if err != nil {
		t.Fatal(err)
	}
	want := Release{Version: "2.330.0", SHA256: sha, URL: "https://github.com/actions/runner/releases/download/v2.330.0/actions-runner-osx-arm64-2.330.0.tar.gz"}
	if got != want {
		t.Fatalf("got %+v", got)
	}
}

func TestRunnerReleaseMissingSHA(t *testing.T) {
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/actions/runner/releases/tags/v2.1.0" {
			t.Errorf("path %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(map[string]string{"tag_name": "v2.1.0", "body": "nothing"})
	})
	_, err := c.RunnerRelease(context.Background(), "2.1.0", "osx-arm64")
	if err == nil || !strings.Contains(err.Error(), "osx-arm64") || !strings.Contains(err.Error(), "2.1.0") {
		t.Fatalf("%v", err)
	}
}
