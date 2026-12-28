package store

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"strings"
	"time"
)

// shareHashPrefix marks token hashes keyed with the install's share key. Rows without it predate
// keyed hashing and are upgraded by rekeyShareHashes.
const shareHashPrefix = "h1:"

// generateShareToken returns a random 26-character lowercase token (at least 128 bits).
func generateShareToken() string {
	return strings.ToLower(rand.Text())
}

func shareDigest(raw string) string {
	sum := sha256.Sum256([]byte("stash-share:" + raw))
	return hex.EncodeToString(sum[:])
}

// keyShareDigest binds a token digest to this install, so a copied database or backup cannot be
// used to test token guesses without STASH_SECRET.
func (s *Store) keyShareDigest(digest string) string {
	m := hmac.New(sha256.New, s.shareKey)
	m.Write([]byte(digest))
	return shareHashPrefix + hex.EncodeToString(m.Sum(nil))
}

func (s *Store) hashShareToken(raw string) string {
	return s.keyShareDigest(shareDigest(raw))
}

// rekeyShareHashes upgrades unkeyed token hashes in place. Existing links keep working.
func (s *Store) rekeyShareHashes(tx *sql.Tx) error {
	rows, err := tx.Query(`SELECT id, token_hash FROM shares WHERE token_hash NOT LIKE ?`, shareHashPrefix+"%")
	if err != nil {
		return err
	}
	defer rows.Close()
	old := map[int64]string{}
	for rows.Next() {
		var id int64
		var digest string
		if err := rows.Scan(&id, &digest); err != nil {
			return err
		}
		old[id] = digest
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	for id, digest := range old {
		if _, err := tx.Exec(`UPDATE shares SET token_hash=? WHERE id=?`, s.keyShareDigest(digest), id); err != nil {
			return err
		}
	}
	return nil
}

// CreateShare mints a scoped capability share link for itemID with TTL and max view limit.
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

	tok := generateShareToken()
	res, err := s.db.Exec(`INSERT INTO shares(token_hash, item_id, expires_at, max_views, views, created_at) VALUES(?,?,?,?,0,?)`,
		s.hashShareToken(tok), it.ID, exp.Unix(), maxViews, now.Unix())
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
	th := s.hashShareToken(rawToken)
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

// ListShares returns all active share links ordered newest-first.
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
		title = s.openField(itemField(sh.ItemID, "title"), title)
		fname = s.openField(itemField(sh.ItemID, "filename"), fname)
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

// RevokeShare deletes an active share link by ID.
func (s *Store) RevokeShare(id int64) error {
	_, err := s.db.Exec(`DELETE FROM shares WHERE id=?`, id)
	return err
}
