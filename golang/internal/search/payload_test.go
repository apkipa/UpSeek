package search

import (
	"encoding/json"
	"testing"
)

func TestVisualFramePayloadRoundTrip(t *testing.T) {
	payload := VisualFramePayload{
		VideoItemID: 42,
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
		"video_item_id", "creator_id",
		"platform", "pub_ts", "frame_count", "rep_sec", "intervals",
	} {
		if _, ok := keys[key]; !ok {
			t.Fatalf("payload lost key %q: %s", key, raw)
		}
	}
	if _, hasVer := keys["visual_ver"]; hasVer {
		t.Fatalf("payload must not carry legacy visual_ver: %s", raw)
	}

	var back VisualFramePayload
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("round trip: %v", err)
	}
	if back.VideoItemID != payload.VideoItemID ||
		back.RepSec != payload.RepSec || len(back.Intervals) != 1 ||
		back.Intervals[0].StartSec != 120 || back.Intervals[0].EndSec != 130 {
		t.Fatalf("round trip mismatch: %+v", back)
	}
}
