package httpapi

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"upseek/internal/blob"
	"upseek/internal/cas"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/search"
	"upseek/internal/tasks"
)

const (
	// uploadSessionTTL is strictly shorter than S3's 24h AbortIncompleteMultipartUpload
	// lifecycle rule so an active Redis session never outlives its S3 UploadId.
	uploadSessionTTL    = 12 * time.Hour
	uploadCASGrace      = uploadSessionTTL + 30*time.Minute
	uploadCompletedTTL  = 1 * time.Hour
	uploadCompletingTTL = 2 * time.Minute
	maxUploadTotalSize  = int64(32) << 30 // 32 GiB (<= 4096 * 8 MiB parts)
	maxSmallJSONBody    = int64(64) << 10 // 64 KiB for metadata/control JSON
)

type uploadSession struct {
	SessionID        string            `json:"session_id"`
	UserID           uint64            `json:"user_id"`
	CreatorID        uint64            `json:"creator_id"`
	SourceURL        string            `json:"source_url,omitempty"`
	PartID           string            `json:"part_id,omitempty"`
	PageNo           int               `json:"page_no,omitempty"`
	FileSHA256       string            `json:"file_sha256"`
	TotalSize        int64             `json:"total_size"`
	PartSize         int64             `json:"part_size"`
	S3UploadID       string            `json:"s3_upload_id,omitempty"`
	Instant          bool              `json:"instant"`
	CompletedVideoID uint64            `json:"completed_video_id,omitempty"`
	CompletedGroupID uint64            `json:"completed_group_id,omitempty"`
	CompletedTasks   map[string]uint64 `json:"completed_tasks,omitempty"`
}

type existingVideoHint struct {
	ID          uint64 `json:"id"`
	Title       string `json:"title"`
	CreatorID   uint64 `json:"creator_id"`
	CreatorName string `json:"creator_name"`
}

type uploadInitRequest struct {
	CreatorID       uint64 `json:"creator_id"`
	SourceURL       string `json:"source_url"`
	PartID          string `json:"part_id"`
	PageNo          int    `json:"page_no"`
	FileSHA256      string `json:"file_sha256"`
	TotalSize       int64  `json:"total_size"`
	ResumeSessionID string `json:"resume_session_id"`
}

type uploadCompleteRequest struct {
	CreatorID      uint64   `json:"creator_id"`
	Title          string   `json:"title"`
	PartTitle      string   `json:"part_title"`
	Description    string   `json:"description"`
	Tags           []string `json:"tags"`
	SourceURL      *string  `json:"source_url"`
	PartID         *string  `json:"part_id"`
	PageNo         *int     `json:"page_no"`
	ForceDuplicate bool     `json:"force_duplicate"`
}

func uploadSessKey(sessionID string) string {
	return "upseek:upload:sess:" + sessionID
}

func uploadCompletingKey(sessionID string) string {
	return "upseek:upload:completing:" + sessionID
}

func isValidUploadSessionID(id string) bool {
	if !strings.HasPrefix(id, "u_") || len(id) < 4 || len(id) > 80 {
		return false
	}
	for i := 2; i < len(id); i++ {
		ch := id[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			continue
		}
		return false
	}
	return true
}

