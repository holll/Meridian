package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReleaseMetadata(t *testing.T) {
	for _, tc := range []struct {
		name string
		code int
		body string
		want string
	}{
		{"stable", 200, `{"tag_name":"v2.12.0"}`, "v2.12.0"},
		{"failure", 502, `{"tag_name":"v2.12.0"}`, ""},
		{"draft", 200, `{"tag_name":"v2.12.0","draft":true}`, ""},
		{"prerelease", 200, `{"tag_name":"v2.12.0","prerelease":true}`, ""},
		{"bad tag", 200, `{"tag_name":"v1"}`, ""},
		{"extra data", 200, `{"tag_name":"v2.12.0"}{}`, ""},
		{"oversize", 200, `{"tag_name":"v2.12.0"}` + strings.Repeat(" ", 1<<20), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/repos/"+Repository+"/releases/latest" {
					t.Errorf("path = %q", r.URL.Path)
				}
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			client := New()
			client.GitHubAPI = srv.URL
			v, err := client.LatestVersion(t.Context())
			if v != tc.want || (err == nil) != (tc.want != "") {
				t.Fatalf("LatestVersion = %q, %v; want %q", v, err, tc.want)
			}
		})
	}
}

func TestRepoInfoAndCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/"+Repository {
			t.Errorf("path = %q", r.URL.Path)
		}
		fmt.Fprint(w, `{"html_url":"https://github.com/holll/Meridian","description":"test repo","stargazers_count":42,"forks_count":7,"open_issues_count":3,"license":{"spdx_id":"MIT"}}`)
	}))
	t.Cleanup(srv.Close)
	client := New()
	client.GitHubAPI = srv.URL
	info, err := client.RepoInfo(t.Context())
	if err != nil || info.Stars != 42 || info.Forks != 7 || info.OpenIssues != 3 || info.License != "MIT" {
		t.Fatalf("RepoInfo = %+v, %v", info, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := client.RepoInfo(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled RepoInfo error: %v", err)
	}
}

func TestCompareStable(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
		ok   bool
	}{
		{"v2.10.0", "v2.9.0", 1, true},
		{"v2.9.0", "v2.10.0", -1, true},
		{"v2.9.0", "v2.9.0", 0, true},
		{"v2.9.0", "dev", 0, false},
		{"v2.9.0", "v02.9.0", 0, false},
		{"v20.0.0", "v99999999999999999999999999.0.0", -1, true},
	} {
		if n, ok := CompareStable(tc.a, tc.b); n != tc.want || ok != tc.ok {
			t.Errorf("CompareStable(%q,%q) = %d,%t; want %d,%t", tc.a, tc.b, n, ok, tc.want, tc.ok)
		}
	}
}
