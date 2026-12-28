package auth

import (
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

func parseTrustedProxies(spec string) []netip.Prefix {
	trimmed := strings.TrimSpace(spec)
	if strings.EqualFold(trimmed, "none") || strings.EqualFold(trimmed, "off") || strings.EqualFold(trimmed, "false") {
		return nil
	}
	var out []netip.Prefix
	for _, part := range strings.Split(trimmed, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if p, err := netip.ParsePrefix(part); err == nil {
			out = append(out, p)
			continue
		}
		if addr, err := netip.ParseAddr(part); err == nil {
			out = append(out, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	return out
}

func parseRemoteIP(remoteAddr string) (netip.Addr, bool) {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func (a *Auth) ipInTrusted(addr netip.Addr) bool {
	for _, p := range a.trustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func (a *Auth) isTrustedProxy(remoteAddr string) bool {
	if len(a.trustedProxies) == 0 {
		return false
	}
	addr, ok := parseRemoteIP(remoteAddr)
	return ok && a.ipInTrusted(addr)
}

func (a *Auth) clientIP(r *http.Request) string {
	addr, ok := parseRemoteIP(r.RemoteAddr)
	if ok && a.ipInTrusted(addr) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				cand, err := netip.ParseAddr(strings.TrimSpace(parts[i]))
				if err != nil {
					continue
				}
				cand = cand.Unmap()
				if !a.ipInTrusted(cand) {
					return cand.String()
				}
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if cand, err := netip.ParseAddr(xri); err == nil {
				return cand.Unmap().String()
			}
		}
		if fwd := r.Header.Get("Forwarded"); fwd != "" {
			if cand, ok := parseRFC7239For(fwd, a.ipInTrusted); ok {
				return cand.String()
			}
		}
	}
	if ok {
		a.warnUntrustedProxy(r, addr)
		return addr.String()
	}
	return r.RemoteAddr
}

// warnUntrustedProxy logs once when a peer on a private network sends forwarding headers but is not
// trusted. That is the signature of a missing STASH_TRUSTED_PROXY entry (typically Docker), which makes
// every visitor share one rate limit and drops the Secure cookie flag.
func (a *Auth) warnUntrustedProxy(r *http.Request, peer netip.Addr) {
	if len(a.trustedProxies) == 0 || a.ipInTrusted(peer) || !(peer.IsPrivate() || peer.IsLoopback()) {
		return
	}
	if r.Header.Get("X-Forwarded-For") == "" && r.Header.Get("X-Forwarded-Proto") == "" && r.Header.Get("Forwarded") == "" {
		return
	}
	a.proxyWarn.Do(func() {
		log.Printf("ignoring forwarding headers from untrusted proxy %s; if this is your reverse proxy, add it to STASH_TRUSTED_PROXY", peer)
	})
}

func parseRFC7239For(hdr string, isTrusted func(netip.Addr) bool) (netip.Addr, bool) {
	entries := strings.Split(hdr, ",")
	for i := len(entries) - 1; i >= 0; i-- {
		for _, param := range strings.Split(entries[i], ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
			if !ok || !strings.EqualFold(k, "for") {
				continue
			}
			v = strings.Trim(strings.TrimSpace(v), `"`)
			if addr, ok := parseRemoteIP(v); ok && !isTrusted(addr) {
				return addr, true
			}
			vTrim := strings.TrimPrefix(strings.TrimSuffix(v, "]"), "[")
			if addr, err := netip.ParseAddr(vTrim); err == nil {
				addr = addr.Unmap()
				if !isTrusted(addr) {
					return addr, true
				}
			}
		}
	}
	return netip.Addr{}, false
}

// IsSecure reports whether r arrived over TLS directly or via a trusted HTTPS reverse proxy.
func (a *Auth) IsSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !a.isTrustedProxy(r.RemoteAddr) {
		return false
	}
	if strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return true
	}
	for _, param := range strings.Split(r.Header.Get("Forwarded"), ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(param), "=")
		if ok && strings.EqualFold(k, "proto") && strings.EqualFold(strings.Trim(v, `"`), "https") {
			return true
		}
	}
	return false
}

// SessionLabel builds a human-readable browser/OS/IP description for r.
func (a *Auth) SessionLabel(r *http.Request) string {
	return summarizeSessionLabel(r.UserAgent(), a.clientIP(r))
}

func summarizeSessionLabel(ua, ip string) string {
	browser := "Browser"
	switch {
	case strings.Contains(ua, "Edg/"):
		browser = "Edge"
	case strings.Contains(ua, "Firefox/"):
		browser = "Firefox"
	case strings.Contains(ua, "Chrome/") && !strings.Contains(ua, "Edg/"):
		browser = "Chrome"
	case strings.Contains(ua, "Safari/") && !strings.Contains(ua, "Chrome/"):
		browser = "Safari"
	case strings.Contains(ua, "curl/"):
		browser = "curl"
	}
	plat := ""
	switch {
	case strings.Contains(ua, "Android"):
		plat = "Android"
	case strings.Contains(ua, "iPhone") || strings.Contains(ua, "iPad"):
		plat = "iOS"
	case strings.Contains(ua, "Windows"):
		plat = "Windows"
	case strings.Contains(ua, "Mac OS X") || strings.Contains(ua, "Macintosh"):
		plat = "macOS"
	case strings.Contains(ua, "Linux"):
		plat = "Linux"
	}
	who := browser
	if plat != "" {
		who += " on " + plat
	}
	if ip != "" {
		return who + " · " + ip
	}
	return who
}
