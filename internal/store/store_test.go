package store

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"stash/internal/crypto"
)

func TestSanitizeFilename(t *testing.T) {
	for in, want := range map[string]string{
		"../../etc/passwd": "passwd",
		`..\..\win\x.txt`:  "x.txt",
		"id_ed25519":       "id_ed25519",
		"..":               "file",
		"":                 "file",
		".env":             ".env",
		"dir/.gitignore":   ".gitignore",
		"notes. .":         "notes",
		" . ":              "file",
	} {
		if got := SanitizeFilename(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
	longUTF8 := strings.Repeat("🔒", 250)
	trunc := SanitizeFilename(longUTF8)
	if !utf8.ValidString(trunc) || utf8.RuneCountInString(trunc) != 200 {
		t.Fatalf("rune truncation failed: valid=%v runes=%d", utf8.ValidString(trunc), utf8.RuneCountInString(trunc))
	}
	for _, ext := range []string{".zip", ".ünï"} {
		if got := SanitizeFilename(longUTF8 + ext); utf8.RuneCountInString(got) != 200 || !strings.HasSuffix(got, "🔒"+ext) {
			t.Errorf("a long name lost its %s extension: ...%q", ext, got[len(got)-10:])
		}
	}
	if got := SanitizeFilename("." + strings.Repeat("x", 300)); utf8.RuneCountInString(got) != 200 {
		t.Errorf("a long dotfile name was not shortened: %d", len(got))
	}
}

func TestLegacyMigration(t *testing.T) {
	dir := t.TempDir()
	secret := "0123456789abcdef-legacy-secret"
	legacyKey := crypto.DeriveLegacyEncKey(secret)
	encKey, _ := crypto.DeriveKeys(secret)

	st, err := New(dir, encKey)
	if err != nil {
		t.Fatal(err)
	}
	legacyBody, err := crypto.Seal(legacyKey, []byte("legacy-snippet-body"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO items(type,title,size,body_enc,created_at) VALUES(?,?,?,?,?)`,
		TypeSnippet, "Old Snippet", len("legacy-snippet-body"), legacyBody, 1700000000); err != nil {
		t.Fatal(err)
	}
	legacySecret, err := crypto.Seal(legacyKey, []byte("legacy-api-key"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO items(type,title,size,body_enc,created_at) VALUES(?,?,?,?,?)`,
		TypeSecret, "Old Secret", len("legacy-api-key"), legacySecret, 1700000001); err != nil {
		t.Fatal(err)
	}
	oldBlobName := "legacyoldblob0001.bin"
	oldBlobPath := filepath.Join(dir, "blobs", oldBlobName)
	legacyFileEnc, err := crypto.Seal(legacyKey, []byte("LEGACY-FILE-PAYLOAD"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldBlobPath, legacyFileEnc, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`INSERT INTO items(type,title,filename,size,blob_name,created_at) VALUES(?,?,?,?,?,?)`,
		TypeFile, "Old File", "old.txt", len("LEGACY-FILE-PAYLOAD"), oldBlobName, 1700000002); err != nil {
		t.Fatal(err)
	}

	nText, nFiles, err := st.MigrateLegacy(legacyKey)
	if err != nil || nText != 2 || nFiles != 1 {
		t.Fatalf("MigrateLegacy: text=%d files=%d err=%v", nText, nFiles, err)
	}
	defer st.Close()

	if _, err := os.Stat(oldBlobPath); !os.IsNotExist(err) {
		t.Fatalf("expected old legacy blob %s to be deleted", oldBlobPath)
	}

	it1, err := st.Get(1)
	if err != nil || it1.Body != "legacy-snippet-body" {
		t.Fatalf("item 1 after migration: err=%v body=%q", err, it1.Body)
	}
	it2, err := st.Get(2)
	if err != nil || it2.Body != "legacy-api-key" {
		t.Fatalf("item 2 after migration: err=%v body=%q", err, it2.Body)
	}
	it3, err := st.Get(3)
	if err != nil {
		t.Fatalf("item 3 after migration: %v", err)
	}
	fileBytes, err := st.ReadFile(it3)
	if err != nil || string(fileBytes) != "LEGACY-FILE-PAYLOAD" {
		t.Fatalf("item 3 read after migration: err=%v data=%q", err, string(fileBytes))
	}

	// Re-running migration must be idempotent.
	nt, nf, err := st.MigrateLegacy(legacyKey)
	if err != nil || nt != 0 || nf != 0 {
		t.Fatalf("expected idempotent 0/0 migration, got %d/%d err=%v", nt, nf, err)
	}
}

func TestCreateShareTokenFormat(t *testing.T) {
	dir := t.TempDir()
	encKey, _ := crypto.DeriveKeys("0123456789abcdef-share-test")
	st, err := New(dir, encKey)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	itemID, err := st.AddText(TypeSnippet, "Share Test", "hello world")
	if err != nil {
		t.Fatal(err)
	}

	re := regexp.MustCompile(`^[a-z2-7]{26}$`)
	seen := make(map[string]bool)
	for i := 0; i < 20; i++ {
		tok, sh, err := st.CreateShare(itemID, time.Hour, 2)
		if err != nil {
			t.Fatalf("CreateShare %d: %v", i, err)
		}
		if !re.MatchString(tok) {
			t.Fatalf("share token %q is not 26 lowercase base32 characters", tok)
		}
		if seen[tok] {
			t.Fatalf("duplicate share token %q", tok)
		}
		seen[tok] = true

		gotSh, gotIt, err := st.InspectShare(tok)
		if err != nil || gotSh.ID != sh.ID || gotIt.ID != itemID {
			t.Fatalf("InspectShare(%q): err=%v sh=%+v it=%+v", tok, err, gotSh, gotIt)
		}
	}
}

func TestShareHashesAreKeyedAndLegacyRowsUpgraded(t *testing.T) {
	dir := t.TempDir()
	encKey, _ := crypto.DeriveKeys("0123456789abcdef-share-test")
	st, err := New(dir, encKey)
	if err != nil {
		t.Fatal(err)
	}
	itemID, err := st.AddText(TypeSnippet, "Share Test", "hello world")
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := st.CreateShare(itemID, time.Hour, 2)
	if err != nil {
		t.Fatal(err)
	}
	// A link created before keyed hashing, stored as a bare SHA-256 digest.
	const oldTok = "kqz-mnp-xvb"
	if _, err := st.db.Exec(`INSERT INTO shares(token_hash, item_id, expires_at, max_views, views, created_at) VALUES(?,?,?,0,0,?)`,
		shareDigest(oldTok), itemID, time.Now().Add(time.Hour).Unix(), time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	st.Close()

	for range 2 { // the upgrade must be safe to run on every start
		if st, err = New(dir, encKey); err != nil {
			t.Fatal(err)
		}
		for _, raw := range []string{tok, oldTok} {
			if _, _, err := st.InspectShare(raw); err != nil {
				t.Fatalf("share %q stopped working after reopen: %v", raw, err)
			}
			var n int
			if err := st.db.QueryRow(`SELECT COUNT(*) FROM shares WHERE token_hash=?`, shareDigest(raw)).Scan(&n); err != nil || n != 0 {
				t.Fatalf("share %q is still stored as an unkeyed digest (n=%d err=%v)", raw, n, err)
			}
		}
		st.Close()
	}

	otherKey, _ := crypto.DeriveKeys("a-different-secret-0123456789")
	if (&Store{shareKey: crypto.DeriveSubkey(encKey, "stash-share-v1")}).hashShareToken(tok) ==
		(&Store{shareKey: crypto.DeriveSubkey(otherKey, "stash-share-v1")}).hashShareToken(tok) {
		t.Fatal("share hash does not depend on the install's secret")
	}
}
