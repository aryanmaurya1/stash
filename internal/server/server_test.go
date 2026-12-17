package server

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
	"strconv"
	"strings"
	"testing"
	"time"

	"stash/internal/auth"
	"stash/internal/config"
	"stash/internal/crypto"
	"stash/internal/store"
	"stash/web"
)

func testAppWithProxy(t *testing.T, trustedProxy string) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	h, err := crypto.HashPassword("pw")
	if err != nil {
		t.Fatal(err)
	}
	a, err := Open(dir, "admin", h, "0123456789abcdef-secret", 1<<20, trustedProxy, web.Assets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a, dir
}

func testApp(t *testing.T) (*App, string) {
	return testAppWithProxy(t, "")
}

func login(t *testing.T, srv http.Handler) *http.Cookie {
	t.Helper()
	w := httptest.NewRecorder()
	body, _ := json.Marshal(map[string]string{"username": "admin", "password": "pw"})
	r := httptest.NewRequest("POST", "/api/auth/login", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://example.com")
	srv.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("login status %d: %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == auth.CookieName {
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

type itemsAPIResp struct {
	Items   []apiVaultItem   `json:"items"`
	Counts  store.TypeCounts `json:"counts"`
	Tags    []store.TagCount `json:"tags"`
	Page    int              `json:"page"`
	HasMore bool             `json:"hasMore"`
}

func getItemsAPI(t *testing.T, srv http.Handler, c *http.Cookie, query string) itemsAPIResp {
	t.Helper()
	path := "/api/items"
	if query != "" {
		path += "?" + strings.TrimPrefix(query, "?")
	}
	w := do(srv, c, "GET", path, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET %s failed: %d %s", path, w.Code, w.Body.String())
	}
	var out itemsAPIResp
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return out
}

func form(fields map[string]string, fname string, content []byte) ([]byte, string) {
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for k, v := range fields {
		_ = m.WriteField(k, v)
	}
	if fname != "" {
		fw, _ := m.CreateFormFile("file", fname)
		_, _ = fw.Write(content)
	}
	_ = m.Close()
	return b.Bytes(), m.FormDataContentType()
}

func TestAuthRequiredAndLogoutRevocation(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()

	// Embedded Svelte SPA index.html is served at /
	spa := do(srv, nil, "GET", "/", nil, "")
	if spa.Code != 200 || !strings.Contains(spa.Body.String(), `<div id="app"></div>`) {
		t.Fatalf("expected Svelte SPA shell at /, got %d", spa.Code)
	}

	// API endpoints require authentication
	if w := do(srv, nil, "GET", "/api/auth/me", nil, ""); w.Code != 401 {
		t.Fatal("expected 401 from /api/auth/me", w.Code)
	}
	if w := do(srv, nil, "GET", "/api/items", nil, ""); w.Code != 401 {
		t.Fatal("expected 401 from /api/items", w.Code)
	}

	badLogin, _ := json.Marshal(map[string]string{"username": "admin", "password": "bad"})
	w := do(srv, nil, "POST", "/api/auth/login", badLogin, "application/json")
	if w.Code != 401 || !strings.Contains(w.Body.String(), "Invalid") {
		t.Fatal("bad login should fail", w.Code, w.Body.String())
	}

	c := login(t, srv)
	if !c.HttpOnly || do(srv, c, "GET", "/api/auth/me", nil, "").Code != 200 {
		t.Fatal("login failed")
	}
	if do(srv, &http.Cookie{Name: auth.CookieName, Value: "x.1.y"}, "GET", "/api/items", nil, "").Code != 401 {
		t.Fatal("forged cookie accepted")
	}

	lw := do(srv, c, "POST", "/api/auth/logout", nil, "")
	if lw.Code != 200 {
		t.Fatal("logout failed", lw.Code)
	}
	var cleared bool
	for _, ck := range lw.Result().Cookies() {
		if ck.Name == auth.CookieName && ck.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("logout did not set MaxAge < 0")
	}
	if do(srv, c, "GET", "/api/items", nil, "").Code != 401 {
		t.Fatal("revoked session cookie was still accepted")
	}
}

func TestLifecycle(t *testing.T) {
	a, dir := testApp(t)
	srv := a.Routes()
	c := login(t, srv)

	b, ct := form(map[string]string{"type": "snippet", "title": "ssh", "body": "SECRET-TEXT-123"}, "", nil)
	if w := do(srv, c, "POST", "/api/items", b, ct); w.Code != 303 && w.Code != 201 {
		t.Fatal("create snippet", w.Code)
	}
	b, ct = form(map[string]string{"type": "file"}, "../../etc/passwd", []byte("FILE-CONTENT-XYZ"))
	do(srv, c, "POST", "/api/items", b, ct)
	b, ct = form(map[string]string{"type": "note", "title": "n", "body": "hello world"}, "", nil)
	do(srv, c, "POST", "/api/items", b, ct)

	all := getItemsAPI(t, srv, c, "")
	if len(all.Items) != 3 || all.Items[0].Body != "hello world" || all.Items[2].Body != "SECRET-TEXT-123" {
		t.Fatalf("not newest-first: %+v", all.Items)
	}
	if filesOnly := getItemsAPI(t, srv, c, "type=file"); len(filesOnly.Items) != 1 {
		t.Fatal("type filter", len(filesOnly.Items))
	}
	if searchFile := getItemsAPI(t, srv, c, "q=passwd&type=file"); len(searchFile.Items) != 1 || searchFile.Items[0].Filename != "passwd" {
		t.Fatal("filename search", searchFile.Items)
	}
	if combined := getItemsAPI(t, srv, c, "q=secret-text&type=note"); len(combined.Items) != 0 {
		t.Fatal("combined filter leaked", combined.Items)
	}

	w := do(srv, c, "GET", "/api/items/2/download", nil, "")
	if w.Body.String() != "FILE-CONTENT-XYZ" || !strings.Contains(w.Header().Get("Content-Disposition"), "passwd") {
		t.Fatal("download", w.Header())
	}

	var found int
	_ = filepath.Walk(dir, func(p string, i os.FileInfo, _ error) error {
		if i != nil && !i.IsDir() {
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

	if w := do(srv, c, "POST", "/api/items/2/delete", nil, ""); w.Code != 303 && w.Code != 204 {
		t.Fatal("delete", w.Code)
	}
	blobs, _ = os.ReadDir(filepath.Join(dir, "blobs"))
	if len(blobs) != 0 || do(srv, c, "GET", "/api/items/2/download", nil, "").Code != 404 {
		t.Fatal("blob/item not removed")
	}
}

func TestCSRF(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)

	r := httptest.NewRequest("POST", "/api/items/1/delete", nil)
	r.AddCookie(c)
	r.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin accepted", w.Code)
	}

	r2 := httptest.NewRequest("POST", "/api/items/1/delete", nil)
	r2.AddCookie(c)
	w2 := httptest.NewRecorder()
	srv.ServeHTTP(w2, r2)
	if w2.Code != 403 {
		t.Fatal("missing origin headers should fail closed, got", w2.Code)
	}

	r3 := httptest.NewRequest("POST", "/api/items/1/delete", nil)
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
	srv := a.Routes()

	attempt := func(xff string) int {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"username":"admin","password":"wrong"}`))
		r.RemoteAddr = "127.0.0.1:54321"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("X-Forwarded-For", xff)
		srv.ServeHTTP(w, r)
		return w.Code
	}

	for i := 0; i < auth.MaxFailCount; i++ {
		if code := attempt("203.0.113.10"); code != 401 {
			t.Fatalf("attempt %d: got %d want 401", i, code)
		}
	}
	if code := attempt("203.0.113.10"); code != 429 {
		t.Fatalf("expected 429 for throttled IP, got %d", code)
	}
	if code := attempt("203.0.113.20"); code != 401 {
		t.Fatalf("different client IP behind proxy was locked out: got %d", code)
	}
}

func TestFolderUpload(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	_ = m.WriteField("type", "folder")
	_ = m.WriteField("name", "proj")
	for p, content := range map[string]string{"proj/a.txt": "AAA", "proj/sub/b.txt": "BBB", "../../evil.txt": "EEE"} {
		_ = m.WriteField("paths", p)
		fw, _ := m.CreateFormFile("files", "x")
		_, _ = fw.Write([]byte(content))
	}
	_ = m.Close()
	if w := do(srv, c, "POST", "/api/items", b.Bytes(), m.FormDataContentType()); w.Code != 303 && w.Code != 201 {
		t.Fatal("folder create", w.Code, w.Body.String())
	}
	w := do(srv, c, "GET", "/api/items/1/download", nil, "")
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
	out := renderMarkdown("# Hi\n\n```\nfunc a() {\n    indented\n}\n```\n\n<script>alert(1)</script>\n\n[x](javascript:alert(1))")
	if !strings.Contains(out, "<h1>Hi</h1>") || !strings.Contains(out, "    indented") {
		t.Fatal(out)
	}
	if strings.Contains(out, "<script>") || strings.Contains(out, `href="javascript:`) {
		t.Fatal("unsafe output", out)
	}
}

func TestEditAndPreview(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)

	sb, sct := form(map[string]string{"type": "snippet", "title": "Old", "body": "v1"}, "", nil)
	if w := do(srv, c, "POST", "/api/items", sb, sct); w.Code != 303 && w.Code != 201 {
		t.Fatal("create snippet", w.Code)
	}
	ef := url.Values{"title": {"New Title"}, "body": {"v2-updated"}}
	if w := do(srv, c, "POST", "/api/items/1/edit", []byte(ef.Encode()), "application/x-www-form-urlencoded"); w.Code != 303 && w.Code != 204 {
		t.Fatal("edit snippet", w.Code, w.Body.String())
	}
	bad := url.Values{"title": {"New Title"}, "body": {"   "}}
	if w := do(srv, c, "POST", "/api/items/1/edit", []byte(bad.Encode()), "application/x-www-form-urlencoded"); w.Code != 400 {
		t.Fatal("expected 400 for empty body, got", w.Code)
	}
	res := getItemsAPI(t, srv, c, "")
	if len(res.Items) != 1 || res.Items[0].Title != "New Title" || res.Items[0].Body != "v2-updated" {
		t.Fatalf("edited snippet mismatch: %+v", res.Items)
	}

	for _, tc := range []struct {
		name, body string
	}{
		{"notes.log", "line1\nline2"},
		{"clip.mp3", "ID3-fake-audio"},
		{"fake.mp4", "<!doctype html><html><body>hi</body></html>"},
	} {
		var b bytes.Buffer
		m := multipart.NewWriter(&b)
		_ = m.WriteField("type", "file")
		_ = m.WriteField("title", "orig")
		fw, _ := m.CreateFormFile("file", tc.name)
		_, _ = fw.Write([]byte(tc.body))
		_ = m.Close()
		if w := do(srv, c, "POST", "/api/items", b.Bytes(), m.FormDataContentType()); w.Code != 303 && w.Code != 201 {
			t.Fatal("upload", tc.name, w.Code)
		}
	}

	rf := url.Values{"title": {"Renamed Log"}}
	if w := do(srv, c, "POST", "/api/items/2/edit", []byte(rf.Encode()), "application/x-www-form-urlencoded"); w.Code != 303 && w.Code != 204 {
		t.Fatal("edit file title", w.Code)
	}
	res = getItemsAPI(t, srv, c, "type=file")
	var foundLog, foundAudio bool
	for _, it := range res.Items {
		if it.ID == 2 && it.Title == "Renamed Log" && it.MediaKind == "text" {
			foundLog = true
		}
		if it.ID == 3 && it.MediaKind == "audio" {
			foundAudio = true
		}
	}
	if !foundLog || !foundAudio {
		t.Fatalf("expected renamed text file and audio mediaKind in API items: %+v", res.Items)
	}

	if w := do(srv, c, "GET", "/api/items/2/preview", nil, ""); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || w.Header().Get("Cache-Control") != "no-store" || w.Body.String() != "line1\nline2" {
		t.Fatal("text preview", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
	}
	if w := do(srv, c, "GET", "/api/items/3/preview", nil, ""); w.Code != 200 || w.Header().Get("Content-Type") != "audio/mpeg" || w.Body.String() != "ID3-fake-audio" {
		t.Fatal("audio preview", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	if w := do(srv, c, "GET", "/api/items/4/preview", nil, ""); w.Code != 200 || w.Header().Get("Content-Type") != "video/mp4" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("mp4 preview MIME/cache", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
	}
}

func TestPinItem(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)

	for _, body := range []string{"FIRST-ITEM", "SECOND-ITEM"} {
		b, ct := form(map[string]string{"type": "snippet", "body": body}, "", nil)
		if w := do(srv, c, "POST", "/api/items", b, ct); w.Code != 303 && w.Code != 201 {
			t.Fatal("create", w.Code)
		}
	}
	res := getItemsAPI(t, srv, c, "")
	if res.Items[0].Body != "SECOND-ITEM" || res.Items[1].Body != "FIRST-ITEM" {
		t.Fatal("expected newest-first before pin")
	}

	if w := do(srv, c, "POST", "/api/items/1/pin", nil, ""); w.Code != 303 && w.Code != 204 {
		t.Fatal("pin", w.Code)
	}
	res = getItemsAPI(t, srv, c, "")
	if res.Items[0].Body != "FIRST-ITEM" || !res.Items[0].Pinned {
		t.Fatal("expected pinned item first")
	}

	if w := do(srv, c, "POST", "/api/items/1/pin", nil, ""); w.Code != 303 && w.Code != 204 {
		t.Fatal("unpin", w.Code)
	}
	res = getItemsAPI(t, srv, c, "")
	if res.Items[0].Body != "SECOND-ITEM" || res.Items[1].Pinned {
		t.Fatal("expected newest-first after unpin")
	}
}

func TestSecretText(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)

	b, ct := form(map[string]string{"type": "secret", "title": "API Key", "body": "sk-super-secret-999"}, "", nil)
	if w := do(srv, c, "POST", "/api/items", b, ct); w.Code != 303 && w.Code != 201 {
		t.Fatal("create secret", w.Code)
	}

	rawResp := do(srv, c, "GET", "/api/items?type=secret", nil, "").Body.String()
	if strings.Contains(rawResp, "sk-super-secret-999") {
		t.Fatal("secret plaintext leaked into /api/items JSON response")
	}
	res := getItemsAPI(t, srv, c, "type=secret")
	if len(res.Items) != 1 || res.Items[0].Type != "secret" || res.Items[0].Body != "" || res.Counts.Secrets != 1 {
		t.Fatalf("unexpected secret list response: %+v", res)
	}

	bw := do(srv, c, "GET", "/api/items/1/body", nil, "")
	if bw.Code != 200 || bw.Body.String() != "sk-super-secret-999" || bw.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("body endpoint: code=%d body=%q cc=%q", bw.Code, bw.Body.String(), bw.Header().Get("Cache-Control"))
	}
}

func TestSecurityHeadersAndPlaceholders(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	w := do(srv, nil, "GET", "/", nil, "")
	csp := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "base-uri 'none'") || !strings.Contains(csp, "form-action 'self'") {
		t.Fatalf("CSP missing directives: %q", csp)
	}
	if !config.IsPlaceholder("<your-password>") || !config.IsPlaceholder("<long-random-string-at-least-16-chars>") || config.IsPlaceholder("real-secret-value-1234") {
		t.Fatal("IsPlaceholder check failed")
	}
}

func TestImageThumbnail(t *testing.T) {
	a, dir := testApp(t)
	srv := a.Routes()
	c := login(t, srv)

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
	if w := do(srv, c, "POST", "/api/items", b, ct); w.Code != 303 && w.Code != 201 {
		t.Fatal("upload image", w.Code)
	}

	res := getItemsAPI(t, srv, c, "")
	if len(res.Items) != 1 || res.Items[0].MediaKind != "image" {
		t.Fatalf("expected image mediaKind in API list: %+v", res.Items)
	}

	tw := do(srv, c, "GET", "/api/items/1/thumb", nil, "")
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

	blobs, _ := os.ReadDir(filepath.Join(dir, "blobs"))
	if len(blobs) != 2 {
		t.Fatalf("expected blob + encrypted thumb on disk, got %d files", len(blobs))
	}

	if w := do(srv, c, "POST", "/api/items/1/delete", nil, ""); w.Code != 303 && w.Code != 204 {
		t.Fatal("delete", w.Code)
	}
	blobs, _ = os.ReadDir(filepath.Join(dir, "blobs"))
	if len(blobs) != 0 {
		t.Fatalf("expected 0 blobs after delete, got %d", len(blobs))
	}
}

func TestQREndpoint(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)
	b, ct := form(map[string]string{"type": "snippet", "title": "WiFi", "body": "WIFI:S:Home;T:WPA;P:secret;;"}, "", nil)
	do(srv, c, "POST", "/api/items", b, ct)

	qw := do(srv, c, "GET", "/api/items/1/qr", nil, "")
	if qw.Code != 200 || !strings.HasPrefix(qw.Header().Get("Content-Type"), "image/svg+xml") || !strings.Contains(qw.Body.String(), "<svg") {
		t.Fatalf("qr endpoint failed: code=%d ct=%q", qw.Code, qw.Header().Get("Content-Type"))
	}
}

