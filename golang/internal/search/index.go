package search

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"upseek/internal/metrics"
)

// Meta carries the static filter dimensions stored next to the n-grams.
type Meta struct {
	CreatorID uint64
	Platform  string
	PubTS     int64
}

// DocumentID returns the canonical subtitle track document ID ("{videoID}:{track}").
func DocumentID(videoID uint64, track string) string {
	return fmt.Sprintf("%d:%s", videoID, track)
}

// MetaIndexName returns the versioned metadata index name shared with the Java control plane.
func MetaIndexName(normVersion int) string {
	return fmt.Sprintf("upseek_video_meta_v%d", normVersion)
}

// SubtitleIndexName returns the versioned subtitle track index name shared with the Java control plane.
func SubtitleIndexName(normVersion int) string {
	return fmt.Sprintf("upseek_subtitle_track_v%d", normVersion)
}

// IndexStore abstracts inverted-index storage and coarse recall so production
// talks to Elasticsearch 9.5 while unit tests can supply an in-memory stub.
type IndexStore interface {
	EnsureIndices(ctx context.Context) error
	Ping(ctx context.Context) error
	UpsertMeta(ctx context.Context, videoID uint64, parts []string, meta Meta) error
	BatchUpdateSubtitles(ctx context.Context, videoID uint64, docs []Doc, removeTracks []string, meta Meta) error
	DeleteVideo(ctx context.Context, videoID uint64) error
	DeleteSubtitleDocs(ctx context.Context, videoID uint64) error
	SubtitleTrackExists(ctx context.Context, videoID uint64, track string) (bool, error)
	RecallSubtitles(ctx context.Context, terms []string, limit int, f Filters) ([]string, error)
	RecallMeta(ctx context.Context, terms []string, limit int, f Filters) ([]uint64, error)
	BuildIDF(ctx context.Context, terms []string) IDFFunc
	MetaCount(ctx context.Context) (int64, error)
	SubtitleCount(ctx context.Context) (int64, error)
	ListMetaIDs(ctx context.Context, limit int) ([]string, error)
	DeleteMetaID(ctx context.Context, docID string) error
}

// ESIndex is a zero-dependency net/http Elasticsearch 9.5 client implementing
// IndexStore with schema-exact parity against Java's EsIndexService:
//   - upseek_video_meta_v{N}: static metadata + parts.{g1,mg2,mg3} (positions, gap=100)
//   - upseek_subtitle_track_v{N}: norm_seq.{g1,g2,g3} (index_options=freqs)
type ESIndex struct {
	baseURL       string
	username      string
	password      string
	metaIndex     string
	subtitleIndex string
	http          *http.Client

	mu    sync.Mutex
	ready bool
}

// NewESIndex creates an Elasticsearch 9.5 index client for the given normVersion.
func NewESIndex(baseURL, username, password string, normVersion int) *ESIndex {
	if normVersion <= 0 {
		normVersion = CurrentNormVersion
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 64
	transport.MaxIdleConnsPerHost = 32
	transport.IdleConnTimeout = 90 * time.Second
	return &ESIndex{
		baseURL:       strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		username:      username,
		password:      password,
		metaIndex:     MetaIndexName(normVersion),
		subtitleIndex: SubtitleIndexName(normVersion),
		http: &http.Client{
			Timeout:   30 * time.Second,
			Transport: transport,
		},
	}
}

// Close is a no-op retained for clean shutdown symmetry.
func (e *ESIndex) Close() error {
	e.http.CloseIdleConnections()
	return nil
}

// Ping checks Elasticsearch cluster health for /readyz.
func (e *ESIndex) Ping(ctx context.Context) error {
	code, body, err := e.do(ctx, http.MethodGet, "/_cluster/health", nil, "")
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("es health status %d: %s", code, truncateBody(body))
	}
	return nil
}

