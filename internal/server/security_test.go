package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"stash/internal/auth"
	"stash/internal/crypto"
	"stash/internal/store"
	"stash/web"
)

const burnText = "BURN-ONCE-PAYLOAD"

func addBurnText(t *testing.T, a *App) int64 {
	t.Helper()
	id, err := a.Store().AddTextOpts(store.TypeSecret, "once", burnText, store.ItemOpts{BurnAfterRead: true})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func addFile(t *testing.T, a *App, body string, burn bool) int64 {
	t.Helper()
	id, err := a.Store().AddFileOpts("f", "f.bin", strings.NewReader(body), store.ItemOpts{BurnAfterRead: burn})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func addShare(t *testing.T, a *App, id int64, maxViews int) string {
	t.Helper()
	tok, _, err := a.Store().CreateShare(id, time.Hour, maxViews)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func exists(a *App, id int64) bool {
	_, err := a.Store().Get(id)
	return err == nil
}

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

// droppedConn is a client that disconnects after limit bytes, optionally running onWrite first.
type droppedConn struct {
	*httptest.ResponseRecorder
	limit   int
	onWrite func()
}

func (d *droppedConn) Write(p []byte) (int, error) {
	if d.onWrite != nil {
		f := d.onWrite
		d.onWrite = nil
		f()
	}
	if d.Body.Len()+len(p) > d.limit {
		return 0, errors.New("connection reset by peer")
	}
	return d.ResponseRecorder.Write(p)
}

// serveDropped handles r on a connection that breaks, and fails the test unless the handler drops the
// connection too. Otherwise the client could take a cut-off file for a complete one.
func serveDropped(t *testing.T, srv http.Handler, conn http.ResponseWriter, r *http.Request) {
	t.Helper()
	defer func() {
		if p := recover(); p != http.ErrAbortHandler {
			t.Errorf("incomplete transfer ended with %v, want http.ErrAbortHandler", p)
		}
	}()
	srv.ServeHTTP(conn, r)
}

func TestBurnItemsSurviveCrossSiteRequests(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)
	textID, fileID := addBurnText(t, a), addFile(t, a, "file-bytes", true)

	paths := []string{}
	for _, prefix := range []string{"/api/items", "/items"} {
		paths = append(paths,
			fmt.Sprintf("%s/%d/body", prefix, textID),
			fmt.Sprintf("%s/%d/body?burn=1", prefix, textID),
			fmt.Sprintf("%s/%d/download", prefix, fileID))
	}
	for _, path := range paths {
		for _, method := range []string{"GET", "HEAD", "POST"} {
			r := httptest.NewRequest(method, path, nil)
			r.Header.Set("Sec-Fetch-Site", "cross-site")
			r.Header.Set("Sec-Fetch-Mode", "navigate")
			r.Header.Set("X-Stash-Burn", "1")
			r.AddCookie(c)
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, r)
			want := http.StatusConflict
			if method == "POST" {
				want = http.StatusForbidden
			}
			if w.Code != want || strings.Contains(w.Body.String(), burnText) {
				t.Errorf("cross-site %s %s: got %d %q, want %d", method, path, w.Code, w.Body.String(), want)
			}
		}
	}
	if !exists(a, textID) || !exists(a, fileID) {
		t.Fatal("a cross-site request destroyed a burn-after-read item")
	}
}

func TestBurnRoutesRefuseOrdinaryItems(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)
	textID, err := a.Store().AddText(store.TypeSnippet, "keep", "keep-me")
	if err != nil {
		t.Fatal(err)
	}
	fileID := addFile(t, a, "keep-me", false)
	for _, path := range []string{fmt.Sprintf("/api/items/%d/body", textID), fmt.Sprintf("/api/items/%d/download", fileID)} {
		if w := do(srv, c, "POST", path, nil, ""); w.Code != http.StatusConflict {
			t.Errorf("POST %s: got %d, want 409", path, w.Code)
		}
		if w := do(srv, c, "GET", path, nil, ""); w.Code != 200 || w.Body.String() != "keep-me" {
			t.Errorf("GET %s: got %d %q", path, w.Code, w.Body.String())
		}
	}
	if !exists(a, textID) || !exists(a, fileID) {
		t.Fatal("ordinary item was deleted")
	}
}

func TestBurnItemHasExactlyOneReader(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)
	const readers = 24
	for round := range 15 {
		id := addBurnText(t, a)
		if got := inParallel(readers, func(int) bool {
			w := do(srv, c, "POST", fmt.Sprintf("/api/items/%d/body", id), nil, "")
			return strings.Contains(w.Body.String(), burnText)
		}); got != 1 {
			t.Fatalf("round %d: %d parallel readers received the text, want 1", round, got)
		}

		id = addBurnText(t, a)
		toks := make([]string, 8)
		for i := range toks {
			toks[i] = addShare(t, a, id, 1)
		}
		if got := inParallel(readers, func(i int) bool {
			tok := toks[i%len(toks)]
			path := "/api/shares/" + tok + "/consume"
			if i%2 == 1 {
				path = "/s/" + tok
			}
			r := httptest.NewRequest("POST", path, nil)
			r.RemoteAddr = fmt.Sprintf("10.0.%d.%d:1234", round, i) // late readers count as wrong guesses
			r.Header.Set("Origin", "http://example.com")
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, r)
			return strings.Contains(w.Body.String(), burnText)
		}); got != 1 {
			t.Fatalf("round %d: %d share recipients received the text, want 1", round, got)
		}
		if exists(a, id) {
			t.Fatal("burned item still exists")
		}
	}
}

