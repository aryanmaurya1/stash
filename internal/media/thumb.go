// Package media provides pure-Go image thumbnail generation and safe MIME/section
// classification for file previews and feed filtering.
package media

import (
	"bytes"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"math"
)

const (
	thumbMaxDim  = 480
	thumbQuality = 55
	// maxDecodeBytes caps the decoded size of one image (about 50 megapixels at 4 bytes per pixel).
	maxDecodeBytes = 200 << 20
)

// decodeSlots bounds how many full-size images are held in memory at once.
var decodeSlots = make(chan struct{}, 2)

// decodedSize estimates the bytes needed to hold the decoded pixels of an image.
func decodedSize(cfg image.Config) int64 {
	bytesPerPixel := int64(4)
	switch cfg.ColorModel {
	case color.RGBA64Model, color.NRGBA64Model:
		bytesPerPixel = 8
	}
	w, h := int64(cfg.Width), int64(cfg.Height)
	if w <= 0 || h <= 0 {
		return 0
	}
	if w > maxDecodeBytes || h > maxDecodeBytes {
		return math.MaxInt64
	}
	return w * h * bytesPerPixel
}

// MakeThumbnail decodes an image from r, downscales it to fit within 480px
// (preserving aspect ratio), turns it upright, and encodes a lightweight JPEG thumbnail.
// Returns (nil, false, nil) if the image format is unsupported, or if decoding it would need more
// than maxDecodeBytes, so callers can fall back to serving the original.
func MakeThumbnail(r io.ReadSeeker) ([]byte, bool, error) {
	// Check the declared size first: a tiny compressed file can expand to gigabytes of pixels.
	cfg, format, err := image.DecodeConfig(r)
	if err != nil {
		if err == image.ErrFormat {
			return nil, false, nil
		}
		return nil, false, err
	}
	if decodedSize(cfg) > maxDecodeBytes {
		return nil, false, nil
	}
	orientation := 1
	if format == "jpeg" {
		if _, err := r.Seek(0, io.SeekStart); err != nil {
			return nil, false, err
		}
		orientation = jpegOrientation(r)
	}
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, false, err
	}

	decodeSlots <- struct{}{}
	defer func() { <-decodeSlots }()
	src, _, err := image.Decode(r)
	if err != nil {
		if err == image.ErrFormat {
			return nil, false, nil
		}
		return nil, false, err
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return nil, false, nil
	}

	dw, dh := sw, sh
	if sw > thumbMaxDim || sh > thumbMaxDim {
		if sw >= sh {
			dw = thumbMaxDim
			dh = max(1, sh*thumbMaxDim/sw)
		} else {
			dh = thumbMaxDim
			dw = max(1, sw*thumbMaxDim/sh)
		}
	}

	// The thumbnail carries no EXIF data, so it has to be stored upright.
	dst := orient(resizeBilinear(src, dw, dh), orientation)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: thumbQuality}); err != nil {
		return nil, false, err
	}
	return out.Bytes(), true, nil
}

// resizeBilinear scales src to dw x dh onto an opaque dark-backed RGBA canvas
// (so transparent PNGs/GIFs composite cleanly into JPEG).
func resizeBilinear(src image.Image, dw, dh int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))

	// Dark background (#0c0e13) for alpha compositing
	const bgR, bgG, bgB = 12.0, 14.0, 19.0

	xRatio := float64(sw) / float64(dw)
	yRatio := float64(sh) / float64(dh)

	for y := 0; y < dh; y++ {
		sy := (float64(y)+0.5)*yRatio - 0.5
		if sy < 0 {
			sy = 0
		}
		y0 := int(sy)
		y1 := y0 + 1
		if y1 >= sh {
			y1 = sh - 1
		}
		wy := sy - float64(y0)
		wy0 := 1.0 - wy

		for x := 0; x < dw; x++ {
			sx := (float64(x)+0.5)*xRatio - 0.5
			if sx < 0 {
				sx = 0
			}
			x0 := int(sx)
			x1 := x0 + 1
			if x1 >= sw {
				x1 = sw - 1
			}
			wx := sx - float64(x0)
			wx0 := 1.0 - wx

			r00, g00, b00, a00 := src.At(sb.Min.X+x0, sb.Min.Y+y0).RGBA()
			r10, g10, b10, a10 := src.At(sb.Min.X+x1, sb.Min.Y+y0).RGBA()
			r01, g01, b01, a01 := src.At(sb.Min.X+x0, sb.Min.Y+y1).RGBA()
			r11, g11, b11, a11 := src.At(sb.Min.X+x1, sb.Min.Y+y1).RGBA()

			w00 := wx0 * wy0
			w10 := wx * wy0
			w01 := wx0 * wy
			w11 := wx * wy

			// RGBA() returns 16-bit alpha-premultiplied channels; convert to 8-bit over bg.
			r := (float64(r00)*w00 + float64(r10)*w10 + float64(r01)*w01 + float64(r11)*w11) / 257.0
			g := (float64(g00)*w00 + float64(g10)*w10 + float64(g01)*w01 + float64(g11)*w11) / 257.0
			bl := (float64(b00)*w00 + float64(b10)*w10 + float64(b01)*w01 + float64(b11)*w11) / 257.0
			a := (float64(a00)*w00 + float64(a10)*w10 + float64(a01)*w01 + float64(a11)*w11) / 65535.0

			invA := 1.0 - a
			dst.SetRGBA(x, y, color.RGBA{
				R: clampByte(r + bgR*invA),
				G: clampByte(g + bgG*invA),
				B: clampByte(bl + bgB*invA),
				A: 255,
			})
		}
	}
	return dst
}

func clampByte(v float64) uint8 {
	if v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return uint8(v + 0.5)
}
