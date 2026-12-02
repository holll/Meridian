package internal

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestTrafficTrendAggregatesUTCAndPreservesEmptyBuckets(t *testing.T) {
	app := newTestApp(t)
	create := func(name string) int64 {
		t.Helper()
		site, err := app.DB.CreateSite(name, "/"+name, "http://localhost:8096", "", "direct", "[]", "web", 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		return site.ID
	}
	first, second := create("first"), create("second")
	utcNow := time.Date(2026, 12, 2, 1, 37, 0, 0, time.UTC)
	localNow := utcNow.In(time.FixedZone("fixture", 5*3600+30*60))
	if got := trafficHourUTC(localNow); got != "2026-12-02T01:00:00Z" {
		t.Fatalf("UTC hour = %s", got)
	}
	for _, row := range []struct {
		id   int64
		when string
		in   int64
		out  int64
	}{
		{first, "2026-12-01T22:00:00Z", 11, 22},
		{second, "2026-12-01T22:00:00Z", 33, 44},
		{first, "2026-12-02T01:00:00Z", 55, 66},
		{first, "2026-12-01 21:00:00", 999, 999},  // Legacy, no timezone.
		{first, "2026-12-02T02:00:00Z", 999, 999}, // End is exclusive.
		{first, "2026-12-01T01:00:00Z", 7, 8},     // Outside the 24-hour window.
	} {
		if _, err := app.DB.DB.ExecContext(t.Context(), `INSERT INTO traffic_logs (site_id, recorded_at, bytes_in, bytes_out) VALUES (?,?,?,?)`, row.id, row.when, row.in, row.out); err != nil {
			t.Fatal(err)
		}
	}
	read := func(period string, site int64) trafficTrend {
		t.Helper()
		result, err := app.DB.readTrafficTrend(t.Context(), localNow, period, site)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	all := read("24h", 0)
	if !all.HasData || all.BucketSeconds != 3600 || len(all.Points) != 24 {
		t.Fatalf("24h response = %+v", all)
	}
	hour := utcNow.Truncate(time.Hour)
	if got := all.Points[20]; got != (trafficTrendPoint{hour.Add(-3 * time.Hour).Unix(), 44, 66}) {
		t.Fatalf("aggregated hour = %+v", got)
	}
	if got := all.Points[21]; got != (trafficTrendPoint{Start: hour.Add(-2 * time.Hour).Unix()}) {
		t.Fatalf("missing hour = %+v", got)
	}
	if got := read("24h", second).Points[20]; got.BytesIn != 33 || got.BytesOut != 44 {
		t.Fatalf("filtered hour = %+v", got)
	}
	if got := read("7d", first); len(got.Points) != 168 || got.BucketSeconds != 3600 {
		t.Fatalf("7d length = %d, interval = %d", len(got.Points), got.BucketSeconds)
	}
	day := read("30d", first)
	if len(day.Points) != 30 || day.BucketSeconds != 86400 || day.Points[28].BytesOut != 30 {
		t.Fatalf("daily aggregation = %+v", day)
	}
	if got := read("24h", second+1); got.HasData || len(got.Points) != 24 {
		t.Fatalf("empty site = %+v", got)
	}
}

func TestTrafficTrendRequiresPanelAuthenticationAndValidQuery(t *testing.T) {
	app := newTestApp(t)
	router := setupTestRouter(app)
	token := createTestAdmin(t, app)
	for _, tc := range []struct {
		query string
		auth  bool
		code  int
	}{
		{"", false, http.StatusUnauthorized},
		{"?range=unsupported", true, http.StatusBadRequest},
		{"?site_id=-2", true, http.StatusBadRequest},
		{"?site_id=NaN", true, http.StatusBadRequest},
		{"", true, http.StatusOK},
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/dashboard/trends"+tc.query, nil)
		if tc.auth {
			authRequest(req, token)
		}
		res := httptest.NewRecorder()
		router.ServeHTTP(res, req)
		if res.Code != tc.code {
			t.Fatalf("GET %q = %d, want %d: %s", tc.query, res.Code, tc.code, res.Body)
		}
		if tc.code == http.StatusOK {
			var data trafficTrend
			if err := json.Unmarshal(res.Body.Bytes(), &data); err != nil || data.Range != "24h" || data.HasData || len(data.Points) != 24 {
				t.Fatalf("unexpected response: %s (%v)", res.Body, err)
			}
		}
	}
}
