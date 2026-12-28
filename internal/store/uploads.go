package store

import (
	"archive/zip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"stash/internal/crypto"
)

// Upload is a received file that is already encrypted on disk but not yet part of an item. It lives
// in the incoming directory, which is emptied on startup, until it is attached.
type Upload struct {
	Filename string
	Size     int64

	name  string
	store *Store
}

// ReceiveUpload encrypts r to disk as it is read, so the plaintext is never written to a temporary
// file. The caller must Discard the upload unless it is added to an item.
func (s *Store) ReceiveUpload(filename string, r io.Reader) (*Upload, error) {
	name, size, err := s.sealBlobIn(s.incomingDir, s.key, r)
	if err != nil {
		return nil, err
	}
	return &Upload{Filename: SanitizeFilename(filename), Size: size, name: name, store: s}, nil
}

// Discard deletes the upload. It does nothing once the upload belongs to an item.
func (u *Upload) Discard() {
	_ = os.Remove(filepath.Join(u.store.incomingDir, u.name))
}

func (u *Upload) attach() error {
	p, err := u.store.blobPath(u.name)
	if err != nil {
		return err
	}
	return os.Rename(filepath.Join(u.store.incomingDir, u.name), p)
}

func (u *Upload) open() (io.ReadCloser, error) {
	f, err := os.Open(filepath.Join(u.store.incomingDir, u.name))
	if err != nil {
		return nil, err
	}
	sr, err := crypto.OpenStreamFile(u.store.key, blobAAD(u.name), f)
	if err != nil {
		f.Close()
		return nil, err
	}
	return sr, nil
}

// ZipUploads packs uploads into one encrypted .zip upload under the given entry names. Unusable names
// become "file", and names that end up the same get a number. The archive is encrypted as it is produced.
func (s *Store) ZipUploads(filename string, names []string, uploads []*Upload) (*Upload, error) {
	if len(names) != len(uploads) {
		return nil, errors.New("each upload needs a name")
	}
	pr, pw := io.Pipe()
	go func() {
		zw := zip.NewWriter(pw)
		seen := map[string]int{}
		for i, u := range uploads {
			name := SanitizeZipPath(names[i])
			if name == "" {
				name = "file"
			}
			if err := addToZip(zw, uniqueZipEntryName(seen, name), u); err != nil {
				pw.CloseWithError(err)
				return
			}
		}
		pw.CloseWithError(zw.Close())
	}()
	out, err := s.ReceiveUpload(filename, pr)
	pr.CloseWithError(errors.New("zip reader closed")) // unblock the writer if sealing failed
	return out, err
}

func addToZip(zw *zip.Writer, name string, u *Upload) error {
	src, err := u.open()
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: time.Now()})
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return err
}

// clearIncoming removes uploads that were interrupted by a crash or restart.
func (s *Store) clearIncoming() {
	entries, err := os.ReadDir(s.incomingDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".bin") {
			_ = os.Remove(filepath.Join(s.incomingDir, e.Name()))
		}
	}
}
