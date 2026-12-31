package github

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// Release is one actions/runner build for a platform.
type Release struct {
	Version string
	SHA256  string
	URL     string
}

// RunnerRelease finds actions/runner's release (latest when version is empty)
// and the SHA-256 its notes publish for platform (osx-arm64, osx-x64, …).
func (c *Client) RunnerRelease(ctx context.Context, version, platform string) (Release, error) {
	path := "/repos/actions/runner/releases/latest"
	if version != "" {
		path = "/repos/actions/runner/releases/tags/v" + version
	}
	var r struct {
		TagName string `json:"tag_name"`
		Body    string `json:"body"`
	}
	if _, err := c.do(ctx, "GET", path, nil, nil, &r); err != nil {
		return Release{}, err
	}
	v := strings.TrimPrefix(r.TagName, "v")
	m := regexp.MustCompile(`BEGIN SHA ` + regexp.QuoteMeta(platform) + ` -->\s*([0-9a-f]{64})`).FindStringSubmatch(r.Body)
	if m == nil {
		return Release{}, fmt.Errorf("no SHA-256 for %s in the release notes of actions/runner v%s", platform, v)
	}
	return Release{
		Version: v,
		SHA256:  m[1],
		URL:     fmt.Sprintf("https://github.com/actions/runner/releases/download/v%s/actions-runner-%s-%s.tar.gz", v, platform, v),
	}, nil
}
