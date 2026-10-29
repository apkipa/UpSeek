package httpapi

import (
	"crypto/sha256"
	"encoding"
	"encoding/base64"
	"encoding/hex"
	"hash"
)

// The running SHA-256 state is marshalled into MEDIA payload_json between
// chunk requests so upload/complete can verify the whole file before S3
// assembles it (§6.4). Parts must arrive in order; any gap clears the state and
// complete falls back to hashing the assembled object.
func freshUploadHashState() (string, bool) {
	return encodeHashState(sha256.New())
}

func encodeHashState(h hash.Hash) (string, bool) {
	m, ok := h.(encoding.BinaryMarshaler)
	if !ok {
		return "", false
	}
	raw, err := m.MarshalBinary()
	if err != nil {
		return "", false
	}
	return base64.StdEncoding.EncodeToString(raw), true
}

func decodeHashState(state string) (hash.Hash, bool) {
	raw, err := base64.StdEncoding.DecodeString(state)
	if err != nil {
		return nil, false
	}
	h := sha256.New()
	u, ok := h.(encoding.BinaryUnmarshaler)
	if !ok || u.UnmarshalBinary(raw) != nil {
		return nil, false
	}
	return h, true
}

// applyHashChunk feeds one part into the running state. ok=false means the
// state can no longer vouch for the whole file (gap or corrupt state).
func applyHashChunk(state string, next, part int, data []byte) (string, int, int64, bool) {
	if state == "" {
		return "", 0, 0, false
	}
	switch {
	case part < next:
		// A repeated part may carry different bytes than the first attempt, so the
		// running digest can no longer vouch for what S3 holds.
		return "", 0, 0, false
	case part > next:
		return "", 0, 0, false
	}
	h, ok := decodeHashState(state)
	if !ok {
		return "", 0, 0, false
	}
	if _, err := h.Write(data); err != nil {
		return "", 0, 0, false
	}
	enc, ok := encodeHashState(h)
	if !ok {
		return "", 0, 0, false
	}
	return enc, next + 1, int64(len(data)), true
}

func hashStateDigest(state string) (string, bool) {
	h, ok := decodeHashState(state)
	if !ok {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}
