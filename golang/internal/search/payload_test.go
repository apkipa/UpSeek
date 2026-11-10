package search

import (
	"encoding/json"
	"testing"
)

// TestVisualFramePayloadRoundTrip locks the payload wire format: the indexer
// writes via this type, the searcher decodes with it, and the Qdrant filters in
// buildVisualFilter address three of the keys by name. Renaming a field without a
// migration breaks search or filtering silently, so the keys are asserted here.
func TestVisualFramePayloadRoundTrip(t *testing.T) {
	payload := VisualFramePayload{
		VideoItemID: 42,
		VisualVer:   7,
		CreatorID:   3,
		Platform:    "bilibili",
		PubTS:       1767225600,
		FrameCount:  9,
		RepSec:      125.5,
		Intervals:   []Interval{{StartSec: 120, EndSec: 130}},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("unmarshal keys: %v", err)
	}
	for _, key := range []string{
		"video_item_id", "visual_ver", "creator_id",
		"platform", "pub_ts", "frame_count", "rep_sec", "intervals",
	} {
		if _, ok := keys[key]; !ok {
			t.Fatalf("payload lost key %q: %s", key, raw)
		}
	}

	var back VisualFramePayload
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("round trip: %v", err)
	}
	if back.VideoItemID != payload.VideoItemID || back.VisualVer != payload.VisualVer ||
		back.RepSec != payload.RepSec || len(back.Intervals) != 1 ||
		back.Intervals[0].StartSec != 120 || back.Intervals[0].EndSec != 130 {
		t.Fatalf("round trip mismatch: %+v", back)
	}
}
