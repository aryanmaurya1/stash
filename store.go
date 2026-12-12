package main

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	TypeSnippet = "snippet"
	TypeNote    = "note"
	TypeFile    = "file"
	TypeSecret  = "secret"
)

type Item struct {
	ID        int64
	Type      string
	Title     string
	Filename  string
	Size      int64
	Body      string // decrypted text (snippet/note/secret)
	BlobName  string
	CreatedAt time.Time
	Pinned    bool
}

type Store struct {
	db      *sql.DB
	blobDir string
	key     []byte
}

func NewStore(dataDir string, key []byte) (*Store, error) {
	blobDir := filepath.Join(dataDir, "blobs")
	if err := os.MkdirAll(blobDir, 0o700); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, "stash.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS items (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		type TEXT NOT NULL,
		title TEXT NOT NULL DEFAULT '',
		filename TEXT NOT NULL DEFAULT '',
		size INTEGER NOT NULL DEFAULT 0,
		body_enc BLOB,
		blob_name TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		pinned INTEGER NOT NULL DEFAULT 0
	)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	_, _ = db.Exec(`ALTER TABLE items ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0`)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS sessions (
		id_hash TEXT PRIMARY KEY,
		user TEXT NOT NULL,
		expires_at INTEGER NOT NULL
	)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	_ = os.Chmod(dbPath, 0o600)
	return &Store{db: db, blobDir: blobDir, key: key}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// MigrateLegacy decrypts any text items and file blobs encrypted with the legacy
// HMAC-derived key (without AAD / streaming), re-encrypts them with the current
// HKDF key + AAD + chunked stream format, updates SQLite, and deletes old blob files.
func (s *Store) MigrateLegacy(legacyKey []byte) (migratedText, migratedFiles int, err error) {
	type rowData struct {
		id       int64
		typ      string
		enc      []byte
		blobName string
	}
	rows, err := s.db.Query(`SELECT id, type, body_enc, blob_name FROM items`)
	if err != nil {
		return 0, 0, err
	}
	var list []rowData
	for rows.Next() {
		var r rowData
		if err := rows.Scan(&r.id, &r.typ, &r.enc, &r.blobName); err != nil {
			rows.Close()
			return 0, 0, err
		}
		list = append(list, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, err
	}
	rows.Close()

	for _, r := range list {
		if r.typ != TypeFile && len(r.enc) > 0 {
			if _, err := openWithAAD(s.key, r.enc, itemAAD(r.id, r.typ)); err == nil {
				continue // already migrated
			}
			pt, err := open(legacyKey, r.enc)
			if err != nil {
				pt, err = open(s.key, r.enc)
				if err != nil {
					return migratedText, migratedFiles, fmt.Errorf("migrate item %d: %w", r.id, err)
				}
			}
			newEnc, err := sealWithAAD(s.key, pt, itemAAD(r.id, r.typ))
			if err != nil {
				return migratedText, migratedFiles, fmt.Errorf("reseal item %d: %w", r.id, err)
			}
			if _, err := s.db.Exec(`UPDATE items SET body_enc=? WHERE id=?`, newEnc, r.id); err != nil {
				return migratedText, migratedFiles, fmt.Errorf("update item %d: %w", r.id, err)
			}
			migratedText++
			continue
		}

		if r.typ == TypeFile && r.blobName != "" {
			oldPath, err := s.blobPath(r.blobName)
			if err != nil {
				return migratedText, migratedFiles, fmt.Errorf("blob path item %d: %w", r.id, err)
			}
			f, err := os.Open(oldPath)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return migratedText, migratedFiles, fmt.Errorf("open blob item %d: %w", r.id, err)
			}
			var magic [len(streamMagic)]byte
			n, _ := io.ReadFull(f, magic[:])
			if n == len(streamMagic) && string(magic[:]) == streamMagic {
				f.Close()
				continue // already migrated to chunked stream format
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				f.Close()
				return migratedText, migratedFiles, err
			}
			enc, err := io.ReadAll(f)
			f.Close()
			if err != nil {
				return migratedText, migratedFiles, fmt.Errorf("read blob item %d: %w", r.id, err)
			}
			pt, err := open(legacyKey, enc)
			if err != nil {
				pt, err = open(s.key, enc)
				if err != nil {
					return migratedText, migratedFiles, fmt.Errorf("decrypt legacy blob item %d: %w", r.id, err)
				}
			}
			newName := randomName()
			newPath, err := s.blobPath(newName)
			if err != nil {
				return migratedText, migratedFiles, err
			}
			nf, err := os.OpenFile(newPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
			if err != nil {
				return migratedText, migratedFiles, err
			}
			size, serr := sealStream(s.key, blobAAD(newName), nf, bytes.NewReader(pt))
			cerr := nf.Close()
			if serr != nil || cerr != nil {
				os.Remove(newPath)
				if serr != nil {
					return migratedText, migratedFiles, fmt.Errorf("reseal blob item %d: %w", r.id, serr)
				}
				return migratedText, migratedFiles, cerr
			}
			if _, err := s.db.Exec(`UPDATE items SET blob_name=?, size=? WHERE id=?`, newName, size, r.id); err != nil {
				os.Remove(newPath)
				return migratedText, migratedFiles, fmt.Errorf("update blob item %d: %w", r.id, err)
			}
			_ = os.Remove(oldPath)
			migratedFiles++
		}
	}
	return migratedText, migratedFiles, nil
}

// Session persistence for server-side revocable sessions.
func (s *Store) CreateSession(idHash, user string, exp time.Time) error {
	now := time.Now().Unix()
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now)
	_, err := s.db.Exec(`INSERT INTO sessions(id_hash, user, expires_at) VALUES(?,?,?)`, idHash, user, exp.Unix())
	return err
}

