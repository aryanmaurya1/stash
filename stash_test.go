package main

import (
	"archive/zip"
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func testAppWithProxy(t *testing.T, trustedProxy string) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	h, _ := hashPassword("pw")
	a, err := newApp(dir, "admin", h, "0123456789abcdef-secret", 1<<20, trustedProxy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.store.Close() })
	return a, dir
}

func testApp(t *testing.T) (*App, string) {
	return testAppWithProxy(t, "")
}

func login(t *testing.T, srv http.Handler) *http.Cookie {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"pw"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://example.com")
	srv.ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			return c
		}
	}
	t.Fatal("no session cookie", w.Code)
	return nil
}

func do(srv http.Handler, c *http.Cookie, method, path string, body []byte, ctype string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	if method != http.MethodGet && method != http.MethodHead {
		r.Header.Set("Origin", "http://example.com")
	}
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	return w
}

func form(fields map[string]string, fname string, content []byte) ([]byte, string) {
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for k, v := range fields {
		m.WriteField(k, v)
	}
	if fname != "" {
		fw, _ := m.CreateFormFile("file", fname)
		fw.Write(content)
	}
	m.Close()
	return b.Bytes(), m.FormDataContentType()
}

func TestCryptoRoundTrip(t *testing.T) {
	k, _ := deriveKeys("s")
	ct, _ := sealWithAAD(k, []byte("hello"), []byte("item:1:snippet"))
	if bytes.Contains(ct, []byte("hello")) {
		t.Fatal("plaintext leaked")
	}
	pt, err := openWithAAD(k, ct, []byte("item:1:snippet"))
	if err != nil || string(pt) != "hello" {
		t.Fatal("roundtrip", err)
	}
	if _, err := openWithAAD(k, ct, []byte("item:2:snippet")); err == nil {
		t.Fatal("AAD mismatch not detected")
	}
	ct[len(ct)-1] ^= 1
	if _, err := openWithAAD(k, ct, []byte("item:1:snippet")); err == nil {
		t.Fatal("tamper not detected")
	}
}

func TestStreamCryptoRoundTripAndSeek(t *testing.T) {
	k, _ := deriveKeys("stream-secret-key")
	aad := []byte("blob:test.bin")
	for _, sz := range []int{0, 17, streamChunkSize, streamChunkSize*2 + 123} {
		payload := bytes.Repeat([]byte("A1B2C3D4"), sz/8+1)[:sz]
		p := filepath.Join(t.TempDir(), "blob.bin")
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		n, err := sealStream(k, aad, f, bytes.NewReader(payload))
		f.Close()
		if err != nil || n != int64(sz) {
			t.Fatalf("sealStream(%d): n=%d err=%v", sz, n, err)
		}

		rf, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		sr, err := openStreamFile(k, aad, rf)
		if err != nil {
			t.Fatalf("openStreamFile(%d): %v", sz, err)
		}
		got, err := io.ReadAll(sr)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("readAll(%d): err=%v match=%v", sz, err, bytes.Equal(got, payload))
		}
		if sz > 100 {
			if _, err := sr.Seek(int64(sz-50), io.SeekStart); err != nil {
				t.Fatal(err)
			}
			tail, err := io.ReadAll(sr)
			if err != nil || !bytes.Equal(tail, payload[sz-50:]) {
				t.Fatalf("seek(%d): err=%v", sz, err)
			}
		}
		sr.Close()

		// Wrong AAD must fail authentication on read
		if sz > 0 {
			rf2, _ := os.Open(p)
			sr2, _ := openStreamFile(k, []byte("blob:other.bin"), rf2)
			if _, err := io.ReadAll(sr2); err == nil {
				t.Fatalf("expected AAD failure for size %d", sz)
			}
			sr2.Close()
		}
	}
}

