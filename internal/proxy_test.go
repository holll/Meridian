package internal

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeTargetURLRejectsUnsafeForms(t *testing.T) {
	for _, target := range []string{
		"file://server/path",
		"http://user:password@example.com",
		"https://example.com/path#fragment",
		"http://example.com:70000",
	} {
		if _, err := normalizeTargetURL(target); err == nil {
			t.Errorf("normalizeTargetURL(%q) unexpectedly succeeded", target)
		}
	}

	target, err := normalizeTargetURL("example.com:8096")
	if err != nil {
		t.Fatalf("normalizeTargetURL valid target: %v", err)
	}
	if target.String() != "http://example.com:8096" {
		t.Fatalf("normalized target = %q, want http://example.com:8096", target)
	}
}

func TestNormalizeTargetURLInfersHTTPSForPort443(t *testing.T) {
	for _, input := range []string{"example.com:443", "example.com：443"} {
		target, err := normalizeTargetURL(input)
		if err != nil {
			t.Fatalf("normalizeTargetURL(%q): %v", input, err)
		}
		if target.String() != "https://example.com:443" {
			t.Fatalf("normalizeTargetURL(%q) = %q, want https://example.com:443", input, target)
		}
	}

	explicitHTTP, err := normalizeTargetURL("http://example.com:443")
	if err != nil {
		t.Fatalf("normalize explicit HTTP target: %v", err)
	}
	if explicitHTTP.Scheme != "http" {
		t.Fatalf("explicit HTTP scheme = %q, want http", explicitHTTP.Scheme)
	}
}

func TestBoundedPlaybackRedirectRules(t *testing.T) {
	if redirectOrigin(mustURL(t, "https://MEDIA.EXAMPLE.COM:443")) != redirectOrigin(mustURL(t, "https://media.example.com")) {
		t.Fatal("equivalent HTTPS origins did not match")
	}
	for _, tc := range []struct {
		name, method, path, location string
		wantStatus, wantCalls        int
	}{
		{"explicit default port", http.MethodGet, "/Videos/1/stream", "https://media.example.com:443/stream", http.StatusOK, 2},
		{"protocol-relative", http.MethodHead, "/emby/Audio/1/stream", "//media.example.com/stream", http.StatusOK, 2},
		{"artwork", http.MethodGet, "/emby/Items/1/Images/Primary", "/images/cover.jpg", http.StatusOK, 2},
		{"artwork is same origin only", http.MethodGet, "/Items/1/Images/Primary", "https://media.example.com/cover", http.StatusFound, 1},
		{"HTTPS is not downgraded", http.MethodGet, "/Videos/1/stream", "http://media.example.com/stream", http.StatusFound, 1},
		{"other configured ports do not match", http.MethodGet, "/Videos/1/stream", "https://media.example.com:8443/stream", http.StatusFound, 1},
		{"regular API response", http.MethodGet, "/Items/1/PlaybackInfo", "https://media.example.com/info", http.StatusFound, 1},
		{"POST redirect is returned", http.MethodPost, "/Videos/1/stream", "https://media.example.com/info", http.StatusFound, 1},
		{"unsupported origin", http.MethodGet, "/Videos/1/stream", "https://another.example.com/stream", http.StatusFound, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			transport := redirectTransport{
				transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					status := http.StatusOK
					header := make(http.Header)
					if calls == 1 {
						status = http.StatusFound
						header.Set("Location", tc.location)
					} else {
						if req.Method != tc.method || req.Header.Get("Range") != "bytes=10-" || req.Host != req.URL.Host {
							t.Errorf("redirect request changed semantics: %s %s %v", req.Method, req.Host, req.Header)
						}
						if req.URL.Hostname() == "media.example.com" && (req.Header.Get("X-Emby-Token") != "" || req.Header.Get("Cookie") != "") {
							t.Error("credentials were forwarded to a different origin")
						}
					}
					return &http.Response{StatusCode: status, Header: header, Body: http.NoBody}, nil
				}),
				origins: map[string]bool{"https://api.example.com:443": true, "https://media.example.com:443": true, "http://media.example.com:80": true},
			}
			r := httptest.NewRequest(tc.method, "https://api.example.com"+tc.path, nil)
			r.Header.Set("Range", "bytes=10-")
			r.Header.Set("X-Emby-Token", "example-token")
			r.Header.Set("Cookie", "example=1")
			r = r.WithContext(context.WithValue(r.Context(), redirectClassKey{}, classifyRedirect(r)))
			resp, err := transport.RoundTrip(r)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if calls != tc.wantCalls || resp.StatusCode != tc.wantStatus {
				t.Fatalf("calls=%d response=%d, want %d / %d", calls, resp.StatusCode, tc.wantCalls, tc.wantStatus)
			}
			if tc.wantStatus == 302 && resp.Header.Get("Location") != tc.location {
				t.Fatal("original Location was not preserved")
			}
		})
	}
}

