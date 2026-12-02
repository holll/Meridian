package relay

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"meridian/internal"
)

// TestReportAccessLogsBatchesOverTheLimit drives real proxy requests through a
// relay-mode ProxyManager so the access log buffer fills, then verifies the
// report is split into batches of at most maxAccessLogsPerBatch.
func TestReportAccessLogsBatchesOverTheLimit(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	}))
	defer upstream.Close()

	pm := internal.NewProxyManager(nil) // nil DB: relay mode, buffer active
	site := internal.Site{
		ID:           1,
		Name:         "test",
		PathPrefix:   "/s/test",
		TargetURL:    upstream.URL,
		PlaybackMode: "direct",
		StreamHosts:  "[]",
		UAMode:       "infuse",
		Enabled:      true,
	}
	if err := pm.StartSite(site); err != nil {
		t.Fatalf("StartSite: %v", err)
	}

	const requests = 700 // > 500 batch limit, < buffer capacity 1000
	for i := 0; i < requests; i++ {
		r := httptest.NewRequest(http.MethodGet, "http://meridian.test/s/test/Items/123", nil)
		w := httptest.NewRecorder()
		if !pm.TryServe(w, r) {
			t.Fatalf("TryServe request %d not served", i)
		}
	}
	var batches, reported int64
	var relayName, auth string
	master := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/relay/access_logs" {
			http.NotFound(w, r)
			return
		}
		auth = r.Header.Get("Authorization")
		var body struct {
			RelayName string                    `json:"relay_name"`
			Logs      []internal.AccessLogEntry `json:"logs"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode batch: %v", err)
		}
		relayName = body.RelayName
		atomic.AddInt64(&batches, 1)
		atomic.AddInt64(&reported, int64(len(body.Logs)))
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"ok":true}`))
	}))
	defer master.Close()

	s := NewSyncer(Config{
		MasterURL:        master.URL,
		RelayToken:       "secret",
		RelayName:        "node1",
		AccessLogEnabled: true,
	}, pm)
	s.reportAccessLogsContext(t.Context())

	if batches != 2 {
		t.Fatalf("batches = %d, want 2 (500 + 200)", batches)
	}
	if reported != requests {
		t.Fatalf("reported logs = %d, want %d", reported, requests)
	}
	if relayName != "node1" {
		t.Fatalf("relay_name = %q, want node1", relayName)
	}
	if auth != "Bearer secret" {
		t.Fatalf("authorization = %q, want Bearer secret", auth)
	}
}

