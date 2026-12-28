package store

import (
	"errors"
	"fmt"
	"os"

	"stash/internal/crypto"
)

// RekeyResult summarizes a completed Rekey.
type RekeyResult struct {
	Items         int
	Files         int
	MissingFiles  int
	RevokedShares int64
	EndedSessions int64
	// Unreferenced counts leftover files in the blobs directory that no item uses. They were not touched.
	Unreferenced int
}

// Rekey re-encrypts everything in the store under newKey. New copies of all files are written first
// and the database switches over in one transaction, so a failure at any point before that leaves the
// data readable with the old key. It needs free space for a second copy of the files.
//
// Share links and sessions are removed: both are stored only as hashes keyed with the old secret.
// The store keeps using the old key, so close it afterwards.
func (s *Store) Rekey(newKey []byte) (res RekeyResult, err error) {
	s.stopPurging()

	type itemRow struct {
		id                               int64
		typ, title, filename, tags, blob string
		body                             []byte
	}
	type fileRow struct {
		id             int64
		filename, blob string
	}
	var items []itemRow
	rows, err := s.db.Query(`SELECT id, type, title, filename, tags, blob_name, body_enc FROM items`)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var it itemRow
		if err := rows.Scan(&it.id, &it.typ, &it.title, &it.filename, &it.tags, &it.blob, &it.body); err != nil {
			rows.Close()
			return res, err
		}
		items = append(items, it)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}
	var files []fileRow
	rows, err = s.db.Query(`SELECT id, filename, blob_name FROM item_files`)
	if err != nil {
		return res, err
	}
	for rows.Next() {
		var f fileRow
		if err := rows.Scan(&f.id, &f.filename, &f.blob); err != nil {
			rows.Close()
			return res, err
		}
		files = append(files, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return res, err
	}

	// Phase 1: write re-encrypted copies next to the originals.
	renamed := map[string]string{}
	committed := false
	defer func() {
		if !committed {
			for _, name := range renamed {
				s.removeBlobFiles(name)
			}
		}
	}()
	copyBlob := func(owner string, blob string) error {
		if blob == "" {
			return nil
		}
		rc, _, err := s.OpenBlob(blob)
		if errors.Is(err, os.ErrNotExist) {
			res.MissingFiles++
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", owner, err)
		}
		defer rc.Close()
		name, _, err := s.sealBlobIn(s.blobDir, newKey, rc)
		if err != nil {
			return fmt.Errorf("%s: %w", owner, err)
		}
		renamed[blob] = name
		res.Files++
		return s.syncBlob(name)
	}
	for _, it := range items {
		if err := copyBlob(fmt.Sprintf("file of item %d", it.id), it.blob); err != nil {
			return res, err
		}
	}
	for _, f := range files {
		if err := copyBlob(fmt.Sprintf("bundle file %d", f.id), f.blob); err != nil {
			return res, err
		}
	}
	newName := func(blob string) string {
		if n, ok := renamed[blob]; ok {
			return n
		}
		return blob
	}

	// Phase 2: switch the database over.
	tx, err := s.db.Begin()
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	reseal := func(scope, newScope, stored string) (string, error) {
		v, err := decryptField(s.key, scope, stored)
		if err != nil {
			return "", fmt.Errorf("%s: %w", scope, err)
		}
		return sealField(newKey, newScope, v)
	}
	for _, it := range items {
		var next [3]string
		for i, col := range []struct{ name, stored string }{{"title", it.title}, {"filename", it.filename}, {"tags", it.tags}} {
			scope := itemField(it.id, col.name)
			if next[i], err = reseal(scope, scope, col.stored); err != nil {
				return res, err
			}
		}
		body := it.body
		if len(body) > 0 {
			pt, err := crypto.OpenWithAAD(s.key, body, itemAAD(it.id, it.typ))
			if err != nil {
				return res, fmt.Errorf("item %d: %w", it.id, err)
			}
			if body, err = crypto.SealWithAAD(newKey, pt, itemAAD(it.id, it.typ)); err != nil {
				return res, err
			}
		}
		if _, err := tx.Exec(`UPDATE items SET title=?, filename=?, tags=?, blob_name=?, body_enc=? WHERE id=?`,
			next[0], next[1], next[2], newName(it.blob), body, it.id); err != nil {
			return res, err
		}
		res.Items++
	}
	for _, f := range files {
		name := newName(f.blob)
		filename, err := reseal(fileField(f.blob), fileField(name), f.filename)
		if err != nil {
			return res, err
		}
		if _, err := tx.Exec(`UPDATE item_files SET filename=?, blob_name=? WHERE id=?`, filename, name, f.id); err != nil {
			return res, err
		}
	}
	r, err := tx.Exec(`DELETE FROM shares`)
	if err != nil {
		return res, err
	}
	res.RevokedShares, _ = r.RowsAffected()
	if r, err = tx.Exec(`DELETE FROM sessions`); err != nil {
		return res, err
	}
	res.EndedSessions, _ = r.RowsAffected()
	marker, err := newKeyCheck(newKey)
	if err != nil {
		return res, err
	}
	if err := metaSet(tx, metaKeyCheck, marker); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	committed = true

	// Phase 3: drop everything still encrypted under the old key.
	for blob := range renamed {
		s.removeBlobFiles(blob)
	}
	res.Unreferenced = s.countUnreferenced(renamed)
	s.compact()
	return res, nil
}

func (s *Store) countUnreferenced(renamed map[string]string) int {
	used := map[string]bool{}
	for _, name := range renamed {
		used[name] = true
	}
	entries, err := os.ReadDir(s.blobDir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && !used[e.Name()] {
			n++
		}
	}
	return n
}

// syncBlob flushes a blob to stable storage, so the original can be deleted safely.
func (s *Store) syncBlob(name string) error {
	p, err := s.blobPath(name)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
