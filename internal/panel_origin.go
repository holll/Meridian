package internal

import (
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

type panelAuthority struct {
	host string
	port string
}

func parsePanelAuthority(value string) (panelAuthority, error) {
	invalid := fmt.Errorf("expected a DNS name or IP with an optional port")
	if value == "" || strings.ContainsAny(value, "/\\?#@%") || strings.HasSuffix(value, ":") {
		return panelAuthority{}, invalid
	}
	u, err := url.Parse("http://" + value)
	if err != nil || u.Host != value || u.User != nil {
		return panelAuthority{}, invalid
	}
	host := strings.ToLower(u.Hostname())
	if ip, err := netip.ParseAddr(host); err == nil {
		if ip.Is6() != strings.HasPrefix(value, "[") {
			return panelAuthority{}, invalid
		}
		host = ip.String()
	} else if !validPanelDNSName(host) || strings.ContainsAny(value, "[]") {
		return panelAuthority{}, invalid
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return panelAuthority{}, invalid
		}
		port = strconv.FormatUint(n, 10)
	}
	return panelAuthority{host: host, port: port}, nil
}

func validPanelDNSName(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return true
}

func (a panelAuthority) loopback() bool {
	if a.host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(a.host)
	return err == nil && ip.Unmap().IsLoopback()
}

func (a panelAuthority) effectivePort(scheme string) string {
	if a.port != "" {
		return a.port
	}
	if scheme == "https" {
		return "443"
	}
	return "80"
}

func (a panelAuthority) origin(scheme string) string {
	host := a.host
	if strings.ContainsRune(host, ':') {
		host = "[" + host + "]"
	}
	if a.port != "" && a.port != (panelAuthority{}).effectivePort(scheme) {
		host += ":" + a.port
	}
	return scheme + "://" + host
}

func parsePanelOrigin(value string, allowRootPath bool) (string, panelAuthority, error) {
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil ||
		u.Opaque != "" || strings.ContainsAny(value, "?#") || (u.EscapedPath() != "" && !(allowRootPath && u.EscapedPath() == "/")) {
		return "", panelAuthority{}, fmt.Errorf("expected an HTTP or HTTPS origin without credentials, path, query, or fragment")
	}
	authority, err := parsePanelAuthority(u.Host)
	return u.Scheme, authority, err
}

type panelOriginPolicy struct {
	authority   panelAuthority
	mediaOrigin string
}

func newPanelOriginPolicy(panelHost, mediaOrigin string) (panelOriginPolicy, error) {
	var policy panelOriginPolicy
	if panelHost = strings.TrimSpace(panelHost); panelHost != "" {
		authority, err := parsePanelAuthority(panelHost)
		if err != nil {
			return policy, fmt.Errorf("invalid PANEL_HOST: %w", err)
		}
		policy.authority = authority
	}
	if mediaOrigin = strings.TrimSpace(mediaOrigin); mediaOrigin != "" {
		scheme, authority, err := parsePanelOrigin(mediaOrigin, true)
		if err != nil {
			return policy, fmt.Errorf("invalid MEDIA_ORIGIN: %w", err)
		}
		if authority.host == policy.authority.host || (policy.authority.host == "" && authority.loopback()) {
			return policy, fmt.Errorf("MEDIA_ORIGIN must use a different hostname from the management panel")
		}
		policy.mediaOrigin = authority.origin(scheme)
	}
	return policy, nil
}

// ValidatePanelEnvironment checks the panel and media origin settings at startup.
func ValidatePanelEnvironment() error {
	_, err := newPanelOriginPolicy(os.Getenv("PANEL_HOST"), os.Getenv("MEDIA_ORIGIN"))
	return err
}

func panelRequestScheme(r *http.Request, a *App) string {
	if r.TLS != nil {
		return "https"
	}
	if isTrustedProxy(remoteAddressIP(r.RemoteAddr), a.TrustedProxies) {
		// Only an explicitly trusted immediate peer can supply a single scheme.
		// The proxy must overwrite the client header, not forward or append it.
		values := r.Header.Values("X-Forwarded-Proto")
		if len(values) == 1 && values[0] == "https" {
			return "https"
		}
	}
	return "http"
}

func (p panelOriginPolicy) requestOrigin(r *http.Request, a *App) (string, bool) {
	authority, err := parsePanelAuthority(r.Host)
	if err != nil {
		return "", false
	}
	scheme := panelRequestScheme(r, a)
	if p.authority.host == "" {
		// Never infer the management host from the first request or a proxy header.
		if !authority.loopback() || !remoteAddressIP(r.RemoteAddr).IsLoopback() {
			return "", false
		}
	} else if authority.host != p.authority.host || authority.effectivePort(scheme) != p.authority.effectivePort(scheme) {
		return "", false
	}
	return authority.origin(scheme), true
}

const panelOriginKey = "meridian-panel-origin"
const mediaOriginKey = "meridian-media-origin"

func (p panelOriginPolicy) middleware(a *App) gin.HandlerFunc {
	return func(c *gin.Context) {
		expectedOrigin, ok := p.requestOrigin(c.Request, a)
		if !ok {
			c.Next()
			return
		}
		c.Set(panelOriginKey, expectedOrigin)
		c.Set(mediaOriginKey, p.mediaOrigin)
		c.Writer.Header().Add("Vary", "Origin")
		if origins := c.Request.Header.Values("Origin"); len(origins) != 0 {
			if len(origins) != 1 {
				c.AbortWithStatus(http.StatusForbidden)
				return
			}
			scheme, authority, err := parsePanelOrigin(origins[0], false)
			if err != nil || authority.origin(scheme) != expectedOrigin {
				c.AbortWithStatus(http.StatusForbidden)
				return
			}
			c.Header("Access-Control-Allow-Origin", origins[0])
		}
		c.Header("Access-Control-Allow-Methods", "GET,POST,PUT,DELETE,OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Content-Type,Authorization")
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

func panelOnly(c *gin.Context) {
	if c.GetString(panelOriginKey) == "" {
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	c.Next()
}
