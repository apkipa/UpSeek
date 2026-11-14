package extractor

import (
	"context"
	"net/url"
	"strings"
	"time"

	"upseek/internal/subtitle"
)

// IDs are what Analyze extracts from a URL and what Render consumes: enough to
// address one part or render an exact-second jump link.
type IDs struct {
	Platform   string
	ExternalID string
	AID        string
	PartID     string
	PageNo     int
	RawURL     string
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
	// OwnerAvatarURL lets MEDIA stage the creator avatar into CAS, updating
	// creator.avatar_hash when settled by Master.
	OwnerAvatarURL string
}

// PreviewItem is one archive candidate resolved from a pasted link.
type PreviewItem struct {
	SourceURL   string `json:"source_url"`
	ExternalID  string `json:"external_id"`
	PartID      string `json:"part_id"`
	PageNo      int    `json:"page_no"`
	Title       string `json:"title"`
	PartTitle   string `json:"part_title"`
	DurationSec int    `json:"duration_sec"`
	CoverURL    string `json:"cover_url"`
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

// Analyzer, Fetcher and Renderer are §2.2's three capabilities. Fetch is split
// into idempotent sub-calls because MEDIA retries must skip objects that already
// landed in S3 (streams, CC, cover) instead of pulling the whole video again.
type Analyzer interface {
	Platform() string
	Match(rawURL string) bool
	Analyze(rawURL string) (IDs, error)
}

type Fetcher interface {
	Meta(ctx context.Context, ids IDs) (Meta, error)
	Streams(ctx context.Context, ids IDs) (Streams, error)
	// Preview resolves a video or creator-page link into selectable items.
	Preview(ctx context.Context, rawURL string, limit int) ([]PreviewItem, error)
	// Subtitles returns cues and whether the platform has a subtitle track.
	Subtitles(ctx context.Context, ids IDs) ([]subtitle.Segment, CCState, error)
}

// Renderer builds the exact-second source link; the creator homepage is stored
// once by FETCH_MEDIA in creator.space_url instead of recomputed per hit.
type Renderer interface {
	Render(ids IDs, sec int) string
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
// local uploads without a registered Extractor: it returns RawURL when safe.
type otherRenderer struct{}

func (otherRenderer) Render(ids IDs, _ int) string {
	if !IsHTTPURL(ids.RawURL) {
		return ""
	}
	return ids.RawURL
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
// call sites, always returning a non-nil Renderer (falling back to RawURL).
func (r *Registry) RendererFor(platform string) Renderer {
	if e := r.ByPlatform(platform); e != nil {
		return e
	}
	if other := r.Other(); other != nil {
		return other
	}
	return otherRenderer{}
}

// Render dispatches exact-second URL rendering through the platform's Renderer.
func (r *Registry) Render(ids IDs, sec int) string {
	return r.RendererFor(ids.Platform).Render(ids, sec)
}
