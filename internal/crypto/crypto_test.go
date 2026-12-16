package crypto

import (
	"bytes"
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

		// Wrong AAD must fail authentication on read
		if sz > 0 {
			rf2, _ := os.Open(p)
			sr2, _ := OpenStreamFile(k, []byte("blob:other.bin"), rf2)
			if _, err := io.ReadAll(sr2); err == nil {
				t.Fatalf("expected AAD failure for size %d", sz)
			}
			sr2.Close()
		}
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
