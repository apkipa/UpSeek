package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestUploadHashStateOrdering(t *testing.T) {
	state, ok := freshUploadHashState()
	if !ok {
		t.Fatal("fresh state")
	}
	part1 := []byte("hello ")
	part2 := []byte("world")
	next := 1
	state, next, delta, ok := applyHashChunk(state, next, 1, part1)
	if !ok || next != 2 || delta != int64(len(part1)) {
		t.Fatalf("part1 next=%d delta=%d ok=%v", next, delta, ok)
	}
	state, next, delta, ok = applyHashChunk(state, next, 2, part2)
	if !ok || next != 3 || delta != int64(len(part2)) {
		t.Fatalf("part2 next=%d delta=%d ok=%v", next, delta, ok)
	}
	// A duplicate part invalidates the state: S3 may now hold different bytes.
	if _, _, _, ok := applyHashChunk(state, next, 1, part1); ok {
		t.Fatal("duplicate part must invalidate the running state")
	}
	sum, ok := hashStateDigest(state)
	want := sha256.Sum256(append(append([]byte{}, part1...), part2...))
	if !ok || sum != hex.EncodeToString(want[:]) {
		t.Fatalf("digest %s want %x", sum, want)
	}
	// A gap invalidates the running state.
	if _, _, _, ok := applyHashChunk(state, next, 4, []byte("x")); ok {
		t.Fatal("gap must invalidate the state")
	}
}