func mustURL(t *testing.T, value string) *url.URL {
	t.Helper()
	u, err := url.Parse(value)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestPlaybackRedirectLimit(t *testing.T) {
	var calls int
	transport := redirectTransport{
		transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{StatusCode: http.StatusFound, Body: http.NoBody, Header: http.Header{"Location": []string{"/Videos/1/stream"}}}, nil
		}),
		origins: map[string]bool{"https://api.example.com:443": true},
	}
	r := httptest.NewRequest(http.MethodGet, "https://api.example.com/Videos/1/stream", nil)
	r = r.WithContext(context.WithValue(r.Context(), redirectClassKey{}, classifyRedirect(r)))
	resp, err := transport.RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if calls != maxPlaybackRedirects+1 || resp.StatusCode != http.StatusFound {
		t.Fatalf("calls/status = %d/%d, want %d/302", calls, resp.StatusCode, maxPlaybackRedirects+1)
	}
}

func TestReverseProxyRebuildsForwardingHeadersAfterHopHeaderRemoval(t *testing.T) {
	target, err := normalizeTargetURL("https://upstream.example.com/emby")
	if err != nil {
		t.Fatalf("normalize target: %v", err)
	}
	profile := getUAProfile("infuse")
	var captured *http.Request
	proxy := &httputil.ReverseProxy{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			captured = req.Clone(req.Context())
			captured.Header = req.Header.Clone()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader("ok")),
				Request:    req,
			}, nil
		}),
		Rewrite: func(proxyReq *httputil.ProxyRequest) {
			applyUpstreamURL(proxyReq.Out.URL, target)
			proxyReq.Out.Host = target.Host
			prepareUpstreamHeaders(proxyReq.Out.Header, proxyReq.In, profile)
		},
	}

	req := httptest.NewRequest(http.MethodGet, "http://meridian.example:50001/Videos/1/stream", nil)
	req.RemoteAddr = "198.51.100.24:43210"
	req.Header.Set("Connection", "User-Agent, X-Forwarded-For")
	req.Header.Set("User-Agent", "attacker-controlled")
	req.Header.Set("Forwarded", "for=203.0.113.8;proto=https")
	req.Header.Set("X-Forwarded-For", "203.0.113.8")
	req.Header.Set("X-Forwarded-Host", "attacker.example")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Custom", "must-not-pass")
	req.Header.Set("X-Real-IP", "203.0.113.9")
	rr := httptest.NewRecorder()
	proxy.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("proxy status = %d, want 200; body=%s", rr.Code, rr.Body.String())
	}
	if captured == nil {
		t.Fatal("transport did not receive an outbound request")
	}
	if captured.URL.String() != "https://upstream.example.com/emby/Videos/1/stream" {
		t.Fatalf("outbound URL = %q", captured.URL.String())
	}
	if captured.Host != target.Host {
		t.Fatalf("outbound Host = %q, want %q", captured.Host, target.Host)
	}
	if got := captured.Header.Get("User-Agent"); got != profile.UserAgent {
		t.Fatalf("outbound User-Agent = %q, want profile value %q", got, profile.UserAgent)
	}
	for name, want := range map[string]string{
		"X-Forwarded-For":   "198.51.100.24",
		"X-Real-IP":         "198.51.100.24",
		"X-Forwarded-Host":  "meridian.example:50001",
		"X-Forwarded-Proto": "http",
	} {
		if got := captured.Header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{"Forwarded", "X-Forwarded-Custom"} {
		if got := captured.Header.Get(name); got != "" {
			t.Errorf("untrusted %s leaked upstream: %q", name, got)
		}
	}
}

