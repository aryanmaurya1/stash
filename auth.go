package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	cookieName = "stash_session"
	sessionTTL = 7 * 24 * time.Hour
)

type Auth struct {
	user   string
	pwHash string
	macKey []byte
	mu     sync.Mutex
	fails  map[string][]time.Time
}

func NewAuth(user, pwHash string, macKey []byte) *Auth {
	return &Auth{user: user, pwHash: pwHash, macKey: macKey, fails: map[string][]time.Time{}}
}

func (a *Auth) sign(msg string) string {
	m := hmac.New(sha256.New, a.macKey)
	m.Write([]byte(msg))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (a *Auth) token(user string, exp time.Time) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(user)) + "." + strconv.FormatInt(exp.Unix(), 10)
	return payload + "." + a.sign(payload)
}

func (a *Auth) valid(tok string) bool {
	p := strings.Split(tok, ".")
	if len(p) != 3 {
		return false
	}
	payload := p[0] + "." + p[1]
	if subtle.ConstantTimeCompare([]byte(a.sign(payload)), []byte(p[2])) != 1 {
		return false
	}
	exp, err := strconv.ParseInt(p[1], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return false
	}
	u, err := base64.RawURLEncoding.DecodeString(p[0])
	return err == nil && string(u) == a.user
}

func isSecure(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (a *Auth) setCookie(w http.ResponseWriter, r *http.Request, val string, exp time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: val, Path: "/", Expires: exp,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: isSecure(r),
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
		if !sameOrigin(r) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func sameOrigin(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" && s != "none" {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || u.Host != r.Host {
			return false
		}
	}
	return true
}

func (a *Auth) throttled(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	cut := time.Now().Add(-15 * time.Minute)
	var keep []time.Time
	for _, t := range a.fails[ip] {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	a.fails[ip] = keep
	return len(keep) >= 10
}

func (a *Auth) fail(ip string) {
	a.mu.Lock()
	a.fails[ip] = append(a.fails[ip], time.Now())
	a.mu.Unlock()
}

func (a *Auth) Login(w http.ResponseWriter, r *http.Request, render func(msg string)) {
	if !sameOrigin(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ip := r.RemoteAddr
	if i := strings.LastIndex(ip, ":"); i >= 0 {
		ip = ip[:i]
	}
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
	exp := time.Now().Add(sessionTTL)
	a.setCookie(w, r, a.token(a.user, exp), exp)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	a.setCookie(w, r, "", time.Unix(0, 0))
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

var _ = fmt.Sprint
