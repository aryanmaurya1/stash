package server

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"stash/internal/store"
)

// fetch makes a request to a real server, where a dropped connection shows up as a read error.
func fetch(t *testing.T, srv *httptest.Server, c *http.Cookie, path string) (int, []byte, error) {
	t.Helper()
	r, _ := http.NewRequest("GET", srv.URL+path, nil)
	r.AddCookie(c)
	resp, err := srv.Client().Do(r)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return resp.StatusCode, b, err
}

func TestIncompleteDownloadsFailVisibly(t *testing.T) {
	a, dir := bigUploadApp(t)
	srv := httptest.NewServer(a.Routes())
	defer srv.Close()
	c := login(t, a.Routes())

	var ups []*store.Upload
	for i := range 4 {
		u, err := a.store.ReceiveUpload(fmt.Sprintf("f%d.zip", i), bytes.NewReader(make([]byte, 1<<20)))
		if err != nil {
			t.Fatal(err)
		}
		ups = append(ups, u)
	}
	id, err := a.store.AddUploadBundle("b", ups, store.ItemOpts{})
	if err != nil {
		t.Fatal(err)
	}
	it, _ := a.store.Get(id)
	path := fmt.Sprintf("/api/items/%d/download", id)
	if code, b, err := fetch(t, srv, c, path); code != 200 || err != nil || len(b) < 4<<20 {
		t.Fatalf("intact bundle: %d, %d bytes, %v", code, len(b), err)
	}
	if code, b, err := fetch(t, srv, c, "/api/vault/backup"); code != 200 || err != nil || len(b) < 4<<20 {
		t.Fatalf("intact backup: %d, %d bytes, %v", code, len(b), err)
	}

	// Damage the middle of the last file: it opens, but fails while being sent.
	blob := filepath.Join(dir, "blobs", it.Files[3].BlobName)
	raw, err := os.ReadFile(blob)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 1
	if err := os.WriteFile(blob, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, b, err := fetch(t, srv, c, path); err == nil {
		t.Errorf("damaged bundle downloaded without an error: %d, %d bytes", code, len(b))
	}
	// A missing file is noticed before anything is sent, and does not use up a share link.
	tok := addShare(t, a, id, 1)
	_ = os.Remove(blob)
	if code, _, err := fetch(t, srv, c, path); code != 500 || err != nil {
		t.Errorf("bundle with a missing file: %d, %v; want 500", code, err)
	}
	if w := do(a.Routes(), nil, "POST", "/s/"+tok, nil, ""); w.Code != 500 {
		t.Errorf("share of a bundle with a missing file: %d", w.Code)
	}
	if w := do(a.Routes(), nil, "GET", "/api/shares/"+tok, nil, ""); w.Code != 200 {
		t.Errorf("a share that could not be served was used up: %d", w.Code)
	}
}

func TestFailedBackupIsAnError(t *testing.T) {
	a, dir := testApp(t)
	srv := httptest.NewServer(a.Routes())
	defer srv.Close()
	c := login(t, a.Routes())
	if err := os.RemoveAll(filepath.Join(dir, "blobs")); err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequest("GET", srv.URL+"/api/vault/backup", nil)
	r.AddCookie(c)
	resp, err := srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 500 || resp.Header.Get("Content-Disposition") != "" {
		t.Errorf("backup that could not start: %d, %q", resp.StatusCode, resp.Header.Get("Content-Disposition"))
	}
}

func TestPhonePhotoThumbnailIsUpright(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)
	// Stored 80x40 with a red left edge; orientation 6 means "turn clockwise", so red ends up on top.
	m := image.NewRGBA(image.Rect(0, 0, 80, 40))
	for y := range 40 {
		for x := range 80 {
			m.Set(x, y, color.RGBA{0, 0, 255, 255})
			if x < 20 {
				m.Set(x, y, color.RGBA{255, 0, 0, 255})
			}
		}
	}
	var j bytes.Buffer
	_ = jpeg.Encode(&j, m, nil)
	exif := []byte("Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	seg := binary.BigEndian.AppendUint16([]byte{0xff, 0xe1}, uint16(len(exif)+2))
	photo := append(append(append([]byte{0xff, 0xd8}, seg...), exif...), j.Bytes()[2:]...)
	id, err := a.store.AddFile("", "phone.jpg", bytes.NewReader(photo))
	if err != nil {
		t.Fatal(err)
	}
	th, _, err := image.Decode(do(srv, c, "GET", fmt.Sprintf("/api/items/%d/thumb", id), nil, "").Body)
	if err != nil {
		t.Fatal(err)
	}
	r, _, b, _ := th.At(20, 5).RGBA()
	r2, _, b2, _ := th.At(20, 75).RGBA()
	if s := th.Bounds().Size(); s != image.Pt(40, 80) || r < b || r2 > b2 {
		t.Errorf("thumbnail is %v, top red=%v, bottom red=%v; want upright 40x80 with red on top", s, r > b, r2 > b2)
	}
}