// EnsureIndices lazily creates upseek_video_meta_v{N} and upseek_subtitle_track_v{N}
// if absent, matching Java EsIndexService's exact settings and mappings.
func (e *ESIndex) EnsureIndices(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.ready {
		return nil
	}
	if err := e.ensureIndex(ctx, e.metaIndex, metaIndexMappingBody(maxMetaIDs)); err != nil {
		return err
	}
	if err := e.ensureIndex(ctx, e.subtitleIndex, subtitleIndexMappingBody()); err != nil {
		return err
	}
	e.ready = true
	return nil
}

func (e *ESIndex) ensureIndex(ctx context.Context, name string, mapping map[string]any) error {
	code, body, err := e.do(ctx, http.MethodHead, "/"+url.PathEscape(name), nil, "")
	if err != nil {
		return fmt.Errorf("es head index %s: %w", name, err)
	}
	if code == http.StatusOK {
		return nil
	}
	if code != http.StatusNotFound {
		return fmt.Errorf("es head index %s status %d: %s", name, code, truncateBody(body))
	}
	raw, err := json.Marshal(mapping)
	if err != nil {
		return err
	}
	code, body, err = e.do(ctx, http.MethodPut, "/"+url.PathEscape(name), raw, "application/json")
	if err != nil {
		return fmt.Errorf("es create index %s: %w", name, err)
	}
	if code >= 200 && code < 300 {
		return nil
	}
	if code == http.StatusBadRequest && strings.Contains(string(body), "resource_already_exists_exception") {
		return nil
	}
	return fmt.Errorf("es create index %s status %d: %s", name, code, truncateBody(body))
}

func ngramAnalysisSettings() map[string]any {
	return map[string]any{
		"tokenizer": map[string]any{
			"ng1": map[string]any{"type": "ngram", "min_gram": 1, "max_gram": 1},
			"ng2": map[string]any{"type": "ngram", "min_gram": 2, "max_gram": 2},
			"ng3": map[string]any{"type": "ngram", "min_gram": 3, "max_gram": 3},
		},
		"analyzer": map[string]any{
			"a_ng1": map[string]any{"type": "custom", "tokenizer": "ng1"},
			"a_ng2": map[string]any{"type": "custom", "tokenizer": "ng2"},
			"a_ng3": map[string]any{"type": "custom", "tokenizer": "ng3"},
		},
	}
}

func metaIndexMappingBody(maxWindow int) map[string]any {
	return map[string]any{
		"settings": map[string]any{
			"number_of_shards":   1,
			"number_of_replicas": 0,
			"max_result_window":  maxWindow,
			"analysis":           ngramAnalysisSettings(),
		},
		"mappings": map[string]any{
			"properties": map[string]any{
				"video_item_id": map[string]any{"type": "long"},
				"creator_id":    map[string]any{"type": "long"},
				"platform":      map[string]any{"type": "keyword"},
				"pub_ts":        map[string]any{"type": "long"},
				"parts": map[string]any{
					"type":                   "text",
					"index":                  false,
					"position_increment_gap": 100,
					"fields": map[string]any{
						"g1":  map[string]any{"type": "text", "analyzer": "a_ng1", "position_increment_gap": 100},
						"mg2": map[string]any{"type": "text", "analyzer": "a_ng2", "position_increment_gap": 100},
						"mg3": map[string]any{"type": "text", "analyzer": "a_ng3", "position_increment_gap": 100},
					},
				},
			},
		},
	}
}

func subtitleIndexMappingBody() map[string]any {
	return map[string]any{
		"settings": map[string]any{
			"number_of_shards":   1,
			"number_of_replicas": 0,
			"analysis":           ngramAnalysisSettings(),
		},
		"mappings": map[string]any{
			"properties": map[string]any{
				"video_item_id": map[string]any{"type": "long"},
				"track":         map[string]any{"type": "keyword"},
				"creator_id":    map[string]any{"type": "long"},
				"platform":      map[string]any{"type": "keyword"},
				"pub_ts":        map[string]any{"type": "long"},
				"norm_seq": map[string]any{
					"type":  "text",
					"index": false,
					"fields": map[string]any{
						"g1": map[string]any{"type": "text", "analyzer": "a_ng1", "index_options": "freqs"},
						"g2": map[string]any{"type": "text", "analyzer": "a_ng2", "index_options": "freqs"},
						"g3": map[string]any{"type": "text", "analyzer": "a_ng3", "index_options": "freqs"},
					},
				},
			},
		},
	}
}

