package server

import (
	"bytes"
	"mime/multipart"
	"net/http/httptest"
	"testing"
)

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
