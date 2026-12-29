package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"sort"
	"strings"
	"time"

	"stash/internal/crypto"
	"stash/internal/markdown"
	"stash/internal/media"
)

func itemAAD(id int64, typ string) []byte {
	return []byte(fmt.Sprintf("item:%d:%s", id, typ))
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

func bundleSummary(files []ItemFile) string {
	switch len(files) {
	case 0:
		return "bundle"
	case 1:
		return files[0].Filename
	case 2:
		return TruncateRunes(files[0].Filename+", "+files[1].Filename, 200)
	default:
		return TruncateRunes(fmt.Sprintf("%s, %s +%d more", files[0].Filename, files[1].Filename, len(files)-2), 200)
	}
}

// AddText inserts a snippet, note, or secret without TTL or tags.
func (s *Store) AddText(typ, title, body string) (int64, error) {
	return s.AddTextOpts(typ, title, body, ItemOpts{})
}

// insertItem adds an item row. Fields bound to the row ID are encrypted after the insert assigns it.
func (s *Store) insertItem(tx *sql.Tx, it Item, opts ItemOpts) (int64, error) {
	now := time.Now().Unix()
	res, err := tx.Exec(`INSERT INTO items(type,size,blob_name,created_at,updated_at,expires_at,burn_after_read) VALUES(?,?,?,?,?,?,?)`,
		it.Type, it.Size, it.BlobName, now, now, expToUnix(opts.ExpiresAt), boolToInt(opts.BurnAfterRead))
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	title, err := sealField(s.key, itemField(id, "title"), it.Title)
	if err != nil {
		return 0, err
	}
	filename, err := sealField(s.key, itemField(id, "filename"), it.Filename)
	if err != nil {
		return 0, err
	}
	tags, err := sealField(s.key, itemField(id, "tags"), encodeTags(opts.Tags))
	if err != nil {
		return 0, err
	}
	var body []byte
	if it.Type != TypeFile && it.Type != TypeBundle {
		if body, err = crypto.SealWithAAD(s.key, []byte(it.Body), itemAAD(id, it.Type)); err != nil {
			return 0, err
		}
	}
	_, err = tx.Exec(`UPDATE items SET title=?, filename=?, tags=?, body_enc=? WHERE id=?`, title, filename, tags, body, id)
	return id, err
}

// AddTextOpts encrypts body with AES-256-GCM bound to the new item's ID and type.
func (s *Store) AddTextOpts(typ, title, body string, opts ItemOpts) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := s.insertItem(tx, Item{Type: typ, Title: title, Body: body, Size: int64(len(body))}, opts)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// AddFile streams r into an encrypted blob without TTL or tags.
func (s *Store) AddFile(title, filename string, r io.Reader) (int64, error) {
	return s.AddFileOpts(title, filename, r, ItemOpts{})
}

// AddFileOpts streams r into a 64 KiB chunk-encrypted blob and inserts an item row.
func (s *Store) AddFileOpts(title, filename string, r io.Reader, opts ItemOpts) (int64, error) {
	u, err := s.ReceiveUpload(filename, r)
	if err != nil {
		return 0, err
	}
	defer u.Discard()
	return s.AddUpload(title, u, opts)
}

// AddUpload turns a received upload into a file item.
func (s *Store) AddUpload(title string, u *Upload, opts ItemOpts) (_ int64, err error) {
	if err := u.attach(); err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			s.removeBlobFiles(u.name)
		}
	}()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := s.insertItem(tx, Item{Type: TypeFile, Title: title, Filename: u.Filename, Size: u.Size, BlobName: u.name}, opts)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// AddUploadBundle groups received uploads under one bundle item.