func TestPrepareWebSocketUpstreamHeadersRebuildsForwardingHeaders(t *testing.T) {
	target, err := normalizeTargetURL("https://upstream.example.com/emby")
	if err != nil {
		t.Fatalf("normalize target: %v", err)
	}
	profile := getUAProfile("infuse")
	req := httptest.NewRequest(http.MethodGet, "http://meridian.example:50001/socket", nil)
	req.RemoteAddr = "198.51.100.25:54321"
	req.Header.Set("Connection", "Upgrade, User-Agent")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("User-Agent", "attacker-controlled")
	req.Header.Set("Forwarded", "for=203.0.113.10")
	req.Header.Set("X-Forwarded-For", "203.0.113.10")
	req.Header.Set("X-Forwarded-Custom", "must-not-pass")
	req.Header.Set("X-Real-IP", "203.0.113.11")
	req.Header.Set("Proxy-Connection", "keep-alive")

	header := prepareWebSocketUpstreamHeaders(req, target, profile)
	if got := req.Header.Get("Forwarded"); got == "" {
		t.Fatal("preparing WebSocket headers mutated the inbound request")
	}
	for name, want := range map[string]string{
		"Connection":        "Upgrade",
		"Upgrade":           "websocket",
		"Host":              target.Host,
		"User-Agent":        profile.UserAgent,
		"X-Forwarded-For":   "198.51.100.25",
		"X-Real-IP":         "198.51.100.25",
		"X-Forwarded-Host":  "meridian.example:50001",
		"X-Forwarded-Proto": "http",
	} {
		if got := header.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	for _, name := range []string{"Forwarded", "X-Forwarded-Custom", "Proxy-Connection"} {
		if got := header.Get(name); got != "" {
			t.Errorf("untrusted WebSocket header %s leaked upstream: %q", name, got)
		}
	}
}

func TestRateLimitedWriterUsesPerRequestProgress(t *testing.T) {
	var siteTraffic atomic.Int64
	var perRequest atomic.Int64
	siteTraffic.Store(10 << 20)
	recorder := httptest.NewRecorder()
	writer := &rateLimitedWriter{
		ResponseWriter: recorder,
		ctx:            t.Context(),
		bytesPerSec:    1024,
		written:        func(n int64) { siteTraffic.Add(n) },
		local:          &perRequest,
		start:          time.Now().Add(-time.Second),
	}
	payload := bytes.Repeat([]byte("x"), 512)
	n, err := writer.Write(payload)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if n != len(payload) || recorder.Body.Len() != len(payload) {
		t.Fatalf("wrote=%d body=%d, want %d", n, recorder.Body.Len(), len(payload))
	}
	if writer.requestWritten != int64(len(payload)) {
		t.Fatalf("requestWritten = %d, want %d", writer.requestWritten, len(payload))
	}
	if got := perRequest.Load(); got != int64(len(payload)) {
		t.Fatalf("per-request traffic = %d, want %d", got, len(payload))
	}
	if got := siteTraffic.Load(); got != (10<<20)+int64(len(payload)) {
		t.Fatalf("site traffic = %d, want %d", got, (10<<20)+len(payload))
	}
}

func TestRateLimitedWriterStopsWhenRequestIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	recorder := httptest.NewRecorder()
	writer := &rateLimitedWriter{
		ResponseWriter: recorder,
		ctx:            ctx,
		bytesPerSec:    1,
		written:        func(int64) { t.Error("cancelled response recorded traffic") },
		start:          time.Now(),
	}
	if n, err := writer.Write([]byte("cancelled")); n != 0 || err != context.Canceled {
		t.Fatalf("Write = %d, %v; want no bytes and context cancellation", n, err)
	}
}

