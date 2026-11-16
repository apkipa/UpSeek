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
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Client wraps S3 operations against the single private internal bucket
// (DESIGN_v2 §3.1: blobs/{hex[:2]}/{sha256_hex} + tmp/{task_id}/...).
// SeaweedFS speaks the S3 API; path-style addressing is required because the
// bucket is a path segment.
type Client struct {
	s3     *s3.Client
	Bucket string
}

func New(endpoint, region, key, secret, bucket string) (*Client, error) {
	cfg := aws.Config{
		Region:      region,
		Credentials: credentials.NewStaticCredentialsProvider(key, secret, ""),
		HTTPClient:  http.DefaultClient,
	}
	c := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	})
	return &Client{s3: c, Bucket: bucket}, nil
}

// IsValidSHA256Hex reports whether s is a 64-character lowercase hex digest.
func IsValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// NormalizeSHA256Hex lowercases and trims s, returning ("", false) if invalid.
func NormalizeSHA256Hex(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if !IsValidSHA256Hex(s) {
		return "", false
	}
	return s, true
}

// CASKey returns the canonical immutable CAS key blobs/{hex[:2]}/{hex}.
func CASKey(sha256Hex string) string {
	norm, ok := NormalizeSHA256Hex(sha256Hex)
	if !ok {
		return "blobs/__/invalid"
	}
	return "blobs/" + norm[:2] + "/" + norm
}

// TmpPrefix returns the task-isolated staging prefix tmp/{task_id}/.
func TmpPrefix(taskID uint64) string {
	return fmt.Sprintf("tmp/%d/", taskID)
}

// TmpAttemptPrefix returns the attempt-isolated staging prefix
// tmp/{task_id}/{attempt}/ nested under TmpPrefix(taskID).
func TmpAttemptPrefix(taskID uint64, attempt int) string {
	if attempt < 0 {
		attempt = 0
	}
	return fmt.Sprintf("tmp/%d/%d/", taskID, attempt)
}

// TmpUploadSessionKey returns the session-isolated multipart upload staging key
// tmp/uploads/{session_id}/raw.
func TmpUploadSessionKey(sessionID string) string {
	return "tmp/uploads/" + sessionID + "/raw"
}

// TmpCancelKey returns the cooperative stop/terminal tombstone key, kept outside
// TmpPrefix(taskID) so staging cleanup never erases the marker. Master writes it
// on user cancellation and terminal settlement (and removes it on retry) so
// redelivered or duplicate Workers exit without re-running completed work.
func TmpCancelKey(taskID uint64) string {
	return fmt.Sprintf("tmp/cancel/%d", taskID)
}

// SHA256Bytes returns the lowercase hex SHA-256 of data.
func SHA256Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (c *Client) CreateMultipart(ctx context.Context, key string) (string, error) {
	out, err := c.s3.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.UploadId), nil
}

// UploadPart returns the ETag S3 assigned to the part.
func (c *Client) UploadPart(ctx context.Context, key, uploadID string, part int32, body io.Reader) (string, error) {
	out, err := c.s3.UploadPart(ctx, &s3.UploadPartInput{
		Bucket:     aws.String(c.Bucket),
		Key:        aws.String(key),
		UploadId:   aws.String(uploadID),
		PartNumber: aws.Int32(part),
		Body:       body,
	})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.ETag), nil
}

func (c *Client) ListParts(ctx context.Context, key, uploadID string) ([]types.Part, error) {
	var (
		parts []types.Part
		mark  *string
	)
	for {
		out, err := c.s3.ListParts(ctx, &s3.ListPartsInput{
			Bucket:           aws.String(c.Bucket),
			Key:              aws.String(key),
			UploadId:         aws.String(uploadID),
			PartNumberMarker: mark,
		})
		if err != nil {
			return nil, err
		}
		parts = append(parts, out.Parts...)
		if !aws.ToBool(out.IsTruncated) {
			return parts, nil
		}
		mark = out.NextPartNumberMarker
	}
}

func (c *Client) CompleteMultipart(ctx context.Context, key, uploadID string) error {
	parts, err := c.ListParts(ctx, key, uploadID)
	if err != nil {
		return fmt.Errorf("CompleteMultipart: %w", err)
	}
	if len(parts) == 0 {
		return errors.New("no parts uploaded")
	}
	completed := make([]types.CompletedPart, 0, len(parts))
	for _, p := range parts {
		completed = append(completed, types.CompletedPart{
			ETag:       p.ETag,
			PartNumber: p.PartNumber,
		})
	}
	_, err = c.s3.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket:          aws.String(c.Bucket),
		Key:             aws.String(key),
		UploadId:        aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: completed},
	})
	if err != nil {
		return fmt.Errorf("CompleteMultipart: %w", err)
	}
	return nil
}

func (c *Client) AbortMultipart(ctx context.Context, key, uploadID string) error {
	_, err := c.s3.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(c.Bucket),
		Key:      aws.String(key),
		UploadId: aws.String(uploadID),
	})
	if err != nil {
		return fmt.Errorf("AbortMultipart: %w", err)
	}
	return nil
}

