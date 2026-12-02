package internal

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestHandleRelayInstallCmd(t *testing.T) {
	t.Run("requires panel authentication", func(t *testing.T) {
		app := newTestApp(t)
		app.RelayToken = "relay-secret"
		router := setupTestRouter(app)

		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/relay/install-cmd", nil))
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", w.Code)
		}
	})

	t.Run("503 when relay token unset", func(t *testing.T) {
		app := newTestApp(t)
		app.RelayToken = ""
		router := setupTestRouter(app)

		w := httptest.NewRecorder()
		router.ServeHTTP(w, authRequest(
			httptest.NewRequest(http.MethodGet, "/api/relay/install-cmd", nil),
			createTestAdmin(t, app),
		))
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", w.Code)
		}
	})

	t.Run("embeds panel URL, token and placeholder node name", func(t *testing.T) {
		app := newTestApp(t)
		app.RelayToken = "relay-secret"
		policy, err := newPanelOriginPolicy("panel.example.com", "")
		if err != nil {
			t.Fatal(err)
		}
		router := setupRouter(app, app.PM, nil, nil, &policy)

		req := httptest.NewRequest(http.MethodGet, "http://panel.example.com/api/relay/install-cmd", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, authRequest(req, createTestAdmin(t, app)))

		if w.Code != http.StatusOK {
			t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
		}
		var body map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		masterURL, _ := body["master_url"].(string)
		if masterURL != "http://panel.example.com" {
			t.Fatalf("master_url = %q, want http://panel.example.com", masterURL)
		}
		command, _ := body["command"].(string)
		for _, want := range []string{
			"curl -L https://raw.githubusercontent.com/holll/Meridian/master/install-relay.sh -o install-relay.sh",
			"MASTER_URL=http://panel.example.com",
			"RELAY_TOKEN=relay-secret",
			"RELAY_NAME=__NODE__",
			"./install-relay.sh install",
		} {
			if !strings.Contains(command, want) {
				t.Fatalf("command missing %q:\n%s", want, command)
			}
		}
	})

	t.Run("uses a validated management HTTPS origin", func(t *testing.T) {
		app := newTestApp(t)
		app.RelayToken = "relay-secret"
		policy, err := newPanelOriginPolicy("vps.example.com", "")
		if err != nil {
			t.Fatal(err)
		}
		router := setupRouter(app, app.PM, nil, nil, &policy)

		req := httptest.NewRequest(http.MethodGet, "https://vps.example.com/api/relay/install-cmd", nil)
		req.Header.Set("X-Forwarded-Proto", "http")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, authRequest(req, createTestAdmin(t, app)))

		var body map[string]interface{}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		command, _ := body["command"].(string)
		if !strings.Contains(command, "MASTER_URL=https://vps.example.com") {
			t.Fatalf("command missing https master URL:\n%s", command)
		}
	})
}

func TestHandleRelayNodeUpdateRequiresManualUpdate(t *testing.T) {
	app := newTestApp(t)
	app.RelayToken = "relay-secret"
	router := setupTestRouter(app)
	token := createTestAdmin(t, app)

	for _, authorized := range []bool{false, true} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/relay/nodes/update", strings.NewReader(`{"name":"node1"}`))
		want := http.StatusUnauthorized
		if authorized {
			req = authRequest(req, token)
			want = http.StatusConflict
		}
		router.ServeHTTP(w, req)
		if w.Code != want || (authorized && mustStringValue(t, decodeBody(t, w), "status") != "manual_required") {
			t.Fatalf("update status = %d body=%s", w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/relay/traffic", strings.NewReader(`{"relay_name":"node1","timestamp":12345,"sites":[]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer relay-secret")
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("heartbeat status = %d body=%s", w.Code, w.Body.String())
	}
	if body := decodeBody(t, w); body["update"] != nil || !mustBoolValue(t, body, "ok") {
		t.Fatalf("heartbeat body = %v", body)
	}
}

