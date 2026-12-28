package server

import (
	"bytes"
	"errors"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stash/internal/crypto"
	"stash/web"
)

const uploadMarker = "UPLOAD-PLAINTEXT-MARKER-"

func bigUploadApp(t *testing.T) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	h, err := crypto.HashPassword("pw")
	if err != nil {
		t.Fatal(err)
	}
	a, err := Open(dir, "admin", h, "0123456789abcdef-secret", 40<<20, "", web.Assets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	return a, dir
}

func filesIn(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

// multipartBody builds a form with the given fields, then one part per file.
func multipartBody(t *testing.T, fields [][2]string, fileField string, files ...[]byte) ([]byte, string) {
	t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	for _, f := range fields {
		_ = m.WriteField(f[0], f[1])
	}
	for _, data := range files {
		fw, err := m.CreateFormFile(fileField, "up.txt")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(data)
	}
	_ = m.Close()
	return b.Bytes(), m.FormDataContentType()
}

// hookReader calls at once, after n bytes were read.
type hookReader struct {
	r  io.Reader
	n  int
	at func() error
}

func (h *hookReader) Read(p []byte) (int, error) {
	if h.n <= 0 && h.at != nil {
		at := h.at
		h.at = nil
		if err := at(); err != nil {
			return 0, err
		}
	}
	n, err := h.r.Read(p)
	h.n -= n
	return n, err
}

func TestUploadsNeverTouchDiskInPlaintext(t *testing.T) {
	a, dir := bigUploadApp(t)
	srv := a.Routes()
	c := login(t, srv)
	// Any attempt to use a temporary file fails.
	t.Setenv("TMPDIR", filepath.Join(dir, "does-not-exist"))

	big := bytes.Repeat([]byte(uploadMarker), 12<<20/len(uploadMarker))
	for _, tc := range []struct {
		name, field string
		fields      [][2]string
		files       [][]byte
	}{
		{"file", "file", [][2]string{{"type", "file"}}, [][]byte{big}},
		{"bundle", "files", [][2]string{{"type", "bundle"}}, [][]byte{big, big}},
		{"folder", "files", [][2]string{{"type", "folder"}, {"name", "proj"}, {"paths", "proj/a.txt"}, {"paths", "proj/b.txt"}}, [][]byte{big, big}},
	} {
		body, ct := multipartBody(t, tc.fields, tc.field, tc.files...)
		checked := false
		r := httptest.NewRequest("POST", "/api/items", &hookReader{r: bytes.NewReader(body), n: len(body) / 2, at: func() error {
			checked = true
			if filesIn(t, filepath.Join(dir, "incoming")) == 0 {
				t.Errorf("%s: nothing on disk halfway, so this test proves nothing", tc.name)
			}
			return filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				b, err := os.ReadFile(p)
				if bytes.Contains(b, []byte(uploadMarker)) {
					t.Errorf("%s: plaintext in %s during upload", tc.name, p)
				}
				return err
			})
		}})
		r.Header.Set("Content-Type", ct)
		r.Header.Set("Origin", "http://example.com")
		r.AddCookie(c)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != 303 || !checked {
			t.Fatalf("%s: code=%d checked=%v %s", tc.name, w.Code, checked, w.Body.String())
		}
	}
	if n := filesIn(t, filepath.Join(dir, "incoming")); n != 0 {
		t.Fatalf("%d files left in incoming", n)
	}
	if w := do(srv, c, "GET", "/api/items/1/download", nil, ""); !bytes.Equal(w.Body.Bytes(), big) {
		t.Fatal("stored file differs from what was uploaded")
	}
	if w := do(srv, c, "GET", "/api/items/3/zip/entry?name=proj/b.txt", nil, ""); !bytes.Equal(w.Body.Bytes(), big) {
		t.Fatal("folder entry differs from what was uploaded")
	}
}

