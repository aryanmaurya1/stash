package main

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	TypeSnippet = "snippet"
	TypeNote    = "note"
	TypeFile    = "file"
	TypeSecret  = "secret"

	SectionImage    = "image"
	SectionDocument = "document"
	SectionMedia    = "media"
	SectionArchive  = "archive"
)

type TypeCounts struct {
	All       int `json:"all"`
	Snippets  int `json:"snippets"`
	Notes     int `json:"notes"`
	Images    int `json:"images"`
	Documents int `json:"documents"`
	Media     int `json:"media"`
	Archives  int `json:"archives"`
	Files     int `json:"files"`
	Secrets   int `json:"secrets"`
}

func (c *TypeCounts) add(typ, filename string) {
	c.All++
	switch typ {
	case TypeSnippet:
		c.Snippets++
	case TypeNote:
		c.Notes++
	case TypeSecret:
		c.Secrets++
	case TypeFile:
		c.Files++
		switch fileSection(filename) {
		case SectionImage:
			c.Images++
		case SectionDocument:
			c.Documents++
		case SectionMedia:
			c.Media++
		case SectionArchive:
			c.Archives++
		}
	}
}

func fileSection(filename string) string {
	lower := strings.ToLower(filepath.Base(filename))
	for _, multi := range []string{".tar.gz", ".tar.bz2", ".tar.xz", ".tar.zst"} {
		if strings.HasSuffix(lower, multi) {
			return SectionArchive
		}
	}
	switch lower {
	case "readme", "license", "changelog", "config", "kubeconfig":
		return SectionDocument
	}
	switch strings.ToLower(filepath.Ext(lower)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".bmp", ".ico", ".svg",
		".tif", ".tiff", ".heic", ".heif", ".jfif", ".psd", ".raw", ".dng":
		return SectionImage
	case ".pdf", ".doc", ".docx", ".odt", ".rtf", ".pages", ".tex",
		".xls", ".xlsx", ".ods", ".numbers", ".csv", ".tsv",
		".ppt", ".pptx", ".odp", ".keynote", ".epub", ".mobi", ".djvu",
		".txt", ".md", ".markdown", ".rst", ".org", ".log",
		".json", ".jsonl", ".ndjson", ".yaml", ".yml", ".toml", ".xml", ".ini", ".cfg", ".conf":
		return SectionDocument
	case ".mp4", ".m4v", ".webm", ".mov", ".ogv", ".mkv", ".avi", ".wmv", ".flv", ".3gp", ".mpeg", ".mpg",
		".mp3", ".wav", ".ogg", ".opus", ".m4a", ".flac", ".aac", ".wma", ".aiff":
		return SectionMedia
	case ".zip", ".tar", ".gz", ".tgz", ".bz2", ".tbz2", ".xz", ".txz", ".7z", ".rar", ".zst":
		return SectionArchive
	default:
		return ""
	}
}

type ReadAtSeekCloser interface {
	io.ReadSeekCloser
	io.ReaderAt
}

type Item struct {
	ID            int64
	Type          string
	Title         string
	Filename      string
	Size          int64
	Body          string // decrypted text (snippet/note/secret)
	BlobName      string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	ExpiresAt     time.Time // zero if no expiry
	BurnAfterRead bool
	Tags          []string
	Pinned        bool
}

type ItemOpts struct {
	ExpiresAt     time.Time
	BurnAfterRead bool
	Tags          []string
}

type EditOpts struct {
	Tags          []string
	HasTags       bool
	ExpiresAt     time.Time
	UpdateExpiry  bool
	BurnAfterRead bool
	UpdateBurn    bool
}

type ListFilter struct {
	Type   string
	Q      string
	Tag    string
	Sort   string // "newest" (default), "oldest", "updated", "largest", "title"
	Limit  int
	Offset int
}

type TagCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type ZipEntry struct {
	Name       string `json:"name"`
	Size       int64  `json:"size"`
	Compressed int64  `json:"compressed"`
	IsDir      bool   `json:"is_dir"`
	ModTime    string `json:"mod_time"`
}

type Share struct {
	ID        int64     `json:"id"`
	ItemID    int64     `json:"item_id"`
	ItemTitle string    `json:"item_title"`
	ItemType  string    `json:"item_type"`
	ExpiresAt time.Time `json:"expires_at"`
	MaxViews  int       `json:"max_views"`
	Views     int       `json:"views"`
	CreatedAt time.Time `json:"created_at"`
}

type SessionInfo struct {
	ID        string `json:"id"`
	User      string `json:"user"`
	Label     string `json:"label"`
	CreatedAt int64  `json:"created_at"`
	ExpiresAt int64  `json:"expires_at"`
	Current   bool   `json:"current"`
}