func TestTTLExpirationAndBurnAfterRead(t *testing.T) {
	a, dir := testApp(t)
	srv := a.Routes()
	c := login(t, srv)

	idExp, err := a.Store().AddFileOpts("Temp", "expired.txt", strings.NewReader("GONE-SOON"), store.ItemOpts{
		ExpiresAt: time.Now().Add(-5 * time.Second),
	})
	if err != nil || idExp == 0 {
		t.Fatalf("AddFileOpts expired: %v", err)
	}
	if _, err := a.Store().Get(idExp); err == nil {
		t.Fatal("expected expired item to be purged on Get")
	}
	if blobs, _ := os.ReadDir(filepath.Join(dir, "blobs")); len(blobs) != 0 {
		t.Fatalf("expected expired blob removed from disk, got %d", len(blobs))
	}

	b, ct := form(map[string]string{"type": "snippet", "title": "OneTime", "body": "BURN-PAYLOAD-777", "burn": "1"}, "", nil)
	if w := do(srv, c, "POST", "/api/items", b, ct); w.Code != 303 && w.Code != 201 {
		t.Fatal("create burn text", w.Code)
	}
	listJSON := do(srv, c, "GET", "/api/items", nil, "").Body.String()
	if strings.Contains(listJSON, "BURN-PAYLOAD-777") {
		t.Fatal("burn-after-read plaintext leaked in /api/items JSON")
	}
	items, _, _ := a.Store().List("", "", 10, 0)
	if len(items) != 1 {
		t.Fatalf("expected 1 item, got %d", len(items))
	}
	burnID := strconv.FormatInt(items[0].ID, 10)

	if w := do(srv, c, "GET", "/api/items/"+burnID+"/body", nil, ""); w.Code != http.StatusConflict {
		t.Fatalf("expected 409 without ?burn=1, got %d", w.Code)
	}
	bw := do(srv, c, "GET", "/api/items/"+burnID+"/body?burn=1", nil, "")
	if bw.Code != 200 || bw.Body.String() != "BURN-PAYLOAD-777" || bw.Header().Get("X-Stash-Burned") != "1" {
		t.Fatalf("burn body read failed: code=%d body=%q", bw.Code, bw.Body.String())
	}
	if w := do(srv, c, "GET", "/api/items/"+burnID+"/body?burn=1", nil, ""); w.Code != 404 {
		t.Fatalf("expected 404 after burn, got %d", w.Code)
	}

	fb, fct := form(map[string]string{"type": "file", "title": "BurnKey", "burn": "1"}, "id_ed25519", []byte("SSH-PRIVATE-BURN-KEY"))
	if w := do(srv, c, "POST", "/api/items", fb, fct); w.Code != 303 && w.Code != 201 {
		t.Fatal("create burn file", w.Code)
	}
	items, _, _ = a.Store().List("", "", 10, 0)
	fID := strconv.FormatInt(items[0].ID, 10)
	if w := do(srv, c, "GET", "/api/items/"+fID+"/preview", nil, ""); w.Code != 404 {
		t.Fatalf("burn file should block preview, got %d", w.Code)
	}
	dw := do(srv, c, "GET", "/api/items/"+fID+"/download", nil, "")
	if dw.Code != 200 || dw.Body.String() != "SSH-PRIVATE-BURN-KEY" {
		t.Fatalf("burn file download failed: %d", dw.Code)
	}
	if w := do(srv, c, "GET", "/api/items/"+fID+"/download", nil, ""); w.Code != 404 {
		t.Fatalf("expected 404 on second download of burned file, got %d", w.Code)
	}
	if blobs, _ := os.ReadDir(filepath.Join(dir, "blobs")); len(blobs) != 0 {
		t.Fatalf("expected burned file blob deleted from disk, got %d", len(blobs))
	}
}

