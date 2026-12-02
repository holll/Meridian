package internal

import (
	"bufio"
	"context"
	"crypto/sha1" // #nosec G505 -- SHA-1 is required by RFC 6455 for the non-secret handshake challenge.
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type ProxyInstance struct {
	Site                 Site
	handler              http.Handler
	startedAt            time.Time
	closeIdleConnections func()
	*siteTraffic
}

type ProxyManager struct {
	mu               sync.RWMutex
	configMu         sync.Mutex // serializes route construction and publication, not requests or DB I/O
	proxies          map[int64]*ProxyInstance
	traffic          map[int64]*siteTraffic
	flushGate        chan struct{}
	routePrefix      string // Relay only, published with proxies
	stopping         bool
	requests         sync.WaitGroup
	drained          chan struct{}
	webSocketContext context.Context
	stopWebSockets   context.CancelFunc
	database         *DB
	accessLogs       *AccessLogBuffer // relay mode only; nil on master
	trustedProxies   []*net.IPNet     // CIDRs allowed to supply X-Forwarded-For / X-Real-IP
}

// SetTrustedProxies configures which peer CIDRs may supply client IP headers
// (TRUSTED_PROXY_CIDRS). Empty disables header-based client IP detection.
func (pm *ProxyManager) SetTrustedProxies(networks []*net.IPNet) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	pm.trustedProxies = networks
}

func (pm *ProxyManager) trustedProxyNetworks() []*net.IPNet {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	return pm.trustedProxies
}

func NewProxyManager(db *DB) *ProxyManager {
	var logs *AccessLogBuffer
	if db == nil { // relay mode — collect access logs for reporting to master
		logs = NewAccessLogBuffer(1000)
	}
	wsContext, stopWebSockets := context.WithCancel(context.Background())
	return &ProxyManager{
		proxies:          make(map[int64]*ProxyInstance),
		traffic:          make(map[int64]*siteTraffic),
		flushGate:        make(chan struct{}, 1),
		drained:          make(chan struct{}),
		webSocketContext: wsContext,
		stopWebSockets:   stopWebSockets,
		database:         db,
		accessLogs:       logs,
	}
}

// metered response writer. `written` feeds the shared traffic counters;
// `local` (optional) feeds per-request access log counters and is immune to
// the periodic DrainTraffic() reset of the shared counters.
type meteredWriter struct {
	http.ResponseWriter
	written func(int64)
	local   *atomic.Int64
}

func (m *meteredWriter) Write(b []byte) (int, error) {
	n, err := m.ResponseWriter.Write(b)
	m.written(int64(n))
	if m.local != nil {
		m.local.Add(int64(n))
	}
	return n, err
}

// Flush support for streaming
func (m *meteredWriter) Flush() {
	if f, ok := m.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack support for WebSocket upgrade
func (m *meteredWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := m.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("hijack not supported")
}

// metered request body reader. Same dual-counter design as meteredWriter.
type meteredReader struct {
	io.ReadCloser
	read  func(int64)
	local *atomic.Int64
}

func (m *meteredReader) Read(p []byte) (int, error) {
	n, err := m.ReadCloser.Read(p)
	m.read(int64(n))
	if m.local != nil {
		m.local.Add(int64(n))
	}
	return n, err
}

type rateLimitedWriter struct {
	http.ResponseWriter
	ctx            context.Context
	bytesPerSec    int64
	written        func(int64)
	local          *atomic.Int64
	requestWritten int64
	start          time.Time
}

func (w *rateLimitedWriter) addBytes(n int) {
	w.written(int64(n))
	if w.local != nil {
		w.local.Add(int64(n))
	}
}

func (w *rateLimitedWriter) Write(b []byte) (int, error) {
	if w.bytesPerSec <= 0 {
		n, err := w.ResponseWriter.Write(b)
		w.addBytes(n)
		return n, err
	}
	totalWritten := 0
	var wait *time.Timer
	for len(b) > 0 {
		if err := w.ctx.Err(); err != nil {
			return totalWritten, err
		}
		elapsed := time.Since(w.start).Seconds()
		if elapsed < 0.001 {
			elapsed = 0.001
		}
		allowed := int64(elapsed*float64(w.bytesPerSec)) - w.requestWritten
		if allowed <= 0 {
			const waitInterval = 10 * time.Millisecond
			if wait == nil {
				wait = time.NewTimer(waitInterval)
				defer wait.Stop()
			} else {
				wait.Reset(waitInterval)
			}
			select {
			case <-wait.C:
			case <-w.ctx.Done():
				return totalWritten, w.ctx.Err()
			}
			continue
		}
		chunk := b
		if int64(len(chunk)) > allowed {
			chunk = b[:allowed]
		}
		n, err := w.ResponseWriter.Write(chunk)
		w.addBytes(n)
		w.requestWritten += int64(n)
		totalWritten += n
		b = b[n:]
		if err != nil {
			return totalWritten, err
		}
		if n == 0 {
			return totalWritten, io.ErrNoProgress
		}
	}
	return totalWritten, nil
}

func (w *rateLimitedWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *rateLimitedWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := w.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("hijack not supported")
}

// statusWriter records the HTTP status code written to the client. Used to
// capture the response status for access logging.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

func (s *statusWriter) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := s.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, fmt.Errorf("hijack not supported")
}

