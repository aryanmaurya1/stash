package server

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func TestPhonePhotoThumbnailIsUpright(t *testing.T) {
	a, _ := testApp(t)
	srv := a.Routes()
	c := login(t, srv)
	// Stored 80x40 with a red left edge; orientation 6 means "turn clockwise", so red ends up on top.
	m := image.NewRGBA(image.Rect(0, 0, 80, 40))
	for y := range 40 {
		for x := range 80 {
			m.Set(x, y, color.RGBA{0, 0, 255, 255})
			if x < 20 {
				m.Set(x, y, color.RGBA{255, 0, 0, 255})
			}
		}
	}
	var j bytes.Buffer
	_ = jpeg.Encode(&j, m, nil)
	exif := []byte("Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00")
	seg := binary.BigEndian.AppendUint16([]byte{0xff, 0xe1}, uint16(len(exif)+2))
	photo := append(append(append([]byte{0xff, 0xd8}, seg...), exif...), j.Bytes()[2:]...)
	id, err := a.store.AddFile("", "phone.jpg", bytes.NewReader(photo))
	if err != nil {
		t.Fatal(err)
	}
	th, _, err := image.Decode(do(srv, c, "GET", fmt.Sprintf("/api/items/%d/thumb", id), nil, "").Body)
	if err != nil {
		t.Fatal(err)
	}
	r, _, b, _ := th.At(20, 5).RGBA()
	r2, _, b2, _ := th.At(20, 75).RGBA()
	if s := th.Bounds().Size(); s != image.Pt(40, 80) || r < b || r2 > b2 {
		t.Errorf("thumbnail is %v, top red=%v, bottom red=%v; want upright 40x80 with red on top", s, r > b, r2 > b2)
	}
}
