package store

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func zipNames(t *testing.T, b []byte) map[string]bool {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatalf("not a complete zip: %v", err)
	}
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	return names
}

func addTestFile(t *testing.T, st *Store, name string, size int) *Item {
	t.Helper()
	id, err := st.AddFile("", name, bytes.NewReader(make([]byte, size)))
	if err != nil {
		t.Fatal(err)
	}
	it, err := st.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

// midwayWriter runs f once, after some output was already written.
type midwayWriter struct {
	bytes.Buffer
	after int
	f     func()
}

func (w *midwayWriter) Write(p []byte) (int, error) {
	if w.Len() > w.after && w.f != nil {
		f := w.f
		w.f = nil
		f()
	}
	return w.Buffer.Write(p)
}

func TestBackupIsCompleteWhenItemsAreDeletedMeanwhile(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir, testSecret)
	var items []*Item
	for i := range 20 {
		items = append(items, addTestFile(t, st, fmt.Sprintf("f%d", i), 100<<10))
	}
	bundle, err := st.AddUploadBundle("b", []*Upload{upload(t, st, "a", "1"), upload(t, st, "b", "2")}, ItemOpts{})
	if err != nil {
		t.Fatal(err)
	}
	inBundle, _ := st.Get(bundle)

	var second bytes.Buffer
	w := &midwayWriter{after: 300 << 10, f: func() {
		for _, it := range items[:19] {
			if err := st.Delete(it.ID); err != nil {
				t.Error(err)
			}
		}
		if err := st.Delete(bundle); err != nil {
			t.Error(err)
		}
		// A backup started now must neither contain the deleted items nor cut the first one short.
		if err := st.WriteEncryptedBackup(&second); err != nil {
			t.Error(err)
		}
	}}
	if err := st.WriteEncryptedBackup(w); err != nil {
		t.Fatal(err)
	}
	names := zipNames(t, w.Bytes())
	for _, it := range items {
		if !names["blobs/"+it.BlobName] {
			t.Errorf("backup is missing %s", it.Filename)
		}
	}
	for _, f := range inBundle.Files {
		if !names["blobs/"+f.BlobName] {
			t.Errorf("backup is missing bundle file %s", f.Filename)
		}
	}
	if got := zipNames(t, second.Bytes()); len(got) != 2 || !got["blobs/"+items[19].BlobName] {
		t.Errorf("later backup has %v, want the database and the one remaining file", got)
	}
	if in, blobs := countFiles(t, filepath.Join(dir, "incoming")), countFiles(t, filepath.Join(dir, "blobs")); in != 0 || blobs != 1 {
		t.Errorf("after the backups: %d parked and %d stored files, want 0 and 1", in, blobs)
	}

	// The backup must open as a vault with every item readable.
	restored := t.TempDir()
	zr, _ := zip.NewReader(bytes.NewReader(w.Bytes()), int64(w.Len()))
	if err := os.CopyFS(restored, zr); err != nil {
		t.Fatal(err)
	}
	rs := mustOpen(t, restored, testSecret)
	list, _, err := rs.List("", "", 100, 0)
	if err != nil || len(list) != 21 {
		t.Fatalf("restored %d items, err=%v", len(list), err)
	}
	for _, it := range list {
		if it.Type == TypeFile && len(readBlob(t, rs, it.BlobName)) != 100<<10 {
			t.Errorf("%s is incomplete", it.Filename)
		}
	}
}

func TestBackupFailsLoudlyWhenAFileIsUnreadable(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir, testSecret)
	last := ""
	for range 5 {
		last = max(last, addTestFile(t, st, "a", 100<<10).BlobName) // blobs are written in name order
	}
	// A directory in place of the file fails to read for every user, including root.
	p := filepath.Join(dir, "blobs", last)
	w := &midwayWriter{f: func() {
		_ = os.Remove(p)
		_ = os.Mkdir(p, 0o700)
	}}
	if err := st.WriteEncryptedBackup(w); err == nil {
		t.Fatal("backup without one of its files reported success")
	}
	if _, err := zip.NewReader(bytes.NewReader(w.Bytes()), int64(w.Len())); err == nil {
		t.Fatal("incomplete backup opens as a valid zip")
	}
}

func TestIncompleteBundleZipIsInvalid(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir, testSecret)
	id, err := st.AddUploadBundle("b", []*Upload{upload(t, st, "a", "1"), upload(t, st, "b", "2"), upload(t, st, "c", "3")}, ItemOpts{})
	if err != nil {
		t.Fatal(err)
	}
	it, _ := st.Get(id)
	if err := st.CheckBundle(it); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(dir, "blobs", it.Files[1].BlobName))
	if err := st.CheckBundle(it); err == nil {
		t.Error("CheckBundle accepted a bundle with a missing file")
	}
	var out bytes.Buffer
	if err := st.WriteBundleZip(&out, it); err == nil {
		t.Error("zip without one of its files reported success")
	}
	if _, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len())); err == nil {
		t.Error("incomplete bundle opens as a valid zip")
	}
}

