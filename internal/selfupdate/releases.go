// Package selfupdate queries release metadata. Only the administrator-run
// installer may replace executables; the HTTP processes have no update path.
package selfupdate

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

type Client struct {
	HTTPClient *http.Client
	GitHubAPI  string // override for tests
}

const Repository = "holll/Meridian"

func New() *Client {
	return &Client{HTTPClient: &http.Client{Timeout: 8 * time.Second}}
}

func (u *Client) get(ctx context.Context, suffix string, result any) error {
	base := "https://api.github.com"
	if u.GitHubAPI != "" {
		base = strings.TrimRight(u.GitHubAPI, "/")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/repos/"+Repository+suffix, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "meridian-release-info")
	resp, err := u.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub metadata: HTTP %d", resp.StatusCode)
	}
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if len(data) > limit {
		return fmt.Errorf("GitHub metadata exceeds %d bytes", limit)
	}
	return json.Unmarshal(data, result)
}

var stableTag = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

// CompareStable compares published vMAJOR.MINOR.PATCH tags without comparing
// version numbers lexically or overflowing a numeric conversion.
func CompareStable(a, b string) (int, bool) {
	x, y := stableTag.FindStringSubmatch(a), stableTag.FindStringSubmatch(b)
	if x == nil || y == nil {
		return 0, false
	}
	for i := 1; i <= 3; i++ {
		if len(x[i]) < len(y[i]) {
			return -1, true
		}
		if len(x[i]) > len(y[i]) {
			return 1, true
		}
		if n := strings.Compare(x[i], y[i]); n != 0 {
			return n, true
		}
	}
	return 0, true
}

func (u *Client) LatestVersion(ctx context.Context) (string, error) {
	var release struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := u.get(ctx, "/releases/latest", &release); err != nil {
		return "", err
	}
	if release.Draft || release.Prerelease || !stableTag.MatchString(release.Tag) {
		return "", fmt.Errorf("invalid stable release metadata")
	}
	return release.Tag, nil
}

func (u *Client) RepoInfo(ctx context.Context) (*RepoInfo, error) {
	var payload struct {
		HTMLURL     string `json:"html_url"`
		Description string `json:"description"`
		Stars       int    `json:"stargazers_count"`
		Forks       int    `json:"forks_count"`
		OpenIssues  int    `json:"open_issues_count"`
		License     struct {
			SPDXID string `json:"spdx_id"`
		} `json:"license"`
	}
	if err := u.get(ctx, "", &payload); err != nil {
		return nil, err
	}
	return &RepoInfo{
		HTMLURL: payload.HTMLURL, Description: payload.Description, Stars: payload.Stars,
		Forks: payload.Forks, License: payload.License.SPDXID, OpenIssues: payload.OpenIssues,
	}, nil
}
