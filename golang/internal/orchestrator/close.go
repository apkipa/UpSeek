package orchestrator

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"time"
	"unicode/utf8"

	"github.com/blevesearch/bleve/v2"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"upseek/internal/blob"
	"upseek/internal/cas"
	"upseek/internal/cluster"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/media"
	"upseek/internal/progress"
	"upseek/internal/providers"
	"upseek/internal/queue"
	"upseek/internal/search"
	"upseek/internal/sprite"
	"upseek/internal/tasklive"
	"upseek/internal/tasks"
	"upseek/internal/vector"
)

// CurrentNormVersion is the subtitle normalization rule version; bumping it
// triggers an inline/startup Bleve subtitle re-sync.
const CurrentNormVersion = search.CurrentNormVersion

// Service is the Master orchestrator: it owns MySQL state transitions, CAS
// promotion + GC enqueueing, inline Bleve subtitle indexing, Qdrant point
// commits, and downstream DAG dispatch (DESIGN_v2 §2.1, §3.1, §3.4).
type Service struct {
	db      *sql.DB
	blob    *blob.Client
	pub     queue.Publisher
	cache   *redis.Client
	idx     bleve.Index
	vectors *vector.Client
	cfg     *db.SysConfig
	hub     *progress.Hub
	live    *tasklive.Store
}

func New(database *sql.DB, bl *blob.Client) *Service {
	return &Service{db: database, blob: bl, pub: queue.NoopPublisher{}}
}

func (s *Service) WithPublisher(p queue.Publisher) *Service {
	if p != nil {
		s.pub = p
	}
	return s
}

func (s *Service) WithDocCache(c *redis.Client) *Service {
	s.cache = c
	return s
}

func (s *Service) WithSearchIndex(idx bleve.Index) *Service {
	s.idx = idx
	return s
}

func (s *Service) WithVectors(v *vector.Client) *Service {
	s.vectors = v
	return s
}

func (s *Service) WithSysConfig(cfg *db.SysConfig) *Service {
	s.cfg = cfg
	return s
}

func (s *Service) WithHub(hub *progress.Hub) *Service {
	s.hub = hub
	return s
}

func (s *Service) WithTaskLive(live *tasklive.Store) *Service {
	s.live = live
	return s
}

func (s *Service) notify(videoID uint64) {
	if s.hub != nil && videoID != 0 {
		s.hub.Publish(videoID)
	}
}

func isSettleable(status string) bool {
	return status == tasks.StatusPending || status == tasks.StatusRunning
}

func (s *Service) writeStopTombstone(ctx context.Context, taskID uint64) {
	if s.blob == nil || taskID == 0 {
		return
	}
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = s.blob.PutBytes(tctx, blob.TmpCancelKey(taskID), []byte("1"), "text/plain")
}

func (s *Service) isActiveForEvent(ctx context.Context, taskID uint64, updated sql.Result) bool {
	if updated != nil {
		if n, err := updated.RowsAffected(); err == nil && n > 0 {
			return true
		}
	}
	row, err := tasks.GetByID(ctx, s.db, taskID, false)
	if err != nil {
		return false
	}
	if row == nil || tasks.IsTerminal(row.Status) {
		s.writeStopTombstone(ctx, taskID)
		return false
	}
	return isSettleable(row.Status)
}

// HandleEvent processes asynchronous start/progress/log/retry telemetry sent by
// stateless Workers. Out-of-order or duplicate arrival after terminal settlement
// is ignored and writes a stop tombstone so any duplicate Worker aborts cleanly.
func (s *Service) HandleEvent(ctx context.Context, evt queue.EventMessage) error {
	if evt.TaskID == 0 {
		return nil
	}
	switch evt.Kind {
	case "start":
		res, err := s.db.ExecContext(ctx,
			"UPDATE video_task SET status = ?, updated_at = NOW(3) WHERE id = ? AND status IN (?, ?)",
			tasks.StatusRunning, evt.TaskID, tasks.StatusPending, tasks.StatusRunning)
		if err != nil {
			return fmt.Errorf("HandleEvent(start): %w", err)
		}
		if !s.isActiveForEvent(ctx, evt.TaskID, res) {
			return nil
		}
		pct := evt.Pct
		if pct <= 0 {
			pct = 1
		}
		phase := evt.Phase
		if phase == "" {
			phase = "执行中"
		}
		s.live.Set(ctx, evt.TaskID, pct, phase)
		if evt.Message != "" {
			s.live.Log(ctx, evt.GroupID, evt.TaskID, evt.TaskType, evt.Level, evt.Message)
		}
		s.notify(evt.VideoItemID)

	case "progress":
		res, _ := s.db.ExecContext(ctx,
			"UPDATE video_task SET updated_at = NOW(3) WHERE id = ? AND status = ?",
			evt.TaskID, tasks.StatusRunning)
		if !s.isActiveForEvent(ctx, evt.TaskID, res) {
			return nil
		}
		s.live.Set(ctx, evt.TaskID, evt.Pct, evt.Phase)
		if evt.Message != "" {
			s.live.Log(ctx, evt.GroupID, evt.TaskID, evt.TaskType, evt.Level, evt.Message)
		}
		s.notify(evt.VideoItemID)

	case "heartbeat":
		res, _ := s.db.ExecContext(ctx,
			"UPDATE video_task SET updated_at = NOW(3) WHERE id = ? AND status = ?",
			evt.TaskID, tasks.StatusRunning)
		_ = s.isActiveForEvent(ctx, evt.TaskID, res)

	case "log":
		if !s.isActiveForEvent(ctx, evt.TaskID, nil) {
			return nil
		}
		if evt.Message != "" {
			s.live.Log(ctx, evt.GroupID, evt.TaskID, evt.TaskType, evt.Level, evt.Message)
		}
		s.notify(evt.VideoItemID)

	case "retry":
		res, err := s.db.ExecContext(ctx,
			"UPDATE video_task SET status = ?, retry_count = ?, error_msg = ?, updated_at = NOW(3) WHERE id = ? AND status IN (?, ?)",
			tasks.StatusRunning, evt.Attempt, trimReason(evt.Message), evt.TaskID, tasks.StatusPending, tasks.StatusRunning)
		if err != nil {
			return fmt.Errorf("HandleEvent(retry): %w", err)
		}
		if !s.isActiveForEvent(ctx, evt.TaskID, res) {
			return nil
		}
		s.live.Set(ctx, evt.TaskID, evt.Pct, evt.Phase)
		if evt.Message != "" {
			s.live.Log(ctx, evt.GroupID, evt.TaskID, evt.TaskType, "warn", evt.Message)
		}
		s.notify(evt.VideoItemID)
	}
	return nil
}

