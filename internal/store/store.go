package store

import (
	"archive/zip"
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"stash/internal/crypto"
)

// Store manages the SQLite database and encrypted blob directory on disk.
type Store struct {
	db      *sql.DB
	dataDir string
	blobDir string
	dbPath  string
	lock    *dirLock

	// incomingDir holds uploads that are encrypted but not yet attached to an item.
	incomingDir string

	key       []byte
	shareKey  []byte
	stopOnce  sync.Once
	stopPurge chan struct{}

	burnMu  sync.Mutex
	burning map[int64]struct{} // burn-after-read items currently being delivered
}

// New opens or initializes the SQLite database and encrypted blobs directory inside dataDir,
// runs idempotent schema migrations, and starts background TTL cleanup. It fails with ErrWrongSecret
// if key is not the one the data was encrypted with, and with ErrInUse if another process has the
// directory open. Call MigrateLegacy next, before reading or writing items.
func New(dataDir string, key []byte) (*Store, error) {
	blobDir := filepath.Join(dataDir, "blobs")
	if err := os.MkdirAll(blobDir, 0o700); err != nil {
		return nil, err
	}
	incomingDir := filepath.Join(dataDir, "incoming")
	if err := os.MkdirAll(incomingDir, 0o700); err != nil {
		return nil, err
	}
	lock, err := lockDataDir(dataDir)
	if err != nil {
		return nil, err
	}
	st, err := open(dataDir, key)
	if err != nil {
		lock.release()
		return nil, err
	}
	st.lock = lock
	st.incomingDir = incomingDir
	st.clearIncoming()
	st.clearOldThumbs()
	_, _ = st.PurgeExpired()
	go st.purgeLoop()
	return st, nil
}

// open prepares the database and, if the key can be confirmed, upgrades its contents.
func open(dataDir string, key []byte) (*Store, error) {
	dbPath := filepath.Join(dataDir, "stash.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	// Overwrite deleted and replaced values instead of leaving them in free pages.
	if _, err := db.Exec(`PRAGMA secure_delete = ON`); err != nil {
		db.Close()
		return nil, err
	}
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

	_, _ = db.Exec(`DROP TABLE IF EXISTS api_tokens`)

	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS item_files (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		item_id INTEGER NOT NULL,
		ord INTEGER NOT NULL DEFAULT 0,
		filename TEXT NOT NULL,
		size INTEGER NOT NULL DEFAULT 0,
		blob_name TEXT NOT NULL
	)`)
	if err != nil {
		db.Close()
		return nil, err
	}
	_, _ = db.Exec(`CREATE INDEX IF NOT EXISTS idx_item_files_item ON item_files(item_id, ord)`)

	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS meta (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	)`)
	if err != nil {
		db.Close()
		return nil, err
	}

	_ = os.Chmod(dbPath, 0o600)
	st := &Store{
		db:        db,
		dataDir:   dataDir,
		blobDir:   filepath.Join(dataDir, "blobs"),
		dbPath:    dbPath,
		key:       key,
		shareKey:  crypto.DeriveSubkey(key, "stash-share-v1"),
		stopPurge: make(chan struct{}),
		burning:   map[int64]struct{}{},
	}
	known, err := st.checkKey()
	if err == nil && known {
		err = st.upgradeMetadata()
	}
	if err != nil {
		db.Close()
		return nil, err
	}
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

// Close stops background expiration checks and closes the SQLite handle.
func (s *Store) Close() error {
	s.stopPurging()
	err := s.db.Close()
	s.lock.release()
	return err
}

func (s *Store) stopPurging() {
	s.stopOnce.Do(func() { close(s.stopPurge) })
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
		s.removeItemChildFiles(d.id)
		_, _ = s.db.Exec(`DELETE FROM shares WHERE item_id=?`, d.id)
		_, _ = s.db.Exec(`DELETE FROM items WHERE id=?`, d.id)
	}
	_, _ = s.db.Exec(`DELETE FROM shares WHERE expires_at <= ? OR (max_views > 0 AND views >= max_views) OR item_id NOT IN (SELECT id FROM items)`, now)
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now)
	return len(dead), nil
}

