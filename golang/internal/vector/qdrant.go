package vector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// Client talks to Qdrant's REST API. The collection name encodes the vector
// space, so different embedding models never share points.
type Client struct {
	base   string
	apiKey string
	hc     *http.Client
}

func New(base string, apiKeys ...string) *Client {
	var apiKey string
	if len(apiKeys) > 0 {
		apiKey = apiKeys[0]
	}
	return &Client{base: base, apiKey: apiKey, hc: &http.Client{Timeout: 60 * time.Second}}
}

// Point and ScoredPoint carry the payload as raw JSON: each collection has its
// own schema, so the vector client has no business decoding it into a map first
// and forcing every caller to re-assert types afterwards.
type Point struct {
	ID      string    `json:"id"`
	Vector  []float32 `json:"vector"`
	Payload any       `json:"payload"`
}

type ScoredPoint struct {
	ID      string          `json:"id"`
	Score   float64         `json:"score"`
	Payload json.RawMessage `json:"payload"`
}

type Filter struct {
	Must    []Condition `json:"must,omitempty"`
	MustNot []Condition `json:"must_not,omitempty"`
}

type Condition struct {
	Key   string `json:"key"`
	Match *Match `json:"match,omitempty"`
	Range *Range `json:"range,omitempty"`
}

type Match struct {
	Value any `json:"value"`
}

// Range is Qdrant's numeric interval condition, used for pub_ts filtering.
type Range struct {
	Gte *int64 `json:"gte,omitempty"`
	Lte *int64 `json:"lte,omitempty"`
}

func Eq(key string, value any) Condition {
	return Condition{Key: key, Match: &Match{Value: value}}
}

func Between(key string, gte, lte *int64) Condition {
	return Condition{Key: key, Range: &Range{Gte: gte, Lte: lte}}
}

// EnsureCollection creates the collection plus the five payload indexes from
// DESIGN_v2 §6.2 when it does not exist yet.
func (c *Client) EnsureCollection(ctx context.Context, name string, dim int) error {
	code, raw, err := c.do(ctx, http.MethodGet, "/collections/"+name, nil)
	if err == nil && code == http.StatusOK {
		// A space identifier must keep its dimension: reusing a collection with
		// a different size would make every upsert fail late.
		var info struct {
			Result struct {
				Config struct {
					Params struct {
						Vectors struct {
							Size int `json:"size"`
						} `json:"vectors"`
					} `json:"params"`
				} `json:"config"`
			} `json:"result"`
		}
		if json.Unmarshal(raw, &info) == nil && info.Result.Config.Params.Vectors.Size != 0 &&
			info.Result.Config.Params.Vectors.Size != dim {
			return fmt.Errorf("collection %s has dim %d, want %d", name, info.Result.Config.Params.Vectors.Size, dim)
		}
		return nil
	}

	body := map[string]any{
		"vectors": map[string]any{
			"size":     dim,
			"distance": "Cosine",
			"datatype": "turbo8",
		},
		"on_disk_payload": true,
	}
	if code, raw, err := c.do(ctx, http.MethodPut, "/collections/"+name, body); err != nil {
		return fmt.Errorf("EnsureCollection: %w", err)
	} else if code != http.StatusOK {
		return fmt.Errorf("create collection: %d %s", code, raw)
	}

	indexes := []struct {
		field  string
		schema string
	}{
		{"video_item_id", "integer"},
		{"visual_ver", "integer"},
		{"creator_id", "integer"},
		{"platform", "keyword"},
		{"pub_ts", "integer"},
	}
	for _, idx := range indexes {
		payload := map[string]any{"field_name": idx.field, "field_schema": idx.schema}
		if code, raw, err := c.do(ctx, http.MethodPut, "/collections/"+name+"/index", payload); err != nil {
			return fmt.Errorf("EnsureCollection: %w", err)
		} else if code != http.StatusOK {
			return fmt.Errorf("index %s: %d %s", idx.field, code, raw)
		}
	}
	return nil
}

// upsertBatch bounds one request: a point carries a 2048-d vector, and Qdrant
// rejects JSON bodies over 32 MiB.
const upsertBatch = 128

func (c *Client) Upsert(ctx context.Context, name string, points []Point) error {
	for start := 0; start < len(points); start += upsertBatch {
		end := start + upsertBatch
		if end > len(points) {
			end = len(points)
		}
		body := map[string]any{"points": points[start:end]}
		code, raw, err := c.do(ctx, http.MethodPut, "/collections/"+name+"/points?wait=true", body)
		if err != nil {
			return fmt.Errorf("Upsert: %w", err)
		}
		if code != http.StatusOK {
			return fmt.Errorf("upsert: %d %s", code, raw)
		}
	}
	return nil
}

func (c *Client) DeleteByFilter(ctx context.Context, name string, filter Filter) error {
	body := map[string]any{"filter": filter}
	code, raw, err := c.do(ctx, http.MethodPost, "/collections/"+name+"/points/delete?wait=true", body)
	if err != nil {
		return fmt.Errorf("DeleteByFilter: %w", err)
	}
	// A collection that was never created holds no points, so archiving must not
	// fail on a registered-but-unused model space.
	if code != http.StatusOK && code != http.StatusNotFound {
		return fmt.Errorf("delete points: %d %s", code, raw)
	}
	return nil
}

func (c *Client) Query(ctx context.Context, name string, vector []float32, filter *Filter, limit int, scoreThreshold *float64) ([]ScoredPoint, error) {
	body := map[string]any{
		"query":        vector,
		"limit":        limit,
		"with_payload": true,
	}
	if filter != nil {
		body["filter"] = filter
	}
	// A nil threshold means "no cutoff"; passing 0 would filter out negative
	// cosine scores, which is not the same as disabling the threshold.
	if scoreThreshold != nil {
		body["score_threshold"] = *scoreThreshold
	}
	code, raw, err := c.do(ctx, http.MethodPost, "/collections/"+name+"/points/query", body)
	if err != nil {
		return nil, err
	}
	// A registered model space that has never ingested a frame has no
	// collection yet; that is an empty result, not a search failure.
	if code == http.StatusNotFound {
		return nil, nil
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("query: %d %s", code, raw)
	}
	var out struct {
		Result struct {
			Points []ScoredPoint `json:"points"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out.Result.Points, nil
}

func (c *Client) do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.apiKey != "" {
		req.Header.Set("api-key", c.apiKey)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, raw, nil
}