type promotedBlobs struct {
	video   []byte
	audio   []byte
	cover   []byte
	avatar  []byte
	cc      []byte
	asr     []byte
	sprite  []byte
	summary []byte

	visualSpace  string
	visualDim    int
	visualPoints []queue.VisualClusterPoint
}

// Close settles one TASK_DONE event using dm.TaskID as a Fencing Token.
// Staged S3 objects are promoted into CAS before acquiring the video_item row
// lock so MySQL locks are never held across S3 CopyObject transfers.
func (s *Service) Close(ctx context.Context, dm queue.DoneMessage) error {
	if dm.TaskID == 0 {
		return nil
	}
	if dm.Error != "" {
		row, settled, err := s.settleFailure(ctx, dm.TaskID, dm.Error, isSettleable)
		if err != nil {
			return fmt.Errorf("Close: %w", err)
		}
		s.cleanupTaskTmp(ctx, dm.TaskID)
		if settled || row == nil || tasks.IsTerminal(row.Status) {
			s.writeStopTombstone(ctx, dm.TaskID)
		}
		if settled && row != nil {
			s.live.Set(ctx, row.ID, 0, "失败："+trimLive(dm.Error))
			s.live.Log(ctx, row.GroupID, row.ID, row.Type, "error", "任务失败："+trimLive(dm.Error))
			s.notify(row.VideoItemID)
		}
		return nil
	}

	preRow, err := tasks.GetByID(ctx, s.db, dm.TaskID, false)
	if err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	if preRow == nil || !isSettleable(preRow.Status) {
		s.cleanupTaskTmp(ctx, dm.TaskID)
		if preRow == nil || tasks.IsTerminal(preRow.Status) {
			s.writeStopTombstone(ctx, dm.TaskID)
		}
		if preRow != nil && preRow.Status == tasks.StatusCancelled {
			s.live.Set(ctx, preRow.ID, 0, "已取消")
		}
		return nil
	}

	promoted, err := s.prepareOutputs(ctx, preRow, dm.Result)
	if err != nil {
		return fmt.Errorf("Close: %w", err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := tasks.LockVideo(ctx, tx, preRow.VideoItemID); err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	row, err := tasks.GetByID(ctx, tx, dm.TaskID, true)
	if err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	if row == nil || !isSettleable(row.Status) {
		// Fencing rejected a stale/cancelled worker; any newly promoted blobs carry
		// DefaultPromoteGrace on cas_gc_queue so Online GC will reclaim unreferenced ones.
		s.cleanupTaskTmp(ctx, dm.TaskID)
		if row == nil || tasks.IsTerminal(row.Status) {
			s.writeStopTombstone(ctx, dm.TaskID)
		}
		return nil
	}

	var staleVisualSpace string
	if err := s.applyFacts(ctx, tx, row, dm.Result, promoted, &staleVisualSpace); err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE video_task SET status = ?, error_msg = NULL, updated_at = NOW(3) WHERE id = ?",
		tasks.StatusDone, row.ID); err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	nextIDs, err := s.promoteChildren(ctx, tx, row)
	if err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("Close: %w", err)
	}

	if staleVisualSpace != "" && s.vectors != nil {
		if derr := s.vectors.DeleteByFilter(ctx, "visual_frames_"+staleVisualSpace, vector.Filter{
			Must: []vector.Condition{vector.Eq("video_item_id", row.VideoItemID)},
		}); derr != nil {
			slog.Warn("cleanup previous visual space points failed", "video_id", row.VideoItemID, "space", staleVisualSpace, "err", derr)
		}
	}

	if (row.Type == tasks.TypeFetch || row.Type == tasks.TypeASR) && s.idx != nil && s.blob != nil {
		if ierr := search.IndexSubtitles(ctx, s.idx, s.db, s.blob, s.cache, row.VideoItemID, CurrentNormVersion); ierr != nil {
			slog.Warn("inline subtitle index failed", "video_id", row.VideoItemID, "task_id", row.ID, "err", ierr)
		}
	}

	s.cleanupTaskTmp(ctx, row.ID)
	s.writeStopTombstone(ctx, row.ID)
	s.live.Set(ctx, row.ID, 100, "完成")
	s.live.Log(ctx, row.GroupID, row.ID, row.Type, "info", "任务完成")
	s.notify(row.VideoItemID)

	for _, id := range nextIDs {
		s.DispatchTask(ctx, id)
	}
	return nil
}