// ObjectSHA256 streams the stored object and returns its ground-truth SHA-256
// hex digest and byte length.
func (c *Client) ObjectSHA256(ctx context.Context, key string) (string, int64, error) {
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = out.Body.Close() }()

	h := sha256.New()
	n, err := io.Copy(h, out.Body)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// GetStream opens an object body stream and its Content-Length for zero-buffer
// HTTP forwarding (covers, avatars). Caller must close the returned ReadCloser.
func (c *Client) GetStream(ctx context.Context, key string) (io.ReadCloser, int64, error) {
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, 0, err
	}
	return out.Body, aws.ToInt64(out.ContentLength), nil
}

// GetRangeStream opens a byte-range slice [offset, offset+length-1] of key for
// zero-unpack HTTP page streaming (USPR sprite pages). Caller must close Body.
func (c *Client) GetRangeStream(ctx context.Context, key string, offset, length int64) (io.ReadCloser, int64, error) {
	if offset < 0 || length <= 0 || offset > (1<<62)-length {
		return nil, 0, fmt.Errorf("GetRangeStream %s: invalid range offset=%d length=%d", key, offset, length)
	}
	rng := fmt.Sprintf("bytes=%d-%d", offset, offset+length-1)
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(key),
		Range:  aws.String(rng),
	})
	if err != nil {
		return nil, 0, err
	}
	return out.Body, aws.ToInt64(out.ContentLength), nil
}

// GetRangeBytes reads up to length bytes starting at offset (<= 16 MiB).
func (c *Client) GetRangeBytes(ctx context.Context, key string, offset, length int64) ([]byte, error) {
	const maxRangeBytes = 16 << 20
	if length > maxRangeBytes {
		return nil, fmt.Errorf("GetRangeBytes %s: length %d exceeds %d", key, length, maxRangeBytes)
	}
	rc, _, err := c.GetRangeStream(ctx, key, offset, length)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	buf, err := io.ReadAll(io.LimitReader(rc, length))
	if err != nil {
		return nil, err
	}
	return buf, nil
}

// GetBytes reads a bounded object (<= 64 MiB) into memory.
func (c *Client) GetBytes(ctx context.Context, key string) ([]byte, error) {
	const maxBytes = 64 << 20
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = out.Body.Close() }()
	buf, err := io.ReadAll(io.LimitReader(out.Body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(buf) > maxBytes {
		return nil, fmt.Errorf("GetBytes %s: object exceeds %d bytes", key, maxBytes)
	}
	return buf, nil
}

// DownloadTo streams an object into a local file.
func (c *Client) DownloadTo(ctx context.Context, key, path string) error {
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("DownloadTo: %w", err)
	}
	defer func() { _ = out.Body.Close() }()

	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("DownloadTo: %w", err)
	}
	if _, err := io.Copy(f, out.Body); err != nil {
		_ = f.Close()
		return fmt.Errorf("DownloadTo: %w", err)
	}
	return f.Close()
}

func (c *Client) PutBytes(ctx context.Context, key string, data []byte, contentType string) error {
	_, err := c.s3.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(c.Bucket),
		Key:         aws.String(key),
		Body:        bytes.NewReader(data),
		ContentType: aws.String(contentType),
	})
	if err != nil {
		return fmt.Errorf("PutBytes: %w", err)
	}
	return nil
}

// PutBytesHashed uploads data to key and returns its SHA-256 hex digest and size.
func (c *Client) PutBytesHashed(ctx context.Context, key string, data []byte, contentType string) (string, int64, error) {
	if err := c.PutBytes(ctx, key, data, contentType); err != nil {
		return "", 0, err
	}
	return SHA256Bytes(data), int64(len(data)), nil
}

// DownloadURLToFile streams a bounded HTTP resource (<= 64 MiB, such as cover
// or avatar images) to disk, honouring per-platform request headers.
func DownloadURLToFile(ctx context.Context, hc *http.Client, target string, headers map[string]string, path string) (int64, error) {
	const maxDownloadBytes = 64 << 20
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("download %s: http %d", target, resp.StatusCode)
	}
	f, err := os.Create(path)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, io.LimitReader(resp.Body, maxDownloadBytes+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > maxDownloadBytes {
		_ = os.Remove(path)
		return 0, fmt.Errorf("download %s: exceeds %d bytes", target, maxDownloadBytes)
	}
	return n, err
}

// CopyObject performs a server-side copy inside c.Bucket.
func (c *Client) CopyObject(ctx context.Context, srcKey, dstKey string) error {
	_, err := c.s3.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:     aws.String(c.Bucket),
		Key:        aws.String(dstKey),
		CopySource: aws.String(c.Bucket + "/" + srcKey),
	})
	if err != nil {
		return fmt.Errorf("CopyObject: %w", err)
	}
	return nil
}

