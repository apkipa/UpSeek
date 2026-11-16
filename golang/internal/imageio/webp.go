// Package imageio encodes the WebP artefacts §6.3 pins: covers, creator
// avatars and candidate frames. Go has no WebP encoder in its standard library,
// so the lossy path goes straight through libwebp.
package imageio

/*
#cgo pkg-config: libwebp
#include <stdlib.h>
#include <webp/encode.h>
#include <webp/decode.h>
*/
import "C"

import (
	"errors"
	"unsafe"
)

// EncodeWebP encodes tightly packed RGBA pixels as lossy WebP. quality is on the
// usual 0-100 scale; values outside it fall back to 80.
func EncodeWebP(rgba []byte, width, height, stride int, quality float32) ([]byte, error) {
	if width <= 0 || height <= 0 || stride < width*4 || len(rgba) < stride*height {
		return nil, errors.New("imageio: invalid rgba buffer")
	}
	if quality <= 0 || quality > 100 {
		quality = 80
	}

	var out *C.uint8_t
	// SAFETY: rgba is non-empty (checked above), stays reachable across the cgo call, and WebPEncodeRGBA only reads it.
	n := C.WebPEncodeRGBA(
		(*C.uint8_t)(unsafe.Pointer(&rgba[0])),
		C.int(width), C.int(height), C.int(stride),
		C.float(quality), &out,
	)
	if n == 0 {
		return nil, errors.New("imageio: webp encode failed")
	}
	defer C.WebPFree(unsafe.Pointer(out))
	return C.GoBytes(unsafe.Pointer(out), C.int(n)), nil
}

// EncodeWebPRGB encodes packed RGB24 pixels as lossy WebP without an RGBA copy.
func EncodeWebPRGB(rgb []byte, width, height, stride int, quality float32) ([]byte, error) {
	if width <= 0 || height <= 0 || stride < width*3 || len(rgb) < stride*height {
		return nil, errors.New("imageio: invalid rgb buffer")
	}
	if quality <= 0 || quality > 100 {
		quality = 80
	}

	var out *C.uint8_t
	// SAFETY: rgb is non-empty (checked above), stays reachable across the cgo call, and WebPEncodeRGB only reads it.
	n := C.WebPEncodeRGB(
		(*C.uint8_t)(unsafe.Pointer(&rgb[0])),
		C.int(width), C.int(height), C.int(stride),
		C.float(quality), &out,
	)
	if n == 0 {
		return nil, errors.New("imageio: webp encode failed")
	}
	defer C.WebPFree(unsafe.Pointer(out))
	return C.GoBytes(unsafe.Pointer(out), C.int(n)), nil
}

// DecodeWebPRGB decodes a WebP image into tightly packed RGB24 pixels and its
// dimensions (width, height).
func DecodeWebPRGB(data []byte) ([]byte, int, int, error) {
	if len(data) == 0 {
		return nil, 0, 0, errors.New("imageio: empty webp data")
	}
	var w, h C.int
	// SAFETY: data is non-empty, stays reachable across the cgo call, and WebPDecodeRGB only reads it.
	out := C.WebPDecodeRGB((*C.uint8_t)(unsafe.Pointer(&data[0])), C.size_t(len(data)), &w, &h)
	if out == nil || w <= 0 || h <= 0 {
		return nil, 0, 0, errors.New("imageio: webp decode failed")
	}
	defer C.WebPFree(unsafe.Pointer(out))
	size := int(w) * int(h) * 3
	return C.GoBytes(unsafe.Pointer(out), C.int(size)), int(w), int(h), nil
}
