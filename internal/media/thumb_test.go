package media

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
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

func TestOrientMatchesExif(t *testing.T) {
	// A 3x2 image whose pixels are numbered row by row, and what each orientation should show.
	src := image.NewRGBA(image.Rect(0, 0, 3, 2))
	for i := range 6 {
		src.Set(i%3, i/3, color.RGBA{uint8(i + 1), 0, 0, 255})
	}
	for o, want := range map[int][][]uint8{
		0: {{1, 2, 3}, {4, 5, 6}},
		1: {{1, 2, 3}, {4, 5, 6}},
		2: {{3, 2, 1}, {6, 5, 4}},
		3: {{6, 5, 4}, {3, 2, 1}},
		4: {{4, 5, 6}, {1, 2, 3}},
		5: {{1, 4}, {2, 5}, {3, 6}},
		6: {{4, 1}, {5, 2}, {6, 3}},
		7: {{6, 3}, {5, 2}, {4, 1}},
		8: {{3, 6}, {2, 5}, {1, 4}},
		9: {{1, 2, 3}, {4, 5, 6}},
	} {
		got := orient(src, o)
		if got.Bounds().Size() != image.Pt(len(want[0]), len(want)) {
			t.Errorf("orientation %d: size %v", o, got.Bounds().Size())
			continue
		}
		for y, row := range want {
			for x, v := range row {
				if got.RGBAAt(x, y).R != v {
					t.Errorf("orientation %d: pixel %d,%d is %d, want %d", o, x, y, got.RGBAAt(x, y).R, v)
				}
			}
		}
	}
}

func TestJPEGOrientationParsing(t *testing.T) {
	tiffLE := "II\x2a\x00\x08\x00\x00\x00\x02\x00" + "\x0f\x01\x02\x00\x01\x00\x00\x00abcd" + "\x12\x01\x03\x00\x01\x00\x00\x00\x08\x00\x00\x00"
	seg := func(marker byte, body string) string {
		n := len(body) + 2
		return string([]byte{0xff, marker, byte(n >> 8), byte(n)}) + body
	}
	const soi = "\xff\xd8"
	for name, tc := range map[string]struct {
		in   string
		want int
	}{
		"little endian, second tag": {soi + seg(0xe0, "JFIF") + seg(0xe1, "http://ns.adobe.com/xap/1.0/") + seg(0xe1, "Exif\x00\x00"+tiffLE), 8},
		"no exif":                   {soi + seg(0xda, ""), 1},
		"exif after image data":     {soi + seg(0xda, "") + seg(0xe1, "Exif\x00\x00"+tiffLE), 1},
		"value out of range":        {soi + seg(0xe1, "Exif\x00\x00"+tiffLE[:len(tiffLE)-4]+"\x09\x00\x00\x00"), 1},
		"directory out of range":    {soi + seg(0xe1, "Exif\x00\x00II\x2a\x00\xff\xff\xff\xff"), 1},
		"directory cut off":         {soi + seg(0xe1, "Exif\x00\x00"+tiffLE[:14]), 1},
		"bad segment size":          {soi + "\xff\xe1\x00\x00", 1},
		"empty":                     {"", 1},
		"not a jpeg":                {"\x89PNG", 1},
	} {
		if got := jpegOrientation(strings.NewReader(tc.in)); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}
