package imageio

import (
	"bytes"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	maxDecodeSide   = 12000
	maxDecodePixels = 48_000_000
)

// Thumbnail decodes any image the browsers or CDNs hand us and returns WebP
// bytes whose long edge is capped at maxSide. Images below the cap are not
// upscaled, only re-encoded.
func Thumbnail(raw []byte, maxSide int, quality float32) ([]byte, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("imageio: unsupported image")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxDecodeSide || cfg.Height > maxDecodeSide || int64(cfg.Width)*int64(cfg.Height) > maxDecodePixels {
		return nil, errors.New("imageio: image dimensions out of bounds")
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errors.New("imageio: unsupported image")
	}
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return nil, errors.New("imageio: empty image")
	}

	dst := src
	if maxSide > 0 && (w > maxSide || h > maxSide) {
		scale := float64(maxSide) / float64(max(w, h))
		scaled := image.NewRGBA(image.Rect(0, 0,
			max(1, int(math.Round(float64(w)*scale))),
			max(1, int(math.Round(float64(h)*scale)))))
		draw.CatmullRom.Scale(scaled, scaled.Bounds(), src, bounds, draw.Src, nil)
		dst = scaled
	}

	if rgba, ok := dst.(*image.RGBA); ok && rgba.Bounds().Min == image.Pt(0, 0) {
		return EncodeWebP(rgba.Pix, rgba.Rect.Dx(), rgba.Rect.Dy(), rgba.Stride, quality)
	}
	rgba := image.NewRGBA(image.Rect(0, 0, dst.Bounds().Dx(), dst.Bounds().Dy()))
	draw.Draw(rgba, rgba.Bounds(), dst, dst.Bounds().Min, draw.Src)
	return EncodeWebP(rgba.Pix, rgba.Rect.Dx(), rgba.Rect.Dy(), rgba.Stride, quality)
}
