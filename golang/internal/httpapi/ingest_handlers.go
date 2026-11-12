package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"

	"upseek/internal/db"
	"upseek/internal/orchestrator"
	"upseek/internal/search"
	"upseek/internal/tasks"
)

// uploadStall is the inactivity window after which an upload is abandoned.
const uploadStall = time.Hour

const uploadPartSize int64 = 8 << 20

type mediaUploadPayload struct {
	Driver     string `json:"driver"`
	PartSize   int64  `json:"part_size"`
	UploadID   string `json:"upload_id,omitempty"`
	TotalSize  int64  `json:"total_size,omitempty"`
	FileSHA256 string `json:"file_sha256,omitempty"`
	// Running SHA-256 over sequentially uploaded parts; empty means complete
	// must fall back to hashing the assembled object.
	HashState string `json:"hash_state,omitempty"`
	HashNext  int    `json:"hash_next,omitempty"`
	HashBytes int64  `json:"hash_bytes,omitempty"`
}

type creatorInput struct {
	Platform    string `json:"platform"`
	PlatformUID string `json:"platform_uid"`
	Name        string `json:"name"`
	SpaceURL    string `json:"space_url"`
}

type createVideoRequest struct {
	Mode        string        `json:"mode"`
	CreatorID   uint64        `json:"creator_id"`
	Creator     *creatorInput `json:"creator"`
	Title       string        `json:"title"`
	PartTitle   string        `json:"part_title"`
	Description string        `json:"description"`
	Tags        []string      `json:"tags"`
	SourceURL   string        `json:"source_url"`
	PartID      string        `json:"part_id"`
	PageNo      int           `json:"page_no"`
}

// createVideo archives a FILE_UPLOAD item and materializes its 5-node DAG.
func (s *Server) createVideo(c *gin.Context) {
	var req createVideoRequest
	// URL ingest takes its title from the platform, so only upload mode needs one
	// up front.
	if err := c.ShouldBindJSON(&req); err != nil || (req.Mode != "url" && strings.TrimSpace(req.Title) == "") {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}

	if req.Mode == "url" {
		s.createFromURL(c, req)
		return
	}

	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	creatorID := req.CreatorID
	var creatorPlatform string
	if creatorID == 0 {
		if req.Creator == nil || strings.TrimSpace(req.Creator.PlatformUID) == "" || strings.TrimSpace(req.Creator.Name) == "" {
			fail(c, http.StatusBadRequest, "creator_required")
			return
		}
		platform := req.Creator.Platform
		if platform == "" {
			platform = "other"
		}
		creatorPlatform = platform
		// The same local identity is reused on every upload when the creator
		// dropdown is empty. Upsert by (platform, platform_uid) instead of
		// inserting a second row and surfacing the unique-key 1062 as db_error.
		creatorID, err = upsertCreator(ctx, tx, platform, req.Creator.PlatformUID, req.Creator.Name, req.Creator.SpaceURL)
		if err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
	} else {
		var exists uint64
		if err := tx.QueryRowContext(ctx, "SELECT id, platform FROM creator WHERE id = ?", creatorID).Scan(&exists, &creatorPlatform); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				fail(c, http.StatusNotFound, "creator_not_found")
				return
			}
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
	}

	// A known-platform link carries the real external/part ids and must match the
	// selected creator; unknown links hash the URL; no link gets a fresh id (§3.2).
	externalID := ""
	partID := req.PartID
	pageNo := req.PageNo
	if pageNo < 1 {
		pageNo = 1
	}
	if req.SourceURL != "" {
		if ext := s.extractors.For(req.SourceURL); ext != nil && ext.Platform() != "other" {
			ids, aerr := ext.Analyze(req.SourceURL)
			if aerr != nil {
				// A known-platform link must resolve to the real external/part
				// ids; hashing it here would create an unplayable archive row.
				fail(c, http.StatusBadRequest, "invalid_url")
				return
			}
			if creatorPlatform != "" && creatorPlatform != ids.Platform {
				fail(c, http.StatusBadRequest, "platform_mismatch")
				return
			}
			externalID = ids.ExternalID
			if req.PartID == "" && ids.PartID != "" {
				partID = ids.PartID
			}
			if req.PageNo < 1 && ids.PageNo > 0 {
				pageNo = ids.PageNo
			}
			if partID == "" {
				// part_id (cid) only comes from the platform view call; a short
				// timeout keeps upload creation from blocking on a slow API.
				mctx, cancel := context.WithTimeout(ctx, 8*time.Second)
				if meta, merr := ext.Meta(mctx, ids); merr == nil && meta.PartID != "" {
					partID = meta.PartID
				}
				cancel()
			}
		}
	}
	if externalID == "" {
		externalID = newExternalID(req.SourceURL)
	}
	if partID == "" {
		partID = externalID
	}

	normalized := db.NormalizeTags(req.Tags)
	var (
		desc any
		tags any
	)
	if req.Description != "" {
		desc = req.Description
	}
	if len(normalized) > 0 {
		raw, err := json.Marshal(normalized)
		if err != nil {
			fail(c, http.StatusBadRequest, "invalid_tags")
			return
		}
		tags = string(raw)
	}

	sess := currentSession(c)
	res, err := tx.ExecContext(ctx, `INSERT INTO video_item
		(creator_id, external_id, part_id, page_no, ingest_mode, created_by, title, part_title, description, tags_json, source_url, cc_ver)
		VALUES (?, ?, ?, ?, 'FILE_UPLOAD', ?, ?, ?, ?, ?, ?, 0)`,
		creatorID, externalID, partID, pageNo, sess.UserID, req.Title, req.PartTitle, desc, tags, req.SourceURL)
	if err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1062 {
			fail(c, http.StatusConflict, "already_exists")
			return
		}
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	videoID, err := res.LastInsertId()
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	// Indexed before the commit: an orphan meta document is harmless (no row
	// matches it), while a committed row without one would be unsearchable. The
	// document carries the tags too, so keyword search reaches them.
	if err := s.search.IndexMeta(uint64(videoID), req.Title, req.PartTitle, normalized,
		search.Meta{CreatorID: creatorID, Platform: creatorPlatform}); err != nil {
		fail(c, http.StatusInternalServerError, "search_error")
		return
	}

	groupID, ids, err := tasks.CreateGroup(ctx, tx, uint64(videoID), s.dagNodes(ctx,
		mediaUploadPayload{Driver: "upload", PartSize: uploadPartSize}))
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	s.hub.Publish(uint64(videoID))
	c.JSON(http.StatusCreated, gin.H{"id": videoID, "group_id": groupID, "tasks": ids})
}

