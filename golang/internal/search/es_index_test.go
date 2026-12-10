package search

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestESIndexEnsureIndicesMappingsAndVersionedNames(t *testing.T) {
	if got := MetaIndexName(CurrentNormVersion); got != "upseek_video_meta_v2" {
		t.Fatalf("MetaIndexName = %q, want upseek_video_meta_v2", got)
	}
	if got := SubtitleIndexName(CurrentNormVersion); got != "upseek_subtitle_track_v2" {
		t.Fatalf("SubtitleIndexName = %q, want upseek_subtitle_track_v2", got)
	}

	created := make(map[string]map[string]any)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodHead:
			w.WriteHeader(http.StatusNotFound)
		case http.MethodPut:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode PUT %s: %v", r.URL.Path, err)
			}
			created[strings.TrimPrefix(r.URL.Path, "/")] = body
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"acknowledged":true}`))
		default:
			t.Fatalf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	es := NewESIndex(srv.URL, "", "", CurrentNormVersion)
	if err := es.EnsureIndices(context.Background()); err != nil {
		t.Fatalf("EnsureIndices: %v", err)
	}
	// Second call must be memoized (no extra HTTP traffic).
	if err := es.EnsureIndices(context.Background()); err != nil {
		t.Fatalf("EnsureIndices second call: %v", err)
	}

	metaBody, ok := created["upseek_video_meta_v2"]
	if !ok {
		t.Fatalf("missing meta index creation, got keys: %v", created)
	}
	metaSettings := metaBody["settings"].(map[string]any)
	if int(metaSettings["max_result_window"].(float64)) != maxMetaIDs {
		t.Fatalf("max_result_window = %v, want %d", metaSettings["max_result_window"], maxMetaIDs)
	}

	subBody, ok := created["upseek_subtitle_track_v2"]
	if !ok {
		t.Fatalf("missing subtitle index creation, got keys: %v", created)
	}
	subProps := subBody["mappings"].(map[string]any)["properties"].(map[string]any)
	normFields := subProps["norm_seq"].(map[string]any)["fields"].(map[string]any)
	for _, g := range []string{"g1", "g2", "g3"} {
		f := normFields[g].(map[string]any)
		if f["index_options"] != "freqs" {
			t.Fatalf("norm_seq.%s index_options = %v, want freqs", g, f["index_options"])
		}
	}
}

func TestESIndexSingleBulkDeleteAndBatchSubtitles(t *testing.T) {
	var bulkPayloads []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead:
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/_bulk":
			if r.URL.Query().Get("refresh") != "true" {
				t.Fatalf("expected refresh=true on _bulk, got %q", r.URL.RawQuery)
			}
			raw, _ := io.ReadAll(r.Body)
			bulkPayloads = append(bulkPayloads, string(raw))
			w.WriteHeader(http.StatusOK)
			// Return a 404 delete item to ensure it is cleanly ignored.
			_, _ = w.Write([]byte(`{"errors":true,"items":[{"delete":{"_index":"upseek_subtitle_track_v2","_id":"42:cc","status":404,"error":{"type":"not_found","reason":"not found"}}}]}`))
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL.String())
		}
	}))
	defer srv.Close()

	es := NewESIndex(srv.URL, "user", "pass", CurrentNormVersion)
	ctx := context.Background()

	if err := es.DeleteVideo(ctx, 42); err != nil {
		t.Fatalf("DeleteVideo: %v", err)
	}
	if len(bulkPayloads) != 1 {
		t.Fatalf("expected 1 bulk call, got %d", len(bulkPayloads))
	}
	lines := strings.Split(strings.TrimSpace(bulkPayloads[0]), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 delete lines in cross-index bulk, got %d: %s", len(lines), bulkPayloads[0])
	}
	if !strings.Contains(lines[0], `"_index":"upseek_video_meta_v2"`) || !strings.Contains(lines[0], `"_id":"42"`) {
		t.Fatalf("unexpected meta delete line: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"_id":"42:cc"`) || !strings.Contains(lines[2], `"_id":"42:asr"`) {
		t.Fatalf("unexpected subtitle delete lines: %s | %s", lines[1], lines[2])
	}

	if err := es.BatchUpdateSubtitles(ctx, 42, []Doc{{VideoItemID: 42, Track: "asr", NormSeq: "你好世界"}}, []string{"cc"}, Meta{CreatorID: 7, Platform: "bilibili", PubTS: 100}); err != nil {
		t.Fatalf("BatchUpdateSubtitles: %v", err)
	}
	if len(bulkPayloads) != 2 {
		t.Fatalf("expected 2 bulk calls, got %d", len(bulkPayloads))
	}
	if !strings.Contains(bulkPayloads[1], `"norm_seq":"你好世界"`) || !strings.Contains(bulkPayloads[1], `"_id":"42:cc"`) {
		t.Fatalf("unexpected subtitle batch payload: %s", bulkPayloads[1])
	}
}