func TestRequestClientKeyUsesOnlyConfiguredTrustedProxy(t *testing.T) {
	trusted, err := ParseTrustedProxyCIDRs("172.17.0.0/16")
	if err != nil {
		t.Fatalf("parse trusted proxies: %v", err)
	}

	trustedRequest := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	trustedRequest.RemoteAddr = "172.17.0.1:45678"
	trustedRequest.Header.Set("X-Real-IP", "203.0.113.25")
	if got := requestClientKey(trustedRequest, trusted); got != "203.0.113.25" {
		t.Fatalf("trusted proxy client key = %q", got)
	}

	untrustedRequest := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	untrustedRequest.RemoteAddr = "198.51.100.7:45678"
	untrustedRequest.Header.Set("X-Real-IP", "203.0.113.25")
	if got := requestClientKey(untrustedRequest, trusted); got != "198.51.100.7" {
		t.Fatalf("untrusted proxy client key = %q", got)
	}

	if _, err := ParseTrustedProxyCIDRs("not-a-network"); err == nil {
		t.Fatal("invalid trusted proxy CIDR unexpectedly accepted")
	}
}

func TestFlushTrafficUpdatesBaselineAndStopPersistsPendingUsage(t *testing.T) {
	app := newTestApp(t)
	site, err := app.DB.CreateSite("traffic", "/s/traffic", "http://127.0.0.1:8096", "", "direct", "[]", "infuse", 1024, 0)
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}

	if err := app.PM.StartSite(*site); err != nil {
		t.Fatal(err)
	}
	inst := app.PM.proxies[site.ID]
	const workers = 8
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			inst.addIn(15)
			inst.addOut(10)
			app.PM.FlushTraffic()
		})
	}
	wg.Wait()
	if got := inst.total.Load(); got != 200 {
		t.Fatalf("total after concurrent flushes = %d, want 200", got)
	}
	inst.addIn(10)
	inst.addOut(5)
	app.PM.StopSite(site.ID)

	reloaded, err := app.DB.GetSite(site.ID)
	if err != nil {
		t.Fatalf("GetSite: %v", err)
	}
	if reloaded.TrafficUsed != 215 {
		t.Fatalf("traffic_used = %d, want 215", reloaded.TrafficUsed)
	}
}