// skipLogPaths lists path prefixes that should not be access-logged
// (health checks and similar long-lived or noisy endpoints).
var skipLogPaths = []string{"/healthz"}

// logAccess records one access log entry unless the path is on the skip list.
func (pm *ProxyManager) logAccess(e AccessLogEntry) {
	if pm.accessLogs == nil {
		return
	}
	for _, skip := range skipLogPaths {
		if strings.HasPrefix(e.Path, skip) {
			return
		}
	}
	pm.accessLogs.Append(e)
}

// DrainAccessLogs atomically takes all pending access log entries.
func (pm *ProxyManager) DrainAccessLogs() []AccessLogEntry {
	if pm.accessLogs == nil {
		return nil
	}
	return pm.accessLogs.Drain()
}

func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

func normalizeTargetURL(addr string) (*url.URL, error) {
	addr = strings.TrimSpace(addr)
	addr = strings.ReplaceAll(addr, "：", ":")
	if addr == "" {
		return nil, fmt.Errorf("target URL is required")
	}
	if len(addr) > 2048 {
		return nil, fmt.Errorf("target URL is too long")
	}
	explicitScheme := strings.Contains(addr, "://")
	if !explicitScheme {
		addr = "http://" + addr
	}
	parsed, err := url.Parse(addr)
	if err != nil {
		return nil, err
	}
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	if !explicitScheme && parsed.Port() == "443" {
		parsed.Scheme = "https"
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.Hostname() == "" || parsed.Opaque != "" {
		return nil, fmt.Errorf("invalid target URL")
	}
	if parsed.User != nil {
		return nil, fmt.Errorf("target URL must not contain credentials")
	}
	if parsed.Fragment != "" {
		return nil, fmt.Errorf("target URL must not contain a fragment")
	}
	if port := parsed.Port(); port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return nil, fmt.Errorf("target URL contains an invalid port")
		}
	}
	return parsed, nil
}

func singleJoiningSlash(a, b string) string {
	aSlash := strings.HasSuffix(a, "/")
	bSlash := strings.HasPrefix(b, "/")
	switch {
	case aSlash && bSlash:
		return a + b[1:]
	case !aSlash && !bSlash:
		return a + "/" + b
	default:
		return a + b
	}
}

func joinURLPath(base, request *url.URL) (joinedPath, joinedRawPath string) {
	if base.RawPath == "" && request.RawPath == "" {
		return singleJoiningSlash(base.Path, request.Path), ""
	}
	basePath := base.EscapedPath()
	requestPath := request.EscapedPath()
	baseSlash := strings.HasSuffix(basePath, "/")
	requestSlash := strings.HasPrefix(requestPath, "/")
	switch {
	case baseSlash && requestSlash:
		return base.Path + request.Path[1:], basePath + requestPath[1:]
	case !baseSlash && !requestSlash:
		return base.Path + "/" + request.Path, basePath + "/" + requestPath
	default:
		return base.Path + request.Path, basePath + requestPath
	}
}