func TestFailedUploadsLeaveNothingBehind(t *testing.T) {
	a, dir := testApp(t) // 1 MiB limit
	srv := a.Routes()
	c := login(t, srv)
	small, over := []byte("small"), make([]byte, 1<<20+1)

	post := func(body io.Reader, ct, path string) int {
		r := httptest.NewRequest("POST", path, body)
		r.Header.Set("Content-Type", ct)
		r.Header.Set("Origin", "http://example.com")
		r.AddCookie(c)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		return w.Code
	}
	for name, tc := range map[string]struct {
		fields [][2]string
		field  string
		files  [][]byte
		want   int
	}{
		"file over limit":       {[][2]string{{"type", "file"}}, "file", [][]byte{over}, 413},
		"bundle over limit":     {[][2]string{{"type", "bundle"}}, "files", [][]byte{over[:600<<10], over[:600<<10]}, 413},
		"body over limit":       {[][2]string{{"type", "file"}}, "file", [][]byte{make([]byte, 3<<20)}, 413},
		"second file cut off":   {[][2]string{{"type", "bundle"}}, "files", [][]byte{small, make([]byte, 3<<20)}, 413},
		"unknown type":          {[][2]string{{"type", "nope"}}, "file", [][]byte{small}, 400},
		"folder without paths":  {[][2]string{{"type", "folder"}}, "files", [][]byte{small}, 400},
		"file in a text item":   {[][2]string{{"type", "snippet"}}, "file", [][]byte{small}, 400},
		"file under wrong name": {[][2]string{{"type", "file"}}, "other", [][]byte{small}, 400},
	} {
		body, ct := multipartBody(t, tc.fields, tc.field, tc.files...)
		if code := post(bytes.NewReader(body), ct, "/api/items"); code != tc.want {
			t.Errorf("%s: got %d, want %d", name, code, tc.want)
		}
	}
	body, ct := multipartBody(t, [][2]string{{"type", "file"}}, "file", over[:900<<10])
	dropped := &hookReader{r: bytes.NewReader(body), n: len(body) / 2, at: func() error { return errors.New("connection reset") }}
	if code := post(dropped, ct, "/api/items"); code != 400 {
		t.Errorf("dropped connection: got %d", code)
	}
	if code := post(strings.NewReader("garbage"), "multipart/form-data; boundary=x", "/api/items"); code != 400 {
		t.Errorf("malformed upload: got %d", code)
	}
	if code := post(strings.NewReader("garbage"), "multipart/form-data; boundary=x", "/share-target"); code != 303 {
		t.Errorf("malformed share: got %d", code)
	}
	if in, blobs := filesIn(t, filepath.Join(dir, "incoming")), filesIn(t, filepath.Join(dir, "blobs")); in+blobs != 0 {
		t.Fatalf("failed uploads left %d incoming and %d stored files", in, blobs)
	}
}

func TestLoginBodyIsCapped(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	fields := [][2]string{{"username", "admin"}, {"password", "pw"}}
	for _, path := range []string{"/login", "/api/auth/login"} {
		body, ct := multipartBody(t, fields, "junk", make([]byte, 40<<20))
		in := bytes.NewReader(body)
		r := httptest.NewRequest("POST", path, in)
		r.Header.Set("Content-Type", ct)
		r.Header.Set("Origin", "http://example.com")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if read := len(body) - in.Len(); w.Code != 400 || read > 2*maxLoginBody {
			t.Errorf("%s: code=%d after reading %d bytes", path, w.Code, read)
		}
		form := []byte("username=admin&password=pw")
		if w := do(srv, nil, "POST", path, form, "application/x-www-form-urlencoded"); w.Code != 200 && w.Code != 303 {
			t.Errorf("%s: normal form login failed: %d", path, w.Code)
		}
		body, ct = multipartBody(t, fields, "junk")
		if w := do(srv, nil, "POST", path, body, ct); w.Code != 200 && w.Code != 303 {
			t.Errorf("%s: multipart login failed: %d", path, w.Code)
		}
	}
}
