package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	pbkdf2Iter = 600000

	streamMagic     = "STSH1\x00"
	streamPrefixLen = 8
	streamHeaderLen = len(streamMagic) + streamPrefixLen + 8 // magic(6) + noncePrefix(8) + plainLen(8)
	streamChunkSize = 64 * 1024
)

// deriveKeys derives independent AES and HMAC keys from the master secret using HKDF-SHA256.
func deriveKeys(secret string) (encKey, macKey []byte) {
	encKey, err := hkdf.Key(sha256.New, []byte(secret), nil, "stash-enc-v1", 32)
	if err != nil {
		panic("hkdf enc: " + err.Error())
	}
	macKey, err = hkdf.Key(sha256.New, []byte(secret), nil, "stash-mac-v1", 32)
	if err != nil {
		panic("hkdf mac: " + err.Error())
	}
	return encKey, macKey
}

// deriveLegacyEncKey derives the pre-HKDF AES key (HMAC-SHA256) used to migrate legacy items and blobs.
func deriveLegacyEncKey(secret string) []byte {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("stash-enc-v1"))
	return m.Sum(nil)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// seal encrypts plaintext with AES-256-GCM without AAD; output = nonce || ciphertext.
func seal(key, plaintext []byte) ([]byte, error) {
	return sealWithAAD(key, plaintext, nil)
}

// sealWithAAD encrypts plaintext with AES-256-GCM bound to aad; output = nonce || ciphertext.
func sealWithAAD(key, plaintext, aad []byte) ([]byte, error) {
	g, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return g.Seal(nonce, nonce, plaintext, aad), nil
}

func open(key, data []byte) ([]byte, error) {
	return openWithAAD(key, data, nil)
}

func openWithAAD(key, data, aad []byte) ([]byte, error) {
	g, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	if len(data) < g.NonceSize() {
		return nil, errors.New("ciphertext too short")
	}
	return g.Open(nil, data[:g.NonceSize()], data[g.NonceSize():], aad)
}

func chunkAAD(baseAAD []byte, idx uint32, final bool) []byte {
	out := make([]byte, len(baseAAD)+5)
	copy(out, baseAAD)
	binary.BigEndian.PutUint32(out[len(baseAAD):], idx)
	if final {
		out[len(baseAAD)+4] = 1
	}
	return out
}

func chunkNonce(prefix []byte, idx uint32) []byte {
	var n [12]byte
	copy(n[:8], prefix)
	binary.BigEndian.PutUint32(n[8:], idx)
	return n[:]
}

// sealStream encrypts r in 64 KiB AES-256-GCM chunks to f (an *os.File),
// binding every chunk to aad, its chunk index, and whether it is the final chunk.
// Returns the total plaintext bytes written.
func sealStream(key, aad []byte, f *os.File, r io.Reader) (int64, error) {
	g, err := newGCM(key)
	if err != nil {
		return 0, err
	}
	var hdr [streamHeaderLen]byte
	copy(hdr[:len(streamMagic)], streamMagic)
	prefix := hdr[len(streamMagic) : len(streamMagic)+streamPrefixLen]
	if _, err := rand.Read(prefix); err != nil {
		return 0, err
	}
	if _, err := f.Write(hdr[:]); err != nil {
		return 0, err
	}

	buf := make([]byte, streamChunkSize)
	var ct []byte
	var total int64
	var idx uint32
	for {
		n, rerr := io.ReadFull(r, buf)
		if rerr != nil && rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
			return 0, rerr
		}
		final := rerr == io.EOF || rerr == io.ErrUnexpectedEOF
		if n == 0 && idx > 0 {
			// Previous chunk wasn't marked final because the stream ended on a chunk boundary.
			// Write a zero-length authenticated final chunk to seal stream termination.
			ct = g.Seal(ct[:0], chunkNonce(prefix, idx), nil, chunkAAD(aad, idx, true))
			if _, err := f.Write(ct); err != nil {
				return 0, err
			}
			break
		}
		total += int64(n)
		ct = g.Seal(ct[:0], chunkNonce(prefix, idx), buf[:n], chunkAAD(aad, idx, final))
		if _, err := f.Write(ct); err != nil {
			return 0, err
		}
		idx++
		if final {
			break
		}
	}

	// Patch exact plaintext length into the header.
	binary.BigEndian.PutUint64(hdr[len(streamMagic)+streamPrefixLen:], uint64(total))
	if _, err := f.WriteAt(hdr[len(streamMagic)+streamPrefixLen:], int64(len(streamMagic)+streamPrefixLen)); err != nil {
		return 0, err
	}
	return total, nil
}

// streamReadSeeker implements io.ReadSeekCloser over a chunk-encrypted blob file
// with O(streamChunkSize) memory usage, supporting random access for HTTP Range requests.
type streamReadSeeker struct {
	f        *os.File
	gcm      cipher.AEAD
	aad      []byte
	prefix   [streamPrefixLen]byte
	plainLen int64
	pos      int64
	curIdx   int64
	curBuf   []byte
	encBuf   []byte
}