func applyUpstreamURL(requestURL, upstream *url.URL) {
	requestURL.Scheme = upstream.Scheme
	requestURL.Host = upstream.Host
	requestURL.Path, requestURL.RawPath = joinURLPath(upstream, requestURL)
	switch {
	case upstream.RawQuery == "":
	case requestURL.RawQuery == "":
		requestURL.RawQuery = upstream.RawQuery
	default:
		requestURL.RawQuery = upstream.RawQuery + "&" + requestURL.RawQuery
	}
}

var reservedPathPrefixes = []string{"/api", "/css", "/js", "/favicon"}

func validatePathPrefix(prefix string) error {
	_, err := normalizePathPrefix(prefix)
	return err
}

// normalizePathPrefix is also used for stored rows and Relay snapshots, so
// accepted prefixes always compare and route using the same canonical value.
func normalizePathPrefix(prefix string) (string, error) {
	prefix = strings.TrimSpace(prefix)
	if prefix == "" {
		return "", fmt.Errorf("path_prefix is required")
	}
	if prefix[0] != '/' {
		return "", fmt.Errorf("path_prefix must start with /")
	}
	if strings.Contains(prefix, "//") || strings.Contains(prefix, "..") {
		return "", fmt.Errorf("path_prefix must not contain // or ..")
	}
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix == "" {
		return "", fmt.Errorf("path_prefix must not be /")
	}
	if len(prefix) > 256 {
		return "", fmt.Errorf("path_prefix must be at most 256 characters")
	}
	for _, r := range prefix {
		if r <= 0x20 || r > 0x7e {
			return "", fmt.Errorf("path_prefix must contain printable non-space ASCII only")
		}
	}
	for _, reserved := range reservedPathPrefixes {
		if prefix == reserved || strings.HasPrefix(prefix, reserved+"/") {
			return "", fmt.Errorf("path_prefix %q conflicts with a reserved panel path", prefix)
		}
	}
	return prefix, nil
}

func validateSiteSettings(name string, pathPrefix string, targetURL, playbackTargetURL, playbackMode string, streamHosts []string, uaMode, customUserAgent, customClient, customVersion string, quota int64, speedLimit int) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 || strings.ContainsAny(name, "\r\n") {
		return fmt.Errorf("name must be 1-100 characters without line breaks")
	}
	if err := validatePathPrefix(pathPrefix); err != nil {
		return err
	}
	if _, err := normalizeTargetURL(targetURL); err != nil {
		return fmt.Errorf("invalid target_url: %w", err)
	}
	if strings.TrimSpace(playbackTargetURL) != "" {
		if _, err := normalizeTargetURL(playbackTargetURL); err != nil {
			return fmt.Errorf("invalid playback_target_url: %w", err)
		}
	}
	if playbackMode != "direct" && playbackMode != "redirect" {
		return fmt.Errorf("playback_mode must be direct or redirect")
	}
	if _, _, _, _, err := normalizeUAConfig(uaMode, customUserAgent, customClient, customVersion); err != nil {
		return err
	}
	if quota < 0 || speedLimit < 0 {
		return fmt.Errorf("traffic_quota and speed_limit must not be negative")
	}
	if len(streamHosts) > 128 {
		return fmt.Errorf("stream_hosts must contain at most 128 entries")
	}
	for _, host := range streamHosts {
		if _, err := normalizeTargetURL(host); err != nil {
			return fmt.Errorf("invalid stream host %q: %w", host, err)
		}
	}
	return nil
}

func isPlaybackRequest(path string) bool {
	path = strings.ToLower(path)
	switch {
	case strings.HasPrefix(path, "/videos/"),
		strings.HasPrefix(path, "/emby/videos/"),
		strings.HasPrefix(path, "/audio/"),
		strings.HasPrefix(path, "/emby/audio/"),
		strings.HasPrefix(path, "/livetv/"),
		strings.HasPrefix(path, "/emby/livetv/"):
		return true
	case strings.HasPrefix(path, "/items/"),
		strings.HasPrefix(path, "/emby/items/"):
		return strings.Contains(path, "/download") || strings.Contains(path, "/file")
	default:
		return false
	}
}