func TestFlushTrafficRestoresUncommittedDeltas(t *testing.T) {
	app := newTestApp(t)
	site, err := app.DB.CreateSite("retry", "/retry", "http://127.0.0.1:8096", "", "direct", "[]", "infuse", 1024, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.PM.StartSite(*site); err != nil {
		t.Fatal(err)
	}
	inst := app.PM.proxies[site.ID]
	inst.addIn(12)
	inst.addOut(34)
	// Hold the sole SQLite connection while the first flush times out.
	blocked, err := app.DB.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocked.Rollback()
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if err := app.PM.FlushTrafficContext(ctx); err == nil {
		t.Fatal("expected a timed-out flush")
	}
	if err := blocked.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := app.PM.FlushTrafficContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	stored, err := app.DB.GetSite(site.ID)
	if err != nil || stored.TrafficUsed != 46 || inst.total.Load() != 46 {
		t.Fatalf("persisted=%+v err=%v total=%d, want usage=46", stored, err, inst.total.Load())
	}
}

func TestStartSiteRejectsCorruptStreamHosts(t *testing.T) {
	app := newTestApp(t)
	base := Site{
		ID:           999,
		Name:         "corrupt-stream-hosts",
		PathPrefix:   "/s/corrupt",
		TargetURL:    "http://127.0.0.1:8096",
		PlaybackMode: "direct",
		UAMode:       "infuse",
		Enabled:      true,
	}

	invalidJSON := base
	invalidJSON.StreamHosts = "{"
	if err := app.PM.StartSite(invalidJSON); err == nil || !strings.Contains(err.Error(), "invalid stream_hosts") {
		t.Fatalf("invalid JSON error = %v", err)
	}

	invalidURL := base
	invalidURL.StreamHosts = `["file://media.example.com/path"]`
	if err := app.PM.StartSite(invalidURL); err == nil || !strings.Contains(err.Error(), "invalid stream host") {
		t.Fatalf("invalid stream host error = %v", err)
	}
	invalidUA := base
	invalidUA.UAMode = customUAMode
	invalidUA.CustomUserAgent = "Custom UA"
	invalidUA.CustomClient = ""
	invalidUA.CustomVersion = "1.0"
	if err := app.PM.StartSite(invalidUA); err == nil || !strings.Contains(err.Error(), "invalid UA profile") {
		t.Fatalf("invalid custom UA profile error = %v", err)
	}
	if app.PM.IsRunning(base.ID) {
		t.Fatal("corrupt site unexpectedly started")
	}
}

func TestProxyRoutesPlaybackRequestsToPlaybackTarget(t *testing.T) {
	app := newTestApp(t)

	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.Write([]byte("api:" + r.URL.Path))
	}))
	defer apiServer.Close()

	playbackServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("playback:" + r.URL.Path))
	}))
	defer playbackServer.Close()

	site, err := app.DB.CreateSite("split", "/s/split", apiServer.URL, playbackServer.URL, "direct", "[]", "infuse", 0, 0)
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}
	if err := app.PM.StartSite(*site); err != nil {
		t.Fatalf("StartSite: %v", err)
	}
	t.Cleanup(func() { app.PM.StopSite(site.ID) })

	ts := newTestHTTPServer(t, app)

	mainResp, err := http.Get(ts.URL + site.PathPrefix + "/System/Info")
	if err != nil {
		t.Fatalf("GET main route: %v", err)
	}
	defer mainResp.Body.Close()
	if got := mainResp.Header.Get("X-Frame-Options"); got != "SAMEORIGIN" {
		t.Fatalf("upstream X-Frame-Options = %q, want SAMEORIGIN", got)
	}
	if got := mainResp.Header.Get("Content-Security-Policy"); got != "default-src 'none'" {
		t.Fatalf("upstream Content-Security-Policy = %q, want preserved value", got)
	}

	playbackResp, err := http.Get(ts.URL + site.PathPrefix + "/emby/Videos/123/stream")
	if err != nil {
		t.Fatalf("GET playback route: %v", err)
	}
	defer playbackResp.Body.Close()

	if body := mustReadBody(t, mainResp); !strings.Contains(body, "api:/System/Info") {
		t.Fatalf("main route body = %q", body)
	}
	if body := mustReadBody(t, playbackResp); !strings.Contains(body, "playback:/emby/Videos/123/stream") {
		t.Fatalf("playback route body = %q", body)
	}
}

func TestProxyPreservesConfiguredUpstreamBasePath(t *testing.T) {
	app := newTestApp(t)
	received := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received <- r.URL.RequestURI()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()

	site, err := app.DB.CreateSite("base-path", "/s/base-path", upstream.URL+"/emby?from=base", "", "direct", "[]", "infuse", 0, 0)
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}
	if err := app.PM.StartSite(*site); err != nil {
		t.Fatalf("StartSite: %v", err)
	}
	t.Cleanup(func() { app.PM.StopSite(site.ID) })

	ts := newTestHTTPServer(t, app)

	resp, err := http.Get(ts.URL + site.PathPrefix + "/System/Info/Public?client=1")
	if err != nil {
		t.Fatalf("GET through proxy: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}

	select {
	case got := <-received:
		if got != "/emby/System/Info/Public?from=base&client=1" {
			t.Fatalf("upstream request URI = %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("upstream did not receive request")
	}
}

func TestProxyPlaybackRequestsFallBackToMainTarget(t *testing.T) {
	app := newTestApp(t)

	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("api:" + r.URL.Path))
	}))
	defer apiServer.Close()

	site, err := app.DB.CreateSite("single", "/s/single", apiServer.URL, "", "direct", "[]", "infuse", 0, 0)
	if err != nil {
		t.Fatalf("CreateSite: %v", err)
	}
	if err := app.PM.StartSite(*site); err != nil {
		t.Fatalf("StartSite: %v", err)
	}
	t.Cleanup(func() { app.PM.StopSite(site.ID) })

	ts := newTestHTTPServer(t, app)

	resp, err := http.Get(ts.URL + site.PathPrefix + "/Videos/42/stream")
	if err != nil {
		t.Fatalf("GET fallback playback route: %v", err)
	}
	defer resp.Body.Close()

	if body := mustReadBody(t, resp); !strings.Contains(body, "api:/Videos/42/stream") {
		t.Fatalf("fallback playback body = %q", body)
	}
}

