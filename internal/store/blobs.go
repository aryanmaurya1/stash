package store

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"stash/internal/crypto"
	"stash/internal/media"
)

var unsafeChars = regexp.MustCompile(`[\x00-\x1f\x7f"\\/:*?<>|]`)

// TruncateRunes truncates s to at most maxRunes Unicode runes without splitting multi-byte UTF-8 sequences.
func TruncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	return string(r[:maxRunes])
}

// SanitizeFilename strips directory prefixes and unsafe characters from a client-supplied filename.
func SanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSpace(unsafeChars.ReplaceAllString(name, "_"))
	name = strings.TrimRight(name, ". ")
	if name == "" {
		name = "file"
	}
	return truncateFilename(name, 200)
}

// truncateFilename shortens a filename to maxRunes but keeps its extension.
func truncateFilename(name string, maxRunes int) string {
	ext := filepath.Ext(name)
	extLen := utf8.RuneCountInString(ext)
	if extLen > 20 || extLen >= maxRunes {
		return TruncateRunes(name, maxRunes)
	}
	if utf8.RuneCountInString(name) <= maxRunes {
		return name
	}
	return TruncateRunes(strings.TrimSuffix(name, ext), maxRunes-extLen) + ext
}

// SanitizeZipPath makes a client-supplied relative path safe for a zip entry
// (no absolute paths, no "..", forward slashes only). Returns "" if unusable.
func SanitizeZipPath(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	var parts []string
	for _, s := range strings.Split(p, "/") {
		s = strings.TrimSpace(unsafeChars.ReplaceAllString(s, "_"))
		if s == "" || s == "." || s == ".." {
			continue
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "/")
}

// ParseTags normalizes comma- or whitespace-separated tag tokens (stripping leading '#').
func ParseTags(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || unicode.IsSpace(r)
	})
	seen := map[string]bool{}
	var out []string
	for _, f := range fields {
		f = strings.TrimLeft(f, "#")
		var clean []rune
		for _, r := range strings.ToLower(f) {
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' {
				clean = append(clean, r)
			}
		}
		tag := strings.Trim(string(clean), "-_.")
		if tag == "" {
			continue
		}
		tag = TruncateRunes(tag, 32)
		if !seen[tag] {
			seen[tag] = true
			out = append(out, tag)
			if len(out) >= 12 {
				break
			}
		}
	}
	return out
}

func encodeTags(tags []string) string {
	if len(tags) == 0 {
		return ""
	}
	return strings.Join(tags, ",")
}

func decodeTags(s string) []string {
	if s == "" {
		return nil
	}
	return ParseTags(s)
}

func hasTag(tags []string, want string) bool {
	want = strings.ToLower(strings.TrimLeft(strings.TrimSpace(want), "#"))
	if want == "" {
		return true
	}
	for _, t := range tags {
		if t == want {
			return true
		}
	}
	return false
}

func randomName() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic("rand: " + err.Error())
	}
	return hex.EncodeToString(b) + ".bin"
}

func blobAAD(name string) []byte {
	return []byte("blob:" + name)
}

func thumbAAD(blobName string) []byte {
	return []byte("thumb:" + blobName)
}