func newExternalID(sourceURL string) string {
	if sourceURL != "" {
		sum := sha256.Sum256([]byte(sourceURL))
		return "url_" + hex.EncodeToString(sum[:])[:16]
	}
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return "up_" + h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

type uploadInitRequest struct {
	FileSHA256 string `json:"file_sha256"`
	TotalSize  int64  `json:"total_size"`
}

// uploadInit opens (or resumes) the S3 multipart session for the current MEDIA
// row. The file identity is immutable once recorded: a different sha256 is a
// file change, which this phase rejects.
func (s *Server) uploadInit(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	var req uploadInitRequest
	if err := c.ShouldBindJSON(&req); err != nil || !isSHA256Hex(req.FileSHA256) || req.TotalSize <= 0 {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}

	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	if !s.lockVideoOrFail(c, tx, videoID) {
		return
	}
	row, err := tasks.CurrentRow(ctx, tx, videoID, tasks.TypeMedia, true)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if row == nil {
		fail(c, http.StatusConflict, "no_media_task")
		return
	}
	if row.Status == tasks.StatusCancelled {
		fail(c, http.StatusConflict, "record_cancelled")
		return
	}
	cancelled, err := hasCancelledMember(ctx, tx, row.GroupID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if cancelled {
		fail(c, http.StatusConflict, "record_cancelled")
		return
	}

	payload, err := decodeUploadPayload(row.Payload)
	if err != nil || payload.Driver != "upload" {
		fail(c, http.StatusConflict, "not_upload_driver")
		return
	}
	if payload.FileSHA256 != "" && (payload.FileSHA256 != req.FileSHA256 || payload.TotalSize != req.TotalSize) {
		fail(c, http.StatusConflict, "file_mismatch")
		return
	}
	// A silent upload session is a failure, not a live lease: the row frees the
	// delete/retry gates once an hour passes without a part (§3.2).
	if row.Status == tasks.StatusRunning && time.Since(row.UpdatedAt) > uploadStall {
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_task SET status = ?, error_msg = 'UPLOAD_ABORT' WHERE id = ?",
			tasks.StatusFailed, row.ID); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		row.Status = tasks.StatusFailed
	}

	switch row.Status {
	case tasks.StatusPending, tasks.StatusRunning, tasks.StatusFailed:
	default:
		fail(c, http.StatusConflict, "invalid_state")
		return
	}

	if payload.FileSHA256 == "" {
		payload.FileSHA256 = req.FileSHA256
		payload.TotalSize = req.TotalSize
	}
	if payload.PartSize <= 0 {
		payload.PartSize = uploadPartSize
	}

	key := uploadStagingKey(videoID)
	// The multipart upload is opened on tmp staging for both complete paths: its
	// key is fixed at CreateMultipartUpload and the sequential hash state is not
	// known yet. The sequential path still verifies before CompleteMultipart, and
	// only the verified object is copied to perm; the permanent bucket never sees
	// an unverified assembly.
	if payload.UploadID == "" {
		id, err := s.blob.CreateMultipart(ctx, s.blob.Tmp, key)
		if err != nil {
			fail(c, http.StatusBadGateway, "storage_error")
			return
		}
		payload.UploadID = id
	}

	raw, _ := json.Marshal(payload)
	res, err := tx.ExecContext(ctx,
		"UPDATE video_task SET status = ?, payload_json = ? WHERE id = ? AND status = ?",
		tasks.StatusRunning, string(raw), row.ID, row.Status)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// The row lock is held, so this only fires if the row changed state in a
		// way the early switch did not expect; never overwrite a terminal row.
		fail(c, http.StatusConflict, "not_running")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	parts, err := s.blob.ListParts(ctx, s.blob.Tmp, key, payload.UploadID)
	if err != nil {
		// The session may have been reclaimed by the 1d abort lifecycle; abort
		// whatever remains of it, then open a fresh session and let the client
		// resend every part. The previous HashState is meaningless for a new
		// session and would make uploadChunk think later parts are out of order.
		_ = s.blob.AbortMultipart(ctx, s.blob.Tmp, key, payload.UploadID)
		newID, cerr := s.blob.CreateMultipart(ctx, s.blob.Tmp, key)
		if cerr != nil {
			fail(c, http.StatusBadGateway, "storage_error")
			return
		}
		payload.UploadID = newID
		payload.HashState, payload.HashNext, payload.HashBytes = "", 0, 0
		raw, _ := json.Marshal(payload)
		res, uerr := s.db.ExecContext(ctx,
			"UPDATE video_task SET payload_json = ? WHERE id = ? AND status = ?",
			string(raw), row.ID, tasks.StatusRunning)
		if uerr != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			_ = s.blob.AbortMultipart(ctx, s.blob.Tmp, key, newID)
			fail(c, http.StatusConflict, "not_running")
			return
		}
		parts = nil
	}

	if len(parts) == 0 {
		if payload.HashState == "" {
			if st, ok := freshUploadHashState(); ok {
				payload.HashState, payload.HashNext, payload.HashBytes = st, 1, 0
			}
		}
	} else {
		// Resuming an upload that already has parts: the running state cannot be
		// rebuilt from S3, so complete falls back to the assembled-object hash.
		payload.HashState, payload.HashNext, payload.HashBytes = "", 0, 0
	}
	if raw, merr := json.Marshal(payload); merr == nil {
		res, uerr := s.db.ExecContext(ctx,
			"UPDATE video_task SET payload_json = ? WHERE id = ? AND status = ?",
			string(raw), row.ID, tasks.StatusRunning)
		if uerr != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if n, _ := res.RowsAffected(); n == 0 {
			fail(c, http.StatusConflict, "not_running")
			return
		}
	}
	s.live.Set(ctx, row.ID, 0, "等待上传分片")
	s.live.Log(ctx, row.GroupID, row.ID, row.Type, "info", "上传会话已就绪")
	s.hub.Publish(videoID)
	c.JSON(http.StatusOK, gin.H{
		"upload_id":     payload.UploadID,
		"part_size":     payload.PartSize,
		"total_size":    payload.TotalSize,
		"total_parts":   totalParts(payload.TotalSize, payload.PartSize),
		"missing_parts": missingParts(payload.TotalSize, payload.PartSize, parts),
	})
}