func TestSanitizeFilename(t *testing.T) {
	for in, want := range map[string]string{
		"../../etc/passwd": "passwd", `..\..\win\x.txt`: "x.txt", "id_ed25519": "id_ed25519", "..": "file", "": "file",
	} {
		if got := sanitizeFilename(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
	// Rune-safe truncation must preserve valid UTF-8
	longUTF8 := strings.Repeat("🔒", 250)
	trunc := sanitizeFilename(longUTF8)
	if !utf8.ValidString(trunc) || utf8.RuneCountInString(trunc) != 200 {
		t.Fatalf("rune truncation failed: valid=%v runes=%d", utf8.ValidString(trunc), utf8.RuneCountInString(trunc))
	}
}

func TestAuthRequiredAndLogoutRevocation(t *testing.T) {
	a, _ := testApp(t)
	srv := a.routes()
	w := do(srv, nil, "GET", "/", nil, "")
	if w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatal("expected redirect", w.Code)
	}
	w = httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/login", strings.NewReader("username=admin&password=bad"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://example.com")
	srv.ServeHTTP(w, r)
	if w.Code != 401 || !strings.Contains(w.Body.String(), "Invalid") {
		t.Fatal("bad login should fail", w.Code)
	}
	c := login(t, srv)
	if !c.HttpOnly || do(srv, c, "GET", "/", nil, "").Code != 200 {
		t.Fatal("login failed")
	}
	// forged cookie
	if do(srv, &http.Cookie{Name: cookieName, Value: "x.1.y"}, "GET", "/", nil, "").Code != 303 {
		t.Fatal("forged cookie accepted")
	}
	// logout must revoke session server-side and set MaxAge: -1
	lw := do(srv, c, "POST", "/logout", nil, "")
	if lw.Code != 303 {
		t.Fatal("logout failed", lw.Code)
	}
	var cleared bool
	for _, ck := range lw.Result().Cookies() {
		if ck.Name == cookieName && ck.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("logout did not set MaxAge < 0")
	}
	// replaying old cookie must fail
	if do(srv, c, "GET", "/", nil, "").Code != 303 {
		t.Fatal("revoked session cookie was still accepted")
	}
}

func TestLifecycle(t *testing.T) {
	a, dir := testApp(t)
	srv := a.routes()
	c := login(t, srv)

	b, ct := form(map[string]string{"type": "snippet", "title": "ssh", "body": "SECRET-TEXT-123"}, "", nil)
	if w := do(srv, c, "POST", "/items", b, ct); w.Code != 303 {
		t.Fatal("create snippet", w.Code)
	}
	b, ct = form(map[string]string{"type": "file"}, "../../etc/passwd", []byte("FILE-CONTENT-XYZ"))
	do(srv, c, "POST", "/items", b, ct)
	b, ct = form(map[string]string{"type": "note", "title": "n", "body": "hello world"}, "", nil)
	do(srv, c, "POST", "/items", b, ct)

	body := do(srv, c, "GET", "/", nil, "").Body.String()
	if !(strings.Index(body, "hello world") < strings.Index(body, "SECRET-TEXT-123")) {
		t.Fatal("not newest-first")
	}
	if n := strings.Count(do(srv, c, "GET", "/?type=file", nil, "").Body.String(), `class="card item"`); n != 1 {
		t.Fatal("type filter", n)
	}
	if body := do(srv, c, "GET", "/?q=passwd&type=file", nil, "").Body.String(); !strings.Contains(body, "passwd") {
		t.Fatal("filename search")
	}
	if body := do(srv, c, "GET", "/?q=secret-text&type=note", nil, "").Body.String(); strings.Contains(body, "SECRET-TEXT") {
		t.Fatal("combined filter leaked")
	}

	// download
	w := do(srv, c, "GET", "/items/2/download", nil, "")
	if w.Body.String() != "FILE-CONTENT-XYZ" || !strings.Contains(w.Header().Get("Content-Disposition"), "passwd") {
		t.Fatal("download", w.Header())
	}

	// on-disk encryption
	var found int
	filepath.Walk(dir, func(p string, i os.FileInfo, _ error) error {
		if !i.IsDir() {
			d, _ := os.ReadFile(p)
			if bytes.Contains(d, []byte("SECRET-TEXT-123")) || bytes.Contains(d, []byte("FILE-CONTENT-XYZ")) {
				t.Errorf("plaintext in %s", p)
			}
			found++
		}
		return nil
	})
	if found < 2 {
		t.Fatal("expected files on disk")
	}
	blobs, _ := os.ReadDir(filepath.Join(dir, "blobs"))
	if len(blobs) != 1 {
		t.Fatal("blob missing")
	}

	// delete removes blob
	if w := do(srv, c, "POST", "/items/2/delete", nil, ""); w.Code != 303 {
		t.Fatal("delete", w.Code)
	}
	blobs, _ = os.ReadDir(filepath.Join(dir, "blobs"))
	if len(blobs) != 0 || do(srv, c, "GET", "/items/2/download", nil, "").Code != 404 {
		t.Fatal("blob/item not removed")
	}
}

