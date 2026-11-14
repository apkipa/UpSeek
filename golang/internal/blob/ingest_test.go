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

func TestCASKeyAndSHA256Validation(t *testing.T) {
	h := SHA256Bytes([]byte("hello cas"))
	if !IsValidSHA256Hex(h) {
		t.Fatalf("SHA256Bytes invalid hex: %q", h)
	}
	norm, ok := NormalizeSHA256Hex("  " + strings.ToUpper(h) + " ")
	if !ok || norm != h {
		t.Fatalf("NormalizeSHA256Hex = (%q, %v), want (%q, true)", norm, ok, h)
	}
	if _, ok := NormalizeSHA256Hex("not-a-hash"); ok {
		t.Fatal("accepted invalid hash")
	}
	if got := CASKey(h); got != "blobs/"+h[:2]+"/"+h {
		t.Fatalf("CASKey = %q", got)
	}
}
