package internal

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"meridian/internal/selfupdate"
)

func TestHandleUpdateCheck(t *testing.T) {
	app := newTestApp(t)
	app.Releases = selfupdate.New()
	token := createTestAdmin(t, app)
	for _, tc := range []struct {
		name, current, latest string
		metadataCode, apiCode int
		update, comparable    bool
	}{
		{"newer", "v2.10.0", "v2.11.0", 200, 200, true, true},
		{"old release", "v2.10.0", "v2.9.9", 200, 200, false, true},
		{"same", "v2.10.0", "v2.10.0", 200, 200, false, true},
		{"development build", "dev", "v2.11.0", 200, 200, false, false},
		{"GitHub failure", "v2.10.0", "", 503, 502, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app.Version = tc.current
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.metadataCode)
				fmt.Fprintf(w, `{"tag_name":%q}`, tc.latest)
			}))
			t.Cleanup(github.Close)
			app.Releases.GitHubAPI = github.URL
			router := setupTestRouter(app)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, authRequest(httptest.NewRequest(http.MethodGet, "/api/admin/update/check", nil), token))
			if w.Code != tc.apiCode {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
			body := decodeBody(t, w)
			if mustBoolValue(t, body, "available") || mustBoolValue(t, body, "update_available") != tc.update || mustStringValue(t, body, "status") != "manual_required" {
				t.Fatalf("response = %v", body)
			}
			if tc.apiCode == http.StatusOK && mustBoolValue(t, body, "comparable") != tc.comparable {
				t.Fatalf("unexpected version comparability: %v", body)
			}
			if tc.apiCode != http.StatusOK && mustStringValue(t, body, "error") == "" {
				t.Fatal("missing upstream error message")
			}
		})
	}
}

func TestHandleUpdateStart(t *testing.T) {
	app := newTestApp(t)
	router := setupTestRouter(app)
	token := createTestAdmin(t, app)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, authRequest(httptest.NewRequest(http.MethodPost, "/api/admin/update", nil), token))
	if w.Code != http.StatusConflict || mustStringValue(t, decodeBody(t, w), "status") != "manual_required" {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/update/check", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", w.Code)
	}
}

func TestHandleAdminSettings(t *testing.T) {
	app := newTestApp(t)
	app.Version = "v2.6.0"
	app.RelayToken = "relay-secret"
	app.RoutePrefix = "/s"
	router := setupTestRouter(app)
	token := createTestAdmin(t, app)

	// Unauthenticated.
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/settings", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", w.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/admin/settings", nil)
	w = httptest.NewRecorder()
	router.ServeHTTP(w, authRequest(req, token))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	body := decodeBody(t, w)
	if got := mustStringValue(t, body, "version"); got != "v2.6.0" {
		t.Fatalf("version = %q, want v2.6.0", got)
	}
	if got := mustStringValue(t, body, "panel_url"); got != "http://example.com" {
		t.Fatalf("panel_url = %q, want http://example.com", got)
	}
	if got := mustStringValue(t, body, "route_prefix"); got != "/s" {
		t.Fatalf("route_prefix = %q, want /s", got)
	}
	if got := mustBoolValue(t, body, "relay_api_enabled"); !got {
		t.Fatal("relay_api_enabled = false, want true")
	}
	if got := mustBoolValue(t, body, "geolite_enabled"); got {
		t.Fatal("geolite_enabled = true, want false (nil GeoLite)")
	}
}

func TestHandleRepoInfo(t *testing.T) {
	app := newTestApp(t)
	router := setupTestRouter(app)
	token := createTestAdmin(t, app)

	// Without an updater the endpoint degrades with an error field.
	w := httptest.NewRecorder()
	router.ServeHTTP(w, authRequest(httptest.NewRequest(http.MethodGet, "/api/admin/repo-info", nil), token))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	if _, ok := decodeBody(t, w)["error"]; !ok {
		t.Fatal("expected an error field without an updater")
	}

	// Unauthenticated.
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/admin/repo-info", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", w.Code)
	}
}
