package crypto

import (
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

const (
	// StreamMagic identifies chunk-encrypted blob files on disk.
	StreamMagic     = "STSH1\x00"
	streamPrefixLen = 8
	streamHeaderLen = len(StreamMagic) + streamPrefixLen + 8 // magic(6) + noncePrefix(8) + plainLen(8)
	// StreamChunkSize is the plaintext chunk size (64 KiB) used for streaming encryption.
	StreamChunkSize = 64 * 1024
)

var (
	// ErrNotStream reports that a file is not in the chunked STSH1 format.
	ErrNotStream = errors.New("not a stream blob")
	// ErrStreamDamaged reports that a chunked file is shorter or longer than its header says.
	ErrStreamDamaged = errors.New("encrypted file is truncated or damaged")
)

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

// SealStream encrypts r in 64 KiB AES-256-GCM chunks to f, binding every chunk to aad,
// its chunk index, and whether it is the final chunk. Returns total plaintext bytes written.
func SealStream(key, aad []byte, f *os.File, r io.Reader) (int64, error) {
	g, err := newGCM(key)
	if err != nil {
		return 0, err
	}
	var hdr [streamHeaderLen]byte
	copy(hdr[:len(StreamMagic)], StreamMagic)
	prefix := hdr[len(StreamMagic) : len(StreamMagic)+streamPrefixLen]
	if _, err := rand.Read(prefix); err != nil {
		return 0, err
	}
	if _, err := f.Write(hdr[:]); err != nil {
		return 0, err
	}

	buf := make([]byte, StreamChunkSize)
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
	binary.BigEndian.PutUint64(hdr[len(StreamMagic)+streamPrefixLen:], uint64(total))
	if _, err := f.WriteAt(hdr[len(StreamMagic)+streamPrefixLen:], int64(len(StreamMagic)+streamPrefixLen)); err != nil {
		return 0, err
	}
	return total, nil
}

// StreamReadSeeker implements io.ReadSeekCloser and io.ReaderAt over a chunk-encrypted
// blob file with O(StreamChunkSize) memory usage, supporting HTTP Range and zip random access.
type StreamReadSeeker struct {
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

// OpenStreamFile opens a chunk-encrypted STSH1 file for streaming and random-access decryption.
// The length in the header is not itself authenticated, so the file size must match it exactly and
// the chunk sealed as final must verify at that position; a shortened file fails to open.
func OpenStreamFile(key, aad []byte, f *os.File) (*StreamReadSeeker, error) {
	var hdr [streamHeaderLen]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return nil, err
	}
	if string(hdr[:len(StreamMagic)]) != StreamMagic {
		return nil, ErrNotStream
	}
	g, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	sr := &StreamReadSeeker{
		f:        f,
		gcm:      g,
		aad:      aad,
		plainLen: int64(binary.BigEndian.Uint64(hdr[len(StreamMagic)+streamPrefixLen:])),
		curIdx:   -1,
	}
	copy(sr.prefix[:], hdr[len(StreamMagic):len(StreamMagic)+streamPrefixLen])
	if err := sr.verifyEnd(); err != nil {
		return nil, err
	}
	return sr, nil
}

// verifyEnd authenticates the final chunk, which SealStream always writes with fewer than
// StreamChunkSize bytes (possibly zero).
func (s *StreamReadSeeker) verifyEnd() error {
	fi, err := s.f.Stat()
	if err != nil {
		return err
	}
	if s.plainLen < 0 || s.plainLen > fi.Size() {
		return ErrStreamDamaged
	}
	overhead := int64(s.gcm.Overhead())
	last := s.plainLen / StreamChunkSize
	if fi.Size() != int64(streamHeaderLen)+s.plainLen+(last+1)*overhead {
		return ErrStreamDamaged
	}
	enc := make([]byte, s.plainLen%StreamChunkSize+overhead)
	if _, err := s.f.ReadAt(enc, int64(streamHeaderLen)+last*(StreamChunkSize+overhead)); err != nil {
		return err
	}
	if _, err := s.gcm.Open(enc[:0], chunkNonce(s.prefix[:], uint32(last)), enc, chunkAAD(s.aad, uint32(last), true)); err != nil {
		return fmt.Errorf("verify end of encrypted file: %w", err)
	}
	return nil
}

// PlainLen returns the total decrypted byte length recorded in the stream header.
func (s *StreamReadSeeker) PlainLen() int64 {
	return s.plainLen
}

func (s *StreamReadSeeker) loadChunk(idx int64) error {
	if idx == s.curIdx {
		return nil
	}
	encChunkStride := int64(StreamChunkSize + s.gcm.Overhead())
	fileOff := int64(streamHeaderLen) + idx*encChunkStride

	var wantPlain int64
	var final bool
	if s.plainLen == 0 {
		wantPlain = 0
		final = true
	} else {
		rem := s.plainLen - idx*StreamChunkSize
		if rem <= 0 {
			return io.EOF
		}
		if rem > StreamChunkSize {
			wantPlain = StreamChunkSize
			final = false
		} else {
			wantPlain = rem
			// If plaintext ends on an exact chunk boundary, SealStream wrote a trailing 0-byte final chunk.
			final = rem < StreamChunkSize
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

func (s *StreamReadSeeker) Read(p []byte) (int, error) {
	if s.pos >= s.plainLen {
		return 0, io.EOF
	}
	idx := s.pos / StreamChunkSize
	off := int(s.pos % StreamChunkSize)
	if err := s.loadChunk(idx); err != nil {
		return 0, err
	}
	n := copy(p, s.curBuf[off:])
	s.pos += int64(n)
	return n, nil
}

func (s *StreamReadSeeker) Seek(offset int64, whence int) (int64, error) {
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

// ReadAt decrypts only the 64 KiB chunk(s) overlapping [off, off+len(p)) without mutating
// Seek position, enabling archive/zip random access over encrypted blobs in constant memory.
func (s *StreamReadSeeker) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative read offset")
	}
	if off >= s.plainLen {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	encStride := int64(StreamChunkSize + s.gcm.Overhead())
	encBuf := make([]byte, StreamChunkSize+s.gcm.Overhead())
	var ptBuf []byte
	var total int
	cur := off
	for total < len(p) && cur < s.plainLen {
		idx := cur / StreamChunkSize
		inChunk := int(cur % StreamChunkSize)
		rem := s.plainLen - idx*StreamChunkSize
		wantPlain := int64(StreamChunkSize)
		final := false
		if rem <= StreamChunkSize {
			wantPlain = rem
			final = rem < StreamChunkSize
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

func (s *StreamReadSeeker) Close() error {
	return s.f.Close()
}
