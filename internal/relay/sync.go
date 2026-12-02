// Package relay implements the configuration sync and traffic reporting loop
// for a meridian-relay node. A Syncer periodically polls the Master for the
// current site list, applies any changes to the local ProxyManager, and
// reports accumulated traffic back to the Master.
package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"meridian/internal"
)

const (
	syncInterval          = 30 * time.Second
	trafficInterval       = 60 * time.Second
	accessLogInterval     = 30 * time.Second
	maxAccessLogsPerBatch = 500
	httpTimeout           = 15 * time.Second
	configStaleAfter      = 5 * time.Minute
	maxConfigResponse     = 8 << 20
)

// Config holds the static configuration for a Syncer.
type Config struct {
	MasterURL        string // e.g. https://panel.example.com
	RelayToken       string // shared secret (Authorization: Bearer <token>)
	RelayName        string // unique node identifier
	ISP              string // e.g. "telecom", "unicom", "mobile"
	Version          string // relay binary version string
	AccessLogEnabled bool   // report per-request access logs to Master
}

// Syncer manages config synchronisation and traffic reporting for one relay node.
type Syncer struct {
	cfg             Config
	pm              *internal.ProxyManager
	httpClient      *http.Client
	mu              sync.RWMutex
	lastHeartbeatOK time.Time
	lastConfigOK    time.Time // only advanced after publishing a configuration
	configError     string    // safe diagnostic code or HTTP status, never an upstream body/URL

	trafficMu sync.Mutex
	epoch     string
	sequence  int64
	pending   *trafficReport
}

// NewSyncer constructs a Syncer backed by the given ProxyManager.
func NewSyncer(cfg Config, pm *internal.ProxyManager) *Syncer {
	var nonce [16]byte
	rand.Read(nonce[:])
	return &Syncer{
		epoch: base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(nonce[:]),
		cfg:   cfg,
		pm:    pm,
		httpClient: &http.Client{
			Timeout: httpTimeout,
		},
	}
}

// RoutePrefix returns the global route prefix received from Master.
// Empty string until the first successful Sync().
func (s *Syncer) RoutePrefix() string {
	return s.pm.RelayRoutePrefix()
}

// LastSyncOK returns the time of the last successful sync or traffic
// heartbeat (zero value when the Master was never reached).
func (s *Syncer) LastSyncOK() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return lastControlPlaneSuccess(s.lastConfigOK, s.lastHeartbeatOK)
}

func lastControlPlaneSuccess(config, heartbeat time.Time) time.Time {
	if heartbeat.After(config) {
		return heartbeat
	}
	return config
}

// LastConfigOK records only fully applied snapshots, not heartbeats.
func (s *Syncer) LastConfigOK() time.Time {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.lastConfigOK
}

// Health is the public Relay readiness response. Unix zero denotes no
// successful event; a heartbeat cannot make an unsynced node ready.
type Health struct {
	Ready         bool   `json:"ready"`
	Status        string `json:"status"`
	LastSync      int64  `json:"last_sync"`
	LastConfig    int64  `json:"last_config"`
	LastHeartbeat int64  `json:"last_heartbeat"`
	ConfigError   string `json:"config_error,omitempty"`
}

func (s *Syncer) Health(now time.Time) Health {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := Health{ConfigError: s.configError, Status: "sync_pending"}
	if !s.lastHeartbeatOK.IsZero() {
		result.LastHeartbeat = s.lastHeartbeatOK.Unix()
	}
	if last := lastControlPlaneSuccess(s.lastConfigOK, s.lastHeartbeatOK); !last.IsZero() {
		result.LastSync = last.Unix()
	}
	if s.lastConfigOK.IsZero() {
		if s.configError != "" {
			result.Status = "sync_failed"
		}
		return result
	}
	result.LastConfig = s.lastConfigOK.Unix()
	if now.Sub(s.lastConfigOK) > configStaleAfter {
		result.Status = "config_stale"
		return result
	}
	result.Ready, result.Status = true, "ok"
	return result
}

func (s *Syncer) configFailed(reason string, err error) {
	s.mu.Lock()
	s.configError = reason
	s.mu.Unlock()
	if err != nil {
		log.Printf("[relay] config sync: %s: %v", reason, err)
	} else {
		log.Printf("[relay] config sync: %s", reason)
	}
}