// uploadChunk proxies one browser slice to S3 UploadPart.
func (s *Server) uploadChunk(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}
	part, err := strconv.Atoi(c.Param("idx"))
	if err != nil || part < 1 || part > 10000 {
		fail(c, http.StatusBadRequest, "invalid_part")
		return
	}

	ctx := c.Request.Context()
	row, err := tasks.CurrentRow(ctx, s.db, videoID, tasks.TypeMedia, false)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if row == nil {
		fail(c, http.StatusConflict, "not_running")
		return
	}
	if row.Status == tasks.StatusDone {
		var mv sql.NullInt64
		if qerr := s.db.QueryRowContext(ctx, "SELECT media_ver FROM video_item WHERE id = ?", videoID).Scan(&mv); qerr == nil && mv.Valid && uint64(mv.Int64) == row.ID {
			c.JSON(http.StatusOK, gin.H{"video_id": videoID, "media_ver": row.ID, "promoted": []string{}})
			return
		}
		fail(c, http.StatusConflict, "not_running")
		return
	}
	if row.Status != tasks.StatusRunning {
		fail(c, http.StatusConflict, "not_running")
		return
	}
	payload, err := decodeUploadPayload(row.Payload)
	if err != nil || payload.UploadID == "" {
		fail(c, http.StatusConflict, "not_initialized")
		return
	}

	// Buffer the slice: S3 needs a known Content-Length for UploadPart, and the
	// browser gives us a stream. The bound is the 8 MiB part size.
	body := http.MaxBytesReader(c.Writer, c.Request.Body, uploadPartSize+1)
	buf, err := io.ReadAll(body)
	if err != nil {
		fail(c, http.StatusRequestEntityTooLarge, "part_too_large")
		return
	}
	if int64(len(buf)) > uploadPartSize {
		fail(c, http.StatusRequestEntityTooLarge, "part_too_large")
		return
	}
	etag, err := s.blob.UploadPart(ctx, s.blob.Tmp, uploadStagingKey(videoID), payload.UploadID, int32(part), bytes.NewReader(buf))
	if err != nil {
		slog.Error("upload part", "part", part, "video_id", videoID, "err", err)
		fail(c, http.StatusBadGateway, "storage_error")
		return
	}
	tx, terr := s.db.BeginTx(ctx, nil)
	if terr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()
	var (
		curStatus string
		curRaw    []byte
	)
	if qerr := tx.QueryRowContext(ctx,
		"SELECT status, payload_json FROM video_task WHERE id = ? FOR UPDATE", row.ID).
		Scan(&curStatus, &curRaw); qerr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if curStatus == tasks.StatusRunning {
		cur, derr := decodeUploadPayload(curRaw)
		if derr == nil && cur.UploadID == payload.UploadID {
			if st, next, delta, ok := applyHashChunk(cur.HashState, cur.HashNext, part, buf); ok {
				cur.HashState, cur.HashNext = st, next
				cur.HashBytes += delta
			} else {
				cur.HashState, cur.HashNext, cur.HashBytes = "", 0, 0
			}
			raw, merr := json.Marshal(cur)
			if merr != nil {
				fail(c, http.StatusInternalServerError, "db_error")
				return
			}
			if _, uerr := tx.ExecContext(ctx,
				"UPDATE video_task SET payload_json = ?, updated_at = NOW(3) WHERE id = ?", string(raw), row.ID); uerr != nil {
				fail(c, http.StatusInternalServerError, "db_error")
				return
			}
		} else if _, uerr := tx.ExecContext(ctx, "UPDATE video_task SET updated_at = NOW(3) WHERE id = ?", row.ID); uerr != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
	}
	if cerr := tx.Commit(); cerr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if payload.TotalSize > 0 && payload.PartSize > 0 {
		pct := int(float64(part) * float64(payload.PartSize) * 100 / float64(payload.TotalSize))
		if pct > 99 {
			pct = 99
		}
		s.live.Set(ctx, row.ID, pct, fmt.Sprintf("已上传分片 %d", part))
		if pct%10 == 0 {
			s.live.Log(ctx, row.GroupID, row.ID, row.Type, "info", fmt.Sprintf("已上传 %d%%（分片 %d）", pct, part))
		}
	}
	c.JSON(http.StatusOK, gin.H{"part_number": part, "etag": etag})
}

