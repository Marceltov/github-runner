// Package github talks to the GitHub REST API: self-hosted runners and
// actions/runner releases.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Scope is where runners are registered: an organization or one repository.
type Scope struct {
	Org  string
	Repo string // owner/name
}

func (s Scope) IsOrg() bool { return s.Org != "" }

// RunnersPath is the API path of the scope's runners.
func (s Scope) RunnersPath() string {
	if s.IsOrg() {
		return "/orgs/" + s.Org + "/actions/runners"
	}
	return "/repos/" + s.Repo + "/actions/runners"
}

// URL is what config.sh registers against.
func (s Scope) URL() string {
	if s.IsOrg() {
		return "https://github.com/" + s.Org
	}
	return "https://github.com/" + s.Repo
}

func (s Scope) String() string {
	if s.IsOrg() {
		return "organization " + s.Org
	}
	return "repository " + s.Repo
}

// permission is what a PAT needs for the scope.
func (s Scope) permission() string {
	if s.IsOrg() {
		return "Organization permissions → Self-hosted runners: Read and write"
	}
	return "Repository permissions → Administration: Read and write"
}

// Client calls the API with a PAT. HTTPS uses the OS certificate store (Go's
// crypto/x509 does on Linux and macOS).
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

func New(token string) *Client {
	return &Client{BaseURL: "https://api.github.com", Token: token, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

// RemoteRunner is a runner as GitHub lists it.
type RemoteRunner struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

func (c *Client) do(ctx context.Context, method, url string, s *Scope, in, out any) (*http.Response, error) {
	if strings.HasPrefix(url, "/") {
		url = c.BaseURL + url
	}
	var reqBody io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		reqBody = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reqBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		msg := fmt.Sprintf("GitHub API %s %s: %s %s", method, strings.TrimPrefix(url, c.BaseURL), resp.Status, strings.TrimSpace(string(body)))
		if s != nil && (resp.StatusCode == 401 || resp.StatusCode == 403 || resp.StatusCode == 404) {
			msg += fmt.Sprintf("\nCheck the PAT: for the %s it needs %s.", s, s.permission())
		}
		return resp, fmt.Errorf("%s", msg)
	}
	if out != nil {
		return resp, json.NewDecoder(resp.Body).Decode(out)
	}
	return resp, nil
}

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// ListRunners lists every runner of the scope, following pages.
func (c *Client) ListRunners(ctx context.Context, s Scope) ([]RemoteRunner, error) {
	var all []RemoteRunner
	err := c.pages(ctx, s, s.RunnersPath(), func(p page) { all = append(all, p.Runners...) })
	return all, err
}

// page is one page of runners or of runner groups.
type page struct {
	Runners []RemoteRunner `json:"runners"`
	Groups  []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"runner_groups"`
}

func (c *Client) pages(ctx context.Context, s Scope, path string, each func(page)) error {
	url := path + "?per_page=100"
	for url != "" {
		var p page
		resp, err := c.do(ctx, "GET", url, &s, nil, &p)
		if err != nil {
			return err
		}
		each(p)
		url = ""
		if m := nextLink.FindStringSubmatch(resp.Header.Get("Link")); m != nil {
			url = m[1]
		}
	}
	return nil
}

// RunnerGroupID finds the organization's runner group called name. An unknown
// name is an error: falling back to Default would open the runner to other
// repositories. A repository has only the group 1.
func (c *Client) RunnerGroupID(ctx context.Context, s Scope, name string) (int64, error) {
	if !s.IsOrg() {
		return 1, nil
	}
	var id int64
	err := c.pages(ctx, s, "/orgs/"+s.Org+"/actions/runner-groups", func(p page) {
		for _, g := range p.Groups {
			if g.Name == name {
				id = g.ID
			}
		}
	})
	if err == nil && id == 0 {
		err = fmt.Errorf("the %s has no runner group %q", s, name)
	}
	return id, err
}

// JITConfig registers a runner for one job and returns the configuration it
// starts with (run.sh --jitconfig). Unlike a registration token, it can't
// register anything else. GitHub adds no labels of its own to such a runner.
func (c *Client) JITConfig(ctx context.Context, s Scope, name string, group int64, labels []string, workDir string) (string, error) {
	var out struct {
		Config string `json:"encoded_jit_config"`
	}
	in := map[string]any{"name": name, "runner_group_id": group, "labels": labels, "work_folder": workDir}
	if _, err := c.do(ctx, "POST", s.RunnersPath()+"/generate-jitconfig", &s, in, &out); err != nil {
		return "", err
	}
	if out.Config == "" {
		return "", fmt.Errorf("GitHub returned no just-in-time configuration for %s", name)
	}
	return out.Config, nil
}

// RegistrationToken gets a short-lived token for config.sh.
func (c *Client) RegistrationToken(ctx context.Context, s Scope) (string, error) {
	var out struct {
		Token string `json:"token"`
	}
	if _, err := c.do(ctx, "POST", s.RunnersPath()+"/registration-token", &s, nil, &out); err != nil {
		return "", err
	}
	return out.Token, nil
}

// DeleteRunner removes a runner's registration.
func (c *Client) DeleteRunner(ctx context.Context, s Scope, id int64) error {
	_, err := c.do(ctx, "DELETE", fmt.Sprintf("%s/%d", s.RunnersPath(), id), &s, nil, nil)
	return err
}