func (s *Server) loadUploadSession(ctx context.Context, sessionID string) (*uploadSession, error) {
	raw, err := s.core.Get(ctx, uploadSessKey(sessionID)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var us uploadSession
	if err := json.Unmarshal(raw, &us); err != nil {
		return nil, err
	}
	return &us, nil
}

func (s *Server) saveUploadSession(ctx context.Context, us *uploadSession, ttl time.Duration) error {
	raw, err := json.Marshal(us)
	if err != nil {
		return err
	}
	return s.core.Set(ctx, uploadSessKey(us.SessionID), raw, ttl).Err()
}

// uploadInit performs read-only creator/source preflight, probes CAS for instant
// upload (returning existing_video when already archived for soft confirmation),
// or opens/resumes a pure-byte S3 Multipart session in redis-core without
// creating any video_item or video_task rows (DESIGN_v2 §3.3, §6.4).
func (s *Server) uploadInit(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSmallJSONBody)
	var req uploadInitRequest
	if err := c.ShouldBindJSON(&req); err != nil || req.TotalSize <= 0 {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	if req.TotalSize > maxUploadTotalSize {
		fail(c, http.StatusRequestEntityTooLarge, "file_too_large")
		return
	}
	if req.CreatorID == 0 {
		fail(c, http.StatusBadRequest, "creator_required")
		return
	}
	normSHA, validSHA := blob.NormalizeSHA256Hex(req.FileSHA256)
	if !validSHA {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}

	ctx := c.Request.Context()
	sess := currentSession(c)

	trimmedSourceURL := strings.TrimSpace(req.SourceURL)
	trimmedPartID := strings.TrimSpace(req.PartID)
	_, extID, partID, pageNo, status, errCode := s.validateUploadSource(ctx, req.CreatorID, trimmedSourceURL, trimmedPartID, req.PageNo)
	if errCode != "" {
		fail(c, status, errCode)
		return
	}
	if trimmedSourceURL != "" && extID != "" {
		existingID, qerr := s.findVideoByCreatorExtPart(ctx, req.CreatorID, extID, partID)
		if qerr != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if existingID > 0 {
			c.JSON(http.StatusConflict, gin.H{"error": "already_exists", "existing_video_id": existingID})
			return
		}
	}

	casSize, instantHit, err := cas.TouchInstantHit(ctx, s.db.DB, s.blob, normSHA, uploadCASGrace)
	if err != nil {
		slog.Error("upload init touch cas", "err", err)
		fail(c, http.StatusBadGateway, "storage_error")
		return
	}
	if instantHit && casSize > 0 && casSize != req.TotalSize {
		fail(c, http.StatusConflict, "size_mismatch")
		return
	}

	resumeID := strings.TrimSpace(req.ResumeSessionID)
	if instantHit {
		if isValidUploadSessionID(resumeID) {
			if prev, _ := s.loadUploadSession(ctx, resumeID); prev != nil && prev.UserID == sess.UserID && prev.CompletedVideoID == 0 {
				s.discardUploadSession(ctx, prev)
			}
		}
		rawHash, _ := cas.DecodeHex(normSHA)
		existingVid, qerr := s.findExistingVideoByHash(ctx, rawHash)
		if qerr != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}

		us := &uploadSession{
			SessionID:  "u_" + uuid.NewString(),
			UserID:     sess.UserID,
			CreatorID:  req.CreatorID,
			SourceURL:  trimmedSourceURL,
			PartID:     trimmedPartID,
			PageNo:     pageNo,
			FileSHA256: normSHA,
			TotalSize:  req.TotalSize,
			PartSize:   uploadPartSize,
			Instant:    true,
		}
		if err := s.saveUploadSession(ctx, us, uploadSessionTTL); err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		resp := gin.H{
			"session_id":    us.SessionID,
			"instant":       true,
			"part_size":     us.PartSize,
			"total_size":    us.TotalSize,
			"total_parts":   totalParts(us.TotalSize, us.PartSize),
			"missing_parts": []int{},
		}
		if existingVid != nil {
			resp["existing_video"] = existingVid
		}
		c.JSON(http.StatusOK, resp)
		return
	}

	if isValidUploadSessionID(resumeID) {
		prev, lerr := s.loadUploadSession(ctx, resumeID)
		if lerr == nil && prev != nil &&
			prev.UserID == sess.UserID &&
			prev.CompletedVideoID == 0 &&
			!prev.Instant &&
			prev.S3UploadID != "" &&
			prev.FileSHA256 == normSHA &&
			prev.TotalSize == req.TotalSize {
			stagingKey := blob.TmpUploadSessionKey(prev.SessionID)
			parts, perr := s.blob.ListParts(ctx, stagingKey, prev.S3UploadID)
			if perr == nil {
				prev.CreatorID = req.CreatorID
				prev.SourceURL = trimmedSourceURL
				prev.PartID = trimmedPartID
				prev.PageNo = pageNo
				_ = s.saveUploadSession(ctx, prev, uploadSessionTTL)
				c.JSON(http.StatusOK, gin.H{
					"session_id":    prev.SessionID,
					"instant":       false,
					"part_size":     prev.PartSize,
					"total_size":    prev.TotalSize,
					"total_parts":   totalParts(prev.TotalSize, prev.PartSize),
					"missing_parts": missingParts(prev.TotalSize, prev.PartSize, parts),
				})
				return
			}
			s.discardUploadSession(ctx, prev)
		}
	}

	sessionID := "u_" + uuid.NewString()
	stagingKey := blob.TmpUploadSessionKey(sessionID)
	s3UploadID, cerr := s.blob.CreateMultipart(ctx, stagingKey)
	if cerr != nil {
		fail(c, http.StatusBadGateway, "storage_error")
		return
	}

	us := &uploadSession{
		SessionID:  sessionID,
		UserID:     sess.UserID,
		CreatorID:  req.CreatorID,
		SourceURL:  trimmedSourceURL,
		PartID:     trimmedPartID,
		PageNo:     pageNo,
		FileSHA256: normSHA,
		TotalSize:  req.TotalSize,
		PartSize:   uploadPartSize,
		S3UploadID: s3UploadID,
		Instant:    false,
	}
	if err := s.saveUploadSession(ctx, us, uploadSessionTTL); err != nil {
		_ = s.blob.AbortMultipart(ctx, stagingKey, s3UploadID)
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"session_id":    us.SessionID,
		"instant":       false,
		"part_size":     us.PartSize,
		"total_size":    us.TotalSize,
		"total_parts":   totalParts(us.TotalSize, us.PartSize),
		"missing_parts": missingParts(us.TotalSize, us.PartSize, nil),
	})
}