// Run starts the control-plane loop. The caller must stop and join it before
// calling Flush, after in-flight data-plane requests have drained.
func (s *Syncer) Run(ctx context.Context) {
	s.register(ctx)
	syncTicker := time.NewTicker(syncInterval)
	trafficTicker := time.NewTicker(trafficInterval)
	defer syncTicker.Stop()
	defer trafficTicker.Stop()
	var accessLogTick <-chan time.Time
	if s.cfg.AccessLogEnabled {
		ticker := time.NewTicker(accessLogInterval)
		defer ticker.Stop()
		accessLogTick = ticker.C
	}
	for {
		if ctx.Err() != nil {
			return
		}
		select {
		case <-syncTicker.C:
			s.sync(ctx)
		case <-trafficTicker.C:
			if err := s.reportTrafficContext(ctx, true); err != nil {
				log.Printf("[relay] heartbeat/traffic report failed: %v", err)
			}
		case <-accessLogTick:
			if err := s.reportAccessLogsContext(ctx); err != nil {
				log.Printf("[relay] access log report failed: %v", err)
			}
		case <-ctx.Done():
			return
		}
	}
}

// register sends a POST /api/relay/nodes/register so the Master knows this node.
func (s *Syncer) register(ctx context.Context) {
	body := map[string]string{
		"name":    s.cfg.RelayName,
		"isp":     s.cfg.ISP,
		"version": s.cfg.Version,
	}
	if err := s.post(ctx, "/api/relay/nodes/register", body); err != nil {
		log.Printf("[relay] register failed: %v", err)
	} else {
		log.Printf("[relay] registered as %q (isp: %s)", s.cfg.RelayName, s.cfg.ISP)
	}
}

// sitesResponse is the JSON structure returned by GET /api/relay/sites.
type sitesResponse struct {
	RoutePrefix string             `json:"route_prefix"`
	Sites       []relaySitePayload `json:"sites"`
}

type relaySitePayload struct {
	ID                int64    `json:"id"`
	Name              string   `json:"name"`
	PathPrefix        string   `json:"path_prefix"`
	TargetURL         string   `json:"target_url"`
	PlaybackTargetURL string   `json:"playback_target_url"`
	PlaybackMode      string   `json:"playback_mode"`
	StreamHosts       []string `json:"stream_hosts"`
	UAMode            string   `json:"ua_mode"`
	CustomUserAgent   string   `json:"custom_user_agent,omitempty"`
	CustomClient      string   `json:"custom_client,omitempty"`
	CustomVersion     string   `json:"custom_version,omitempty"`
	SpeedLimit        int      `json:"speed_limit"`
	TrafficQuota      int64    `json:"traffic_quota"`
	Enabled           bool     `json:"enabled"`
}

// Sync fetches the current site list from Master and applies it.
// Also updates the locally cached route_prefix.
func (s *Syncer) Sync() {
	s.sync(context.Background())
}

func (s *Syncer) sync(ctx context.Context) {
	resp, err := s.get(ctx, "/api/relay/sites")
	if err != nil {
		s.configFailed("master_unreachable", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		s.configFailed(fmt.Sprintf("master_http_%d", resp.StatusCode), nil)
		return
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxConfigResponse+1))
	if err != nil {
		s.configFailed("config_read_failed", err)
		return
	}
	if len(data) > maxConfigResponse {
		s.configFailed("config_too_large", nil)
		return
	}

	var payload sitesResponse
	if err := json.Unmarshal(data, &payload); err != nil || payload.Sites == nil {
		s.configFailed("invalid_config_response", err)
		return
	}

	sites := make([]internal.Site, 0, len(payload.Sites))
	for _, p := range payload.Sites {
		hosts, _ := json.Marshal(p.StreamHosts)
		if hosts == nil {
			hosts = []byte("[]")
		}
		sites = append(sites, internal.Site{
			ID:                p.ID,
			Name:              p.Name,
			PathPrefix:        p.PathPrefix,
			TargetURL:         p.TargetURL,
			PlaybackTargetURL: p.PlaybackTargetURL,
			PlaybackMode:      p.PlaybackMode,
			StreamHosts:       string(hosts),
			UAMode:            p.UAMode,
			CustomUserAgent:   p.CustomUserAgent,
			CustomClient:      p.CustomClient,
			CustomVersion:     p.CustomVersion,
			SpeedLimit:        p.SpeedLimit,
			TrafficQuota:      p.TrafficQuota,
			Enabled:           p.Enabled,
		})
	}

	if err := s.pm.ApplyRelayConfig(payload.RoutePrefix, sites); err != nil {
		s.configFailed("config_rejected", err)
		return
	}
	s.mu.Lock()
	s.lastConfigOK = time.Now()
	s.configError = ""
	s.mu.Unlock()
	log.Printf("[relay] synced %d sites, route_prefix=%q", len(sites), payload.RoutePrefix)
}

