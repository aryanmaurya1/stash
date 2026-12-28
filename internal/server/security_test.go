package server

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"stash/internal/auth"
	"stash/internal/crypto"
	"stash/web"
)

// inParallel runs f n times at once and returns how many calls reported true.
func inParallel(n int, f func(i int) bool) int {
	var wg sync.WaitGroup
	var mu sync.Mutex
	hits := 0
	start := make(chan struct{})
	for i := range n {
		wg.Go(func() {
			<-start
			if f(i) {
				mu.Lock()
				hits++
				mu.Unlock()
			}
		})
	}
	close(start)
	wg.Wait()
	return hits
}

func TestLoginLimitHoldsUnderParallelGuesses(t *testing.T) {
	a, _ := testAppWithProxy(t, "127.0.0.1")
	srv := a.Routes()
	attempt := func(ip, pw string) int {
		r := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"username":"admin","password":"`+pw+`"}`))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("X-Forwarded-For", ip)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w.Code
	}
	// Successful logins never use up the allowance.
	for range auth.MaxFailCount + 2 {
		if code := attempt("203.0.113.5", "pw"); code != 200 {
			t.Fatalf("correct password refused: %d", code)
		}
	}
	checked := inParallel(100, func(i int) bool {
		return attempt(fmt.Sprintf("2001:db8:5::%x", i+1), "wrong") == http.StatusUnauthorized
	})
	if checked != auth.MaxFailCount {
		t.Fatalf("%d parallel guesses reached the password check, want %d", checked, auth.MaxFailCount)
	}
	if code := attempt("203.0.113.5", "pw"); code != 200 {
		t.Fatalf("other clients were locked out: %d", code)
	}
}

func TestChangingCredentialsSignsOutSessions(t *testing.T) {
	dir := t.TempDir()
	const secret = "0123456789abcdef-secret"
	open := func(user, pw string) *App {
		t.Helper()
		h, err := crypto.HashConfiguredPassword(pw, secret)
		if err != nil {
			t.Fatal(err)
		}
		a, err := Open(dir, user, h, secret, 1<<20, "", web.Assets)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	status := func(a *App, c *http.Cookie) int {
		w := do(a.Routes(), c, "GET", "/api/auth/me", nil, "")
		_, _ = io.Copy(io.Discard, w.Body)
		return w.Code
	}

	a := open("admin", "pw")
	c := login(t, a.Routes())
	a.Close()

	a = open("admin", "pw")
	if code := status(a, c); code != 200 {
		t.Fatalf("plain restart signed the user out: %d", code)
	}
	a.Close()

	a = open("admin", "new-password")
	if code := status(a, c); code != http.StatusUnauthorized {
		t.Fatalf("old session still works after a password change: %d", code)
	}
	a.Close()

	// Changing it back must not revive the old session.
	a = open("admin", "pw")
	defer a.Close()
	if code := status(a, c); code != http.StatusUnauthorized {
		t.Fatalf("old session came back: %d", code)
	}
}
