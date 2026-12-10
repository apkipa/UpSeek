package extractor

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"upseek/internal/subtitle"
)

// IDs are the extractor-internal coordinates parsed offline by Analyze and
// consumed by Fetcher methods inside stateless FETCH workers. They are never
// exposed as columns on video_item (DESIGN_v2 §2.2, §6.1).
type IDs struct {
	Platform     string
	ExternalID   string
	PartID       string
	PageNo       int
	CanonicalURL string
	RawURL       string
}

// OfflineSourceKey returns the offline soft-correlation key derived purely from
// URL syntax without network I/O (e.g. "BV1..." or "<youtube_id>").
func (id IDs) OfflineSourceKey() string {
	return strings.TrimSpace(id.ExternalID)
}

// SourceKey encodes the opaque soft-correlation key stored in video_item.source_key
// during URL_FETCH ingest (e.g. "BV1...:27446949" on Bilibili, "<id>" on YouTube).
func SourceKey(ids IDs, meta Meta) string {
	ext := strings.TrimSpace(ids.ExternalID)
	part := strings.TrimSpace(meta.PartID)
	if ext == "" {
		return ""
	}
	if part != "" && part != ext {
		return ext + ":" + part
	}
	return ext
}

// FetchPayload packs extractor-private stream coordinates into a FETCH task's
// payload_json so cid / part_id never leak onto video_item.
func FetchPayload(ids IDs, meta Meta) map[string]any {
	part := strings.TrimSpace(meta.PartID)
	if part == "" {
		part = strings.TrimSpace(ids.PartID)
	}
	src := strings.TrimSpace(ids.CanonicalURL)
	if src == "" {
		src = strings.TrimSpace(ids.RawURL)
	}
	pageNo := ids.PageNo
	if pageNo < 1 {
		pageNo = 1
	}
	out := map[string]any{
		"platform":    ids.Platform,
		"source_url":  src,
		"external_id": ids.ExternalID,
		"page_no":     pageNo,
	}
	if part != "" {
		out["part_id"] = part
	}
	return out
}

// Meta is the metadata the archive row needs.
type Meta struct {
	PartID        string
	Title         string
	PartTitle     string
	Description   string
	DurationSec   int
	PubTime       *time.Time
	CoverURL      string
	Tags          []string
	OwnerUID      string
	OwnerName     string
	OwnerSpaceURL string
	// OwnerAvatarURL lets FETCH write the creator avatar directly to S3, updating
	// creator.avatar_key when settled by Master.
	OwnerAvatarURL string
}

// PreviewItem is one archive candidate resolved from a pasted link.
type PreviewItem struct {
	SourceURL     string `json:"source_url"`
	SourceKey     string `json:"source_key"`
	Title         string `json:"title"`
	PartTitle     string `json:"part_title"`
	DurationSec   int    `json:"duration_sec"`
	CoverURL      string `json:"cover_url"`
	OwnerName     string `json:"owner_name,omitempty"`
	OwnerUID      string `json:"owner_uid,omitempty"`
	OwnerSpaceURL string `json:"owner_space_url,omitempty"`
}

// Stream is one media URL plus the request headers its CDN demands.
type Stream struct {
	URL     string
	Headers map[string]string
}

type Streams struct {
	Audio Stream
	Video Stream
}

// CCState describes what the platform told us about subtitles.
type CCState string

const (
	CCFound   CCState = "found"
	CCAbsent  CCState = "absent"
	CCUnknown CCState = "unknown"
)

// Analyzer, Fetcher and Renderer are §2.2's three capabilities.
type Analyzer interface {
	Platform() string
	Match(rawURL string) bool
	Analyze(rawURL string) (IDs, error)
	// SearchTokens extracts normalized offline video ID tokens (e.g. both BV and
	// av forms on Bilibili, 11-char video_id on YouTube) from a source URL so
	// Elasticsearch upseek_video_meta_v{N} supports searching by external ID or pasted URL.
	SearchTokens(rawURL string) []string
}

type Fetcher interface {
	Meta(ctx context.Context, ids IDs) (Meta, error)
	Streams(ctx context.Context, ids IDs) (Streams, error)
	// Preview resolves a video or creator-page link into selectable items.
	Preview(ctx context.Context, rawURL string, limit int) ([]PreviewItem, error)
	// Subtitles returns cues and whether the platform has a subtitle track.
	Subtitles(ctx context.Context, ids IDs) ([]subtitle.Segment, CCState, error)
}

// Renderer builds the exact-second jump link purely from source_url and sec.
type Renderer interface {
	RenderURL(sourceURL string, sec int) string
}

