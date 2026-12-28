package media

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/png"
	"strings"
	"testing"
)

func pngWithSize(t *testing.T, w, h uint32) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	// IHDR data starts after the 8-byte signature, 4-byte length, and 4-byte type.
	binary.BigEndian.PutUint32(b[16:], w)
	binary.BigEndian.PutUint32(b[20:], h)
	binary.BigEndian.PutUint32(b[29:], crc32.ChecksumIEEE(b[12:29]))
	return b
}

func TestMakeThumbnail(t *testing.T) {
	out, ok, err := MakeThumbnail(bytes.NewReader(pngWithSize(t, 8, 8)))
	if err != nil || !ok {
		t.Fatalf("small image rejected: ok=%v err=%v", ok, err)
	}
	if _, format, err := image.Decode(bytes.NewReader(out)); err != nil || format != "jpeg" {
		t.Fatalf("thumbnail is not a JPEG: %q %v", format, err)
	}
	if _, ok, err := MakeThumbnail(strings.NewReader("not an image")); ok || err != nil {
		t.Fatalf("unsupported input should fall back quietly: ok=%v err=%v", ok, err)
	}
}

func TestMakeThumbnailSkipsHugeImages(t *testing.T) {
	for _, dim := range [][2]uint32{{24000, 24000}, {1 << 30, 1}, {1<<31 - 1, 1<<31 - 1}} {
		data := pngWithSize(t, dim[0], dim[1])
		// Anything other than a quiet fallback means the pixels were decoded, or could be requested
		// again and again as an error.
		if _, ok, err := MakeThumbnail(bytes.NewReader(data)); ok {
			t.Fatalf("%dx%d image was decoded", dim[0], dim[1])
		} else if err != nil && dim[0] == 24000 {
			t.Fatalf("%dx%d: %v", dim[0], dim[1], err)
		}
	}
}

func TestDecodedSizeAllowsPhonePhotos(t *testing.T) {
	var cfg image.Config
	cfg.Width, cfg.Height = 8064, 6048 // 48 MP
	if got := decodedSize(cfg); got > maxDecodeBytes {
		t.Fatalf("48 MP photo needs %d bytes, over the %d cap", got, maxDecodeBytes)
	}
}