func (s *Service) promoteStaged(ctx context.Context, sb *queue.StagedBlob) ([]byte, error) {
	if sb == nil || sb.TmpKey == "" {
		return nil, nil
	}
	if s.blob == nil {
		return cas.DecodeHex(sb.SHA256)
	}
	digest, _, err := cas.PromoteWithOptions(ctx, s.db, s.blob, sb.TmpKey, sb.SHA256, sb.Size, false, false, cas.DefaultPromoteGrace)
	return digest, err
}

func (s *Service) prepareOutputs(ctx context.Context, row *tasks.Row, res queue.DoneResult) (promotedBlobs, error) {
	var out promotedBlobs
	var err error

	switch row.Type {
	case tasks.TypeFetch:
		if res.CCState == "found" && res.CC == nil {
			return out, errors.New("cc_state=found without staged cc blob")
		}
		if out.video, err = s.promoteStaged(ctx, res.Video); err != nil {
			return out, fmt.Errorf("promote video: %w", err)
		}
		if out.audio, err = s.promoteStaged(ctx, res.Audio); err != nil {
			return out, fmt.Errorf("promote audio: %w", err)
		}
		if out.cover, err = s.promoteStaged(ctx, res.Cover); err != nil {
			return out, fmt.Errorf("promote cover: %w", err)
		}
		if out.avatar, err = s.promoteStaged(ctx, res.Avatar); err != nil {
			return out, fmt.Errorf("promote avatar: %w", err)
		}
		if out.cc, err = s.promoteStaged(ctx, res.CC); err != nil {
			return out, fmt.Errorf("promote cc: %w", err)
		}

	case tasks.TypeDemux:
		if out.audio, err = s.promoteStaged(ctx, res.Audio); err != nil {
			return out, fmt.Errorf("promote audio: %w", err)
		}
		if out.cover, err = s.promoteStaged(ctx, res.Cover); err != nil {
			return out, fmt.Errorf("promote cover: %w", err)
		}

	case tasks.TypeASR:
		if out.asr, err = s.promoteStaged(ctx, res.ASR); err != nil {
			return out, fmt.Errorf("promote asr: %w", err)
		}

	case tasks.TypeSprite:
		if res.Sprite != nil {
			if out.sprite, err = s.promoteStaged(ctx, res.Sprite); err != nil {
				return out, fmt.Errorf("promote sprite: %w", err)
			}
		}

	case tasks.TypeSummary:
		if res.Summary != nil {
			if out.summary, err = s.promoteStaged(ctx, res.Summary); err != nil {
				return out, fmt.Errorf("promote summary: %w", err)
			}
		}

	case tasks.TypeVisual:
		out.visualSpace = res.VisualSpace
		if out.visualSpace == "" {
			out.visualSpace = payloadString(row.Payload, "space")
		}
		out.visualDim = res.VisualDim
		if res.VisualTmpKey != "" && s.blob != nil {
			pts, gerr := loadVisualPoints(ctx, s.blob, res.VisualTmpKey, res.VisualCount)
			if gerr != nil {
				return out, fmt.Errorf("read visual points %s: %w", res.VisualTmpKey, gerr)
			}
			out.visualPoints = pts
		}
		if len(out.visualPoints) > 0 && s.vectors != nil && out.visualSpace != "" {
			dim := out.visualDim
			if dim <= 0 {
				dim = len(out.visualPoints[0].Vector)
			}
			if eerr := s.vectors.EnsureCollection(ctx, "visual_frames_"+out.visualSpace, dim); eerr != nil {
				return out, fmt.Errorf("ensure visual collection: %w", eerr)
			}
		}
	}
	return out, nil
}

// maxVisualJSONBytes caps streamed visual.json payloads at 1 GiB (roughly 42k
// 2048-d cluster points) to reject corrupt/runaway objects without forcing long
// or high-motion videos into blob.GetBytes's 64 MiB single-buffer limit.
const maxVisualJSONBytes int64 = 1 << 30

func loadVisualPoints(ctx context.Context, bl *blob.Client, key string, countHint int) ([]queue.VisualClusterPoint, error) {
	rc, contentLen, err := bl.GetStream(ctx, key)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()

	if contentLen > maxVisualJSONBytes {
		return nil, fmt.Errorf("object size %d exceeds %d bytes", contentLen, maxVisualJSONBytes)
	}
	return decodeVisualPointsStream(rc, maxVisualJSONBytes, countHint)
}

type limitedStreamReader struct {
	r        io.Reader
	limit    int64
	read     int64
	exceeded bool
}

func (l *limitedStreamReader) Read(p []byte) (int, error) {
	if l.limit > 0 {
		rem := l.limit - l.read
		if rem <= 0 {
			l.exceeded = true
			return 0, fmt.Errorf("object exceeds %d bytes", l.limit)
		}
		if int64(len(p)) > rem+1 {
			p = p[:rem+1]
		}
	}
	n, err := l.r.Read(p)
	before := l.read
	l.read += int64(n)
	if l.limit > 0 && l.read > l.limit {
		l.exceeded = true
		return int(l.limit - before), fmt.Errorf("object exceeds %d bytes", l.limit)
	}
	return n, err
}

