package blob

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	// PresignGetWindow aligns presigned GET URLs to UTC midnight with a 48h TTL so
	// every API response within the same UTC day emits a byte-identical URL that
	// hits the browser's HTTP cache while keeping >=24h remaining validity.
	PresignGetTTL = 48 * time.Hour

	// PresignUploadPartTTL is the validity window of a presigned UploadPart PUT URL.
	// Long uploads can refresh expiring URLs via POST /api/v1/uploads/:id/parts.
	PresignUploadPartTTL = 2 * time.Hour

	// CacheControlImmutable is attached to direct-read immutable S3 assets
	// (cover, avatar, sprite.pack) so UTC day-bucketed presigned URLs hit the
	// browser's HTTP cache without revalidation.
	CacheControlImmutable = "private, max-age=86400, immutable"
)

// Client wraps S3 operations against the single private internal bucket
// (DESIGN_v2 §3.1: uploads/, videos/{id}/, avatars/{id}/, tmp/).
// SeaweedFS speaks the S3 API; path-style addressing is used consistently.
type Client struct {
	s3             *s3.Client
	Bucket         string
	endpoint       string
	publicEndpoint string
	region         string
	creds          aws.Credentials
	signer         *v4.Signer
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
	return &Client{
		s3:       c,
		Bucket:   bucket,
		endpoint: strings.TrimRight(strings.TrimSpace(endpoint), "/"),
		region:   region,
		creds: aws.Credentials{
			AccessKeyID:     key,
			SecretAccessKey: secret,
		},
		signer: v4.NewSigner(),
	}, nil
}

// WithPublicEndpoint configures an external S3 origin for browser presigned URLs.
// When empty (default), presigned URLs sign against c.endpoint's Host and return
// a same-origin relative path (/upseek/...) forwarded by Vite or a reverse proxy.
func (c *Client) WithPublicEndpoint(publicEndpoint string) *Client {
	if c != nil {
		c.publicEndpoint = strings.TrimRight(strings.TrimSpace(publicEndpoint), "/")
	}
	return c
}

// NewToken generates a 12-character crypto-random lowercase hex version token
// for immutable asset keys (DESIGN_v2 §3.1).
func NewToken() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// CleanUploadExt extracts a safe lowercase alphanumeric file extension (1..8 chars),
// defaulting to "bin" when absent or non-alphanumeric.
func CleanUploadExt(filename string) string {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(filepath.Base(filename)), "."))
	if len(ext) == 0 || len(ext) > 8 {
		return "bin"
	}
	for i := 0; i < len(ext); i++ {
		ch := ext[i]
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') {
			return "bin"
		}
	}
	return ext
}

// UploadKey returns the immutable direct-write key uploads/{file_uuid}.{ext}.
func UploadKey(fileUUID, filename string) string {
	return "uploads/" + fileUUID + "." + CleanUploadExt(filename)
}

// VideoPrefix returns videos/{video_id}/ for prefix GC when a video is deleted.
func VideoPrefix(videoID uint64) string {
	return fmt.Sprintf("videos/%d/", videoID)
}

// VideoAssetKey returns videos/{video_id}/{kind}_{tok}.{ext}.
func VideoAssetKey(videoID uint64, kind, tok, ext string) string {
	return fmt.Sprintf("videos/%d/%s_%s.%s", videoID, kind, tok, strings.TrimPrefix(ext, "."))
}