// uploadChunk proxies one <=8MB slice directly to S3 UploadPart after verifying
// Redis session ownership—zero MySQL queries, zero distributed locks.
func (s *Server) uploadChunk(c *gin.Context) {
	sessionID := c.Param("session_id")
	if !isValidUploadSessionID(sessionID) {
		fail(c, http.StatusBadRequest, "invalid_session_id")
		return
	}
	part, err := strconv.Atoi(c.Param("idx"))
	if err != nil || part < 1 || part > 10000 {
		fail(c, http.StatusBadRequest, "invalid_part")
		return
	}

	ctx := c.Request.Context()
	us, err := s.loadUploadSession(ctx, sessionID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if us == nil {
		fail(c, http.StatusNotFound, "upload_session_not_found")
		return
	}
	if us.UserID != currentSession(c).UserID {
		fail(c, http.StatusForbidden, "forbidden")
		return
	}
	if us.CompletedVideoID != 0 || us.Instant || us.S3UploadID == "" {
		fail(c, http.StatusConflict, "invalid_state")
		return
	}

	partLimit := us.PartSize
	if partLimit <= 0 {
		partLimit = uploadPartSize
	}
	maxPart := totalParts(us.TotalSize, partLimit)
	if maxPart < 1 || part > maxPart {
		fail(c, http.StatusBadRequest, "invalid_part")
		return
	}
	expectedMax := partLimit
	if part == maxPart {
		expectedMax = us.TotalSize - int64(part-1)*partLimit
	}
	body := http.MaxBytesReader(c.Writer, c.Request.Body, expectedMax+1)
	buf, err := io.ReadAll(body)
	if err != nil || int64(len(buf)) > expectedMax {
		fail(c, http.StatusRequestEntityTooLarge, "part_too_large")
		return
	}
	if len(buf) == 0 || (part < maxPart && int64(len(buf)) != partLimit) {
		fail(c, http.StatusBadRequest, "invalid_part")
		return
	}

	etag, err := s.blob.UploadPart(ctx, blob.TmpUploadSessionKey(sessionID), us.S3UploadID, int32(part), bytes.NewReader(buf))
	if err != nil {
		slog.Error("upload part", "session_id", sessionID, "part", part, "err", err)
		fail(c, http.StatusBadGateway, "storage_error")
		return
	}

	_ = s.core.Expire(ctx, uploadSessKey(sessionID), uploadSessionTTL).Err()
	c.JSON(http.StatusOK, gin.H{"part_number": part, "etag": etag})
}

// uploadAbort cancels an in-progress upload session, aborting S3 Multipart and
// deleting the Redis session with zero MySQL residue.
func (s *Server) uploadAbort(c *gin.Context) {
	sessionID := c.Param("session_id")
	if !isValidUploadSessionID(sessionID) {
		fail(c, http.StatusBadRequest, "invalid_session_id")
		return
	}
	ctx := c.Request.Context()
	us, err := s.loadUploadSession(ctx, sessionID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if us == nil {
		c.JSON(http.StatusOK, gin.H{"aborted": true})
		return
	}
	if us.UserID != currentSession(c).UserID {
		fail(c, http.StatusForbidden, "forbidden")
		return
	}
	if us.CompletedVideoID != 0 {
		fail(c, http.StatusConflict, "already_completed")
		return
	}
	if n, _ := s.core.Exists(ctx, uploadCompletingKey(sessionID)).Result(); n > 0 {
		fail(c, http.StatusConflict, "complete_in_progress")
		return
	}
	s.discardUploadSession(ctx, us)
	c.JSON(http.StatusOK, gin.H{"aborted": true})
}

// uploadComplete verifies ground-truth SHA-256 on S3, promotes into CAS blobs/,
// performs soft content-deduplication confirmation ("串法 A"), atomically inserts
// video_item + {DEMUX, ASR, VISUAL[, SUMMARY]}, and dispatches DEMUX after commit.
func (s *Server) uploadComplete(c *gin.Context) {
	sessionID := c.Param("session_id")
	if !isValidUploadSessionID(sessionID) {
		fail(c, http.StatusBadRequest, "invalid_session_id")
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSmallJSONBody)
	var req uploadCompleteRequest
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Title) == "" {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}

	ctx := c.Request.Context()
	sess := currentSession(c)

	us, err := s.loadUploadSession(ctx, sessionID)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if us == nil {
		fail(c, http.StatusNotFound, "upload_session_not_found")
		return
	}
	if us.UserID != sess.UserID {
		fail(c, http.StatusForbidden, "forbidden")
		return
	}
	if us.CompletedVideoID != 0 {
		c.JSON(http.StatusOK, gin.H{
			"id":         us.CompletedVideoID,
			"group_id":   us.CompletedGroupID,
			"tasks":      us.CompletedTasks,
			"video_hash": us.FileSHA256,
			"duplicate":  true,
		})
		return
	}

	guardKey := uploadCompletingKey(sessionID)
	acquired, lerr := s.core.SetNX(ctx, guardKey, "1", uploadCompletingTTL).Result()
	if lerr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if !acquired {
		fail(c, http.StatusConflict, "complete_in_progress")
		return
	}
	defer func() { _ = s.core.Del(context.Background(), guardKey) }()

	// Re-read after guard acquisition in case a concurrent call just completed.
	us, err = s.loadUploadSession(ctx, sessionID)
	if err != nil || us == nil {
		fail(c, http.StatusNotFound, "upload_session_not_found")
		return
	}
	if us.CompletedVideoID != 0 {
		c.JSON(http.StatusOK, gin.H{
			"id":         us.CompletedVideoID,
			"group_id":   us.CompletedGroupID,
			"tasks":      us.CompletedTasks,
			"video_hash": us.FileSHA256,
			"duplicate":  true,
		})
		return
	}

	creatorID := req.CreatorID
	if creatorID == 0 {
		creatorID = us.CreatorID
	}
	if creatorID == 0 {
		fail(c, http.StatusBadRequest, "creator_required")
		return
	}

	rawSourceURL := us.SourceURL
	if req.SourceURL != nil {
		rawSourceURL = *req.SourceURL
	}
	rawPartID := us.PartID
	if req.PartID != nil {
		rawPartID = *req.PartID
	}
	rawPageNo := us.PageNo
	if req.PageNo != nil {
		rawPageNo = *req.PageNo
	}
	sourceURL := strings.TrimSpace(rawSourceURL)
	creatorPlatform, externalID, partID, pageNo, status, errCode := s.validateUploadSource(ctx, creatorID, sourceURL, rawPartID, rawPageNo)
	if errCode != "" {
		fail(c, status, errCode)
		return
	}
	if sourceURL != "" && externalID != "" {
		existingID, qerr := s.findVideoByCreatorExtPart(ctx, creatorID, externalID, partID)
		if qerr != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if existingID > 0 {
			c.JSON(http.StatusConflict, gin.H{"error": "already_exists", "existing_video_id": existingID})
			return
		}
	}

	var videoDigest []byte
	if us.Instant {
		casSize, hit, terr := cas.TouchInstantHit(ctx, s.db.DB, s.blob, us.FileSHA256, uploadCASGrace)
		if terr != nil {
			fail(c, http.StatusBadGateway, "storage_error")
			return
		}
		if !hit || (casSize > 0 && casSize != us.TotalSize) {
			fail(c, http.StatusConflict, "instant_blob_missing")
			return
		}
		videoDigest, _ = cas.DecodeHex(us.FileSHA256)
	} else {
		staging := blob.TmpUploadSessionKey(sessionID)
		var partsErr error
		var partsListed bool
		if us.S3UploadID != "" {
			parts, perr := s.blob.ListParts(ctx, staging, us.S3UploadID)
			partsErr = perr
			if perr == nil {
				partsListed = true
				var got int64
				for _, p := range parts {
					if p.Size != nil {
						got += *p.Size
					}
				}
				if got != us.TotalSize {
					fail(c, http.StatusConflict, fmt.Sprintf("incomplete:%d/%d", got, us.TotalSize))
					return
				}
				if cerr := s.blob.CompleteMultipart(ctx, staging, us.S3UploadID); cerr != nil {
					fail(c, http.StatusBadGateway, "storage_error")
					return
				}
				us.S3UploadID = ""
				digest, _, promErr := cas.PromoteWithOptions(ctx, s.db.DB, s.blob, staging, us.FileSHA256, us.TotalSize, true, true, uploadCASGrace)
				if errors.Is(promErr, cas.ErrDigestMismatch) {
					_ = s.core.Del(ctx, uploadSessKey(sessionID)).Err()
					fail(c, http.StatusConflict, "sha256_mismatch")
					return
				}
				if promErr != nil {
					slog.Error("upload complete cas promote", "session_id", sessionID, "err", promErr)
					_ = s.saveUploadSession(ctx, us, uploadSessionTTL)
					fail(c, http.StatusBadGateway, "storage_error")
					return
				}
				videoDigest = digest
			}
		}
		if !partsListed {
			if _, herr := s.blob.Head(ctx, staging); herr == nil {
				digest, _, promErr := cas.PromoteWithOptions(ctx, s.db.DB, s.blob, staging, us.FileSHA256, us.TotalSize, true, true, uploadCASGrace)
				if errors.Is(promErr, cas.ErrDigestMismatch) {
					_ = s.core.Del(ctx, uploadSessKey(sessionID)).Err()
					fail(c, http.StatusConflict, "sha256_mismatch")
					return
				}
				if promErr != nil {
					slog.Error("upload complete cas promote retry", "session_id", sessionID, "err", promErr)
					us.S3UploadID = ""
					_ = s.saveUploadSession(ctx, us, uploadSessionTTL)
					fail(c, http.StatusBadGateway, "storage_error")
					return
				}
				videoDigest = digest
			} else if casSize, hit, terr := cas.TouchInstantHit(ctx, s.db.DB, s.blob, us.FileSHA256, uploadCASGrace); terr == nil && hit && (casSize == 0 || casSize == us.TotalSize) {
				videoDigest, _ = cas.DecodeHex(us.FileSHA256)
			} else {
				if partsErr != nil {
					slog.Warn("upload session lost", "session_id", sessionID, "err", partsErr)
				}
				fail(c, http.StatusConflict, "upload_session_lost")
				return
			}
		}

		// Flip session to Instant=true so a follow-up force_duplicate=true call
		// after soft duplicate_content confirmation skips multipart assembly.
		us.Instant = true
		us.S3UploadID = ""
		_ = s.saveUploadSession(ctx, us, uploadSessionTTL)
	}

	if !req.ForceDuplicate {
		existingVid, qerr := s.findExistingVideoByHash(ctx, videoDigest)
		if qerr != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if existingVid != nil {
			c.JSON(http.StatusConflict, gin.H{
				"error":          "duplicate_content",
				"existing_video": existingVid,
			})
			return
		}
	}

	sessionExtID := "up_" + strings.TrimPrefix(sessionID, "u_")
	if externalID == "" {
		if sourceURL != "" {
			externalID = newExternalID(sourceURL)
		} else {
			externalID = sessionExtID
		}
	}
	if partID == "" {
		partID = externalID
	}

	title := strings.TrimSpace(req.Title)
	normalized := db.NormalizeTags(req.Tags)
	var (
		desc any
		tags any
	)
	if req.Description != "" {
		desc = req.Description
	}
	if len(normalized) > 0 {
		raw, merr := json.Marshal(normalized)
		if merr != nil {
			fail(c, http.StatusBadRequest, "invalid_tags")
			return
		}
		tags = string(raw)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `INSERT INTO video_item
		(creator_id, external_id, part_id, page_no, ingest_mode, created_by, title, part_title, description, tags_json, source_url, video_hash, cc_status)
		VALUES (?, ?, ?, ?, 'FILE_UPLOAD', ?, ?, ?, ?, ?, ?, ?, ?)`,
		creatorID, externalID, partID, pageNo, sess.UserID, title, req.PartTitle, desc, tags, sourceURL, videoDigest, tasks.TrackEmpty)
	if err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1062 {
			_ = tx.Rollback()
			existingID, _ := s.findVideoByCreatorExtPart(ctx, creatorID, externalID, partID)
			if existingID > 0 && externalID == sessionExtID {
				// Idempotent retry after DB commit succeeded but Redis save failed.
				groupID, taskIDs := s.loadLatestGroupForVideo(ctx, existingID)
				us.CompletedVideoID = existingID
				us.CompletedGroupID = groupID
				us.CompletedTasks = taskIDs
				_ = s.saveUploadSession(context.WithoutCancel(ctx), us, uploadCompletedTTL)
				c.JSON(http.StatusOK, gin.H{
					"id":         existingID,
					"group_id":   groupID,
					"tasks":      taskIDs,
					"video_hash": us.FileSHA256,
					"duplicate":  true,
				})
				return
			}
			if existingID > 0 {
				c.JSON(http.StatusConflict, gin.H{"error": "already_exists", "existing_video_id": existingID})
			} else {
				fail(c, http.StatusConflict, "already_exists")
			}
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

	groupID, taskIDs, err := tasks.CreateGroup(ctx, tx, uint64(videoID), s.demuxDAGNodes(ctx))
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	us.CompletedVideoID = uint64(videoID)
	us.CompletedGroupID = groupID
	us.CompletedTasks = taskIDs
	_ = s.saveUploadSession(context.WithoutCancel(ctx), us, uploadCompletedTTL)

	if s.search != nil {
		if err := s.search.IndexMeta(uint64(videoID), title, req.PartTitle, normalized,
			search.Meta{CreatorID: creatorID, Platform: creatorPlatform}); err != nil {
			slog.Error("index meta after upload complete", "video_id", videoID, "err", err)
		}
	}

	postCtx := context.WithoutCancel(ctx)
	s.dispatchGroup(postCtx, groupID)
	if s.hub != nil {
		s.hub.Publish(uint64(videoID))
	}
	c.JSON(http.StatusCreated, gin.H{
		"id":         videoID,
		"group_id":   groupID,
		"tasks":      taskIDs,
		"video_hash": us.FileSHA256,
	})
}

func (s *Server) discardUploadSession(ctx context.Context, us *uploadSession) {
	if us == nil {
		return
	}
	stagingKey := blob.TmpUploadSessionKey(us.SessionID)
	if s.blob != nil {
		if us.S3UploadID != "" {
			_ = s.blob.AbortMultipart(ctx, stagingKey, us.S3UploadID)
		}
		_ = s.blob.Delete(ctx, stagingKey)
	}
	_ = s.core.Del(ctx, uploadSessKey(us.SessionID)).Err()
}

func (s *Server) validateUploadSource(ctx context.Context, creatorID uint64, rawSourceURL, rawPartID string, rawPageNo int) (creatorPlatform, externalID, partID string, pageNo int, httpStatus int, errCode string) {
	var exists uint64
	if err := s.db.QueryRowContext(ctx,
		"SELECT id, platform FROM creator WHERE id = ?", creatorID,
	).Scan(&exists, &creatorPlatform); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", "", 0, http.StatusNotFound, "creator_not_found"
		}
		return "", "", "", 0, http.StatusInternalServerError, "db_error"
	}

	sourceURL := strings.TrimSpace(rawSourceURL)
	partID = strings.TrimSpace(rawPartID)
	pageNo = rawPageNo
	if pageNo < 1 {
		pageNo = 1
	}

	if sourceURL != "" {
		if !extractor.IsHTTPURL(sourceURL) {
			return "", "", "", 0, http.StatusBadRequest, "invalid_url"
		}
		if ext := s.extractors.For(sourceURL); ext != nil && ext.Platform() != "other" {
			ids, aerr := ext.Analyze(sourceURL)
			if aerr != nil {
				return "", "", "", 0, http.StatusBadRequest, "invalid_url"
			}
			if creatorPlatform != "" && creatorPlatform != "other" && creatorPlatform != ids.Platform {
				return "", "", "", 0, http.StatusBadRequest, "platform_mismatch"
			}
			externalID = ids.ExternalID
			if partID == "" && ids.PartID != "" {
				partID = ids.PartID
			}
			if rawPageNo < 1 && ids.PageNo > 0 {
				pageNo = ids.PageNo
			}
			if partID == "" {
				mctx, cancel := context.WithTimeout(ctx, 8*time.Second)
				meta, merr := ext.Meta(mctx, ids)
				cancel()
				if merr != nil {
					return "", "", "", 0, http.StatusBadGateway, "extractor_error"
				}
				if meta.PartID != "" {
					partID = meta.PartID
				}
			}
			if partID == "" {
				partID = externalID
			}
			return creatorPlatform, externalID, partID, pageNo, 0, ""
		}
		if creatorPlatform != "" && creatorPlatform != "other" {
			return "", "", "", 0, http.StatusBadRequest, "platform_mismatch"
		}
		externalID = newExternalID(sourceURL)
		if partID == "" {
			partID = externalID
		}
	}
	return creatorPlatform, externalID, partID, pageNo, 0, ""
}