func decodeVisualPointsStream(r io.Reader, limitBytes int64, countHint int) ([]queue.VisualClusterPoint, error) {
	lr := &limitedStreamReader{r: r, limit: limitBytes}
	dec := json.NewDecoder(bufio.NewReaderSize(lr, 256<<10))
	wrapErr := func(err error) error {
		if lr.exceeded {
			return fmt.Errorf("decode visual points: object exceeds %d bytes", limitBytes)
		}
		return fmt.Errorf("decode visual points: %w", err)
	}

	tok, err := dec.Token()
	if err != nil {
		return nil, wrapErr(err)
	}
	if tok == nil {
		return nil, nil
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '[' {
		return nil, fmt.Errorf("decode visual points: expected '[', got %v", tok)
	}

	initCap := 0
	if countHint > 0 {
		initCap = min(countHint, 100000)
	}
	points := make([]queue.VisualClusterPoint, 0, initCap)
	for dec.More() {
		var pt queue.VisualClusterPoint
		if err := dec.Decode(&pt); err != nil {
			return nil, wrapErr(err)
		}
		points = append(points, pt)
	}

	endTok, err := dec.Token()
	if err != nil {
		return nil, wrapErr(err)
	}
	if lr.exceeded {
		return nil, fmt.Errorf("decode visual points: object exceeds %d bytes", limitBytes)
	}
	if endDelim, ok := endTok.(json.Delim); !ok || endDelim != ']' {
		return nil, fmt.Errorf("decode visual points: expected ']', got %v", endTok)
	}
	return points, nil
}

func (s *Service) applyFacts(ctx context.Context, tx *sql.Tx, row *tasks.Row, res queue.DoneResult, p promotedBlobs, staleVisualSpace *string) error {
	switch row.Type {
	case tasks.TypeFetch, tasks.TypeDemux:
		var (
			creatorID   uint64
			oldVideo    []byte
			oldAudio    []byte
			oldCover    []byte
			oldCC       []byte
			oldAvatar   []byte
			curDuration uint32
		)
		if err := tx.QueryRowContext(ctx,
			"SELECT v.creator_id, v.video_hash, v.audio_hash, v.cover_hash, v.cc_hash, v.duration_sec, c.avatar_hash "+
				"FROM video_item v JOIN creator c ON c.id = v.creator_id WHERE v.id = ?",
			row.VideoItemID).Scan(&creatorID, &oldVideo, &oldAudio, &oldCover, &oldCC, &curDuration, &oldAvatar); err != nil {
			return fmt.Errorf("applyFacts(%s): %w", row.Type, err)
		}

		finalVideo := p.video
		if len(finalVideo) == 0 {
			finalVideo = oldVideo
		}
		if len(finalVideo) == 0 {
			return fmt.Errorf("applyFacts(%s): missing video_hash", row.Type)
		}
		if err := cas.EnqueueReplaced(ctx, tx, cas.DefaultReplaceGrace, oldVideo, finalVideo); err != nil {
			return err
		}

		finalAudio := p.audio
		if err := cas.EnqueueReplaced(ctx, tx, cas.DefaultReplaceGrace, oldAudio, finalAudio); err != nil {
			return err
		}

		finalCover := oldCover
		if len(p.cover) == 32 {
			finalCover = p.cover
			if err := cas.EnqueueReplaced(ctx, tx, cas.DefaultReplaceGrace, oldCover, finalCover); err != nil {
				return err
			}
		}

		finalDuration := curDuration
		if res.DurationSec != nil && *res.DurationSec > 0 {
			finalDuration = uint32(math.Round(*res.DurationSec))
		}

		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET media_status = ?, video_hash = ?, audio_hash = ?, cover_hash = ?, duration_sec = ? WHERE id = ?",
			tasks.TrackReady, nullableBytes(finalVideo), nullableBytes(finalAudio), nullableBytes(finalCover), finalDuration, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts(%s): %w", row.Type, err)
		}

		if len(p.avatar) == 32 && !cas.EqualHash(oldAvatar, p.avatar) {
			if _, err := tx.ExecContext(ctx,
				"UPDATE creator SET avatar_hash = ? WHERE id = ?", p.avatar, creatorID); err != nil {
				return fmt.Errorf("applyFacts(%s) avatar: %w", row.Type, err)
			}
			if err := cas.EnqueueReplaced(ctx, tx, cas.DefaultReplaceGrace, oldAvatar, p.avatar); err != nil {
				return err
			}
		}
		if extractor.IsHTTPURL(res.OwnerSpace) {
			if _, err := tx.ExecContext(ctx,
				"UPDATE creator SET space_url = ? WHERE id = ? AND space_url = ''",
				res.OwnerSpace, creatorID); err != nil {
				return fmt.Errorf("applyFacts(%s) space_url: %w", row.Type, err)
			}
		}

		switch res.CCState {
		case "found":
			if _, err := tx.ExecContext(ctx,
				"UPDATE video_item SET cc_status = ?, cc_hash = ?, norm_version = 0 WHERE id = ?",
				tasks.TrackReady, p.cc, row.VideoItemID); err != nil {
				return fmt.Errorf("applyFacts(%s) cc found: %w", row.Type, err)
			}
			if err := cas.EnqueueReplaced(ctx, tx, cas.DefaultReplaceGrace, oldCC, p.cc); err != nil {
				return err
			}
		case "absent":
			if _, err := tx.ExecContext(ctx,
				"UPDATE video_item SET cc_status = ?, cc_hash = NULL, norm_version = 0 WHERE id = ?",
				tasks.TrackEmpty, row.VideoItemID); err != nil {
				return fmt.Errorf("applyFacts(%s) cc absent: %w", row.Type, err)
			}
			if err := cas.EnqueueReplaced(ctx, tx, cas.DefaultReplaceGrace, oldCC, nil); err != nil {
				return err
			}
		case "unknown", "":
			// Preserve existing cc_status/cc_hash (e.g. FILE_UPLOAD DEMUX stays EMPTY,
			// FETCH redo without credentials does not wipe an already READY CC track).
		}

	case tasks.TypeASR:
		var oldASR []byte
		if err := tx.QueryRowContext(ctx,
			"SELECT asr_hash FROM video_item WHERE id = ?", row.VideoItemID).Scan(&oldASR); err != nil {
			return fmt.Errorf("applyFacts(ASR): %w", err)
		}
		status := tasks.TrackEmpty
		if len(p.asr) == 32 {
			status = tasks.TrackReady
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET asr_status = ?, asr_hash = ?, norm_version = 0 WHERE id = ?",
			status, nullableBytes(p.asr), row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts(ASR): %w", err)
		}
		if err := cas.EnqueueReplaced(ctx, tx, cas.DefaultReplaceGrace, oldASR, p.asr); err != nil {
			return err
		}

	case tasks.TypeSprite:
		var oldSprite []byte
		if err := tx.QueryRowContext(ctx,
			"SELECT sprite_hash FROM video_item WHERE id = ?", row.VideoItemID).Scan(&oldSprite); err != nil {
			return fmt.Errorf("applyFacts(SPRITE): %w", err)
		}
		status := tasks.TrackEmpty
		if len(p.sprite) == 32 {
			status = tasks.TrackReady
		}
		var backfillDur uint32
		if res.DurationSec != nil && *res.DurationSec > 0 {
			backfillDur = uint32(math.Round(*res.DurationSec))
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET sprite_status = ?, sprite_hash = ?, "+
				"duration_sec = CASE WHEN duration_sec = 0 AND ? > 0 THEN ? ELSE duration_sec END "+
				"WHERE id = ?",
			status, nullableBytes(p.sprite), backfillDur, backfillDur, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts(SPRITE): %w", err)
		}
		if err := cas.EnqueueReplaced(ctx, tx, cas.DefaultReplaceGrace, oldSprite, p.sprite); err != nil {
			return err
		}

	case tasks.TypeVisual:
		var (
			creatorID      uint64
			pubTime        sql.NullTime
			oldVisualModel string
			platform       string
		)
		if err := tx.QueryRowContext(ctx,
			"SELECT v.creator_id, v.pub_time, v.visual_model, c.platform FROM video_item v JOIN creator c ON c.id = v.creator_id WHERE v.id = ?",
			row.VideoItemID).Scan(&creatorID, &pubTime, &oldVisualModel, &platform); err != nil {
			return fmt.Errorf("applyFacts(VISUAL): %w", err)
		}
		if staleVisualSpace != nil && oldVisualModel != "" && oldVisualModel != p.visualSpace {
			*staleVisualSpace = oldVisualModel
		}
		var pubTS int64
		if pubTime.Valid {
			pubTS = pubTime.Time.Unix()
		}

		if s.vectors != nil && p.visualSpace != "" {
			collection := "visual_frames_" + p.visualSpace
			if err := s.vectors.DeleteByFilter(ctx, collection, vector.Filter{
				Must: []vector.Condition{vector.Eq("video_item_id", row.VideoItemID)},
			}); err != nil {
				return fmt.Errorf("applyFacts(VISUAL) delete old points: %w", err)
			}
			if len(p.visualPoints) > 0 {
				points := make([]vector.Point, 0, len(p.visualPoints))
				for _, cp := range p.visualPoints {
					id := cp.ID
					if id == "" {
						id = uuid.NewString()
					}
					intervals := make([]search.Interval, len(cp.Intervals))
					for i, iv := range cp.Intervals {
						intervals[i] = search.Interval{StartSec: iv.StartSec, EndSec: iv.EndSec}
					}
					points = append(points, vector.Point{
						ID:     id,
						Vector: cp.Vector,
						Payload: search.VisualFramePayload{
							VideoItemID: row.VideoItemID,
							CreatorID:   creatorID,
							Platform:    platform,
							PubTS:       pubTS,
							FrameCount:  cp.FrameCount,
							RepSec:      cp.RepSec,
							Intervals:   intervals,
						},
					})
				}
				if err := s.vectors.Upsert(ctx, collection, points); err != nil {
					return fmt.Errorf("applyFacts(VISUAL) upsert points: %w", err)
				}
			}
		}

		vStatus := tasks.TrackEmpty
		if len(p.visualPoints) > 0 {
			vStatus = tasks.TrackReady
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET visual_status = ?, visual_model = ? WHERE id = ?",
			vStatus, p.visualSpace, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts(VISUAL): %w", err)
		}

	case tasks.TypeSummary:
		var oldSummary []byte
		if err := tx.QueryRowContext(ctx,
			"SELECT summary_hash FROM video_item WHERE id = ?", row.VideoItemID).Scan(&oldSummary); err != nil {
			return fmt.Errorf("applyFacts(SUMMARY): %w", err)
		}
		status := tasks.TrackEmpty
		if len(p.summary) == 32 {
			status = tasks.TrackReady
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET summary_status = ?, summary_hash = ? WHERE id = ?",
			status, nullableBytes(p.summary), row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts(SUMMARY): %w", err)
		}
		if err := cas.EnqueueReplaced(ctx, tx, cas.DefaultReplaceGrace, oldSummary, p.summary); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) cleanupTaskTmp(ctx context.Context, taskID uint64) {
	if s.blob == nil || taskID == 0 {
		return
	}
	_ = s.blob.DeletePrefix(ctx, blob.TmpPrefix(taskID))
}

// FailTask terminalizes a row (e.g. from DLQ or 24h stale sweep). Idempotent
// when the row is already terminal.
func (s *Service) FailTask(ctx context.Context, taskID uint64, reason string) error {
	row, settled, err := s.settleFailure(ctx, taskID, reason, func(st string) bool { return !tasks.IsTerminal(st) })
	if err != nil {
		return fmt.Errorf("FailTask: %w", err)
	}
	if settled || row == nil || tasks.IsTerminal(row.Status) {
		s.writeStopTombstone(ctx, taskID)
	}
	if settled && row != nil {
		s.cleanupTaskTmp(ctx, taskID)
		s.live.Set(ctx, row.ID, 0, "失败："+trimLive(reason))
		s.live.Log(ctx, row.GroupID, row.ID, row.Type, "error", "任务失败："+trimLive(reason))
		s.notify(row.VideoItemID)
	}
	return nil
}

// FailPendingTask records a dispatch failure only while the row is still
// PENDING, propagating the failure to WAITING descendants under LockVideo.
func (s *Service) FailPendingTask(ctx context.Context, taskID uint64, reason string) error {
	row, settled, err := s.settleFailure(ctx, taskID, reason, func(st string) bool { return st == tasks.StatusPending })
	if err != nil {
		return fmt.Errorf("FailPendingTask: %w", err)
	}
	if settled && row != nil {
		s.live.Set(ctx, row.ID, 0, "派发失败："+trimLive(reason))
		s.live.Log(ctx, row.GroupID, row.ID, row.Type, "error", "派发失败："+trimLive(reason))
		s.notify(row.VideoItemID)
	}
	return nil
}

func (s *Service) settleFailure(ctx context.Context, taskID uint64, reason string, allow func(status string) bool) (*tasks.Row, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback() }()

	row, err := tasks.GetByID(ctx, tx, taskID, false)
	if err != nil {
		return nil, false, err
	}
	if row == nil || !allow(row.Status) {
		return row, false, nil
	}
	if err := tasks.LockVideo(ctx, tx, row.VideoItemID); err != nil {
		return nil, false, err
	}
	row, err = tasks.GetByID(ctx, tx, taskID, true)
	if err != nil {
		return nil, false, err
	}
	if row == nil || !allow(row.Status) {
		return row, false, nil
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE video_task SET status = ?, error_msg = ?, updated_at = NOW(3) WHERE id = ?",
		tasks.StatusFailed, trimReason(reason), row.ID); err != nil {
		return nil, false, err
	}
	if err := s.failDescendants(ctx, tx, row); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	return row, true, nil
}