type trafficReport struct {
	RelayName string                      `json:"relay_name"`
	Timestamp int64                       `json:"timestamp"`
	Epoch     string                      `json:"epoch"`
	Sequence  int64                       `json:"sequence"`
	Sites     []internal.SiteTrafficDelta `json:"sites"`
}

// reportTrafficContext keeps one immutable in-flight batch. Subsequent traffic
// remains in the site's atomic counters, so repeated failures cannot grow a
// queue of batch objects or clear quota usage.
func (s *Syncer) reportTrafficContext(ctx context.Context, heartbeat bool) error {
	s.trafficMu.Lock()
	defer s.trafficMu.Unlock()
	for {
		if s.pending == nil {
			sites := s.pm.DrainTraffic()
			if len(sites) == 0 && !heartbeat {
				return nil
			}
			s.sequence++
			s.pending = &trafficReport{s.cfg.RelayName, time.Now().Unix(), s.epoch, s.sequence, sites}
		}
		data, err := s.postBytes(ctx, "/api/relay/traffic", s.pending)
		if err != nil {
			return err
		}
		var ack struct {
			OK       bool   `json:"ok"`
			Epoch    string `json:"epoch"`
			Sequence int64  `json:"sequence"`
		}
		// The old Master returned only ok/update. It can still accept traffic,
		// but only the new Master can deduplicate ambiguous legacy attempts.
		if err := json.Unmarshal(data, &ack); err != nil || !ack.OK ||
			((ack.Epoch != "" || ack.Sequence != 0) && (ack.Epoch != s.pending.Epoch || ack.Sequence != s.pending.Sequence)) {
			return fmt.Errorf("invalid traffic acknowledgement")
		}
		s.pending = nil
		s.mu.Lock()
		s.lastHeartbeatOK = time.Now()
		s.mu.Unlock()
		if heartbeat {
			return nil
		}
		// Final flush: retry an old batch first, then send all remaining
		// deltas. The caller has already waited for the proxy to drain.
	}
}

// Flush synchronously reports final traffic and access logs after the proxy
// has drained and Run has returned. Traffic retains its pending batch on error.
func (s *Syncer) Flush(ctx context.Context) error {
	return errors.Join(s.reportTrafficContext(ctx, false), s.reportAccessLogsContext(ctx))
}

// Access logs are best-effort and separate from acknowledged traffic.
func (s *Syncer) reportAccessLogsContext(ctx context.Context) error {
	if !s.cfg.AccessLogEnabled {
		return nil
	}
	logs := s.pm.DrainAccessLogs()
	for len(logs) > 0 {
		n := min(len(logs), maxAccessLogsPerBatch)
		body := map[string]any{
			"relay_name": s.cfg.RelayName,
			"logs":       logs[:n],
		}
		if err := s.post(ctx, "/api/relay/access_logs", body); err != nil {
			return err
		}
		logs = logs[n:]
	}
	return nil
}

// --- HTTP helpers ---

func (s *Syncer) url(path string) string {
	base := strings.TrimRight(s.cfg.MasterURL, "/")
	return base + path
}

func (s *Syncer) get(ctx context.Context, path string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url(path), nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.RelayToken)
	return s.httpClient.Do(req)
}

func (s *Syncer) post(ctx context.Context, path string, body any) error {
	_, err := s.postBytes(ctx, path, body)
	return err
}

// postBytes POSTs JSON and returns the response body for 2xx responses.
func (s *Syncer) postBytes(ctx context.Context, path string, body any) ([]byte, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal body: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.url(path), bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.RelayToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("http: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}
