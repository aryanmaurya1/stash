// Package auth manages Stash authentication, revocable server-side session cookies,
// per-IP login rate limiting, fail-closed CSRF validation, and trusted proxy headers.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"stash/internal/crypto"
)

const (
	// CookieName is the HTTP cookie storing the opaque session token.
	CookieName = "stash_session"
	// MaxFailCount is the maximum failed login attempts per IP within failWindow before throttling.
	MaxFailCount  = 10
	sessionTTL    = 7 * 24 * time.Hour
	failWindow    = 15 * time.Minute
	maxTrackedIPs = 10000
)

// SessionStore persists and validates hashed session tokens.
type SessionStore interface {
	CreateSession(idHash, user string, exp time.Time) error
	ValidSession(idHash, user string) bool
	DeleteSession(idHash string) error
}

// SessionMetaStore optionally records human-readable device/IP metadata on login.
type SessionMetaStore interface {
	CreateSessionWithMeta(idHash, user, label string, exp time.Time) error
}

// Auth handles login/logout, session cookies, CSRF origin verification, and rate limiting.
type Auth struct {
	user           string
	pwHash         string
	macKey         []byte
	sessions       SessionStore
	trustedProxies []netip.Prefix
	mu             sync.Mutex
	fails          map[string][]time.Time
}

// New creates an Auth manager for a single user with the given PBKDF2 password hash and HMAC key.
func New(user, pwHash string, macKey []byte, sessions SessionStore, trustedProxySpec string) *Auth {
	return &Auth{
		user:           user,
		pwHash:         pwHash,
		macKey:         macKey,
		sessions:       sessions,
		trustedProxies: parseTrustedProxies(trustedProxySpec),
		fails:          map[string][]time.Time{},
	}
}

// User returns the configured login username.
func (a *Auth) User() string {
	return a.user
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

// CurrentSessionHash returns the HMAC hash of the active session cookie, or "" if unauthenticated.
func (a *Auth) CurrentSessionHash(r *http.Request) string {
	c, err := r.Cookie(CookieName)
	if err != nil || c.Value == "" {
		return ""
	}
	h := a.hashToken(c.Value)
	if a.sessions != nil && a.sessions.ValidSession(h, a.user) {
		return h
	}
	return ""
}

func (a *Auth) setCookie(w http.ResponseWriter, r *http.Request, val string, exp time.Time, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: val, Path: "/", Expires: exp, MaxAge: maxAge,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: a.IsSecure(r),
	})
}

// LoggedIn reports whether r carries a valid, non-expired session cookie.
func (a *Auth) LoggedIn(r *http.Request) bool {
	c, err := r.Cookie(CookieName)
	return err == nil && a.valid(c.Value)
}

// Require wraps a handler, requiring a valid logged-in session cookie, redirecting
// unauthenticated browser GETs to /login, and rejecting cross-origin mutations.
func (a *Auth) Require(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.LoggedIn(r) {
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

// RequireShareTarget authenticates PWA Web Share Target POST navigations initiated by the OS
// share sheet (Sec-Fetch-Site: none, Sec-Fetch-Mode: navigate) or same-origin submissions.
func (a *Auth) RequireShareTarget(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.LoggedIn(r) {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		sfs := r.Header.Get("Sec-Fetch-Site")
		sfm := r.Header.Get("Sec-Fetch-Mode")
		osShare := sfs == "none" && (sfm == "navigate" || sfm == "")
		if !osShare && !a.sameOrigin(r) {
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
	if a.IsSecure(r) {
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
	return len(keep) >= MaxFailCount
}

func (a *Auth) fail(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if len(a.fails) >= maxTrackedIPs {
		a.pruneLocked(now.Add(-failWindow))
		if len(a.fails) >= maxTrackedIPs {
			for k := range a.fails {
				delete(a.fails, k)
				break
			}
		}
	}
	a.fails[ip] = append(a.fails[ip], now)
}

// Login verifies credentials, enforces per-IP rate limiting, persists a session, and sets the cookie.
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
	okPw := crypto.VerifyPassword(p, a.pwHash)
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
		idHash := a.hashToken(tok)
		label := summarizeSessionLabel(r.UserAgent(), ip)
		var serr error
		if ms, ok := a.sessions.(SessionMetaStore); ok {
			serr = ms.CreateSessionWithMeta(idHash, a.user, label, exp)
		} else {
			serr = a.sessions.CreateSession(idHash, a.user, exp)
		}
		if serr != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	a.setCookie(w, r, tok, exp, int(sessionTTL.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// Logout revokes the server-side session, expires the cookie, and redirects to /login.
func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" && a.sessions != nil {
		_ = a.sessions.DeleteSession(a.hashToken(c.Value))
	}
	a.setCookie(w, r, "", time.Unix(0, 0), -1)
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
