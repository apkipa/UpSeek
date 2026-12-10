package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"upseek/internal/blob"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/objgc"
	"upseek/internal/search"
	"upseek/internal/tasks"
)

const (
	// uploadSessionTTL caps per-refresh Redis idle TTL.
	uploadSessionTTL = 12 * time.Hour
	// uploadMaxLifetime is strictly shorter than S3's non-sliding 24h
	// AbortIncompleteMultipartUpload lifecycle rule so a resumed Redis session
	// never outlives its S3 UploadId.
	uploadMaxLifetime   = 20 * time.Hour
	uploadCompletedTTL  = 1 * time.Hour
	uploadCompletingTTL = 2 * time.Minute
	uploadGuardRenew    = 30 * time.Second
	maxUploadTotalSize  = int64(32) << 30 // 32 GiB (<= 4096 * 8 MiB parts)
	maxSmallJSONBody    = int64(64) << 10 // 64 KiB for metadata/control JSON
	maxPresignBatch     = 128             // max UploadPart URLs signed per init/parts response
)

var (
	releaseUploadGuardScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("DEL", KEYS[1])
end
return 0
`)
	renewUploadGuardScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
	return redis.call("PEXPIRE", KEYS[1], ARGV[2])
end
return 0
`)
)

type uploadSession struct {
	SessionID        string            `json:"session_id"`
	UserID           uint64            `json:"user_id"`
	CreatorID        uint64            `json:"creator_id"`
	SourceURL        string            `json:"source_url,omitempty"`
	Filename         string            `json:"filename,omitempty"`
	ObjectKey        string            `json:"object_key"`
	FileSHA256       string            `json:"file_sha256"`
	TotalSize        int64             `json:"total_size"`
	PartSize         int64             `json:"part_size"`
	S3UploadID       string            `json:"s3_upload_id,omitempty"`
	CreatedAt        int64             `json:"created_at,omitempty"`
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
	Filename        string `json:"filename"`
	FileSHA256      string `json:"file_sha256"`
	TotalSize       int64  `json:"total_size"`
	ResumeSessionID string `json:"resume_session_id"`
}

type uploadSignPartsRequest struct {
	Parts []int `json:"parts"`
}