// uploadComplete assembles the object, verifies the whole-file digest and then
// flips media_ver, promoting FRAMES and ASR.
func (s *Server) uploadComplete(c *gin.Context) {
	videoID, ok := s.videoIDParam(c)
	if !ok {
		return
	}

	ctx := c.Request.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	if !s.lockVideoOrFail(c, tx, videoID) {
		return
	}
	row, err := tasks.CurrentRow(ctx, tx, videoID, tasks.TypeMedia, true)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if row == nil {
		fail(c, http.StatusNotFound, "not_found")
		return
	}
	if row.Status == tasks.StatusDone {
		// closeTask is idempotent for a row that already left RUNNING; a repeated
		// complete must not re-run the multipart checks (§3.2). A later media redo
		// can advance media_ver, so only the row that actually produced the current
		// object may answer duplicate: otherwise this call is a stale retry.
		var mediaVer sql.NullInt64
		if err := tx.QueryRowContext(ctx, "SELECT media_ver FROM video_item WHERE id = ?", videoID).Scan(&mediaVer); err != nil {
			_ = tx.Rollback()
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		_ = tx.Rollback()
		if !mediaVer.Valid || uint64(mediaVer.Int64) != row.ID {
			fail(c, http.StatusConflict, "superseded")
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"video_id":  videoID,
			"media_ver": mediaVer.Int64,
			"duplicate": true,
		})
		return
	}
	if row.Status != tasks.StatusRunning {
		fail(c, http.StatusConflict, "not_running")
		return
	}
	payload, err := decodeUploadPayload(row.Payload)
	if err != nil || payload.UploadID == "" || payload.FileSHA256 == "" {
		fail(c, http.StatusConflict, "not_initialized")
		return
	}

	s.live.Set(ctx, row.ID, 99, "校验并合并分片")
	s.live.Log(ctx, row.GroupID, row.ID, row.Type, "info", "开始校验并合并分片")
	staging := uploadStagingKey(videoID)
	finalKey := mediaKey(videoID)
	assembled := false
	parts, err := s.blob.ListParts(ctx, s.blob.Tmp, staging, payload.UploadID)
	if err != nil {
		// The multipart session may already have been completed by a previous
		// complete call whose response was lost. Two interrupted states are
		// recoverable, both validated against the declared digest and size:
		// perm already holds the file (interrupted after CopyObject), or only
		// the completed staging object exists (interrupted before CopyObject).
		recovered := false
		if digest, size, oerr := s.blob.ObjectSHA256(ctx, s.blob.Perm, finalKey); oerr == nil &&
			size == payload.TotalSize && digest == payload.FileSHA256 {
			recovered = true
		} else if digest, size, oerr := s.blob.ObjectSHA256(ctx, s.blob.Tmp, staging); oerr == nil &&
			size == payload.TotalSize && digest == payload.FileSHA256 {
			if cerr := s.blob.CopyObject(ctx, s.blob.Tmp, staging, s.blob.Perm, finalKey); cerr != nil {
				slog.Error("upload complete recover staging copy", "video_id", videoID, "err", cerr)
				fail(c, http.StatusBadGateway, "storage_error")
				return
			}
			recovered = true
		}
		if !recovered {
			fail(c, http.StatusConflict, "upload_session_lost")
			return
		}
		_ = s.blob.Delete(ctx, s.blob.Tmp, staging)
		_ = s.blob.AbortMultipart(ctx, s.blob.Tmp, staging, payload.UploadID)
		assembled = true
		slog.Info("upload complete recovered assembled object", "video_id", videoID)
	}
	if !assembled {
		var got int64
		for _, p := range parts {
			if p.Size != nil {
				got += *p.Size
			}
		}
		if got != payload.TotalSize {
			fail(c, http.StatusConflict, fmt.Sprintf("incomplete:%d/%d", got, payload.TotalSize))
			return
		}

		preVerified := false
		if payload.HashState != "" && payload.HashBytes == payload.TotalSize {
			if sum, ok := hashStateDigest(payload.HashState); ok {
				if sum != payload.FileSHA256 {
					// The parts can never assemble into the declared file: abort the
					// multipart session before S3 ever produces an object (§6.4).
					_ = s.blob.AbortMultipart(ctx, s.blob.Tmp, staging, payload.UploadID)
					_ = tx.Rollback()
					s.failUploadMedia(ctx, row.ID, videoID, "sha256_mismatch")
					fail(c, http.StatusConflict, "sha256_mismatch")
					return
				}
				preVerified = true
				slog.Info("upload complete sha256 verified pre-assembly", "video_id", videoID)
			}
		}

		if err := s.blob.CompleteMultipart(ctx, s.blob.Tmp, staging, payload.UploadID); err != nil {
			fail(c, http.StatusBadGateway, "storage_error")
			return
		}

		if !preVerified {
			digest, size, err := s.blob.ObjectSHA256(ctx, s.blob.Tmp, staging)
			if err != nil {
				// The multipart session is already complete, so the only recoverable
				// state is to drop the unverified staging object and fail the MEDIA row;
				// a retry then re-inits a fresh session (§3.1⑤).
				_ = s.blob.Delete(ctx, s.blob.Tmp, staging)
				_ = tx.Rollback()
				s.failUploadMedia(ctx, row.ID, videoID, "storage_error")
				fail(c, http.StatusBadGateway, "storage_error")
				return
			}
			if size != payload.TotalSize || digest != payload.FileSHA256 {
				// Out-of-order retries lose the running state, so the assembled object
				// is still verified here; a mismatch never flips media_ver.
				_ = s.blob.Delete(ctx, s.blob.Tmp, staging)
				_ = tx.Rollback()
				s.failUploadMedia(ctx, row.ID, videoID, "sha256_mismatch")
				fail(c, http.StatusConflict, "sha256_mismatch")
				return
			}
		}

		if err := s.blob.CopyObject(ctx, s.blob.Tmp, staging, s.blob.Perm, finalKey); err != nil {
			_ = s.blob.Delete(ctx, s.blob.Tmp, staging)
			_ = tx.Rollback()
			s.failUploadMedia(ctx, row.ID, videoID, "storage_error")
			fail(c, http.StatusBadGateway, "storage_error")
			return
		}
		_ = s.blob.Delete(ctx, s.blob.Tmp, staging)
	}

	// Upload/complete is the HTTP closeTask driver: release the row lock and let
	// the shared orchestrator apply facts and promote FRAMES/ASR, so repeated
	// complete calls and MQ TASK_DONE share one idempotent settlement path (§3.2).
	if err := tx.Rollback(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if s.orch == nil {
		s.failUploadMedia(ctx, row.ID, videoID, "orchestrator_unavailable")
		fail(c, http.StatusInternalServerError, "orchestrator_unavailable")
		return
	}
	if err := s.orch.Close(ctx, row.ID, nil, orchestrator.Result{}); err != nil {
		// Close already rolled back its own transaction; mark the row FAILED through
		// the same settlement path so FRAMES/ASR do not wait forever (§3.1⑤).
		slog.Error("upload complete close task", "task_id", row.ID, "err", err)
		s.failUploadMedia(ctx, row.ID, videoID, "close_failed")
		fail(c, http.StatusInternalServerError, "close_failed")
		return
	}
	var mediaVer sql.NullInt64
	if err := s.db.QueryRowContext(ctx, "SELECT media_ver FROM video_item WHERE id = ?", videoID).Scan(&mediaVer); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if !mediaVer.Valid || uint64(mediaVer.Int64) != row.ID {
		fail(c, http.StatusInternalServerError, "close_failed")
		return
	}

	s.live.Set(ctx, row.ID, 100, "上传完成")
	s.live.Log(ctx, row.GroupID, row.ID, row.Type, "info", "上传完成，媒体版本已生效")
	s.dispatchGroup(ctx, row.GroupID)
	s.hub.Publish(videoID)
	c.JSON(http.StatusOK, gin.H{
		"video_id":  videoID,
		"media_ver": row.ID,
		"promoted":  []string{tasks.TypeFrames, tasks.TypeASR},
	})
}

// failUploadMedia settles a failed upload through the shared closeTask path so
// the MEDIA row and its DAG descendants fail together (§3.1⑤), instead of
// leaving FRAMES/ASR waiting forever after a digest or storage failure.
func (s *Server) failUploadMedia(ctx context.Context, taskID, videoID uint64, reason string) {
	if s.live != nil {
		var groupID uint64
		if err := s.db.QueryRowContext(ctx, "SELECT group_id FROM video_task WHERE id = ?", taskID).Scan(&groupID); err == nil {
			s.live.Set(ctx, taskID, 0, "失败："+reason)
			s.live.Log(ctx, groupID, taskID, tasks.TypeMedia, "error", "上传失败："+reason)
		}
	}
	if s.orch == nil {
		_, _ = s.db.ExecContext(ctx,
			"UPDATE video_task SET status = ?, error_msg = ? WHERE id = ?",
			tasks.StatusFailed, reason, taskID)
		return
	}
	if err := s.orch.Close(ctx, taskID, errors.New(reason), orchestrator.Result{}); err != nil {
		slog.Error("upload failure close task", "task_id", taskID, "err", err)
		// Last-resort settlement: a retry can still recover the group from a
		// FAILED MEDIA row, but leaving it RUNNING would block both retry and
		// delete until the 24h stale sweep.
		_, _ = s.db.ExecContext(ctx,
			"UPDATE video_task SET status = ?, error_msg = ? WHERE id = ? AND status = ?",
			tasks.StatusFailed, reason, taskID, tasks.StatusRunning)
		return
	}
	s.hub.Publish(videoID)
}

type taskMemberView struct {
	ID           uint64  `json:"id"`
	Type         string  `json:"type"`
	Status       string  `json:"status"`
	RetryCount   int     `json:"retry_count"`
	ErrorMsg     *string `json:"error_msg"`
	Progress     int     `json:"progress"`
	ProgressText string  `json:"progress_text,omitempty"`
}

type taskGroupView struct {
	GroupID     uint64           `json:"group_id"`
	VideoItemID uint64           `json:"video_item_id"`
	EntryType   string           `json:"entry_type"`
	Status      string           `json:"status"`
	Title       string           `json:"title"`
	CreatorName string           `json:"creator_name"`
	UpdatedAt   string           `json:"updated_at"`
	Members     []taskMemberView `json:"members"`

	latest time.Time
}

func (s *Server) listTasks(c *gin.Context) {
	ctx := c.Request.Context()
	var videoID uint64
	if raw := c.Query("video_item_id"); raw != "" {
		parsed, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			fail(c, http.StatusBadRequest, "invalid_video_item_id")
			return
		}
		videoID = parsed
	}

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if page < 1 {
		page = 1
	}
	size, _ := strconv.Atoi(c.DefaultQuery("size", "20"))
	if size < 1 {
		size = 20
	}
	if size > 100 {
		size = 100
	}

	where := " WHERE (? = 0 OR t.video_item_id = ?)"
	var total int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(DISTINCT t.group_id) FROM video_task t"+where, videoID, videoID).Scan(&total); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if total == 0 {
		c.JSON(http.StatusOK, gin.H{"items": []taskGroupView{}, "total": 0, "page": page, "size": size})
		return
	}
	maxPage := (total + size - 1) / size
	if page > maxPage {
		page = maxPage
	}
	offset := (page - 1) * size

	// Paginate by group_id, never by task row: a page must not end inside a
	// group, otherwise its aggregate status and member list would be wrong.
	idRows, err := s.db.QueryContext(ctx,
		"SELECT t.group_id FROM video_task t"+where+
			" GROUP BY t.group_id ORDER BY t.group_id DESC LIMIT ? OFFSET ?",
		videoID, videoID, size, offset)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	groupIDs := make([]uint64, 0, size)
	for idRows.Next() {
		var gid uint64
		if err := idRows.Scan(&gid); err != nil {
			_ = idRows.Close()
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		groupIDs = append(groupIDs, gid)
	}
	_ = idRows.Close()
	if err := idRows.Err(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if len(groupIDs) == 0 {
		c.JSON(http.StatusOK, gin.H{"items": []taskGroupView{}, "total": total, "page": page, "size": size})
		return
	}

	marks := make([]string, 0, len(groupIDs))
	args := make([]any, 0, len(groupIDs))
	for _, gid := range groupIDs {
		marks = append(marks, "?")
		args = append(args, gid)
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT t.id, t.video_item_id, t.task_type, t.group_id, t.status, t.retry_count, t.error_msg, "+
			"COALESCE(v.title, ''), COALESCE(c.name, ''), t.updated_at "+
			"FROM video_task t LEFT JOIN video_item v ON v.id = t.video_item_id "+
			"LEFT JOIN creator c ON c.id = v.creator_id "+
			"WHERE t.group_id IN ("+strings.Join(marks, ",")+") ORDER BY t.group_id DESC, t.id ASC",
		args...)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = rows.Close() }()

	order := make([]uint64, 0, len(groupIDs))
	groups := make(map[uint64]*taskGroupView, len(groupIDs))
	for rows.Next() {
		var (
			m       taskMemberView
			gid     uint64
			itemID  uint64
			errMsg  sql.NullString
			title   string
			creator string
			updated time.Time
		)
		if err := rows.Scan(&m.ID, &itemID, &m.Type, &gid, &m.Status, &m.RetryCount, &errMsg, &title, &creator, &updated); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if errMsg.Valid {
			m.ErrorMsg = &errMsg.String
		}
		g, ok := groups[gid]
		if !ok {
			g = &taskGroupView{GroupID: gid, VideoItemID: itemID, Title: title, CreatorName: creator, latest: updated}
			g.UpdatedAt = updated.Format(time.RFC3339)
			groups[gid] = g
			order = append(order, gid)
		} else if updated.After(g.latest) {
			g.latest = updated
			g.UpdatedAt = updated.Format(time.RFC3339)
		}
		g.Members = append(g.Members, m)
	}
	if err := rows.Err(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	taskIDs := make([]uint64, 0, len(groups)*3)
	for _, g := range groups {
		for _, m := range g.Members {
			taskIDs = append(taskIDs, m.ID)
		}
	}
	liveProgress := s.live.ProgressFor(ctx, taskIDs)
	for _, g := range groups {
		for i := range g.Members {
			if p, ok := liveProgress[g.Members[i].ID]; ok {
				g.Members[i].Progress = p.Percent
				g.Members[i].ProgressText = p.Text
			}
		}
	}

	// A failed record is retryable only when every FAILED member is still the
	// current slot row for its (video, type) and the record was not cancelled.
	current := make(map[string]uint64)
	videoSet := make(map[uint64]bool)
	for _, g := range groups {
		videoSet[g.VideoItemID] = true
	}
	if len(videoSet) > 0 {
		args := make([]any, 0, len(videoSet))
		marks := make([]string, 0, len(videoSet))
		for id := range videoSet {
			args = append(args, id)
			marks = append(marks, "?")
		}
		q := "SELECT video_item_id, task_type, MAX(id) FROM video_task WHERE video_item_id IN (" +
			strings.Join(marks, ",") + ") GROUP BY video_item_id, task_type"
		if slotRows, serr := s.db.QueryContext(ctx, q, args...); serr == nil {
			for slotRows.Next() {
				var (
					vid uint64
					typ string
					mid uint64
				)
				if slotRows.Scan(&vid, &typ, &mid) == nil {
					current[fmt.Sprintf("%d:%s", vid, typ)] = mid
				}
			}
			if rerr := slotRows.Err(); rerr != nil {
				slog.Warn("task slot scan", "err", rerr)
			}
			_ = slotRows.Close()
		}
	}

	items := make([]taskGroupView, 0, len(order))
	for _, gid := range order {
		g := groups[gid]
		if len(g.Members) > 0 {
			// The lowest row id is the entry that identified the operation target.
			g.EntryType = g.Members[0].Type
		}
		g.Status = aggregateStatus(g, current)
		items = append(items, *g)
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total, "page": page, "size": size})
}

