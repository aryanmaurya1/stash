package main

import (
	"archive/zip"
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testApp(t *testing.T) (*App, string) {
	dir := t.TempDir()
	h, _ := hashPassword("pw")
	a, err := newApp(dir, "admin", h, "0123456789abcdef-secret", 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.store.Close() })
	return a, dir
}

func login(t *testing.T, srv http.Handler) *http.Cookie {
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/login", strings.NewReader(url.Values{"username": {"admin"}, "password": {"pw"}}.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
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
	ct, _ := seal(k, []byte("hello"))
	if bytes.Contains(ct, []byte("hello")) {
		t.Fatal("plaintext leaked")
	}
	pt, err := open(k, ct)
	if err != nil || string(pt) != "hello" {
		t.Fatal("roundtrip", err)
	}
	ct[len(ct)-1] ^= 1
	if _, err := open(k, ct); err == nil {
		t.Fatal("tamper not detected")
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
}

func TestAuthRequired(t *testing.T) {
	a, _ := testApp(t)
	srv := a.routes()
	w := do(srv, nil, "GET", "/", nil, "")
	if w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatal("expected redirect", w.Code)
	}
	w = httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/login", strings.NewReader("username=admin&password=bad"))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	srv.ServeHTTP(w, r)
	if w.Code != 401 || !strings.Contains(w.Body.String(), "Invalid") {
		t.Fatal("bad login should fail", w.Code)
	}
	c := login(t, srv)
	if !c.HttpOnly || do(srv, c, "GET", "/", nil, "").Code != 200 {
		t.Fatal("login failed")
	}
	// expired / forged cookie
	if do(srv, &http.Cookie{Name: cookieName, Value: "x.1.y"}, "GET", "/", nil, "").Code != 303 {
		t.Fatal("forged cookie accepted")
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
	r := httptest.NewRequest("POST", "/items/1/delete", nil)
	r.AddCookie(c)
	r.Header.Set("Origin", "https://evil.example")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-origin accepted", w.Code)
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

	// upload text and audio files, edit file title, and verify preview endpoints
	for _, tc := range []struct {
		name, body, wantCT string
	}{
		{"notes.log", "line1\nline2", "text/plain; charset=utf-8"},
		{"clip.mp3", "ID3-fake-audio", "audio/"},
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
	if w := do(srv, c, "GET", "/items/2/preview", nil, ""); w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") || w.Body.String() != "line1\nline2" {
		t.Fatal("text preview", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	// audio preview
	if w := do(srv, c, "GET", "/items/3/preview", nil, ""); w.Code != 200 || w.Body.String() != "ID3-fake-audio" {
		t.Fatal("audio preview", w.Code, w.Body.String())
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
	// initially SECOND-ITEM (id 2) is above FIRST-ITEM (id 1)
	feed := do(srv, c, "GET", "/", nil, "").Body.String()
	if !(strings.Index(feed, "SECOND-ITEM") < strings.Index(feed, "FIRST-ITEM")) {
		t.Fatal("expected newest-first before pin")
	}

	// pin FIRST-ITEM (id 1) -> moves to top
	if w := do(srv, c, "POST", "/items/1/pin", nil, ""); w.Code != 303 {
		t.Fatal("pin", w.Code)
	}
	feed = do(srv, c, "GET", "/", nil, "").Body.String()
	if !(strings.Index(feed, "FIRST-ITEM") < strings.Index(feed, "SECOND-ITEM")) || !strings.Contains(feed, "★ Pinned") {
		t.Fatal("expected pinned item first")
	}

	// unpin FIRST-ITEM -> back to newest-first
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
	if strings.Contains(feed, `<pre class="code secret-val" data-masked="1">sk-super-secret-999`) {
		t.Fatal("secret plaintext should not be rendered inside pre")
	}
	if !strings.Contains(feed, "Secrets") || !strings.Contains(feed, "Reveal") {
		t.Fatal("expected Secrets tab and Reveal button")
	}
}
