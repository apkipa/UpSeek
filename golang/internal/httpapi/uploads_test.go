package httpapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"upseek/internal/blob"
	"upseek/internal/extractor"
	"upseek/internal/objgc"
	"upseek/internal/tasks"
)

func TestIsValidUploadSessionID(t *testing.T) {
	valid := []string{
		"u_550e8400-e29b-41d4-a716-446655440000",
		"u_abc_123",
	}
	for _, id := range valid {
		if !isValidUploadSessionID(id) {
			t.Fatalf("expected %q to be valid", id)
		}
	}
	invalid := []string{
		"",
		"u_",
		"u_a",
		"x_550e8400",
		"u_../escape",
		"u_space here",
		"u_" + strings.Repeat("a", 90),
	}
	for _, id := range invalid {
		if isValidUploadSessionID(id) {
			t.Fatalf("expected %q to be invalid", id)
		}
	}
}

func TestMissingPartsAndPresignedPartURLs(t *testing.T) {
	have := []types.Part{
		{PartNumber: aws.Int32(1), Size: aws.Int64(8 << 20), ETag: aws.String(`"e1"`)},
		{PartNumber: aws.Int32(2), Size: aws.Int64(4 << 20), ETag: aws.String(`"trunc"`)}, // wrong size -> must be re-uploaded
		{PartNumber: aws.Int32(3), Size: aws.Int64(4 << 20), ETag: aws.String(`"e3"`)},
	}
	got := missingParts(20<<20, 8<<20, have)
	if len(got) != 1 || got[0] != 2 {
		t.Fatalf("missingParts = %v, want [2]", got)
	}
	if _, _, ok := validateCompletedParts(20<<20, 8<<20, have); ok {
		t.Fatal("validateCompletedParts accepted truncated part 2")
	}
	have[1].Size = aws.Int64(8 << 20)
	completed, gotBytes, ok := validateCompletedParts(20<<20, 8<<20, have)
	if !ok || gotBytes != 20<<20 || len(completed) != 3 || aws.ToString(completed[1].ETag) != `"trunc"` {
		t.Fatalf("validateCompletedParts = (%+v, %d, %v)", completed, gotBytes, ok)
	}

	bl, err := blob.New("http://127.0.0.1:8333", "us-east-1", "ak", "sk", "upseek")
	if err != nil {
		t.Fatalf("blob.New: %v", err)
	}
	s := &Server{blob: bl}
	urls := s.signPartURLs("uploads/test-uuid.mp4", "upload-123", 20<<20, 8<<20, []int{1, 2, 3}, time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC))
	if len(urls) != 3 {
		t.Fatalf("len(urls) = %d, want 3", len(urls))
	}
	if !strings.HasPrefix(urls[1], "/upseek/uploads/test-uuid.mp4?") || !strings.Contains(urls[1], "partNumber=1") || !strings.Contains(urls[1], "content-length") {
		t.Fatalf("unexpected part 1 url: %q", urls[1])
	}
	if !strings.Contains(urls[2], "partNumber=2") || !strings.Contains(urls[2], "uploadId=upload-123") {
		t.Fatalf("unexpected part 2 url: %q", urls[2])
	}

	// Batch cap: signing 300 missing parts caps response at maxPresignBatch (128).
	many := make([]int, 300)
	for i := range many {
		many[i] = i + 1
	}
	capped := s.signPartURLs("uploads/big.mp4", "upload-big", 300*(8<<20), 8<<20, many, time.Now())
	if len(capped) != maxPresignBatch {
		t.Fatalf("len(capped) = %d, want %d", len(capped), maxPresignBatch)
	}

	// Non-sliding 20h max lifetime cap (< S3 24h abort-multipart lifecycle).
	t0 := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	if rem := sessionRemainingTTL(t0.Unix(), t0.Add(19*time.Hour)); rem != 1*time.Hour {
		t.Fatalf("sessionRemainingTTL(19h) = %v, want 1h", rem)
	}
	if rem := sessionRemainingTTL(t0.Unix(), t0.Add(21*time.Hour)); rem != 0 {
		t.Fatalf("sessionRemainingTTL(21h) = %v, want 0", rem)
	}
}