func TestCSRF(t *testing.T) {
	a, _ := testApp(t)
	srv := a.routes()
	c := login(t, srv)

	// Cross-origin Origin header
	r := httptest.NewRequest("POST", "/items/1/delete", nil)
	r.AddCookie(c)
	r.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin accepted", w.Code)
	}

	// Missing Origin, Sec-Fetch-Site, and Referer must fail closed
	r2 := httptest.NewRequest("POST", "/items/1/delete", nil)
	r2.AddCookie(c)
	w2 := httptest.NewRecorder()
	srv.ServeHTTP(w2, r2)
	if w2.Code != 403 {
		t.Fatal("missing origin headers should fail closed, got", w2.Code)
	}

	// Scheme mismatch (https Origin on plain http request) must fail
	r3 := httptest.NewRequest("POST", "/items/1/delete", nil)
	r3.AddCookie(c)
	r3.Header.Set("Origin", "https://example.com")
	w3 := httptest.NewRecorder()
	srv.ServeHTTP(w3, r3)
	if w3.Code != 403 {
		t.Fatal("scheme mismatch should be rejected, got", w3.Code)
	}
}

func TestTrustedProxyRateLimit(t *testing.T) {
	a, _ := testAppWithProxy(t, "127.0.0.1")
	srv := a.routes()

	attempt := func(xff string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/login", strings.NewReader("username=admin&password=wrong"))
		r.RemoteAddr = "127.0.0.1:54321"
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("X-Forwarded-For", xff)
		srv.ServeHTTP(w, r)
		return w.Code
	}

	for i := 0; i < maxFailCount; i++ {
		if code := attempt("203.0.113.10"); code != 401 {
			t.Fatalf("attempt %d: got %d want 401", i, code)
		}
	}
	if code := attempt("203.0.113.10"); code != 429 {
		t.Fatalf("expected 429 for throttled IP, got %d", code)
	}
	// Different external IP behind the same proxy must not be locked out
	if code := attempt("203.0.113.20"); code != 401 {
		t.Fatalf("different client IP behind proxy was locked out: got %d", code)
	}
}

func TestFolderUpload(t *testing.T) {
	a, _ := testApp(t)
	srv := a.routes()
	c := login(t, srv)
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	m.WriteField("type", "folder")
	m.WriteField("name", "proj")
	for p, content := range map[string]string{"proj/a.txt": "AAA", "proj/sub/b.txt": "BBB", "../../evil.txt": "EEE"} {
		m.WriteField("paths", p)
		fw, _ := m.CreateFormFile("files", "x")
		fw.Write([]byte(content))
	}
	m.Close()
	if w := do(srv, c, "POST", "/items", b.Bytes(), m.FormDataContentType()); w.Code != 303 {
		t.Fatal("folder create", w.Code, w.Body.String())
	}
	w := do(srv, c, "GET", "/items/1/download", nil, "")
	if !strings.Contains(w.Header().Get("Content-Disposition"), "proj.zip") {
		t.Fatal(w.Header())
	}
	zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range zr.File {
		got[f.Name] = true
	}
	if !got["proj/a.txt"] || !got["proj/sub/b.txt"] || !got["evil.txt"] || len(got) != 3 {
		t.Fatal("zip entries", got)
	}
}

