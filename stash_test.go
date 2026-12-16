package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	if w := do(srv, c, "GET", "/", nil, ""); !strings.Contains(w.Body.String(), "Renamed Log") || !strings.Contains(w.Body.String(), `data-src="/items/2/preview"`) || !strings.Contains(w.Body.String(), `class="btn ico copy" type="button" data-src="/items/2/preview"`) || !strings.Contains(w.Body.String(), `<audio src="/items/3/preview"`) {
		t.Fatal("expected renamed file, text preview, copy button, and audio preview in feed")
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
	if !(strings.Index(feed, "FIRST-ITEM") < strings.Index(feed, "SECOND-ITEM")) || !strings.Contains(feed, `class="pin-ico"`) {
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

func TestLegacyMigration(t *testing.T) {
	dir := t.TempDir()
	secret := "0123456789abcdef-legacy-secret"
	legacyKey := deriveLegacyEncKey(secret)

	// Seed a store with legacy HMAC-encrypted text items and a legacy blob file (no AAD, no stream header).
	encKey, _ := deriveKeys(secret)
	st, err := NewStore(dir, encKey)
	if err != nil {
		t.Fatal(err)
	}
	legacyBody, err := seal(legacyKey, []byte("legacy-snippet-body"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO items(type,title,size,body_enc,created_at) VALUES(?,?,?,?,?)`,
		TypeSnippet, "Old Snippet", len("legacy-snippet-body"), legacyBody, 1700000000); err != nil {
		t.Fatal(err)
	}
	legacySecret, err := seal(legacyKey, []byte("legacy-api-key"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO items(type,title,size,body_enc,created_at) VALUES(?,?,?,?,?)`,
		TypeSecret, "Old Secret", len("legacy-api-key"), legacySecret, 1700000001); err != nil {
		t.Fatal(err)
	}
	oldBlobName := "legacyoldblob0001.bin"
	oldBlobPath := filepath.Join(dir, "blobs", oldBlobName)
	legacyFileEnc, err := seal(legacyKey, []byte("LEGACY-FILE-PAYLOAD"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldBlobPath, legacyFileEnc, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO items(type,title,filename,size,blob_name,created_at) VALUES(?,?,?,?,?,?)`,
		TypeFile, "Old File", "old.txt", len("LEGACY-FILE-PAYLOAD"), oldBlobName, 1700000002); err != nil {
		t.Fatal(err)
	}
	st.Close()

	// Booting newApp must automatically decrypt, re-encrypt, and delete old blob files.
	h, _ := hashPassword("pw")
	app, err := newApp(dir, "admin", h, secret, 1<<20, "")
	if err != nil {
		t.Fatalf("newApp failed during migration: %v", err)
	}
	defer app.store.Close()

	// Old blob file must be deleted.
	if _, err := os.Stat(oldBlobPath); !os.IsNotExist(err) {
		t.Fatalf("expected old legacy blob %s to be deleted", oldBlobPath)
	}

	// All items must list & decrypt cleanly under the new HKDF + AAD format.
	items, _, err := app.store.List("", "", 50, 0)
	if err != nil || len(items) != 3 {
		t.Fatalf("list after migration: len=%d err=%v", len(items), err)
	}
	srv := app.routes()
	c := login(t, srv)
	if w := do(srv, c, "GET", "/", nil, ""); w.Code != 200 || !strings.Contains(w.Body.String(), "legacy-snippet-body") {
		t.Fatalf("feed after migration: code=%d", w.Code)
	}
	if w := do(srv, c, "GET", "/items/2/body", nil, ""); w.Code != 200 || w.Body.String() != "legacy-api-key" {
		t.Fatalf("secret body after migration: code=%d body=%q", w.Code, w.Body.String())
	}
	if w := do(srv, c, "GET", "/items/3/download", nil, ""); w.Code != 200 || w.Body.String() != "LEGACY-FILE-PAYLOAD" {
		t.Fatalf("file download after migration: code=%d body=%q", w.Code, w.Body.String())
	}

	// Re-running migration must be a no-op (idempotent).
	nt, nf, err := app.store.MigrateLegacy(legacyKey)
	if err != nil || nt != 0 || nf != 0 {
		t.Fatalf("expected idempotent 0/0 migration, got %d/%d err=%v", nt, nf, err)
	}
}

func TestImageThumbnail(t *testing.T) {
	a, dir := testApp(t)
	srv := a.routes()
	c := login(t, srv)

	// Generate a 1200x800 PNG image
	img := image.NewRGBA(image.Rect(0, 0, 1200, 800))
	for y := 0; y < 800; y++ {
		for x := 0; x < 1200; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 180, A: 255})
		}
	}
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}

	b, ct := form(map[string]string{"type": "file", "title": "Photo"}, "photo.png", pngBuf.Bytes())
	if w := do(srv, c, "POST", "/items", b, ct); w.Code != 303 {
		t.Fatal("upload image", w.Code)
	}

	// Feed should render /thumb for <img> and /preview for full-res link
	feed := do(srv, c, "GET", "/", nil, "").Body.String()
	if !strings.Contains(feed, `src="/items/1/thumb"`) || !strings.Contains(feed, `href="/items/1/preview"`) {
		t.Fatal("expected /thumb img and /preview link in feed")
	}

	// Request thumbnail
	tw := do(srv, c, "GET", "/items/1/thumb", nil, "")
	if tw.Code != 200 || tw.Header().Get("Content-Type") != "image/jpeg" || tw.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("thumb response: code=%d ct=%q cc=%q", tw.Code, tw.Header().Get("Content-Type"), tw.Header().Get("Cache-Control"))
	}
	dec, _, err := image.Decode(bytes.NewReader(tw.Body.Bytes()))
	if err != nil {
		t.Fatalf("decode thumb jpeg: %v", err)
	}
	if dec.Bounds().Dx() != 480 || dec.Bounds().Dy() != 320 {
		t.Fatalf("unexpected thumb dimensions: %dx%d (want 480x320)", dec.Bounds().Dx(), dec.Bounds().Dy())
	}

	// Encrypted thumbnail file should exist on disk alongside blob
	blobs, _ := os.ReadDir(filepath.Join(dir, "blobs"))
	if len(blobs) != 2 {
		t.Fatalf("expected blob + encrypted thumb on disk, got %d files", len(blobs))
	}

	// Deleting the item must delete both the blob and its cached thumbnail
	if w := do(srv, c, "POST", "/items/1/delete", nil, ""); w.Code != 303 {
		t.Fatal("delete", w.Code)
	}
	blobs, _ = os.ReadDir(filepath.Join(dir, "blobs"))
	if len(blobs) != 0 {
		t.Fatalf("expected 0 blobs after delete, got %d", len(blobs))
	}
}

func TestStreamReadAt(t *testing.T) {
	k, _ := deriveKeys("readat-secret-key")
	aad := []byte("blob:readat.bin")
	for _, sz := range []int{streamChunkSize, streamChunkSize*2 + 517} {
		payload := make([]byte, sz)
		for i := range payload {
			payload[i] = byte((i*31 + 7) & 0xff)
		}
		p := filepath.Join(t.TempDir(), "blob.bin")
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := sealStream(k, aad, f, bytes.NewReader(payload)); err != nil {
			t.Fatal(err)
		}
		f.Close()

		rf, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		sr, err := openStreamFile(k, aad, rf)
		if err != nil {
			t.Fatal(err)
		}
		// Cross-chunk ReadAt spanning chunk 0 and chunk 1
		off := int64(streamChunkSize - 37)
		buf := make([]byte, 128)
		n, err := sr.ReadAt(buf, off)
		if int64(n) != min(int64(128), int64(sz)-off) {
			t.Fatalf("ReadAt(%d): n=%d err=%v", sz, n, err)
		}
		if !bytes.Equal(buf[:n], payload[off:off+int64(n)]) {
			t.Fatalf("ReadAt(%d): content mismatch across chunk boundary", sz)
		}
		sr.Close()
	}
}

func TestQRGeneratorAndEndpoint(t *testing.T) {
	for _, length := range []int{1, 17, 53, 134, 271, 520, MaxQRBytes} {
		msg := bytes.Repeat([]byte("Q"), length)
		svg, err := RenderQRSVG(msg)
		if err != nil {
			t.Fatalf("RenderQRSVG(%d): %v", length, err)
		}
		if !bytes.HasPrefix(svg, []byte("<svg")) || !bytes.Contains(svg, []byte("<path")) {
			t.Fatalf("invalid SVG output for len=%d", length)
		}
	}
	if _, err := RenderQRSVG(bytes.Repeat([]byte("X"), MaxQRBytes+1)); err != ErrQRTooLong {
		t.Fatalf("expected ErrQRTooLong, got %v", err)
	}

	a, _ := testApp(t)
	srv := a.routes()
	c := login(t, srv)
	b, ct := form(map[string]string{"type": "snippet", "title": "WiFi", "body": "WIFI:S:Home;T:WPA;P:secret;;"}, "", nil)
	do(srv, c, "POST", "/items", b, ct)

	qw := do(srv, c, "GET", "/items/1/qr", nil, "")
	if qw.Code != 200 || !strings.HasPrefix(qw.Header().Get("Content-Type"), "image/svg+xml") || !strings.Contains(qw.Body.String(), "<svg") {
		t.Fatalf("qr endpoint failed: code=%d ct=%q", qw.Code, qw.Header().Get("Content-Type"))
	}
}

func TestTTLExpirationAndBurnAfterRead(t *testing.T) {
	a, dir := testApp(t)
	srv := a.routes()
	c := login(t, srv)

	// 1. Expired file item must be purged along with its encrypted blob on disk
	idExp, err := a.store.AddFileOpts("Temp", "expired.txt", strings.NewReader("GONE-SOON"), ItemOpts{
		ExpiresAt: a.store.nowMinusForTest(),
	})
	if err != nil || idExp == 0 {
		t.Fatalf("AddFileOpts expired: %v", err)
	}
	if _, err := a.store.Get(idExp); err == nil {
		t.Fatal("expected expired item to be purged on Get")
	}
	if blobs, _ := os.ReadDir(filepath.Join(dir, "blobs")); len(blobs) != 0 {
		t.Fatalf("expected expired blob removed from disk, got %d", len(blobs))
	}

	// 2. Burn-after-read text item must NOT appear in feed DOM plaintext, requires ?burn=1, and self-destructs
	b, ct := form(map[string]string{"type": "snippet", "title": "OneTime", "body": "BURN-PAYLOAD-777", "burn": "1"}, "", nil)
	if w := do(srv, c, "POST", "/items", b, ct); w.Code != 303 {
		t.Fatal("create burn text", w.Code)
	}
	feed := do(srv, c, "GET", "/", nil, "").Body.String()
	if strings.Contains(feed, "BURN-PAYLOAD-777") {
		t.Fatal("burn-after-read plaintext leaked in feed HTML")
	}
	var burnID string
	items, _, _ := a.store.List("", "", 10, 0)
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	burnID = filepath.Base(strings.TrimSpace(itoa64(items[0].ID)))

	if w := do(srv, c, "GET", "/items/"+burnID+"/body", nil, ""); w.Code != http.StatusConflict {
		t.Fatalf("expected 409 without ?burn=1, got %d", w.Code)
	}
	bw := do(srv, c, "GET", "/items/"+burnID+"/body?burn=1", nil, "")
	if bw.Code != 200 || bw.Body.String() != "BURN-PAYLOAD-777" || bw.Header().Get("X-Stash-Burned") != "1" {
		t.Fatalf("burn body read failed: code=%d body=%q", bw.Code, bw.Body.String())
	}
	if w := do(srv, c, "GET", "/items/"+burnID+"/body?burn=1", nil, ""); w.Code != 404 {
		t.Fatalf("expected 404 after burn, got %d", w.Code)
	}

	// 3. Burn-after-read file item blocks preview and deletes blob after first download
	fb, fct := form(map[string]string{"type": "file", "title": "BurnKey", "burn": "1"}, "id_ed25519", []byte("SSH-PRIVATE-BURN-KEY"))
	if w := do(srv, c, "POST", "/items", fb, fct); w.Code != 303 {
		t.Fatal("create burn file", w.Code)
	}
	items, _, _ = a.store.List("", "", 10, 0)
	fID := itoa64(items[0].ID)
	if w := do(srv, c, "GET", "/items/"+fID+"/preview", nil, ""); w.Code != 404 {
		t.Fatalf("burn file should block preview, got %d", w.Code)
	}
	dw := do(srv, c, "GET", "/items/"+fID+"/download", nil, "")
	if dw.Code != 200 || dw.Body.String() != "SSH-PRIVATE-BURN-KEY" {
		t.Fatalf("burn file download failed: %d", dw.Code)
	}
	if w := do(srv, c, "GET", "/items/"+fID+"/download", nil, ""); w.Code != 404 {
		t.Fatalf("expected 404 on second download of burned file, got %d", w.Code)
	}
	if blobs, _ := os.ReadDir(filepath.Join(dir, "blobs")); len(blobs) != 0 {
		t.Fatalf("expected burned file blob deleted from disk, got %d", len(blobs))
	}
}

func (s *Store) nowMinusForTest() (t time.Time) {
	return time.Now().Add(-5 * time.Second)
}

func itoa64(v int64) string {
	var b [20]byte
	i := len(b)
	if v == 0 {
		return "0"
	}
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

func TestTagsSortingFilteredCountsAndChecklist(t *testing.T) {
	a, _ := testApp(t)
	srv := a.routes()
	c := login(t, srv)

	b1, ct1 := form(map[string]string{"type": "snippet", "title": "Zeta", "body": "short", "tags": "#SSH, Prod"}, "", nil)
	do(srv, c, "POST", "/items", b1, ct1)

	mdBody := "# Runbook\n- [ ] First task\n```\n- [ ] Ignored fenced task\n```\n- [x] Second task"
	b2, ct2 := form(map[string]string{"type": "note", "title": "Alpha", "body": mdBody, "tags": "prod, ops"}, "", nil)
	do(srv, c, "POST", "/items", b2, ct2)

	// Tag filter (?tag=ssh -> only Zeta)
	tagFeed := do(srv, c, "GET", "/?tag=ssh", nil, "").Body.String()
	if !strings.Contains(tagFeed, "Zeta") || strings.Contains(tagFeed, "Alpha") {
		t.Fatal("tag filter failed")
	}

	// Filtered tab counts (?partial=tabs&tag=ssh -> All 1)
	tabsHTML := do(srv, c, "GET", "/?partial=tabs&tag=ssh", nil, "").Body.String()
	if !strings.Contains(tabsHTML, `All <span class="cnt">1</span>`) {
		t.Fatalf("filtered tabs count mismatch: %s", tabsHTML)
	}

	// Sort by title A-Z (Alpha before Zeta)
	sortedFeed := do(srv, c, "GET", "/?sort=title", nil, "").Body.String()
	if !(strings.Index(sortedFeed, "Alpha") < strings.Index(sortedFeed, "Zeta")) {
		t.Fatal("sort=title failed")
	}

	// Interactive checklist toggle: index 0 toggles First task -> [x], index 1 toggles Second task -> [ ] (skipping fenced block!)
	if w := do(srv, c, "POST", "/items/2/toggle-task", []byte("index=0"), "application/x-www-form-urlencoded"); w.Code != 204 {
		t.Fatalf("toggle task 0: %d %s", w.Code, w.Body.String())
	}
	if w := do(srv, c, "POST", "/items/2/toggle-task", []byte("index=1"), "application/x-www-form-urlencoded"); w.Code != 204 {
		t.Fatalf("toggle task 1: %d %s", w.Code, w.Body.String())
	}
	it, err := a.store.Get(2)
	if err != nil {
		t.Fatal(err)
	}
	wantBody := "# Runbook\n- [x] First task\n```\n- [ ] Ignored fenced task\n```\n- [ ] Second task"
	if it.Body != wantBody {
		t.Fatalf("toggled markdown mismatch:\ngot:  %q\nwant: %q", it.Body, wantBody)
	}
}

func TestZipBrowserAndExpandedPreviews(t *testing.T) {
	a, _ := testApp(t)
	srv := a.routes()
	c := login(t, srv)

	// Upload folder (.zip)
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	m.WriteField("type", "folder")
	m.WriteField("name", "bundle")
	for p, content := range map[string]string{"bundle/main.go": "package main", "bundle/sub/readme.md": "# Hello"} {
		m.WriteField("paths", p)
		fw, _ := m.CreateFormFile("files", "x")
		fw.Write([]byte(content))
	}
	m.Close()
	do(srv, c, "POST", "/items", b.Bytes(), m.FormDataContentType())

	zw := do(srv, c, "GET", "/items/1/zip", nil, "")
	if zw.Code != 200 || !strings.Contains(zw.Body.String(), "bundle/main.go") || !strings.Contains(zw.Body.String(), "bundle/sub/readme.md") {
		t.Fatalf("zip list failed: code=%d body=%s", zw.Code, zw.Body.String())
	}
	ew := do(srv, c, "GET", "/items/1/zip/entry?name="+url.QueryEscape("bundle/main.go"), nil, "")
	if ew.Code != 200 || ew.Body.String() != "package main" || !strings.Contains(ew.Header().Get("Content-Disposition"), "main.go") {
		t.Fatalf("zip single entry download failed: code=%d body=%q", ew.Code, ew.Body.String())
	}

	// Upload Dockerfile & PDF to verify expanded safe MIME handling
	db, dct := form(map[string]string{"type": "file"}, "Dockerfile", []byte("FROM scratch"))
	do(srv, c, "POST", "/items", db, dct)
	pw := do(srv, c, "GET", "/items/2/preview", nil, "")
	if pw.Code != 200 || !strings.HasPrefix(pw.Header().Get("Content-Type"), "text/plain") || pw.Body.String() != "FROM scratch" {
		t.Fatalf("Dockerfile preview failed: %d %q", pw.Code, pw.Header().Get("Content-Type"))
	}

	pb, pct := form(map[string]string{"type": "file"}, "doc.pdf", []byte("%PDF-1.7 fake"))
	do(srv, c, "POST", "/items", pb, pct)
	pdfW := do(srv, c, "GET", "/items/3/preview", nil, "")
	if pdfW.Code != 200 || pdfW.Header().Get("Content-Type") != "application/pdf" || pdfW.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("PDF preview headers failed: code=%d ct=%q xfo=%q", pdfW.Code, pdfW.Header().Get("Content-Type"), pdfW.Header().Get("X-Frame-Options"))
	}
}

func TestScopedSharesBotSafe(t *testing.T) {
	a, _ := testApp(t)
	srv := a.routes()
	c := login(t, srv)

	b, ct := form(map[string]string{"type": "secret", "title": "DeployToken", "body": "SHARED-SECRET-9000"}, "", nil)
	do(srv, c, "POST", "/items", b, ct)

	tok, sh, err := a.store.CreateShare(1, time.Hour, 1)
	if err != nil || sh.ID == 0 {
		t.Fatalf("CreateShare: %v", err)
	}

	// Unauthenticated GETs (e.g. chat link-preview bots) must NOT leak secret or consume the 1 view
	for i := 0; i < 3; i++ {
		gw := do(srv, nil, "GET", "/s/"+tok, nil, "")
		if gw.Code != 200 || strings.Contains(gw.Body.String(), "SHARED-SECRET-9000") {
			t.Fatalf("GET share landing leaked or failed on hit %d: code=%d", i, gw.Code)
		}
	}

	// Share QR works publicly while valid
	if qrw := do(srv, nil, "GET", "/s/"+tok+"?qr=1", nil, ""); qrw.Code != 200 || !strings.Contains(qrw.Body.String(), "<svg") {
		t.Fatalf("share QR failed: %d", qrw.Code)
	}

	// First POST consumes the one-time share and reveals plaintext
	cw := do(srv, nil, "POST", "/s/"+tok+"?raw=1", nil, "")
	if cw.Code != 200 || cw.Body.String() != "SHARED-SECRET-9000" {
		t.Fatalf("consume share failed: code=%d body=%q", cw.Code, cw.Body.String())
	}

	// Second POST or GET must return 404
	if w := do(srv, nil, "POST", "/s/"+tok+"?raw=1", nil, ""); w.Code != 404 {
		t.Fatalf("expected 404 on exhausted one-time share, got %d", w.Code)
	}
}

func TestBearerAPITokenPWAShareTargetSessionsAndBackup(t *testing.T) {
	a, _ := testApp(t)
	a.auth.SetAPIToken("cli-super-token-0123456789")
	srv := a.routes()

	// 1. Headless Bearer API token push (no cookie, no Origin header required)
	b, ct := form(map[string]string{"type": "snippet", "title": "FromCLI", "body": "CLI-PIPE-DATA", "tags": "cli"}, "", nil)
	r := httptest.NewRequest("POST", "/items", bytes.NewReader(b))
	r.Header.Set("Content-Type", ct)
	r.Header.Set("Authorization", "Bearer wrong-token")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatalf("expected 401 on wrong bearer token, got %d", w.Code)
	}

	r2 := httptest.NewRequest("POST", "/items", bytes.NewReader(b))
	r2.Header.Set("Content-Type", ct)
	r2.Header.Set("Authorization", "Bearer cli-super-token-0123456789")
	w2 := httptest.NewRecorder()
	srv.ServeHTTP(w2, r2)
	if w2.Code != 201 || !strings.Contains(w2.Body.String(), `"id":1`) {
		t.Fatalf("bearer push failed: code=%d body=%s", w2.Code, w2.Body.String())
	}

	// 2. PWA Web Share Target allows OS navigate (Sec-Fetch-Site: none) and blocks cross-site
	c1 := login(t, srv)
	c2 := login(t, srv) // second session

	var sb bytes.Buffer
	mw := multipart.NewWriter(&sb)
	mw.WriteField("title", "Shared Article")
	mw.WriteField("url", "https://example.org/post")
	mw.Close()

	badShare := httptest.NewRequest("POST", "/share-target", bytes.NewReader(sb.Bytes()))
	badShare.Header.Set("Content-Type", mw.FormDataContentType())
	badShare.Header.Set("Sec-Fetch-Site", "cross-site")
	badShare.AddCookie(c1)
	bw := httptest.NewRecorder()
	srv.ServeHTTP(bw, badShare)
	if bw.Code != 403 {
		t.Fatalf("expected 403 for cross-site share-target, got %d", bw.Code)
	}

	osShare := httptest.NewRequest("POST", "/share-target", bytes.NewReader(sb.Bytes()))
	osShare.Header.Set("Content-Type", mw.FormDataContentType())
	osShare.Header.Set("Sec-Fetch-Site", "none")
	osShare.Header.Set("Sec-Fetch-Mode", "navigate")
	osShare.AddCookie(c1)
	ow := httptest.NewRecorder()
	srv.ServeHTTP(ow, osShare)
	if ow.Code != 303 {
		t.Fatalf("expected 303 for OS share-target, got %d", ow.Code)
	}

	// 3. Vault status & Revoke all other sessions
	stW := do(srv, c1, "GET", "/vault/status", nil, "")
	if stW.Code != 200 || !strings.Contains(stW.Body.String(), `"active_sessions":2`) {
		t.Fatalf("vault status failed: code=%d body=%s", stW.Code, stW.Body.String())
	}
	if rw := do(srv, c1, "POST", "/vault/sessions/revoke-others", nil, ""); rw.Code != 200 {
		t.Fatalf("revoke-others failed: %d", rw.Code)
	}
	if do(srv, c1, "GET", "/", nil, "").Code != 200 {
		t.Fatal("current session c1 should remain valid")
	}
	if do(srv, c2, "GET", "/", nil, "").Code != 303 {
		t.Fatal("other session c2 should have been revoked")
	}

	// 4. Encrypted backup zip contains stash.db and zero plaintext
	fb, fct := form(map[string]string{"type": "file"}, "secret.bin", []byte("BACKUP-SECRET-BLOB-DATA"))
	do(srv, c1, "POST", "/items", fb, fct)

	bkpW := do(srv, c1, "GET", "/vault/backup", nil, "")
	if bkpW.Code != 200 || bkpW.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("backup failed: code=%d ct=%q", bkpW.Code, bkpW.Header().Get("Content-Type"))
	}
	zr, err := zip.NewReader(bytes.NewReader(bkpW.Body.Bytes()), int64(bkpW.Body.Len()))
	if err != nil {
		t.Fatalf("open backup zip: %v", err)
	}
	var hasDB, hasBlob bool
	for _, zf := range zr.File {
		if zf.Name == "stash.db" {
			hasDB = true
		}
		if strings.HasPrefix(zf.Name, "blobs/") {
			hasBlob = true
		}
		rc, _ := zf.Open()
		raw, _ := io.ReadAll(rc)
		rc.Close()
		if bytes.Contains(raw, []byte("CLI-PIPE-DATA")) || bytes.Contains(raw, []byte("BACKUP-SECRET-BLOB-DATA")) {
			t.Fatalf("plaintext leaked inside encrypted backup entry %s", zf.Name)
		}
	}
	if !hasDB || !hasBlob {
		t.Fatalf("backup zip missing entries: hasDB=%v hasBlob=%v", hasDB, hasBlob)
	}
}

func TestFileSectionPills(t *testing.T) {
	a, _ := testApp(t)
	srv := a.routes()
	c := login(t, srv)

	uploads := []struct {
		name, title string
	}{
		{"diagram.png", "ArchImg"},
		{"spec.pdf", "SpecDoc"},
		{"clip.mp4", "DemoVid"},
		{"backup.tar.gz", "TarArch"},
		{"id_ed25519", "RawKey"},
	}
	for _, u := range uploads {
		b, ct := form(map[string]string{"type": "file", "title": u.title}, u.name, []byte("DATA-"+u.name))
		if w := do(srv, c, "POST", "/items", b, ct); w.Code != 303 {
			t.Fatalf("upload %s: %d", u.name, w.Code)
		}
	}

	checks := []struct {
		sec, want, notWant string
	}{
		{"image", "ArchImg", "SpecDoc"},
		{"document", "SpecDoc", "ArchImg"},
		{"media", "DemoVid", "SpecDoc"},
		{"archive", "TarArch", "RawKey"},
	}
	for _, tc := range checks {
		html := do(srv, c, "GET", "/?type="+tc.sec, nil, "").Body.String()
		if !strings.Contains(html, tc.want) || strings.Contains(html, tc.notWant) {
			t.Fatalf("section %q filter failed: expected %q without %q", tc.sec, tc.want, tc.notWant)
		}
	}
	tabs := do(srv, c, "GET", "/?partial=tabs", nil, "").Body.String()
	for _, wantPill := range []string{
		`Images <span class="cnt">1</span>`,
		`Documents <span class="cnt">1</span>`,
		`Media <span class="cnt">1</span>`,
		`Archives <span class="cnt">1</span>`,
		`Files <span class="cnt">5</span>`,
		`All <span class="cnt">5</span>`,
	} {
		if !strings.Contains(tabs, wantPill) {
			t.Fatalf("tabs output missing %q:\n%s", wantPill, tabs)
		}
	}
}

func TestUIManagedAPITokens(t *testing.T) {
	a, dir := testApp(t)
	srv := a.routes()
	c := login(t, srv)

	// 1. Generate a named CLI API key via Vault UI endpoint
	tw := do(srv, c, "POST", "/vault/tokens", []byte("name=Prod+VPS"), "application/x-www-form-urlencoded")
	if tw.Code != 201 {
		t.Fatalf("create token failed: %d %s", tw.Code, tw.Body.String())
	}
	var created struct {
		Token string       `json:"token"`
		Info  APITokenInfo `json:"info"`
	}
	if err := json.Unmarshal(tw.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(created.Token, "stsh_") || len(created.Token) < 40 || created.Info.Name != "Prod VPS" {
		t.Fatalf("unexpected token response: %+v", created)
	}

	// 2. Raw token must NEVER be stored in SQLite or leaked by /vault/status
	dbBytes, _ := os.ReadFile(filepath.Join(dir, "stash.db"))
	if bytes.Contains(dbBytes, []byte(created.Token)) {
		t.Fatal("raw API token was stored in plaintext in stash.db")
	}
	stW := do(srv, c, "GET", "/vault/status", nil, "")
	if stW.Code != 200 || strings.Contains(stW.Body.String(), created.Token) || !strings.Contains(stW.Body.String(), "Prod VPS") {
		t.Fatalf("vault status leaked raw token or missed label: %s", stW.Body.String())
	}

	// 3. Generated key authenticates headless Bearer CLI uploads (no cookie / Origin needed)
	b, ct := form(map[string]string{"type": "snippet", "title": "HeadlessPush", "body": "PUSHED-WITH-UI-KEY"}, "", nil)
	pushReq := httptest.NewRequest("POST", "/items", bytes.NewReader(b))
	pushReq.Header.Set("Content-Type", ct)
	pushReq.Header.Set("Authorization", "Bearer "+created.Token)
	pushW := httptest.NewRecorder()
	srv.ServeHTTP(pushW, pushReq)
	if pushW.Code != 201 {
		t.Fatalf("bearer upload with UI key failed: %d %s", pushW.Code, pushW.Body.String())
	}

	// 4. Bearer token itself must NOT be allowed to mint new API keys or access /vault/status (RequireSession)
	escReq := httptest.NewRequest("POST", "/vault/tokens", strings.NewReader("name=Backdoor"))
	escReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	escReq.Header.Set("Authorization", "Bearer "+created.Token)
	escW := httptest.NewRecorder()
	srv.ServeHTTP(escW, escReq)
	if escW.Code != 401 {
		t.Fatalf("expected Bearer token to be rejected on session-only /vault/tokens, got %d", escW.Code)
	}

	// 5. Revoke key from Vault UI -> subsequent Bearer requests immediately fail with 401
	revW := do(srv, c, "POST", "/vault/tokens/"+itoa64(created.Info.ID)+"/revoke", nil, "")
	if revW.Code != 204 {
		t.Fatalf("revoke token failed: %d", revW.Code)
	}
	pushReq2 := httptest.NewRequest("POST", "/items", bytes.NewReader(b))
	pushReq2.Header.Set("Content-Type", ct)
	pushReq2.Header.Set("Authorization", "Bearer "+created.Token)
	pushW2 := httptest.NewRecorder()
	srv.ServeHTTP(pushW2, pushReq2)
	if pushW2.Code != 401 {
		t.Fatalf("expected 401 after revoking API key, got %d", pushW2.Code)
	}
}

func TestLoopbackProxyClientIPAndSessionRefresh(t *testing.T) {
	// Start without trusted proxy so login records 127.0.0.1, then enable loopback proxy trust
	// and verify /vault/status refreshes the session label to the real X-Forwarded-For IP and https base_url.
	a, _ := testAppWithProxy(t, "127.0.0.1,::1")
	srv := a.routes()

	// Simulate Caddy on 127.0.0.1 forwarding a client from 198.51.100.42 over HTTPS
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"pw"}}.Encode()))
	r.RemoteAddr = "127.0.0.1:44321"
	r.Host = "redmatter.fun"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "https://redmatter.fun")
	r.Header.Set("X-Forwarded-For", "198.51.100.42")
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/159.0.0.0")
	srv.ServeHTTP(w, r)

	var sessCookie *http.Cookie
	for _, ck := range w.Result().Cookies() {
		if ck.Name == cookieName {
			sessCookie = ck
		}
	}
	if sessCookie == nil || !sessCookie.Secure {
		t.Fatalf("expected Secure session cookie behind HTTPS proxy, got %+v", sessCookie)
	}

	// Simulate client roaming to a new IP (203.0.113.88) and opening /vault/status
	sw := httptest.NewRecorder()
	sr := httptest.NewRequest("GET", "/vault/status", nil)
	sr.RemoteAddr = "127.0.0.1:44322"
	sr.Host = "redmatter.fun"
	sr.Header.Set("X-Forwarded-For", "203.0.113.88")
	sr.Header.Set("X-Forwarded-Proto", "https")
	sr.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/159.0.0.0")
	sr.AddCookie(sessCookie)
	srv.ServeHTTP(sw, sr)

	body := sw.Body.String()
	if sw.Code != 200 || !strings.Contains(body, "203.0.113.88") || strings.Contains(body, "127.0.0.1") {
		t.Fatalf("expected real client IP 203.0.113.88 in session label, got: %s", body)
	}
	if !strings.Contains(body, `"base_url":"https://redmatter.fun"`) {
		t.Fatalf("expected https base_url behind Caddy, got: %s", body)
	}
}