func TestRequestClientKeyForwardingHeaderVariants(t *testing.T) {
	trusted, err := ParseTrustedProxyCIDRs("172.17.0.0/16")
	if err != nil {
		t.Fatalf("parse trusted proxies: %v", err)
	}

	// X-Forwarded-For: first valid IP wins when the peer is trusted.
	xffReq := httptest.NewRequest(http.MethodGet, "/", nil)
	xffReq.RemoteAddr = "172.17.0.1:45678"
	xffReq.Header.Set("X-Forwarded-For", "198.51.100.9, 203.0.113.99")
	if got := requestClientKey(xffReq, trusted); got != "198.51.100.9" {
		t.Fatalf("X-Forwarded-For client key = %q, want 198.51.100.9", got)
	}

	// X-Real-IP takes precedence over X-Forwarded-For.
	bothReq := httptest.NewRequest(http.MethodGet, "/", nil)
	bothReq.RemoteAddr = "172.17.0.1:45678"
	bothReq.Header.Set("X-Real-IP", "203.0.113.25")
	bothReq.Header.Set("X-Forwarded-For", "198.51.100.9")
	if got := requestClientKey(bothReq, trusted); got != "203.0.113.25" {
		t.Fatalf("precedence client key = %q, want X-Real-IP 203.0.113.25", got)
	}

	// Trusted peer without forwarding headers falls back to the peer IP.
	plainReq := httptest.NewRequest(http.MethodGet, "/", nil)
	plainReq.RemoteAddr = "172.17.0.1:45678"
	if got := requestClientKey(plainReq, trusted); got != "172.17.0.1" {
		t.Fatalf("fallback client key = %q, want 172.17.0.1", got)
	}

	// No peer at all maps to "unknown".
	noPeerReq := httptest.NewRequest(http.MethodGet, "/", nil)
	noPeerReq.RemoteAddr = ""
	if got := requestClientKey(noPeerReq, trusted); got != "unknown" {
		t.Fatalf("no-peer client key = %q, want unknown", got)
	}
}

func TestAccessLogBufferDropsOldestWhenFull(t *testing.T) {
	buffer := NewAccessLogBuffer(3)
	for i := int64(1); i <= 5; i++ {
		buffer.Append(AccessLogEntry{Timestamp: i, Path: fmt.Sprintf("/p%d", i)})
	}
	logs := buffer.Drain()
	if len(logs) != 3 {
		t.Fatalf("drained %d logs, want 3", len(logs))
	}
	if logs[0].Timestamp != 3 || logs[2].Timestamp != 5 {
		t.Fatalf("kept timestamps = %d..%d, want 3..5", logs[0].Timestamp, logs[2].Timestamp)
	}
	if got := buffer.Drain(); len(got) != 0 {
		t.Fatalf("second drain = %d entries, want 0", len(got))
	}
}

func TestAccessLogBufferUnboundedWhenMaxLenZero(t *testing.T) {
	buffer := NewAccessLogBuffer(0)
	for i := 0; i < 100; i++ {
		buffer.Append(AccessLogEntry{Timestamp: int64(i)})
	}
	if got := buffer.Drain(); len(got) != 100 {
		t.Fatalf("drained %d entries, want 100 (unbounded)", len(got))
	}
}

func TestStatusWriterRecordsFirstStatusCode(t *testing.T) {
	rec := httptest.NewRecorder()
	writer := &statusWriter{ResponseWriter: rec}
	writer.WriteHeader(http.StatusNotFound)
	if writer.status != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", writer.status)
	}
	writer.WriteHeader(http.StatusOK) // later writes must not override
	if writer.status != http.StatusNotFound {
		t.Fatalf("status after second WriteHeader = %d, want 404", writer.status)
	}

	implicit := &statusWriter{ResponseWriter: httptest.NewRecorder()}
	implicit.Write([]byte("ok"))
	if implicit.status != http.StatusOK {
		t.Fatalf("implicit status = %d, want 200", implicit.status)
	}
}

