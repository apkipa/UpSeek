package subtitle

// Segment is one subtitle cue stored under content/{id}/{cc|asr}.{ver}.json
// and exchanged with the stateless ASR service (DESIGN_v2 §4.2, §6.4).
type Segment struct {
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
	Spk     string `json:"spk,omitempty"`
	Text    string `json:"text"`
}