func (s *Store) ValidSession(idHash, user string) bool {
	var exp int64
	var gotUser string
	err := s.db.QueryRow(`SELECT user, expires_at FROM sessions WHERE id_hash=?`, idHash).Scan(&gotUser, &exp)
	if err != nil {
		return false
	}
	if time.Now().Unix() > exp || gotUser != user {
		_, _ = s.db.Exec(`DELETE FROM sessions WHERE id_hash=?`, idHash)
		return false
	}
	return true
}

func (s *Store) DeleteSession(idHash string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE id_hash=?`, idHash)
	return err
}

var unsafeChars = regexp.MustCompile(`[\x00-\x1f\x7f"\\/:*?<>|]`)

// truncateRunes truncates s to at most max Unicode runes without splitting multi-byte UTF-8 sequences.
func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}

// sanitizeFilename strips directories and unsafe characters from a client filename.
func sanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSpace(unsafeChars.ReplaceAllString(name, "_"))
	name = strings.Trim(name, ".")
	if name == "" {
		name = "file"
	}
	return truncateRunes(name, 200)
}

// sanitizeZipPath makes a client-supplied relative path safe for a zip entry
// (no absolute paths, no "..", forward slashes only). Returns "" if unusable.
func sanitizeZipPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	var parts []string
	for _, s := range strings.Split(p, "/") {
		s = strings.TrimSpace(unsafeChars.ReplaceAllString(s, "_"))
		if s == "" || s == "." || s == ".." {
			continue
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "/")
}

func randomName() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("rand: " + err.Error())
	}
	return hex.EncodeToString(b) + ".bin"
}

func itemAAD(id int64, typ string) []byte {
	return []byte(fmt.Sprintf("item:%d:%s", id, typ))
}

func blobAAD(name string) []byte {
	return []byte("blob:" + name)
}

func (s *Store) blobPath(name string) (string, error) {
	// blob names are generated internally; reject anything else defensively.
	if name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || name == "" || name == ".." {
		return "", errors.New("invalid blob name")
	}
	return filepath.Join(s.blobDir, name), nil
}