// UpsertMeta writes one static video metadata document into upseek_video_meta_v{N}.
func (e *ESIndex) UpsertMeta(ctx context.Context, videoID uint64, parts []string, meta Meta) (err error) {
	start := time.Now()
	defer func() { metrics.ObserveES("upsert_meta", err, time.Since(start)) }()
	if err := e.EnsureIndices(ctx); err != nil {
		return err
	}
	if parts == nil {
		parts = []string{}
	}
	doc := map[string]any{
		"video_item_id": videoID,
		"creator_id":    meta.CreatorID,
		"platform":      meta.Platform,
		"pub_ts":        meta.PubTS,
		"parts":         parts,
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/%s/_doc/%d?refresh=true", url.PathEscape(e.metaIndex), videoID)
	code, body, err := e.do(ctx, http.MethodPut, path, raw, "application/json")
	if err != nil {
		return fmt.Errorf("es upsert meta %d: %w", videoID, err)
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("es upsert meta %d status %d: %s", videoID, code, truncateBody(body))
	}
	return nil
}

// BatchUpdateSubtitles atomically submits subtitle track upserts and deletes for
// one video in a single _bulk?refresh=true request.
func (e *ESIndex) BatchUpdateSubtitles(ctx context.Context, videoID uint64, docs []Doc, removeTracks []string, meta Meta) (err error) {
	if len(docs) == 0 && len(removeTracks) == 0 {
		return nil
	}
	start := time.Now()
	defer func() { metrics.ObserveES("batch_subtitles", err, time.Since(start)) }()
	if err := e.EnsureIndices(ctx); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, doc := range docs {
		action := map[string]any{
			"index": map[string]any{
				"_index": e.subtitleIndex,
				"_id":    DocumentID(doc.VideoItemID, doc.Track),
			},
		}
		payload := map[string]any{
			"video_item_id": doc.VideoItemID,
			"track":         doc.Track,
			"creator_id":    meta.CreatorID,
			"platform":      meta.Platform,
			"pub_ts":        meta.PubTS,
			"norm_seq":      doc.NormSeq,
		}
		if err := enc.Encode(action); err != nil {
			return err
		}
		if err := enc.Encode(payload); err != nil {
			return err
		}
	}
	for _, track := range removeTracks {
		action := map[string]any{
			"delete": map[string]any{
				"_index": e.subtitleIndex,
				"_id":    DocumentID(videoID, track),
			},
		}
		if err := enc.Encode(action); err != nil {
			return err
		}
	}
	return e.execBulk(ctx, buf.Bytes(), true)
}

// DeleteVideo removes the meta document and both subtitle track documents across
// both indices in a single _bulk?refresh=true round-trip.
func (e *ESIndex) DeleteVideo(ctx context.Context, videoID uint64) (err error) {
	start := time.Now()
	defer func() { metrics.ObserveES("delete_video", err, time.Since(start)) }()
	return e.bulkDeletes(ctx, []bulkDeleteOp{
		{index: e.metaIndex, id: strconv.FormatUint(videoID, 10)},
		{index: e.subtitleIndex, id: DocumentID(videoID, "cc")},
		{index: e.subtitleIndex, id: DocumentID(videoID, "asr")},
	})
}

// DeleteSubtitleDocs removes cc and asr track documents for videoID in a single _bulk call.
func (e *ESIndex) DeleteSubtitleDocs(ctx context.Context, videoID uint64) error {
	return e.bulkDeletes(ctx, []bulkDeleteOp{
		{index: e.subtitleIndex, id: DocumentID(videoID, "cc")},
		{index: e.subtitleIndex, id: DocumentID(videoID, "asr")},
	})
}

type bulkDeleteOp struct {
	index string
	id    string
}

func (e *ESIndex) bulkDeletes(ctx context.Context, ops []bulkDeleteOp) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, op := range ops {
		action := map[string]any{
			"delete": map[string]any{
				"_index": op.index,
				"_id":    op.id,
			},
		}
		if err := enc.Encode(action); err != nil {
			return err
		}
	}
	return e.execBulk(ctx, buf.Bytes(), true)
}

