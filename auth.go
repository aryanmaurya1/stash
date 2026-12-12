package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	cookieName    = "stash_session"
	sessionTTL    = 7 * 24 * time.Hour
	failWindow    = 15 * time.Minute
	maxFailCount  = 10
	maxTrackedIPs = 10000
)

type SessionStore interface {
	CreateSession(idHash, user string, exp time.Time) error
	ValidSession(idHash, user string) bool
	DeleteSession(idHash string) error
}

type Auth struct {
	user           string
	pwHash         string
	macKey         []byte
	sessions       SessionStore
	trustedProxies []netip.Prefix
	mu             sync.Mutex
	fails          map[string][]time.Time
}

func parseTrustedProxies(spec string) []netip.Prefix {
	var out []netip.Prefix
	for _, part := range strings.Split(spec, ",") {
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

func NewAuth(user, pwHash string, macKey []byte, sessions SessionStore, trustedProxySpec string) *Auth {
	return &Auth{
		user:           user,
		pwHash:         pwHash,
		macKey:         macKey,
		sessions:       sessions,
		trustedProxies: parseTrustedProxies(trustedProxySpec),
		fails:          map[string][]time.Time{},
	}
}

func (a *Auth) hashToken(tok string) string {
	m := hmac.New(sha256.New, a.macKey)
	m.Write([]byte(tok))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func newSessionToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (a *Auth) valid(tok string) bool {
	if tok == "" || a.sessions == nil {
		return false
	}
	return a.sessions.ValidSession(a.hashToken(tok), a.user)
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
	}
	if ok {
		return addr.String()
	}
	return r.RemoteAddr
}

func (a *Auth) isSecure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return a.isTrustedProxy(r.RemoteAddr) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (a *Auth) setCookie(w http.ResponseWriter, r *http.Request, val string, exp time.Time, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: val, Path: "/", Expires: exp, MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: a.isSecure(r),
	})
}

func (a *Auth) loggedIn(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	return err == nil && a.valid(c.Value)
}

// Require wraps a handler, redirecting unauthenticated users to /login and
// rejecting cross-site state-changing requests.
func (a *Auth) Require(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.loggedIn(r) {
			if r.Method == http.MethodGet && r.Header.Get("X-Requested-With") == "" {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
			} else {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
			}
			return
		}
		if !a.sameOrigin(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func (a *Auth) matchOriginURL(raw string, r *http.Request) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
		return false
	}
	wantScheme := "http"
	if a.isSecure(r) {
		wantScheme = "https"
	}
	return strings.EqualFold(u.Scheme, wantScheme)
}

func (a *Auth) sameOrigin(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" {
		return s == "same-origin"
	}
	if o := r.Header.Get("Origin"); o != "" {
		return a.matchOriginURL(o, r)
	}
	if ref := r.Header.Get("Referer"); ref != "" {
		return a.matchOriginURL(ref, r)
	}
	// Fail closed when neither Sec-Fetch-Site, Origin, nor Referer is present.
	return false
}

func (a *Auth) pruneLocked(cut time.Time) {
	for ip, times := range a.fails {
		var keep []time.Time
		for _, t := range times {
			if t.After(cut) {
				keep = append(keep, t)
			}
		}
		if len(keep) == 0 {
			delete(a.fails, ip)
		} else {
			a.fails[ip] = keep
		}
	}
}

func (a *Auth) throttled(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	cut := time.Now().Add(-failWindow)
	var keep []time.Time
	for _, t := range a.fails[ip] {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(a.fails, ip)
		return false
	}
	a.fails[ip] = keep
	return len(keep) >= maxFailCount
}

func (a *Auth) fail(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if len(a.fails) >= maxTrackedIPs {
		a.pruneLocked(now.Add(-failWindow))
		if len(a.fails) >= maxTrackedIPs {
			// Evict an arbitrary entry to keep memory strictly bounded.
			for k := range a.fails {
				delete(a.fails, k)
				break
			}
		}
	}
	a.fails[ip] = append(a.fails[ip], now)
}

func (a *Auth) Login(w http.ResponseWriter, r *http.Request, render func(msg string)) {
	if !a.sameOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ip := a.clientIP(r)
	if a.throttled(ip) {
		w.WriteHeader(http.StatusTooManyRequests)
		render("Too many attempts. Try again later.")
		return
	}
	u, p := r.FormValue("username"), r.FormValue("password")
	// always verify the hash to keep timing uniform
	okPw := verifyPassword(p, a.pwHash)
	okUser := subtle.ConstantTimeCompare([]byte(u), []byte(a.user)) == 1
	if !okPw || !okUser {
		a.fail(ip)
		w.WriteHeader(http.StatusUnauthorized)
		render("Invalid username or password.")
		return
	}
	tok, err := newSessionToken()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	exp := time.Now().Add(sessionTTL)
	if a.sessions != nil {
		if err := a.sessions.CreateSession(a.hashToken(tok), a.user, exp); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	a.setCookie(w, r, tok, exp, int(sessionTTL.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil && c.Value != "" && a.sessions != nil {
		_ = a.sessions.DeleteSession(a.hashToken(c.Value))
	}
	a.setCookie(w, r, "", time.Unix(0, 0), -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
