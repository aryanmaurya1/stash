package server

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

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

// damageItem overwrites the encrypted text of an item the way a disk error might.
func damageItem(t *testing.T, dir string, id int64) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "stash.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE items SET body_enc=zeroblob(60) WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
}

func TestDamagedItemInAPI(t *testing.T) {
	a, dir := testApp(t)
	srv := a.Routes()
	c := login(t, srv)
	if _, err := a.store.AddText(store.TypeNote, "good", "fine"); err != nil {
		t.Fatal(err)
	}
	id, _ := a.store.AddText(store.TypeNote, "bad", "lost")
	tok := addShare(t, a, id, 0)
	damageItem(t, dir, id)

	w := do(srv, c, "GET", "/api/items", nil, "")
	var list struct {
		Items []struct {
			ID      int64
			Title   string
			Damaged bool
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &list); w.Code != 200 || err != nil || len(list.Items) != 2 {
		t.Fatalf("feed with a damaged item: %d %s", w.Code, w.Body)
	}
	for _, it := range list.Items {
		if it.Damaged != (it.ID == id) {
			t.Errorf("item %q: damaged=%v", it.Title, it.Damaged)
		}
	}
	base := fmt.Sprintf("/api/items/%d", id)
	for _, path := range []string{"/body", "/qr"} {
		if w := do(srv, c, "GET", base+path, nil, ""); w.Code != 422 || !strings.Contains(w.Body.String(), "damaged") {
			t.Errorf("GET %s of a damaged item: %d %s", path, w.Code, w.Body)
		}
	}
	if w := do(srv, c, "POST", base+"/edit", []byte("title=t&body=new"), "application/x-www-form-urlencoded"); w.Code != 422 {
		t.Errorf("editing a damaged item: %d", w.Code)
	}
	if w := do(srv, nil, "POST", "/api/shares/"+tok+"/consume", nil, ""); w.Code < 400 {
		t.Errorf("share of a damaged item was served as %s", w.Body)
	}
	if w := do(srv, c, "POST", base+"/delete", nil, ""); w.Code >= 400 {
		t.Errorf("deleting a damaged item: %d", w.Code)
	}
	if w := do(srv, c, "POST", base+"/delete", nil, ""); w.Code != 404 {
		t.Errorf("deleting it again: %d", w.Code)
	}
}

// trickle delivers a body in small pieces with a pause before each, then hangs if hang is set.
type trickle struct {
	b     []byte
	pause time.Duration
	hang  chan struct{}
}

func (r *trickle) Read(p []byte) (int, error) {
	if len(r.b) == 0 {
		if r.hang != nil {
			<-r.hang
		}
		return 0, io.EOF
	}
	time.Sleep(r.pause)
	n := copy(p[:min(len(p), 8<<10)], r.b)
	r.b = r.b[n:]
	return n, nil
}

func TestSlowUploadsOutliveTheReadTimeout(t *testing.T) {
	a, _ := testApp(t)
	a.uploadStall = 400 * time.Millisecond
	c := login(t, a.Routes())
	srv := httptest.NewUnstartedServer(a.Routes())
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Start()
	defer srv.Close()

	body, ct := multipartBody(t, [][2]string{{"type", "file"}}, "file", make([]byte, 100<<10))
	send := func(b io.Reader) (int, string) {
		r, _ := http.NewRequest("POST", srv.URL+"/api/items", b)
		r.Header.Set("Content-Type", ct)
		r.Header.Set("Origin", srv.URL)
		r.AddCookie(c)
		resp, err := srv.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		msg, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(msg)
	}
	start := time.Now()
	code, msg := send(&trickle{b: body, pause: 60 * time.Millisecond})
	if took := time.Since(start); code >= 400 || took < srv.Config.ReadTimeout*2 {
		t.Errorf("slow but steady upload after %v: %d %s", took, code, msg)
	}
	hang := make(chan struct{})
	defer close(hang)
	code, msg = send(&trickle{b: body[:20<<10], hang: hang})
	if code != http.StatusRequestTimeout || !strings.Contains(msg, "stalled") {
		t.Errorf("stalled upload: %d %s, want 408", code, msg)
	}
}

func TestInvalidExpiryIsRefused(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)
	const formType = "application/x-www-form-urlencoded"
	for _, ttl := range []string{"2d", "soon", "-1h", "9000h", "7"} {
		if w := do(srv, c, "POST", "/api/items", []byte("type=note&body=x&ttl="+ttl), formType); w.Code != 400 {
			t.Errorf("create with ttl=%s: %d, want 400", ttl, w.Code)
		}
	}
	if items, _, _ := a.store.List("", "", 10, 0); len(items) != 0 {
		t.Fatalf("%d items were stored with an expiry that was not understood", len(items))
	}
	for ttl, want := range map[string]time.Duration{"": 0, "never": 0, "15m": 15 * time.Minute, "90m": 90 * time.Minute, "1D": 24 * time.Hour, "24h": 24 * time.Hour, "30d": 720 * time.Hour} {
		if got, err := parseTTLDuration(ttl); got != want || err != nil {
			t.Errorf("ttl %q: %v, %v", ttl, got, err)
		}
	}

	id, _ := a.store.AddTextOpts(store.TypeNote, "", "x", store.ItemOpts{ExpiresAt: time.Now().Add(time.Hour)})
	expires := func() bool { it, _ := a.store.Get(id); return !it.ExpiresAt.IsZero() }
	base := fmt.Sprintf("/api/items/%d", id)
	if w := do(srv, c, "POST", base+"/edit", []byte("body=y&ttl=2d"), formType); w.Code != 400 || !expires() {
		t.Errorf("edit with ttl=2d: %d, still expires: %v", w.Code, expires())
	}
	if w := do(srv, c, "POST", base+"/share", []byte("ttl=2d"), formType); w.Code != 400 {
		t.Errorf("share with ttl=2d: %d", w.Code)
	}
	if w := do(srv, c, "POST", base+"/edit", []byte("body=y&ttl=never"), formType); w.Code >= 400 || expires() {
		t.Errorf("edit with ttl=never: %d, still expires: %v", w.Code, expires())
	}
}