// PublishPending sends one self-contained WorkMessage and, if the broker rejects
// it, settles the still-PENDING row (plus descendants) to FAILED.
func PublishPending(ctx context.Context, pub queue.Publisher, orch *Service, fallback tasks.Execer, msg queue.WorkMessage) bool {
	if msg.TraceID == "" {
		msg.TraceID = queue.NewTraceID()
	}
	if msg.Stage == "" {
		msg.Stage = queue.TagForType(msg.TaskType)
	}
	if err := pub.PublishWork(ctx, msg); err != nil {
		slog.Error("publish work failed", "task_id", msg.TaskID, "type", msg.TaskType, "err", err)
		reason := publishFailureReason(err)
		var ferr error
		if orch != nil {
			ferr = orch.FailPendingTask(ctx, msg.TaskID, reason)
		} else if fallback != nil {
			ferr = tasks.FailIfPending(ctx, fallback, msg.TaskID, reason)
		}
		if ferr != nil {
			slog.Error("mark publish failure failed", "task_id", msg.TaskID, "err", ferr)
		}
		return false
	}
	return true
}

func publishFailureReason(err error) string {
	msg := "publish_failed: " + err.Error()
	if len(msg) > 480 {
		msg = msg[:480]
	}
	return msg
}

// BuildHotwords extracts the creator name plus short tags (<= 15 runes) for ASR
// context biasing (DESIGN_v2 §4.2).
func BuildHotwords(creatorName string, tagsJSON []byte) []string {
	out := make([]string, 0, 8)
	if creatorName != "" {
		out = append(out, creatorName)
	}
	var tags []string
	if len(tagsJSON) > 0 && json.Unmarshal(tagsJSON, &tags) == nil {
		for _, tag := range tags {
			if tag != "" && utf8.RuneCountInString(tag) <= 15 {
				out = append(out, tag)
			}
		}
	}
	return out
}

