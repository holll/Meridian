package internal

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	maxPlaybackRedirects   = 5
	playbackRedirectBudget = 30 * time.Second
)

type redirectClass uint8

const (
	noRedirect redirectClass = iota
	playbackRedirect
	artworkRedirect
)

type redirectClassKey struct{}

func classifyRedirect(r *http.Request) redirectClass {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return noRedirect
	}
	path := strings.ToLower(r.URL.Path)
	path = "/" + strings.TrimPrefix(strings.TrimPrefix(path, "/emby/"), "/")
	_, tail, hasImage := strings.Cut(path, "/images/")
	if hasImage && tail != "" {
		for _, base := range []string{"/items/", "/users/", "/artists/", "/genres/", "/studios/", "/persons/"} {
			if strings.HasPrefix(path, base) {
				return artworkRedirect
			}
		}
	}
	if isPlaybackRequest(r.URL.Path) {
		return playbackRedirect
	}
	return noRedirect
}

func redirectOrigin(target *url.URL) string {
	if target == nil || target.User != nil || target.Opaque != "" {
		return ""
	}
	scheme := strings.ToLower(target.Scheme)
	host := target.Hostname()
	if address, zone, scoped := strings.Cut(host, "%"); scoped {
		// IPv6 interface names are case-sensitive, unlike DNS names.
		host = strings.ToLower(address) + "%" + zone
	} else {
		host = strings.ToLower(host)
	}
	if host == "" || (scheme != "http" && scheme != "https") {
		return ""
	}
	port := target.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	} else {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return ""
		}
		port = strconv.Itoa(n)
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

// redirectTransport checks each hop before sending it. The header discovery
// timer is stopped on the last response, so it never limits playback duration.
// The response body still observes the original request's cancellation.
type redirectTransport struct {
	transport http.RoundTripper
	origins   map[string]bool
	profile   UAProfile
}

func (t *redirectTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	class, _ := req.Context().Value(redirectClassKey{}).(redirectClass)
	if class == noRedirect || (req.Body != nil && req.Body != http.NoBody) {
		return t.transport.RoundTrip(req)
	}

	ctx, cancel := context.WithCancel(req.Context())
	timer := time.AfterFunc(playbackRedirectBudget, cancel)
	origin := redirectOrigin(req.URL)
	current := req.Clone(ctx)
	for hops := 0; ; hops++ {
		resp, err := t.transport.RoundTrip(current) // #nosec G704 -- configured initial target and exact per-hop allowlist.
		if err != nil {
			timer.Stop()
			cancel()
			return nil, err
		}
		next := t.next(resp, current, origin, class, hops)
		if next == nil {
			timer.Stop()
			resp.Body = &redirectBody{ReadCloser: resp.Body, cancel: cancel}
			return resp, nil
		}
		_ = resp.Body.Close()
		current = next
	}
}

func (t *redirectTransport) next(resp *http.Response, current *http.Request, origin string, class redirectClass, hops int) *http.Request {
	if hops >= maxPlaybackRedirects {
		return nil
	}
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return nil
	}
	location := resp.Header.Values("Location")
	if len(location) != 1 || location[0] == "" {
		return nil
	}
	u, err := current.URL.Parse(location[0])
	if err != nil || (current.URL.Scheme == "https" && u.Scheme != "https") {
		return nil
	}
	key := redirectOrigin(u)
	if key == "" || (class == artworkRedirect && key != origin) || (class == playbackRedirect && !t.origins[key]) {
		return nil
	}

	next := current.Clone(current.Context())
	next.URL, next.Host = u, u.Host
	if key != redirectOrigin(current.URL) {
		// Preserve media negotiation/ranges, but never forward credentials
		// or arbitrary custom headers to a different origin.
		next.Header = make(http.Header)
		for _, name := range []string{"Accept", "Accept-Encoding", "Accept-Language", "Range", "If-Range", "User-Agent"} {
			for _, value := range current.Header.Values(name) {
				next.Header.Add(name, value)
			}
		}
	}
	applyUAProfileHeaders(next.Header, t.profile)
	return next
}

type redirectBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *redirectBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}