func openStreamFile(key, aad []byte, f *os.File) (*streamReadSeeker, error) {
	var hdr [streamHeaderLen]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return nil, err
	}
	if string(hdr[:len(streamMagic)]) != streamMagic {
		return nil, errors.New("not a stream blob")
	}
	g, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	sr := &streamReadSeeker{
		f:        f,
		gcm:      g,
		aad:      aad,
		plainLen: int64(binary.BigEndian.Uint64(hdr[len(streamMagic)+streamPrefixLen:])),
		curIdx:   -1,
	}
	copy(sr.prefix[:], hdr[len(streamMagic):len(streamMagic)+streamPrefixLen])
	return sr, nil
}

func (s *streamReadSeeker) loadChunk(idx int64) error {
	if idx == s.curIdx {
		return nil
	}
	encChunkStride := int64(streamChunkSize + s.gcm.Overhead())
	fileOff := int64(streamHeaderLen) + idx*encChunkStride

	var wantPlain int64
	var final bool
	if s.plainLen == 0 {
		wantPlain = 0
		final = true
	} else {
		rem := s.plainLen - idx*streamChunkSize
		if rem <= 0 {
			return io.EOF
		}
		if rem > streamChunkSize {
			wantPlain = streamChunkSize
			final = false
		} else {
			wantPlain = rem
			// If the plaintext ends on an exact chunk boundary, sealStream wrote a trailing 0-byte final chunk,
			// so this full chunk has final=false.
			final = rem < streamChunkSize
		}
	}

	needEnc := int(wantPlain) + s.gcm.Overhead()
	if cap(s.encBuf) < needEnc {
		s.encBuf = make([]byte, needEnc)
	}
	enc := s.encBuf[:needEnc]
	if _, err := s.f.ReadAt(enc, fileOff); err != nil {
		return err
	}
	pt, err := s.gcm.Open(s.curBuf[:0], chunkNonce(s.prefix[:], uint32(idx)), enc, chunkAAD(s.aad, uint32(idx), final))
	if err != nil {
		return err
	}
	s.curBuf = pt
	s.curIdx = idx
	return nil
}

func (s *streamReadSeeker) Read(p []byte) (int, error) {
	if s.pos >= s.plainLen {
		return 0, io.EOF
	}
	idx := s.pos / streamChunkSize
	off := int(s.pos % streamChunkSize)
	if err := s.loadChunk(idx); err != nil {
		return 0, err
	}
	n := copy(p, s.curBuf[off:])
	s.pos += int64(n)
	return n, nil
}

func (s *streamReadSeeker) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = s.pos + offset
	case io.SeekEnd:
		next = s.plainLen + offset
	default:
		return 0, errors.New("invalid whence")
	}
	if next < 0 {
		return 0, errors.New("negative seek position")
	}
	s.pos = next
	return s.pos, nil
}

// ReadAt decrypts only the 64 KiB chunk(s) overlapping [off, off+len(p)) without mutating Seek position,
// enabling archive/zip random access over encrypted blobs in constant memory.
func (s *streamReadSeeker) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative read offset")
	}
	if off >= s.plainLen {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	encStride := int64(streamChunkSize + s.gcm.Overhead())
	encBuf := make([]byte, streamChunkSize+s.gcm.Overhead())
	var ptBuf []byte
	var total int
	cur := off
	for total < len(p) && cur < s.plainLen {
		idx := cur / streamChunkSize
		inChunk := int(cur % streamChunkSize)
		rem := s.plainLen - idx*streamChunkSize
		wantPlain := int64(streamChunkSize)
		final := false
		if rem <= streamChunkSize {
			wantPlain = rem
			final = rem < streamChunkSize
		}
		needEnc := int(wantPlain) + s.gcm.Overhead()
		fileOff := int64(streamHeaderLen) + idx*encStride
		if _, err := s.f.ReadAt(encBuf[:needEnc], fileOff); err != nil {
			return total, err
		}
		pt, err := s.gcm.Open(ptBuf[:0], chunkNonce(s.prefix[:], uint32(idx)), encBuf[:needEnc], chunkAAD(s.aad, uint32(idx), final))
		if err != nil {
			return total, err
		}
		ptBuf = pt
		n := copy(p[total:], pt[inChunk:])
		total += n
		cur += int64(n)
	}
	if total < len(p) {
		return total, io.EOF
	}
	return total, nil
}

func (s *streamReadSeeker) Close() error {
	return s.f.Close()
}

// hashPassword returns "pbkdf2$iter$salt$hash" (base64).
func hashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := pbkdf2.Key(sha256.New, pw, salt, pbkdf2Iter, 32)
	if err != nil {
		return "", err
	}
	e := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2$%d$%s$%s", pbkdf2Iter, e.EncodeToString(salt), e.EncodeToString(dk)), nil
}

func verifyPassword(pw, encoded string) bool {
	p := strings.Split(encoded, "$")
	if len(p) != 4 || p[0] != "pbkdf2" {
		return false
	}
	var iter int
	if _, err := fmt.Sscanf(p[1], "%d", &iter); err != nil || iter < 1 {
		return false
	}
	e := base64.RawStdEncoding
	salt, err1 := e.DecodeString(p[2])
	want, err2 := e.DecodeString(p[3])
	if err1 != nil || err2 != nil {
		return false
	}
	dk, err := pbkdf2.Key(sha256.New, pw, salt, iter, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(dk, want) == 1
}