type APITokenInfo struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	Prefix     string `json:"prefix"`
	CreatedAt  int64  `json:"created_at"`
	LastUsedAt int64  `json:"last_used_at"`
}

type VaultStats struct {
	All            int   `json:"all"`
	Snippets       int   `json:"snippets"`
	Notes          int   `json:"notes"`
	Files          int   `json:"files"`
	Secrets        int   `json:"secrets"`
	DBBytes        int64 `json:"db_bytes"`
	BlobBytes      int64 `json:"blob_bytes"`
	BlobCount      int   `json:"blob_count"`
	ActiveSessions int   `json:"active_sessions"`
	ActiveShares   int   `json:"active_shares"`
}

type Store struct {
	db        *sql.DB
	dataDir   string
	blobDir   string
	dbPath    string
	key       []byte
	stopOnce  sync.Once
	stopPurge chan struct{}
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
		pinned INTEGER NOT NULL DEFAULT 0,
		expires_at INTEGER NOT NULL DEFAULT 0,
		burn_after_read INTEGER NOT NULL DEFAULT 0,
		tags TEXT NOT NULL DEFAULT '',
		updated_at INTEGER NOT NULL DEFAULT 0
	)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	// Idempotent schema migrations for existing databases.
	for _, stmt := range []string{
		`ALTER TABLE items ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE items ADD COLUMN expires_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE items ADD COLUMN burn_after_read INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE items ADD COLUMN tags TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE items ADD COLUMN updated_at INTEGER NOT NULL DEFAULT 0`,
	} {
		_, _ = db.Exec(stmt)
	}
	_, _ = db.Exec(`UPDATE items SET updated_at = created_at WHERE updated_at = 0`)

	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS sessions (
		id_hash TEXT PRIMARY KEY,
		user TEXT NOT NULL,
		expires_at INTEGER NOT NULL,
		created_at INTEGER NOT NULL DEFAULT 0,
		label TEXT NOT NULL DEFAULT ''
	)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	for _, stmt := range []string{
		`ALTER TABLE sessions ADD COLUMN created_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE sessions ADD COLUMN label TEXT NOT NULL DEFAULT ''`,
	} {
		_, _ = db.Exec(stmt)
	}

	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS shares (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		token_hash TEXT NOT NULL UNIQUE,
		item_id INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		max_views INTEGER NOT NULL DEFAULT 0,
		views INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL
	)`)
	if err != nil {
		db.Close()
		return nil, err
	}

	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS api_tokens (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL,
		prefix TEXT NOT NULL,
		token_hash TEXT NOT NULL UNIQUE,
		created_at INTEGER NOT NULL,
		last_used_at INTEGER NOT NULL DEFAULT 0
	)`)
	if err != nil {
		db.Close()
		return nil, err
	}

	_ = os.Chmod(dbPath, 0o600)
	st := &Store{
		db:        db,
		dataDir:   dataDir,
		blobDir:   blobDir,
		dbPath:    dbPath,
		key:       key,
		stopPurge: make(chan struct{}),
	}
	_, _ = st.PurgeExpired()
	go st.purgeLoop()
	return st, nil
}

func (s *Store) purgeLoop() {
	t := time.NewTicker(1 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-s.stopPurge:
			return
		case <-t.C:
			_, _ = s.PurgeExpired()
		}
	}
}

func (s *Store) Close() error {
	s.stopOnce.Do(func() { close(s.stopPurge) })
	return s.db.Close()
}

// PurgeExpired removes any expired items (plus their encrypted blobs and cached thumbnails),
// expired or orphaned share links, and expired sessions.
func (s *Store) PurgeExpired() (int, error) {
	now := time.Now().Unix()
	rows, err := s.db.Query(`SELECT id, blob_name FROM items WHERE expires_at > 0 AND expires_at <= ?`, now)
	if err != nil {
		return 0, err
	}
	type deadItem struct {
		id   int64
		blob string
	}
	var dead []deadItem
	for rows.Next() {
		var d deadItem
		if err := rows.Scan(&d.id, &d.blob); err == nil {
			dead = append(dead, d)
		}
	}
	rows.Close()

	for _, d := range dead {
		s.removeBlobFiles(d.blob)
		_, _ = s.db.Exec(`DELETE FROM shares WHERE item_id=?`, d.id)
		_, _ = s.db.Exec(`DELETE FROM items WHERE id=?`, d.id)
	}
	_, _ = s.db.Exec(`DELETE FROM shares WHERE expires_at <= ? OR (max_views > 0 AND views >= max_views) OR item_id NOT IN (SELECT id FROM items)`, now)
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now)
	return len(dead), nil
}

