package httpapi

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"upseek/internal/blob"
	"upseek/internal/extractor"
	"upseek/internal/imageio"
	"upseek/internal/objgc"
)

var biliSpaceUIDRe = regexp.MustCompile(`space\.bilibili\.com/(\d+)`)

type createCreatorRequest struct {
	Platform    string `json:"platform"`
	PlatformUID string `json:"platform_uid"`
	Name        string `json:"name"`
	SpaceURL    string `json:"space_url"`
	URL         string `json:"url"`
}

type createCreatorResponse struct {
	creatorView
	Existing bool `json:"existing"`
}

// createCreator registers an explicit platform creator (by UID or pasted video /
// space URL) or a local custom category (platform = "other", backend-generated
// custom_<uuid> UID). Creator identity (platform, platform_uid) is immutable
// after creation; when a platform UID already exists, its existing record is
// returned with HTTP 200 and existing=true without overwriting its display name
// (DESIGN_v2 §3.3, §6.4).
func (s *Server) createCreator(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSmallJSONBody)
	var req createCreatorRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}

	ctx := c.Request.Context()
	rawURL := strings.TrimSpace(req.URL)
	if customSpace := strings.TrimSpace(req.SpaceURL); customSpace != "" && !extractor.IsHTTPURL(customSpace) {
		fail(c, http.StatusBadRequest, "invalid_url")
		return
	}

	var (
		platform  string
		uid       string
		name      string
		spaceURL  string
		avatarURL string
	)

	if rawURL != "" {
		if !extractor.IsHTTPURL(rawURL) {
			fail(c, http.StatusBadRequest, "invalid_url")
			return
		}
		ext := s.extractors.For(rawURL)
		if ext == nil || ext.Platform() == "other" {
			fail(c, http.StatusBadRequest, "unsupported_platform")
			return
		}
		if reqPlat := strings.ToLower(strings.TrimSpace(req.Platform)); reqPlat != "" && reqPlat != ext.Platform() {
			fail(c, http.StatusBadRequest, "platform_mismatch")
			return
		}
		platform = ext.Platform()
		var rerr error
		uid, name, spaceURL, avatarURL, rerr = s.resolveCreatorFromURL(ctx, ext, rawURL, strings.TrimSpace(req.Name))
		if rerr != nil {
			slog.Warn("resolve creator from url failed", "platform", platform, "err", rerr)
			c.JSON(http.StatusBadGateway, gin.H{"error": "extractor_error", "detail": friendlyExtractorDetail(rerr)})
			return
		}
		if !extractor.IsHTTPURL(spaceURL) {
			spaceURL = ""
		}
		if customName := strings.TrimSpace(req.Name); customName != "" {
			name = customName
		}
		if customSpace := strings.TrimSpace(req.SpaceURL); customSpace != "" {
			spaceURL = customSpace
		}
		if strings.TrimSpace(uid) == "" {
			uid = name
		}
		if strings.TrimSpace(name) == "" || strings.TrimSpace(uid) == "" {
			fail(c, http.StatusBadGateway, "extractor_error")
			return
		}
	} else {
		name = strings.TrimSpace(req.Name)
		if name == "" {
			fail(c, http.StatusBadRequest, "name_required")
			return
		}
		platform = strings.ToLower(strings.TrimSpace(req.Platform))
		if platform == "" {
			platform = "other"
		}
		if platform != "other" && (s.extractors == nil || s.extractors.ByPlatform(platform) == nil) {
			fail(c, http.StatusBadRequest, "unsupported_platform")
			return
		}
		uid = strings.TrimSpace(req.PlatformUID)
		spaceURL = strings.TrimSpace(req.SpaceURL)
		if platform == "other" {
			if uid == "" {
				uid = "custom_" + uuid.NewString()
			}
		} else {
			if uid == "" {
				fail(c, http.StatusBadRequest, "platform_uid_required")
				return
			}
			if platform == "bilibili" && spaceURL == "" && isDigitsOnly(uid) {
				spaceURL = "https://space.bilibili.com/" + uid
			}
		}
	}

	avatarWebP := s.fetchCreatorAvatarWebP(ctx, avatarURL)

	res, err := s.db.ExecContext(ctx,
		"INSERT INTO creator (platform, platform_uid, name, avatar_key, space_url) VALUES (?, ?, ?, '', ?)",
		platform, uid, name, spaceURL)
	if err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1062 {
			if spaceURL != "" {
				_, _ = s.db.ExecContext(ctx,
					"UPDATE creator SET space_url = ? WHERE platform = ? AND platform_uid = ? AND space_url = ''",
					spaceURL, platform, uid)
			}
			existing, existingKey, qerr := s.loadCreatorViewByUID(ctx, platform, uid)
			if qerr != nil {
				fail(c, http.StatusInternalServerError, "db_error")
				return
			}
			if existingKey == "" && len(avatarWebP) > 0 {
				if storedKey := s.storeCreatorAvatar(ctx, existing.ID, avatarWebP); storedKey != "" {
					existing.AvatarURL = s.presignGet(storedKey, time.Now())
				}
			}
			c.JSON(http.StatusOK, createCreatorResponse{creatorView: existing, Existing: true})
			return
		}
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	id, err := res.LastInsertId()
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	var storedAvatarKey string
	if len(avatarWebP) > 0 {
		storedAvatarKey = s.storeCreatorAvatar(ctx, uint64(id), avatarWebP)
	}
	c.JSON(http.StatusCreated, createCreatorResponse{
		creatorView: creatorView{
			ID:          uint64(id),
			Platform:    platform,
			PlatformUID: uid,
			Name:        name,
			AvatarURL:   s.presignGet(storedAvatarKey, time.Now()),
			SpaceURL:    spaceURL,
			VideoCount:  0,
		},
		Existing: false,
	})
}

