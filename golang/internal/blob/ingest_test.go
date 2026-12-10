package blob

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func rangeServer(t *testing.T, body []byte, supportRange, supportHead bool) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			if !supportHead {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			return
		}
		if supportRange {
			if h := r.Header.Get("Range"); strings.HasPrefix(h, "bytes=") {
				var start, end int
				if _, err := fmt.Sscanf(h, "bytes=%d-%d", &start, &end); err == nil {
					if end >= len(body) {
						end = len(body) - 1
					}
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(body)))
					w.WriteHeader(http.StatusPartialContent)
					_, _ = w.Write(body[start : end+1])
					return
				}
			}
		}
		_, _ = w.Write(body)
	}))
}

func collect(t *testing.T, url string, partSize int64) ([]byte, int) {
	t.Helper()
	var out bytes.Buffer
	parts := 0
	total, err := copyURLRanges(context.Background(), http.DefaultClient, url, nil, partSize, func(_ int32, data []byte) error {
		if int64(len(data)) > partSize {
			t.Fatalf("part %d exceeds partSize", len(data))
		}
		parts++
		out.Write(data)
		return nil
	})
	if err != nil {
		t.Fatalf("copy: %v", err)
	}
	if total != int64(out.Len()) {
		t.Fatalf("total %d != collected %d", total, out.Len())
	}
	return out.Bytes(), parts
}

func TestCopyURLRangesHonoursRange(t *testing.T) {
	body := bytes.Repeat([]byte("upseek!"), 400000) // 2.8MB
	srv := rangeServer(t, body, true, true)
	defer srv.Close()
	got, parts := collect(t, srv.URL, 1<<20)
	if !bytes.Equal(got, body) {
		t.Fatal("content mismatch")
	}
	if parts != 3 {
		t.Fatalf("parts = %d, want 3", parts)
	}
}

func TestCopyURLRangesFallsBackWhenIgnored(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 2_500_000)
	srv := rangeServer(t, body, false, true)
	defer srv.Close()
	got, parts := collect(t, srv.URL, 1<<20)
	if !bytes.Equal(got, body) {
		t.Fatal("content mismatch")
	}
	if parts != 3 {
		t.Fatalf("parts = %d, want 3", parts)
	}
}

func TestCopyURLRangesWithoutHead(t *testing.T) {
	body := bytes.Repeat([]byte("y"), 1_200_000)
	srv := rangeServer(t, body, true, false)
	defer srv.Close()
	got, _ := collect(t, srv.URL, 1<<20)
	if !bytes.Equal(got, body) {
		t.Fatal("content mismatch")
	}
}

func TestDirectKeysSHA256AndOfflinePresigning(t *testing.T) {
	h := SHA256Bytes([]byte("hello upload"))
	if !IsValidSHA256Hex(h) {
		t.Fatalf("SHA256Bytes invalid hex: %q", h)
	}
	norm, ok := NormalizeSHA256Hex("  " + strings.ToUpper(h) + " ")
	if !ok || norm != h {
		t.Fatalf("NormalizeSHA256Hex = (%q, %v), want (%q, true)", norm, ok, h)
	}
	raw, err := DecodeSHA256Hex(norm)
	if err != nil || EncodeSHA256Hex(raw) != norm {
		t.Fatalf("DecodeSHA256Hex round-trip failed: err=%v", err)
	}
	if _, ok := NormalizeSHA256Hex("not-a-hash"); ok {
		t.Fatal("accepted invalid hash")
	}

	tok := NewToken()
	if len(tok) != 12 {
		t.Fatalf("NewToken len = %d, want 12", len(tok))
	}
	if got := UploadKey("550e8400", "../lecture.MP4"); got != "uploads/550e8400.mp4" {
		t.Fatalf("UploadKey = %q", got)
	}
	if got := UploadKey("550e8400", "noext"); got != "uploads/550e8400.bin" {
		t.Fatalf("UploadKey noext = %q", got)
	}
	if got := VideoAssetKey(42, "cover", "a1b2c3d4e5f6", "webp"); got != "videos/42/cover_a1b2c3d4e5f6.webp" {
		t.Fatalf("VideoAssetKey = %q", got)
	}
	if got := AvatarKey(7, "a1b2c3d4e5f6"); got != "avatars/7/avatar_a1b2c3d4e5f6.webp" {
		t.Fatalf("AvatarKey = %q", got)
	}

	cli, err := New("http://127.0.0.1:8333", "us-east-1", "upseek", "upseeksecret", "upseek")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	morning := time.Date(2026, 11, 25, 8, 15, 30, 0, time.UTC)
	evening := time.Date(2026, 11, 25, 22, 45, 10, 0, time.UTC)
	u1 := cli.PresignGet("videos/42/cover_a1b2c3d4e5f6.webp", morning)
	u2 := cli.PresignGet("videos/42/cover_a1b2c3d4e5f6.webp", evening)
	if !strings.HasPrefix(u1, "/upseek/videos/42/cover_a1b2c3d4e5f6.webp?") {
		t.Fatalf("default same-origin PresignGet = %q", u1)
	}
	if u1 != u2 {
		t.Fatalf("same UTC day produced different URLs:\n%s\n%s", u1, u2)
	}
	if !strings.Contains(u1, "X-Amz-Expires=172800") {
		t.Fatalf("missing 48h X-Amz-Expires: %q", u1)
	}

	partURL := cli.PresignUploadPart("uploads/abc.mp4", "up_99", 3, 8<<20, morning, 2*time.Hour)
	if !strings.HasPrefix(partURL, "/upseek/uploads/abc.mp4?") || !strings.Contains(partURL, "partNumber=3") || !strings.Contains(partURL, "uploadId=up_99") {
		t.Fatalf("PresignUploadPart = %q", partURL)
	}
	if !strings.Contains(partURL, "X-Amz-SignedHeaders=content-length%3Bhost") {
		t.Fatalf("PresignUploadPart must sign content-length: %q", partURL)
	}

	cli.WithPublicEndpoint("https://cdn.example.com:443")
	pub := cli.PresignGet("videos/42/cover_a1b2c3d4e5f6.webp", morning)
	if !strings.HasPrefix(pub, "https://cdn.example.com/upseek/videos/42/cover_a1b2c3d4e5f6.webp?") {
		t.Fatalf("public endpoint PresignGet did not strip default :443 port: %q", pub)
	}
	if got := normalizePresignHost("http", "s3.local:80"); got != "s3.local" {
		t.Fatalf("normalizePresignHost http:80 = %q", got)
	}
	if got := normalizePresignHost("https", "s3.local:8443"); got != "s3.local:8443" {
		t.Fatalf("normalizePresignHost https:8443 = %q", got)
	}
	if got := TmpCancelKey(10, 2); got != "tmp/cancel/10/2" {
		t.Fatalf("TmpCancelKey = %q", got)
	}
	if got := TmpAttemptPrefix(10, 2, 1); got != "tmp/10/2/1/" {
		t.Fatalf("TmpAttemptPrefix = %q", got)
	}
}