func (s *Store) removeBlobFiles(blobName string) {
	if blobName == "" {
		return
	}
	if p, err := s.blobPath(blobName); err == nil {
		_ = os.Remove(p)
	}
	if tp, err := s.thumbPath(blobName); err == nil {
		_ = os.Remove(tp)
	}
}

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
	return s.CreateSessionWithMeta(idHash, user, "", exp)
}

func (s *Store) CreateSessionWithMeta(idHash, user, label string, exp time.Time) error {
	now := time.Now().Unix()
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now)
	label = truncateRunes(strings.TrimSpace(label), 120)
	_, err := s.db.Exec(`INSERT INTO sessions(id_hash, user, expires_at, created_at, label) VALUES(?,?,?,?,?)`,
		idHash, user, exp.Unix(), now, label)
	return err
}

func (s *Store) UpdateSessionLabel(idHash, label string) {
	if idHash == "" || label == "" {
		return
	}
	label = truncateRunes(strings.TrimSpace(label), 120)
	_, _ = s.db.Exec(`UPDATE sessions SET label=? WHERE id_hash=?`, label, idHash)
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

func (s *Store) ListSessions(currentIDHash string) ([]SessionInfo, error) {
	now := time.Now().Unix()
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now)
	rows, err := s.db.Query(`SELECT id_hash, user, label, created_at, expires_at FROM sessions ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionInfo
	for rows.Next() {
		var idHash, user, label string
		var created, expires int64
		if err := rows.Scan(&idHash, &user, &label, &created, &expires); err != nil {
			return nil, err
		}
		shortID := idHash
		if len(shortID) > 12 {
			shortID = shortID[:12]
		}
		out = append(out, SessionInfo{
			ID:        shortID,
			User:      user,
			Label:     label,
			CreatedAt: created,
			ExpiresAt: expires,
			Current:   currentIDHash != "" && idHash == currentIDHash,
		})
	}
	return out, rows.Err()
}

func (s *Store) RevokeOtherSessions(currentIDHash string) (int64, error) {
	if currentIDHash == "" {
		return 0, errors.New("no current session")
	}
	res, err := s.db.Exec(`DELETE FROM sessions WHERE id_hash <> ?`, currentIDHash)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *Store) RevokeSessionPrefix(prefix, currentIDHash string) error {
	prefix = strings.TrimSpace(prefix)
	if len(prefix) < 8 {
		return errors.New("invalid session id")
	}
	if currentIDHash != "" && strings.HasPrefix(currentIDHash, prefix) {
		return errors.New("cannot revoke current session here; use logout")
	}
	_, err := s.db.Exec(`DELETE FROM sessions WHERE substr(id_hash, 1, ?) = ?`, len(prefix), prefix)
	return err
}

// ---- UI-Managed CLI API Tokens ----

const maxActiveAPITokens = 25

func (s *Store) CreateAPIToken(name, prefix, tokenHash string) (*APITokenInfo, error) {
	var cnt int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM api_tokens`).Scan(&cnt)
	if cnt >= maxActiveAPITokens {
		return nil, errors.New("maximum of 25 active API keys reached; revoke an unused key first")
	}
	name = truncateRunes(strings.TrimSpace(name), 60)
	if name == "" {
		name = "CLI Key"
	}
	now := time.Now().Unix()
	res, err := s.db.Exec(`INSERT INTO api_tokens(name, prefix, token_hash, created_at, last_used_at) VALUES(?,?,?,?,0)`,
		name, prefix, tokenHash, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &APITokenInfo{
		ID:         id,
		Name:       name,
		Prefix:     prefix,
		CreatedAt:  now,
		LastUsedAt: 0,
	}, nil
}

func (s *Store) ListAPITokens() ([]APITokenInfo, error) {
	rows, err := s.db.Query(`SELECT id, name, prefix, created_at, last_used_at FROM api_tokens ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APITokenInfo
	for rows.Next() {
		var info APITokenInfo
		if err := rows.Scan(&info.ID, &info.Name, &info.Prefix, &info.CreatedAt, &info.LastUsedAt); err != nil {
			return nil, err
		}
		out = append(out, info)
	}
	return out, rows.Err()
}

func (s *Store) ValidAPIToken(tokenHash string) bool {
	if tokenHash == "" {
		return false
	}
	var id int64
	if err := s.db.QueryRow(`SELECT id FROM api_tokens WHERE token_hash=?`, tokenHash).Scan(&id); err != nil {
		return false
	}
	_, _ = s.db.Exec(`UPDATE api_tokens SET last_used_at=? WHERE id=?`, time.Now().Unix(), id)
	return true
}

func (s *Store) RevokeAPIToken(id int64) error {
	_, err := s.db.Exec(`DELETE FROM api_tokens WHERE id=?`, id)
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

// parseTags normalizes comma- or whitespace-separated tag tokens (stripping leading '#').
func parseTags(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || unicode.IsSpace(r)
	})
	seen := map[string]bool{}
	var out []string
	for _, f := range fields {
		f = strings.TrimLeft(f, "#")
		var clean []rune
		for _, r := range strings.ToLower(f) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' {
				clean = append(clean, r)
			}
		}
		tag := strings.Trim(string(clean), "-_.")
		if tag == "" {
			continue
		}
		tag = truncateRunes(tag, 32)
		if !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
			if len(out) >= 12 {
				break
			}
		}
	}
	return out
}

func encodeTags(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	return strings.Join(tags, ",")
}

func decodeTags(s string) []string {
	if s == "" {
		return nil
	}
	return parseTags(s)
}

func hasTag(tags []string, want string) bool {
	want = strings.ToLower(strings.TrimLeft(strings.TrimSpace(want), "#"))
	if want == "" {
		return true
	}
	for _, t := range tags {
		if t == want {
			return true
		}
	}
	return false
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
	if name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || name == "" || name == ".." {
		return "", errors.New("invalid blob name")
	}
	return filepath.Join(s.blobDir, name), nil
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func expToUnix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func (s *Store) AddText(typ, title, body string) (int64, error) {
	return s.AddTextOpts(typ, title, body, ItemOpts{})
}

func (s *Store) AddTextOpts(typ, title, body string, opts ItemOpts) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	now := time.Now().Unix()
	res, err := tx.Exec(`INSERT INTO items(type,title,size,created_at,updated_at,expires_at,burn_after_read,tags) VALUES(?,?,?,?,?,?,?,?)`,
		typ, title, len(body), now, now, expToUnix(opts.ExpiresAt), boolToInt(opts.BurnAfterRead), encodeTags(opts.Tags))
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
	return s.AddFileOpts(title, filename, r, ItemOpts{})
}

func (s *Store) AddFileOpts(title, filename string, r io.Reader, opts ItemOpts) (int64, error) {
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
	now := time.Now().Unix()
	res, err := s.db.Exec(`INSERT INTO items(type,title,filename,size,blob_name,created_at,updated_at,expires_at,burn_after_read,tags) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		TypeFile, title, sanitizeFilename(filename), size, name, now, now, expToUnix(opts.ExpiresAt), boolToInt(opts.BurnAfterRead), encodeTags(opts.Tags))
	if err != nil {
		os.Remove(p)
		return 0, err
	}
	return res.LastInsertId()
}

const cols = `id,type,title,filename,size,body_enc,blob_name,created_at,pinned,expires_at,burn_after_read,tags,updated_at`

func (s *Store) scan(row interface{ Scan(...any) error }) (*Item, error) {
	var it Item
	var enc []byte
	var ts, expTS, updTS int64
	var burnInt int
	var rawTags string
	if err := row.Scan(&it.ID, &it.Type, &it.Title, &it.Filename, &it.Size, &enc, &it.BlobName, &ts, &it.Pinned, &expTS, &burnInt, &rawTags, &updTS); err != nil {
		return nil, err
	}
	it.CreatedAt = time.Unix(ts, 0)
	if updTS > 0 {
		it.UpdatedAt = time.Unix(updTS, 0)
	} else {
		it.UpdatedAt = it.CreatedAt
	}
	if expTS > 0 {
		it.ExpiresAt = time.Unix(expTS, 0)
	}
	it.BurnAfterRead = burnInt != 0
	it.Tags = decodeTags(rawTags)
	if it.Type != TypeFile && enc != nil {
		pt, err := openWithAAD(s.key, enc, itemAAD(it.ID, it.Type))
		if err != nil {
			return nil, err
		}
		it.Body = string(pt)
	}
	return &it, nil
}

func (s *Store) Get(id int64) (*Item, error) {
	_, _ = s.PurgeExpired()
	return s.scan(s.db.QueryRow(`SELECT `+cols+` FROM items WHERE id=?`, id))
}

// Counts returns total item counts per type across all non-expired items.
func (s *Store) Counts() (all, snippets, notes, files, secrets int) {
	return s.FilteredCounts("", "")
}

// FilteredCounts returns item counts per type matching search query q and tag filter.
func (s *Store) FilteredCounts(q, tag string) (all, snippets, notes, files, secrets int) {
	tc := s.FilteredTypeCounts(q, tag)
	return tc.All, tc.Snippets, tc.Notes, tc.Files, tc.Secrets
}

// FilteredTypeCounts returns counts for primary item types plus smart file sections
// (Images, Documents, Media, Archives) matching search query q and tag filter.
func (s *Store) FilteredTypeCounts(q, tag string) (tc TypeCounts) {
	_, _ = s.PurgeExpired()
	q = strings.ToLower(strings.TrimSpace(q))
	tag = strings.ToLower(strings.TrimLeft(strings.TrimSpace(tag), "#"))
	if q == "" && tag == "" {
		rows, err := s.db.Query(`SELECT type, filename FROM items`)
		if err != nil {
			return
		}
		defer rows.Close()
		for rows.Next() {
			var t, fname string
			if err := rows.Scan(&t, &fname); err == nil {
				tc.add(t, fname)
			}
		}
		return
	}

	rows, err := s.db.Query(`SELECT ` + cols + ` FROM items`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		it, err := s.scan(rows)
		if err != nil {
			continue
		}
		if !matchesItem(it, q, tag) {
			continue
		}
		tc.add(it.Type, it.Filename)
	}
	return
}

func matchesItem(it *Item, qLower, tagLower string) bool {
	if tagLower != "" && !hasTag(it.Tags, tagLower) {
		return false
	}
	if qLower == "" {
		return true
	}
	if strings.Contains(strings.ToLower(it.Title), qLower) ||
		strings.Contains(strings.ToLower(it.Filename), qLower) ||
		strings.Contains(strings.ToLower(it.Body), qLower) {
		return true
	}
	for _, t := range it.Tags {
		if strings.Contains(t, qLower) {
			return true
		}
	}
	return false
}

// AllTags returns every tag in use across non-expired items sorted by count desc, name asc.
func (s *Store) AllTags() ([]TagCount, error) {
	_, _ = s.PurgeExpired()
	rows, err := s.db.Query(`SELECT tags FROM items WHERE tags <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err == nil {
			for _, t := range decodeTags(raw) {
				counts[t]++
			}
		}
	}
	out := make([]TagCount, 0, len(counts))
	for name, cnt := range counts {
		out = append(out, TagCount{Name: name, Count: cnt})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out, rows.Err()
}

func (s *Store) List(typ, q string, limit, offset int) ([]*Item, bool, error) {
	return s.ListQuery(ListFilter{Type: typ, Q: q, Limit: limit, Offset: offset})
}

func itemDisplayTitle(it *Item) string {
	if it.Title != "" {
		return strings.ToLower(it.Title)
	}
	if it.Filename != "" {
		return strings.ToLower(it.Filename)
	}
	return "untitled"
}

// ListQuery returns items matching type (or file section), search query, tag, and sort mode.
func (s *Store) ListQuery(f ListFilter) ([]*Item, bool, error) {
	_, _ = s.PurgeExpired()
	query := `SELECT ` + cols + ` FROM items`
	var args []any
	isSection := f.Type == SectionImage || f.Type == SectionDocument || f.Type == SectionMedia || f.Type == SectionArchive
	if f.Type == TypeSnippet || f.Type == TypeNote || f.Type == TypeFile || f.Type == TypeSecret {
		query += ` WHERE type=?`
		args = append(args, f.Type)
	} else if isSection {
		query += ` WHERE type=?`
		args = append(args, TypeFile)
	}
	query += ` ORDER BY pinned DESC, created_at DESC, id DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	q := strings.ToLower(strings.TrimSpace(f.Q))
	tag := strings.ToLower(strings.TrimLeft(strings.TrimSpace(f.Tag), "#"))
	var matched []*Item
	for rows.Next() {
		it, err := s.scan(rows)
		if err != nil {
			return nil, false, err
		}
		if isSection && fileSection(it.Filename) != f.Type {
			continue
		}
		if !matchesItem(it, q, tag) {
			continue
		}
		matched = append(matched, it)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}

	sortMode := strings.ToLower(strings.TrimSpace(f.Sort))
	if sortMode != "" && sortMode != "newest" {
		sort.SliceStable(matched, func(i, j int) bool {
			a, b := matched[i], matched[j]
			if a.Pinned != b.Pinned {
				return a.Pinned
			}
			switch sortMode {
			case "oldest":
				if !a.CreatedAt.Equal(b.CreatedAt) {
					return a.CreatedAt.Before(b.CreatedAt)
				}
				return a.ID < b.ID
			case "updated":
				if !a.UpdatedAt.Equal(b.UpdatedAt) {
					return a.UpdatedAt.After(b.UpdatedAt)
				}
				return a.ID > b.ID
			case "largest":
				if a.Size != b.Size {
					return a.Size > b.Size
				}
				return a.ID > b.ID
			case "title":
				ta, tb := itemDisplayTitle(a), itemDisplayTitle(b)
				if ta != tb {
					return ta < tb
				}
				return a.ID > b.ID
			default:
				return a.ID > b.ID
			}
		})
	}

	start := 0
	if f.Offset > 0 {
		if f.Offset >= len(matched) {
			return nil, false, nil
		}
		start = f.Offset
	}
	rest := matched[start:]
	if f.Limit > 0 && len(rest) > f.Limit {
		return rest[:f.Limit], true, nil
	}
	return rest, false, nil
}

type nopSeekCloser struct {
	*bytes.Reader
}

func (nopSeekCloser) Close() error { return nil }

// OpenFile returns a streaming ReadAtSeekCloser over the decrypted blob and its plaintext size.
func (s *Store) OpenFile(it *Item) (ReadAtSeekCloser, int64, error) {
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

// ListZipEntries reads the central directory of an encrypted .zip blob in constant memory.
func (s *Store) ListZipEntries(it *Item, maxEntries int) ([]ZipEntry, bool, error) {
	rc, size, err := s.OpenFile(it)
	if err != nil {
		return nil, false, err
	}
	defer rc.Close()
	zr, err := zip.NewReader(rc, size)
	if err != nil {
		return nil, false, err
	}
	if maxEntries <= 0 {
		maxEntries = 500
	}
	truncated := len(zr.File) > maxEntries
	limit := min(len(zr.File), maxEntries)
	out := make([]ZipEntry, 0, limit)
	for i := 0; i < limit; i++ {
		zf := zr.File[i]
		info := zf.FileInfo()
		out = append(out, ZipEntry{
			Name:       zf.Name,
			Size:       int64(zf.UncompressedSize64),
			Compressed: int64(zf.CompressedSize64),
			IsDir:      info.IsDir(),
			ModTime:    zf.Modified.UTC().Format("2006-01-02 15:04"),
		})
	}
	return out, truncated, nil
}

type multiReadCloser struct {
	io.Reader
	c1, c2 io.Closer
}

func (m *multiReadCloser) Close() error {
	err1 := m.c1.Close()
	err2 := m.c2.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

// OpenZipEntry streams a single file from inside an encrypted .zip blob.
func (s *Store) OpenZipEntry(it *Item, entryName string) (io.ReadCloser, string, int64, error) {
	rc, size, err := s.OpenFile(it)
	if err != nil {
		return nil, "", 0, err
	}
	zr, err := zip.NewReader(rc, size)
	if err != nil {
		rc.Close()
		return nil, "", 0, err
	}
	for _, zf := range zr.File {
		if zf.Name == entryName && !zf.FileInfo().IsDir() {
			er, err := zf.Open()
			if err != nil {
				rc.Close()
				return nil, "", 0, err
			}
			return &multiReadCloser{Reader: er, c1: er, c2: rc}, sanitizeFilename(zf.Name), int64(zf.UncompressedSize64), nil
		}
	}
	rc.Close()
	return nil, "", 0, os.ErrNotExist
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

// GetOrCreateThumb returns a cached, AES-GCM encrypted low-quality JPEG thumbnail for an image item.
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
	return s.UpdateOpts(id, title, body, EditOpts{})
}

func (s *Store) UpdateOpts(id int64, title, body string, opts EditOpts) error {
	it, err := s.Get(id)
	if err != nil {
		return err
	}
	tags := it.Tags
	if opts.HasTags {
		tags = opts.Tags
	}
	exp := it.ExpiresAt
	if opts.UpdateExpiry {
		exp = opts.ExpiresAt
	}
	burn := it.BurnAfterRead
	if opts.UpdateBurn {
		burn = opts.BurnAfterRead
	}
	now := time.Now().Unix()

	if it.Type == TypeFile {
		_, err = s.db.Exec(`UPDATE items SET title=?, tags=?, expires_at=?, burn_after_read=?, updated_at=? WHERE id=?`,
			title, encodeTags(tags), expToUnix(exp), boolToInt(burn), now, id)
		return err
	}
	enc, err := sealWithAAD(s.key, []byte(body), itemAAD(it.ID, it.Type))
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE items SET title=?, body_enc=?, size=?, tags=?, expires_at=?, burn_after_read=?, updated_at=? WHERE id=?`,
		title, enc, len(body), encodeTags(tags), expToUnix(exp), boolToInt(burn), now, id)
	return err
}

var (
	fenceLineRe = regexp.MustCompile(`^\s*(` + "```" + `|~~~)`)
	taskLineRe  = regexp.MustCompile(`^(\s*(?:[-+*]|\d+[.)])\s+\[)([ xX])(\](?:\s+.*|$))`)
)

// ToggleTask toggles the taskIdx-th GFM task-list checkbox (- [ ] / - [x]) outside fenced code blocks in a Note.
func (s *Store) ToggleTask(id int64, taskIdx int) error {
	if taskIdx < 0 {
		return errors.New("invalid task index")
	}
	it, err := s.Get(id)
	if err != nil {
		return err
	}
	if it.Type != TypeNote {
		return errors.New("not a note")
	}
	lines := strings.Split(it.Body, "\n")
	inFence := false
	cur := 0
	toggled := false
	for i, line := range lines {
		trimmed := strings.TrimRight(line, "\r")
		hasCR := strings.HasSuffix(line, "\r")
		if fenceLineRe.MatchString(trimmed) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if m := taskLineRe.FindStringSubmatch(trimmed); m != nil {
			if cur == taskIdx {
				nextMark := "x"
				if m[2] == "x" || m[2] == "X" {
					nextMark = " "
				}
				rebuilt := m[1] + nextMark + m[3]
				if hasCR {
					rebuilt += "\r"
				}
				lines[i] = rebuilt
				toggled = true
				break
			}
			cur++
		}
	}
	if !toggled {
		return errors.New("task checkbox not found")
	}
	newBody := strings.Join(lines, "\n")
	return s.Update(id, it.Title, newBody)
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
	s.removeBlobFiles(it.BlobName)
	_, _ = s.db.Exec(`DELETE FROM shares WHERE item_id=?`, id)
	_, err = s.db.Exec(`DELETE FROM items WHERE id=?`, id)
	return err
}

// ---- Scoped Share Links ----

func hashShareToken(raw string) string {
	sum := sha256.Sum256([]byte("stash-share:" + raw))
	return hex.EncodeToString(sum[:])
}

func (s *Store) CreateShare(itemID int64, ttl time.Duration, maxViews int) (string, *Share, error) {
	it, err := s.Get(itemID)
	if err != nil {
		return "", nil, err
	}
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	now := time.Now()
	exp := now.Add(ttl)
	if !it.ExpiresAt.IsZero() && it.ExpiresAt.Before(exp) {
		exp = it.ExpiresAt
	}
	if it.BurnAfterRead && (maxViews == 0 || maxViews > 1) {
		maxViews = 1
	}
	if maxViews < 0 {
		maxViews = 0
	}

	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	tok := base64.RawURLEncoding.EncodeToString(b)
	th := hashShareToken(tok)
	res, err := s.db.Exec(`INSERT INTO shares(token_hash, item_id, expires_at, max_views, views, created_at) VALUES(?,?,?,?,0,?)`,
		th, it.ID, exp.Unix(), maxViews, now.Unix())
	if err != nil {
		return "", nil, err
	}
	sid, _ := res.LastInsertId()
	title := it.Title
	if title == "" {
		title = it.Filename
	}
	return tok, &Share{
		ID:        sid,
		ItemID:    it.ID,
		ItemTitle: title,
		ItemType:  it.Type,
		ExpiresAt: exp,
		MaxViews:  maxViews,
		Views:     0,
		CreatedAt: now,
	}, nil
}

// InspectShare checks a share token without incrementing view counters (safe against link-preview bots).
func (s *Store) InspectShare(rawToken string) (*Share, *Item, error) {
	_, _ = s.PurgeExpired()
	th := hashShareToken(rawToken)
	var sh Share
	var expTS, createdTS int64
	err := s.db.QueryRow(`SELECT id, item_id, expires_at, max_views, views, created_at FROM shares WHERE token_hash=?`, th).
		Scan(&sh.ID, &sh.ItemID, &expTS, &sh.MaxViews, &sh.Views, &createdTS)
	if err != nil {
		return nil, nil, err
	}
	sh.ExpiresAt = time.Unix(expTS, 0)
	sh.CreatedAt = time.Unix(createdTS, 0)
	if time.Now().After(sh.ExpiresAt) || (sh.MaxViews > 0 && sh.Views >= sh.MaxViews) {
		_, _ = s.db.Exec(`DELETE FROM shares WHERE id=?`, sh.ID)
		return nil, nil, sql.ErrNoRows
	}
	it, err := s.Get(sh.ItemID)
	if err != nil {
		_, _ = s.db.Exec(`DELETE FROM shares WHERE id=?`, sh.ID)
		return nil, nil, err
	}
	sh.ItemTitle = it.Title
	if sh.ItemTitle == "" {
		sh.ItemTitle = it.Filename
	}
	sh.ItemType = it.Type
	return &sh, it, nil
}

// ConsumeShare atomically increments the share view count and removes the share if max_views is reached.
func (s *Store) ConsumeShare(rawToken string) (*Share, *Item, error) {
	sh, it, err := s.InspectShare(rawToken)
	if err != nil {
		return nil, nil, err
	}
	res, err := s.db.Exec(`UPDATE shares SET views = views + 1 WHERE id=? AND (max_views = 0 OR views < max_views)`, sh.ID)
	if err != nil {
		return nil, nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil, sql.ErrNoRows
	}
	sh.Views++
	if sh.MaxViews > 0 && sh.Views >= sh.MaxViews {
		_, _ = s.db.Exec(`DELETE FROM shares WHERE id=?`, sh.ID)
	}
	return sh, it, nil
}

func (s *Store) ListShares() ([]Share, error) {
	_, _ = s.PurgeExpired()
	rows, err := s.db.Query(`SELECT sh.id, sh.item_id, it.title, it.filename, it.type, sh.expires_at, sh.max_views, sh.views, sh.created_at
		FROM shares sh JOIN items it ON it.id = sh.item_id ORDER BY sh.created_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Share
	for rows.Next() {
		var sh Share
		var title, fname string
		var expTS, createdTS int64
		if err := rows.Scan(&sh.ID, &sh.ItemID, &title, &fname, &sh.ItemType, &expTS, &sh.MaxViews, &sh.Views, &createdTS); err != nil {
			return nil, err
		}
		if title != "" {
			sh.ItemTitle = title
		} else if fname != "" {
			sh.ItemTitle = fname
		} else {
			sh.ItemTitle = "Untitled"
		}
		sh.ExpiresAt = time.Unix(expTS, 0)
		sh.CreatedAt = time.Unix(createdTS, 0)
		out = append(out, sh)
	}
	return out, rows.Err()
}

func (s *Store) RevokeShare(id int64) error {
	_, err := s.db.Exec(`DELETE FROM shares WHERE id=?`, id)
	return err
}

// ---- Vault Status & Encrypted Backup ----

func (s *Store) Stats() (VaultStats, error) {
	var st VaultStats
	st.All, st.Snippets, st.Notes, st.Files, st.Secrets = s.Counts()
	if fi, err := os.Stat(s.dbPath); err == nil {
		st.DBBytes = fi.Size()
	}
	if entries, err := os.ReadDir(s.blobDir); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				if fi, err := e.Info(); err == nil {
					st.BlobBytes += fi.Size()
					st.BlobCount++
				}
			}
		}
	}
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE expires_at > ?`, time.Now().Unix()).Scan(&st.ActiveSessions)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM shares WHERE expires_at > ?`, time.Now().Unix()).Scan(&st.ActiveShares)
	return st, nil
}

// WriteEncryptedBackup streams a .zip backup containing an atomic SQLite snapshot (VACUUM INTO)
// and all encrypted blob/thumbnail files. No plaintext is ever written to the archive.
func (s *Store) WriteEncryptedBackup(w io.Writer) error {
	_, _ = s.PurgeExpired()
	snapName := "backup-snap-" + strings.TrimSuffix(randomName(), ".bin") + ".db"
	snapPath := filepath.Join(s.dataDir, snapName)
	_ = os.Remove(snapPath)
	defer os.Remove(snapPath)

	escaped := strings.ReplaceAll(filepath.ToSlash(snapPath), "'", "''")
	if _, err := s.db.Exec(fmt.Sprintf("VACUUM INTO '%s'", escaped)); err != nil {
		return fmt.Errorf("sqlite snapshot: %w", err)
	}

	zw := zip.NewWriter(w)
	now := time.Now().UTC()

	addDiskFile := func(diskPath, zipName string, method uint16) error {
		f, err := os.Open(diskPath)
		if err != nil {
			return err
		}
		defer f.Close()
		dst, err := zw.CreateHeader(&zip.FileHeader{Name: zipName, Method: method, Modified: now})
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, f)
		return err
	}

	if err := addDiskFile(snapPath, "stash.db", zip.Deflate); err != nil {
		zw.Close()
		return err
	}
	entries, err := os.ReadDir(s.blobDir)
	if err != nil {
		zw.Close()
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if err := addDiskFile(filepath.Join(s.blobDir, e.Name()), "blobs/"+e.Name(), zip.Store); err != nil {
			zw.Close()
			return err
		}
	}
	return zw.Close()
}