func (s *Store) AddUploadBundle(title string, uploads []*Upload, opts ItemOpts) (_ int64, err error) {
	if len(uploads) == 0 {
		return 0, errors.New("bundle has no files")
	}
	defer func() {
		if err != nil {
			for _, u := range uploads {
				s.removeBlobFiles(u.name)
			}
		}
	}()
	files := make([]ItemFile, len(uploads))
	var total int64
	for i, u := range uploads {
		if err := u.attach(); err != nil {
			return 0, err
		}
		files[i] = ItemFile{Ord: i, Filename: u.Filename, Size: u.Size, BlobName: u.name}
		total += u.Size
	}

	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := s.insertItem(tx, Item{Type: TypeBundle, Title: title, Filename: bundleSummary(files), Size: total}, opts)
	if err != nil {
		return 0, err
	}
	for _, bf := range files {
		filename, err := sealField(s.key, fileField(bf.BlobName), bf.Filename)
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`INSERT INTO item_files(item_id, ord, filename, size, blob_name) VALUES(?,?,?,?,?)`,
			id, bf.Ord, filename, bf.Size, bf.BlobName); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

const cols = `id,type,title,filename,size,body_enc,blob_name,created_at,pinned,expires_at,burn_after_read,tags,updated_at`

// metaCols leaves out the encrypted text, for queries that only need to know about the items.
var metaCols = strings.Replace(cols, "body_enc", "NULL", 1)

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
	it.Title = s.openField(itemField(it.ID, "title"), it.Title)
	it.Filename = s.openField(itemField(it.ID, "filename"), it.Filename)
	it.Tags = decodeTags(s.openField(itemField(it.ID, "tags"), rawTags))
	s.openBody(&it, enc)
	return &it, nil
}

func (s *Store) openBody(it *Item, enc []byte) {
	if it.Type == TypeFile || it.Type == TypeBundle || enc == nil {
		return
	}
	pt, err := crypto.OpenWithAAD(s.key, enc, itemAAD(it.ID, it.Type))
	if err != nil {
		log.Printf("cannot decrypt item %d: %v", it.ID, err)
		it.Damaged = true
	}
	it.Body = string(pt)
}

// loadBodies decrypts the text of items that were read with metaCols.
func (s *Store) loadBodies(items []*Item) error {
	byID := map[int64]*Item{}
	var args []any
	for _, it := range items {
		if it.Type != TypeFile && it.Type != TypeBundle {
			byID[it.ID] = it
			args = append(args, it.ID)
		}
	}
	if len(args) == 0 {
		return nil
	}
	rows, err := s.db.Query(`SELECT id, body_enc FROM items WHERE id IN (?`+strings.Repeat(",?", len(args)-1)+`)`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var enc []byte
		if err := rows.Scan(&id, &enc); err != nil {
			return err
		}
		s.openBody(byID[id], enc)
	}
	return rows.Err()
}

func (s *Store) loadBundleFiles(items []*Item) error {
	byID := map[int64]*Item{}
	var placeholders []string
	var args []any
	for _, it := range items {
		if it != nil && it.Type == TypeBundle {
			byID[it.ID] = it
			placeholders = append(placeholders, "?")
			args = append(args, it.ID)
		}
	}
	if len(byID) == 0 {
		return nil
	}
	rows, err := s.db.Query(
		`SELECT id, item_id, ord, filename, size, blob_name FROM item_files WHERE item_id IN (`+strings.Join(placeholders, ",")+`) ORDER BY item_id ASC, ord ASC, id ASC`,
		args...,
	)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var bf ItemFile
		var itemID int64
		if err := rows.Scan(&bf.ID, &itemID, &bf.Ord, &bf.Filename, &bf.Size, &bf.BlobName); err != nil {
			return err
		}
		bf.Filename = s.openField(fileField(bf.BlobName), bf.Filename)
		if it := byID[itemID]; it != nil {
			it.Files = append(it.Files, bf)
		}
	}
	return rows.Err()
}

// Get fetches and decrypts a single non-expired item (and its child files if it is a bundle).
func (s *Store) Get(id int64) (*Item, error) {
	_, _ = s.PurgeExpired()
	it, err := s.scan(s.db.QueryRow(`SELECT `+cols+` FROM items WHERE id=?`, id))
	if err != nil {
		return nil, err
	}
	if it.Damaged {
		return nil, ErrDamaged
	}
	if it.Type == TypeBundle {
		if err := s.loadBundleFiles([]*Item{it}); err != nil {
			return nil, err
		}
	}
	return it, nil
}

// FindBundleFile locates fileID within a loaded bundle item.
func (s *Store) FindBundleFile(it *Item, fileID int64) (*ItemFile, bool) {
	if it == nil || it.Type != TypeBundle {
		return nil, false
	}
	for i := range it.Files {
		if it.Files[i].ID == fileID {
			return &it.Files[i], true
		}
	}
	return nil, false
}

// Counts returns total item counts per primary type across all non-expired items.
func (s *Store) Counts() (all, snippets, notes, files, secrets int) {
	return s.FilteredCounts("", "")
}

// FilteredCounts returns item counts per primary type matching search query q and tag filter.
func (s *Store) FilteredCounts(q, tag string) (all, snippets, notes, files, secrets int) {
	tc := s.FilteredTypeCounts(q, tag)
	return tc.All, tc.Snippets, tc.Notes, tc.Files, tc.Secrets
}

