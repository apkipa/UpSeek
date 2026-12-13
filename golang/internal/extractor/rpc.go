package extractor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

var biliSpaceUIDRe = regexp.MustCompile(`space\.bilibili\.com/(\d+)`)

// RPCServer exposes the Go Extractor implementations over a thin localhost HTTP
// surface (/internal/extract/{preview,meta,resolve-creator}) so stateless
// external control planes (e.g. Java Master) reuse Bilibili WBI/buvid and yt-dlp
// without duplicating scraper logic or giving Go Worker DB/Redis access.
type RPCServer struct {
	ytdlp string

	mu          sync.Mutex
	cachedSess  string
	cachedBili  *Bilibili
	youtube     *YouTube
}

func NewRPCServer(ytdlpBin string) *RPCServer {
	return &RPCServer{
		ytdlp:      ytdlpBin,
		cachedBili: NewBilibili(""),
		youtube:    NewYouTube(ytdlpBin),
	}
}

func (s *RPCServer) registryFor(biliSessdata string) *Registry {
	s.mu.Lock()
	if s.cachedBili == nil || s.cachedSess != biliSessdata {
		s.cachedBili = NewBilibili(biliSessdata)
		s.cachedSess = biliSessdata
	}
	bili := s.cachedBili
	s.mu.Unlock()
	return NewRegistry([]Extractor{bili, s.youtube}, nil)
}

func (s *RPCServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeRPCJSON(w, http.StatusOK, map[string]any{"status": "ok"})
	})
	mux.HandleFunc("POST /internal/extract/preview", s.handlePreview)
	mux.HandleFunc("POST /internal/extract/meta", s.handleMeta)
	mux.HandleFunc("POST /internal/extract/resolve-creator", s.handleResolveCreator)
	return mux
}

type rpcPreviewRequest struct {
	URL          string `json:"url"`
	Limit        int    `json:"limit"`
	BiliSessdata string `json:"bili_sessdata"`
}

func (s *RPCServer) handlePreview(w http.ResponseWriter, r *http.Request) {
	var req rpcPreviewRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeRPCJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	raw := strings.TrimSpace(req.URL)
	if !IsHTTPURL(raw) {
		writeRPCJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_url"})
		return
	}
	limit := req.Limit
	if limit <= 0 || limit > 20 {
		limit = 20
	}
	reg := s.registryFor(strings.TrimSpace(req.BiliSessdata))
	ext := reg.For(raw)
	if ext == nil || ext.Platform() == "other" {
		writeRPCJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_platform"})
		return
	}
	start := time.Now()
	items, err := ext.Preview(r.Context(), raw, limit)
	if err != nil {
		slog.Warn("extractor rpc failed", "op", "preview", "platform", ext.Platform(), "request_id", r.Header.Get("X-Request-Id"), "dur_ms", time.Since(start).Milliseconds(), "err", err)
		writeRPCJSON(w, http.StatusBadGateway, map[string]any{"error": "extractor_error", "detail": err.Error()})
		return
	}
	if items == nil {
		items = []PreviewItem{}
	}
	writeRPCJSON(w, http.StatusOK, map[string]any{
		"platform": ext.Platform(),
		"items":    items,
	})
}

type rpcMetaRequest struct {
	URL          string `json:"url"`
	BiliSessdata string `json:"bili_sessdata"`
}

type rpcMetaView struct {
	PartID         string   `json:"part_id"`
	Title          string   `json:"title"`
	PartTitle      string   `json:"part_title"`
	Description    string   `json:"description"`
	DurationSec    int      `json:"duration_sec"`
	PubTime        *string  `json:"pub_time,omitempty"`
	CoverURL       string   `json:"cover_url"`
	Tags           []string `json:"tags"`
	OwnerUID       string   `json:"owner_uid"`
	OwnerName      string   `json:"owner_name"`
	OwnerSpaceURL  string   `json:"owner_space_url"`
	OwnerAvatarURL string   `json:"owner_avatar_url"`
}