func TestBurnFileIsExclusiveAndKeptWhenInterrupted(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)
	body := strings.Repeat("0123456789abcdef", 20000)
	id := addFile(t, a, body, true)
	path := fmt.Sprintf("/api/items/%d/download", id)
	tok := addShare(t, a, id, 1)

	var during, shareDuring int
	conn := &droppedConn{ResponseRecorder: httptest.NewRecorder(), limit: 100000, onWrite: func() {
		during = do(srv, c, "POST", path, nil, "").Code
		shareDuring = do(srv, nil, "POST", "/s/"+tok, nil, "").Code
	}}
	r := httptest.NewRequest("POST", path, nil)
	r.Header.Set("Origin", "http://example.com")
	r.AddCookie(c)
	serveDropped(t, srv, conn, r)

	if during != http.StatusConflict || shareDuring != http.StatusConflict {
		t.Fatalf("second reader during a transfer: item=%d share=%d, want 409", during, shareDuring)
	}
	if !exists(a, id) {
		t.Fatal("interrupted download deleted the item")
	}
	if w := do(srv, nil, "GET", "/api/shares/"+tok, nil, ""); w.Code != 200 {
		t.Fatalf("a refused share request used up the link: %d", w.Code)
	}
	if w := do(srv, c, "POST", path, nil, ""); w.Code != 200 || w.Body.String() != body {
		t.Fatalf("retry after interruption failed: %d, %d bytes", w.Code, w.Body.Len())
	}
	if exists(a, id) {
		t.Fatal("item survived a complete download")
	}
}

func TestInterruptedShareSpendsViewButKeepsBurnItem(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	id := addFile(t, a, strings.Repeat("x", 300000), true)
	tok := addShare(t, a, id, 1)

	conn := &droppedConn{ResponseRecorder: httptest.NewRecorder(), limit: 100000}
	serveDropped(t, srv, conn, httptest.NewRequest("POST", "/s/"+tok, nil))
	if w := do(srv, nil, "POST", "/s/"+tok, nil, ""); w.Code != http.StatusNotFound {
		t.Fatalf("one-time link worked again after an aborted download: %d", w.Code)
	}
	if !exists(a, id) {
		t.Fatal("aborted share download destroyed the owner's item")
	}

	tok = addShare(t, a, id, 1)
	if w := do(srv, nil, "POST", "/s/"+tok, nil, ""); w.Code != 200 || w.Body.Len() != 300000 {
		t.Fatalf("re-shared item failed: %d, %d bytes", w.Code, w.Body.Len())
	}
	if exists(a, id) {
		t.Fatal("item survived a complete share download")
	}
}

func TestTextEndpointDoesNotSpendFileShare(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	tok := addShare(t, a, addFile(t, a, "file-bytes", false), 1)
	if w := do(srv, nil, "POST", "/api/shares/"+tok+"/consume", nil, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("text consume of a file share: got %d, want 400", w.Code)
	}
	if w := do(srv, nil, "POST", "/s/"+tok, nil, ""); w.Code != 200 || w.Body.String() != "file-bytes" {
		t.Fatalf("file share was used up without delivering the file: %d", w.Code)
	}
}

func TestShareGuessesAreRateLimited(t *testing.T) {
	a, _ := testAppWithProxy(t, "127.0.0.1")
	srv := a.Routes()
	id, err := a.Store().AddText(store.TypeSnippet, "s", "shared-text")
	if err != nil {
		t.Fatal(err)
	}
	tok := addShare(t, a, id, 0)
	lookup := func(method, path, ip string) int {
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("X-Forwarded-For", ip)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w.Code
	}

	for i := range auth.MaxShareMissCount * 2 {
		if code := lookup("GET", "/api/shares/"+tok, "203.0.113.1"); code != 200 {
			t.Fatalf("valid lookup %d was limited: %d", i, code)
		}
	}
	allowed := inParallel(auth.MaxShareMissCount*3, func(i int) bool {
		return lookup("GET", fmt.Sprintf("/api/shares/guess-%d", i), fmt.Sprintf("2001:db8::%x", i+1)) == http.StatusNotFound
	})
	if allowed != auth.MaxShareMissCount {
		t.Fatalf("%d guesses allowed from one IPv6 /64, want %d", allowed, auth.MaxShareMissCount)
	}
	for _, rt := range [][2]string{
		{"GET", "/api/shares/" + tok}, {"GET", "/s/" + tok}, {"GET", "/s/" + tok + "?qr=1"},
		{"POST", "/s/" + tok}, {"POST", "/api/shares/" + tok + "/consume"},
	} {
		if code := lookup(rt[0], rt[1], "2001:db8::1"); code != http.StatusTooManyRequests {
			t.Errorf("%s %s after too many guesses: got %d, want 429", rt[0], rt[1], code)
		}
	}
	if code := lookup("GET", "/api/shares/"+tok, "203.0.113.1"); code != 200 {
		t.Fatalf("other visitors were locked out: %d", code)
	}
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