func itemFileNames(files []ItemFile) []string {
	if len(files) == 0 {
		return nil
	}
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.Filename
	}
	return out
}

func itemHasSection(it *Item, sec string) bool {
	if it.Type == TypeFile {
		return media.FileSection(it.Filename) == sec
	}
	if it.Type == TypeBundle {
		for _, bf := range it.Files {
			if media.FileSection(bf.Filename) == sec {
				return true
			}
		}
	}
	return false
}

// FilteredTypeCounts returns counts for primary item types plus smart file sections
// (Images, Documents, Media, Archives) matching search query q and tag filter.
func (s *Store) FilteredTypeCounts(q, tag string) (tc TypeCounts) {
	_, _ = s.PurgeExpired()
	q = strings.ToLower(strings.TrimSpace(q))
	tag = strings.ToLower(strings.TrimLeft(strings.TrimSpace(tag), "#"))
	if q == "" && tag == "" {
		type liteRow struct {
			id    int64
			typ   string
			fname string
		}
		rows, err := s.db.Query(`SELECT id, type, filename FROM items`)
		if err != nil {
			return
		}
		var list []liteRow
		hasBundle := false
		for rows.Next() {
			var r liteRow
			if err := rows.Scan(&r.id, &r.typ, &r.fname); err == nil {
				r.fname = s.openField(itemField(r.id, "filename"), r.fname)
				if r.typ == TypeBundle {
					hasBundle = true
				}
				list = append(list, r)
			}
		}
		rows.Close()

		var bundleNames map[int64][]string
		if hasBundle {
			bundleNames = map[int64][]string{}
			frows, err := s.db.Query(`SELECT item_id, blob_name, filename FROM item_files ORDER BY ord ASC, id ASC`)
			if err == nil {
				for frows.Next() {
					var iid int64
					var blob, fn string
					if frows.Scan(&iid, &blob, &fn) == nil {
						bundleNames[iid] = append(bundleNames[iid], s.openField(fileField(blob), fn))
					}
				}
				frows.Close()
			}
		}
		for _, r := range list {
			tc.add(r.typ, r.fname, bundleNames[r.id])
		}
		return
	}

	rows, err := s.db.Query(`SELECT ` + metaCols + ` FROM items`)
	if err != nil {
		return
	}
	var scanned []*Item
	for rows.Next() {
		it, err := s.scan(rows)
		if err != nil {
			continue
		}
		scanned = append(scanned, it)
	}
	rows.Close()
	_ = s.loadBundleFiles(scanned)

	for _, it := range scanned {
		if !matchesItem(it, q, tag) {
			continue
		}
		tc.add(it.Type, it.Filename, itemFileNames(it.Files))
	}
	return
}