// BuildWorkMessage constructs a self-contained WorkMessage from MySQL + sys_config
// so stateless Workers require zero DB or Redis connections. Returns (nil, nil)
// when the row does not exist or is not PENDING.
func (s *Service) BuildWorkMessage(ctx context.Context, taskID uint64) (*queue.WorkMessage, error) {
	row, err := tasks.GetByID(ctx, s.db, taskID, false)
	if err != nil {
		return nil, err
	}
	if row == nil || row.Status != tasks.StatusPending {
		return nil, nil
	}

	var (
		creatorID   uint64
		sourceURL   string
		title       string
		partTitle   string
		description string
		durationSec uint32
		pubTime     sql.NullTime
		tagsJSON    []byte
		videoHash   []byte
		audioHash   []byte
		coverHash   []byte
		ccHash      []byte
		asrHash     []byte
		spriteHash  []byte
		platform    string
		creatorName string
	)
	err = s.db.QueryRowContext(ctx,
		"SELECT v.creator_id, v.source_url, v.title, v.part_title, "+
			"COALESCE(v.description, ''), v.duration_sec, v.pub_time, v.tags_json, "+
			"v.video_hash, v.audio_hash, v.cover_hash, v.cc_hash, v.asr_hash, v.sprite_hash, "+
			"c.platform, c.name "+
			"FROM video_item v JOIN creator c ON c.id = v.creator_id WHERE v.id = ?",
		row.VideoItemID).Scan(
		&creatorID, &sourceURL, &title, &partTitle,
		&description, &durationSec, &pubTime, &tagsJSON,
		&videoHash, &audioHash, &coverHash, &ccHash, &asrHash, &spriteHash,
		&platform, &creatorName,
	)
	if err != nil {
		return nil, fmt.Errorf("BuildWorkMessage video %d: %w", row.VideoItemID, err)
	}

	payloadMap := map[string]any{}
	if len(row.Payload) > 0 {
		_ = json.Unmarshal(row.Payload, &payloadMap)
	}

	wm := &queue.WorkMessage{
		TraceID:     queue.NewTraceID(),
		VideoItemID: row.VideoItemID,
		GroupID:     row.GroupID,
		TaskType:    row.Type,
		TaskID:      row.ID,
		CreatorID:   creatorID,
		Stage:       queue.TagForType(row.Type),
		Attempt:     row.RetryCount,
		SourceURL:   sourceURL,
		Platform:    platform,
		VideoHash:   cas.EncodeHex(videoHash),
		AudioHash:   cas.EncodeHex(audioHash),
		CoverHash:   cas.EncodeHex(coverHash),
		CCHash:      cas.EncodeHex(ccHash),
		ASRHash:     cas.EncodeHex(asrHash),
		SpriteHash:  cas.EncodeHex(spriteHash),
		CreatorName: creatorName,
		Title:       title,
		PartTitle:   partTitle,
		Description: description,
		DurationSec: int(durationSec),
	}
	if pubTime.Valid {
		wm.PubTS = pubTime.Time.Unix()
	}

	switch row.Type {
	case tasks.TypeFetch:
		if len(payloadMap) > 0 {
			wm.FetchParams = payloadMap
		}
		if p, ok := payloadMap["platform"].(string); ok && p != "" {
			wm.Platform = p
		}
		if sURL, ok := payloadMap["source_url"].(string); ok && sURL != "" && wm.SourceURL == "" {
			wm.SourceURL = sURL
		}
		if wm.Platform == "bilibili" && s.cfg != nil {
			wm.BiliSessdata = s.cfg.String(ctx, "extractor.bilibili", "sessdata", "")
		}

	case tasks.TypeDemux:
		if wm.VideoHash == "" {
			return nil, errors.New("DEMUX task missing video_item.video_hash")
		}

	case tasks.TypeSprite:
		if wm.VideoHash == "" {
			return nil, errors.New("SPRITE task missing video_item.video_hash")
		}
		minInt := sprite.DefaultMasterMinIntervalSec
		maxSheets := sprite.DefaultMasterMaxSheets
		if s.cfg != nil {
			minInt = s.cfg.Int(ctx, "sprite.master", "min_interval_sec", minInt)
			maxSheets = s.cfg.Int(ctx, "sprite.master", "max_sheets", maxSheets)
		}
		wm.SpriteSpec = &queue.SpriteMasterSpec{
			MinIntervalSec: minInt,
			MaxSheets:      maxSheets,
		}

	case tasks.TypeASR:
		wm.Hotwords = BuildHotwords(creatorName, tagsJSON)
		if s.cfg != nil {
			spec, serr := providers.ASRSpec(ctx, s.cfg)
			if serr != nil {
				return nil, serr
			}
			wm.ModelSpec = spec
		}

	case tasks.TypeVisual:
		pinnedSpace, _ := payloadMap["space"].(string)
		if s.cfg != nil {
			spec, serr := providers.VisualSpec(ctx, s.cfg, pinnedSpace)
			if serr != nil {
				return nil, serr
			}
			wm.ModelSpec = spec
			if pinnedSpace == "" && spec.Space != "" {
				s.pinPayloadField(ctx, row.ID, payloadMap, "space", spec.Space)
			}
		}
		madThr := media.DefaultFold.MADThreshold
		maxGap := int(media.DefaultFold.MaxGapSec)
		tau := cluster.DefaultClusterTau
		if s.cfg != nil {
			madThr = s.cfg.Float(ctx, "visual.frames", "mad_threshold", madThr)
			maxGap = s.cfg.Int(ctx, "visual.frames", "max_gap_sec", maxGap)
			tau = s.cfg.Float(ctx, "visual.frames", "cluster_tau", tau)
		}
		wm.VisualFrames = &queue.VisualFramesSpec{
			MADThreshold: madThr,
			MaxGapSec:    maxGap,
			ClusterTau:   tau,
		}

	case tasks.TypeSummary:
		if s.cfg != nil {
			spec, serr := providers.LLMSpec(ctx, s.cfg)
			if serr != nil {
				return nil, serr
			}
			wm.ModelSpec = spec
			if _, has := payloadMap["model"]; !has && spec.Model != "" {
				s.pinPayloadField(ctx, row.ID, payloadMap, "model", spec.Model)
			}
		}
		sumMin := sprite.DefaultSummaryMinIntervalSec
		sumCols := sprite.DefaultSummaryCols
		sumRows := sprite.DefaultSummaryRows
		sumMax := sprite.DefaultSummaryMaxSheets
		if s.cfg != nil {
			sumMin = s.cfg.Int(ctx, "summary.sprite", "min_interval_sec", sumMin)
			sumCols = s.cfg.Int(ctx, "summary.sprite", "cols", sumCols)
			sumRows = s.cfg.Int(ctx, "summary.sprite", "rows", sumRows)
			sumMax = s.cfg.Int(ctx, "summary.sprite", "max_sheets", sumMax)
		}
		wm.SummarySprite = &queue.SummarySpriteSpec{
			MinIntervalSec: sumMin,
			Cols:           sumCols,
			Rows:           sumRows,
			MaxSheets:      sumMax,
		}
	}

	return wm, nil
}

