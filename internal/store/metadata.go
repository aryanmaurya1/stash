package store

import (
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"strings"

	"stash/internal/crypto"
)

// ErrWrongSecret means the configured master secret is not the one this data was encrypted with.
var ErrWrongSecret = errors.New("STASH_SECRET does not match the data in this directory")

// Titles, filenames, tags, and session labels are stored as fieldPrefix + base64(AES-256-GCM), bound
// to the row and column they belong to. Item types, sizes, and timestamps stay readable.
const fieldPrefix = "m1:"

const unreadableField = "[unreadable]"

func itemField(id int64, column string) string { return fmt.Sprintf("item:%d:%s", id, column) }
func fileField(blobName string) string         { return "file:" + blobName }
func sessionField(idHash string) string        { return "session:" + idHash }

func sealField(key []byte, scope, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	enc, err := crypto.SealWithAAD(key, []byte(value), []byte("field:"+scope))
	if err != nil {
		return "", err
	}
	return fieldPrefix + base64.RawStdEncoding.EncodeToString(enc), nil
}

func decryptField(key []byte, scope, stored string) (string, error) {
	raw, ok := strings.CutPrefix(stored, fieldPrefix)
	if !ok {
		return stored, nil // not upgraded yet
	}
	enc, err := base64.RawStdEncoding.DecodeString(raw)
	if err != nil {
		return "", err
	}
	pt, err := crypto.OpenWithAAD(key, enc, []byte("field:"+scope))
	return string(pt), err
}

// openField decrypts a metadata field. A damaged field is shown as unreadable instead of failing the
// whole listing, so the item it belongs to can still be opened or deleted.
func (s *Store) openField(scope, stored string) string {
	v, err := decryptField(s.key, scope, stored)
	if err != nil {
		log.Printf("cannot decrypt metadata %s: %v", scope, err)
		return unreadableField
	}
	return v
}

func metaGet(q interface {
	QueryRow(string, ...any) *sql.Row
}, key string) (string, error) {
	var v string
	err := q.QueryRow(`SELECT value FROM meta WHERE key=?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

func metaSet(tx *sql.Tx, key, value string) error {
	_, err := tx.Exec(`INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

const (
	metaKeyCheck       = "key_check"
	metaMetadataFormat = "metadata_format"
	metaCredentialTag  = "credential_tag"
)

var keyCheckAAD = []byte("key-check")

func newKeyCheck(key []byte) (string, error) {
	enc, err := crypto.SealWithAAD(key, []byte("stash"), keyCheckAAD)
	return base64.RawStdEncoding.EncodeToString(enc), err
}

// checkKey verifies the master key against the marker saved in the database. known is false for a
// database that predates the marker and already holds items, which verifyLegacyKey has to settle.
func (s *Store) checkKey() (known bool, err error) {
	marker, err := metaGet(s.db, metaKeyCheck)
	if err != nil {
		return false, err
	}
	if marker == "" {
		var items int
		err := s.db.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&items)
		return items == 0, err
	}
	enc, err := base64.RawStdEncoding.DecodeString(marker)
	if err != nil {
		return false, fmt.Errorf("read key check: %w", err)
	}
	if _, err := crypto.OpenWithAAD(s.key, enc, keyCheckAAD); err != nil {
		return false, ErrWrongSecret
	}
	return true, nil
}

// upgradeMetadata brings share hashes and metadata fields to the current format and records the key
// marker. It must only run once the key is known to be right: anything rewritten under a wrong key
// is lost. Running it again is harmless, and picks up rows an older version may have added since.
func (s *Store) upgradeMetadata() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	format, err := metaGet(tx, metaMetadataFormat)
	if err != nil {
		return err
	}
	sealed, err := rewriteFields(tx, func(scope, stored string) (string, error) {
		// Before the first upgrade every value is plaintext, even one that starts with the prefix.
		if format != "" && strings.HasPrefix(stored, fieldPrefix) {
			return stored, nil
		}
		return sealField(s.key, scope, stored)
	})
	if err != nil {
		return err
	}
	if err := s.rekeyShareHashes(tx); err != nil {
		return err
	}
	marker, err := metaGet(tx, metaKeyCheck)
	if err != nil {
		return err
	}
	if marker == "" {
		if marker, err = newKeyCheck(s.key); err != nil {
			return err
		}
		if err := metaSet(tx, metaKeyCheck, marker); err != nil {
			return err
		}
	}
	if err := metaSet(tx, metaMetadataFormat, "1"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if sealed > 0 {
		log.Printf("encrypted %d titles, filenames, and labels that were stored in plain text", sealed)
		s.compact()
	}
	return nil
}

// compact rebuilds the database file so replaced values do not linger in unused pages.
func (s *Store) compact() {
	if _, err := s.db.Exec(`VACUUM`); err != nil {
		log.Println("compact database (old values may remain in unused space):", err)
	}
}

// rewriteFields passes every non-empty metadata field through f, saves the ones that changed, and
// returns how many did.
func rewriteFields(tx *sql.Tx, f func(scope, stored string) (string, error)) (int, error) {
	type field struct {
		update string
		rowKey any
		scope  string
		stored string
	}
	var fields []field
	collect := func(query string, scan func(*sql.Rows) ([]field, error)) error {
		rows, err := tx.Query(query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			fs, err := scan(rows)
			if err != nil {
				return err
			}
			fields = append(fields, fs...)
		}
		return rows.Err()
	}
	if err := collect(`SELECT id, title, filename, tags FROM items`, func(r *sql.Rows) ([]field, error) {
		var id int64
		var title, filename, tags string
		err := r.Scan(&id, &title, &filename, &tags)
		return []field{
			{`UPDATE items SET title=? WHERE id=?`, id, itemField(id, "title"), title},
			{`UPDATE items SET filename=? WHERE id=?`, id, itemField(id, "filename"), filename},
			{`UPDATE items SET tags=? WHERE id=?`, id, itemField(id, "tags"), tags},
		}, err
	}); err != nil {
		return 0, err
	}
	if err := collect(`SELECT id, blob_name, filename FROM item_files`, func(r *sql.Rows) ([]field, error) {
		var id int64
		var blobName, filename string
		err := r.Scan(&id, &blobName, &filename)
		return []field{{`UPDATE item_files SET filename=? WHERE id=?`, id, fileField(blobName), filename}}, err
	}); err != nil {
		return 0, err
	}
	if err := collect(`SELECT id_hash, label FROM sessions`, func(r *sql.Rows) ([]field, error) {
		var idHash, label string
		err := r.Scan(&idHash, &label)
		return []field{{`UPDATE sessions SET label=? WHERE id_hash=?`, idHash, sessionField(idHash), label}}, err
	}); err != nil {
		return 0, err
	}

	changed := 0
	for _, fd := range fields {
		if fd.stored == "" {
			continue
		}
		next, err := f(fd.scope, fd.stored)
		if err != nil {
			return changed, fmt.Errorf("%s: %w", fd.scope, err)
		}
		if next == fd.stored {
			continue
		}
		if _, err := tx.Exec(fd.update, next, fd.rowKey); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, nil
}