func TestWebSocketPreservesBufferedFramesAndClosesPeer(t *testing.T) {
	const key = "dGhlIHNhbXBsZSBub25jZQ=="
	const accepted = "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
	upstreamFrame := []byte{0x81, 0x02, 'o', 'k'}
	clientFrame := []byte{0x81, 0x82, 1, 2, 3, 4, 'h' ^ 1, 'i' ^ 2}
	readDone := make(chan error, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/socket" || r.Header.Get("Sec-WebSocket-Key") != key {
			readDone <- fmt.Errorf("upstream path/handshake: %s", r.URL.Path)
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			readDone <- err
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
		fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: %s\r\n\r\n", accepted)
		_, _ = rw.Write(upstreamFrame)
		if err := rw.Flush(); err != nil {
			readDone <- err
			return
		}
		frame := make([]byte, len(clientFrame))
		if _, err := io.ReadFull(rw, frame); err != nil || !bytes.Equal(frame, clientFrame) {
			readDone <- fmt.Errorf("client frame %x: %v", frame, err)
			return
		}
		_, err = rw.ReadByte()
		if err != io.EOF {
			readDone <- fmt.Errorf("peer did not close: %v", err)
			return
		}
		readDone <- nil
	}))
	defer upstream.Close()
	pm := NewProxyManager(nil)
	if err := pm.StartSite(Site{ID: 1, Name: "ws", PathPrefix: "/demo", TargetURL: upstream.URL, UAMode: "infuse"}); err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { pm.TryServe(w, r) }))
	defer proxy.Close()
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(proxy.URL, "http://"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(4 * time.Second))
	request := fmt.Sprintf("GET /demo/socket HTTP/1.1\r\nHost: example.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: %s\r\n\r\n", key)
	if _, err := conn.Write(append([]byte(request), clientFrame...)); err != nil {
		t.Fatal(err)
	}
	rd := bufio.NewReader(conn)
	resp, err := http.ReadResponse(rd, &http.Request{Method: http.MethodGet})
	if err != nil || resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake = %+v: %v", resp, err)
	}
	frame := make([]byte, len(upstreamFrame))
	if _, err := io.ReadFull(rd, frame); err != nil || !bytes.Equal(frame, upstreamFrame) {
		t.Fatalf("upstream frame %x: %v", frame, err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-readDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("WebSocket peer was not closed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := pm.GracefulShutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if got := pm.DrainTraffic(); len(got) != 1 || got[0].BytesIn != int64(len(clientFrame)) || got[0].BytesOut != int64(len(upstreamFrame)) {
		t.Fatalf("WebSocket traffic = %+v", got)
	}
	if got := pm.DrainAccessLogs(); len(got) != 1 || got[0].Status != http.StatusSwitchingProtocols {
		t.Fatalf("WebSocket access log = %+v", got)
	}
}

func TestShutdownDrainsResponseBeforeFinalTrafficFlush(t *testing.T) {
	app := newTestApp(t)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = io.WriteString(w, "final response")
	}))
	defer upstream.Close()
	defer unblock()
	site, err := app.DB.CreateSite("shutdown", "/shutdown", upstream.URL, "", "direct", "[]", "infuse", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.PM.StartSite(*site); err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { app.PM.TryServe(w, r) }))
	defer proxy.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, proxy.URL+"/shutdown/Items", nil)
		if err != nil {
			done <- err
			return
		}
		resp, err := proxy.Client().Do(req)
		if err != nil {
			done <- err
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err == nil && string(body) != "final response" {
			err = fmt.Errorf("unexpected response %q", body)
		}
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("proxy request did not enter upstream")
	}
	shutdown := make(chan error, 1)
	go func() { shutdown <- app.PM.ShutdownHTTP(ctx, proxy.Config) }()
	select {
	case err := <-shutdown:
		t.Fatalf("shutdown completed before active request: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	unblock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-shutdown; err != nil {
		t.Fatal(err)
	}
	if err := app.PM.GracefulShutdown(ctx); err != nil {
		t.Fatal(err)
	}
	persisted, err := app.DB.GetSite(site.ID)
	if err != nil || persisted.TrafficUsed != int64(len("final response")) {
		t.Fatalf("persisted traffic=%+v err=%v", persisted, err)
	}
}