func (s *Service) pinPayloadField(ctx context.Context, taskID uint64, existing map[string]any, key string, val any) {
	if existing == nil {
		existing = map[string]any{}
	}
	existing[key] = val
	raw, err := json.Marshal(existing)
	if err != nil {
		return
	}
	_, _ = s.db.ExecContext(ctx,
		"UPDATE video_task SET payload_json = ? WHERE id = ?", string(raw), taskID)
}

// DispatchTask builds a self-contained WorkMessage for a PENDING row and
// publishes it to the transport; on config or broker failure the row (and its
// WAITING descendants) are settled to FAILED.
func (s *Service) DispatchTask(ctx context.Context, taskID uint64) bool {
	wm, err := s.BuildWorkMessage(ctx, taskID)
	if err != nil {
		slog.Error("prepare work message failed", "task_id", taskID, "err", err)
		_ = s.FailPendingTask(ctx, taskID, "dispatch_prepare_failed: "+err.Error())
		return false
	}
	if wm == nil {
		return false
	}
	if s.blob != nil {
		_ = s.blob.Delete(ctx, blob.TmpCancelKey(taskID))
	}
	return PublishPending(ctx, s.pub, s, s.db, *wm)
}

func (s *Service) promoteChildren(ctx context.Context, tx *sql.Tx, parent *tasks.Row) ([]uint64, error) {
	promoted := make([]uint64, 0, 2)
	for _, child := range tasks.ChildrenOf(parent.Type) {
		var (
			childID     uint64
			childStatus string
		)
		err := tx.QueryRowContext(ctx,
			"SELECT id, status FROM video_task WHERE group_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1",
			parent.GroupID, child).Scan(&childID, &childStatus)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return promoted, err
		}
		if childStatus != tasks.StatusWaiting {
			continue
		}

		ready := true
		busted := false
		for _, in := range tasks.InputsOf(child) {
			st, err := memberStatus(ctx, tx, parent.GroupID, in)
			if err != nil {
				return promoted, err
			}
			switch st {
			case "":
				// Absent member in group counts as settled ("缺席 ≠ 失败").
			case tasks.StatusDone:
			case tasks.StatusFailed, tasks.StatusCancelled:
				busted = true
			default:
				ready = false
			}
		}
		if busted {
			if _, err := tx.ExecContext(ctx,
				"UPDATE video_task SET status = ?, error_msg = ?, updated_at = NOW(3) WHERE id = ?",
				tasks.StatusFailed, "upstream_failed", childID); err != nil {
				return promoted, err
			}
			continue
		}
		if ready {
			if _, err := tx.ExecContext(ctx,
				"UPDATE video_task SET status = ?, updated_at = NOW(3) WHERE id = ?",
				tasks.StatusPending, childID); err != nil {
				return promoted, err
			}
			promoted = append(promoted, childID)
		}
	}
	return promoted, nil
}

