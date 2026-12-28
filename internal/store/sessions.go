package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"
)

// CreateSession persists a hashed session token without a device label.
func (s *Store) CreateSession(idHash, user string, exp time.Time) error {
	return s.CreateSessionWithMeta(idHash, user, "", exp)
}

// CreateSessionWithMeta persists a hashed session token with an optional browser/OS/IP label.
func (s *Store) CreateSessionWithMeta(idHash, user, label string, exp time.Time) error {
	now := time.Now().Unix()
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now)
	label = TruncateRunes(strings.TrimSpace(label), 120)
	_, err := s.db.Exec(`INSERT INTO sessions(id_hash, user, expires_at, created_at, label) VALUES(?,?,?,?,?)`,
		idHash, user, exp.Unix(), now, label)
	return err
}

// UpdateSessionLabel refreshes the stored browser/OS/IP label for an active session.
func (s *Store) UpdateSessionLabel(idHash, label string) {
	if idHash == "" || label == "" {
		return
	}
	label = TruncateRunes(strings.TrimSpace(label), 120)
	_, _ = s.db.Exec(`UPDATE sessions SET label=? WHERE id_hash=?`, label, idHash)
}

// ValidSession reports whether idHash is an active, non-expired session for user.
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

// SyncCredentialTag revokes every session if tag differs from the one recorded on the previous start,
// so changing the login password signs out all devices. It returns how many sessions were revoked.
func (s *Store) SyncCredentialTag(tag string) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var prev string
	err = tx.QueryRow(`SELECT value FROM meta WHERE key='credential_tag'`).Scan(&prev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if err == nil && prev == tag {
		return 0, nil
	}
	res, err := tx.Exec(`DELETE FROM sessions`)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`INSERT INTO meta(key, value) VALUES('credential_tag', ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, tag); err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, tx.Commit()
}

// DeleteSession revokes a single session by its full HMAC hash.
func (s *Store) DeleteSession(idHash string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE id_hash=?`, idHash)
	return err
}

// ListSessions returns all active sessions ordered newest-first, marking currentIDHash.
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

// RevokeOtherSessions deletes all active sessions other than currentIDHash.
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

// RevokeSessionPrefix deletes a session matching its 12-character UI prefix, refusing to delete currentIDHash.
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