func upstreamTargetForRequest(r *http.Request, apiTarget, playbackTarget *url.URL) *url.URL {
	if playbackTarget != nil && isPlaybackRequest(r.URL.Path) {
		return playbackTarget
	}
	return apiTarget
}

func removeClientForwardingHeaders(header http.Header) {
	for name := range header {
		lowerName := strings.ToLower(name)
		if lowerName == "forwarded" || lowerName == "x-real-ip" || strings.HasPrefix(lowerName, "x-forwarded-") {
			delete(header, name)
		}
	}
}

func setTrustedForwardingHeaders(header http.Header, inbound *http.Request) {
	removeClientForwardingHeaders(header)
	if inbound == nil {
		return
	}
	if peerIP := remoteAddressIP(inbound.RemoteAddr); peerIP != nil {
		header.Set("X-Forwarded-For", peerIP.String())
		header.Set("X-Real-IP", peerIP.String())
	}
	if inbound.Host != "" {
		header.Set("X-Forwarded-Host", inbound.Host)
	}
	forwardedProto := "http"
	if inbound.TLS != nil {
		forwardedProto = "https"
	}
	header.Set("X-Forwarded-Proto", forwardedProto)
}

func prepareUpstreamHeaders(header http.Header, inbound *http.Request, profile UAProfile) {
	setTrustedForwardingHeaders(header, inbound)
	applyUAProfileHeaders(header, profile)
}

func prepareWebSocketUpstreamHeaders(inbound *http.Request, target *url.URL, profile UAProfile) http.Header {
	header := inbound.Header.Clone()
	for _, name := range []string{
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"Proxy-Connection",
		"TE",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
	} {
		header.Del(name)
	}
	header.Set("Connection", "Upgrade")
	header.Set("Upgrade", "websocket")
	header.Set("Host", target.Host)
	prepareUpstreamHeaders(header, inbound, profile)
	return header
}

