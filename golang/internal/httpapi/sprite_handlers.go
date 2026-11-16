package httpapi

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"upseek/internal/blob"
	"upseek/internal/cas"
	"upseek/internal/sprite"
)

type spriteManifestView struct {
	SpriteHash string            `json:"sprite_hash"`
	TileW      int               `json:"tile_w"`
	TileH      int               `json:"tile_h"`
	Cols       int               `json:"cols"`
	Rows       int               `json:"rows"`
	Timestamps []float64         `json:"timestamps"`
	Pages      []sprite.PageMeta `json:"pages"`
}

func (s *Server) lookupVideoSpriteHash(ctx context.Context, videoID uint64) (string, int, string) {
	var spriteHash []byte
	if err := s.db.QueryRowContext(ctx, "SELECT sprite_hash FROM video_item WHERE id = ?", videoID).Scan(&spriteHash); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", http.StatusNotFound, "not_found"
		}
		return "", http.StatusInternalServerError, "db_error"
	}
	hexStr := cas.EncodeHex(spriteHash)
	if hexStr == "" {
		return "", http.StatusNotFound, "not_found"
	}
	return hexStr, 0, ""
}

func (s *Server) readSpriteHeader(ctx context.Context, hashHex string) (sprite.Manifest, int64, error) {
	const initialRange = 32 << 10
	key := blob.CASKey(hashHex)
	prefix, err := s.blob.GetRangeBytes(ctx, key, 0, initialRange)
	if err != nil {
		return sprite.Manifest{}, 0, err
	}
	m, hdrEnd, err := sprite.ParseHeader(prefix)
	if errors.Is(err, sprite.ErrTruncatedPack) && hdrEnd > int64(len(prefix)) && hdrEnd <= 8+sprite.MaxHeaderBytes {
		prefix, err = s.blob.GetRangeBytes(ctx, key, 0, hdrEnd)
		if err != nil {
			return sprite.Manifest{}, 0, err
		}
		m, hdrEnd, err = sprite.ParseHeader(prefix)
	}
	return m, hdrEnd, err
}

func applyImmutableHashCache(c *gin.Context, hashHex string) {
	if qh, ok := blob.NormalizeSHA256Hex(c.Query("h")); ok && qh == hashHex {
		c.Header("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		c.Header("Cache-Control", "private, no-cache")
	}
}

// getSpriteManifest returns the USPR manifest header via S3 Range read without
// unpacking page images (DESIGN_v2 §4.3, §6.4).
func (s *Server) getSpriteManifest(c *gin.Context) {
	id, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	hashHex, code, errCode := s.lookupVideoSpriteHash(ctx, id)
	if code != 0 {
		fail(c, code, errCode)
		return
	}
	if s.blob == nil {
		fail(c, http.StatusBadGateway, "storage_error")
		return
	}
	m, _, err := s.readSpriteHeader(ctx, hashHex)
	if err != nil {
		if blob.IsNotFound(err) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusBadGateway, "storage_error")
		}
		return
	}
	applyImmutableHashCache(c, hashHex)
	c.JSON(http.StatusOK, spriteManifestView{
		SpriteHash: hashHex,
		TileW:      m.TileW,
		TileH:      m.TileH,
		Cols:       m.Cols,
		Rows:       m.Rows,
		Timestamps: m.Timestamps,
		Pages:      m.Pages,
	})
}

// getSpritePage streams one WebP grid page directly from the USPR CAS blob via
// S3 byte-range request.
func (s *Server) getSpritePage(c *gin.Context) {
	id, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	pageIdx, err := strconv.Atoi(c.Param("page"))
	if err != nil || pageIdx < 0 {
		fail(c, http.StatusBadRequest, "bad_page_index")
		return
	}
	ctx := c.Request.Context()
	hashHex, code, errCode := s.lookupVideoSpriteHash(ctx, id)
	if code != 0 {
		fail(c, code, errCode)
		return
	}
	if s.blob == nil {
		fail(c, http.StatusBadGateway, "storage_error")
		return
	}
	m, dataBase, err := s.readSpriteHeader(ctx, hashHex)
	if err != nil {
		if blob.IsNotFound(err) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusBadGateway, "storage_error")
		}
		return
	}
	if pageIdx >= len(m.Pages) {
		fail(c, http.StatusNotFound, "not_found")
		return
	}
	pm := m.Pages[pageIdx]
	if pm.Offset < 0 || pm.Size <= 0 || pm.Offset > math.MaxInt64-dataBase {
		fail(c, http.StatusBadGateway, "storage_error")
		return
	}
	rc, gotLen, err := s.blob.GetRangeStream(ctx, blob.CASKey(hashHex), dataBase+pm.Offset, pm.Size)
	if err != nil {
		if blob.IsNotFound(err) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusBadGateway, "storage_error")
		}
		return
	}
	defer func() { _ = rc.Close() }()
	if gotLen != pm.Size {
		fail(c, http.StatusBadGateway, "storage_error")
		return
	}

	applyImmutableHashCache(c, hashHex)
	c.DataFromReader(http.StatusOK, pm.Size, "image/webp", io.LimitReader(rc, pm.Size), nil)
}