func TestSyncAndHeartbeatRecordLastSyncOK(t *testing.T) {
	pm := internal.NewProxyManager(nil)
	master := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/relay/sites":
			w.Write([]byte(`{"route_prefix":"/s","sites":[]}`))
		case "/api/relay/traffic":
			w.Write([]byte(`{"ok":true}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer master.Close()

	s := NewSyncer(Config{MasterURL: master.URL, RelayToken: "secret", RelayName: "node1"}, pm)
	if !s.LastSyncOK().IsZero() {
		t.Fatal("LastSyncOK must be zero before the first sync")
	}

	if err := s.reportTrafficContext(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if health := s.Health(time.Now()); health.Ready || health.Status != "sync_pending" || health.LastHeartbeat == 0 || health.LastConfig != 0 {
		t.Fatalf("heartbeat-only health = %+v", health)
	}
	s.Sync()
	if health := s.Health(time.Now()); !health.Ready || health.LastConfig == 0 {
		t.Fatalf("an applied empty snapshot makes Relay ready: %+v", health)
	}
	configTime := s.LastConfigOK()
	if err := s.reportTrafficContext(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if !s.LastConfigOK().Equal(configTime) {
		t.Fatal("heartbeat advanced config timestamp")
	}
	if health := s.Health(configTime.Add(configStaleAfter + time.Second)); health.Ready || health.Status != "config_stale" {
		t.Fatalf("stale config health = %+v", health)
	}
}

func TestReportAccessLogsSkipsWhenDisabledOrEmpty(t *testing.T) {
	pm := internal.NewProxyManager(nil)
	hits := 0
	master := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusOK)
	}))
	defer master.Close()

	disabled := NewSyncer(Config{MasterURL: master.URL, AccessLogEnabled: false}, pm)
	disabled.reportAccessLogsContext(t.Context())
	if hits != 0 {
		t.Fatalf("disabled report hits = %d, want 0", hits)
	}

	enabled := NewSyncer(Config{MasterURL: master.URL, AccessLogEnabled: true}, pm)
	enabled.reportAccessLogsContext(t.Context()) // empty buffer
	if hits != 0 {
		t.Fatalf("empty report hits = %d, want 0", hits)
	}
}

func TestRelayRunWithAccessLogsDisabled(t *testing.T) {
	registered := make(chan struct{})
	master := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/relay/nodes/register" {
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		close(registered)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer master.Close()
	s := NewSyncer(Config{MasterURL: master.URL, RelayName: "node"}, internal.NewProxyManager(nil))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	select {
	case <-registered:
	case <-ctx.Done():
		t.Fatal("Relay did not register")
	}
	// Releasing and reacquiring the server-side response is not needed: the
	// bug panicked while evaluating a nil ticker's field even on cancellation.
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Relay loop did not stop")
	}
}

func TestRelayRetriesUnacknowledgedTrafficThenFlushesNewDeltas(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	defer upstream.Close()
	pm := internal.NewProxyManager(nil)
	if err := pm.StartSite(internal.Site{ID: 1, Name: "quota", PathPrefix: "/demo", TargetURL: upstream.URL, UAMode: "infuse", TrafficQuota: 4}); err != nil {
		t.Fatal(err)
	}
	req := func(status int) {
		t.Helper()
		w := httptest.NewRecorder()
		if !pm.TryServe(w, httptest.NewRequest(http.MethodGet, "/demo/Items/1", nil)) || w.Code != status {
			t.Fatalf("status = %d, want %d", w.Code, status)
		}
	}
	var reportMu sync.Mutex
	var reports []trafficReport
	master := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report trafficReport
		if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
			t.Error(err)
			return
		}
		reportMu.Lock()
		defer reportMu.Unlock()
		reports = append(reports, report)
		if len(reports) == 1 {
			// A truncated success response is indistinguishable from losing the
			// response after a committed transaction. The exact report must survive.
			w.Header().Set("Content-Length", "50")
			_, _ = io.WriteString(w, `{"ok":`)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"ok": true, "epoch": report.Epoch, "sequence": report.Sequence}); err != nil {
			t.Error(err)
		}
	}))
	defer master.Close()
	s := NewSyncer(Config{MasterURL: master.URL, RelayName: "node"}, pm)
	req(http.StatusOK)
	if err := s.reportTrafficContext(t.Context(), true); err == nil {
		t.Fatal("truncated acknowledgement was accepted")
	}
	req(http.StatusOK)
	if err := s.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	req(http.StatusForbidden)
	reportMu.Lock()
	defer reportMu.Unlock()
	if len(reports) != 3 || !reflect.DeepEqual(reports[0], reports[1]) || reports[2].Sequence != reports[1].Sequence+1 || reports[2].Epoch != reports[1].Epoch {
		t.Fatalf("reports were not retried then progressed: %+v", reports)
	}
	for _, i := range []int{0, 2} {
		if len(reports[i].Sites) != 1 || reports[i].Sites[0].BytesOut != 2 {
			t.Fatalf("report %d: %+v", i, reports[i])
		}
	}
}

func TestSyncPublishesRouteAndConfigurationTogether(t *testing.T) {
	newUpstream := func(name string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Upstream-UA", r.UserAgent())
			_, _ = io.WriteString(w, name)
		}))
	}
	upstream1, upstream2 := newUpstream("old"), newUpstream("new")
	defer upstream1.Close()
	defer upstream2.Close()
	var round atomic.Int64
	master := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		payload := sitesResponse{RoutePrefix: "/v1", Sites: []relaySitePayload{{ID: 1, Name: "site", PathPrefix: "/old", TargetURL: upstream1.URL, PlaybackMode: "direct", UAMode: "infuse", Enabled: true}}}
		switch round.Load() {
		case 1, 2:
			payload.RoutePrefix = "/v2"
			payload.Sites[0].PathPrefix = "/new"
			payload.Sites[0].TargetURL = upstream2.URL
			payload.Sites[0].UAMode = "custom"
			payload.Sites[0].CustomClient = "Meridian"
			payload.Sites[0].CustomVersion = "1"
			payload.Sites[0].CustomUserAgent = "MeridianRelayTest/1"
			payload.Sites[0].TrafficQuota = 6
		}
		if round.Load() == 2 {
			payload.RoutePrefix = "/rejected"
			payload.Sites[0].TargetURL = ""
		}
		if err := json.NewEncoder(w).Encode(payload); err != nil {
			t.Error(err)
		}
	}))
	defer master.Close()
	pm := internal.NewProxyManager(nil)
	s := NewSyncer(Config{MasterURL: master.URL}, pm)
	syncForTest(t, s)
	request := func(path, wantBody string, found bool) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		if got := pm.TryServeRelay(w, httptest.NewRequest(http.MethodGet, path, nil)); got != found {
			t.Fatalf("%s served=%v want=%v", path, got, found)
		}
		if wantBody != "" && w.Body.String() != wantBody {
			t.Fatalf("%s body=%q want=%q", path, w.Body.String(), wantBody)
		}
		return w
	}
	request("/v1/old/Items", "old", true)
	round.Store(1)
	syncForTest(t, s)
	request("/v1/old/Items", "", false)
	request("/v1/new/Items", "", false)
	request("/v2/old/Items", "", false)
	if got := request("/v2/new/Items", "new", true).Header().Get("X-Upstream-UA"); got != "MeridianRelayTest/1" {
		t.Fatalf("UA = %q", got)
	}
	if got := request("/v2/new/Items", "", true).Code; got != http.StatusForbidden {
		t.Fatalf("quota reset after configuration replacement: %d", got)
	}
	applied := s.LastConfigOK()
	round.Store(2)
	s.Sync()
	if got := s.LastConfigOK(); !got.Equal(applied) || s.RoutePrefix() != "/v2" {
		t.Fatalf("invalid snapshot changed prefix or health: %q %v", s.RoutePrefix(), got)
	}
}

func syncForTest(t *testing.T, s *Syncer) {
	t.Helper()
	before := s.LastConfigOK()
	s.Sync()
	if !s.LastConfigOK().After(before) {
		t.Fatal("configuration snapshot was not applied")
	}
}