func (pm *ProxyManager) handleWebSocket(w *statusWriter, r *http.Request, target *url.URL, profile UAProfile, inst *ProxyInstance, logIn, logOut *atomic.Int64) {
	key := r.Header.Get("Sec-WebSocket-Key")
	decodedKey, err := base64.StdEncoding.DecodeString(key)
	if r.Method != http.MethodGet || err != nil || len(decodedKey) != 16 || r.Header.Get("Sec-WebSocket-Version") != "13" {
		http.Error(w, "Invalid WebSocket upgrade", http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopShutdown := context.AfterFunc(pm.webSocketContext, cancel)
	defer stopShutdown()
	handshakeCtx, finishHandshake := context.WithTimeout(ctx, 10*time.Second)
	defer finishHandshake()
	dialer := &net.Dialer{}
	port := target.Port()
	if port == "" {
		port = "80"
		if target.Scheme == "https" {
			port = "443"
		}
	}
	host := net.JoinHostPort(target.Hostname(), port)
	var upstream net.Conn
	if target.Scheme == "https" {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: secureTLSConfig(target.Hostname())}
		upstream, err = tlsDialer.DialContext(handshakeCtx, "tcp", host)
	} else {
		upstream, err = dialer.DialContext(handshakeCtx, "tcp", host)
	}
	if err != nil {
		log.Printf("[WS] upstream dial: %v", err)
		http.Error(w, "Upstream WebSocket unavailable", http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	stopUpstream := context.AfterFunc(ctx, func() { _ = upstream.Close() })
	defer stopUpstream()
	deadline, _ := handshakeCtx.Deadline()
	if err := upstream.SetDeadline(deadline); err != nil {
		http.Error(w, "Upstream WebSocket unavailable", http.StatusBadGateway)
		return
	}

	upstreamReq := r.Clone(handshakeCtx)
	applyUpstreamURL(upstreamReq.URL, target)
	upstreamReq.RequestURI, upstreamReq.Host = "", target.Host
	upstreamReq.Body, upstreamReq.ContentLength, upstreamReq.TransferEncoding = nil, 0, nil
	upstreamReq.Header = prepareWebSocketUpstreamHeaders(r, target, profile)
	if err := upstreamReq.Write(upstream); err != nil {
		http.Error(w, "Upstream WebSocket unavailable", http.StatusBadGateway)
		return
	}
	// Limit the handshake header without discarding already-buffered frames.
	limited := &io.LimitedReader{R: upstream, N: 64 << 10}
	upstreamBuf := bufio.NewReader(limited)
	resp, err := http.ReadResponse(upstreamBuf, upstreamReq)
	if err != nil || !validWebSocketResponse(resp, key) {
		http.Error(w, "Invalid upstream WebSocket upgrade", http.StatusBadGateway)
		return
	}
	limited.N = 1<<63 - 1
	if err := upstream.SetDeadline(time.Time{}); err != nil {
		http.Error(w, "Upstream WebSocket unavailable", http.StatusBadGateway)
		return
	}

	client, clientBuf, err := w.Hijack()
	if err != nil {
		http.Error(w, "WebSocket upgrade unavailable", http.StatusInternalServerError)
		return
	}
	defer client.Close()
	stopClient := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stopClient()
	if err := client.SetDeadline(deadline); err != nil {
		return
	}
	// Only a verified switching-protocols response is sent after hijacking.
	resp.Header.Del("Content-Length")
	resp.Header.Del("Transfer-Encoding")
	if _, err := clientBuf.WriteString("HTTP/1.1 101 Switching Protocols\r\n"); err != nil {
		return
	}
	if err := resp.Header.Write(clientBuf); err != nil {
		return
	}
	if _, err := clientBuf.WriteString("\r\n"); err != nil {
		return
	}
	if err := clientBuf.Flush(); err != nil {
		return
	}
	w.status = http.StatusSwitchingProtocols
	if err := client.SetDeadline(time.Time{}); err != nil {
		return
	}
	finishHandshake()

	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(wsMeter{upstream, inst.addIn, logIn}, clientBuf)
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(wsMeter{client, inst.addOut, logOut}, upstreamBuf)
		done <- struct{}{}
	}()
	<-done
	_ = client.Close()
	_ = upstream.Close()
	<-done
}

func validWebSocketResponse(resp *http.Response, key string) bool {
	if resp == nil || resp.StatusCode != http.StatusSwitchingProtocols || !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") {
		return false
	}
	for _, value := range resp.Header.Values("Connection") {
		for token := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				digest := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) // #nosec G401 -- RFC 6455 signature, not a credential digest.
				return resp.Header.Get("Sec-WebSocket-Accept") == base64.StdEncoding.EncodeToString(digest[:])
			}
		}
	}
	return false
}

type wsMeter struct {
	io.Writer
	add   func(int64)
	local *atomic.Int64
}

func (w wsMeter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.add(int64(n))
	w.local.Add(int64(n))
	return n, err
}

