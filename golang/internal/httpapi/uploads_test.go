package httpapi

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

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

func TestMissingPartsCalculation(t *testing.T) {
	have := []types.Part{
		{PartNumber: aws.Int32(1)},
		{PartNumber: aws.Int32(3)},
	}
	got := missingParts(20<<20, 8<<20, have)
	if len(got) != 1 || got[0] != 2 {
		t.Fatalf("missingParts = %v, want [2]", got)
	}
}

func TestFetchAndDemuxDAGNodes(t *testing.T) {
	s := &Server{}
	fetchNodes := s.fetchDAGNodes(context.Background(), map[string]any{"platform": "bilibili"})
	if len(fetchNodes) != 3 || fetchNodes[0].Type != tasks.TypeFetch || fetchNodes[0].Payload == nil {
		t.Fatalf("unexpected fetchDAGNodes: %+v", fetchNodes)
	}
	demuxNodes := s.demuxDAGNodes(context.Background())
	if len(demuxNodes) != 3 || demuxNodes[0].Type != tasks.TypeDemux || demuxNodes[0].Payload != nil {
		t.Fatalf("unexpected demuxDAGNodes: %+v", demuxNodes)
	}
}

func TestNewExternalIDDeterministicOnSourceURLAndUniqueWithout(t *testing.T) {
	a := newExternalID("https://example.com/talk.mp4")
	b := newExternalID("https://example.com/talk.mp4")
	if a != b || !strings.HasPrefix(a, "url_") {
		t.Fatalf("source_url external_id mismatch: %q vs %q", a, b)
	}
	u1 := newExternalID("")
	u2 := newExternalID("")
	if u1 == u2 || !strings.HasPrefix(u1, "up_") {
		t.Fatalf("local upload external_id must be unique up_<uuid>: %q vs %q", u1, u2)
	}
}

func TestUploadSessionBoundsConstants(t *testing.T) {
	if maxUploadTotalSize != 32<<30 {
		t.Fatalf("maxUploadTotalSize = %d, want 32 GiB", maxUploadTotalSize)
	}
	if uploadCASGrace <= uploadSessionTTL {
		t.Fatalf("uploadCASGrace (%s) must exceed uploadSessionTTL (%s)", uploadCASGrace, uploadSessionTTL)
	}
}
