package blob

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// IngestURL streams an external HTTP source straight into S3 with 8MB Range
// windows and multipart upload while computing its SHA-256 digest in memory, so
// media never lands on local disk (DESIGN_v2 §2.2, §3.3).
func (c *Client) IngestURL(ctx context.Context, hc *http.Client, target string, headers map[string]string, key string, partSize int64) (string, int64, error) {
	uploadID, err := c.CreateMultipart(ctx, key)
	if err != nil {
		return "", 0, err
	}
	h := sha256.New()
	parts := int32(0)
	total, err := copyURLRanges(ctx, hc, target, headers, partSize, func(n int32, data []byte) error {
		if _, uerr := c.UploadPart(ctx, key, uploadID, n, bytes.NewReader(data)); uerr != nil {
			return uerr
		}
		_, _ = h.Write(data)
		parts = n
		return nil
	})
	if err != nil {
		c.abortDetached(ctx, key, uploadID)
		return "", total, err
	}
	if parts == 0 {
		c.abortDetached(ctx, key, uploadID)
		return "", 0, fmt.Errorf("empty object %s", target)
	}
	if err := c.CompleteMultipart(ctx, key, uploadID); err != nil {
		c.abortDetached(ctx, key, uploadID)
		return "", total, err
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}

// copyURLRanges pulls target in partSize windows, preferring Range requests and
// falling back to one sequential stream when the server ignores Range on the
// initial chunk.
func copyURLRanges(ctx context.Context, hc *http.Client, target string, headers map[string]string, partSize int64, sink func(int32, []byte) error) (int64, error) {
	if partSize <= 0 {
		partSize = 8 << 20
	}
	size := int64(-1)
	if req, err := http.NewRequestWithContext(ctx, http.MethodHead, target, nil); err == nil {
		setHeaders(req, headers)
		if resp, err := hc.Do(req); err == nil {
			if resp.StatusCode == http.StatusOK {
				size = resp.ContentLength
			}
			_ = resp.Body.Close()
		}
	}

	part := int32(0)
	var total int64
	if size > 0 {
		for off := int64(0); off < size; {
			end := off + partSize - 1
			if end >= size {
				end = size - 1
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
			if err != nil {
				return total, err
			}
			setHeaders(req, headers)
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, end))
			resp, err := hc.Do(req)
			if err != nil {
				return total, err
			}
			if resp.StatusCode == http.StatusOK {
				_ = resp.Body.Close()
				if off == 0 {
					// Server ignored Range on the first request; pull sequentially.
					return streamParts(ctx, hc, target, headers, partSize, sink)
				}
				return total, fmt.Errorf("range %s at %d: unexpected http 200", target, off)
			}
			if resp.StatusCode != http.StatusPartialContent {
				_ = resp.Body.Close()
				return total, fmt.Errorf("range %s: http %d", target, resp.StatusCode)
			}
			data := make([]byte, end-off+1)
			n, rerr := io.ReadFull(resp.Body, data)
			_ = resp.Body.Close()
			if rerr != nil {
				return total, fmt.Errorf("range %s: %w", target, rerr)
			}
			part++
			if err := sink(part, data[:n]); err != nil {
				return total, err
			}
			total += int64(n)
			off += int64(n)
		}
		return total, nil
	}
	return streamParts(ctx, hc, target, headers, partSize, sink)
}

func streamParts(ctx context.Context, hc *http.Client, target string, headers map[string]string, partSize int64, sink func(int32, []byte) error) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	setHeaders(req, headers)
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("download %s: http %d", target, resp.StatusCode)
	}
	part := int32(0)
	var total int64
	buf := make([]byte, partSize)
	for {
		n, rerr := io.ReadFull(resp.Body, buf)
		if n > 0 {
			part++
			if err := sink(part, buf[:n]); err != nil {
				return total, err
			}
			total += int64(n)
		}
		if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
			return total, nil
		}
		if rerr != nil {
			return total, rerr
		}
	}
}

func setHeaders(req *http.Request, headers map[string]string) {
	for k, v := range headers {
		req.Header.Set(k, v)
	}
}