func aggregateStatus(g *taskGroupView, current map[string]uint64) string {
	var (
		active int
		failed int
		done   int
		cancel int
	)
	for _, m := range g.Members {
		switch m.Status {
		case tasks.StatusFailed:
			failed++
		case tasks.StatusCancelled:
			cancel++
		case tasks.StatusDone:
			done++
		default:
			active++
		}
	}
	switch {
	case active > 0:
		return "processing"
	case cancel > 0:
		return "cancelled"
	case failed > 0:
		for _, m := range g.Members {
			if m.Status == tasks.StatusFailed && current[fmt.Sprintf("%d:%s", g.VideoItemID, m.Type)] != m.ID {
				return "failed"
			}
		}
		return "failed_retryable"
	case done > 0:
		return "done"
	default:
		return "cancelled"
	}
}

func (s *Server) videoIDParam(c *gin.Context) (uint64, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		fail(c, http.StatusBadRequest, "invalid_id")
		return 0, false
	}
	return id, true
}

func (s *Server) lockVideoOrFail(c *gin.Context, tx *sql.Tx, videoID uint64) bool {
	if err := tasks.LockVideo(c.Request.Context(), tx, videoID); err != nil {
		if errors.Is(err, tasks.ErrVideoNotFound) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return false
	}
	return true
}