func TestHandleRelayNodeDelete(t *testing.T) {
	app := newTestApp(t)
	app.RelayToken = "relay-secret"
	router := setupTestRouter(app)
	token := createTestAdmin(t, app)

	// Register a node via the relay API, then delete it from the panel.
	req := httptest.NewRequest(http.MethodPost, "/api/relay/nodes/register",
		strings.NewReader(`{"name":"old-name","version":"v2.5.0"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer relay-secret")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("register status = %d body=%s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	router.ServeHTTP(w, authRequest(httptest.NewRequest(http.MethodDelete, "/api/relay/nodes/old-name", nil), token))
	if w.Code != http.StatusOK {
		t.Fatalf("delete status = %d body=%s", w.Code, w.Body.String())
	}

	nodes, err := app.DB.GetRelayNodes()
	if err != nil {
		t.Fatalf("GetRelayNodes: %v", err)
	}
	if len(nodes) != 0 {
		t.Fatalf("nodes after delete = %d, want 0", len(nodes))
	}

	// Unauthenticated delete is rejected.
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/relay/nodes/old-name", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated delete status = %d, want 401", w.Code)
	}
}

func TestHandleRelayNodesReturnsEmptyList(t *testing.T) {
	app := newTestApp(t)
	router := setupTestRouter(app)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, authRequest(
		httptest.NewRequest(http.MethodGet, "/api/relay/nodes", nil),
		createTestAdmin(t, app),
	))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	nodes, ok := body["nodes"].([]interface{})
	if !ok {
		t.Fatalf("nodes = %#v, want JSON array", body["nodes"])
	}
	if len(nodes) != 0 {
		t.Fatalf("nodes = %#v, want empty", nodes)
	}
}

func TestRelayTrafficBatchAcknowledgementIsIdempotent(t *testing.T) {
	app := newTestApp(t)
	app.RelayToken = "relay-secret"
	router := setupTestRouter(app)
	site, err := app.DB.CreateSite("traffic", "/traffic", "http://emby.example.test", "", "direct", "[]", "infuse", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.DB.RegisterRelayNode("node", "", "", "test", 0); err != nil {
		t.Fatal(err)
	}
	const epoch = "AAAAAAAAAAAAAAAAAAAAAAAAAA"
	post := func(withBatch bool, seq int, bytesIn, bytesOut int64) {
		t.Helper()
		payload := relayTrafficRequest{RelayName: "node", Timestamp: time.Now().Unix(), Sites: []RelayTrafficSite{{SiteID: site.ID, BytesIn: bytesIn, BytesOut: bytesOut}}}
		if withBatch {
			payload.Epoch, payload.Sequence = epoch, int64(seq)
		}
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/relay/traffic", strings.NewReader(string(data)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer relay-secret")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
		}
		if withBatch {
			body := decodeBody(t, w)
			if body["ok"] != true || body["epoch"] != epoch || body["sequence"] != float64(seq) {
				t.Fatalf("acknowledgement: %+v", body)
			}
		}
	}
	post(true, 1, 30, 20)
	post(true, 1, 30, 20)
	post(true, 2, 1, 4)
	post(true, 1, 30, 20)
	post(false, 0, 1, 1) // older Relay payloads are still accepted
	usage, err := app.DB.GetSite(site.ID)
	if err != nil || usage.TrafficUsed != 57 {
		t.Fatalf("site usage=%+v err=%v", usage, err)
	}
	nodes, err := app.DB.GetRelayNodes()
	if err != nil || len(nodes) != 1 || nodes[0].TrafficIn != 32 || nodes[0].TrafficOut != 25 || nodes[0].LastSeen == 0 {
		t.Fatalf("relay totals: %+v err=%v", nodes, err)
	}
	var in, out int64
	if err := app.DB.DB.QueryRow("SELECT SUM(bytes_in), SUM(bytes_out) FROM traffic_logs WHERE site_id = ?", site.ID).Scan(&in, &out); err != nil || in != 32 || out != 25 {
		t.Fatalf("traffic rows=%d/%d err=%v", in, out, err)
	}
}