func TestMarkdownNote(t *testing.T) {
	out := string(renderMarkdown("# Hi\n\n```\nfunc a() {\n    indented\n}\n```\n\n<script>alert(1)</script>\n\n[x](javascript:alert(1))"))
	if !strings.Contains(out, "<h1>Hi</h1>") || !strings.Contains(out, "    indented") {
		t.Fatal(out)
	}
	if strings.Contains(out, "<script>") || strings.Contains(out, `href="javascript:`) {
		t.Fatal("unsafe output", out)
	}
}

func TestEditAndPreview(t *testing.T) {
	a, _ := testApp(t)
	srv := a.routes()
	c := login(t, srv)

	// create snippet and edit it
	sb, sct := form(map[string]string{"type": "snippet", "title": "Old", "body": "v1"}, "", nil)
	if w := do(srv, c, "POST", "/items", sb, sct); w.Code != 303 {
		t.Fatal("create snippet", w.Code)
	}
	ef := url.Values{"title": {"New Title"}, "body": {"v2-updated"}}
	if w := do(srv, c, "POST", "/items/1/edit", []byte(ef.Encode()), "application/x-www-form-urlencoded"); w.Code != 303 {
		t.Fatal("edit snippet", w.Code, w.Body.String())
	}
	// empty body rejected for snippet
	bad := url.Values{"title": {"New Title"}, "body": {"   "}}
	if w := do(srv, c, "POST", "/items/1/edit", []byte(bad.Encode()), "application/x-www-form-urlencoded"); w.Code != 400 {
		t.Fatal("expected 400 for empty body, got", w.Code)
	}
	if w := do(srv, c, "GET", "/", nil, ""); !strings.Contains(w.Body.String(), "New Title") || !strings.Contains(w.Body.String(), "v2-updated") {
		t.Fatal("edited snippet not in feed")
	}

	// upload text, audio, and HTML-disguised media file to verify explicit MIME + no-store
	for _, tc := range []struct {
		name, body string
	}{
		{"notes.log", "line1\nline2"},
		{"clip.mp3", "ID3-fake-audio"},
		{"fake.mp4", "<!doctype html><html><body>hi</body></html>"},
	} {
		var b bytes.Buffer
		m := multipart.NewWriter(&b)
		m.WriteField("type", "file")
		m.WriteField("title", "orig")
		fw, _ := m.CreateFormFile("file", tc.name)
		fw.Write([]byte(tc.body))
		m.Close()
		if w := do(srv, c, "POST", "/items", b.Bytes(), m.FormDataContentType()); w.Code != 303 {
			t.Fatal("upload", tc.name, w.Code)
		}
	}

	// rename file title (item 2)
	rf := url.Values{"title": {"Renamed Log"}}
	if w := do(srv, c, "POST", "/items/2/edit", []byte(rf.Encode()), "application/x-www-form-urlencoded"); w.Code != 303 {
		t.Fatal("edit file title", w.Code)
	}
	if w := do(srv, c, "GET", "/", nil, ""); !strings.Contains(w.Body.String(), "Renamed Log") || !strings.Contains(w.Body.String(), `data-src="/items/2/preview"`) || !strings.Contains(w.Body.String(), `<audio src="/items/3/preview"`) {
		t.Fatal("expected renamed file, text preview, and audio preview in feed")
	}

	// text preview
	if w := do(srv, c, "GET", "/items/2/preview", nil, ""); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || w.Header().Get("Cache-Control") != "no-store" || w.Body.String() != "line1\nline2" {
		t.Fatal("text preview", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
	}
	// audio preview
	if w := do(srv, c, "GET", "/items/3/preview", nil, ""); w.Code != 200 || w.Header().Get("Content-Type") != "audio/mpeg" || w.Body.String() != "ID3-fake-audio" {
		t.Fatal("audio preview", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	// HTML content under .mp4 extension must NEVER be sniffed as text/html
	if w := do(srv, c, "GET", "/items/4/preview", nil, ""); w.Code != 200 || w.Header().Get("Content-Type") != "video/mp4" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("mp4 preview MIME/cache", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
	}
}

func TestPinItem(t *testing.T) {
	a, _ := testApp(t)
	srv := a.routes()
	c := login(t, srv)

	for _, body := range []string{"FIRST-ITEM", "SECOND-ITEM"} {
		b, ct := form(map[string]string{"type": "snippet", "body": body}, "", nil)
		if w := do(srv, c, "POST", "/items", b, ct); w.Code != 303 {
			t.Fatal("create", w.Code)
		}
	}
	feed := do(srv, c, "GET", "/", nil, "").Body.String()
	if !(strings.Index(feed, "SECOND-ITEM") < strings.Index(feed, "FIRST-ITEM")) {
		t.Fatal("expected newest-first before pin")
	}

	if w := do(srv, c, "POST", "/items/1/pin", nil, ""); w.Code != 303 {
		t.Fatal("pin", w.Code)
	}
	feed = do(srv, c, "GET", "/", nil, "").Body.String()
	if !(strings.Index(feed, "FIRST-ITEM") < strings.Index(feed, "SECOND-ITEM")) || !strings.Contains(feed, "★ Pinned") {
		t.Fatal("expected pinned item first")
	}

	if w := do(srv, c, "POST", "/items/1/pin", nil, ""); w.Code != 303 {
		t.Fatal("unpin", w.Code)
	}
	feed = do(srv, c, "GET", "/", nil, "").Body.String()
	if !(strings.Index(feed, "SECOND-ITEM") < strings.Index(feed, "FIRST-ITEM")) {
		t.Fatal("expected newest-first after unpin")
	}
}

func TestSecretText(t *testing.T) {
	a, _ := testApp(t)
	srv := a.routes()
	c := login(t, srv)

	b, ct := form(map[string]string{"type": "secret", "title": "API Key", "body": "sk-super-secret-999"}, "", nil)
	if w := do(srv, c, "POST", "/items", b, ct); w.Code != 303 {
		t.Fatal("create secret", w.Code)
	}

	feed := do(srv, c, "GET", "/?type=secret", nil, "").Body.String()
	if !strings.Contains(feed, `class="badge secret"`) || !strings.Contains(feed, "••••••••••••••••") {
		t.Fatal("expected masked secret in feed")
	}
	if strings.Contains(feed, "sk-super-secret-999") {
		t.Fatal("secret plaintext leaked into feed HTML (e.g. data-raw)")
	}
	if !strings.Contains(feed, "Secrets") || !strings.Contains(feed, "Reveal") {
		t.Fatal("expected Secrets tab and Reveal button")
	}

	// On-demand body endpoint returns decrypted secret with Cache-Control: no-store
	bw := do(srv, c, "GET", "/items/1/body", nil, "")
	if bw.Code != 200 || bw.Body.String() != "sk-super-secret-999" || bw.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("body endpoint: code=%d body=%q cc=%q", bw.Code, bw.Body.String(), bw.Header().Get("Cache-Control"))
	}
}

func TestSecurityHeadersAndPlaceholders(t *testing.T) {
	a, _ := testApp(t)
	srv := a.routes()
	w := do(srv, nil, "GET", "/login", nil, "")
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "base-uri 'none'") || !strings.Contains(csp, "form-action 'self'") {
		t.Fatalf("CSP missing directives: %q", csp)
	}
	if !isPlaceholder("<your-password>") || !isPlaceholder("<long-random-string-at-least-16-chars>") || isPlaceholder("real-secret-value-1234") {
		t.Fatal("isPlaceholder check failed")
	}
}