func TestTagsSortingFilteredCountsAndChecklist(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)

	b1, ct1 := form(map[string]string{"type": "snippet", "title": "Zeta", "body": "short", "tags": "#SSH, Prod"}, "", nil)
	do(srv, c, "POST", "/api/items", b1, ct1)

	mdBody := "# Runbook\n- [ ] First task\n```\n- [ ] Ignored fenced task\n```\n- [x] Second task"
	b2, ct2 := form(map[string]string{"type": "note", "title": "Alpha", "body": mdBody, "tags": "prod, ops"}, "", nil)
	do(srv, c, "POST", "/api/items", b2, ct2)

	tagRes := getItemsAPI(t, srv, c, "tag=ssh")
	if len(tagRes.Items) != 1 || tagRes.Items[0].Title != "Zeta" || tagRes.Counts.All != 1 {
		t.Fatalf("tag filter or counts failed: %+v", tagRes)
	}

	sortedRes := getItemsAPI(t, srv, c, "sort=title")
	if len(sortedRes.Items) != 2 || sortedRes.Items[0].Title != "Alpha" || sortedRes.Items[1].Title != "Zeta" {
		t.Fatalf("sort=title failed: %+v", sortedRes.Items)
	}

	if w := do(srv, c, "POST", "/api/items/2/toggle-task", []byte("index=0"), "application/x-www-form-urlencoded"); w.Code != 204 {
		t.Fatalf("toggle task 0: %d %s", w.Code, w.Body.String())
	}
	if w := do(srv, c, "POST", "/api/items/2/toggle-task", []byte("index=1"), "application/x-www-form-urlencoded"); w.Code != 204 {
		t.Fatalf("toggle task 1: %d %s", w.Code, w.Body.String())
	}
	it, err := a.Store().Get(2)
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
	srv := a.Routes()
	c := login(t, srv)

	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	_ = m.WriteField("type", "folder")
	_ = m.WriteField("name", "bundle")
	for p, content := range map[string]string{"bundle/main.go": "package main", "bundle/sub/readme.md": "# Hello"} {
		_ = m.WriteField("paths", p)
		fw, _ := m.CreateFormFile("files", "x")
		_, _ = fw.Write([]byte(content))
	}
	_ = m.Close()
	do(srv, c, "POST", "/api/items", b.Bytes(), m.FormDataContentType())

	zw := do(srv, c, "GET", "/api/items/1/zip", nil, "")
	if zw.Code != 200 || !strings.Contains(zw.Body.String(), "bundle/main.go") || !strings.Contains(zw.Body.String(), "bundle/sub/readme.md") {
		t.Fatalf("zip list failed: code=%d body=%s", zw.Code, zw.Body.String())
	}
	ew := do(srv, c, "GET", "/api/items/1/zip/entry?name="+url.QueryEscape("bundle/main.go"), nil, "")
	if ew.Code != 200 || ew.Body.String() != "package main" || !strings.Contains(ew.Header().Get("Content-Disposition"), "main.go") {
		t.Fatalf("zip single entry download failed: code=%d body=%q", ew.Code, ew.Body.String())
	}

	db, dct := form(map[string]string{"type": "file"}, "Dockerfile", []byte("FROM scratch"))
	do(srv, c, "POST", "/api/items", db, dct)
	pw := do(srv, c, "GET", "/api/items/2/preview", nil, "")
	if pw.Code != 200 || !strings.HasPrefix(pw.Header().Get("Content-Type"), "text/plain") || pw.Body.String() != "FROM scratch" {
		t.Fatalf("Dockerfile preview failed: %d %q", pw.Code, pw.Header().Get("Content-Type"))
	}

	pb, pct := form(map[string]string{"type": "file"}, "doc.pdf", []byte("%PDF-1.7 fake"))
	do(srv, c, "POST", "/api/items", pb, pct)
	pdfW := do(srv, c, "GET", "/api/items/3/preview", nil, "")
	if pdfW.Code != 200 || pdfW.Header().Get("Content-Type") != "application/pdf" || pdfW.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("PDF preview headers failed: code=%d ct=%q xfo=%q", pdfW.Code, pdfW.Header().Get("Content-Type"), pdfW.Header().Get("X-Frame-Options"))
	}
}