// AvatarKey returns avatars/{creator_id}/avatar_{tok}.webp.
func AvatarKey(creatorID uint64, tok string) string {
	return fmt.Sprintf("avatars/%d/avatar_%s.webp", creatorID, tok)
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

// DecodeSHA256Hex normalizes and decodes a 64-character SHA-256 hex digest into
// a 32-byte slice suitable for BINARY(32) columns. An empty string yields nil.
func DecodeSHA256Hex(s string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	norm, ok := NormalizeSHA256Hex(s)
	if !ok {
		return nil, fmt.Errorf("blob: invalid sha256 hex %q", s)
	}
	raw, err := hex.DecodeString(norm)
	if err != nil || len(raw) != 32 {
		return nil, fmt.Errorf("blob: decode sha256 %q: %w", s, err)
	}
	return raw, nil
}

// EncodeSHA256Hex formats a 32-byte BINARY(32) digest as lowercase 64-char hex,
// or returns "" when b is empty/invalid.
func EncodeSHA256Hex(b []byte) string {
	if len(b) != 32 {
		return ""
	}
	return hex.EncodeToString(b)
}

// TmpPrefix returns the task-isolated staging prefix tmp/{task_id}/.
func TmpPrefix(taskID uint64) string {
	return fmt.Sprintf("tmp/%d/", taskID)
}

// TmpGenPrefix returns the generation-isolated staging prefix tmp/{task_id}/{gen}/
// (or tmp/{task_id}/ when dispatchGen <= 0).
func TmpGenPrefix(taskID uint64, dispatchGen int64) string {
	if dispatchGen > 0 {
		return fmt.Sprintf("tmp/%d/%d/", taskID, dispatchGen)
	}
	return TmpPrefix(taskID)
}

// TmpAttemptPrefix returns the generation- and attempt-isolated staging prefix
// tmp/{task_id}/{gen}/{attempt}/ nested under TmpGenPrefix(taskID, dispatchGen).
func TmpAttemptPrefix(taskID uint64, dispatchGen int64, attempt int) string {
	if dispatchGen < 0 {
		dispatchGen = 0
	}
	if attempt < 0 {
		attempt = 0
	}
	return fmt.Sprintf("tmp/%d/%d/%d/", taskID, dispatchGen, attempt)
}

// TmpCancelKey returns the cooperative stop/terminal tombstone key scoped to
// (taskID, dispatchGen), kept outside TmpPrefix(taskID) so staging cleanup never
// erases the marker. Scoping by dispatchGen ensures retries never collide with
// or delete an active cancel tombstone belonging to an older generation.
func TmpCancelKey(taskID uint64, dispatchGen int64) string {
	if dispatchGen > 0 {
		return fmt.Sprintf("tmp/cancel/%d/%d", taskID, dispatchGen)
	}
	return fmt.Sprintf("tmp/cancel/%d", taskID)
}

// SHA256Bytes returns the lowercase hex SHA-256 of data.
func SHA256Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// PresignGet signs an offline day-bucketed S3 GetObject URL (48h TTL).
// Returns "" when c is nil or key is empty.
func (c *Client) PresignGet(key string, now time.Time) string {
	if c == nil || key == "" {
		return ""
	}
	dayStart := now.UTC().Truncate(24 * time.Hour)
	return c.presign(http.MethodGet, key, nil, 0, dayStart, PresignGetTTL)
}

// PresignUploadPart signs an offline S3 UploadPart PUT URL for one multipart slice.
// When contentLength > 0, Content-Length is signed into X-Amz-SignedHeaders so
// clients cannot upload oversized parts past the declared file size.
func (c *Client) PresignUploadPart(key, uploadID string, partNumber int32, contentLength int64, now time.Time, expires time.Duration) string {
	if c == nil || key == "" || uploadID == "" || partNumber < 1 {
		return ""
	}
	if expires <= 0 {
		expires = PresignUploadPartTTL
	}
	q := url.Values{
		"partNumber": {strconv.Itoa(int(partNumber))},
		"uploadId":   {uploadID},
	}
	return c.presign(http.MethodPut, key, q, contentLength, now.UTC(), expires)
}

// normalizePresignHost strips explicit default ports (:80 for http, :443 for
// https) so the signed Host header matches what browsers send on the wire.
func normalizePresignHost(scheme, hostport string) string {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		return hostport
	}
	if (strings.EqualFold(scheme, "http") && port == "80") ||
		(strings.EqualFold(scheme, "https") && port == "443") {
		if strings.Contains(host, ":") {
			return "[" + host + "]"
		}
		return host
	}
	return hostport
}

