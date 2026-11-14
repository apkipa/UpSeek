package cas

import (
	"bytes"
	"strings"
	"testing"

	"upseek/internal/blob"
)

func TestDecodeEncodeHexRoundTrip(t *testing.T) {
	hexStr := blob.SHA256Bytes([]byte("upseek-cas-blob"))
	raw, err := DecodeHex("  " + strings.ToUpper(hexStr) + " ")
	if err != nil {
		t.Fatalf("DecodeHex: %v", err)
	}
	if len(raw) != 32 {
		t.Fatalf("len(raw) = %d, want 32", len(raw))
	}
	if got := EncodeHex(raw); got != hexStr {
		t.Fatalf("EncodeHex = %q, want %q", got, hexStr)
	}
	if !EqualHash(raw, append([]byte(nil), raw...)) {
		t.Fatal("EqualHash false for identical bytes")
	}
	other, _ := DecodeHex(blob.SHA256Bytes([]byte("other")))
	if EqualHash(raw, other) {
		t.Fatal("EqualHash true for different digests")
	}
}

func TestDecodeHexEmptyAndInvalid(t *testing.T) {
	raw, err := DecodeHex("")
	if err != nil || raw != nil {
		t.Fatalf("DecodeHex empty = (%v, %v), want (nil, nil)", raw, err)
	}
	if got := EncodeHex(nil); got != "" {
		t.Fatalf("EncodeHex(nil) = %q, want empty", got)
	}
	if got := EncodeHex(bytes.Repeat([]byte{1}, 16)); got != "" {
		t.Fatalf("EncodeHex(16B) = %q, want empty", got)
	}
	if _, err := DecodeHex("deadbeef"); err == nil {
		t.Fatal("expected error for short hex")
	}
}

func TestBlobKeyLayoutsAndBounds(t *testing.T) {
	if got := blob.CASKey(""); got != "blobs/__/invalid" {
		t.Fatalf("CASKey empty = %q", got)
	}
	if got := blob.CASKey("a"); got != "blobs/__/invalid" {
		t.Fatalf("CASKey 1-char = %q", got)
	}
	valid := strings.Repeat("ab", 32)
	if got := blob.CASKey(valid); got != "blobs/ab/"+valid {
		t.Fatalf("CASKey valid = %q", got)
	}
	if got := blob.TmpCancelKey(42); got != "tmp/cancel/42" {
		t.Fatalf("TmpCancelKey = %q, want tmp/cancel/42", got)
	}
	if got := blob.TmpAttemptPrefix(42, 2); got != "tmp/42/2/" {
		t.Fatalf("TmpAttemptPrefix = %q, want tmp/42/2/", got)
	}
}