func (s *Server) loadLatestGroupForVideo(ctx context.Context, videoID uint64) (uint64, map[string]uint64) {
	var groupID uint64
	_ = s.db.QueryRowContext(ctx,
		"SELECT COALESCE(MAX(group_id), 0) FROM video_task WHERE video_item_id = ?", videoID).Scan(&groupID)
	taskIDs := map[string]uint64{}
	if groupID == 0 {
		return 0, taskIDs
	}
	rows, err := s.db.QueryContext(ctx,
		"SELECT task_type, id FROM video_task WHERE group_id = ?", groupID)
	if err != nil {
		return groupID, taskIDs
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var typ string
		var id uint64
		if rows.Scan(&typ, &id) == nil {
			taskIDs[typ] = id
		}
	}
	return groupID, taskIDs
}

func (s *Server) findVideoByCreatorExtPart(ctx context.Context, creatorID uint64, externalID, partID string) (uint64, error) {
	if creatorID == 0 || externalID == "" || partID == "" {
		return 0, nil
	}
	var id uint64
	err := s.db.QueryRowContext(ctx,
		"SELECT id FROM video_item WHERE creator_id = ? AND external_id = ? AND part_id = ? LIMIT 1",
		creatorID, externalID, partID,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

func (s *Server) findExistingVideoByHash(ctx context.Context, rawHash []byte) (*existingVideoHint, error) {
	if len(rawHash) != 32 {
		return nil, nil
	}
	var h existingVideoHint
	err := s.db.QueryRowContext(ctx,
		"SELECT v.id, v.title, v.creator_id, COALESCE(c.name, '') "+
			"FROM video_item v LEFT JOIN creator c ON c.id = v.creator_id "+
			"WHERE v.video_hash = ? ORDER BY v.id DESC LIMIT 1",
		rawHash,
	).Scan(&h.ID, &h.Title, &h.CreatorID, &h.CreatorName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &h, nil
}
