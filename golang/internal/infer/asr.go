package infer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"upseek/internal/retry"
)

// Segment mirrors the ASR contract in DESIGN_v2 §6.4.
type Segment struct {
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
	Spk     string `json:"spk"`
	Text    string `json:"text"`
}

type ASRClient struct {
	base string
	hc   *http.Client
}

func NewASR(base string) *ASRClient {
	return &ASRClient{base: strings.TrimRight(base, "/"), hc: &http.Client{Timeout: 30 * time.Minute}}
}

// Transcribe sends one audio object to the stateless service. A 4xx is terminal
// for the caller (bad audio), 5xx is retryable at the task level.
func (c *ASRClient) Transcribe(ctx context.Context, audioURL string, hotwords []string) ([]Segment, error) {
	payload, err := json.Marshal(map[string]any{
		"audio_url": audioURL,
		"hotwords":  hotwords,
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/asr/transcriptions", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return nil, retry.After(fmt.Errorf("asr status %d: %s", resp.StatusCode, string(raw)), retry.HeaderAfter(resp))
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("asr status %d: %s", resp.StatusCode, string(raw))
	}
	var out struct {
		Segments []Segment `json:"segments"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode asr response: %w", err)
	}
	return out.Segments, nil
}
