package extractor

import (
	"context"
	"time"
)

// IDs are what Analyze extracts from a URL: enough to address one part.
type IDs struct {
	Platform string
	BVID     string
	AID      string
	PartID   string
	PageNo   int
	RawURL   string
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
	// OwnerAvatarURL lets MEDIA store the creator avatar, which the design only
	// fetches while creator.avatar_key is still empty.
	OwnerAvatarURL string
}

// Segment is one subtitle cue in the pipeline's storage format.
type Segment struct {
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
	Spk     string `json:"spk,omitempty"`
	Text    string `json:"text"`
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
	Subtitles(ctx context.Context, ids IDs) ([]Segment, CCState, error)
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

// Registry resolves a URL to its extractor; unknown hosts fall back to Other.
type Registry struct {
	items []Extractor
	other Extractor
}

func NewRegistry(items []Extractor, other Extractor) *Registry {
	return &Registry{items: items, other: other}
}

func (r *Registry) For(rawURL string) Extractor {
	for _, e := range r.items {
		if e.Match(rawURL) {
			return e
		}
	}
	return r.other
}

func (r *Registry) ByPlatform(name string) Extractor {
	for _, e := range r.items {
		if e.Platform() == name {
			return e
		}
	}
	return nil
}

func (r *Registry) Other() Extractor { return r.other }