func TestScopedSharesBotSafe(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)

	b, ct := form(map[string]string{"type": "secret", "title": "DeployToken", "body": "SHARED-SECRET-9000"}, "", nil)
	do(srv, c, "POST", "/api/items", b, ct)

	tok, sh, err := a.Store().CreateShare(1, time.Hour, 1)
	if err != nil || sh.ID == 0 {
		t.Fatalf("CreateShare: %v", err)
	}

	// Multiple GET hits (preview bots + SPA inspect) must neither leak plaintext nor consume views.
	for i := 0; i < 3; i++ {
		gw := do(srv, nil, "GET", "/s/"+tok, nil, "")
		if gw.Code != 200 || strings.Contains(gw.Body.String(), "SHARED-SECRET-9000") {
			t.Fatalf("GET share landing leaked or failed on hit %d: code=%d", i, gw.Code)
		}
		iw := do(srv, nil, "GET", "/api/shares/"+tok, nil, "")
		if iw.Code != 200 || strings.Contains(iw.Body.String(), "SHARED-SECRET-9000") {
			t.Fatalf("GET /api/shares inspect leaked or failed on hit %d: code=%d", i, iw.Code)
		}
	}

	if qrw := do(srv, nil, "GET", "/s/"+tok+"?qr=1", nil, ""); qrw.Code != 200 || !strings.Contains(qrw.Body.String(), "<svg") {
		t.Fatalf("share QR failed: %d", qrw.Code)
	}

	cw := do(srv, nil, "POST", "/api/shares/"+tok+"/consume", nil, "")
	if cw.Code != 200 || !strings.Contains(cw.Body.String(), "SHARED-SECRET-9000") {
		t.Fatalf("consume share failed: code=%d body=%q", cw.Code, cw.Body.String())
	}

	if w := do(srv, nil, "POST", "/api/shares/"+tok+"/consume", nil, ""); w.Code != 404 {
		t.Fatalf("expected 404 on exhausted one-time share, got %d", w.Code)
	}
	if w := do(srv, nil, "GET", "/s/"+tok, nil, ""); w.Code != 404 {
		t.Fatalf("expected 404 status on exhausted share landing, got %d", w.Code)
	}
}

