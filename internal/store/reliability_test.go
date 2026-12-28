package store

import (
	"archive/zip"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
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
