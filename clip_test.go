package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func TestPNGDIBRoundTrip(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	src.Set(0, 0, color.NRGBA{255, 0, 0, 255})
	src.Set(2, 1, color.NRGBA{0, 0, 255, 128})
	var buf bytes.Buffer
	png.Encode(&buf, src)

	dib, err := pngToDIB(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	back, err := dibToPNG(dib)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(back))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []image.Point{{0, 0}, {2, 1}, {1, 1}} {
		want := color.NRGBAModel.Convert(src.At(p.X, p.Y))
		got := color.NRGBAModel.Convert(img.At(p.X, p.Y))
		if want != got {
			t.Errorf("pixel %v: got %v want %v", p, got, want)
		}
	}
}

func TestDIB24TopDownAndZeroAlpha(t *testing.T) {
	// 24 bpp, top-down (negative height), 2x2: stride is padded to 8 bytes.
	d := make([]byte, 40+16)
	le := binary.LittleEndian
	le.PutUint32(d[0:], 40)
	le.PutUint32(d[4:], 2)
	le.PutUint32(d[8:], uint32(0xFFFFFFFF-1)) // -2
	le.PutUint16(d[14:], 24)
	copy(d[40:], []byte{255, 0, 0, 0, 255, 0, 0, 0}) // row 0: blue, green
	copy(d[48:], []byte{0, 0, 255, 255, 255, 255, 0, 0})
	p, err := dibToPNG(d)
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(p))
	if c := color.NRGBAModel.Convert(img.At(0, 0)); c != (color.NRGBA{0, 0, 255, 255}) {
		t.Errorf("top-left = %v, want blue", c)
	}
	if c := color.NRGBAModel.Convert(img.At(0, 1)); c != (color.NRGBA{255, 0, 0, 255}) {
		t.Errorf("bottom-left = %v, want red", c)
	}

	// 32 bpp with every alpha byte 0 must come out opaque.
	if c := color.NRGBAModel.Convert(mustDecode(t, tinyPNGFor(t)).At(0, 0)); c.(color.NRGBA).A != 255 {
		t.Errorf("zero-alpha DIB not made opaque: %v", c)
	}
}

func tinyPNGFor(t *testing.T) []byte {
	d := make([]byte, 40+4)
	binary.LittleEndian.PutUint32(d[0:], 40)
	binary.LittleEndian.PutUint32(d[4:], 1)
	binary.LittleEndian.PutUint32(d[8:], 1)
	binary.LittleEndian.PutUint16(d[14:], 32)
	copy(d[40:], []byte{10, 20, 30, 0})
	p, err := dibToPNG(d)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func mustDecode(t *testing.T, b []byte) image.Image {
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func TestKeymap(t *testing.T) {
	cases := []struct {
		vk, scan uint32
		ext      bool
		want     uint16
	}{
		{0x41, 0x1E, false, 30},  // A
		{0x0D, 0x1C, false, 28},  // Enter
		{0x0D, 0x1C, true, 96},   // keypad Enter
		{0xA3, 0x1D, true, 97},   // right Ctrl
		{0xA5, 0x38, true, 100},  // right Alt
		{0x5B, 0x5B, true, 125},  // left Win -> Super
		{0x25, 0x4B, true, 105},  // Left arrow
		{0x7B, 0x58, false, 88},  // F12
		{0x90, 0x45, true, 69},   // NumLock
		{0x13, 0x45, false, 119}, // Pause
		{0xA2, 0x21D, false, 0},  // AltGr's fake Ctrl
		{0xA0, 0x2A, true, 0},    // fake shift
		{0xAF, 0, false, 115},    // volume up with no scan code
	}
	for _, c := range cases {
		if got := evdevKey(c.vk, c.scan, c.ext); got != c.want {
			t.Errorf("vk %#x scan %#x ext %v: got %d want %d", c.vk, c.scan, c.ext, got, c.want)
		}
	}
}
