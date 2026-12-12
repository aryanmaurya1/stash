package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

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
	Body      string // decrypted text (snippet/note)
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
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "stash.db"))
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
		return nil, err
	}
	_, _ = db.Exec(`ALTER TABLE items ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0`)
	return &Store{db: db, blobDir: blobDir, key: key}, nil
}

func (s *Store) Close() error { return s.db.Close() }

var unsafeChars = regexp.MustCompile(`[\x00-\x1f\x7f"\\/:*?<>|]`)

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
	if len(name) > 200 {
		name = name[:200]
	}
	return name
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
	rand.Read(b)
	return hex.EncodeToString(b) + ".bin"
}

func (s *Store) blobPath(name string) (string, error) {
	// blob names are generated internally; reject anything else defensively.
	if name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || name == "" || name == ".." {
		return "", errors.New("invalid blob name")
	}
	return filepath.Join(s.blobDir, name), nil
}

func (s *Store) AddText(typ, title, body string) (int64, error) {
	enc, err := seal(s.key, []byte(body))
	if err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`INSERT INTO items(type,title,size,body_enc,created_at) VALUES(?,?,?,?,?)`,
		typ, title, len(body), enc, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) AddFile(title, filename string, r io.Reader) (int64, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return 0, err
	}
	enc, err := seal(s.key, data)
	if err != nil {
		return 0, err
	}
	name := randomName()
	p, err := s.blobPath(name)
	if err != nil {
		return 0, err
	}
	if err := os.WriteFile(p, enc, 0o600); err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`INSERT INTO items(type,title,filename,size,blob_name,created_at) VALUES(?,?,?,?,?,?)`,
		TypeFile, title, sanitizeFilename(filename), len(data), name, time.Now().Unix())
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
		pt, err := open(s.key, enc)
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
func (s *Store) List(typ, q string) ([]*Item, error) {
	query := `SELECT ` + cols + ` FROM items`
	var args []any
	if typ == TypeSnippet || typ == TypeNote || typ == TypeFile || typ == TypeSecret {
		query += ` WHERE type=?`
		args = append(args, typ)
	}
	query += ` ORDER BY pinned DESC, created_at DESC, id DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	q = strings.ToLower(strings.TrimSpace(q))
	var out []*Item
	for rows.Next() {
		it, err := s.scan(rows)
		if err != nil {
			return nil, err
		}
		if q != "" &&
			!strings.Contains(strings.ToLower(it.Title), q) &&
			!strings.Contains(strings.ToLower(it.Filename), q) &&
			!strings.Contains(strings.ToLower(it.Body), q) {
			continue
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

func (s *Store) ReadFile(it *Item) ([]byte, error) {
	p, err := s.blobPath(it.BlobName)
	if err != nil {
		return nil, err
	}
	enc, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	return open(s.key, enc)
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
	enc, err := seal(s.key, []byte(body))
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
	}
	_, err = s.db.Exec(`DELETE FROM items WHERE id=?`, id)
	return err
}
