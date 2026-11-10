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
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Client is the S3 gateway wrapper. SeaweedFS speaks the S3 API; path-style
// addressing is required because the bucket is a path segment.
type Client struct {
	s3 *s3.Client

	Perm string
	Tmp  string
}

func New(endpoint, region, key, secret, permBucket, tmpBucket string) (*Client, error) {
	// SeaweedFS is always addressed with an explicit endpoint and static keys;
	// skipping config.LoadDefaultConfig keeps the SSO/STS/signin chain, which
	// this deployment never uses, out of the binary (§7.3).
	cfg := aws.Config{
		Region:      region,
		Credentials: credentials.NewStaticCredentialsProvider(key, secret, ""),
		HTTPClient:  http.DefaultClient,
	}
	c := s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = aws.String(endpoint)
		o.UsePathStyle = true
	})
	return &Client{s3: c, Perm: permBucket, Tmp: tmpBucket}, nil
}

func (c *Client) CreateMultipart(ctx context.Context, bucket, key string) (string, error) {
	out, err := c.s3.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return "", err
	}
	return aws.ToString(out.UploadId), nil
}

// UploadPart returns the ETag S3 assigned to the part.
func (c *Client) UploadPart(ctx context.Context, bucket, key, uploadID string, part int32, body io.Reader) (string, error) {
	out, err := c.s3.UploadPart(ctx, &s3.UploadPartInput{
		Bucket:     aws.String(bucket),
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

func (c *Client) ListParts(ctx context.Context, bucket, key, uploadID string) ([]types.Part, error) {
	var (
		parts []types.Part
		mark  *string
	)
	for {
		out, err := c.s3.ListParts(ctx, &s3.ListPartsInput{
			Bucket:           aws.String(bucket),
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

func (c *Client) CompleteMultipart(ctx context.Context, bucket, key, uploadID string) error {
	parts, err := c.ListParts(ctx, bucket, key, uploadID)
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
		Bucket:          aws.String(bucket),
		Key:             aws.String(key),
		UploadId:        aws.String(uploadID),
		MultipartUpload: &types.CompletedMultipartUpload{Parts: completed},
	})
	if err != nil {
		return fmt.Errorf("CompleteMultipart: %w", err)
	}
	return nil
}

func (c *Client) AbortMultipart(ctx context.Context, bucket, key, uploadID string) error {
	_, err := c.s3.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket:   aws.String(bucket),
		Key:      aws.String(key),
		UploadId: aws.String(uploadID),
	})
	if err != nil {
		return fmt.Errorf("AbortMultipart: %w", err)
	}
	return nil
}

// ObjectSHA256 streams the object and returns its SHA-256 hex digest and size.
func (c *Client) ObjectSHA256(ctx context.Context, bucket, key string) (string, int64, error) {
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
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

// PresignGet returns a time-limited GET URL for the inference service.
func (c *Client) PresignGet(ctx context.Context, bucket, key string, ttl time.Duration) (string, error) {
	pc := s3.NewPresignClient(c.s3)
	out, err := pc.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	}, func(o *s3.PresignOptions) { o.Expires = ttl })
	if err != nil {
		return "", err
	}
	return out.URL, nil
}

// GetBytes reads a bounded object into memory.
func (c *Client) GetBytes(ctx context.Context, bucket, key string) ([]byte, error) {
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, err
	}
	defer func() { _ = out.Body.Close() }()
	return io.ReadAll(io.LimitReader(out.Body, 64<<20))
}

// DownloadTo streams an object into a local file.
func (c *Client) DownloadTo(ctx context.Context, bucket, key, path string) error {
	out, err := c.s3.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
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

func (c *Client) PutBytes(ctx context.Context, bucket, key string, data []byte, contentType string) error {
	_, err := c.s3.PutObject(ctx, &s3.PutObjectInput{
		Bucket:      aws.String(bucket),
		Key:         aws.String(key),
		Body:        bytes.NewReader(data),
		ContentType: aws.String(contentType),
	})
	if err != nil {
		return fmt.Errorf("PutBytes: %w", err)
	}
	return nil
}

// DownloadURLToFile streams an HTTP resource to disk, honouring per-platform
// request headers.
func DownloadURLToFile(ctx context.Context, hc *http.Client, target string, headers map[string]string, path string) (int64, error) {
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
	n, err := io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}

// CopyObject performs a server-side copy inside one bucket.
func (c *Client) CopyObject(ctx context.Context, srcBucket, srcKey, dstBucket, dstKey string) error {
	_, err := c.s3.CopyObject(ctx, &s3.CopyObjectInput{
		Bucket:     aws.String(dstBucket),
		Key:        aws.String(dstKey),
		CopySource: aws.String(srcBucket + "/" + srcKey),
	})
	if err != nil {
		return fmt.Errorf("CopyObject: %w", err)
	}
	return nil
}

// UploadFileMultipart streams a local file into S3 with fixed-size parts.
func (c *Client) UploadFileMultipart(ctx context.Context, bucket, key, path string, partSize int64) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("UploadFileMultipart: %w", err)
	}
	defer func() { _ = f.Close() }()
	uploadID, err := c.CreateMultipart(ctx, bucket, key)
	if err != nil {
		return fmt.Errorf("UploadFileMultipart: %w", err)
	}
	chunk := make([]byte, partSize)
	var part int32
	for {
		n, rerr := io.ReadFull(f, chunk)
		if n > 0 {
			part++
			if _, err := c.UploadPart(ctx, bucket, key, uploadID, part, bytes.NewReader(chunk[:n])); err != nil {
				c.abortDetached(ctx, bucket, key, uploadID)
				return fmt.Errorf("UploadFileMultipart: %w", err)
			}
		}
		if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
			break
		}
		if rerr != nil {
			c.abortDetached(ctx, bucket, key, uploadID)
			return rerr
		}
	}
	if part == 0 {
		c.abortDetached(ctx, bucket, key, uploadID)
		return fmt.Errorf("empty file %s", path)
	}
	if err := c.CompleteMultipart(ctx, bucket, key, uploadID); err != nil {
		c.abortDetached(ctx, bucket, key, uploadID)
		return fmt.Errorf("UploadFileMultipart: %w", err)
	}
	return nil
}

