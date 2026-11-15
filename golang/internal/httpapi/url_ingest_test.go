package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"

	"upseek/internal/auth"
	"upseek/internal/extractor"
	"upseek/internal/subtitle"
)

type stubPreviewExtractor struct {
	items []extractor.PreviewItem
}

func (s stubPreviewExtractor) Platform() string             { return "bilibili" }
func (s stubPreviewExtractor) Match(raw string) bool        { return true }
func (s stubPreviewExtractor) SearchTokens(string) []string { return nil }
func (s stubPreviewExtractor) RenderURL(u string, _ int) string {
	return u
}
func (s stubPreviewExtractor) Analyze(raw string) (extractor.IDs, error) {
	return extractor.IDs{Platform: "bilibili", ExternalID: "BV1xx", CanonicalURL: raw, RawURL: raw}, nil
}
func (s stubPreviewExtractor) Meta(context.Context, extractor.IDs) (extractor.Meta, error) {
	return extractor.Meta{}, nil
}
func (s stubPreviewExtractor) Streams(context.Context, extractor.IDs) (extractor.Streams, error) {
	return extractor.Streams{}, nil
}
func (s stubPreviewExtractor) Subtitles(context.Context, extractor.IDs) ([]subtitle.Segment, extractor.CCState, error) {
	return nil, extractor.CCAbsent, nil
}
func (s stubPreviewExtractor) Preview(context.Context, string, int) ([]extractor.PreviewItem, error) {
	return s.items, nil
}

func TestCreateVideoBatchValidation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := &Server{}

	t.Run("rejects non-url mode", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/videos", bytes.NewBufferString(`{"mode":"file"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		srv.createVideo(c)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if out["error"] != "use_uploads_endpoint" {
			t.Fatalf("error = %v, want use_uploads_endpoint", out["error"])
		}
	})

	t.Run("rejects batch exceeding previewLimit", func(t *testing.T) {
		items := make([]createVideoURLItem, previewLimit+1)
		for i := range items {
			items[i] = createVideoURLItem{SourceURL: "https://www.bilibili.com/video/BV1GJ411x7h7"}
		}
		raw, _ := json.Marshal(createVideoRequest{Mode: "url", Items: items})
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/videos", bytes.NewReader(raw))
		c.Request.Header.Set("Content-Type", "application/json")
		srv.createVideo(c)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", w.Code)
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		if out["error"] != "too_many_items" {
			t.Fatalf("error = %v, want too_many_items", out["error"])
		}
	})

	t.Run("returns per-item structured errors in batch without aborting batch response", func(t *testing.T) {
		raw := `{"mode":"url","items":[{"source_url":""},{"source_url":"https://example.com/nope"}]}`
		srvWithExt := &Server{
			extractors: extractor.NewRegistry([]extractor.Extractor{extractor.NewBilibili("")}, nil),
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set("session", auth.Session{UserID: 1, Role: "MEMBER"})
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/videos", bytes.NewBufferString(raw))
		c.Request.Header.Set("Content-Type", "application/json")
		srvWithExt.createVideo(c)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", w.Code)
		}
		var out struct {
			Created int                  `json:"created"`
			Failed  int                  `json:"failed"`
			Results []batchURLItemResult `json:"results"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if out.Created != 0 || out.Failed != 2 || len(out.Results) != 2 {
			t.Fatalf("unexpected batch output: %+v", out)
		}
		if out.Results[0].Error != "source_url_required" || out.Results[1].Error != "unsupported_platform" {
			t.Fatalf("unexpected item errors: %+v", out.Results)
		}
	})
}

func TestPreviewExtractIncludesCreatorSummary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := stubPreviewExtractor{
		items: []extractor.PreviewItem{{
			SourceURL:     "https://www.bilibili.com/video/BV1GJ411x7h7?p=1",
			SourceKey:     "BV1GJ411x7h7:123",
			Title:         "Demo",
			PartTitle:     "P1",
			DurationSec:   95,
			OwnerName:     "测试UP主",
			OwnerUID:      "998877",
			OwnerSpaceURL: "https://space.bilibili.com/998877",
		}},
	}
	srv := &Server{
		extractors: extractor.NewRegistry([]extractor.Extractor{stub}, nil),
	}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/extract/preview", bytes.NewBufferString(`{"url":"https://www.bilibili.com/video/BV1GJ411x7h7"}`))
	c.Request.Header.Set("Content-Type", "application/json")
	srv.previewExtract(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	var out struct {
		Platform string              `json:"platform"`
		Creator  *previewCreatorView `json:"creator"`
		Items    []previewItemView   `json:"items"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Creator == nil || out.Creator.Name != "测试UP主" || out.Creator.PlatformUID != "998877" {
		t.Fatalf("unexpected creator summary: %+v", out.Creator)
	}
	if len(out.Items) != 1 || out.Items[0].OwnerName != "测试UP主" {
		t.Fatalf("unexpected preview items: %+v", out.Items)
	}
}
