package middleware

import (
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"
)

// SameOriginGuard blocks cross-site requests that try to change something.
//
// Every request the panel's own pages send carries the X-Requested-With
// header, which a foreign web page cannot add without a CORS preflight the
// panel never answers. When the browser sends an Origin header it must also
// name this panel's own host. The xui/API/ routes keep working for scripts
// that do not send the header, but are still refused from another origin.
func SameOriginGuard(basePath string) gin.HandlerFunc {
	apiPrefix := basePath + "xui/API/"
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			c.Next()
			return
		}
		if origin := c.GetHeader("Origin"); origin != "" && !sameHost(origin, requestHost(c)) {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if !strings.HasPrefix(c.Request.URL.Path, apiPrefix) && c.GetHeader("X-Requested-With") != "XMLHttpRequest" {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		c.Next()
	}
}

// requestHost is the host the browser used. Forwarded headers count only
// when the request comes from a reverse proxy on this machine.
func requestHost(c *gin.Context) string {
	host := c.Request.Host
	if fh := c.GetHeader("X-Forwarded-Host"); fh != "" {
		if ip, _, err := net.SplitHostPort(c.Request.RemoteAddr); err == nil {
			if p := net.ParseIP(ip); p != nil && p.IsLoopback() {
				host = strings.TrimSpace(strings.Split(fh, ",")[0])
			}
		}
	}
	return host
}

func sameHost(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(stripPort(u.Host), stripPort(host)) && portOf(u) == portOfHost(host, u.Scheme)
}

func stripPort(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return strings.Trim(h, "[]")
}

func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func portOfHost(h, scheme string) string {
	if _, p, err := net.SplitHostPort(h); err == nil && p != "" {
		return p
	}
	if scheme == "https" {
		return "443"
	}
	return "80"
}
