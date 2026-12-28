package store

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// WriteEncryptedBackup streams a .zip backup containing an atomic SQLite snapshot (VACUUM INTO)
// and all encrypted blob/thumbnail files. Everything the user typed or uploaded is encrypted; item types,
// sizes, timestamps, and counts are readable without STASH_SECRET.
//
// Items deleted while the backup is being written are still included in full. On error the archive is
// left without its closing directory, so what was already written cannot be mistaken for a full backup.
func (s *Store) WriteEncryptedBackup(w io.Writer) error {
	_, _ = s.PurgeExpired()
	// From here on deleted blobs are parked, so everything the snapshot refers to can still be read.
	firstRetired := s.beginBackup()
	defer s.endBackup()

	snapName := "backup-snap-" + strings.TrimSuffix(randomName(), ".bin") + ".db"
	snapPath := filepath.Join(s.dataDir, snapName)
	_ = os.Remove(snapPath)
	defer os.Remove(snapPath)

	escaped := strings.ReplaceAll(filepath.ToSlash(snapPath), "'", "''")
	if _, err := s.db.Exec(fmt.Sprintf("VACUUM INTO '%s'", escaped)); err != nil {
		return fmt.Errorf("sqlite snapshot: %w", err)
	}
	blobs, err := s.backupBlobs(firstRetired)
	if err != nil {
		return err
	}

	zw := zip.NewWriter(w)
	now := time.Now().UTC()
	add := func(f *os.File, name string, method uint16) error {
		defer f.Close()
		dst, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method, Modified: now})
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, f)
		return err
	}

	snap, err := os.Open(snapPath)
	if err != nil {
		return err
	}
	if err := add(snap, "stash.db", zip.Deflate); err != nil {
		return err
	}
	for _, name := range blobs {
		f, err := s.openRawBlob(name)
		if errors.Is(err, os.ErrNotExist) && strings.HasPrefix(name, thumbPrefix) {
			continue // a cached thumbnail of a deleted item; it can be made again
		}
		if err != nil {
			return err
		}
		if err := add(f, "blobs/"+name, zip.Store); err != nil {
			return fmt.Errorf("blob %s: %w", name, err)
		}
	}
	return zw.Close()
}

// beginBackup makes removeBlobFiles park blobs until the matching endBackup. It returns how many
// were already parked for other backups.
func (s *Store) beginBackup() int {
	s.backupMu.Lock()
	defer s.backupMu.Unlock()
	s.backups++
	return len(s.retired)
}

func (s *Store) endBackup() {
	s.backupMu.Lock()
	defer s.backupMu.Unlock()
	if s.backups--; s.backups > 0 {
		return
	}
	for _, name := range s.retired {
		_ = os.Remove(filepath.Join(s.incomingDir, name))
	}
	s.retired = nil
}

// backupBlobs names every stored file, including those parked since firstRetired.
func (s *Store) backupBlobs(firstRetired int) ([]string, error) {
	entries, err := os.ReadDir(s.blobDir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	s.backupMu.Lock()
	names = append(names, s.retired[firstRetired:]...)
	s.backupMu.Unlock()
	slices.Sort(names)
	return slices.Compact(names), nil
}

// openRawBlob opens the encrypted bytes of a blob, which may have been parked in the meantime.
func (s *Store) openRawBlob(name string) (*os.File, error) {
	f, err := os.Open(filepath.Join(s.blobDir, name))
	if errors.Is(err, os.ErrNotExist) {
		if parked, perr := os.Open(filepath.Join(s.incomingDir, name)); perr == nil {
			return parked, nil
		}
	}
	return f, err
}

// removeBlobFiles deletes a blob and its thumbnail. While a backup is running, the blob is moved to
// incomingDir instead and deleted when the backup ends, or on the next start after a crash.
func (s *Store) removeBlobFiles(blobName string) {
	if blobName == "" {
		return
	}
	if p, err := s.blobPath(blobName); err == nil {
		s.backupMu.Lock()
		if s.backups > 0 && os.Rename(p, filepath.Join(s.incomingDir, blobName)) == nil {
			s.retired = append(s.retired, blobName)
		} else {
			_ = os.Remove(p)
		}
		s.backupMu.Unlock()
	}
	if tp, err := s.thumbPath(blobName); err == nil {
		_ = os.Remove(tp)
	}
}
