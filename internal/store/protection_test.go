package store

import (
	"bytes"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stash/internal/crypto"
)

const testSecret = "0123456789abcdef-protection"

func openStore(t *testing.T, dir, secret string) (*Store, error) {
	t.Helper()
	key, _ := crypto.DeriveKeys(secret)
	st, err := New(dir, key)
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { st.Close() })
	if _, _, err := st.MigrateLegacy(crypto.DeriveLegacyEncKey(secret)); err != nil {
		st.Close()
		return nil, err
	}
	return st, nil
}

func mustOpen(t *testing.T, dir, secret string) *Store {
	t.Helper()
	st, err := openStore(t, dir, secret)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func upload(t *testing.T, st *Store, name, body string) *Upload {
	t.Helper()
	u, err := st.ReceiveUpload(name, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func readBlob(t *testing.T, st *Store, name string) string {
	t.Helper()
	rc, _, err := st.OpenBlob(name)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// filesContaining returns the files under dir whose raw bytes include any of the markers.
func filesContaining(t *testing.T, dir string, markers ...string) (found []string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		for _, m := range markers {
			if bytes.Contains(b, []byte(m)) {
				found = append(found, filepath.Base(p)+": "+m)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func countFiles(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func TestMetadataIsEncryptedOnDisk(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir, testSecret)
	tagged := ItemOpts{Tags: []string{"tagmarker"}}
	textID, err := st.AddTextOpts(TypeSecret, "TitleMarker", "BodyMarker", tagged)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddUpload("m1:TitleMarker", upload(t, st, "NameMarker.txt", "ContentMarker"), tagged); err != nil {
		t.Fatal(err)
	}
	bundleID, err := st.AddUploadBundle("", []*Upload{upload(t, st, "NameMarker-a.png", "x"), upload(t, st, "NameMarker-b.pdf", "y")}, ItemOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateOpts(textID, "TitleMarker edited", "BodyMarker edited", EditOpts{HasTags: true, Tags: []string{"tagmarker", "tagmarker2"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateSessionWithMeta("sess-hash", "admin", "LabelMarker", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	st.UpdateSessionLabel("sess-hash", "LabelMarker 203.0.113.9")
	if _, _, err := st.CreateShare(textID, time.Hour, 1); err != nil {
		t.Fatal(err)
	}

	markers := []string{"TitleMarker", "BodyMarker", "NameMarker", "ContentMarker", "tagmarker", "LabelMarker", "203.0.113.9"}
	if found := filesContaining(t, dir, markers...); found != nil {
		t.Fatalf("plaintext on disk: %v", found)
	}

	// Everything built on those fields still works.
	it, err := st.Get(textID)
	if err != nil || it.Title != "TitleMarker edited" || strings.Join(it.Tags, ",") != "tagmarker,tagmarker2" {
		t.Fatalf("text item: %+v err=%v", it, err)
	}
	if b, err := st.Get(bundleID); err != nil || b.Files[1].Filename != "NameMarker-b.pdf" || b.Filename != "NameMarker-a.png, NameMarker-b.pdf" {
		t.Fatalf("bundle: %+v err=%v", b, err)
	}
	if found, _, err := st.ListQuery(ListFilter{Q: "namemarker-b"}); err != nil || len(found) != 1 {
		t.Fatalf("search by filename: %d results, err=%v", len(found), err)
	}
	if byTitle, _, err := st.ListQuery(ListFilter{Tag: "tagmarker", Sort: "title"}); err != nil || len(byTitle) != 2 || byTitle[0].Title != "m1:TitleMarker" {
		t.Fatalf("filter by tag, sort by title: %+v err=%v", byTitle, err)
	}
	if tc := st.FilteredTypeCounts("", ""); tc.All != 3 || tc.Images != 1 || tc.Documents != 2 {
		t.Fatalf("section counts: %+v", tc)
	}
	if tags, err := st.AllTags(); err != nil || len(tags) != 2 || tags[0].Name != "tagmarker" || tags[0].Count != 2 {
		t.Fatalf("tags: %+v err=%v", tags, err)
	}
	if sh, err := st.ListShares(); err != nil || len(sh) != 1 || sh[0].ItemTitle != "TitleMarker edited" {
		t.Fatalf("shares: %+v err=%v", sh, err)
	}
	if se, err := st.ListSessions(""); err != nil || len(se) != 1 || se[0].Label != "LabelMarker 203.0.113.9" {
		t.Fatalf("sessions: %+v err=%v", se, err)
	}
}

func TestDeletedItemsAreOverwritten(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir, testSecret)
	id, err := st.AddText(TypeNote, "title", "body")
	if err != nil {
		t.Fatal(err)
	}
	var sealed string
	if err := st.db.QueryRow(`SELECT title FROM items WHERE id=?`, id).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if filesContaining(t, dir, sealed) == nil {
		t.Fatal("test setup: encrypted title not found on disk")
	}
	if err := st.Delete(id); err != nil {
		t.Fatal(err)
	}
	if found := filesContaining(t, dir, sealed); found != nil {
		t.Fatalf("deleted item still recoverable from %v", found)
	}
}

func TestDamagedMetadataDoesNotBreakListing(t *testing.T) {
	st := mustOpen(t, t.TempDir(), testSecret)
	a, _ := st.AddText(TypeSnippet, "first", "one")
	b, _ := st.AddText(TypeSnippet, "second", "two")
	// Ciphertext is bound to its row, so one item's title cannot be passed off as another's.
	if _, err := st.db.Exec(`UPDATE items SET title=(SELECT title FROM items WHERE id=?) WHERE id=?`, a, b); err != nil {
		t.Fatal(err)
	}
	items, _, err := st.List("", "", 10, 0)
	if err != nil || len(items) != 2 || items[0].Title != unreadableField || items[0].Body != "two" || items[1].Title != "first" {
		t.Fatalf("items=%+v err=%v", items, err)
	}
}

// makeOldVault builds a vault the way versions before metadata encryption stored it.
func makeOldVault(t *testing.T, dir string) (shareToken string) {
	t.Helper()
	st := mustOpen(t, dir, testSecret)
	textID, err := st.AddText(TypeNote, "", "note body")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddUpload("", upload(t, st, "x", "file body"), ItemOpts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddUploadBundle("", []*Upload{upload(t, st, "x", "bundled")}, ItemOpts{}); err != nil {
		t.Fatal(err)
	}
	const tok = "kqz-mnp-xvb"
	for _, stmt := range []struct {
		q    string
		args []any
	}{
		{`UPDATE items SET title='m1:OldTitle', tags='oldtag' WHERE id=1`, nil},
		{`UPDATE items SET title='OldFile', filename='OldName.txt' WHERE id=2`, nil},
		{`UPDATE items SET filename='OldBundled.txt' WHERE id=3`, nil},
		{`UPDATE item_files SET filename='OldBundled.txt'`, nil},
		{`INSERT INTO sessions(id_hash, user, expires_at, label) VALUES('h', 'admin', ?, 'OldLabel')`, []any{time.Now().Add(time.Hour).Unix()}},
		{`INSERT INTO shares(token_hash, item_id, expires_at, created_at) VALUES(?,?,?,0)`, []any{shareDigest(tok), textID, time.Now().Add(time.Hour).Unix()}},
		// Old versions left deleted rows readable in unused pages.
		{`PRAGMA secure_delete = OFF`, nil},
		{`INSERT INTO items(id,type,title,created_at,updated_at) VALUES(99,'note',hex(zeroblob(20000))||'OldDeleted',0,0)`, nil},
		{`DELETE FROM items WHERE id=99`, nil},
		{`DELETE FROM meta`, nil},
	} {
		if _, err := st.db.Exec(stmt.q, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}
	st.Close()
	return tok
}

var oldMarkers = []string{"OldTitle", "OldFile", "OldName", "OldBundled", "oldtag", "OldLabel", "OldDeleted"}

func TestUpgradeEncryptsExistingMetadata(t *testing.T) {
	dir := t.TempDir()
	tok := makeOldVault(t, dir)
	if len(filesContaining(t, dir, oldMarkers...)) != len(oldMarkers) {
		t.Fatal("test setup: old vault should hold plaintext metadata")
	}
	for range 2 {
		st := mustOpen(t, dir, testSecret)
		if found := filesContaining(t, dir, oldMarkers...); found != nil {
			t.Fatalf("plaintext left after upgrade: %v", found)
		}
		one, err1 := st.Get(1)
		two, err2 := st.Get(2)
		three, err3 := st.Get(3)
		if err := errors.Join(err1, err2, err3); err != nil {
			t.Fatal(err)
		}
		if one.Title != "m1:OldTitle" || one.Body != "note body" || one.Tags[0] != "oldtag" ||
			two.Title != "OldFile" || two.Filename != "OldName.txt" || three.Files[0].Filename != "OldBundled.txt" {
			t.Fatalf("upgrade changed values: %+v %+v %+v", one, two, three)
		}
		if _, _, err := st.InspectShare(tok); err != nil {
			t.Fatalf("share link broke: %v", err)
		}
		st.Close()
	}
}

func TestWrongSecretChangesNothing(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, dir string){
		"current vault": func(t *testing.T, dir string) { makeOldVault(t, dir); mustOpen(t, dir, testSecret).Close() },
		"old vault":     func(t *testing.T, dir string) { makeOldVault(t, dir) },
		"old vault with only files": func(t *testing.T, dir string) {
			makeOldVault(t, dir)
			db, err := sql.Open("sqlite", filepath.Join(dir, "stash.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(`DELETE FROM items WHERE id=1`); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			prepare(t, dir)
			before, err := os.ReadFile(filepath.Join(dir, "stash.db"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := openStore(t, dir, "some-other-secret-0123456789"); !errors.Is(err, ErrWrongSecret) {
				t.Fatalf("got %v, want ErrWrongSecret", err)
			}
			st := mustOpen(t, dir, testSecret)
			if it, err := st.Get(2); err != nil || it.Title != "OldFile" {
				t.Fatalf("vault damaged by a start with the wrong secret: %+v %v", it, err)
			}
			if name == "current vault" {
				if after, _ := os.ReadFile(filepath.Join(dir, "stash.db")); !bytes.Equal(before, after) {
					t.Fatal("database was modified")
				}
			}
			if name != "old vault with only files" { // the shared item is gone there
				if _, _, err := st.InspectShare("kqz-mnp-xvb"); err != nil {
					t.Fatalf("share link broke: %v", err)
				}
			}
		})
	}
}

func TestDataDirectoryHasOneOwner(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir, testSecret)
	if _, err := openStore(t, dir, testSecret); !errors.Is(err, ErrInUse) {
		t.Fatalf("second open: got %v, want ErrInUse", err)
	}
	st.Close()
	mustOpen(t, dir, testSecret)
}

func TestInterruptedUploadsAreClearedOnStart(t *testing.T) {
	dir := t.TempDir()
	st := mustOpen(t, dir, testSecret)
	upload(t, st, "left-behind.bin", "PartialMarker")
	st.Close()
	if countFiles(t, filepath.Join(dir, "incoming")) != 1 || filesContaining(t, dir, "PartialMarker", "left-behind") != nil {
		t.Fatal("expected one encrypted leftover")
	}
	mustOpen(t, dir, testSecret)
	if n := countFiles(t, filepath.Join(dir, "incoming")); n != 0 {
		t.Fatalf("%d leftovers after restart", n)
	}
}

func TestRekey(t *testing.T) {
	const newSecret = "a-brand-new-secret-0123456789abcdef"
	newKey, _ := crypto.DeriveKeys(newSecret)
	dir := t.TempDir()
	st := mustOpen(t, dir, testSecret)
	big := strings.Repeat("0123456789abcdef", 3*crypto.StreamChunkSize/16) // ends on a chunk boundary
	textID, _ := st.AddTextOpts(TypeSecret, "T", "text body", ItemOpts{Tags: []string{"tag"}, BurnAfterRead: true})
	fileID, _ := st.AddUpload("F", upload(t, st, "f.bin", big), ItemOpts{})
	bundleID, _ := st.AddUploadBundle("B", []*Upload{upload(t, st, "a.txt", "AAA"), upload(t, st, "b.txt", "")}, ItemOpts{})
	goneID, _ := st.AddUpload("Gone", upload(t, st, "gone.bin", "x"), ItemOpts{})
	gone, _ := st.Get(goneID)
	st.removeBlobFiles(gone.BlobName)
	tok, _, err := st.CreateShare(fileID, time.Hour, 0)
	if err != nil {
		t.Fatal(err)
	}
	oldFile, _ := st.Get(fileID)
	stray := filepath.Join(dir, "blobs", "stray.txt")
	if err := os.WriteFile(stray, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := st.Rekey(newKey)
	if err != nil {
		t.Fatal(err)
	}
	if want := (RekeyResult{Items: 4, Files: 3, MissingFiles: 1, RevokedShares: 1, Unreferenced: 1}); res != want {
		t.Fatalf("result %+v, want %+v", res, want)
	}
	st.Close()

	if _, err := openStore(t, dir, testSecret); !errors.Is(err, ErrWrongSecret) {
		t.Fatalf("old secret still accepted: %v", err)
	}
	st = mustOpen(t, dir, newSecret)
	text, err1 := st.Get(textID)
	file, err2 := st.Get(fileID)
	bundle, err3 := st.Get(bundleID)
	kept, err4 := st.Get(goneID)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		t.Fatal(err)
	}
	if text.Title != "T" || text.Body != "text body" || !text.BurnAfterRead || text.Tags[0] != "tag" || file.Filename != "f.bin" || kept.Title != "Gone" {
		t.Fatalf("items changed: %+v %+v %+v", text, file, kept)
	}
	if readBlob(t, st, file.BlobName) != big || readBlob(t, st, bundle.Files[0].BlobName) != "AAA" || readBlob(t, st, bundle.Files[1].BlobName) != "" || bundle.Files[1].Filename != "b.txt" {
		t.Fatal("file contents changed")
	}
	if _, err := os.Stat(filepath.Join(dir, "blobs", oldFile.BlobName)); !os.IsNotExist(err) {
		t.Fatal("file encrypted with the old secret was left behind")
	}
	if _, err := os.Stat(stray); err != nil {
		t.Fatal("a file that belongs to no item was deleted")
	}
	if _, _, err := st.InspectShare(tok); err == nil {
		t.Fatal("share link survived a secret change")
	}
}

func TestFailedRekeyLeavesVaultUsable(t *testing.T) {
	newKey, _ := crypto.DeriveKeys("a-brand-new-secret-0123456789abcdef")
	dir := t.TempDir()
	st := mustOpen(t, dir, testSecret)
	goodID, _ := st.AddUpload("Good", upload(t, st, "good.bin", "good"), ItemOpts{})
	badID, _ := st.AddUpload("Bad", upload(t, st, "bad.bin", "bad"), ItemOpts{})
	bad, _ := st.Get(badID)
	if err := os.Truncate(filepath.Join(dir, "blobs", bad.BlobName), 30); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Rekey(newKey); !errors.Is(err, crypto.ErrStreamDamaged) {
		t.Fatalf("got %v, want ErrStreamDamaged", err)
	}
	st.Close()
	if n := countFiles(t, filepath.Join(dir, "blobs")); n != 2 {
		t.Fatalf("%d files in blobs after a failed rekey, want the 2 originals", n)
	}
	st = mustOpen(t, dir, testSecret)
	good, err := st.Get(goodID)
	if err != nil || good.Title != "Good" || readBlob(t, st, good.BlobName) != "good" {
		t.Fatalf("vault unusable after a failed rekey: %+v %v", good, err)
	}
}