func TestESIndexBuildIDFAndRecallDSL(t *testing.T) {
	var seenSearchBodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/_cluster/health" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"green"}`))
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/_search") {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenSearchBodies = append(seenSearchBodies, body)
			w.WriteHeader(http.StatusOK)
			if _, isAgg := body["aggs"]; isAgg {
				_, _ = w.Write([]byte(`{
					"hits":{"total":{"value":100}},
					"aggregations":{"df":{"buckets":{"2:视频":{"doc_count":99},"3:红黑树":{"doc_count":1}}}}
				}`))
				return
			}
			if strings.Contains(r.URL.Path, "upseek_video_meta_v2") {
				_, _ = w.Write([]byte(`{"hits":{"hits":[{"_id":"101"}]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"hits":{"hits":[{"_id":"999:asr"}]}}`))
			return
		}
		t.Fatalf("unexpected %s %s", r.Method, r.URL.String())
	}))
	defer srv.Close()

	es := NewESIndex(srv.URL, "", "", CurrentNormVersion)
	ctx := context.Background()

	if err := es.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	idf := es.BuildIDF(ctx, []string{"红黑树", "视频"})
	rare := idf("红黑树", 3)
	common := idf("视频", 2)
	wantRare := math.Log(1 + 101.0/2.0)
	wantCommon := math.Log(1 + 101.0/100.0)
	if math.Abs(rare-wantRare) > 1e-9 || math.Abs(common-wantCommon) > 1e-9 {
		t.Fatalf("idf mismatch rare=%v(want %v) common=%v(want %v)", rare, wantRare, common, wantCommon)
	}
	if rare <= common {
		t.Fatalf("expected rare IDF > common IDF: %v <= %v", rare, common)
	}

	cid := uint64(3)
	subIDs, err := es.RecallSubtitles(ctx, []string{"rust", "异步编程"}, 10, Filters{CreatorID: &cid, Platform: "bilibili", Track: "asr"})
	if err != nil || len(subIDs) != 1 || subIDs[0] != "999:asr" {
		t.Fatalf("RecallSubtitles = (%v, %v)", subIDs, err)
	}

	metaIDs, err := es.RecallMeta(ctx, []string{"a", "测试", "红黑树"}, 100, Filters{Platform: "bilibili"})
	if err != nil || len(metaIDs) != 1 || metaIDs[0] != 101 {
		t.Fatalf("RecallMeta = (%v, %v)", metaIDs, err)
	}

	// Verify meta query uses parts.g1 (term), parts.mg2 (match_phrase), parts.mg3 (match_phrase).
	metaQueryJSON, _ := json.Marshal(seenSearchBodies[len(seenSearchBodies)-1])
	s := string(metaQueryJSON)
	for _, want := range []string{`"parts.g1":"a"`, `"parts.mg2":"测试"`, `"parts.mg3":"红黑树"`} {
		if !strings.Contains(s, want) {
			t.Fatalf("meta search DSL missing %s: %s", want, s)
		}
	}
}