func sharePost(srv http.Handler, c *http.Cookie, body []byte, ct, site string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/share-target", bytes.NewReader(body))
	r.Header.Set("Content-Type", ct)
	r.Header.Set("Sec-Fetch-Site", site)
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	return w
}

func TestShareTargetReportsTheResult(t *testing.T) {
	a, _ := testApp(t) // 1 MiB limit
	srv := a.Routes()
	c := login(t, srv)
	small, big := []byte("small"), make([]byte, 700<<10)
	text := [][2]string{{"title", "T"}, {"text", "hello"}}
	for name, tc := range map[string]struct {
		fields [][2]string
		files  [][]byte
		want   string
		items  int
	}{
		"text":                   {text, nil, shareSaved, 1},
		"title only":             {text[:1], nil, shareSaved, 1},
		"file and text":          {text, [][]byte{small}, shareSaved, 2},
		"one of two files fits":  {nil, [][]byte{big, big}, sharePartial, 1},
		"file too large":         {text[:1], [][]byte{make([]byte, 1<<20+1)}, shareTooLarge, 0},
		"text, file too large":   {text, [][]byte{make([]byte, 1<<20+1)}, sharePartial, 1},
		"request far over limit": {nil, [][]byte{make([]byte, 3<<20)}, shareTooLarge, 0},
		"nothing":                {nil, nil, shareFailed, 0},
	} {
		before, _, _ := a.store.List("", "", 100, 0)
		body, ct := multipartBody(t, tc.fields, "files", tc.files...)
		w := sharePost(srv, c, body, ct, "none")
		after, _, _ := a.store.List("", "", 100, 0)
		if loc := w.Header().Get("Location"); w.Code != 303 || loc != "/?share_result="+tc.want || len(after)-len(before) != tc.items {
			t.Errorf("%s: %d %s with %d items, want %s with %d", name, w.Code, loc, len(after)-len(before), tc.want, tc.items)
		}
	}
}

