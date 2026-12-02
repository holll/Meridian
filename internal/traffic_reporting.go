package internal

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

type siteTraffic struct {
	// Route versions for one site share these counters, so long-running
	// requests on old routes keep contributing to the same usage.
	bytesIn, bytesOut atomic.Int64
	total, reqCount   atomic.Int64
	active            atomic.Int64
	retired           bool // guarded by ProxyManager.mu; Relay site removed from full config
}

func (s *siteTraffic) addIn(n int64) {
	s.total.Add(n)
	s.bytesIn.Add(n)
}

func (s *siteTraffic) addOut(n int64) {
	s.total.Add(n)
	s.bytesOut.Add(n)
}

// SiteTrafficDelta holds a pending traffic snapshot for one site.
type SiteTrafficDelta struct {
	SiteID   int64 `json:"id"`
	BytesIn  int64 `json:"bytes_in"`
	BytesOut int64 `json:"bytes_out"`
}

type trafficSnapshot struct {
	SiteTrafficDelta
	counters *siteTraffic
}

func (pm *ProxyManager) drainTraffic(onlySite int64) []trafficSnapshot {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	var deltas []trafficSnapshot
	for id, counters := range pm.traffic {
		if onlySite != 0 && onlySite != id {
			continue
		}
		in, out := counters.bytesIn.Swap(0), counters.bytesOut.Swap(0)
		if in != 0 || out != 0 {
			deltas = append(deltas, trafficSnapshot{SiteTrafficDelta{SiteID: id, BytesIn: in, BytesOut: out}, counters})
		}
	}
	return deltas
}

// DrainTraffic returns pending Relay traffic without changing quota usage.
// The caller owns the returned deltas until the Master acknowledges them.
func (pm *ProxyManager) DrainTraffic() []SiteTrafficDelta {
	if pm.database != nil {
		return nil
	}
	// configMu protects against replacing counters during a route build.
	pm.configMu.Lock()
	defer pm.configMu.Unlock()
	pm.mu.Lock()
	defer pm.mu.Unlock()
	deltas := make([]SiteTrafficDelta, 0)
	for id, counters := range pm.traffic {
		// No new requests can start on a retired counter. Check active
		// before swapping, so retirement cannot drop the last writer.
		retire := counters.retired && counters.active.Load() == 0
		in, out := counters.bytesIn.Swap(0), counters.bytesOut.Swap(0)
		if in != 0 || out != 0 {
			deltas = append(deltas, SiteTrafficDelta{SiteID: id, BytesIn: in, BytesOut: out})
		}
		if retire {
			delete(pm.traffic, id)
		}
	}
	return deltas
}

func (pm *ProxyManager) FlushTraffic() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := pm.FlushTrafficContext(ctx); err != nil {
		log.Printf("[traffic] %v", err)
	}
}

// FlushTrafficContext serializes DB writes separately from the routing lock.
// Uncommitted deltas are restored without modifying cumulative quota usage.
func (pm *ProxyManager) FlushTrafficContext(ctx context.Context) error {
	return pm.flushTrafficContext(ctx, 0)
}

