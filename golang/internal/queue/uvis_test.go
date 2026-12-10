package queue

import (
	"bytes"
	"encoding/binary"
	"math"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
)

func TestUVISRoundTripAndGuards(t *testing.T) {
	want := []VisualClusterPoint{
		{
			Vector:     []float32{0.125, -0.5, 0.875},
			FrameCount: 4,
			RepSec:     12.5,
			Intervals:  []VisualInterval{{StartSec: 12.0, EndSec: 14.5}},
		},
		{
			Vector:     []float32{-0.25, 0.0, 1.0},
			FrameCount: 2,
			RepSec:     30.0,
			Intervals: []VisualInterval{
				{StartSec: 29.5, EndSec: 30.5},
				{StartSec: 35.0, EndSec: 36.0},
			},
		},
	}

	var buf bytes.Buffer
	if err := WriteVisualPoints(&buf, want, 3); err != nil {
		t.Fatalf("WriteVisualPoints: %v", err)
	}
	raw := buf.Bytes()

	// Exact limitBytes (including via OneByteReader that returns (n,nil) before (0,EOF)) must succeed!
	for _, tc := range []struct {
		name  string
		limit int64
	}{
		{"tight_plus_16", int64(len(raw) + 16)},
		{"exact_limit", int64(len(raw))},
		{"max_int64", math.MaxInt64},
	} {
		got, dim, err := ReadVisualPoints(iotest.OneByteReader(bytes.NewReader(raw)), tc.limit)
		if err != nil {
			t.Fatalf("ReadVisualPoints(%s, limit=%d): %v", tc.name, tc.limit, err)
		}
		if dim != 3 || !reflect.DeepEqual(got, want) {
			t.Fatalf("round-trip mismatch (%s): dim=%d got=%#v want=%#v", tc.name, dim, got, want)
		}
	}

	// 1 byte past exact limit must fail.
	withTrailing := append(append([]byte(nil), raw...), 0x00)
	if _, _, err := ReadVisualPoints(bytes.NewReader(withTrailing), int64(len(raw))); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected byte limit rejection on +1 trailing byte, got %v", err)
	}

	// Empty point list round-trips cleanly.
	var emptyBuf bytes.Buffer
	if err := WriteVisualPoints(&emptyBuf, nil, 2048); err != nil {
		t.Fatalf("WriteVisualPoints empty: %v", err)
	}
	emptyGot, emptyDim, err := ReadVisualPoints(bytes.NewReader(emptyBuf.Bytes()), int64(emptyBuf.Len()))
	if err != nil || len(emptyGot) != 0 || emptyDim != 2048 {
		t.Fatalf("empty round-trip = (%v, %d, %v)", emptyGot, emptyDim, err)
	}

	// Zero dimension with non-zero points rejected on write.
	var zeroDimBuf bytes.Buffer
	if err := WriteVisualPoints(&zeroDimBuf, []VisualClusterPoint{{FrameCount: 1}}, 0); err == nil {
		t.Fatal("WriteVisualPoints accepted non-zero points with dim=0")
	}

	// NaN / Inf rejected on both write and read.
	var nanBuf bytes.Buffer
	if err := WriteVisualPoints(&nanBuf, []VisualClusterPoint{{Vector: []float32{float32(math.NaN())}}}, 1); err == nil {
		t.Fatal("WriteVisualPoints accepted NaN vector element")
	}
	corrupt := append([]byte(nil), raw...)
	// Overwrite first vector float32 (header 16 + meta 16 + 1 interval 16 = offset 48) with NaN.
	binary.LittleEndian.PutUint32(corrupt[48:52], math.Float32bits(float32(math.NaN())))
	if _, _, err := ReadVisualPoints(bytes.NewReader(corrupt), 1<<20); err == nil || !strings.Contains(err.Error(), "non-finite") {
		t.Fatalf("ReadVisualPoints accepted NaN vector: %v", err)
	}

	// Oversized stream or runaway header count is rejected before OOM allocation.
	if _, _, err := ReadVisualPoints(bytes.NewReader(raw), int64(len(raw)/2)); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected byte limit rejection, got %v", err)
	}

	var malicious [16]byte
	copy(malicious[0:4], "UVIS")
	binary.LittleEndian.PutUint16(malicious[4:6], 1)
	binary.LittleEndian.PutUint32(malicious[8:12], 1_000_000_000)
	binary.LittleEndian.PutUint32(malicious[12:16], 2048)
	if _, _, err := ReadVisualPoints(bytes.NewReader(malicious[:]), 64<<20); err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected runaway count header rejection, got %v", err)
	}
}