func (pm *ProxyManager) buildSite(site Site, counters *siteTraffic) (*ProxyInstance, error) {
	target, err := normalizeTargetURL(site.TargetURL)
	if err != nil {
		return nil, fmt.Errorf("invalid target URL: %w", err)
	}
	var playbackTarget *url.URL
	if strings.TrimSpace(site.PlaybackTargetURL) != "" {
		playbackTarget, err = normalizeTargetURL(site.PlaybackTargetURL)
		if err != nil {
			return nil, fmt.Errorf("invalid playback target URL: %w", err)
		}
	}

	// Playback can follow only configured origins, including redirects back
	// to the main Emby origin. Artwork is restricted to the first origin.
	playbackHostsSet := make(map[string]bool)
	playbackHostsSet[redirectOrigin(target)] = true
	if playbackTarget != nil {
		playbackHostsSet[redirectOrigin(playbackTarget)] = true
	}
	var extraHosts []string
	if strings.TrimSpace(site.StreamHosts) != "" {
		if err := json.Unmarshal([]byte(site.StreamHosts), &extraHosts); err != nil {
			return nil, fmt.Errorf("invalid stream_hosts: %w", err)
		}
	}
	for _, raw := range extraHosts {
		parsed, err := normalizeTargetURL(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid stream host %q: %w", raw, err)
		}
		playbackHostsSet[redirectOrigin(parsed)] = true
		if playbackTarget == nil {
			playbackTarget = parsed
		}
	}
	if len(playbackHostsSet) > 0 {
		keys := make([]string, 0, len(playbackHostsSet))
		for k := range playbackHostsSet {
			keys = append(keys, k)
		}
		log.Printf("[%s] playback hosts registered: %v", site.Name, keys)
	}

	profile, err := resolveSiteUAProfile(site)
	if err != nil {
		return nil, fmt.Errorf("invalid UA profile: %w", err)
	}
	inst := &ProxyInstance{Site: site, startedAt: time.Now(), siteTraffic: counters}

	isRedirectMode := playbackTarget != nil && site.PlaybackMode == "redirect"
	proxyTransport := http.DefaultTransport.(*http.Transport).Clone()
	proxyTransport.TLSClientConfig = secureTLSConfig("")
	proxyTransport.ResponseHeaderTimeout = 30 * time.Second
	proxyTransport.MaxIdleConnsPerHost = 32

	proxy := &httputil.ReverseProxy{
		Transport: proxyTransport,
		Rewrite: func(proxyReq *httputil.ProxyRequest) {
			// The inbound request carries the raw request-line URI (RequestURI),
			// which is preserved by Clone. Clear it so transports rebuild the
			// request line from the rewritten URL: http.Transport would otherwise
			// send the stale URI, and http.Client.Do rejects non-empty RequestURI.
			proxyReq.Out.RequestURI = ""
			var upstream *url.URL
			if isRedirectMode {
				upstream = target
			} else {
				upstream = upstreamTargetForRequest(proxyReq.In, target, playbackTarget)
			}
			applyUpstreamURL(proxyReq.Out.URL, upstream)
			proxyReq.Out.Host = upstream.Host
			prepareUpstreamHeaders(proxyReq.Out.Header, proxyReq.In, profile)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			log.Printf("[%s] proxy error: %v", site.Name, err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadGateway)
			w.Write([]byte(`{"error":"upstream unavailable"}`))
		},
	}

	if isRedirectMode {
		proxy.Transport = &redirectTransport{transport: proxyTransport, origins: playbackHostsSet, profile: profile}
	}

	// Speed limit in bytes/sec (field is in Mbps, 0 = unlimited)
	speedLimitBytes := int64(site.SpeedLimit) * 125000 // Mbps -> bytes/sec

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inst.reqCount.Add(1)
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		// Per-request byte counters for access logs. Unlike the shared
		// inst.bytesIn/bytesOut counters, these are not reset by the periodic
		// DrainTraffic() traffic report, so long-lived requests (WebSocket
		// playback) report their true volume.
		var reqBytesIn, reqBytesOut atomic.Int64
		// Prefer real client IP from trusted proxies (X-Real-IP / X-Forwarded-For);
		// falls back to the peer address.
		clientIP := requestClientKey(r, pm.trustedProxyNetworks())
		defer func() {
			status := sw.status
			if status == 0 {
				status = http.StatusOK
			}
			pm.logAccess(AccessLogEntry{
				Timestamp: time.Now().Unix(),
				SiteID:    inst.Site.ID,
				ClientIP:  clientIP,
				Method:    r.Method,
				Path:      r.URL.Path,
				Status:    status,
				LatencyMs: time.Since(start).Milliseconds(),
				BytesIn:   reqBytesIn.Load(),
				BytesOut:  reqBytesOut.Load(),
			})
		}()

		if site.TrafficQuota > 0 {
			currentUsed := inst.total.Load()
			if currentUsed >= site.TrafficQuota {
				log.Printf("[%s] quota exceeded (%d/%d bytes), rejecting %s", site.Name, currentUsed, site.TrafficQuota, r.URL.Path)
				sw.Header().Set("Content-Type", "application/json")
				sw.WriteHeader(http.StatusForbidden)
				sw.Write([]byte(`{"error":"traffic quota exceeded"}`))
				return
			}
		}

		if isWebSocketUpgrade(r) {
			wsTarget := upstreamTargetForRequest(r, target, playbackTarget)
			if isRedirectMode {
				wsTarget = target
			}
			log.Printf("[%s] websocket -> %s %s", site.Name, wsTarget.Host, r.URL.Path)
			pm.handleWebSocket(sw, r, wsTarget, profile, inst, &reqBytesIn, &reqBytesOut)
			return
		}

		// Log upstream routing decision
		if playbackTarget != nil {
			chosen := upstreamTargetForRequest(r, target, playbackTarget)
			if isRedirectMode {
				chosen = target
			}
			if chosen == playbackTarget {
				log.Printf("[%s] playback -> %s %s", site.Name, chosen.Host, r.URL.Path)
			}
		}

		if r.Body != nil && r.Body != http.NoBody {
			r.Body = &meteredReader{ReadCloser: r.Body, read: inst.addIn, local: &reqBytesIn}
		}

		var rw http.ResponseWriter
		if speedLimitBytes > 0 {
			rw = &rateLimitedWriter{
				ResponseWriter: sw,
				ctx:            r.Context(),
				bytesPerSec:    speedLimitBytes,
				written:        inst.addOut,
				local:          &reqBytesOut,
				start:          time.Now(),
			}
		} else {
			rw = &meteredWriter{ResponseWriter: sw, written: inst.addOut, local: &reqBytesOut}
		}

		if isRedirectMode {
			r = r.WithContext(context.WithValue(r.Context(), redirectClassKey{}, classifyRedirect(r)))
		}
		proxy.ServeHTTP(rw, r)
	})

	inst.handler = handler

	if len(playbackHostsSet) > 0 {
		hosts := make([]string, 0, len(playbackHostsSet))
		for h := range playbackHostsSet {
			hosts = append(hosts, h)
		}
		log.Printf("[%s] proxy %s -> %s (playback hosts: %s, mode: %s, UA: %s)", site.Name, site.PathPrefix, site.TargetURL, strings.Join(hosts, ", "), site.PlaybackMode, site.UAMode)
	} else {
		log.Printf("[%s] proxy %s -> %s (UA: %s)", site.Name, site.PathPrefix, site.TargetURL, site.UAMode)
	}

	inst.closeIdleConnections = proxyTransport.CloseIdleConnections
	return inst, nil
}

