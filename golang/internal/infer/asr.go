package infer

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"upseek/internal/retry"
	"upseek/internal/subtitle"
)

type ASRClient struct {
	base string
	hc   *http.Client
}

func NewASR(base string) *ASRClient {
	return &ASRClient{base: strings.TrimRight(base, "/"), hc: &http.Client{Timeout: 30 * time.Minute}}
}

// TranscribeFile streams a local audio file via multipart/form-data ("file" +
// JSON "hotwords") straight to the stateless Python ASR service without
// buffering the whole audio file in memory (DESIGN_v2 §2.1, §4.2, §6.4).
func (c *ASRClient) TranscribeFile(ctx context.Context, path string, hotwords []string) ([]subtitle.Segment, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open audio %s: %w", path, err)
	}
	defer func() { _ = f.Close() }()
	return c.TranscribeReader(ctx, filepath.Base(path), f, hotwords)
}

// TranscribeReader streams audio bytes from r as multipart/form-data.
func (c *ASRClient) TranscribeReader(ctx context.Context, filename string, r io.Reader, hotwords []string) ([]subtitle.Segment, error) {
	if filename == "" {
		filename = "audio.m4s"
	}
	hwJSON, err := json.Marshal(hotwords)
	if err != nil {
		return nil, err
	}

	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	contentType := mw.FormDataContentType()

	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := mw.WriteField("hotwords", string(hwJSON)); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		part, err := mw.CreateFormFile("file", filename)
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		if _, err := io.Copy(part, r); err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = pw.CloseWithError(mw.Close())
	}()
	// Ensure the pipe reader is closed and the writer goroutine has exited before
	// returning so callers (such as TranscribeFile's defer f.Close()) never race
	// against an in-flight r.Read when the server responds early (e.g. HTTP 503).
	defer func() {
		_ = pr.Close()
		<-done
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/asr/transcriptions", pr)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", contentType)
	return c.doTranscribe(req)
}

// Transcribe sends an audio_url JSON request (retained for local benchmark/dev
// compatibility).
func (c *ASRClient) Transcribe(ctx context.Context, audioURL string, hotwords []string) ([]subtitle.Segment, error) {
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
	return c.doTranscribe(req)
}

func (c *ASRClient) doTranscribe(req *http.Request) ([]subtitle.Segment, error) {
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
		Segments []subtitle.Segment `json:"segments"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode asr response: %w", err)
	}
	return out.Segments, nil
}