func (s *Store) removeItemChildFiles(itemID int64) {
	rows, err := s.db.Query(`SELECT blob_name FROM item_files WHERE item_id=?`, itemID)
	if err == nil {
		var blobs []string
		for rows.Next() {
			var b string
			if rows.Scan(&b) == nil && b != "" {
				blobs = append(blobs, b)
			}
		}
		rows.Close()
		for _, b := range blobs {
			s.removeBlobFiles(b)
		}
	}
	_, _ = s.db.Exec(`DELETE FROM item_files WHERE item_id=?`, itemID)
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

// MigrateLegacy upgrades any pre-HKDF items or single-GCM blob files in place to the
// current HKDF key + AAD + 64 KiB seekable stream format and deletes old blob files, then upgrades
// metadata. Nothing is rewritten unless the key is confirmed against existing data first.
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

	if known, err := s.checkKey(); err != nil {
		return 0, 0, err
	} else if !known {
		if err := s.verifyLegacyKey(legacyKey); err != nil {
			return 0, 0, err
		}
	}

	for _, r := range list {
		if r.typ != TypeFile && r.typ != TypeBundle && len(r.enc) > 0 {
			if _, err := crypto.OpenWithAAD(s.key, r.enc, itemAAD(r.id, r.typ)); err == nil {
				continue
			}
			pt, err := crypto.Open(legacyKey, r.enc)
			if err != nil {
				pt, err = crypto.Open(s.key, r.enc)
				if err != nil {
					return migratedText, migratedFiles, fmt.Errorf("migrate item %d: %w", r.id, err)
				}
			}
			newEnc, err := crypto.SealWithAAD(s.key, pt, itemAAD(r.id, r.typ))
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
			var magic [len(crypto.StreamMagic)]byte
			n, _ := io.ReadFull(f, magic[:])
			if n == len(crypto.StreamMagic) && string(magic[:]) == crypto.StreamMagic {
				f.Close()
				continue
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
			pt, err := crypto.Open(legacyKey, enc)
			if err != nil {
				pt, err = crypto.Open(s.key, enc)
				if err != nil {
					return migratedText, migratedFiles, fmt.Errorf("decrypt legacy blob item %d: %w", r.id, err)
				}
			}
			newName, size, serr := s.sealNewBlob(bytes.NewReader(pt))
			if serr != nil {
				return migratedText, migratedFiles, fmt.Errorf("reseal blob item %d: %w", r.id, serr)
			}
			if _, err := s.db.Exec(`UPDATE items SET blob_name=?, size=? WHERE id=?`, newName, size, r.id); err != nil {
				s.removeBlobFiles(newName)
				return migratedText, migratedFiles, fmt.Errorf("update blob item %d: %w", r.id, err)
			}
			_ = os.Remove(oldPath)
			migratedFiles++
		}
	}
	if err := s.upgradeMetadata(); err != nil {
		return migratedText, migratedFiles, fmt.Errorf("upgrade metadata: %w", err)
	}
	return migratedText, migratedFiles, nil
}

// verifyLegacyKey confirms the key for a database without a key marker by decrypting existing data.
// One success is enough; it fails only if there was something to try and nothing opened.
func (s *Store) verifyLegacyKey(legacyKey []byte) error {
	tried := false
	bodies, err := s.db.Query(`SELECT id, type, body_enc FROM items WHERE length(body_enc) > 0`)
	if err != nil {
		return err
	}
	defer bodies.Close()
	for bodies.Next() {
		var id int64
		var typ string
		var enc []byte
		if err := bodies.Scan(&id, &typ, &enc); err != nil {
			return err
		}
		tried = true
		if _, err := crypto.OpenWithAAD(s.key, enc, itemAAD(id, typ)); err == nil {
			return nil
		}
		for _, k := range [][]byte{legacyKey, s.key} {
			if _, err := crypto.Open(k, enc); err == nil {
				return nil
			}
		}
	}
	if err := bodies.Err(); err != nil {
		return err
	}
	bodies.Close()

	blobs, err := s.db.Query(`SELECT blob_name FROM items WHERE blob_name <> '' UNION SELECT blob_name FROM item_files`)
	if err != nil {
		return err
	}
	defer blobs.Close()
	for blobs.Next() {
		var name string
		if err := blobs.Scan(&name); err != nil {
			return err
		}
		p, err := s.blobPath(name)
		if err != nil {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		_, err = crypto.OpenStreamFile(s.key, blobAAD(name), f)
		f.Close()
		if err == nil {
			return nil
		}
		// Older whole-file blobs are decrypted, and so verified, by the migration itself.
		tried = tried || !errors.Is(err, crypto.ErrNotStream)
	}
	if err := blobs.Err(); err != nil {
		return err
	}
	if tried {
		return ErrWrongSecret
	}
	return nil
}

// Stats returns storage metrics and active session/share counts for the Vault modal.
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
// and all encrypted blob/thumbnail files. Everything the user typed or uploaded is encrypted; item types,
// sizes, timestamps, and counts are readable without STASH_SECRET.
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
