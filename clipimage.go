package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
)

// dibToPNG converts a Windows CF_DIB (BITMAPINFOHEADER or V4/V5 header plus
// pixels) with 24 or 32 bits per pixel into PNG.
func dibToPNG(d []byte) ([]byte, error) {
	if len(d) < 40 {
		return nil, errors.New("dib: too short")
	}
	le := binary.LittleEndian
	hs := int(le.Uint32(d[0:]))
	w := int(int32(le.Uint32(d[4:])))
	h := int(int32(le.Uint32(d[8:])))
	bpp := int(le.Uint16(d[14:]))
	comp := le.Uint32(d[16:])
	clrUsed := int(le.Uint32(d[32:]))
	if hs < 40 || hs > len(d) {
		return nil, errors.New("dib: bad header size")
	}
	if comp != 0 && comp != 3 { // BI_RGB, BI_BITFIELDS
		return nil, fmt.Errorf("dib: unsupported compression %d", comp)
	}
	if bpp != 24 && bpp != 32 {
		return nil, fmt.Errorf("dib: unsupported %d bpp", bpp)
	}
	off := hs
	if comp == 3 && hs == 40 {
		off += 12 // three DWORD colour masks follow a plain BITMAPINFOHEADER
	}
	off += clrUsed * 4
	topDown := h < 0
	if topDown {
		h = -h
	}
	if w <= 0 || h <= 0 || w > 32768 || h > 32768 {
		return nil, errors.New("dib: bad dimensions")
	}
	stride := ((w*bpp + 31) / 32) * 4
	if off+stride*h > len(d) {
		return nil, errors.New("dib: truncated pixels")
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	step := bpp / 8
	anyAlpha := false
	for y := 0; y < h; y++ {
		row := h - 1 - y
		if topDown {
			row = y
		}
		src := d[off+row*stride:]
		dst := img.Pix[y*img.Stride:]
		for x := 0; x < w; x++ {
			s := src[x*step:]
			dst[x*4+0] = s[2]
			dst[x*4+1] = s[1]
			dst[x*4+2] = s[0]
			if step == 4 {
				dst[x*4+3] = s[3]
				if s[3] != 0 {
					anyAlpha = true
				}
			} else {
				dst[x*4+3] = 255
			}
		}
	}
	if step == 4 && !anyAlpha { // most apps leave the alpha byte at 0: treat as opaque
		for i := 3; i < len(img.Pix); i += 4 {
			img.Pix[i] = 255
		}
	}
	return encodePNG(img)
}

// pngToDIB decodes an image and returns a bottom-up 32 bpp CF_DIB.
func pngToDIB(data []byte) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	out := make([]byte, 40+w*h*4)
	le := binary.LittleEndian
	le.PutUint32(out[0:], 40)
	le.PutUint32(out[4:], uint32(int32(w)))
	le.PutUint32(out[8:], uint32(int32(h)))
	le.PutUint16(out[12:], 1)
	le.PutUint16(out[14:], 32)
	le.PutUint32(out[20:], uint32(w*h*4))
	nrgba, fast := img.(*image.NRGBA)
	for y := 0; y < h; y++ {
		dst := out[40+(h-1-y)*w*4:]
		for x := 0; x < w; x++ {
			var c color.NRGBA
			if fast {
				i := nrgba.PixOffset(b.Min.X+x, b.Min.Y+y)
				c = color.NRGBA{nrgba.Pix[i], nrgba.Pix[i+1], nrgba.Pix[i+2], nrgba.Pix[i+3]}
			} else {
				c = color.NRGBAModel.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA)
			}
			dst[x*4+0], dst[x*4+1], dst[x*4+2], dst[x*4+3] = c.B, c.G, c.R, c.A
		}
	}
	return out, nil
}

// toPNG re-encodes any decodable image (PNG, JPEG, GIF) as PNG.
func toPNG(data []byte) ([]byte, error) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return encodePNG(img)
}

func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
