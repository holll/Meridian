package internal

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestPanelAndMediaHostsServeSeparateRoutes(t *testing.T) {
	app := newTestApp(t)
	app.RelayToken = "fixture-relay-token"
	app.RoutePrefix = "/s"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("media response " + r.URL.Path))
	}))
	defer upstream.Close()
	if err := app.PM.StartSite(Site{ID: 1, Name: "movie", PathPrefix: "/movie", TargetURL: upstream.URL, UAMode: "infuse"}); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.PM.GracefulShutdown(t.Context()) }()
	policy, err := newPanelOriginPolicy("PANEL.example:443", "https://MEDIA.example:443/")
	if err != nil {
		t.Fatal(err)
	}
	static := fstest.MapFS{
		"index.html":       {Data: []byte("panel document")},
		"static/js/app.js": {Data: []byte("panel script")},
	}
	router := setupRouter(app, app.PM, static, nil, &policy)

	for _, tc := range []struct {
		name, target, auth, body string
		status                   int
	}{
		{"panel document", "https://panel.example/", "", "panel document", http.StatusOK},
		{"panel script", "https://panel.example/static/js/app.js", "", "panel script", http.StatusOK},
		{"panel check", "https://panel.example/api/auth/check", "", `"media_origin":"https://media.example"`, http.StatusOK},
		{"panel still requires login", "https://panel.example/api/sites", "", "", http.StatusUnauthorized},
		{"panel never proxies media", "https://panel.example/s/movie/video", "", "", http.StatusNotFound},
		{"media does not serve panel document", "https://media.example/", "", "", http.StatusNotFound},
		{"media does not serve panel script", "https://media.example/static/js/app.js", "", "", http.StatusNotFound},
		{"media does not serve panel auth", "https://media.example/api/auth/check", "", "", http.StatusNotFound},
		{"media does not serve panel API", "https://media.example/api/sites", "", "", http.StatusNotFound},
		{"public media link preserved", "https://media.example/s/movie/video", "", "media response /video", http.StatusOK},
		{"existing Relay endpoint on media", "https://media.example/api/relay/sites", app.RelayToken, "", http.StatusOK},
		{"Relay endpoint on panel", "https://panel.example/api/relay/sites", app.RelayToken, "", http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.target, nil)
			if tc.auth != "" {
				authRequest(req, tc.auth)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.body) {
				t.Fatalf("status=%d body=%q, want status=%d body contains %q", w.Code, w.Body.String(), tc.status, tc.body)
			}
			if tc.status != http.StatusOK && strings.Contains(w.Body.String(), "panel document") {
				t.Fatalf("unexpected management response: %q", w.Body.String())
			}
		})
	}
}

func TestPanelOriginUsesDirectTLSOrTrustedProxy(t *testing.T) {
	app := newTestApp(t)
	networks, err := ParseTrustedProxyCIDRs("192.0.2.10/32")
	if err != nil {
		t.Fatal(err)
	}
	app.TrustedProxies = networks
	policy, err := newPanelOriginPolicy("panel.example", "")
	if err != nil {
		t.Fatal(err)
	}
	router := setupRouter(app, nil, nil, nil, &policy)
	for _, tc := range []struct {
		name, target, peer, origin, forwardedProto, forwardedHost string
		status                                                    int
	}{
		{"direct TLS", "https://panel.example", "192.0.2.11:1234", "https://panel.example", "http", "", http.StatusOK},
		{"trusted TLS termination", "http://panel.example", "192.0.2.10:1234", "https://panel.example", "https", "", http.StatusOK},
		{"untrusted peer", "http://panel.example", "192.0.2.11:1234", "https://panel.example", "https", "", http.StatusForbidden},
		{"ambiguous protocol", "http://panel.example", "192.0.2.10:1234", "https://panel.example", "https,http", "", http.StatusForbidden},
		{"forwarded host does not classify the route", "http://media.example", "192.0.2.10:1234", "https://panel.example", "https", "panel.example", http.StatusNotFound},
		{"another origin", "https://panel.example", "192.0.2.11:1234", "https://media.example", "", "", http.StatusForbidden},
		{"wrong port", "https://panel.example:8443", "192.0.2.11:1234", "https://panel.example:8443", "", "", http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.target+"/api/auth/check", nil)
			req.RemoteAddr = tc.peer
			req.Header.Set("Origin", tc.origin)
			if tc.forwardedProto != "" {
				req.Header.Set("X-Forwarded-Proto", tc.forwardedProto)
			}
			if tc.forwardedHost != "" {
				req.Header.Set("X-Forwarded-Host", tc.forwardedHost)
			}
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status=%d, want %d", w.Code, tc.status)
			}
			if got := w.Header().Get("Access-Control-Allow-Origin"); tc.status == http.StatusOK && got != tc.origin || tc.status != http.StatusOK && got != "" {
				t.Fatalf("Access-Control-Allow-Origin=%q for status %d", got, tc.status)
			}
		})
	}
}

func TestPanelDefaultsToLoopbackAndRejectsInvalidConfiguration(t *testing.T) {
	app := newTestApp(t)
	t.Setenv("PANEL_HOST", "")
	t.Setenv("MEDIA_ORIGIN", "")
	router := SetupRouter(app, nil, nil, nil)
	for _, tc := range []struct {
		host, peer string
		status     int
	}{
		{"localhost:9090", "127.0.0.1:12345", http.StatusOK},
		{"127.0.0.1:9090", "127.0.0.1:12345", http.StatusOK},
		{"[::1]:9090", "[::1]:12345", http.StatusOK},
		{"localhost:9090", "192.0.2.10:12345", http.StatusNotFound},
		{"media.example", "127.0.0.1:12345", http.StatusNotFound},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/api/auth/check", nil)
		req.RemoteAddr = tc.peer
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("host=%q peer=%q status=%d, want %d", tc.host, tc.peer, w.Code, tc.status)
		}
	}
	for _, tc := range []struct{ panel, media string }{
		{"https://panel.example", ""},
		{"panel.example:99999", ""},
		{"panel.example.", ""},
		{"panel.example", "https://panel.example:8443"},
		{"panel.example", "https://media.example/emby"},
		{"panel.example", "https://media.example/?mode=direct"},
		{"panel.example", "https://account@media.example"},
		{"", "http://localhost:9090"},
	} {
		t.Setenv("PANEL_HOST", tc.panel)
		t.Setenv("MEDIA_ORIGIN", tc.media)
		if err := ValidatePanelEnvironment(); err == nil {
			t.Fatalf("expected invalid origins: panel=%q media=%q", tc.panel, tc.media)
		}
	}
	router = SetupRouter(app, nil, nil, nil)
	req := httptest.NewRequest(http.MethodGet, "http://localhost:9090/api/auth/check", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("invalid settings must fail closed: status=%d", w.Code)
	}
}