func TestShareWhileSignedOutKeepsTheText(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	block := regexp.MustCompile(`<script type="application/json" id="stash-shared">(.*?)</script>`)
	evil := `</script><script>alert(1)</script>`
	body, ct := multipartBody(t, [][2]string{{"title", evil}, {"text", "hello & bye"}, {"url", "https://example.org/x"}}, "files", []byte("photo"))
	w := sharePost(srv, nil, body, ct, "none")
	m := block.FindStringSubmatch(w.Body.String())
	if w.Code != 200 || m == nil {
		t.Fatalf("shared text was not handed back: %d", w.Code)
	}
	var got sharedText
	if err := json.Unmarshal([]byte(m[1]), &got); err != nil || got != (sharedText{Title: evil, Body: "hello & bye\nhttps://example.org/x", Files: true}) {
		t.Errorf("got %+v, %v", got, err)
	}
	if strings.Contains(w.Body.String(), evil) || strings.Contains(w.Body.String(), "hello & bye") {
		t.Error("shared text is not escaped for HTML")
	}
	if items, _, _ := a.store.List("", "", 10, 0); len(items) != 0 {
		t.Error("something was stored for a signed-out visitor")
	}
	if w := sharePost(srv, nil, body, ct, "cross-site"); w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Errorf("cross-site post while signed out: %d %s", w.Code, w.Header().Get("Location"))
	}
	if w := sharePost(srv, nil, bytes.Repeat([]byte("x"), 3<<20), "text/plain", "none"); w.Code != 200 {
		t.Errorf("oversized junk: %d", w.Code)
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

func TestShareAPISeparatesUnlimitedFromUsedUp(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	id, _ := a.store.AddText(store.TypeNote, "", "x")
	for _, maxViews := range []int{0, 1} {
		w := do(srv, nil, "POST", "/api/shares/"+addShare(t, a, id, maxViews)+"/consume", nil, "")
		var got struct{ MaxViews, Remaining *int }
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.MaxViews == nil || *got.MaxViews != maxViews || *got.Remaining != 0 {
			t.Errorf("max_views=%d: %s", maxViews, w.Body)
		}
	}
}

func TestImageWithoutThumbnailIsRefused(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)
	data := []byte("RIFF\x04\x00\x00\x00WEBP")
	id, err := a.store.AddFile("", "photo.webp", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if w := do(srv, c, "GET", fmt.Sprintf("/api/items/%d/thumb", id), nil, ""); w.Code != 422 {
		t.Errorf("thumb: code=%d, want 422", w.Code)
	}
	if w := do(srv, c, "GET", fmt.Sprintf("/api/items/%d/preview", id), nil, ""); w.Code != 200 || !bytes.Equal(w.Body.Bytes(), data) {
		t.Errorf("preview: code=%d, want the original", w.Code)
	}
}

func TestLongTextIsListedAsPreview(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)
	long := strings.Repeat("é", 5000) + "THE-END"
	id, err := a.store.AddText("note", "Long", long)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.AddText("note", "Short", "short text"); err != nil {
		t.Fatal(err)
	}
	secret, err := a.store.AddText("secret", "Key", long)
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"", "?q=long", "?sort=title"} {
		var out struct{ Items []apiVaultItem }
		if err := json.Unmarshal(do(srv, c, "GET", "/api/items"+query, nil, "").Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		for _, it := range out.Items {
			switch it.Title {
			case "Long":
				if it.Body != "" || it.Preview == "" || len(it.Preview) > previewBytes || !strings.HasPrefix(long, it.Preview) || strings.Contains(it.HTML, "THE-END") || it.Size != int64(len(long)) {
					t.Errorf("%q: long note: body=%d preview=%d html=%d size=%d", query, len(it.Body), len(it.Preview), len(it.HTML), it.Size)
				}
			case "Short":
				if it.Body != "short text" || it.Preview != "" {
					t.Errorf("%q: short note: %+v", query, it)
				}
			case "Key":
				if it.Body != "" || it.Preview != "" {
					t.Errorf("%q: secret text was listed", query)
				}
			}
		}
	}
	if w := do(srv, c, "GET", "/api/items?q=the-end", nil, ""); strings.Contains(w.Body.String(), `"title":"Long"`) || !strings.Contains(w.Body.String(), `"all":0`) {
		t.Error("search looked at the text of items")
	}
	get := func(id int64) (it apiVaultItem) {
		w := do(srv, c, "GET", fmt.Sprintf("/api/items/%d", id), nil, "")
		if err := json.Unmarshal(w.Body.Bytes(), &it); err != nil {
			t.Fatal(w.Code, err)
		}
		return it
	}
	if it := get(id); it.Body != long || !strings.Contains(it.HTML, "THE-END") {
		t.Error("the full note is incomplete")
	}
	if it := get(secret); it.Body != "" || it.Preview != "" {
		t.Error("the text of a secret was sent")
	}
	if w := do(srv, nil, "GET", fmt.Sprintf("/api/items/%d", id), nil, ""); w.Code != 401 {
		t.Errorf("signed out: code=%d, want 401", w.Code)
	}
}