func TestPWAShareTargetSessionsAndBackup(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()

	b, ct := form(map[string]string{"type": "snippet", "title": "NoBearer", "body": "NO-BEARER-DATA"}, "", nil)
	r := httptest.NewRequest("POST", "/api/items", bytes.NewReader(b))
	r.Header.Set("Content-Type", ct)
	r.Header.Set("Authorization", "Bearer some-token-0123456789abcdef")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != 401 {
		t.Fatalf("expected 401 on unauthenticated request with Bearer header, got %d", w.Code)
	}

	c1 := login(t, srv)
	c2 := login(t, srv)

	var sb bytes.Buffer
	mw := multipart.NewWriter(&sb)
	_ = mw.WriteField("title", "Shared Article")
	_ = mw.WriteField("url", "https://example.org/post")
	_ = mw.Close()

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

	stW := do(srv, c1, "GET", "/api/vault/status", nil, "")
	if stW.Code != 200 || !strings.Contains(stW.Body.String(), `"active_sessions":2`) {
		t.Fatalf("vault status failed: code=%d body=%s", stW.Code, stW.Body.String())
	}
	if rw := do(srv, c1, "POST", "/api/vault/sessions/revoke-others", nil, ""); rw.Code != 200 {
		t.Fatalf("revoke-others failed: %d", rw.Code)
	}
	if do(srv, c1, "GET", "/api/items", nil, "").Code != 200 {
		t.Fatal("current session c1 should remain valid")
	}
	if do(srv, c2, "GET", "/api/items", nil, "").Code != 401 {
		t.Fatal("other session c2 should have been revoked")
	}

	fb, fct := form(map[string]string{"type": "file"}, "secret.bin", []byte("BACKUP-SECRET-BLOB-DATA"))
	do(srv, c1, "POST", "/api/items", fb, fct)

	bkpW := do(srv, c1, "GET", "/api/vault/backup", nil, "")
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
		if bytes.Contains(raw, []byte("https://example.org/post")) || bytes.Contains(raw, []byte("BACKUP-SECRET-BLOB-DATA")) {
			t.Fatalf("plaintext leaked inside encrypted backup entry %s", zf.Name)
		}
	}
	if !hasDB || !hasBlob {
		t.Fatalf("backup zip missing entries: hasDB=%v hasBlob=%v", hasDB, hasBlob)
	}
}