// abortDetached aborts a multipart session even when the worker's context was
// cancelled. A cancelled context would make the abort request itself fail and
// leave the session until the bucket lifecycle reaps it.
func (c *Client) abortDetached(ctx context.Context, bucket, key, uploadID string) {
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = c.AbortMultipart(actx, bucket, key, uploadID)
}

// AbortMultipartUploads aborts every incomplete multipart upload under prefix.
func (c *Client) AbortMultipartUploads(ctx context.Context, bucket, prefix string) error {
	var (
		keyMarker string
		idMarker  string
	)
	for {
		in := &s3.ListMultipartUploadsInput{
			Bucket: aws.String(bucket),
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
				Bucket:   aws.String(bucket),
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
func (c *Client) ListKeys(ctx context.Context, bucket, prefix string) ([]string, error) {
	var (
		token *string
		keys  []string
	)
	for {
		out, err := c.s3.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(bucket),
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
func (c *Client) DeletePrefix(ctx context.Context, bucket, prefix string) error {
	var token *string
	for {
		out, err := c.s3.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
			Bucket:            aws.String(bucket),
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
				Bucket: aws.String(bucket),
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

func (c *Client) Delete(ctx context.Context, bucket, key string) error {
	_, err := c.s3.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("Delete: %w", err)
	}
	return nil
}

func (c *Client) Head(ctx context.Context, bucket, key string) (int64, error) {
	out, err := c.s3.HeadObject(ctx, &s3.HeadObjectInput{
		Bucket: aws.String(bucket),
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
