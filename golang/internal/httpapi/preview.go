package httpapi

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"upseek/internal/extractor"
)

// previewLimit caps one preview/selection batch (v2 leaves N open; 20 is the
// browse-page size of the creator listing).
const previewLimit = 20

type previewRequest struct {
	URL   string `json:"url"`
	Limit int    `json:"limit"`
}

type previewItemView struct {
	extractor.PreviewItem
	ArchivedVideoID uint64 `json:"archived_video_id,omitempty"`
}

type previewCreatorView struct {
	ID          uint64 `json:"id,omitempty"`
	Platform    string `json:"platform"`
	PlatformUID string `json:"platform_uid,omitempty"`
	Name        string `json:"name"`
	SpaceURL    string `json:"space_url,omitempty"`
	AvatarHash  string `json:"avatar_hash,omitempty"`
}

// previewExtract resolves a pasted video or creator-page link into selectable
// archive candidates, annotating already-archived entries with archived_video_id.
func (s *Server) previewExtract(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSmallJSONBody)
	var req previewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	raw := strings.TrimSpace(req.URL)
	if raw == "" {
		fail(c, http.StatusBadRequest, "url_required")
		return
	}
	if !extractor.IsHTTPURL(raw) {
		fail(c, http.StatusBadRequest, "invalid_url")
		return
	}
	limit := req.Limit
	if limit <= 0 || limit > previewLimit {
		limit = previewLimit
	}
	ext := s.extractors.For(raw)
	if ext == nil || ext.Platform() == "other" {
		fail(c, http.StatusBadRequest, "unsupported_platform")
		return
	}
	ctx := c.Request.Context()
	items, err := ext.Preview(ctx, raw, limit)
	if err != nil {
		slog.Warn("preview extract failed", "platform", ext.Platform(), "err", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "extractor_error", "detail": friendlyExtractorDetail(err)})
		return
	}
	resp := gin.H{
		"platform": ext.Platform(),
		"limit":    limit,
		"items":    s.annotateArchivedPreviews(ctx, ext.Platform(), items),
	}
	if creator := s.lookupPreviewCreator(ctx, ext.Platform(), items); creator != nil {
		resp["creator"] = creator
	}
	c.JSON(http.StatusOK, resp)
}

func (s *Server) lookupPreviewCreator(ctx context.Context, platform string, items []extractor.PreviewItem) *previewCreatorView {
	var uid, name, spaceURL string
	for _, it := range items {
		if uid == "" && strings.TrimSpace(it.OwnerUID) != "" {
			uid = strings.TrimSpace(it.OwnerUID)
		}
		if name == "" && strings.TrimSpace(it.OwnerName) != "" {
			name = strings.TrimSpace(it.OwnerName)
		}
		if spaceURL == "" && strings.TrimSpace(it.OwnerSpaceURL) != "" {
			spaceURL = strings.TrimSpace(it.OwnerSpaceURL)
		}
		if uid != "" && name != "" && spaceURL != "" {
			break
		}
	}
	if uid == "" && name == "" {
		return nil
	}
	out := &previewCreatorView{
		Platform:    platform,
		PlatformUID: uid,
		Name:        name,
		SpaceURL:    spaceURL,
	}
	if s.db != nil && uid != "" {
		var (
			id         uint64
			dbName     string
			dbSpace    string
			avatarHash string
		)
		err := s.db.QueryRowContext(ctx,
			"SELECT id, name, space_url, COALESCE(LOWER(HEX(avatar_hash)), '') FROM creator WHERE platform = ? AND platform_uid = ? LIMIT 1",
			platform, uid).Scan(&id, &dbName, &dbSpace, &avatarHash)
		if err == nil && id > 0 {
			out.ID = id
			out.AvatarHash = avatarHash
			if out.Name == "" {
				out.Name = dbName
			}
			if out.SpaceURL == "" {
				out.SpaceURL = dbSpace
			}
		}
	}
	return out
}

func baseSourceKey(k string) string {
	if idx := strings.IndexByte(k, ':'); idx > 0 {
		return k[:idx]
	}
	return k
}

func escapeSQLLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func (s *Server) annotateArchivedPreviews(ctx context.Context, platform string, items []extractor.PreviewItem) []previewItemView {
	out := make([]previewItemView, len(items))
	for i, it := range items {
		out[i] = previewItemView{PreviewItem: it}
	}
	if len(items) == 0 || s.db == nil {
		return out
	}

	seenBase := make(map[string]struct{}, len(items))
	clauses := make([]string, 0, len(items))
	args := make([]any, 0, 1+len(items)*2)
	args = append(args, platform)
	for _, it := range items {
		base := baseSourceKey(strings.TrimSpace(it.SourceKey))
		if base == "" {
			continue
		}
		if _, ok := seenBase[base]; ok {
			continue
		}
		seenBase[base] = struct{}{}
		clauses = append(clauses, `(v.source_key = ? OR v.source_key LIKE ? ESCAPE '\\')`)
		args = append(args, base, escapeSQLLike(base)+":%")
	}
	if len(clauses) == 0 {
		return out
	}

	rows, err := s.db.QueryContext(ctx,
		"SELECT v.id, v.source_key, v.source_url "+
			"FROM video_item v JOIN creator c ON c.id = v.creator_id "+
			"WHERE c.platform = ? AND ("+strings.Join(clauses, " OR ")+") "+
			"ORDER BY v.id DESC",
		args...)
	if err != nil {
		return out
	}
	defer func() { _ = rows.Close() }()

	byExactKey := make(map[string]uint64, len(items))
	bySourceURL := make(map[string]uint64, len(items))
	byBaseKey := make(map[string]uint64, len(items))
	for rows.Next() {
		var (
			id        uint64
			sourceKey string
			sourceURL string
		)
		if rows.Scan(&id, &sourceKey, &sourceURL) != nil {
			continue
		}
		if sourceKey != "" {
			if _, exists := byExactKey[sourceKey]; !exists {
				byExactKey[sourceKey] = id
			}
			base := baseSourceKey(sourceKey)
			if _, exists := byBaseKey[base]; !exists {
				byBaseKey[base] = id
			}
		}
		if sourceURL != "" {
			if _, exists := bySourceURL[sourceURL]; !exists {
				bySourceURL[sourceURL] = id
			}
		}
	}

	for i := range out {
		it := out[i].PreviewItem
		if it.SourceKey != "" {
			if id, ok := byExactKey[it.SourceKey]; ok {
				out[i].ArchivedVideoID = id
				continue
			}
		}
		if it.SourceURL != "" {
			if id, ok := bySourceURL[it.SourceURL]; ok {
				out[i].ArchivedVideoID = id
				continue
			}
		}
		if it.SourceKey != "" && !strings.Contains(it.SourceKey, ":") {
			if id, ok := byBaseKey[it.SourceKey]; ok {
				out[i].ArchivedVideoID = id
			}
		}
	}
	return out
}