func TestDamagedItemIsListedAndDeletable(t *testing.T) {
	st := mustOpen(t, t.TempDir(), testSecret)
	good, _ := st.AddText(TypeNote, "good", "fine")
	for _, typ := range []string{TypeSnippet, TypeNote, TypeSecret} {
		id, _ := st.AddTextOpts(typ, "bad", "lost", ItemOpts{BurnAfterRead: typ == TypeSecret})
		if _, err := st.db.Exec(`UPDATE items SET body_enc=zeroblob(60) WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
		items, _, err := st.List("", "", 10, 0)
		if err != nil || len(items) != 2 {
			t.Fatalf("%s: one damaged item broke the list: %d items, err=%v", typ, len(items), err)
		}
		if bad := items[0]; !bad.Damaged || bad.Title != "bad" || bad.Body != "" || items[1].Damaged || items[1].Body != "fine" {
			t.Errorf("%s: listed as %+v and %+v", typ, items[0], items[1])
		}
		if tc := st.FilteredTypeCounts("", ""); tc.All != 2 {
			t.Errorf("%s: counted %d items, listed 2", typ, tc.All)
		}

		// Nothing may read it as empty text, overwrite it, or burn it unread.
		if _, err := st.Get(id); !errors.Is(err, ErrDamaged) {
			t.Errorf("%s: Get: %v", typ, err)
		}
		if err := st.Update(id, "t", "new"); !errors.Is(err, ErrDamaged) {
			t.Errorf("%s: Update: %v", typ, err)
		}
		if _, _, err := st.BeginBurn(id); !errors.Is(err, ErrDamaged) {
			t.Errorf("%s: BeginBurn: %v", typ, err)
		}
		if err := st.Delete(id); err != nil {
			t.Errorf("%s: damaged item cannot be deleted: %v", typ, err)
		}
		if err := st.Delete(id); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("%s: deleting it again: %v", typ, err)
		}
	}
	if it, err := st.Get(good); err != nil || it.Body != "fine" {
		t.Fatalf("good item: %+v, %v", it, err)
	}
}

func TestDeleteAndExpiryRemoveEverything(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir, testSecret)
	for name, remove := range map[string]func(id int64){
		"delete": func(id int64) {
			if err := st.Delete(id); err != nil {
				t.Error(err)
			}
		},
		"expiry": func(id int64) {
			_, _ = st.db.Exec(`UPDATE items SET expires_at=? WHERE id=?`, time.Now().Unix()-1, id)
			if n, err := st.PurgeExpired(); n != 1 || err != nil {
				t.Errorf("purged %d, %v", n, err)
			}
		},
	} {
		id, err := st.AddUploadBundle("b", []*Upload{upload(t, st, "a.png", "1"), upload(t, st, "b", "2")}, ItemOpts{})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := st.CreateShare(id, time.Hour, 1); err != nil {
			t.Fatal(err)
		}
		it, _ := st.Get(id)
		_ = os.WriteFile(filepath.Join(dir, "blobs", thumbPrefix+it.Files[0].BlobName), []byte("x"), 0o600)
		remove(id)
		var rows int
		_ = st.db.QueryRow(`SELECT (SELECT COUNT(*) FROM items)+(SELECT COUNT(*) FROM item_files)+(SELECT COUNT(*) FROM shares)`).Scan(&rows)
		if files := countFiles(t, filepath.Join(dir, "blobs")); rows != 0 || files != 0 {
			t.Errorf("%s left %d rows and %d files", name, rows, files)
		}
	}
}

func TestParallelTogglesAreAllSaved(t *testing.T) {
	st := mustOpen(t, t.TempDir(), testSecret)
	id, _ := st.AddText(TypeNote, "n", strings.Repeat("- [ ] task\n", 20))
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			if err := st.ToggleTask(id, i); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	it, _ := st.Get(id)
	if n := strings.Count(it.Body, "[x]"); n != 20 {
		t.Fatalf("%d of 20 parallel toggles were saved", n)
	}
	if err := st.ToggleTask(id, 20); err == nil {
		t.Error("toggled a checkbox that does not exist")
	}
	snippet, _ := st.AddText(TypeSnippet, "s", "- [ ] a")
	if err := st.ToggleTask(snippet, 0); err == nil {
		t.Error("toggled a checkbox in a snippet, which is not rendered")
	}
}

func TestZipUploadsKeepsEveryFile(t *testing.T) {
	st := mustOpen(t, t.TempDir(), testSecret)
	names := []string{"p/a:b.txt", "p/a_b.txt", "p/a*b.txt", "p/.env", "p/.env", "p/a_b (2).txt", "..", "p/sub/a_b.txt"}
	var ups []*Upload
	for i := range names {
		ups = append(ups, upload(t, st, "f", fmt.Sprint("content ", i)))
	}
	z, err := st.ZipUploads("p.zip", names, ups)
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.AddUpload("", z, ItemOpts{})
	if err != nil {
		t.Fatal(err)
	}
	it, _ := st.Get(id)
	entries, _, err := st.ListZipEntries(it, 100)
	if err != nil || len(entries) != len(names) {
		t.Fatalf("%d of %d files kept: %+v, %v", len(entries), len(names), entries, err)
	}
	got := zipNames(t, []byte(readBlob(t, st, it.BlobName)))
	if len(got) != len(names) {
		t.Errorf("entry names are not unique: %v", got)
	}
	for _, want := range []string{"p/a_b.txt", "p/a_b (2).txt", "p/.env", "p/.env (2)", "p/sub/a_b.txt"} {
		if !got[want] {
			t.Errorf("no entry %q in %v", want, got)
		}
	}
}

func TestOldThumbnailsAreMadeAgain(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir, testSecret)
	it := addTestFile(t, st, "a", 10)
	old := filepath.Join(dir, "blobs", "thumb_"+it.BlobName)
	cur := filepath.Join(dir, "blobs", thumbPrefix+it.BlobName)
	for _, p := range []string{old, cur} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	st = mustOpen(t, dir, testSecret)
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("thumbnail from an older version was kept")
	}
	if _, err := os.Stat(cur); err != nil {
		t.Error("current thumbnail was removed")
	}
	if len(readBlob(t, st, it.BlobName)) != 10 {
		t.Error("the file itself was damaged")
	}
}
