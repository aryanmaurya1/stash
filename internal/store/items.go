package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"stash/internal/crypto"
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

// AddTextOpts encrypts body with AES-256-GCM bound to the new item's ID and type.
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
	enc, err := crypto.SealWithAAD(s.key, []byte(body), itemAAD(id, typ))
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

// AddFile streams r into an encrypted blob without TTL or tags.
func (s *Store) AddFile(title, filename string, r io.Reader) (int64, error) {
	return s.AddFileOpts(title, filename, r, ItemOpts{})
}

// AddFileOpts streams r into a 64 KiB chunk-encrypted blob and inserts an item row.
func (s *Store) AddFileOpts(title, filename string, r io.Reader, opts ItemOpts) (int64, error) {
	name, size, err := s.sealNewBlob(r)
	if err != nil {
		return 0, err
	}
	now := time.Now().Unix()
	res, err := s.db.Exec(`INSERT INTO items(type,title,filename,size,blob_name,created_at,updated_at,expires_at,burn_after_read,tags) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		TypeFile, title, SanitizeFilename(filename), size, name, now, now, expToUnix(opts.ExpiresAt), boolToInt(opts.BurnAfterRead), encodeTags(opts.Tags))
	if err != nil {
		s.removeBlobFiles(name)
		return 0, err
	}
	return res.LastInsertId()
}

// AddBundleOpts encrypts multiple files into independent stream blobs and groups them under one bundle item.
func (s *Store) AddBundleOpts(title string, inputs []BundleFileInput, opts ItemOpts) (int64, error) {
	if len(inputs) == 0 {
		return 0, errors.New("bundle has no files")
	}
	built := make([]ItemFile, 0, len(inputs))
	cleanup := func() {
		for _, bf := range built {
			s.removeBlobFiles(bf.BlobName)
		}
	}
	var totalSize int64
	for i, in := range inputs {
		rc, err := in.Open()
		if err != nil {
			cleanup()
			return 0, err
		}
		blobName, size, serr := s.sealNewBlob(rc)
		_ = rc.Close()
		if serr != nil {
			cleanup()
			return 0, serr
		}
		totalSize += size
		built = append(built, ItemFile{
			Ord:      i,
			Filename: SanitizeFilename(in.Filename),
			Size:     size,
			BlobName: blobName,
		})
	}

	tx, err := s.db.Begin()
	if err != nil {
		cleanup()
		return 0, err
	}
	defer tx.Rollback()

	now := time.Now().Unix()
	summary := bundleSummary(built)
	res, err := tx.Exec(`INSERT INTO items(type,title,filename,size,blob_name,created_at,updated_at,expires_at,burn_after_read,tags) VALUES(?,?,?,?,?,?,?,?,?,?)`,
		TypeBundle, title, summary, totalSize, "", now, now, expToUnix(opts.ExpiresAt), boolToInt(opts.BurnAfterRead), encodeTags(opts.Tags))
	if err != nil {
		cleanup()
		return 0, err
	}
	itemID, err := res.LastInsertId()
	if err != nil {
		cleanup()
		return 0, err
	}
	for _, bf := range built {
		if _, err := tx.Exec(`INSERT INTO item_files(item_id, ord, filename, size, blob_name) VALUES(?,?,?,?,?)`,
			itemID, bf.Ord, bf.Filename, bf.Size, bf.BlobName); err != nil {
			cleanup()
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		cleanup()
		return 0, err
	}
	return itemID, nil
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
	if it.Type != TypeFile && it.Type != TypeBundle && enc != nil {
		pt, err := crypto.OpenWithAAD(s.key, enc, itemAAD(it.ID, it.Type))
		if err != nil {
			return nil, err
		}
		it.Body = string(pt)
	}
	return &it, nil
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
			frows, err := s.db.Query(`SELECT item_id, filename FROM item_files ORDER BY ord ASC, id ASC`)
			if err == nil {
				for frows.Next() {
					var iid int64
					var fn string
					if frows.Scan(&iid, &fn) == nil {
						bundleNames[iid] = append(bundleNames[iid], fn)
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

	rows, err := s.db.Query(`SELECT ` + cols + ` FROM items`)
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
	query := `SELECT ` + cols + ` FROM items`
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

	q := strings.ToLower(strings.TrimSpace(f.Q))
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
	rest := matched[start:]
	if f.Limit > 0 && len(rest) > f.Limit {
		return rest[:f.Limit], true, nil
	}
	return rest, false, nil
}

// Update modifies title and body without altering tags or TTL.
func (s *Store) Update(id int64, title, body string) error {
	return s.UpdateOpts(id, title, body, EditOpts{})
}

// UpdateOpts updates an item's title, body (for text items), tags, expiry, and burn settings.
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

	if it.Type == TypeFile || it.Type == TypeBundle {
		_, err = s.db.Exec(`UPDATE items SET title=?, tags=?, expires_at=?, burn_after_read=?, updated_at=? WHERE id=?`,
			title, encodeTags(tags), expToUnix(exp), boolToInt(burn), now, id)
		return err
	}
	enc, err := crypto.SealWithAAD(s.key, []byte(body), itemAAD(it.ID, it.Type))
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`UPDATE items SET title=?, body_enc=?, size=?, tags=?, expires_at=?, burn_after_read=?, updated_at=? WHERE id=?`,
		title, enc, len(body), encodeTags(tags), expToUnix(exp), boolToInt(burn), now, id)
	return err
}

var (
	fenceLineRe = regexp.MustCompile("(?m)^\\s*(```|~~~)")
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

// Delete removes item id, its share links, and all associated encrypted blobs and thumbnails.
func (s *Store) Delete(id int64) error {
	it, err := s.Get(id)
	if err != nil {
		return err
	}
	s.removeBlobFiles(it.BlobName)
	s.removeItemChildFiles(id)
	_, _ = s.db.Exec(`DELETE FROM shares WHERE item_id=?`, id)
	_, err = s.db.Exec(`DELETE FROM items WHERE id=?`, id)
	return err
}
