package store

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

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