func (s *Server) resolveCreatorFromURL(ctx context.Context, ext extractor.Extractor, rawURL, fallbackName string) (uid, name, spaceURL, avatarURL string, err error) {
	if ids, aerr := ext.Analyze(rawURL); aerr == nil {
		meta, merr := ext.Meta(ctx, ids)
		if merr != nil {
			return "", "", "", "", merr
		}
		return meta.OwnerUID, meta.OwnerName, meta.OwnerSpaceURL, meta.OwnerAvatarURL, nil
	}

	items, perr := ext.Preview(ctx, rawURL, 1)
	if perr == nil && len(items) > 0 {
		ids, aerr := ext.Analyze(items[0].SourceURL)
		if aerr == nil {
			meta, merr := ext.Meta(ctx, ids)
			if merr == nil {
				return meta.OwnerUID, meta.OwnerName, meta.OwnerSpaceURL, meta.OwnerAvatarURL, nil
			}
			perr = merr
		} else {
			perr = aerr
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

func (s *Server) loadCreatorViewByUID(ctx context.Context, platform, uid string) (creatorView, string, error) {
	var (
		v         creatorView
		avatarKey string
	)
	err := s.db.QueryRowContext(ctx,
		"SELECT c.id, c.platform, c.platform_uid, c.name, c.avatar_key, c.space_url, COUNT(v.id) "+
			"FROM creator c LEFT JOIN video_item v ON v.creator_id = c.id "+
			"WHERE c.platform = ? AND c.platform_uid = ? GROUP BY c.id",
		platform, uid,
	).Scan(&v.ID, &v.Platform, &v.PlatformUID, &v.Name, &avatarKey, &v.SpaceURL, &v.VideoCount)
	if err != nil {
		return creatorView{}, "", err
	}
	v.AvatarURL = s.presignGet(avatarKey, time.Now())
	return v, avatarKey, nil
}

func (s *Server) fetchCreatorAvatarWebP(ctx context.Context, avatarURL string) []byte {
	if !extractor.IsHTTPURL(avatarURL) || s.blob == nil || s.db == nil {
		return nil
	}
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(dctx, http.MethodGet, avatarURL, nil)
	if err != nil {
		return nil
	}
	hc := newPublicAvatarHTTPClient(5 * time.Second)
	resp, err := hc.Do(req)
	if err != nil {
		slog.Debug("download creator avatar skipped", "url", avatarURL, "err", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil || len(raw) == 0 {
		return nil
	}
	webp, err := imageio.Thumbnail(raw, 256, 80)
	if err != nil {
		return nil
	}
	return webp
}

func (s *Server) storeCreatorAvatar(ctx context.Context, creatorID uint64, webp []byte) string {
	if creatorID == 0 || len(webp) == 0 || s.blob == nil || s.db == nil {
		return ""
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	key := blob.AvatarKey(creatorID, blob.NewToken())
	if err := objgc.Stage(sctx, s.db.DB, objgc.StageGrace, key); err != nil {
		return ""
	}
	if err := s.blob.PutBytesWithCache(sctx, key, webp, "image/webp", blob.CacheControlImmutable); err != nil {
		_ = objgc.Expedite(sctx, s.db.DB, key)
		return ""
	}
	tx, err := s.db.BeginTx(sctx, nil)
	if err != nil {
		_ = objgc.Expedite(sctx, s.db.DB, key)
		return ""
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(sctx,
		"UPDATE creator SET avatar_key = ? WHERE id = ? AND avatar_key = ''",
		key, creatorID)
	if err != nil {
		_ = objgc.Expedite(sctx, s.db.DB, key)
		return ""
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		_ = objgc.Expedite(sctx, tx, key)
		_ = tx.Commit()
		var curKey string
		_ = s.db.QueryRowContext(sctx, "SELECT avatar_key FROM creator WHERE id = ?", creatorID).Scan(&curKey)
		return curKey
	}
	if err := objgc.DisarmStaged(sctx, tx, key); err != nil {
		return ""
	}
	if err := tx.Commit(); err != nil {
		return ""
	}
	return key
}

func newPublicAvatarHTTPClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{Timeout: timeout}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil || len(ips) == 0 {
				return nil, errors.New("dns lookup failed")
			}
			for _, ipAddr := range ips {
				ip := ipAddr.IP
				if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
					return nil, errors.New("disallowed avatar target address")
				}
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
		},
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 || !extractor.IsHTTPURL(req.URL.String()) {
				return errors.New("avatar redirect blocked")
			}
			return nil
		},
	}
}

func friendlyExtractorDetail(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	lower := strings.ToLower(s)
	switch {
	case strings.Contains(s, "-352") || strings.Contains(s, "412"):
		return "触发平台风控，请检查 SESSDATA 配置或稍后重试"
	case strings.Contains(s, "429") || strings.Contains(lower, "too many requests"):
		return "请求过于频繁（429），请稍后重试"
	case strings.Contains(lower, "executable file not found"):
		return "服务端未安装 yt-dlp"
	case strings.HasPrefix(s, "yt-dlp:"):
		return "yt-dlp 解析失败，请检查链接是否可公开访问"
	case len(s) > 160:
		return "上游平台请求失败"
	default:
		return s
	}
}

func isDigitsOnly(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
