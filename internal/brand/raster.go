package brand

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
)

// Raster draws a scene into a w×h image using the largest whole-number scale
// that fits, centered. Whole-number scaling keeps every block edge sharp.
func Raster(s Scene, theme Theme, w, h int, opaque bool) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	if opaque {
		draw.Draw(img, img.Bounds(), image.NewUniform(rgba(theme.Background)), image.Point{}, draw.Src)
	}
	scale := min(w/s.W, h/s.H)
	if scale < 1 {
		scale = 1
	}
	offX, offY := (w-s.W*scale)/2, (h-s.H*scale)/2

	for _, r := range s.Rects {
		var c Color
		switch r.Role {
		case RoleBlock:
			c = theme.Rows[r.Row]
		case RoleShadow:
			c = theme.Shadow
		case RoleText:
			c = theme.Text
		case RoleMuted:
			c = theme.Muted
		}
		rect := image.Rect(offX+r.X*scale, offY+r.Y*scale, offX+(r.X+r.W)*scale, offY+(r.Y+r.H)*scale)
		draw.Draw(img, rect, image.NewUniform(rgba(c)), image.Point{}, draw.Src)
	}
	return img
}

func rgba(c Color) color.NRGBA {
	r, g, b := c.RGB()
	return color.NRGBA{R: r, G: g, B: b, A: 255}
}

// PNG encodes img.
func PNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ICO packs PNG images into a .ico file. Modern browsers and Windows accept
// PNG-compressed icon entries, so no BMP conversion is needed.
//
// Layout: ICONDIR (6 bytes) + one ICONDIRENTRY (16 bytes) per image + data.
func ICO(images []*image.NRGBA) ([]byte, error) {
	var head, data bytes.Buffer
	// binary.Write encodes fixed-size values in a chosen byte order;
	// the ICO format is little-endian.
	le := binary.LittleEndian
	_ = binary.Write(&head, le, [3]uint16{0, 1, uint16(len(images))}) //nolint:gosec // a handful of images
	offset := 6 + 16*len(images)

	for _, img := range images {
		w, h := img.Bounds().Dx(), img.Bounds().Dy()
		if w > 256 || h > 256 {
			return nil, fmt.Errorf("ico: %dx%d is larger than 256px", w, h)
		}
		p, err := PNG(img)
		if err != nil {
			return nil, err
		}
		entry := struct {
			W, H, Colors, Reserved uint8
			Planes, BPP            uint16
			Size, Offset           uint32
		}{
			W: icoDim(w), H: icoDim(h),
			Planes: 1, BPP: 32,
			Size: uint32(len(p)), Offset: uint32(offset), //nolint:gosec // small files
		}
		_ = binary.Write(&head, le, entry)
		data.Write(p)
		offset += len(p)
	}
	return append(head.Bytes(), data.Bytes()...), nil
}

// icoDim encodes an icon dimension; the format stores 256 as 0.
func icoDim(n int) uint8 {
	if n >= 256 {
		return 0
	}
	return uint8(n) //nolint:gosec // n < 256 checked above
}