func mediaKey(videoID uint64) string {
	return fmt.Sprintf("media/%d/video.m4s", videoID)
}

// uploadStagingKey is the tmp-bucket multipart target; the permanent media key
// only receives the object after the whole-file SHA-256 matched.
func uploadStagingKey(videoID uint64) string {
	return fmt.Sprintf("items/%d/upload.m4s", videoID)
}

func decodeUploadPayload(raw []byte) (mediaUploadPayload, error) {
	var p mediaUploadPayload
	if len(raw) == 0 {
		return p, errors.New("empty payload")
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, err
	}
	return p, nil
}

func hasCancelledMember(ctx context.Context, q tasks.Queryer, groupID uint64) (bool, error) {
	var n int
	if err := q.QueryRowContext(ctx, "SELECT COUNT(*) FROM video_task WHERE group_id = ? AND status = ?", groupID, tasks.StatusCancelled).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

func totalParts(total, partSize int64) int {
	if partSize <= 0 {
		return 0
	}
	n := int(total / partSize)
	if total%partSize != 0 {
		n++
	}
	return n
}

func missingParts(total, partSize int64, have []types.Part) []int {
	existing := make(map[int32]struct{}, len(have))
	for _, p := range have {
		if p.PartNumber != nil {
			existing[*p.PartNumber] = struct{}{}
		}
	}
	missing := make([]int, 0, totalParts(total, partSize))
	for i := 1; i <= totalParts(total, partSize); i++ {
		if _, ok := existing[int32(i)]; !ok {
			missing = append(missing, i)
		}
	}
	sort.Ints(missing)
	return missing
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
