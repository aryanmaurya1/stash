// Package auth manages Stash authentication, revocable server-side session cookies,
// per-client rate limiting of logins and share links, fail-closed CSRF validation, and trusted proxy headers.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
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
	MaxFailCount = 10
	// MaxShareMissCount is the maximum unknown share tokens one client may try within failWindow.
	MaxShareMissCount = 60
	sessionTTL        = 7 * 24 * time.Hour
	failWindow        = 15 * time.Minute
	maxTrackedIPs     = 10000
)

// TooManyAttempts is the message returned to rate-limited clients.
const TooManyAttempts = "Too many attempts. Try again later."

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
	logins         *limiter
	shareMisses    *limiter
	proxyWarn      sync.Once
}

// New creates an Auth manager for a single user with the given PBKDF2 password hash and HMAC key.
func New(user, pwHash string, macKey []byte, sessions SessionStore, trustedProxySpec string) *Auth {
	return &Auth{
		user:           user,
		pwHash:         pwHash,
		macKey:         macKey,
		sessions:       sessions,
		trustedProxies: parseTrustedProxies(trustedProxySpec),
		logins:         newLimiter(MaxFailCount, failWindow),
		shareMisses:    newLimiter(MaxShareMissCount, failWindow),
	}
}

// CredentialTag returns a keyed fingerprint of the configured username and password hash. It changes
// whenever either does, letting the store drop sessions opened with the previous credentials.
func (a *Auth) CredentialTag() string {
	return a.hashToken("credential\x00" + a.user + "\x00" + a.pwHash)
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
// The same requests go to signedOut when there is no session, instead of losing what was shared.
func (a *Auth) RequireShareTarget(next, signedOut http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sfs := r.Header.Get("Sec-Fetch-Site")
		sfm := r.Header.Get("Sec-Fetch-Mode")
		osShare := sfs == "none" && (sfm == "navigate" || sfm == "")
		allowed := osShare || a.sameOrigin(r)
		switch loggedIn := a.LoggedIn(r); {
		case loggedIn && allowed:
			next(w, r)
		case loggedIn:
			http.Error(w, "forbidden", http.StatusForbidden)
		case allowed:
			signedOut(w, r)
		default:
			http.Redirect(w, r, "/login", http.StatusSeeOther)
		}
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

// SameOrigin reports whether r is a safe read or a same-origin mutation.
func (a *Auth) SameOrigin(r *http.Request) bool {
	return a.sameOrigin(r)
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

// ReserveShareLookup counts a share token lookup against the caller's allowance and reports whether it
// may proceed. Call found once the token turns out to exist, so only wrong guesses use up the allowance.
func (a *Auth) ReserveShareLookup(r *http.Request) (found func(), ok bool) {
	key := limiterKey(a.clientIP(r))
	slot, ok := a.shareMisses.reserve(key)
	return func() { a.shareMisses.refund(key, slot) }, ok
}

// RequireAPI wraps a JSON API handler, requiring a valid session cookie and rejecting cross-origin mutations.
func (a *Auth) RequireAPI(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.LoggedIn(r) {
			writeAuthJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if !a.sameOrigin(r) {
			writeAuthJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		next(w, r)
	}
}

func writeAuthJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// Authenticate verifies credentials, enforces per-IP rate limiting, persists a session, and sets the session cookie.
func (a *Auth) Authenticate(w http.ResponseWriter, r *http.Request, username, password string) (int, string) {
	if !a.sameOrigin(r) {
		return http.StatusForbidden, "forbidden"
	}
	ip := a.clientIP(r)
	// Count the attempt before the slow password check so parallel guesses cannot race the limit.
	key := limiterKey(ip)
	slot, ok := a.logins.reserve(key)
	if !ok {
		return http.StatusTooManyRequests, TooManyAttempts
	}
	okPw := crypto.VerifyPassword(password, a.pwHash)
	okUser := subtle.ConstantTimeCompare([]byte(username), []byte(a.user)) == 1
	if !okPw || !okUser {
		return http.StatusUnauthorized, "Invalid username or password."
	}
	a.logins.refund(key, slot)
	tok, err := newSessionToken()
	if err != nil {
		return http.StatusInternalServerError, "internal error"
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
			return http.StatusInternalServerError, "internal error"
		}
	}
	a.setCookie(w, r, tok, exp, int(sessionTTL.Seconds()))
	return http.StatusOK, ""
}

// ClearSession revokes the server-side session and expires the session cookie without redirecting.
func (a *Auth) ClearSession(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(CookieName); err == nil && c.Value != "" && a.sessions != nil {
		_ = a.sessions.DeleteSession(a.hashToken(c.Value))
	}
	a.setCookie(w, r, "", time.Unix(0, 0), -1)
}

// Login verifies form credentials, sets the session cookie, and redirects to /.
func (a *Auth) Login(w http.ResponseWriter, r *http.Request, onFail func(status int, msg string)) {
	status, msg := a.Authenticate(w, r, r.FormValue("username"), r.FormValue("password"))
	if status != http.StatusOK {
		if status == http.StatusForbidden || status == http.StatusInternalServerError {
			http.Error(w, msg, status)
			return
		}
		onFail(status, msg)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// Logout revokes the server-side session, expires the cookie, and redirects to /.
func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	a.ClearSession(w, r)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