func (e *ESIndex) execBulk(ctx context.Context, ndjson []byte, ignore404Deletes bool) error {
	code, body, err := e.do(ctx, http.MethodPost, "/_bulk?refresh=true", ndjson, "application/x-ndjson")
	if err != nil {
		return fmt.Errorf("es bulk: %w", err)
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("es bulk status %d: %s", code, truncateBody(body))
	}
	var resp struct {
		Errors bool `json:"errors"`
		Items  []map[string]struct {
			Index  string `json:"_index"`
			ID     string `json:"_id"`
			Status int    `json:"status"`
			Error  *struct {
				Type   string `json:"type"`
				Reason string `json:"reason"`
			} `json:"error"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return fmt.Errorf("es bulk decode: %w", err)
	}
	if !resp.Errors {
		return nil
	}
	for _, entry := range resp.Items {
		for op, item := range entry {
			if item.Error == nil {
				continue
			}
			if ignore404Deletes && op == "delete" && item.Status == http.StatusNotFound {
				continue
			}
			return fmt.Errorf("es bulk %s %s/%s status=%d: %s (%s)", op, item.Index, item.ID, item.Status, item.Error.Reason, item.Error.Type)
		}
	}
	return nil
}

// SubtitleTrackExists checks whether a single subtitle document exists by ID.
func (e *ESIndex) SubtitleTrackExists(ctx context.Context, videoID uint64, track string) (bool, error) {
	if err := e.EnsureIndices(ctx); err != nil {
		return false, err
	}
	docID := DocumentID(videoID, track)
	path := fmt.Sprintf("/%s/_doc/%s", url.PathEscape(e.subtitleIndex), url.PathEscape(docID))
	code, body, err := e.do(ctx, http.MethodHead, path, nil, "")
	if err != nil {
		return false, fmt.Errorf("es head subtitle %s: %w", docID, err)
	}
	if code == http.StatusOK {
		return true, nil
	}
	if code == http.StatusNotFound {
		return false, nil
	}
	return false, fmt.Errorf("es head subtitle %s status %d: %s", docID, code, truncateBody(body))
}

// RecallSubtitles executes grouped per-term BM25 coarse recall on upseek_subtitle_track_v{N}.
func (e *ESIndex) RecallSubtitles(ctx context.Context, terms []string, limit int, f Filters) (_ []string, err error) {
	start := time.Now()
	defer func() { metrics.ObserveES("recall_subtitles", err, time.Since(start)) }()
	if err := e.EnsureIndices(ctx); err != nil {
		return nil, err
	}
	if f.VideoItemID != nil {
		var ids []string
		for _, t := range []string{"cc", "asr"} {
			if f.Track != "" && f.Track != t {
				continue
			}
			ok, err := e.SubtitleTrackExists(ctx, *f.VideoItemID, t)
			if err != nil {
				return nil, err
			}
			if ok {
				ids = append(ids, DocumentID(*f.VideoItemID, t))
			}
		}
		return ids, nil
	}

	seen := make(map[string]struct{}, len(terms))
	clauses := make([]map[string]any, 0, len(terms))
	for _, t := range terms {
		if t == "" {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		if q := buildESSubtitleTermQuery(t); q != nil {
			clauses = append(clauses, q)
		}
	}
	if len(clauses) == 0 {
		return nil, nil
	}

	boolQ := map[string]any{}
	if len(clauses) == 1 {
		boolQ["must"] = []any{clauses[0]}
	} else {
		boolQ["must"] = []any{map[string]any{
			"bool": map[string]any{
				"should":               clauses,
				"minimum_should_match": 1,
			},
		}}
	}
	if filters := buildESFilterClauses(f, true); len(filters) > 0 {
		boolQ["filter"] = filters
	}

	reqBody := map[string]any{
		"_source": false,
		"size":    limit,
		"query":   map[string]any{"bool": boolQ},
	}
	return e.searchIDs(ctx, e.subtitleIndex, reqBody)
}

// RecallMeta executes exact contiguous substring recall on upseek_video_meta_v{N}
// using term on parts.g1 and match_phrase on parts.mg2 / parts.mg3.
func (e *ESIndex) RecallMeta(ctx context.Context, terms []string, limit int, f Filters) (_ []uint64, err error) {
	if len(terms) == 0 {
		return nil, nil
	}
	start := time.Now()
	defer func() { metrics.ObserveES("recall_meta", err, time.Since(start)) }()
	if err := e.EnsureIndices(ctx); err != nil {
		return nil, err
	}
	must := make([]any, 0, len(terms))
	for _, t := range terms {
		r := []rune(t)
		switch len(r) {
		case 0:
			continue
		case 1:
			must = append(must, map[string]any{
				"term": map[string]any{"parts.g1": string(r[0])},
			})
		case 2:
			must = append(must, map[string]any{
				"match_phrase": map[string]any{"parts.mg2": t},
			})
		default:
			must = append(must, map[string]any{
				"match_phrase": map[string]any{"parts.mg3": t},
			})
		}
	}
	if len(must) == 0 {
		return nil, nil
	}

	boolQ := map[string]any{"must": must}
	if filters := buildESFilterClauses(f, false); len(filters) > 0 {
		boolQ["filter"] = filters
	}
	reqBody := map[string]any{
		"_source": false,
		"size":    limit,
		"query":   map[string]any{"bool": boolQ},
	}
	rawIDs, err := e.searchIDs(ctx, e.metaIndex, reqBody)
	if err != nil {
		return nil, err
	}
	out := make([]uint64, 0, len(rawIDs))
	for _, s := range rawIDs {
		if id, err := strconv.ParseUint(s, 10, 64); err == nil {
			out = append(out, id)
		}
	}
	return out, nil
}

// BuildIDF fetches exact document frequencies for every unique 1..3-gram of terms
// from upseek_subtitle_track_v{N} in a single ES filters aggregation round-trip.
func (e *ESIndex) BuildIDF(ctx context.Context, terms []string) IDFFunc {
	if len(terms) == 0 {
		return func(string, int) float64 { return 1 }
	}
	gramFilters := make(map[string]any, len(terms)*6)
	for _, term := range terms {
		if term == "" {
			continue
		}
		r := []rune(term)
		for n := 1; n <= 3; n++ {
			field := fmt.Sprintf("norm_seq.g%d", n)
			for i := 0; i+n <= len(r); i++ {
				g := string(r[i : i+n])
				bucketKey := fmt.Sprintf("%d:%s", n, g)
				if _, exists := gramFilters[bucketKey]; !exists {
					gramFilters[bucketKey] = map[string]any{
						"term": map[string]any{field: g},
					}
				}
			}
		}
	}
	if len(gramFilters) == 0 {
		return func(string, int) float64 { return 1 }
	}
	if err := e.EnsureIndices(ctx); err != nil {
		slog.Debug("es idf ensure indices failed, using constant floor", "err", err)
		return constantIDFFloor
	}

	reqBody := map[string]any{
		"size":             0,
		"track_total_hits": true,
		"aggs": map[string]any{
			"df": map[string]any{
				"filters": map[string]any{
					"filters": gramFilters,
				},
			},
		},
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return constantIDFFloor
	}
	start := time.Now()
	code, body, err := e.do(ctx, http.MethodPost, "/"+url.PathEscape(e.subtitleIndex)+"/_search", raw, "application/json")
	if err != nil || code < 200 || code >= 300 {
		if err == nil {
			err = fmt.Errorf("es idf status %d", code)
		}
		metrics.ObserveES("build_idf", err, time.Since(start))
		slog.Debug("es idf lookup failed, falling back to constant floor", "status", code, "err", err)
		return constantIDFFloor
	}
	metrics.ObserveES("build_idf", nil, time.Since(start))

	var resp struct {
		Hits struct {
			Total struct {
				Value int64 `json:"value"`
			} `json:"total"`
		} `json:"hits"`
		Aggregations struct {
			DF struct {
				Buckets map[string]struct {
					DocCount int64 `json:"doc_count"`
				} `json:"buckets"`
			} `json:"df"`
		} `json:"aggregations"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		slog.Debug("es idf decode failed, falling back to constant floor", "err", err)
		return constantIDFFloor
	}

	totalDocs := resp.Hits.Total.Value
	dfMap := make(map[string]int64, len(resp.Aggregations.DF.Buckets))
	for k, b := range resp.Aggregations.DF.Buckets {
		dfMap[k] = b.DocCount
	}
	return func(gram string, n int) float64 {
		if n < 1 || n > 3 {
			return 0
		}
		df := dfMap[fmt.Sprintf("%d:%s", n, gram)]
		return math.Log(1 + float64(totalDocs+1)/(float64(df)+1))
	}
}

func constantIDFFloor(string, int) float64 {
	return math.Log(2)
}

// MetaCount returns total document count in upseek_video_meta_v{N}.
func (e *ESIndex) MetaCount(ctx context.Context) (int64, error) {
	return e.indexCount(ctx, e.metaIndex)
}

// SubtitleCount returns total document count in upseek_subtitle_track_v{N}.
func (e *ESIndex) SubtitleCount(ctx context.Context) (int64, error) {
	return e.indexCount(ctx, e.subtitleIndex)
}

func (e *ESIndex) indexCount(ctx context.Context, name string) (int64, error) {
	if err := e.EnsureIndices(ctx); err != nil {
		return 0, err
	}
	code, body, err := e.do(ctx, http.MethodGet, "/"+url.PathEscape(name)+"/_count", nil, "")
	if err != nil {
		return 0, fmt.Errorf("es count %s: %w", name, err)
	}
	if code < 200 || code >= 300 {
		return 0, fmt.Errorf("es count %s status %d: %s", name, code, truncateBody(body))
	}
	var resp struct {
		Count int64 `json:"count"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return 0, fmt.Errorf("es count %s decode: %w", name, err)
	}
	return resp.Count, nil
}

// ListMetaIDs returns existing document IDs in upseek_video_meta_v{N} for ghost purging during SyncMeta.
func (e *ESIndex) ListMetaIDs(ctx context.Context, limit int) ([]string, error) {
	if err := e.EnsureIndices(ctx); err != nil {
		return nil, err
	}
	reqBody := map[string]any{
		"_source": false,
		"size":    limit,
		"query":   map[string]any{"match_all": map[string]any{}},
	}
	return e.searchIDs(ctx, e.metaIndex, reqBody)
}

// DeleteMetaID deletes an arbitrary document ID from upseek_video_meta_v{N} (ignoring 404).
func (e *ESIndex) DeleteMetaID(ctx context.Context, docID string) error {
	path := fmt.Sprintf("/%s/_doc/%s?refresh=true", url.PathEscape(e.metaIndex), url.PathEscape(docID))
	code, body, err := e.do(ctx, http.MethodDelete, path, nil, "")
	if err != nil {
		return fmt.Errorf("es delete meta %s: %w", docID, err)
	}
	if code == http.StatusNotFound || (code >= 200 && code < 300) {
		return nil
	}
	return fmt.Errorf("es delete meta %s status %d: %s", docID, code, truncateBody(body))
}

func (e *ESIndex) searchIDs(ctx context.Context, indexName string, reqBody map[string]any) ([]string, error) {
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}
	code, body, err := e.do(ctx, http.MethodPost, "/"+url.PathEscape(indexName)+"/_search", raw, "application/json")
	if err != nil {
		return nil, fmt.Errorf("es search %s: %w", indexName, err)
	}
	if code < 200 || code >= 300 {
		return nil, fmt.Errorf("es search %s status %d: %s", indexName, code, truncateBody(body))
	}
	var resp struct {
		Hits struct {
			Hits []struct {
				ID string `json:"_id"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("es search %s decode: %w", indexName, err)
	}
	out := make([]string, 0, len(resp.Hits.Hits))
	for _, h := range resp.Hits.Hits {
		if h.ID != "" {
			out = append(out, h.ID)
		}
	}
	return out, nil
}

func buildESSubtitleTermQuery(t string) map[string]any {
	r := []rune(t)
	switch len(r) {
	case 0:
		return nil
	case 1:
		return map[string]any{
			"term": map[string]any{"norm_seq.g1": map[string]any{"value": t, "boost": 1.0}},
		}
	case 2:
		return map[string]any{
			"term": map[string]any{"norm_seq.g2": map[string]any{"value": t, "boost": 2.0}},
		}
	default:
		g3Seen := make(map[string]struct{}, len(r)-2)
		g3List := make([]string, 0, len(r)-2)
		for i := 0; i+3 <= len(r); i++ {
			g := string(r[i : i+3])
			if _, dup := g3Seen[g]; !dup {
				g3Seen[g] = struct{}{}
				g3List = append(g3List, g)
			}
		}
		g3Boost := 2.5 / float64(len(g3List))
		g3Qs := make([]any, 0, len(g3List))
		for _, g := range g3List {
			g3Qs = append(g3Qs, map[string]any{
				"term": map[string]any{"norm_seq.g3": map[string]any{"value": g, "boost": g3Boost}},
			})
		}
		var fullQ any
		if len(g3Qs) == 1 {
			fullQ = g3Qs[0]
		} else {
			fullQ = map[string]any{"bool": map[string]any{"must": g3Qs}}
		}

		g2Seen := make(map[string]struct{}, len(r)-1)
		g2List := make([]string, 0, len(r)-1)
		for i := 0; i+2 <= len(r); i++ {
			g := string(r[i : i+2])
			if _, dup := g2Seen[g]; !dup {
				g2Seen[g] = struct{}{}
				g2List = append(g2List, g)
			}
		}
		g2Boost := 1.0 / float64(len(g2List))
		g2Qs := make([]any, 0, len(g2List))
		for _, g := range g2List {
			g2Qs = append(g2Qs, map[string]any{
				"term": map[string]any{"norm_seq.g2": map[string]any{"value": g, "boost": g2Boost}},
			})
		}
		fallbackQ := map[string]any{
			"bool": map[string]any{
				"should":               g2Qs,
				"minimum_should_match": 1,
			},
		}
		return map[string]any{
			"bool": map[string]any{
				"should":               []any{fullQ, fallbackQ},
				"minimum_should_match": 1,
			},
		}
	}
}

func buildESFilterClauses(f Filters, includeTrack bool) []any {
	var out []any
	if includeTrack && f.Track != "" {
		out = append(out, map[string]any{"term": map[string]any{"track": f.Track}})
	}
	if f.Platform != "" {
		out = append(out, map[string]any{"term": map[string]any{"platform": f.Platform}})
	}
	if f.CreatorID != nil {
		out = append(out, map[string]any{"term": map[string]any{"creator_id": *f.CreatorID}})
	}
	if f.FromUnix != nil || f.ToUnix != nil {
		rng := map[string]any{}
		if f.FromUnix != nil {
			rng["gte"] = *f.FromUnix
		}
		if f.ToUnix != nil {
			rng["lte"] = *f.ToUnix
		}
		out = append(out, map[string]any{"range": map[string]any{"pub_ts": rng}})
	}
	return out
}

func (e *ESIndex) do(ctx context.Context, method, path string, body []byte, contentType string) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, e.baseURL+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if e.username != "" || e.password != "" {
		req.SetBasicAuth(e.username, e.password)
	}
	resp, err := e.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, raw, nil
}

func truncateBody(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 300 {
		return s[:300] + "..."
	}
	return s
}