func (s *Service) failDescendants(ctx context.Context, tx *sql.Tx, parent *tasks.Row) error {
	for _, child := range tasks.ChildrenOf(parent.Type) {
		var childID uint64
		var childStatus string
		err := tx.QueryRowContext(ctx,
			"SELECT id, status FROM video_task WHERE group_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1",
			parent.GroupID, child).Scan(&childID, &childStatus)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("failDescendants: %w", err)
		}
		if tasks.IsTerminal(childStatus) {
			continue
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_task SET status = ?, error_msg = ?, updated_at = NOW(3) WHERE id = ?",
			tasks.StatusFailed, "upstream_failed", childID); err != nil {
			return fmt.Errorf("failDescendants: %w", err)
		}
		if err := s.failDescendants(ctx, tx, &tasks.Row{Type: child, GroupID: parent.GroupID}); err != nil {
			return fmt.Errorf("failDescendants: %w", err)
		}
	}
	return nil
}

func memberStatus(ctx context.Context, tx *sql.Tx, groupID uint64, taskType string) (string, error) {
	var status string
	err := tx.QueryRowContext(ctx,
		"SELECT status FROM video_task WHERE group_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1",
		groupID, taskType).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return status, err
}

func payloadString(raw []byte, key string) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

func nullableBytes(b []byte) any {
	if len(b) == 0 {
		return nil
	}
	return b
}

func trimReason(msg string) string {
	if len(msg) > 1000 {
		return msg[:1000]
	}
	return msg
}

func trimLive(msg string) string {
	if len(msg) > 200 {
		return msg[:200]
	}
	return msg
}