// UploadFileMultipart streams a local file into S3 with fixed-size parts while
// computing its SHA-256 hex digest on the fly.
func (c *Client) UploadFileMultipart(ctx context.Context, key, path string, partSize int64) (string, int64, error) {
	if partSize <= 0 {
		partSize = 8 << 20
	}
	f, err := os.Open(path)
	if err != nil {
		return "", 0, fmt.Errorf("UploadFileMultipart: %w", err)
	}
	defer func() { _ = f.Close() }()
	uploadID, err := c.CreateMultipart(ctx, key)
	if err != nil {
		return "", 0, fmt.Errorf("UploadFileMultipart: %w", err)
	}
	h := sha256.New()
	chunk := make([]byte, partSize)
	var (
		part  int32
		total int64
	)
	for {
		n, rerr := io.ReadFull(f, chunk)
		if n > 0 {
			part++
			if _, err := c.UploadPart(ctx, key, uploadID, part, bytes.NewReader(chunk[:n])); err != nil {
				c.abortDetached(ctx, key, uploadID)
				return "", total, fmt.Errorf("UploadFileMultipart: %w", err)
			}
			_, _ = h.Write(chunk[:n])
			total += int64(n)
		}
		if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
			break
		}
		if rerr != nil {
			c.abortDetached(ctx, key, uploadID)
			return "", total, rerr
		}
	}
	if part == 0 {
		c.abortDetached(ctx, key, uploadID)
		return "", 0, fmt.Errorf("empty file %s", path)
	}
	if err := c.CompleteMultipart(ctx, key, uploadID); err != nil {
		c.abortDetached(ctx, key, uploadID)
		return "", total, fmt.Errorf("UploadFileMultipart: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}

func (c *Client) abortDetached(ctx context.Context, key, uploadID string) {
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = c.AbortMultipart(actx, key, uploadID)
}

// AbortMultipartUploads aborts every incomplete multipart upload under prefix.
func (c *Client) AbortMultipartUploads(ctx context.Context, prefix string) error {
	var (
		keyMarker string
		idMarker  string
	)
	for {
		in := &s3.ListMultipartUploadsInput{
			Bucket: aws.String(c.Bucket),
			Prefix: aws.String(prefix),
		}
		if keyMarker != "" {
			in.KeyMarker = aws.String(keyMarker)
		}
		if idMarker != "" {
			in.UploadIdMarker = aws.String(idMarker)
		}
		out, err := c.s3.ListMultipartUploads(ctx, in)
		if err != nil {
			return fmt.Errorf("AbortMultipartUploads: %w", err)
		}
		for _, up := range out.Uploads {
			if up.Key == nil || up.UploadId == nil {
				continue
			}
			if _, err := c.s3.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
				Bucket:   aws.String(c.Bucket),
				Key:      up.Key,
				UploadId: up.UploadId,
			}); err != nil {
				return fmt.Errorf("AbortMultipartUploads: %w", err)
			}
		}
		if !aws.ToBool(out.IsTruncated) {
			return nil
		}
		keyMarker = aws.ToString(out.NextKeyMarker)
		idMarker = aws.ToString(out.NextUploadIdMarker)
	}
}

// ListKeys returns every object key under prefix.
func (c *Client) ListKeys(ctx context.Context, prefix string) ([]string, error) {
	var (
		token *string
		keys  []string
	)
	for {
		out, err := c.s3.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(c.Bucket),
			Prefix:            aws.String(prefix),
			ContinuationToken: token,
		})
		if err != nil {
			return nil, err
		}
		for _, obj := range out.Contents {
			if obj.Key != nil {
				keys = append(keys, *obj.Key)
			}
		}
		if !aws.ToBool(out.IsTruncated) {
			return keys, nil
		}
		token = out.NextContinuationToken
	}
}

// DeletePrefix removes every object under a prefix.
func (c *Client) DeletePrefix(ctx context.Context, prefix string) error {
	var token *string
	for {
		out, err := c.s3.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(c.Bucket),
			Prefix:            aws.String(prefix),
			ContinuationToken: token,
		})
		if err != nil {
			return fmt.Errorf("DeletePrefix: %w", err)
		}
		for _, obj := range out.Contents {
			if obj.Key == nil {
				continue
			}
			if _, err := c.s3.DeleteObject(ctx, &s3.DeleteObjectInput{
				Bucket: aws.String(c.Bucket),
				Key:    obj.Key,
			}); err != nil {
				return fmt.Errorf("DeletePrefix: %w", err)
			}
		}
		if !aws.ToBool(out.IsTruncated) {
			return nil
		}
		token = out.NextContinuationToken
	}
}

func (c *Client) Delete(ctx context.Context, key string) error {
	_, err := c.s3.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("Delete: %w", err)
	}
	return nil
}

func (c *Client) Head(ctx context.Context, key string) (int64, error) {
	out, err := c.s3.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(c.Bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return 0, err
	}
	return aws.ToInt64(out.ContentLength), nil
}

// IsNotFound reports whether an S3 error means the object is absent (as opposed
// to a timeout or an ambiguous failure).
func IsNotFound(err error) bool {
	if err == nil {
		return false
	}
	var nf *types.NotFound
	if errors.As(err, &nf) {
		return true
	}
	var sne *types.NoSuchKey
	return errors.As(err, &sne)
}