func (s *Store) AddText(typ, title, body string) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	res, err := tx.Exec(`INSERT INTO items(type,title,size,created_at) VALUES(?,?,?,?)`,
		typ, title, len(body), time.Now().Unix())
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	enc, err := sealWithAAD(s.key, []byte(body), itemAAD(id, typ))
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`UPDATE items SET body_enc=? WHERE id=?`, enc, id); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) AddFile(title, filename string, r io.Reader) (int64, error) {
	name := randomName()
	p, err := s.blobPath(name)
	if err != nil {
		return 0, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return 0, err
	}
	size, err := sealStream(s.key, blobAAD(name), f, r)
	cerr := f.Close()
	if err != nil {
		os.Remove(p)
		return 0, err
	}
	if cerr != nil {
		os.Remove(p)
		return 0, cerr
	}
	res, err := s.db.Exec(`INSERT INTO items(type,title,filename,size,blob_name,created_at) VALUES(?,?,?,?,?,?)`,
		TypeFile, title, sanitizeFilename(filename), size, name, time.Now().Unix())
	if err != nil {
		os.Remove(p)
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) scan(row interface{ Scan(...any) error }) (*Item, error) {
	var it Item
	var enc []byte
	var ts int64
	if err := row.Scan(&it.ID, &it.Type, &it.Title, &it.Filename, &it.Size, &enc, &it.BlobName, &ts, &it.Pinned); err != nil {
		return nil, err
	}
	it.CreatedAt = time.Unix(ts, 0)
	if it.Type != TypeFile && enc != nil {
		pt, err := openWithAAD(s.key, enc, itemAAD(it.ID, it.Type))
		if err != nil {
			return nil, err
		}
		it.Body = string(pt)
	}
	return &it, nil
}

const cols = `id,type,title,filename,size,body_enc,blob_name,created_at,pinned`

func (s *Store) Get(id int64) (*Item, error) {
	return s.scan(s.db.QueryRow(`SELECT `+cols+` FROM items WHERE id=?`, id))
}

// Counts returns item counts per type, ignoring search/filter.
func (s *Store) Counts() (all, snippets, notes, files, secrets int) {
	rows, err := s.db.Query(`SELECT type, COUNT(*) FROM items GROUP BY type`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var t string
		var n int
		rows.Scan(&t, &n)
		all += n
		switch t {
		case TypeSnippet:
			snippets = n
		case TypeNote:
			notes = n
		case TypeFile:
			files = n
		case TypeSecret:
			secrets = n
		}
	}
	return
}

// List returns items newest-first, filtered by type ("" = all) and a
// case-insensitive keyword over title, filename and decrypted body.
// If limit > 0, returns at most limit items starting at offset and reports whether more exist.
func (s *Store) List(typ, q string, limit, offset int) ([]*Item, bool, error) {
	query := `SELECT ` + cols + ` FROM items`
	var args []any
	if typ == TypeSnippet || typ == TypeNote || typ == TypeFile || typ == TypeSecret {
		query += ` WHERE type=?`
		args = append(args, typ)
	}
	query += ` ORDER BY pinned DESC, created_at DESC, id DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	q = strings.ToLower(strings.TrimSpace(q))
	var out []*Item
	var skipped int
	var hasMore bool
	for rows.Next() {
		it, err := s.scan(rows)
		if err != nil {
			return nil, false, err
		}
		if q != "" &&
			!strings.Contains(strings.ToLower(it.Title), q) &&
			!strings.Contains(strings.ToLower(it.Filename), q) &&
			!strings.Contains(strings.ToLower(it.Body), q) {
			continue
		}
		if offset > 0 && skipped < offset {
			skipped++
			continue
		}
		if limit > 0 && len(out) >= limit {
			hasMore = true
			break
		}
		out = append(out, it)
	}
	return out, hasMore, rows.Err()
}

type nopSeekCloser struct {
	*bytes.Reader
}

func (nopSeekCloser) Close() error { return nil }

// OpenFile returns a streaming io.ReadSeekCloser over the decrypted blob and its plaintext size.
func (s *Store) OpenFile(it *Item) (io.ReadSeekCloser, int64, error) {
	p, err := s.blobPath(it.BlobName)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, 0, err
	}
	sr, err := openStreamFile(s.key, blobAAD(it.BlobName), f)
	if err == nil {
		return sr, sr.plainLen, nil
	}
	// Fallback for legacy single-GCM blobs
	if _, serr := f.Seek(0, io.SeekStart); serr != nil {
		f.Close()
		return nil, 0, serr
	}
	enc, rerr := io.ReadAll(f)
	f.Close()
	if rerr != nil {
		return nil, 0, rerr
	}
	pt, oerr := openWithAAD(s.key, enc, blobAAD(it.BlobName))
	if oerr != nil {
		pt, oerr = open(s.key, enc)
		if oerr != nil {
			return nil, 0, oerr
		}
	}
	return nopSeekCloser{bytes.NewReader(pt)}, int64(len(pt)), nil
}

func (s *Store) ReadFile(it *Item) ([]byte, error) {
	rc, _, err := s.OpenFile(it)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func thumbAAD(blobName string) []byte {
	return []byte("thumb:" + blobName)
}

func (s *Store) thumbPath(blobName string) (string, error) {
	if _, err := s.blobPath(blobName); err != nil {
		return "", err
	}
	return filepath.Join(s.blobDir, "thumb_"+blobName), nil
}

// GetOrCreateThumb returns a cached, AES-GCM encrypted low-quality JPEG thumbnail for an image item,
// generating and persisting it on first access. Returns (nil, false, nil) if the image format
// cannot be decoded by stdlib (caller should fall back to preview).
func (s *Store) GetOrCreateThumb(it *Item) ([]byte, bool, error) {
	tp, err := s.thumbPath(it.BlobName)
	if err != nil {
		return nil, false, err
	}
	if enc, err := os.ReadFile(tp); err == nil {
		if pt, oerr := openWithAAD(s.key, enc, thumbAAD(it.BlobName)); oerr == nil {
			return pt, true, nil
		}
	}
	rc, _, err := s.OpenFile(it)
	if err != nil {
		return nil, false, err
	}
	jpegBytes, ok, err := makeThumbnail(rc)
	rc.Close()
	if err != nil || !ok {
		return nil, ok, err
	}
	if enc, err := sealWithAAD(s.key, jpegBytes, thumbAAD(it.BlobName)); err == nil {
		_ = os.WriteFile(tp, enc, 0o600)
	}
	return jpegBytes, true, nil
}

func (s *Store) Update(id int64, title, body string) error {
	it, err := s.Get(id)
	if err != nil {
		return err
	}
	if it.Type == TypeFile {
		_, err = s.db.Exec(`UPDATE items SET title=? WHERE id=?`, title, id)
		return err
	}
	enc, err := sealWithAAD(s.key, []byte(body), itemAAD(it.ID, it.Type))
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE items SET title=?, body_enc=?, size=? WHERE id=?`,
		title, enc, len(body), id)
	return err
}

func (s *Store) TogglePin(id int64) error {
	res, err := s.db.Exec(`UPDATE items SET pinned = 1 - pinned WHERE id=?`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) Delete(id int64) error {
	it, err := s.Get(id)
	if err != nil {
		return err
	}
	if it.BlobName != "" {
		if p, err := s.blobPath(it.BlobName); err == nil {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		if tp, err := s.thumbPath(it.BlobName); err == nil {
			_ = os.Remove(tp)
		}
	}
	_, err = s.db.Exec(`DELETE FROM items WHERE id=?`, id)
	return err
}
