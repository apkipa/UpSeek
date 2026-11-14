package search

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"
	"strings"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	// maxQueryImageSide caps the long edge of a query image before encoding; the
	// JS/graphics path already caps frames the same way.
	maxQueryImageSide   = 640
	maxQueryDecodeSide  = 12000
	maxQueryTotalPixels = 48_000_000
)

// ErrBadImage reports a query image the server could not decode.
var ErrBadImage = errors.New("invalid query image")

// decodeQueryImage accepts a data URI or bare base64 and returns the original
// bytes, which is what the §5.2 digest is defined over.
func decodeQueryImage(value string) ([]byte, error) {
	raw := strings.TrimSpace(value)
	if strings.HasPrefix(raw, "data:") {
		comma := strings.IndexByte(raw, ',')
		if comma < 0 || !strings.Contains(raw[:comma], "base64") {
			return nil, ErrBadImage
		}
		raw = strings.TrimSpace(raw[comma+1:])
	}
	if raw == "" {
		return nil, ErrBadImage
	}
	encodings := [...]*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	}
	for _, enc := range encodings {
		if b, err := enc.DecodeString(raw); err == nil && len(b) > 0 {
			return b, nil
		}
	}
	return nil, ErrBadImage
}

// prepareQueryImage decodes the image, scales the long edge down to 640 and
// re-encodes it as a JPEG data URI for the inference service.
func prepareQueryImage(raw []byte) (string, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return "", ErrBadImage
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxQueryDecodeSide || cfg.Height > maxQueryDecodeSide || int64(cfg.Width)*int64(cfg.Height) > maxQueryTotalPixels {
		return "", ErrBadImage
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return "", ErrBadImage
	}
	bounds := src.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return "", ErrBadImage
	}

	dst := src
	if w > maxQueryImageSide || h > maxQueryImageSide {
		scale := float64(maxQueryImageSide) / float64(max(w, h))
		scaled := image.NewRGBA(image.Rect(0, 0,
			max(1, int(math.Round(float64(w)*scale))),
			max(1, int(math.Round(float64(h)*scale)))))
		draw.CatmullRom.Scale(scaled, scaled.Bounds(), src, bounds, draw.Src, nil)
		dst = scaled
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: 90}); err != nil {
		return "", ErrBadImage
	}
	return "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// queryDigest is SHA-256(img_bytes ‖ trim(text)), which collapses to the pure
// image or pure text digests when one side is empty.
func queryDigest(image []byte, text string) string {
	h := sha256.New()
	h.Write(image)
	h.Write([]byte(text))
	return hex.EncodeToString(h.Sum(nil))
}
