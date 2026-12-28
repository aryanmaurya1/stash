package crypto

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestRoundTripAndAAD(t *testing.T) {
	k, _ := DeriveKeys("s")
	ct, _ := SealWithAAD(k, []byte("hello"), []byte("item:1:snippet"))
	if bytes.Contains(ct, []byte("hello")) {
		t.Fatal("plaintext leaked")
	}
	pt, err := OpenWithAAD(k, ct, []byte("item:1:snippet"))
	if err != nil || string(pt) != "hello" {
		t.Fatal("roundtrip", err)
	}
	if _, err := OpenWithAAD(k, ct, []byte("item:2:snippet")); err == nil {
		t.Fatal("AAD mismatch not detected")
	}
	ct[len(ct)-1] ^= 1
	if _, err := OpenWithAAD(k, ct, []byte("item:1:snippet")); err == nil {
		t.Fatal("tamper not detected")
	}
}

func TestStreamRoundTripAndSeek(t *testing.T) {
	k, _ := DeriveKeys("stream-secret-key")
	aad := []byte("blob:test.bin")
	for _, sz := range []int{0, 17, StreamChunkSize, StreamChunkSize*2 + 123} {
		payload := bytes.Repeat([]byte("A1B2C3D4"), sz/8+1)[:sz]
		p := filepath.Join(t.TempDir(), "blob.bin")
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		n, err := SealStream(k, aad, f, bytes.NewReader(payload))
		f.Close()
		if err != nil || n != int64(sz) {
			t.Fatalf("SealStream(%d): n=%d err=%v", sz, n, err)
		}

		rf, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		sr, err := OpenStreamFile(k, aad, rf)
		if err != nil {
			t.Fatalf("OpenStreamFile(%d): %v", sz, err)
		}
		got, err := io.ReadAll(sr)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("readAll(%d): err=%v match=%v", sz, err, bytes.Equal(got, payload))
		}
		if sz > 100 {
			if _, err := sr.Seek(int64(sz-50), io.SeekStart); err != nil {
				t.Fatal(err)
			}
			tail, err := io.ReadAll(sr)
			if err != nil || !bytes.Equal(tail, payload[sz-50:]) {
				t.Fatalf("seek(%d): err=%v", sz, err)
			}
		}
		sr.Close()

		// Wrong AAD must fail authentication as soon as the file is opened, even when it is empty.
		rf2, _ := os.Open(p)
		if _, err := OpenStreamFile(k, []byte("blob:other.bin"), rf2); err == nil {
			t.Fatalf("expected AAD failure for size %d", sz)
		}
		rf2.Close()
	}
}

func TestStreamReadAt(t *testing.T) {
	k, _ := DeriveKeys("readat-secret-key")
	aad := []byte("blob:readat.bin")
	for _, sz := range []int{StreamChunkSize, StreamChunkSize*2 + 517} {
		payload := make([]byte, sz)
		for i := range payload {
			payload[i] = byte((i*31 + 7) & 0xff)
		}
		p := filepath.Join(t.TempDir(), "blob.bin")
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := SealStream(k, aad, f, bytes.NewReader(payload)); err != nil {
			t.Fatal(err)
		}
		f.Close()

		rf, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		sr, err := OpenStreamFile(k, aad, rf)
		if err != nil {
			t.Fatal(err)
		}
		off := int64(StreamChunkSize - 37)
		buf := make([]byte, 128)
		n, err := sr.ReadAt(buf, off)
		if int64(n) != min(int64(128), int64(sz)-off) {
			t.Fatalf("ReadAt(%d): n=%d err=%v", sz, n, err)
		}
		if !bytes.Equal(buf[:n], payload[off:off+int64(n)]) {
			t.Fatalf("ReadAt(%d): content mismatch across chunk boundary", sz)
		}
		sr.Close()
	}
}

func TestStreamDetectsTruncationAndPadding(t *testing.T) {
	k, _ := DeriveKeys("truncate-secret-key")
	aad := []byte("blob:t.bin")
	const enc = int64(StreamChunkSize + 16) // size of one full encrypted chunk
	hdr := int64(streamHeaderLen)
	seal := func(size int) string {
		p := filepath.Join(t.TempDir(), "blob.bin")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := SealStream(k, aad, f, bytes.NewReader(make([]byte, size))); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, tc := range map[string]struct {
		size     int
		plainLen int64 // new header length, -1 to keep
		fileSize int64 // new file size, 0 to keep
	}{
		"cut at chunk boundary":          {3*StreamChunkSize + 100, StreamChunkSize, hdr + enc},
		"cut at boundary, tag-sized gap": {3*StreamChunkSize + 100, StreamChunkSize, hdr + enc + 16},
		"cut mid-chunk":                  {3*StreamChunkSize + 100, StreamChunkSize + 5, hdr + enc + 21},
		"cut to empty":                   {3*StreamChunkSize + 100, 0, hdr + 16},
		"file shorter than header says":  {StreamChunkSize * 2, -1, hdr + enc},
		"header shortened only":          {StreamChunkSize * 2, StreamChunkSize, 0},
		"trailing data":                  {100, -1, hdr + 100 + 16 + 40},
		"negative length":                {100, -5, 0},
	} {
		t.Run(name, func(t *testing.T) {
			p := seal(tc.size)
			f, err := os.OpenFile(p, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if tc.plainLen != -1 {
				var b [8]byte
				binary.BigEndian.PutUint64(b[:], uint64(tc.plainLen))
				if _, err := f.WriteAt(b[:], int64(len(StreamMagic)+streamPrefixLen)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.fileSize > 0 {
				if err := f.Truncate(tc.fileSize); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := f.Seek(0, io.SeekStart); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenStreamFile(k, aad, f); err == nil {
				t.Fatal("damaged file opened without an error")
			}
		})
	}
}