func TestFileSectionPills(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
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
		if w := do(srv, c, "POST", "/api/items", b, ct); w.Code != 303 && w.Code != 201 {
			t.Fatalf("upload %s: %d", u.name, w.Code)
		}
	}

	checks := []struct {
		sec, want string
	}{
		{"image", "ArchImg"},
		{"document", "SpecDoc"},
		{"media", "DemoVid"},
		{"archive", "TarArch"},
	}
	for _, tc := range checks {
		res := getItemsAPI(t, srv, c, "type="+tc.sec)
		if len(res.Items) != 1 || res.Items[0].Title != tc.want {
			t.Fatalf("section %q filter failed: got %+v", tc.sec, res.Items)
		}
	}
	all := getItemsAPI(t, srv, c, "")
	if all.Counts.Images != 1 || all.Counts.Documents != 1 || all.Counts.Media != 1 || all.Counts.Archives != 1 || all.Counts.Files != 5 || all.Counts.All != 5 {
		t.Fatalf("counts mismatch: %+v", all.Counts)
	}
}

func TestLoopbackProxyClientIPAndSessionRefresh(t *testing.T) {
	a, _ := testAppWithProxy(t, "127.0.0.1,::1")
	srv := a.Routes()

	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/auth/login", strings.NewReader(`{"username":"admin","password":"pw"}`))
	r.RemoteAddr = "127.0.0.1:44321"
	r.Host = "redmatter.fun"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "https://redmatter.fun")
	r.Header.Set("X-Forwarded-For", "198.51.100.42")
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Chrome/159.0.0.0")
	srv.ServeHTTP(w, r)

	var sessCookie *http.Cookie
	for _, ck := range w.Result().Cookies() {
		if ck.Name == auth.CookieName {
			sessCookie = ck
		}
	}
	if sessCookie == nil || !sessCookie.Secure {
		t.Fatalf("expected Secure session cookie behind HTTPS proxy, got %+v", sessCookie)
	}

	sw := httptest.NewRecorder()
	sr := httptest.NewRequest("GET", "/api/vault/status", nil)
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

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 24, 24))
	for y := 0; y < 24; y++ {
		for x := 0; x < 24; x++ {
			img.Set(x, y, color.RGBA{R: 245, G: 158, B: 11, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func bundleForm(fields map[string]string, files []struct {
	name string
	data []byte
}) ([]byte, string) {
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for k, v := range fields {
		_ = m.WriteField(k, v)
	}
	for _, f := range files {
		_ = m.WriteField("names", f.name)
		fw, _ := m.CreateFormFile("files", f.name)
		_, _ = fw.Write(f.data)
	}
	_ = m.Close()
	return b.Bytes(), m.FormDataContentType()
}

func TestBundleCardLifecycle(t *testing.T) {
	a, dir := testApp(t)
	srv := a.Routes()
	c := login(t, srv)

	pngBytes := makeTestPNG(t)
	txt1 := []byte("BUNDLE-SECRET-ALPHA-111")
	txt2 := []byte("BUNDLE-SECRET-BETA-222")

	b, ct := bundleForm(
		map[string]string{"type": "bundle", "title": "Release Assets", "tags": "release,ops"},
		[]struct {
			name string
			data []byte
		}{
			{"shot.png", pngBytes},
			{"notes.txt", txt1},
			{"notes.txt", txt2},
		},
	)
	r := httptest.NewRequest("POST", "/api/items", bytes.NewReader(b))
	r.Header.Set("Content-Type", ct)
	r.Header.Set("Origin", "http://example.com")
	r.Header.Set("Accept", "application/json")
	r.AddCookie(c)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != http.StatusCreated {
		t.Fatalf("create bundle failed: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == 0 {
		t.Fatalf("bad create response: %v %s", err, w.Body.String())
	}

	res := getItemsAPI(t, srv, c, "")
	if len(res.Items) != 1 || res.Items[0].Type != "bundle" || res.Items[0].Title != "Release Assets" || len(res.Items[0].Files) != 3 {
		t.Fatalf("expected 1 bundle item with 3 files, got %+v", res.Items)
	}

	_ = filepath.Walk(dir, func(p string, info os.FileInfo, _ error) error {
		if info != nil && !info.IsDir() {
			raw, _ := os.ReadFile(p)
			if bytes.Contains(raw, txt1) || bytes.Contains(raw, txt2) {
				t.Errorf("bundle plaintext leaked in %s", p)
			}
		}
		return nil
	})

	for _, query := range []string{"type=file", "type=image", "type=document", "q=shot.png", "tag=release"} {
		qRes := getItemsAPI(t, srv, c, query)
		if len(qRes.Items) != 1 {
			t.Fatalf("query %s: expected 1 bundle card, got %d", query, len(qRes.Items))
		}
	}
	if mediaRes := getItemsAPI(t, srv, c, "type=media"); len(mediaRes.Items) != 0 {
		t.Fatalf("expected 0 cards in media filter, got %d", len(mediaRes.Items))
	}

	it, err := a.Store().Get(created.ID)
	if err != nil || len(it.Files) != 3 {
		t.Fatalf("Get bundle: err=%v files=%d", err, len(it.Files))
	}
	idStr := strconv.FormatInt(it.ID, 10)
	imgFID := strconv.FormatInt(it.Files[0].ID, 10)
	txtFID := strconv.FormatInt(it.Files[1].ID, 10)

	tw := do(srv, c, "GET", "/api/items/"+idStr+"/files/"+imgFID+"/thumb", nil, "")
	if tw.Code != 200 || tw.Header().Get("Content-Type") != "image/jpeg" || tw.Body.Len() == 0 {
		t.Fatalf("bundle image thumb failed: %d %s", tw.Code, tw.Header().Get("Content-Type"))
	}
	pw := do(srv, c, "GET", "/api/items/"+idStr+"/files/"+txtFID+"/preview", nil, "")
	if pw.Code != 200 || pw.Body.String() != string(txt1) {
		t.Fatalf("bundle text preview failed: %d %q", pw.Code, pw.Body.String())
	}
	dw := do(srv, c, "GET", "/api/items/"+idStr+"/files/"+txtFID+"/download", nil, "")
	if dw.Code != 200 || !bytes.Equal(dw.Body.Bytes(), txt1) || !strings.Contains(dw.Header().Get("Content-Disposition"), "notes.txt") {
		t.Fatalf("bundle single file download failed: %d", dw.Code)
	}

	zw := do(srv, c, "GET", "/api/items/"+idStr+"/download", nil, "")
	if zw.Code != 200 || !strings.Contains(zw.Header().Get("Content-Disposition"), "Release Assets.zip") {
		t.Fatalf("bundle zip download failed: %d %v", zw.Code, zw.Header())
	}
	zr, err := zip.NewReader(bytes.NewReader(zw.Body.Bytes()), int64(zw.Body.Len()))
	if err != nil || len(zr.File) != 3 {
		t.Fatalf("bundle zip parse: err=%v count=%d", err, len(zr.File))
	}
	zipContents := map[string][]byte{}
	for _, zf := range zr.File {
		rc, _ := zf.Open()
		data, _ := io.ReadAll(rc)
		rc.Close()
		zipContents[zf.Name] = data
	}
	if !bytes.Equal(zipContents["shot.png"], pngBytes) ||
		!bytes.Equal(zipContents["notes.txt"], txt1) ||
		!bytes.Equal(zipContents["notes (2).txt"], txt2) {
		t.Fatalf("unexpected bundle zip entries: %v", len(zipContents))
	}

	ew := do(srv, c, "POST", "/api/items/"+idStr+"/edit",
		[]byte(url.Values{"title": {"Updated Bundle"}, "tags": {"updated"}, "ttl": {"1h"}}.Encode()),
		"application/x-www-form-urlencoded")
	if ew.Code != 303 && ew.Code != 204 {
		t.Fatalf("bundle edit failed: %d %s", ew.Code, ew.Body.String())
	}

	sw := do(srv, c, "POST", "/api/items/"+idStr+"/share",
		[]byte("ttl=1h&max_views=1"), "application/x-www-form-urlencoded")
	if sw.Code != http.StatusCreated {
		t.Fatalf("bundle share create failed: %d", sw.Code)
	}
	var shResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(sw.Body.Bytes(), &shResp)
	inspectW := do(srv, nil, "GET", "/api/shares/"+shResp.Token, nil, "")
	if inspectW.Code != 200 || !strings.Contains(inspectW.Body.String(), `"shot.png"`) {
		t.Fatalf("bundle share inspect failed: %d %s", inspectW.Code, inspectW.Body.String())
	}
	consumed := do(srv, nil, "POST", "/s/"+shResp.Token, nil, "")
	if consumed.Code != 200 || consumed.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("bundle share consume failed: %d %s", consumed.Code, consumed.Header().Get("Content-Type"))
	}

	if delW := do(srv, c, "POST", "/api/items/"+idStr+"/delete", nil, ""); delW.Code != 303 && delW.Code != 204 {
		t.Fatalf("bundle delete failed: %d", delW.Code)
	}
	blobs, _ := os.ReadDir(filepath.Join(dir, "blobs"))
	if len(blobs) != 0 {
		t.Fatalf("expected 0 blobs after bundle delete, got %d", len(blobs))
	}

	bb, bct := bundleForm(
		map[string]string{"type": "bundle", "title": "BurnBundle", "burn": "1"},
		[]struct {
			name string
			data []byte
		}{
			{"a.txt", []byte("burn-1")},
			{"b.txt", []byte("burn-2")},
		},
	)
	br := httptest.NewRequest("POST", "/api/items", bytes.NewReader(bb))
	br.Header.Set("Content-Type", bct)
	br.Header.Set("Origin", "http://example.com")
	br.Header.Set("Accept", "application/json")
	br.AddCookie(c)
	bw := httptest.NewRecorder()
	srv.ServeHTTP(bw, br)
	var burnCreated struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(bw.Body.Bytes(), &burnCreated)
	burnIt, _ := a.Store().Get(burnCreated.ID)
	burnIDStr := strconv.FormatInt(burnCreated.ID, 10)
	if peek := do(srv, c, "GET", "/api/items/"+burnIDStr+"/files/"+strconv.FormatInt(burnIt.Files[0].ID, 10)+"/download", nil, ""); peek.Code != 404 {
		t.Fatalf("burn bundle per-file peek should 404, got %d", peek.Code)
	}
	burnDL := do(srv, c, "GET", "/api/items/"+burnIDStr+"/download", nil, "")
	if burnDL.Code != 200 || burnDL.Header().Get("X-Stash-Burned") != "1" {
		t.Fatalf("burn bundle download failed: %d", burnDL.Code)
	}
	if after := do(srv, c, "GET", "/api/items/"+burnIDStr+"/download", nil, ""); after.Code != 404 {
		t.Fatalf("expected 404 after burn download, got %d", after.Code)
	}
	blobs, _ = os.ReadDir(filepath.Join(dir, "blobs"))
	if len(blobs) != 0 {
		t.Fatalf("expected 0 blobs after burn bundle download, got %d", len(blobs))
	}

	var pb bytes.Buffer
	pm := multipart.NewWriter(&pb)
	_ = pm.WriteField("title", "Mobile Photos")
	fw1, _ := pm.CreateFormFile("files", "p1.txt")
	_, _ = fw1.Write([]byte("one"))
	fw2, _ := pm.CreateFormFile("files", "p2.txt")
	_, _ = fw2.Write([]byte("two"))
	_ = pm.Close()
	if pwShare := do(srv, c, "POST", "/share-target", pb.Bytes(), pm.FormDataContentType()); pwShare.Code != 303 {
		t.Fatalf("pwa share-target failed: %d", pwShare.Code)
	}
	afterShare := getItemsAPI(t, srv, c, "")
	if len(afterShare.Items) != 1 || afterShare.Items[0].Type != "bundle" {
		t.Fatalf("expected 1 bundle card from multi-file PWA share, got %+v", afterShare.Items)
	}
}