// TryServe routes a Master request whose global prefix was already stripped.
func (pm *ProxyManager) TryServe(w http.ResponseWriter, r *http.Request) bool {
	return pm.tryServe(w, r, false)
}

func (pm *ProxyManager) IsRunning(id int64) bool {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	_, ok := pm.proxies[id]
	return ok
}

func (pm *ProxyManager) StartAllEnabled() (int, error) {
	sites, err := pm.database.ListSites()
	if err != nil {
		return 0, err
	}
	for _, s := range sites {
		if s.Enabled {
			if err := pm.StartSite(s); err != nil {
				log.Printf("[%s] failed to start: %v", s.Name, err)
			}
		}
	}
	return len(sites), nil
}

func (pm *ProxyManager) GetRunningCount() int {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	return len(pm.proxies)
}

func (pm *ProxyManager) GetSiteRuntime(id int64) (requests int64, startedAt time.Time, running bool) {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	inst, ok := pm.proxies[id]
	if !ok {
		return 0, time.Time{}, false
	}
	return inst.reqCount.Load(), inst.startedAt, true
}

// GetTotalRequests returns total request count across all proxies
func (pm *ProxyManager) GetTotalRequests() int64 {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	var total int64
	for _, inst := range pm.proxies {
		total += inst.reqCount.Load()
	}
	return total
}

// LiveSiteStat holds real-time counters for a running proxy instance.
type LiveSiteStat struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	BytesIn  int64  `json:"bytes_in"`
	BytesOut int64  `json:"bytes_out"`
	Requests int64  `json:"requests"`
	Running  bool   `json:"running"`
}

// GetLiveSiteStats returns a snapshot of counters for all running proxy instances.
func (pm *ProxyManager) GetLiveSiteStats() []LiveSiteStat {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	stats := make([]LiveSiteStat, 0, len(pm.proxies))
	for _, inst := range pm.proxies {
		stats = append(stats, LiveSiteStat{
			ID:       inst.Site.ID,
			Name:     inst.Site.Name,
			BytesIn:  inst.bytesIn.Load(),
			BytesOut: inst.bytesOut.Load(),
			Requests: inst.reqCount.Load(),
			Running:  true,
		})
	}
	return stats
}
