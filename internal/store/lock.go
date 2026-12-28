package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ErrInUse means another Stash process has the data directory open.
var ErrInUse = errors.New("data directory is in use by another Stash process")

// dirLock holds an exclusive lock on a data directory for as long as this process runs. It uses an
// empty SQLite file, so the lock works the same on every platform and a crash releases it.
//
// One process at a time is a requirement, not a nicety: burn-after-read claims live in memory, and
// changing the master secret must not race a server still writing with the old one.
type dirLock struct {
	db   *sql.DB
	conn *sql.Conn
}

func lockDataDir(dataDir string) (*dirLock, error) {
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "stash.lock"))
	if err != nil {
		return nil, err
	}
	conn, err := db.Conn(context.Background())
	if err != nil {
		db.Close()
		return nil, err
	}
	if _, err := conn.ExecContext(context.Background(), `BEGIN EXCLUSIVE`); err != nil {
		conn.Close()
		db.Close()
		if msg := err.Error(); strings.Contains(msg, "locked") || strings.Contains(msg, "SQLITE_BUSY") {
			return nil, fmt.Errorf("%w: %s", ErrInUse, dataDir)
		}
		return nil, fmt.Errorf("lock data directory: %w", err)
	}
	return &dirLock{db: db, conn: conn}, nil
}

func (l *dirLock) release() {
	_ = l.conn.Close()
	_ = l.db.Close()
}