func TestFetchAndDemuxDAGNodes(t *testing.T) {
	s := &Server{}
	fetchNodes := s.fetchDAGNodes(context.Background(), map[string]any{"platform": "bilibili"})
	if len(fetchNodes) != 4 || fetchNodes[0].Type != tasks.TypeFetch || fetchNodes[0].Payload == nil || fetchNodes[2].Type != tasks.TypeSprite {
		t.Fatalf("unexpected fetchDAGNodes: %+v", fetchNodes)
	}
	demuxNodes := s.demuxDAGNodes(context.Background())
	if len(demuxNodes) != 4 || demuxNodes[0].Type != tasks.TypeDemux || demuxNodes[0].Payload != nil || demuxNodes[2].Type != tasks.TypeSprite {
		t.Fatalf("unexpected demuxDAGNodes: %+v", demuxNodes)
	}
}

func TestAnalyzeUploadSourceURLOfflineWithoutNetwork(t *testing.T) {
	reg := extractor.NewRegistry([]extractor.Extractor{
		extractor.NewBilibili(""),
		extractor.NewYouTube("nonexistent-yt-dlp-binary"),
	}, nil)

	cases := []struct {
		name        string
		platform    string
		rawURL      string
		wantURL     string
		wantKey     string
		wantErrCode string
	}{
		{"empty source_url", "bilibili", "", "", "", ""},
		{"bili BV with tracking", "bilibili", "https://www.bilibili.com/video/BV17x411w7KC?p=2&spm_id_from=333", "https://www.bilibili.com/video/BV17x411w7KC?p=2", "BV17x411w7KC", ""},
		{"bili av converted offline", "bilibili", "https://www.bilibili.com/video/av170001?p=3", "https://www.bilibili.com/video/BV17x411w7KC?p=3", "BV17x411w7KC", ""},
		{"bili space rejected as non-video", "bilibili", "https://space.bilibili.com/12345", "", "", "invalid_url"},
		{"youtube short url offline", "youtube", "https://youtu.be/jNQXAC9IVRw?si=abc", "https://www.youtube.com/watch?v=jNQXAC9IVRw", "jNQXAC9IVRw", ""},
		{"platform mismatch yt on bili", "bilibili", "https://youtu.be/jNQXAC9IVRw", "", "", "platform_mismatch"},
		{"platform mismatch generic on bili", "bilibili", "https://example.com/talk.mp4", "", "", "platform_mismatch"},
		{"other creator generic url", "other", "https://example.com/talk.mp4", "https://example.com/talk.mp4", "", ""},
		{"other creator bili url", "other", "https://www.bilibili.com/video/BV17x411w7KC", "https://www.bilibili.com/video/BV17x411w7KC", "BV17x411w7KC", ""},
		{"unsafe scheme rejected", "other", "javascript:alert(1)", "", "", "invalid_url"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotURL, gotKey, _, gotErr := analyzeUploadSourceURL(reg, tc.platform, tc.rawURL)
			if gotErr != tc.wantErrCode || gotURL != tc.wantURL || gotKey != tc.wantKey {
				t.Fatalf("analyzeUploadSourceURL(%q, %q) = (%q, %q, %q), want (%q, %q, %q)",
					tc.platform, tc.rawURL, gotURL, gotKey, gotErr, tc.wantURL, tc.wantKey, tc.wantErrCode)
			}
		})
	}
}

func TestUploadSessionBoundsConstants(t *testing.T) {
	if maxUploadTotalSize != 32<<30 {
		t.Fatalf("maxUploadTotalSize = %d, want 32 GiB", maxUploadTotalSize)
	}
	if objgc.StageGrace <= uploadSessionTTL {
		t.Fatalf("objgc.StageGrace (%s) must exceed uploadSessionTTL (%s)", objgc.StageGrace, uploadSessionTTL)
	}
}