func (s *RPCServer) handleMeta(w http.ResponseWriter, r *http.Request) {
	var req rpcMetaRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeRPCJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	raw := strings.TrimSpace(req.URL)
	if !IsHTTPURL(raw) {
		writeRPCJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_url"})
		return
	}
	reg := s.registryFor(strings.TrimSpace(req.BiliSessdata))
	ext := reg.For(raw)
	if ext == nil || ext.Platform() == "other" {
		writeRPCJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_platform"})
		return
	}
	ids, err := ext.Analyze(raw)
	if err != nil {
		writeRPCJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_url"})
		return
	}
	start := time.Now()
	meta, err := ext.Meta(r.Context(), ids)
	if err != nil {
		slog.Warn("extractor rpc failed", "op", "meta", "platform", ext.Platform(), "request_id", r.Header.Get("X-Request-Id"), "dur_ms", time.Since(start).Milliseconds(), "err", err)
		writeRPCJSON(w, http.StatusBadGateway, map[string]any{"error": "extractor_error", "detail": err.Error()})
		return
	}
	canonical := ids.CanonicalURL
	if canonical == "" {
		canonical = raw
	}
	var pubStr *string
	if meta.PubTime != nil {
		formatted := meta.PubTime.UTC().Format(time.RFC3339)
		pubStr = &formatted
	}
	tags := meta.Tags
	if tags == nil {
		tags = []string{}
	}
	writeRPCJSON(w, http.StatusOK, map[string]any{
		"platform":      ext.Platform(),
		"canonical_url": canonical,
		"source_key":    SourceKey(ids, meta),
		"fetch_payload": FetchPayload(ids, meta),
		"meta": rpcMetaView{
			PartID:         meta.PartID,
			Title:          meta.Title,
			PartTitle:      meta.PartTitle,
			Description:    meta.Description,
			DurationSec:    meta.DurationSec,
			PubTime:        pubStr,
			CoverURL:       meta.CoverURL,
			Tags:           tags,
			OwnerUID:       meta.OwnerUID,
			OwnerName:      meta.OwnerName,
			OwnerSpaceURL:  meta.OwnerSpaceURL,
			OwnerAvatarURL: meta.OwnerAvatarURL,
		},
	})
}

type rpcResolveCreatorRequest struct {
	URL          string `json:"url"`
	FallbackName string `json:"fallback_name"`
	BiliSessdata string `json:"bili_sessdata"`
}

func (s *RPCServer) handleResolveCreator(w http.ResponseWriter, r *http.Request) {
	var req rpcResolveCreatorRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeRPCJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_request"})
		return
	}
	raw := strings.TrimSpace(req.URL)
	if !IsHTTPURL(raw) {
		writeRPCJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_url"})
		return
	}
	reg := s.registryFor(strings.TrimSpace(req.BiliSessdata))
	ext := reg.For(raw)
	if ext == nil || ext.Platform() == "other" {
		writeRPCJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported_platform"})
		return
	}
	start := time.Now()
	uid, name, spaceURL, avatarURL, err := resolveCreator(r.Context(), ext, raw, strings.TrimSpace(req.FallbackName))
	if err != nil {
		slog.Warn("extractor rpc failed", "op", "resolve_creator", "platform", ext.Platform(), "request_id", r.Header.Get("X-Request-Id"), "dur_ms", time.Since(start).Milliseconds(), "err", err)
		writeRPCJSON(w, http.StatusBadGateway, map[string]any{"error": "extractor_error", "detail": err.Error()})
		return
	}
	writeRPCJSON(w, http.StatusOK, map[string]any{
		"platform":   ext.Platform(),
		"uid":        uid,
		"name":       name,
		"space_url":  spaceURL,
		"avatar_url": avatarURL,
	})
}

func resolveCreator(ctx context.Context, ext Extractor, rawURL, fallbackName string) (uid, name, spaceURL, avatarURL string, err error) {
	if ids, aerr := ext.Analyze(rawURL); aerr == nil {
		meta, merr := ext.Meta(ctx, ids)
		if merr != nil {
			return "", "", "", "", merr
		}
		return meta.OwnerUID, meta.OwnerName, meta.OwnerSpaceURL, meta.OwnerAvatarURL, nil
	}
	items, perr := ext.Preview(ctx, rawURL, 1)
	if perr == nil && len(items) > 0 {
		if ids, aerr := ext.Analyze(items[0].SourceURL); aerr == nil {
			if meta, merr := ext.Meta(ctx, ids); merr == nil {
				return meta.OwnerUID, meta.OwnerName, meta.OwnerSpaceURL, meta.OwnerAvatarURL, nil
			} else {
				perr = merr
			}
		} else {
			perr = aerr
		}
		if items[0].OwnerUID != "" && items[0].OwnerName != "" {
			return items[0].OwnerUID, items[0].OwnerName, items[0].OwnerSpaceURL, "", nil
		}
	}
	if ext.Platform() == "bilibili" {
		if m := biliSpaceUIDRe.FindStringSubmatch(rawURL); len(m) == 2 && fallbackName != "" {
			return m[1], fallbackName, "https://space.bilibili.com/" + m[1], "", nil
		}
	}
	if perr != nil {
		return "", "", "", "", perr
	}
	return "", "", "", "", errors.New("unable to resolve creator from url")
}

func writeRPCJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