func (s *Store) blobPath(name string) (string, error) {
	if name != filepath.Base(name) || strings.ContainsAny(name, `/\`) || name == "" || name == ".." {
		return "", errors.New("invalid blob name")
	}
	return filepath.Join(s.blobDir, name), nil
}

const (
	thumbPrefix    = "thumb2_"
	oldThumbPrefix = "thumb_"
)

func (s *Store) thumbPath(blobName string) (string, error) {
	if _, err := s.blobPath(blobName); err != nil {
		return "", err
	}
	return filepath.Join(s.blobDir, thumbPrefix+blobName), nil
}

// clearOldThumbs removes thumbnails cached by versions that ignored photo orientation. They are made
// again when next shown.
func (s *Store) clearOldThumbs() {
	entries, err := os.ReadDir(s.blobDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), oldThumbPrefix) {
			_ = os.Remove(filepath.Join(s.blobDir, e.Name()))
		}
	}
}

func (s *Store) sealNewBlob(r io.Reader) (blobName string, size int64, err error) {
	return s.sealBlobIn(s.blobDir, s.key, r)
}

func (s *Store) sealBlobIn(dir string, key []byte, r io.Reader) (blobName string, size int64, err error) {
	name := randomName()
	p := filepath.Join(dir, name)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", 0, err
	}
	size, err = crypto.SealStream(key, blobAAD(name), f, r)
	cerr := f.Close()
	if err != nil {
		os.Remove(p)
		return "", 0, err
	}
	if cerr != nil {
		os.Remove(p)
		return "", 0, cerr
	}
	return name, size, nil
}

type nopSeekCloser struct {
	*bytes.Reader
}

func (nopSeekCloser) Close() error { return nil }

// OpenBlob returns a streaming ReadAtSeekCloser over an encrypted blob by name and its plaintext size.
func (s *Store) OpenBlob(blobName string) (ReadAtSeekCloser, int64, error) {
	p, err := s.blobPath(blobName)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, 0, err
	}
	sr, err := crypto.OpenStreamFile(s.key, blobAAD(blobName), f)
	if err == nil {
		return sr, sr.PlainLen(), nil
	}
	if !errors.Is(err, crypto.ErrNotStream) {
		f.Close()
		return nil, 0, err
	}
	// Fallback for legacy single-GCM blobs
	if _, serr := f.Seek(0, io.SeekStart); serr != nil {
		f.Close()
		return nil, 0, serr
	}
	enc, rerr := io.ReadAll(f)
	f.Close()
	if rerr != nil {
		return nil, 0, rerr
	}
	pt, oerr := crypto.OpenWithAAD(s.key, enc, blobAAD(blobName))
	if oerr != nil {
		pt, oerr = crypto.Open(s.key, enc)
		if oerr != nil {
			return nil, 0, oerr
		}
	}
	return nopSeekCloser{bytes.NewReader(pt)}, int64(len(pt)), nil
}

// OpenFile returns a streaming ReadAtSeekCloser over a single file item's encrypted blob.
func (s *Store) OpenFile(it *Item) (ReadAtSeekCloser, int64, error) {
	return s.OpenBlob(it.BlobName)
}

// ReadFile reads the entire decrypted content of a single file item into memory.
func (s *Store) ReadFile(it *Item) ([]byte, error) {
	rc, _, err := s.OpenFile(it)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// uniqueZipEntryName returns clean, or clean with a number added if seen already has it.
func uniqueZipEntryName(seen map[string]int, clean string) string {
	n := seen[clean]
	seen[clean] = n + 1
	if n == 0 {
		return clean
	}
	ext := filepath.Ext(clean)
	base := strings.TrimSuffix(clean, ext)
	if base == "" || strings.HasSuffix(base, "/") {
		base, ext = clean, "" // a dotfile such as .env has no extension
	}
	candidate := fmt.Sprintf("%s (%d)%s", base, n+1, ext)
	for seen[candidate] > 0 {
		n++
		candidate = fmt.Sprintf("%s (%d)%s", base, n+1, ext)
	}
	seen[candidate] = 1
	return candidate
}

func zipMethodForFile(filename string) uint16 {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".zip", ".gz", ".tgz", ".bz2", ".xz", ".zst", ".7z", ".rar",
		".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif",
		".mp4", ".m4v", ".webm", ".mov", ".mp3", ".ogg", ".opus", ".m4a", ".flac", ".aac":
		return zip.Store
	default:
		return zip.Deflate
	}
}

// CheckBundle reports whether every file of a bundle can be opened, before anything is sent.
func (s *Store) CheckBundle(it *Item) error {
	for _, bf := range it.Files {
		rc, _, err := s.OpenBlob(bf.BlobName)
		if err != nil {
			return fmt.Errorf("bundle file %d: %w", bf.ID, err)
		}
		_ = rc.Close()
	}
	return nil
}

// WriteBundleZip decrypts all files in a bundle item and streams them as a .zip archive to w. On error
// the archive is left without its closing directory, so a partial one cannot pass for complete.
func (s *Store) WriteBundleZip(w io.Writer, it *Item) error {
	if it == nil || it.Type != TypeBundle {
		return errors.New("not a bundle")
	}
	zw := zip.NewWriter(w)
	mod := it.CreatedAt.UTC()
	if mod.IsZero() {
		mod = time.Now().UTC()
	}
	seen := map[string]int{}
	for _, bf := range it.Files {
		rc, _, err := s.OpenBlob(bf.BlobName)
		if err != nil {
			return err
		}
		entryName := uniqueZipEntryName(seen, SanitizeFilename(bf.Filename))
		dst, err := zw.CreateHeader(&zip.FileHeader{
			Name:     entryName,
			Method:   zipMethodForFile(entryName),
			Modified: mod,
		})
		if err == nil {
			_, err = io.Copy(dst, rc)
		}
		_ = rc.Close()
		if err != nil {
			return err
		}
	}
	return zw.Close()
}

// ListBlobZipEntries reads the central directory of an encrypted .zip blob in constant memory.
func (s *Store) ListBlobZipEntries(blobName string, maxEntries int) ([]ZipEntry, bool, error) {
	rc, size, err := s.OpenBlob(blobName)
	if err != nil {
		return nil, false, err
	}
	defer rc.Close()
	zr, err := zip.NewReader(rc, size)
	if err != nil {
		return nil, false, err
	}
	if maxEntries <= 0 {
		maxEntries = 500
	}
	truncated := len(zr.File) > maxEntries
	limit := min(len(zr.File), maxEntries)
	out := make([]ZipEntry, 0, limit)
	for i := 0; i < limit; i++ {
		zf := zr.File[i]
		info := zf.FileInfo()
		out = append(out, ZipEntry{
			Name:       zf.Name,
			Size:       int64(zf.UncompressedSize64),
			Compressed: int64(zf.CompressedSize64),
			IsDir:      info.IsDir(),
			ModTime:    zf.Modified.UTC().Format("2006-01-02 15:04"),
		})
	}
	return out, truncated, nil
}

// ListZipEntries reads the central directory of an encrypted .zip item in constant memory.
func (s *Store) ListZipEntries(it *Item, maxEntries int) ([]ZipEntry, bool, error) {
	return s.ListBlobZipEntries(it.BlobName, maxEntries)
}

type multiReadCloser struct {
	io.Reader
	c1, c2 io.Closer
}

func (m *multiReadCloser) Close() error {
	err1 := m.c1.Close()
	err2 := m.c2.Close()
	if err1 != nil {
		return err1
	}
	return err2
}

// OpenBlobZipEntry streams a single file from inside an encrypted .zip blob.
func (s *Store) OpenBlobZipEntry(blobName, entryName string) (io.ReadCloser, string, int64, error) {
	rc, size, err := s.OpenBlob(blobName)
	if err != nil {
		return nil, "", 0, err
	}
	zr, err := zip.NewReader(rc, size)
	if err != nil {
		rc.Close()
		return nil, "", 0, err
	}
	for _, zf := range zr.File {
		if zf.Name == entryName && !zf.FileInfo().IsDir() {
			er, err := zf.Open()
			if err != nil {
				rc.Close()
				return nil, "", 0, err
			}
			return &multiReadCloser{Reader: er, c1: er, c2: rc}, SanitizeFilename(zf.Name), int64(zf.UncompressedSize64), nil
		}
	}
	rc.Close()
	return nil, "", 0, os.ErrNotExist
}

// OpenZipEntry streams a single file from inside an encrypted .zip item.
func (s *Store) OpenZipEntry(it *Item, entryName string) (io.ReadCloser, string, int64, error) {
	return s.OpenBlobZipEntry(it.BlobName, entryName)
}

// GetOrCreateBlobThumb returns a cached, AES-GCM encrypted JPEG thumbnail for an image blob.
func (s *Store) GetOrCreateBlobThumb(blobName string) ([]byte, bool, error) {
	tp, err := s.thumbPath(blobName)
	if err != nil {
		return nil, false, err
	}
	if enc, err := os.ReadFile(tp); err == nil {
		if pt, oerr := crypto.OpenWithAAD(s.key, enc, thumbAAD(blobName)); oerr == nil {
			return pt, true, nil
		}
	}
	rc, _, err := s.OpenBlob(blobName)
	if err != nil {
		return nil, false, err
	}
	jpegBytes, ok, err := media.MakeThumbnail(rc)
	rc.Close()
	if err != nil || !ok {
		return nil, ok, err
	}
	if enc, err := crypto.SealWithAAD(s.key, jpegBytes, thumbAAD(blobName)); err == nil {
		_ = os.WriteFile(tp, enc, 0o600)
	}
	return jpegBytes, true, nil
}

// GetOrCreateThumb returns a cached, AES-GCM encrypted JPEG thumbnail for an image item.
func (s *Store) GetOrCreateThumb(it *Item) ([]byte, bool, error) {
	return s.GetOrCreateBlobThumb(it.BlobName)
}