type uploadCompleteRequest struct {
	CreatorID   uint64   `json:"creator_id"`
	Title       string   `json:"title"`
	PartTitle   string   `json:"part_title"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
	SourceURL   *string  `json:"source_url"`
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

func sessionRemainingTTL(createdAt int64, now time.Time) time.Duration {
	if createdAt <= 0 {
		return uploadSessionTTL
	}
	rem := time.Unix(createdAt, 0).Add(uploadMaxLifetime).Sub(now)
	if rem <= 0 {
		return 0
	}
	if rem > uploadSessionTTL {
		return uploadSessionTTL
	}
	return rem
}

func (s *Server) acquireUploadGuard(ctx context.Context, sessionID string) (func(), bool, error) {
	guardKey := uploadCompletingKey(sessionID)
	token := uuid.NewString()
	acquired, err := s.core.SetNX(ctx, guardKey, token, uploadCompletingTTL).Result()
	if err != nil {
		return nil, false, err
	}
	if !acquired {
		return nil, false, nil
	}

	done := make(chan struct{})
	var (
		once sync.Once
		wg   sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(uploadGuardRenew)
		defer t.Stop()
		ttlMs := uploadCompletingTTL.Milliseconds()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				rctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = renewUploadGuardScript.Run(rctx, s.core, []string{guardKey}, token, ttlMs).Err()
				cancel()
			}
		}
	}()

	release := func() {
		once.Do(func() {
			close(done)
			wg.Wait()
			rctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = releaseUploadGuardScript.Run(rctx, s.core, []string{guardKey}, token).Err()
			cancel()
		})
	}
	return release, true, nil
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

func (s *Server) signPartURLs(objectKey, uploadID string, totalSize, partSize int64, partNumbers []int, now time.Time) map[int]string {
	limit := min(len(partNumbers), maxPresignBatch)
	out := make(map[int]string, limit)
	if s.blob == nil || objectKey == "" || uploadID == "" || limit <= 0 {
		return out
	}
	for _, p := range partNumbers[:limit] {
		sz := partByteSize(totalSize, partSize, p)
		if p < 1 || sz <= 0 {
			continue
		}
		if u := s.blob.PresignUploadPart(objectKey, uploadID, int32(p), sz, now, blob.PresignUploadPartTTL); u != "" {
			out[p] = u
		}
	}
	return out
}

// uploadInit performs read-only creator/source preflight, enforces 0-byte
// duplicate blocking against uk_creator_source and uk_video_hash (returning
// 409 already_exists with existing_video when already archived), or opens /
// resumes a direct-write S3 Multipart session in uploads/{uuid}.{ext} returning
// a window of presigned UploadPart PUT URLs (DESIGN_v2 §3.1, §3.3, §6.4).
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

	_, canonicalSourceURL, sourceKey, status, errCode := s.validateUploadSource(ctx, req.CreatorID, req.SourceURL)
	if errCode != "" {
		fail(c, status, errCode)
		return
	}

	if sourceKey != "" {
		existingSourceID, serr := s.findExistingVideoBySource(ctx, req.CreatorID, sourceKey)
		if serr != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		if existingSourceID > 0 {
			c.JSON(http.StatusConflict, gin.H{
				"error":             "already_exists",
				"existing_video_id": existingSourceID,
			})
			return
		}
	}

	rawHash, _ := blob.DecodeSHA256Hex(normSHA)
	existingVid, qerr := s.findExistingVideoByHash(ctx, rawHash)
	if qerr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	resumeID := strings.TrimSpace(req.ResumeSessionID)
	if existingVid != nil {
		if isValidUploadSessionID(resumeID) {
			s.tryDiscardSession(ctx, resumeID, sess.UserID)
		}
		c.JSON(http.StatusConflict, gin.H{
			"error":             "already_exists",
			"existing_video_id": existingVid.ID,
			"existing_video":    existingVid,
		})
		return
	}

	now := time.Now()
	if isValidUploadSessionID(resumeID) {
		if release, ok, gerr := s.acquireUploadGuard(ctx, resumeID); gerr == nil && ok {
			prev, lerr := s.loadUploadSession(ctx, resumeID)
			if lerr == nil && prev != nil &&
				prev.UserID == sess.UserID &&
				prev.CompletedVideoID == 0 &&
				prev.ObjectKey != "" &&
				prev.FileSHA256 == normSHA &&
				prev.TotalSize == req.TotalSize {
				partLimit := prev.PartSize
				if partLimit <= 0 {
					partLimit = uploadPartSize
				}
				// Case A: Multipart upload still open and within S3 24h lifecycle cutoff.
				if prev.S3UploadID != "" {
					remTTL := sessionRemainingTTL(prev.CreatedAt, now)
					if remTTL > 0 {
						parts, perr := s.blob.ListParts(ctx, prev.ObjectKey, prev.S3UploadID)
						if perr == nil {
							_ = objgc.ExtendStaged(ctx, s.db.DB, objgc.StageGrace, prev.ObjectKey)
							prev.CreatorID = req.CreatorID
							prev.SourceURL = canonicalSourceURL
							_ = s.saveUploadSession(ctx, prev, remTTL)
							missing := missingParts(prev.TotalSize, partLimit, parts)
							partURLs := s.signPartURLs(prev.ObjectKey, prev.S3UploadID, prev.TotalSize, partLimit, missing, now)
							release()
							c.JSON(http.StatusOK, gin.H{
								"session_id":    prev.SessionID,
								"part_size":     partLimit,
								"total_size":    prev.TotalSize,
								"total_parts":   totalParts(prev.TotalSize, partLimit),
								"missing_parts": missing,
								"part_urls":     partURLs,
							})
							return
						}
					}
					// S3UploadID expired or lost; check if object was already completed before discarding.
					if sz, herr := s.blob.Head(ctx, prev.ObjectKey); herr == nil && sz == prev.TotalSize {
						prev.S3UploadID = ""
						_ = objgc.ExtendStaged(ctx, s.db.DB, objgc.StageGrace, prev.ObjectKey)
						prev.CreatorID = req.CreatorID
						prev.SourceURL = canonicalSourceURL
						_ = s.saveUploadSession(ctx, prev, uploadSessionTTL)
						release()
						c.JSON(http.StatusOK, gin.H{
							"session_id":    prev.SessionID,
							"part_size":     partLimit,
							"total_size":    prev.TotalSize,
							"total_parts":   totalParts(prev.TotalSize, partLimit),
							"missing_parts": []int{},
							"part_urls":     map[int]string{},
						})
						return
					}
					s.discardUploadSessionLocked(ctx, prev)
				} else {
					// Case B: Multipart already completed (e.g. previous uploadComplete timed out).
					if sz, herr := s.blob.Head(ctx, prev.ObjectKey); herr == nil && sz == prev.TotalSize {
						_ = objgc.ExtendStaged(ctx, s.db.DB, objgc.StageGrace, prev.ObjectKey)
						prev.CreatorID = req.CreatorID
						prev.SourceURL = canonicalSourceURL
						_ = s.saveUploadSession(ctx, prev, uploadSessionTTL)
						release()
						c.JSON(http.StatusOK, gin.H{
							"session_id":    prev.SessionID,
							"part_size":     partLimit,
							"total_size":    prev.TotalSize,
							"total_parts":   totalParts(prev.TotalSize, partLimit),
							"missing_parts": []int{},
							"part_urls":     map[int]string{},
						})
						return
					}
					s.discardUploadSessionLocked(ctx, prev)
				}
			}
			release()
		}
	}

	sessionID := "u_" + uuid.NewString()
	objectKey := blob.UploadKey(uuid.NewString(), req.Filename)
	if err := objgc.Stage(ctx, s.db.DB, objgc.StageGrace, objectKey); err != nil {
		slog.Error("upload init stage objgc", "key", objectKey, "err", err)
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	s3UploadID, cerr := s.blob.CreateMultipart(ctx, objectKey)
	if cerr != nil {
		_ = objgc.Expedite(ctx, s.db.DB, objectKey)
		fail(c, http.StatusBadGateway, "storage_error")
		return
	}

	us := &uploadSession{
		SessionID:  sessionID,
		UserID:     sess.UserID,
		CreatorID:  req.CreatorID,
		SourceURL:  canonicalSourceURL,
		Filename:   strings.TrimSpace(req.Filename),
		ObjectKey:  objectKey,
		FileSHA256: normSHA,
		TotalSize:  req.TotalSize,
		PartSize:   uploadPartSize,
		S3UploadID: s3UploadID,
		CreatedAt:  now.Unix(),
	}
	if err := s.saveUploadSession(ctx, us, uploadSessionTTL); err != nil {
		_ = s.blob.AbortMultipart(ctx, objectKey, s3UploadID)
		_ = objgc.Expedite(ctx, s.db.DB, objectKey)
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}

	missing := missingParts(us.TotalSize, us.PartSize, nil)
	c.JSON(http.StatusOK, gin.H{
		"session_id":    us.SessionID,
		"part_size":     us.PartSize,
		"total_size":    us.TotalSize,
		"total_parts":   totalParts(us.TotalSize, us.PartSize),
		"missing_parts": missing,
		"part_urls":     s.signPartURLs(us.ObjectKey, us.S3UploadID, us.TotalSize, us.PartSize, missing, now),
	})
}

// uploadSignParts signs or refreshes up to maxPresignBatch UploadPart PUT URLs
// for an active multipart session (DESIGN_v2 §3.3, §6.4).
func (s *Server) uploadSignParts(c *gin.Context) {
	sessionID := c.Param("session_id")
	if !isValidUploadSessionID(sessionID) {
		fail(c, http.StatusBadRequest, "invalid_session_id")
		return
	}
	var req uploadSignPartsRequest
	if !decodeSmallStrictJSON(c, &req, true) {
		return
	}
	if len(req.Parts) > maxPresignBatch {
		fail(c, http.StatusBadRequest, "invalid_request")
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
	if us.CompletedVideoID != 0 || us.S3UploadID == "" || us.ObjectKey == "" {
		fail(c, http.StatusConflict, "invalid_state")
		return
	}

	now := time.Now()
	remTTL := sessionRemainingTTL(us.CreatedAt, now)
	if remTTL <= 0 {
		fail(c, http.StatusConflict, "upload_session_lost")
		return
	}

	partLimit := us.PartSize
	if partLimit <= 0 {
		partLimit = uploadPartSize
	}
	maxPart := totalParts(us.TotalSize, partLimit)
	if maxPart < 1 {
		fail(c, http.StatusConflict, "invalid_state")
		return
	}

	var targetParts []int
	if len(req.Parts) == 0 {
		parts, perr := s.blob.ListParts(ctx, us.ObjectKey, us.S3UploadID)
		if perr != nil {
			fail(c, http.StatusBadGateway, "storage_error")
			return
		}
		targetParts = missingParts(us.TotalSize, partLimit, parts)
	} else {
		seen := make(map[int]struct{}, len(req.Parts))
		targetParts = make([]int, 0, len(req.Parts))
		for _, p := range req.Parts {
			if p < 1 || p > maxPart {
				fail(c, http.StatusBadRequest, "invalid_part")
				return
			}
			if _, dup := seen[p]; !dup {
				seen[p] = struct{}{}
				targetParts = append(targetParts, p)
			}
		}
		sort.Ints(targetParts)
	}

	_ = s.core.Expire(ctx, uploadSessKey(sessionID), remTTL).Err()
	// UPDATE-only lease extension: guaranteed no-op if uploadComplete already disarmed the key.
	_ = objgc.ExtendStaged(ctx, s.db.DB, objgc.StageGrace, us.ObjectKey)
	c.JSON(http.StatusOK, gin.H{
		"part_urls": s.signPartURLs(us.ObjectKey, us.S3UploadID, us.TotalSize, partLimit, targetParts, now),
	})
}

// uploadAbort cancels an in-progress upload session under the completion guard,
// aborting S3 Multipart, expediting GC (never directly calling blob.Delete),
// and deleting the Redis session with zero MySQL business residue.
func (s *Server) uploadAbort(c *gin.Context) {
	sessionID := c.Param("session_id")
	if !isValidUploadSessionID(sessionID) {
		fail(c, http.StatusBadRequest, "invalid_session_id")
		return
	}
	ctx := c.Request.Context()
	release, ok, gerr := s.acquireUploadGuard(ctx, sessionID)
	if gerr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if !ok {
		fail(c, http.StatusConflict, "complete_in_progress")
		return
	}
	defer release()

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
	s.discardUploadSessionLocked(ctx, us)
	c.JSON(http.StatusOK, gin.H{"aborted": true})
}

// uploadComplete completes the direct-write S3 Multipart upload in uploads/{uuid}.{ext},
// verifies ground-truth SHA-256 against the declared digest, atomically inserts
// video_item (catching concurrent uk_video_hash / uk_creator_source 1062 cleanly)
// + disarms obj_gc_queue + creates {DEMUX, ASR, SPRITE, VISUAL[, SUMMARY]},
// and dispatches DEMUX.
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

	release, acquired, lerr := s.acquireUploadGuard(ctx, sessionID)
	if lerr != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	if !acquired {
		fail(c, http.StatusConflict, "complete_in_progress")
		return
	}
	defer release()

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
	if us.ObjectKey == "" {
		fail(c, http.StatusConflict, "upload_session_lost")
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
	creatorPlatform, sourceURL, sourceKey, status, errCode := s.validateUploadSource(ctx, creatorID, rawSourceURL)
	if errCode != "" {
		fail(c, status, errCode)
		return
	}

	partLimit := us.PartSize
	if partLimit <= 0 {
		partLimit = uploadPartSize
	}

	if us.S3UploadID != "" {
		parts, perr := s.blob.ListParts(ctx, us.ObjectKey, us.S3UploadID)
		if perr == nil {
			completedParts, gotBytes, partsOK := validateCompletedParts(us.TotalSize, partLimit, parts)
			if !partsOK {
				fail(c, http.StatusConflict, fmt.Sprintf("incomplete:%d/%d", gotBytes, us.TotalSize))
				return
			}
			if cerr := s.blob.CompleteMultipartWithParts(ctx, us.ObjectKey, us.S3UploadID, completedParts); cerr != nil {
				fail(c, http.StatusBadGateway, "storage_error")
				return
			}
			us.S3UploadID = ""
			_ = s.saveUploadSession(ctx, us, uploadSessionTTL)
		} else if _, herr := s.blob.Head(ctx, us.ObjectKey); herr != nil {
			slog.Warn("upload session lost", "session_id", sessionID, "err", perr)
			fail(c, http.StatusConflict, "upload_session_lost")
			return
		} else {
			us.S3UploadID = ""
			_ = s.saveUploadSession(ctx, us, uploadSessionTTL)
		}
	}

	actualSHA, actualSize, hErr := s.blob.ObjectSHA256(ctx, us.ObjectKey)
	if hErr != nil {
		if blob.IsNotFound(hErr) {
			fail(c, http.StatusConflict, "upload_session_lost")
			return
		}
		slog.Error("upload complete object sha256", "session_id", sessionID, "key", us.ObjectKey, "err", hErr)
		fail(c, http.StatusBadGateway, "storage_error")
		return
	}
	if actualSize != us.TotalSize || actualSHA != us.FileSHA256 {
		_ = objgc.Expedite(ctx, s.db.DB, us.ObjectKey)
		_ = s.core.Del(ctx, uploadSessKey(sessionID)).Err()
		fail(c, http.StatusConflict, "sha256_mismatch")
		return
	}

	videoDigest, err := blob.DecodeSHA256Hex(us.FileSHA256)
	if err != nil || len(videoDigest) != 32 {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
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
		(creator_id, source_key, ingest_mode, created_by, title, part_title, description, tags_json, source_url, video_hash, video_key, cc_status)
		VALUES (?, ?, 'FILE_UPLOAD', ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		creatorID, sourceKey, sess.UserID, title, req.PartTitle, desc, tags, sourceURL, videoDigest, us.ObjectKey, tasks.TrackEmpty)
	if err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && me.Number == 1062 {
			_ = tx.Rollback()
			// Idempotent recovery: if this exact object_key was already committed
			// (e.g. Redis session update failed after an earlier commit), return 200
			// without touching or expediting the live object.
			if ownID, _ := s.findVideoByObjectKey(ctx, us.ObjectKey); ownID > 0 {
				us.CompletedVideoID = ownID
				_ = s.saveUploadSession(context.WithoutCancel(ctx), us, uploadCompletedTTL)
				c.JSON(http.StatusOK, gin.H{
					"id":         ownID,
					"video_hash": us.FileSHA256,
					"duplicate":  true,
				})
				return
			}
			// Distinguish uk_video_hash duplicate vs uk_creator_source duplicate.
			if existingVid, _ := s.findExistingVideoByHash(ctx, videoDigest); existingVid != nil {
				_ = objgc.Expedite(ctx, s.db.DB, us.ObjectKey)
				_ = s.core.Del(ctx, uploadSessKey(sessionID)).Err()
				c.JSON(http.StatusConflict, gin.H{
					"error":             "already_exists",
					"existing_video_id": existingVid.ID,
					"existing_video":    existingVid,
				})
				return
			}
			if sourceKey != "" {
				if existingSourceID, _ := s.findExistingVideoBySource(ctx, creatorID, sourceKey); existingSourceID > 0 {
					// Preserve the completed object & session so caller can fix source_url without re-uploading.
					c.JSON(http.StatusConflict, gin.H{
						"error":             "already_exists",
						"existing_video_id": existingSourceID,
					})
					return
				}
			}
			_ = objgc.Expedite(ctx, s.db.DB, us.ObjectKey)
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
	if err := objgc.DisarmStaged(ctx, tx, us.ObjectKey); err != nil {
		if errors.Is(err, objgc.ErrNotStaged) {
			slog.Warn("upload complete aborted: staged object already reaped by GC", "session_id", sessionID, "key", us.ObjectKey)
			_ = s.core.Del(ctx, uploadSessKey(sessionID)).Err()
			fail(c, http.StatusConflict, "upload_session_lost")
			return
		}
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

	postCtx := context.WithoutCancel(ctx)
	if s.search != nil {
		if err := s.search.IndexMeta(postCtx, uint64(videoID), title, req.PartTitle, sourceURL, normalized,
			search.Meta{CreatorID: creatorID, Platform: creatorPlatform}); err != nil {
			slog.Error("index meta after upload complete", "video_id", videoID, "err", err)
		}
	}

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

func (s *Server) tryDiscardSession(ctx context.Context, sessionID string, userID uint64) {
	release, ok, err := s.acquireUploadGuard(ctx, sessionID)
	if err != nil || !ok {
		return
	}
	defer release()
	prev, err := s.loadUploadSession(ctx, sessionID)
	if err != nil || prev == nil || prev.UserID != userID || prev.CompletedVideoID != 0 {
		return
	}
	s.discardUploadSessionLocked(ctx, prev)
}

// discardUploadSessionLocked must be called while holding acquireUploadGuard.
// It aborts any open multipart upload and expedites obj_gc_queue via UPDATE-only
// SQL, never calling blob.Delete directly so a live committed key can never be touched.
func (s *Server) discardUploadSessionLocked(ctx context.Context, us *uploadSession) {
	if us == nil {
		return
	}
	if us.ObjectKey != "" {
		if s.blob != nil && us.S3UploadID != "" {
			_ = s.blob.AbortMultipart(ctx, us.ObjectKey, us.S3UploadID)
		}
		if s.db != nil {
			_ = objgc.Expedite(ctx, s.db.DB, us.ObjectKey)
		}
	}
	_ = s.core.Del(ctx, uploadSessKey(us.SessionID)).Err()
}

// validateUploadSource verifies creator existence and validates optional
// source_url purely offline (0 external HTTP calls, so deleted/404 videos and
// multi-P local backups never fail on external API availability).
func (s *Server) validateUploadSource(ctx context.Context, creatorID uint64, rawSourceURL string) (creatorPlatform, canonicalURL, sourceKey string, httpStatus int, errCode string) {
	var exists uint64
	if err := s.db.QueryRowContext(ctx,
		"SELECT id, platform FROM creator WHERE id = ?", creatorID,
	).Scan(&exists, &creatorPlatform); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", "", http.StatusNotFound, "creator_not_found"
		}
		return "", "", "", http.StatusInternalServerError, "db_error"
	}
	canonicalURL, sourceKey, httpStatus, errCode = analyzeUploadSourceURL(s.extractors, creatorPlatform, rawSourceURL)
	if errCode != "" {
		return "", "", "", httpStatus, errCode
	}
	return creatorPlatform, canonicalURL, sourceKey, 0, ""
}

// analyzeUploadSourceURL normalizes an optional upload source_url purely offline.
// TODO: evaluate optional best-effort online metadata enrichment (short-timeout
// 302 short-link expansion e.g. b23.tv, stream-level <bvid>:<cid> source_key,
// and fallback pub_time/tags/description when still live) that silently degrades
// to this offline path on 404, takedown, or risk-control errors.
func analyzeUploadSourceURL(reg *extractor.Registry, creatorPlatform, rawSourceURL string) (canonicalURL, sourceKey string, httpStatus int, errCode string) {
	sourceURL := strings.TrimSpace(rawSourceURL)
	if sourceURL == "" {
		return "", "", 0, ""
	}
	if !extractor.IsHTTPURL(sourceURL) {
		return "", "", http.StatusBadRequest, "invalid_url"
	}
	if reg != nil {
		if ext := reg.For(sourceURL); ext != nil && ext.Platform() != "other" {
			ids, aerr := ext.Analyze(sourceURL)
			if aerr != nil {
				return "", "", http.StatusBadRequest, "invalid_url"
			}
			if creatorPlatform != "" && creatorPlatform != "other" && creatorPlatform != ids.Platform {
				return "", "", http.StatusBadRequest, "platform_mismatch"
			}
			canonical := ids.CanonicalURL
			if canonical == "" {
				canonical = sourceURL
			}
			return canonical, ids.OfflineSourceKey(), 0, ""
		}
	}
	if creatorPlatform != "" && creatorPlatform != "other" {
		return "", "", http.StatusBadRequest, "platform_mismatch"
	}
	return sourceURL, "", 0, ""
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

func (s *Server) findExistingVideoBySource(ctx context.Context, creatorID uint64, sourceKey string) (uint64, error) {
	if creatorID == 0 || sourceKey == "" {
		return 0, nil
	}
	var id uint64
	err := s.db.QueryRowContext(ctx,
		"SELECT id FROM video_item WHERE creator_id = ? AND source_key = ? LIMIT 1",
		creatorID, sourceKey,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Server) findVideoByObjectKey(ctx context.Context, objectKey string) (uint64, error) {
	if objectKey == "" {
		return 0, nil
	}
	var id uint64
	err := s.db.QueryRowContext(ctx,
		"SELECT id FROM video_item WHERE video_key = ? LIMIT 1",
		objectKey,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return id, nil
}