func (c *Client) presign(method, key string, extraQuery url.Values, contentLength int64, signingTime time.Time, expires time.Duration) string {
	if c == nil || c.signer == nil || c.Bucket == "" || key == "" {
		return ""
	}
	baseRaw := c.publicEndpoint
	relative := false
	if baseRaw == "" {
		baseRaw = c.endpoint
		relative = true
	}
	if baseRaw == "" {
		return ""
	}
	baseURL, err := url.Parse(baseRaw)
	if err != nil || baseURL.Host == "" {
		return ""
	}

	normHost := normalizePresignHost(baseURL.Scheme, baseURL.Host)
	prefix := strings.TrimRight(baseURL.Path, "/")
	fullPath := prefix + "/" + c.Bucket + "/" + strings.TrimLeft(key, "/")

	q := url.Values{}
	for k, vals := range extraQuery {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	sec := max(int64(1), int64(expires/time.Second))
	q.Set("X-Amz-Expires", strconv.FormatInt(sec, 10))

	u := &url.URL{
		Scheme:   baseURL.Scheme,
		Host:     normHost,
		Path:     fullPath,
		RawQuery: q.Encode(),
	}
	req, err := http.NewRequest(method, u.String(), nil)
	if err != nil {
		return ""
	}
	req.Host = normHost
	if contentLength > 0 {
		req.ContentLength = contentLength
		req.Header.Set("Content-Length", strconv.FormatInt(contentLength, 10))
	}

	signedURI, _, err := c.signer.PresignHTTP(
		context.Background(),
		c.creds,
		req,
		"UNSIGNED-PAYLOAD",
		"s3",
		c.region,
		signingTime.UTC(),
		func(o *v4.SignerOptions) {
			o.DisableURIPathEscaping = true
		},
	)
	if err != nil {
		return ""
	}
	if !relative {
		return signedURI
	}
	parsed, err := url.Parse(signedURI)
	if err != nil {
		return ""
	}
	if parsed.RawQuery != "" {
		return parsed.EscapedPath() + "?" + parsed.RawQuery
	}
	return parsed.EscapedPath()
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
	return c.CompleteMultipartWithParts(ctx, key, uploadID, completed)
}

// CompleteMultipartWithParts finishes a multipart upload using an explicit,
// pre-validated list of (PartNumber, ETag) descriptors so concurrent client
// part overwrites cannot sneak unvalidated bytes into the assembled object.
func (c *Client) CompleteMultipartWithParts(ctx context.Context, key, uploadID string, completed []types.CompletedPart) error {
	if len(completed) == 0 {
		return errors.New("no parts uploaded")
	}
	_, err := c.s3.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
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
// hex digest and byte length (used exclusively to verify untrusted client FILE_UPLOADs).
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

// GetStream opens an object body stream and its Content-Length.
// Caller must close the returned ReadCloser.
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

// GetRangeStream opens a byte-range slice [offset, offset+length-1] of key.
// Caller must close Body.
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
	return c.PutBytesWithCache(ctx, key, data, contentType, "")
}

// PutBytesWithCache uploads a small object with explicit Content-Type and
// optional Cache-Control metadata (e.g. CacheControlImmutable for covers,
// avatars, and sprite packs served directly via presigned URLs).
func (c *Client) PutBytesWithCache(ctx context.Context, key string, data []byte, contentType, cacheControl string) error {
	in := &s3.PutObjectInput{
		Bucket:      aws.String(c.Bucket),
		Key:         aws.String(key),
		Body:        bytes.NewReader(data),
		ContentType: aws.String(contentType),
	}
	if cacheControl != "" {
		in.CacheControl = aws.String(cacheControl)
	}
	_, err := c.s3.PutObject(ctx, in)
	if err != nil {
		return fmt.Errorf("PutBytes: %w", err)
	}
	return nil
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

// CopyObject performs a server-side copy inside c.Bucket (retained solely for
// one-time legacy CAS -> direct-key schema migration).
func (c *Client) CopyObject(ctx context.Context, srcKey, dstKey string) error {
	return c.CopyObjectWithMeta(ctx, srcKey, dstKey, "", "")
}

// CopyObjectWithMeta performs a server-side copy while optionally replacing
// Content-Type and Cache-Control metadata (used when migrating legacy CAS
// blobs to direct-read immutable keys).
func (c *Client) CopyObjectWithMeta(ctx context.Context, srcKey, dstKey, contentType, cacheControl string) error {
	in := &s3.CopyObjectInput{
		Bucket:     aws.String(c.Bucket),
		Key:        aws.String(dstKey),
		CopySource: aws.String(c.Bucket + "/" + srcKey),
	}
	if contentType != "" || cacheControl != "" {
		in.MetadataDirective = types.MetadataDirectiveReplace
		if contentType != "" {
			in.ContentType = aws.String(contentType)
		}
		if cacheControl != "" {
			in.CacheControl = aws.String(cacheControl)
		}
	}
	_, err := c.s3.CopyObject(ctx, in)
	if err != nil {
		return fmt.Errorf("CopyObject: %w", err)
	}
	return nil
}

// UploadFileMultipartNoHash streams a local file directly into S3 with fixed-size
// parts and zero cryptographic hashing overhead (DESIGN_v2 §3.1).
func (c *Client) UploadFileMultipartNoHash(ctx context.Context, key, path string, partSize int64) (int64, error) {
	if partSize <= 0 {
		partSize = 8 << 20
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, fmt.Errorf("UploadFileMultipartNoHash: %w", err)
	}
	defer func() { _ = f.Close() }()
	uploadID, err := c.CreateMultipart(ctx, key)
	if err != nil {
		return 0, fmt.Errorf("UploadFileMultipartNoHash: %w", err)
	}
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
				return total, fmt.Errorf("UploadFileMultipartNoHash: %w", err)
			}
			total += int64(n)
		}
		if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
			break
		}
		if rerr != nil {
			c.abortDetached(ctx, key, uploadID)
			return total, rerr
		}
	}
	if part == 0 {
		c.abortDetached(ctx, key, uploadID)
		return 0, fmt.Errorf("empty file %s", path)
	}
	if err := c.CompleteMultipart(ctx, key, uploadID); err != nil {
		c.abortDetached(ctx, key, uploadID)
		return total, fmt.Errorf("UploadFileMultipartNoHash: %w", err)
	}
	return total, nil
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