// Extractor hides every platform-specific protocol behind the three surfaces.
type Extractor interface {
	Analyzer
	Fetcher
	Renderer
}

// IsHTTPURL reports whether raw is an absolute http:// or https:// URL with a
// non-empty host, blocking javascript:/data:/file: URIs and CLI flag strings.
func IsHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

// otherRenderer is the fallback Renderer for unknown platforms ("other") or
// local uploads without a registered Extractor: it returns sourceURL when safe.
type otherRenderer struct{}

func (otherRenderer) RenderURL(sourceURL string, _ int) string {
	trimmed := strings.TrimSpace(sourceURL)
	if !IsHTTPURL(trimmed) {
		return ""
	}
	return trimmed
}

// Registry resolves URLs and platform names to their extractor; unknown hosts
// fall back to Other.
type Registry struct {
	items []Extractor
	other Extractor
}

func NewRegistry(items []Extractor, other Extractor) *Registry {
	return &Registry{items: items, other: other}
}

func (r *Registry) For(rawURL string) Extractor {
	if r == nil {
		return nil
	}
	for _, e := range r.items {
		if e.Match(rawURL) {
			return e
		}
	}
	return r.other
}

func (r *Registry) ByPlatform(name string) Extractor {
	if r == nil {
		return nil
	}
	for _, e := range r.items {
		if e.Platform() == name {
			return e
		}
	}
	return nil
}

func (r *Registry) Other() Extractor {
	if r == nil {
		return nil
	}
	return r.other
}

// RendererFor resolves the platform's Renderer without platform switch-cases at
// call sites, always returning a non-nil Renderer (falling back to sourceURL).
func (r *Registry) RendererFor(platform string) Renderer {
	if e := r.ByPlatform(platform); e != nil {
		return e
	}
	if other := r.Other(); other != nil {
		return other
	}
	return otherRenderer{}
}

// RenderURL dispatches exact-second URL rendering through the platform's Renderer.
func (r *Registry) RenderURL(platform, sourceURL string, sec int) string {
	if r == nil {
		return (otherRenderer{}).RenderURL(sourceURL, sec)
	}
	if platform != "" && platform != "other" {
		return r.RendererFor(platform).RenderURL(sourceURL, sec)
	}
	if e := r.For(sourceURL); e != nil {
		return e.RenderURL(sourceURL, sec)
	}
	return (otherRenderer{}).RenderURL(sourceURL, sec)
}

// SearchTokens returns offline ID tokens for any recognized platform URL.
func (r *Registry) SearchTokens(rawURL string) []string {
	if r == nil || strings.TrimSpace(rawURL) == "" {
		return nil
	}
	for _, e := range r.items {
		if tokens := e.SearchTokens(rawURL); len(tokens) > 0 {
			return tokens
		}
	}
	return nil
}

// ResolveFetchIDs reconstructs extractor IDs for a stateless FETCH worker from
// source_url plus optional task payload overrides (supporting both current
// external_id/part_id keys and migrated bvid/cid keys).
func (r *Registry) ResolveFetchIDs(platform, sourceURL string, payload map[string]any) (IDs, error) {
	if urlOverride, ok := payload["source_url"].(string); ok && strings.TrimSpace(urlOverride) != "" && sourceURL == "" {
		sourceURL = strings.TrimSpace(urlOverride)
	}
	ids := IDs{
		Platform: platform,
		PageNo:   1,
		RawURL:   strings.TrimSpace(sourceURL),
	}
	if ext := r.ByPlatform(platform); ext != nil && sourceURL != "" {
		if analyzed, err := ext.Analyze(sourceURL); err == nil {
			ids = analyzed
		}
	} else if other := r.Other(); other != nil && sourceURL != "" {
		if analyzed, err := other.Analyze(sourceURL); err == nil {
			ids = analyzed
		}
	}
	if extID := firstString(payload, "external_id", "bvid"); extID != "" {
		ids.ExternalID = extID
	}
	if partID := firstString(payload, "part_id", "cid"); partID != "" {
		ids.PartID = partID
	}
	if pageNo, ok := intFromAny(payload["page_no"]); ok && pageNo > 0 {
		ids.PageNo = pageNo
	}
	if ids.PageNo < 1 {
		ids.PageNo = 1
	}
	if ids.ExternalID == "" {
		return IDs{}, errors.New("missing fetch external_id")
	}
	return ids, nil
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func intFromAny(v any) (int, bool) {
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	default:
		return 0, false
	}
}