// matchesItem searches titles, filenames, and tags. The text of an item is not searched, so that a
// search does not have to decrypt all of them.
func matchesItem(it *Item, qLower, tagLower string) bool {
	if tagLower != "" && !hasTag(it.Tags, tagLower) {
		return false
	}
	if qLower == "" {
		return true
	}
	if strings.Contains(strings.ToLower(it.Title), qLower) ||
		strings.Contains(strings.ToLower(it.Filename), qLower) {
		return true
	}
	for _, bf := range it.Files {
		if strings.Contains(strings.ToLower(bf.Filename), qLower) {
			return true
		}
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
	rows, err := s.db.Query(`SELECT id, tags FROM items WHERE tags <> ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var id int64
		var raw string
		if err := rows.Scan(&id, &raw); err == nil {
			for _, t := range decodeTags(s.openField(itemField(id, "tags"), raw)) {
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

// List is a shorthand wrapper around ListQuery.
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
	q := strings.ToLower(strings.TrimSpace(f.Q))
	query := `SELECT ` + metaCols + ` FROM items`
	var args []any
	isSection := f.Type == SectionImage || f.Type == SectionDocument || f.Type == SectionMedia || f.Type == SectionArchive
	if f.Type == TypeSnippet || f.Type == TypeNote || f.Type == TypeSecret || f.Type == TypeBundle {
		query += ` WHERE type=?`
		args = append(args, f.Type)
	} else if f.Type == TypeFile || isSection {
		query += ` WHERE type IN (?,?)`
		args = append(args, TypeFile, TypeBundle)
	}
	query += ` ORDER BY pinned DESC, created_at DESC, id DESC`
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, false, err
	}

	var scanned []*Item
	for rows.Next() {
		it, err := s.scan(rows)
		if err != nil {
			rows.Close()
			return nil, false, err
		}
		scanned = append(scanned, it)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, false, err
	}
	rows.Close()

	if err := s.loadBundleFiles(scanned); err != nil {
		return nil, false, err
	}

	tag := strings.ToLower(strings.TrimLeft(strings.TrimSpace(f.Tag), "#"))
	var matched []*Item
	for _, it := range scanned {
		if isSection && !itemHasSection(it, f.Type) {
			continue
		}
		if !matchesItem(it, q, tag) {
			continue
		}
		matched = append(matched, it)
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
	shown, hasMore := matched[start:], false
	if f.Limit > 0 && len(shown) > f.Limit {
		shown, hasMore = shown[:f.Limit], true
	}
	if err := s.loadBodies(shown); err != nil {
		return nil, false, err
	}
	return shown, hasMore, nil
}

// Update modifies title and body without altering tags or TTL.
func (s *Store) Update(id int64, title, body string) error {
	return s.UpdateOpts(id, title, body, EditOpts{})
}

// UpdateOpts updates an item's title, body (for text items), tags, expiry, and burn settings.
func (s *Store) UpdateOpts(id int64, title, body string, opts EditOpts) error {
	s.editMu.Lock()
	defer s.editMu.Unlock()
	it, err := s.Get(id)
	if err != nil {
		return err
	}
	return s.update(it, title, body, opts)
}

// update writes changes to it, which the caller loaded while holding editMu.
func (s *Store) update(it *Item, title, body string, opts EditOpts) error {
	id := it.ID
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
	encTitle, err := sealField(s.key, itemField(id, "title"), title)
	if err != nil {
		return err
	}
	encTags, err := sealField(s.key, itemField(id, "tags"), encodeTags(tags))
	if err != nil {
		return err
	}

	if it.Type == TypeFile || it.Type == TypeBundle {
		_, err = s.db.Exec(`UPDATE items SET title=?, tags=?, expires_at=?, burn_after_read=?, updated_at=? WHERE id=?`,
			encTitle, encTags, expToUnix(exp), boolToInt(burn), now, id)
		return err
	}
	enc, err := crypto.SealWithAAD(s.key, []byte(body), itemAAD(it.ID, it.Type))
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE items SET title=?, body_enc=?, size=?, tags=?, expires_at=?, burn_after_read=?, updated_at=? WHERE id=?`,
		encTitle, enc, len(body), encTags, expToUnix(exp), boolToInt(burn), now, id)
	return err
}

// ToggleTask flips the taskIdx-th checkbox of a note, counted the way the rendered note shows them.
func (s *Store) ToggleTask(id int64, taskIdx int) error {
	s.editMu.Lock()
	defer s.editMu.Unlock()
	it, err := s.Get(id)
	if err != nil {
		return err
	}
	if it.Type != TypeNote {
		return errors.New("not a note")
	}
	body, ok := markdown.ToggleTask(it.Body, taskIdx)
	if !ok {
		return errors.New("task checkbox not found")
	}
	return s.update(it, it.Title, body, EditOpts{})
}

// TogglePin flips the pinned state of item id.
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

// Delete removes item id, its share links, and all associated encrypted blobs and thumbnails. It does
// not decrypt anything, so damaged items can be deleted too.
func (s *Store) Delete(id int64) error {
	blobs, err := s.deleteRows(id)
	if err != nil {
		return err
	}
	// The rows go first: a backup that starts now never lists an item whose files are already gone.
	for _, b := range blobs {
		s.removeBlobFiles(b)
	}
	return nil
}

// deleteRows deletes every database row of item id and returns the names of its blobs.
func (s *Store) deleteRows(id int64) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var blob string
	if err := tx.QueryRow(`SELECT blob_name FROM items WHERE id=?`, id).Scan(&blob); err != nil {
		return nil, err
	}
	blobs := []string{blob}
	rows, err := tx.Query(`SELECT blob_name FROM item_files WHERE item_id=?`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&blob); err != nil {
			return nil, err
		}
		blobs = append(blobs, blob)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, q := range []string{
		`DELETE FROM shares WHERE item_id=?`,
		`DELETE FROM item_files WHERE item_id=?`,
		`DELETE FROM items WHERE id=?`,
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return nil, err
		}
	}
	return blobs, tx.Commit()
}
