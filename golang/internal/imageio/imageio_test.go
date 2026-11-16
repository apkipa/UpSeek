package imageio

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func gradient(w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 90, A: 255})
		}
	}
	return img
}

func TestEncodeWebPProducesWebPContainer(t *testing.T) {
	img := gradient(320, 180)
	raw, err := EncodeWebP(img.Pix, 320, 180, img.Stride, 80)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	if len(raw) < 16 || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WEBP" {
		t.Fatalf("not a webp container: % x", raw[:min(len(raw), 16)])
	}

	rgb := make([]byte, 320*180*3)
	for i := range 320 * 180 {
		rgb[i*3] = img.Pix[i*4]
		rgb[i*3+1] = img.Pix[i*4+1]
		rgb[i*3+2] = img.Pix[i*4+2]
	}
	rawRGB, err := EncodeWebPRGB(rgb, 320, 180, 320*3, 80)
	if err != nil {
		t.Fatalf("encode rgb: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(rawRGB))
	if err != nil || format != "webp" || cfg.Width != 320 || cfg.Height != 180 {
		t.Fatalf("decode rgb webp: err=%v format=%s %dx%d", err, format, cfg.Width, cfg.Height)
	}

	decRGB, dw, dh, err := DecodeWebPRGB(rawRGB)
	if err != nil || dw != 320 || dh != 180 || len(decRGB) != 320*180*3 {
		t.Fatalf("DecodeWebPRGB: err=%v %dx%d len=%d", err, dw, dh, len(decRGB))
	}
}

func TestThumbnailCapsLongSideWithoutUpscaling(t *testing.T) {
	var src bytes.Buffer
	if err := png.Encode(&src, gradient(1280, 720)); err != nil {
		t.Fatalf("png: %v", err)
	}
	out, err := Thumbnail(src.Bytes(), 640, 80)
	if err != nil {
		t.Fatalf("thumbnail: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if format != "webp" || cfg.Width != 640 || cfg.Height != 360 {
		t.Fatalf("got %s %dx%d", format, cfg.Width, cfg.Height)
	}

	small, err := Thumbnail(src.Bytes(), 4096, 80)
	if err != nil {
		t.Fatalf("thumbnail small: %v", err)
	}
	cfg, _, err = image.DecodeConfig(bytes.NewReader(small))
	if err != nil {
		t.Fatalf("decode config: %v", err)
	}
	if cfg.Width != 1280 || cfg.Height != 720 {
		t.Fatalf("upscaled to %dx%d", cfg.Width, cfg.Height)
	}
}
