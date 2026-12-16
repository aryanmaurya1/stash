package qr

import (
	"bytes"
	"testing"
)

func TestRenderSVG(t *testing.T) {
	for _, length := range []int{1, 17, 53, 134, 271, 520, MaxBytes} {
		msg := bytes.Repeat([]byte("Q"), length)
		svg, err := RenderSVG(msg)
		if err != nil {
			t.Fatalf("RenderSVG(%d): %v", length, err)
		}
		if !bytes.HasPrefix(svg, []byte("<svg")) || !bytes.Contains(svg, []byte("<path")) {
			t.Fatalf("invalid SVG output for len=%d", length)
		}
	}
	if _, err := RenderSVG(bytes.Repeat([]byte("X"), MaxBytes+1)); err != ErrTooLong {
		t.Fatalf("expected ErrTooLong, got %v", err)
	}
}