func (pm *ProxyManager) flushTrafficContext(ctx context.Context, siteID int64) error {
	if pm.database == nil {
		return nil
	}
	select {
	case pm.flushGate <- struct{}{}:
		defer func() { <-pm.flushGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	var result error
	for _, snapshot := range pm.drainTraffic(siteID) {
		if err := pm.database.addTrafficContext(ctx, snapshot.SiteID, snapshot.BytesIn, snapshot.BytesOut); err != nil {
			snapshot.counters.bytesIn.Add(snapshot.BytesIn)
			snapshot.counters.bytesOut.Add(snapshot.BytesOut)
			result = errors.Join(result, fmt.Errorf("persist site %d traffic: %w", snapshot.SiteID, err))
		}
	}
	return result
}

func (pm *ProxyManager) countersFor(site Site) *siteTraffic {
	pm.mu.RLock()
	counters := pm.traffic[site.ID]
	pm.mu.RUnlock()
	if counters == nil {
		counters = new(siteTraffic)
		if pm.database != nil {
			counters.total.Store(site.TrafficUsed)
		}
	}
	return counters
}

// StartSite builds before publishing. On build error it leaves the previous
// route intact; a replacement shares counters with existing requests.
func (pm *ProxyManager) StartSite(site Site) error {
	site.Enabled = true
	_, err := pm.commitSiteChange(site, false, func(site Site) (*Site, error) { return &site, nil })
	return err
}

// commitSiteChange prepares a candidate before the database write, and
// publishes only after commit. Configuration writers and shutdown share
// configMu; request routing never holds that mutex or waits on SQLite.
func (pm *ProxyManager) commitSiteChange(site Site, remove bool, persist func(Site) (*Site, error)) (*Site, error) {
	pm.configMu.Lock()
	defer pm.configMu.Unlock()
	pm.mu.RLock()
	stopping := pm.stopping
	pm.mu.RUnlock()
	if stopping {
		return nil, http.ErrServerClosed
	}
	var inst *ProxyInstance
	if !remove && site.Enabled {
		prefix, err := normalizePathPrefix(site.PathPrefix)
		if err != nil {
			return nil, err
		}
		site.PathPrefix = prefix
		inst, err = pm.buildSite(site, pm.countersFor(site))
		if err != nil {
			return nil, err
		}
	}
	stored, err := persist(site)
	if err != nil {
		if inst != nil {
			inst.closeIdleConnections()
		}
		return nil, err
	}
	id := site.ID
	if !remove {
		id = stored.ID
	}
	pm.mu.Lock()
	old := pm.proxies[id]
	if inst != nil {
		inst.Site = *stored
		pm.proxies[id] = inst
		pm.traffic[id] = inst.siteTraffic
		inst.retired = false
	} else {
		delete(pm.proxies, id)
		if remove {
			delete(pm.traffic, id)
		}
	}
	pm.mu.Unlock()
	if old != nil {
		old.closeIdleConnections()
	}
	return stored, nil
}

func (pm *ProxyManager) StopSite(id int64) {
	pm.configMu.Lock()
	pm.mu.Lock()
	old := pm.proxies[id]
	delete(pm.proxies, id)
	pm.mu.Unlock()
	pm.configMu.Unlock()
	if old != nil {
		old.closeIdleConnections()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := pm.flushTrafficContext(ctx, id); err != nil {
			log.Printf("[traffic] %v", err)
		}
	}
}

// ApplyConfig publishes a Relay snapshot, including updates to running sites.
func (pm *ProxyManager) ApplyConfig(sites []Site) error {
	return pm.applyConfig(sites, nil)
}

// ApplyRelayConfig publishes the route prefix and all sites together. An
// invalid member rejects the snapshot without changing live routes.
func (pm *ProxyManager) ApplyRelayConfig(prefix string, sites []Site) error {
	if prefix != "" {
		normalized, err := ValidateRoutePrefix(prefix)
		if err != nil {
			return err
		}
		prefix = normalized
	}
	return pm.applyConfig(sites, &prefix)
}

func (pm *ProxyManager) applyConfig(sites []Site, prefix *string) error {
	pm.configMu.Lock()
	defer pm.configMu.Unlock()
	pm.mu.RLock()
	old := pm.proxies // Other route writers must hold configMu.
	pm.mu.RUnlock()
	updated := make(map[int64]*ProxyInstance, len(sites))
	prefixes := make(map[string]int64, len(sites))
	known := make(map[int64]bool, len(sites))
	var built []*ProxyInstance
	published := false
	defer func() {
		if !published {
			for _, inst := range built {
				inst.closeIdleConnections()
			}
		}
	}()
	for _, site := range sites {
		if site.ID <= 0 || known[site.ID] {
			return fmt.Errorf("invalid or duplicate relay site ID: %d", site.ID)
		}
		prefix, err := normalizePathPrefix(site.PathPrefix)
		if err != nil {
			return fmt.Errorf("site %d: %w", site.ID, err)
		}
		if prior, exists := prefixes[prefix]; exists {
			return fmt.Errorf("site %d and site %d use the same path_prefix %q", prior, site.ID, prefix)
		}
		site.PathPrefix = prefix
		known[site.ID] = true
		prefixes[prefix] = site.ID
		if !site.Enabled {
			continue
		}
		if existing := old[site.ID]; existing != nil && existing.Site == site {
			updated[site.ID] = existing
			continue
		}
		if site.TrafficQuota < 0 || site.SpeedLimit < 0 || (site.PlaybackMode != "" && site.PlaybackMode != "direct" && site.PlaybackMode != "redirect") {
			return fmt.Errorf("site %d: invalid traffic or playback configuration", site.ID)
		}
		inst, err := pm.buildSite(site, pm.countersFor(site))
		if err != nil {
			return fmt.Errorf("site %d: %w", site.ID, err)
		}
		updated[site.ID] = inst
		built = append(built, inst)
	}
	pm.mu.Lock()
	if pm.stopping {
		pm.mu.Unlock()
		return http.ErrServerClosed
	}
	pm.proxies = updated
	for id, inst := range updated {
		pm.traffic[id] = inst.siteTraffic
	}
	if pm.database == nil {
		for id, counters := range pm.traffic {
			counters.retired = !known[id]
		}
	}
	if prefix != nil {
		pm.routePrefix = *prefix
	}
	pm.mu.Unlock()
	published = true
	for id, inst := range old {
		if updated[id] != inst {
			inst.closeIdleConnections()
		}
	}
	return nil
}

func (pm *ProxyManager) RelayRoutePrefix() string {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	return pm.routePrefix
}

// TryServeRelay takes an atomic snapshot of the global prefix and selected
// site. The Master already routes its own global prefix before TryServe.
func (pm *ProxyManager) TryServeRelay(w http.ResponseWriter, r *http.Request) bool {
	return pm.tryServe(w, r, true)
}

func (pm *ProxyManager) tryServe(w http.ResponseWriter, r *http.Request, relay bool) bool {
	pm.mu.RLock()
	if pm.stopping {
		pm.mu.RUnlock()
		return false
	}
	path, global := r.URL.Path, ""
	if relay {
		global = pm.routePrefix
		if global != "" && path != global && !strings.HasPrefix(path, global+"/") {
			pm.mu.RUnlock()
			return false
		}
		path = strings.TrimPrefix(path, global)
	}
	var best *ProxyInstance
	bestLen := 0
	for _, inst := range pm.proxies {
		prefix := inst.Site.PathPrefix
		if len(prefix) > bestLen && (path == prefix || strings.HasPrefix(path, prefix+"/")) {
			best, bestLen = inst, len(prefix)
		}
	}
	if best != nil {
		pm.requests.Add(1) // No Add after shutdown starts waiting.
		best.active.Add(1)
	}
	pm.mu.RUnlock()
	if best == nil {
		return false
	}
	defer pm.requests.Done()
	defer best.active.Add(-1)

	prefix := global + best.Site.PathPrefix
	r2 := r.Clone(r.Context())
	r2.URL.Path = strings.TrimPrefix(r.URL.Path, prefix)
	if r2.URL.Path == "" {
		r2.URL.Path = "/"
	}
	if r.URL.RawPath != "" {
		r2.URL.RawPath = strings.TrimPrefix(r.URL.RawPath, prefix)
		if r2.URL.RawPath == "" {
			r2.URL.RawPath = "/"
		}
	}
	best.handler.ServeHTTP(w, r2)
	return true
}

// ShutdownHTTP stops new proxy admission, cancels upgraded connections and
// drains normal requests. After the deadline it forcibly closes HTTP sockets;
// callers must then use a separate deadline for the final accounting pass.
func (pm *ProxyManager) ShutdownHTTP(ctx context.Context, srv *http.Server) error {
	pm.stopAdmission()
	if err := srv.Shutdown(ctx); err != nil {
		return errors.Join(err, srv.Close())
	}
	return nil
}

func (pm *ProxyManager) stopAdmission() {
	pm.configMu.Lock()
	defer pm.configMu.Unlock()
	pm.mu.Lock()
	if !pm.stopping {
		pm.stopping = true
		pm.stopWebSockets()
		go func() {
			pm.requests.Wait()
			close(pm.drained)
		}()
	}
	pm.mu.Unlock()
}

// WaitForDrain includes hijacked handlers invisible to http.Server.Shutdown.
func (pm *ProxyManager) WaitForDrain(ctx context.Context) error {
	select {
	case <-pm.drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// GracefulShutdown stops proxy admission, waits for active handlers, and
// persists the final Master traffic. Relay callers submit their own batches.
func (pm *ProxyManager) GracefulShutdown(ctx context.Context) error {
	pm.stopAdmission()
	err := pm.WaitForDrain(ctx)
	return errors.Join(err, pm.FlushTrafficContext(ctx))
}
