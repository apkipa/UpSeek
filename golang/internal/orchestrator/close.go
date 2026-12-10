package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"upseek/internal/blob"
	"upseek/internal/cluster"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/media"
	"upseek/internal/metrics"
	"upseek/internal/objgc"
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
// triggers an inline/startup Elasticsearch subtitle re-sync.
const CurrentNormVersion = search.CurrentNormVersion

// Service is the Master orchestrator: it owns MySQL state transitions, direct
// S3 asset key allocation + obj_gc_queue lifecycle, inline Elasticsearch subtitle
// indexing, Qdrant point commits, and downstream DAG dispatch (DESIGN_v2 §2.1,
// §3.1, §3.4).
type Service struct {
	db      *sql.DB
	blob    *blob.Client
	pub     queue.Publisher
	cache   *redis.Client
	idx     search.IndexStore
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

func (s *Service) WithSearchIndex(idx search.IndexStore) *Service {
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

func (s *Service) writeStopTombstone(ctx context.Context, taskID uint64, dispatchGen int64) {
	if s.blob == nil || taskID == 0 {
		return
	}
	tctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = s.blob.PutBytes(tctx, blob.TmpCancelKey(taskID, dispatchGen), []byte("1"), "text/plain")
}

func (s *Service) checkEventActive(ctx context.Context, taskID uint64, evtGen int64) bool {
	row, err := tasks.GetByID(ctx, s.db, taskID, false)
	if err != nil {
		return false
	}
	if row == nil || tasks.IsTerminal(row.Status) || isStaleGen(row, evtGen) {
		s.writeStopTombstone(ctx, taskID, evtGen)
		return false
	}
	return isSettleable(row.Status)
}

// dispatchGenMatchSQL enforces the same generation fencing as isStaleGen inside
// unlocked HandleEvent UPDATE statements, preventing a stale event that raced
// past checkEventActive from flipping a newly retried PENDING generation into
// RUNNING before BuildWorkMessage dispatches it.
const dispatchGenMatchSQL = "COALESCE(JSON_VALUE(payload_json, '$.dispatch_gen' RETURNING SIGNED DEFAULT 0 ON EMPTY DEFAULT 0 ON ERROR), 0) IN (0, ?)"

// HandleEvent processes asynchronous start/progress/log/retry telemetry sent by
// stateless Workers. Out-of-order, stale-generation, or duplicate arrival after
// terminal settlement is ignored and writes a generation-scoped stop tombstone.
func (s *Service) HandleEvent(ctx context.Context, evt queue.EventMessage) error {
	if evt.TaskID == 0 {
		return nil
	}
	if !s.checkEventActive(ctx, evt.TaskID, evt.DispatchGen) {
		return nil
	}
	switch evt.Kind {
	case "start":
		res, err := s.db.ExecContext(ctx,
			"UPDATE video_task SET status = ?, updated_at = NOW(3) WHERE id = ? AND status IN (?, ?) AND "+dispatchGenMatchSQL,
			tasks.StatusRunning, evt.TaskID, tasks.StatusPending, tasks.StatusRunning, evt.DispatchGen)
		if err != nil {
			return fmt.Errorf("HandleEvent(start): %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 && !s.checkEventActive(ctx, evt.TaskID, evt.DispatchGen) {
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
		res, err := s.db.ExecContext(ctx,
			"UPDATE video_task SET updated_at = NOW(3) WHERE id = ? AND status = ? AND "+dispatchGenMatchSQL,
			evt.TaskID, tasks.StatusRunning, evt.DispatchGen)
		if err != nil {
			return fmt.Errorf("HandleEvent(progress): %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 && !s.checkEventActive(ctx, evt.TaskID, evt.DispatchGen) {
			return nil
		}
		s.live.Set(ctx, evt.TaskID, evt.Pct, evt.Phase)
		if evt.Message != "" {
			s.live.Log(ctx, evt.GroupID, evt.TaskID, evt.TaskType, evt.Level, evt.Message)
		}
		s.notify(evt.VideoItemID)

	case "heartbeat":
		res, err := s.db.ExecContext(ctx,
			"UPDATE video_task SET updated_at = NOW(3) WHERE id = ? AND status = ? AND "+dispatchGenMatchSQL,
			evt.TaskID, tasks.StatusRunning, evt.DispatchGen)
		if err != nil {
			return fmt.Errorf("HandleEvent(heartbeat): %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			_ = s.checkEventActive(ctx, evt.TaskID, evt.DispatchGen)
		}

	case "log":
		if evt.Message != "" {
			s.live.Log(ctx, evt.GroupID, evt.TaskID, evt.TaskType, evt.Level, evt.Message)
		}
		s.notify(evt.VideoItemID)

	case "retry":
		res, err := s.db.ExecContext(ctx,
			"UPDATE video_task SET status = ?, retry_count = ?, error_msg = ?, updated_at = NOW(3) WHERE id = ? AND status IN (?, ?) AND "+dispatchGenMatchSQL,
			tasks.StatusRunning, evt.Attempt, trimReason(evt.Message), evt.TaskID, tasks.StatusPending, tasks.StatusRunning, evt.DispatchGen)
		if err != nil {
			return fmt.Errorf("HandleEvent(retry): %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 && !s.checkEventActive(ctx, evt.TaskID, evt.DispatchGen) {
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

type preparedOutputs struct {
	video   string
	audio   string
	cover   string
	avatar  string
	cc      string
	asr     string
	sprite  string
	summary string

	visualSpace  string
	visualDim    int
	visualPoints []queue.VisualClusterPoint
}

func extractDispatchGen(raw []byte) int64 {
	if len(raw) == 0 {
		return 0
	}
	var env struct {
		DispatchGen int64 `json:"dispatch_gen"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return 0
	}
	return env.DispatchGen
}

// isStaleGen reports whether a message carrying msgGen belongs to a superseded
// dispatch generation of row.
func isStaleGen(row *tasks.Row, msgGen int64) bool {
	if row == nil {
		return false
	}
	curGen := extractDispatchGen(row.Payload)
	return curGen > 0 && msgGen != curGen
}

func extractOutKeys(raw []byte) queue.OutKeys {
	if len(raw) == 0 {
		return queue.OutKeys{}
	}
	var env struct {
		OutKeys queue.OutKeys `json:"out_keys"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return queue.OutKeys{}
	}
	return env.OutKeys
}

func allocateOutKeys(taskType string, videoID, creatorID uint64) queue.OutKeys {
	tok := blob.NewToken()
	switch taskType {
	case tasks.TypeFetch:
		return queue.OutKeys{
			Video:  blob.VideoAssetKey(videoID, "video", tok, "m4s"),
			Audio:  blob.VideoAssetKey(videoID, "audio", tok, "m4s"),
			Cover:  blob.VideoAssetKey(videoID, "cover", tok, "webp"),
			CC:     blob.VideoAssetKey(videoID, "cc", tok, "json"),
			Avatar: blob.AvatarKey(creatorID, tok),
		}
	case tasks.TypeDemux:
		return queue.OutKeys{
			Audio: blob.VideoAssetKey(videoID, "audio", tok, "mka"),
			Cover: blob.VideoAssetKey(videoID, "cover", tok, "webp"),
		}
	case tasks.TypeASR:
		return queue.OutKeys{
			ASR: blob.VideoAssetKey(videoID, "asr", tok, "json"),
		}
	case tasks.TypeSprite:
		return queue.OutKeys{
			Sprite: blob.VideoAssetKey(videoID, "sprite", tok, "pack"),
		}
	case tasks.TypeSummary:
		return queue.OutKeys{
			Summary: blob.VideoAssetKey(videoID, "summary", tok, "json"),
		}
	default:
		return queue.OutKeys{}
	}
}

func unpinnedWrittenKeys(pinned queue.OutKeys, written []string) []string {
	var out []string
	for _, k := range written {
		if k != "" && !pinned.Contains(k) {
			out = append(out, k)
		}
	}
	return out
}

// reclaimRejectedDone expedites ONLY still-staged obj_gc_queue entries via
// UPDATE-only SQL (objgc.Expedite / ExpediteAfter). It NEVER inserts into
// obj_gc_queue, so a duplicate TASK_DONE arriving after DONE + task-group
// cleanup (row == nil) can never resurrect and delete live committed assets.
func (s *Service) reclaimRejectedDone(ctx context.Context, row *tasks.Row, res queue.DoneResult) {
	if row == nil {
		_ = objgc.Expedite(ctx, s.db, res.WrittenKeys()...)
		return
	}
	switch row.Status {
	case tasks.StatusFailed, tasks.StatusCancelled:
		_ = objgc.ExpediteAfter(ctx, s.db, objgc.CancelGrace, extractOutKeys(row.Payload).All()...)
		_ = objgc.Expedite(ctx, s.db, res.WrittenKeys()...)
	case tasks.StatusWaiting:
		_ = objgc.Expedite(ctx, s.db, res.WrittenKeys()...)
	case tasks.StatusDone:
		pinned := extractOutKeys(row.Payload)
		if extra := unpinnedWrittenKeys(pinned, res.WrittenKeys()); len(extra) > 0 {
			_ = objgc.Expedite(ctx, s.db, extra...)
		}
	}
}

// Close settles one TASK_DONE event using (dm.TaskID, dm.DispatchGen, out_keys)
// as a Fencing Token. Workers write directly to pre-allocated immutable keys,
// so zero CopyObject or SHA-256 verification occurs on Master (DESIGN_v2 §3.1).
func (s *Service) Close(ctx context.Context, dm queue.DoneMessage) error {
	if dm.TaskID == 0 {
		return nil
	}
	if dm.Error != "" {
		row, settled, staleGen, err := s.settleFailureGen(ctx, dm.TaskID, dm.DispatchGen, dm.Error, isSettleable)
		if err != nil {
			return fmt.Errorf("Close: %w", err)
		}
		if staleGen {
			_ = objgc.Expedite(ctx, s.db, dm.Result.WrittenKeys()...)
			s.cleanupTaskTmp(ctx, dm.TaskID, dm.DispatchGen)
			s.writeStopTombstone(ctx, dm.TaskID, dm.DispatchGen)
			metrics.IncTaskClosed(taskTypeOrUnknown(row, dm.TaskType), "rejected")
			return nil
		}
		if row == nil || row.Status != tasks.StatusDone {
			_ = objgc.Expedite(ctx, s.db, dm.Result.WrittenKeys()...)
		}
		s.cleanupTaskTmp(ctx, dm.TaskID, dm.DispatchGen)
		if settled || row == nil || tasks.IsTerminal(row.Status) {
			s.writeStopTombstone(ctx, dm.TaskID, dm.DispatchGen)
		}
		if settled && row != nil {
			metrics.IncTaskClosed(row.Type, "failed")
			s.live.Set(ctx, row.ID, 0, "失败："+trimLive(dm.Error))
			s.live.Log(ctx, row.GroupID, row.ID, row.Type, "error", "任务失败："+trimLive(dm.Error))
			s.notify(row.VideoItemID)
		} else {
			metrics.IncTaskClosed(taskTypeOrUnknown(row, dm.TaskType), "rejected")
		}
		return nil
	}

	preRow, err := tasks.GetByID(ctx, s.db, dm.TaskID, false)
	if err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	if preRow == nil || !isSettleable(preRow.Status) || isStaleGen(preRow, dm.DispatchGen) {
		if preRow != nil && isStaleGen(preRow, dm.DispatchGen) {
			_ = objgc.Expedite(ctx, s.db, dm.Result.WrittenKeys()...)
		} else {
			s.reclaimRejectedDone(ctx, preRow, dm.Result)
		}
		s.cleanupTaskTmp(ctx, dm.TaskID, dm.DispatchGen)
		if preRow == nil || tasks.IsTerminal(preRow.Status) || isStaleGen(preRow, dm.DispatchGen) {
			s.writeStopTombstone(ctx, dm.TaskID, dm.DispatchGen)
		}
		if preRow != nil && preRow.Status == tasks.StatusCancelled && !isStaleGen(preRow, dm.DispatchGen) {
			s.live.Set(ctx, preRow.ID, 0, "已取消")
		}
		metrics.IncTaskClosed(taskTypeOrUnknown(preRow, dm.TaskType), "rejected")
		return nil
	}

	prePinned := extractOutKeys(preRow.Payload)
	if len(prePinned.All()) > 0 {
		if stale := unpinnedWrittenKeys(prePinned, dm.Result.WrittenKeys()); len(stale) > 0 {
			_ = objgc.Expedite(ctx, s.db, stale...)
			s.cleanupTaskTmp(ctx, dm.TaskID, dm.DispatchGen)
			s.writeStopTombstone(ctx, dm.TaskID, dm.DispatchGen)
			metrics.IncTaskClosed(preRow.Type, "rejected")
			return nil
		}
	}

	prepared, err := s.prepareOutputs(ctx, preRow, dm.Result)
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
	if row == nil || !isSettleable(row.Status) || isStaleGen(row, dm.DispatchGen) {
		_ = tx.Rollback()
		if row != nil && isStaleGen(row, dm.DispatchGen) {
			_ = objgc.Expedite(ctx, s.db, dm.Result.WrittenKeys()...)
		} else {
			s.reclaimRejectedDone(ctx, row, dm.Result)
		}
		s.cleanupTaskTmp(ctx, dm.TaskID, dm.DispatchGen)
		if row == nil || tasks.IsTerminal(row.Status) || isStaleGen(row, dm.DispatchGen) {
			s.writeStopTombstone(ctx, dm.TaskID, dm.DispatchGen)
		}
		metrics.IncTaskClosed(taskTypeOrUnknown(row, dm.TaskType), "rejected")
		return nil
	}

	pinned := extractOutKeys(row.Payload)
	if len(pinned.All()) > 0 {
		if stale := unpinnedWrittenKeys(pinned, dm.Result.WrittenKeys()); len(stale) > 0 {
			_ = tx.Rollback()
			_ = objgc.Expedite(ctx, s.db, stale...)
			s.cleanupTaskTmp(ctx, dm.TaskID, dm.DispatchGen)
			s.writeStopTombstone(ctx, dm.TaskID, dm.DispatchGen)
			metrics.IncTaskClosed(taskTypeOrUnknown(row, dm.TaskType), "rejected")
			return nil
		}
	}

	var staleVisualSpace string
	if err := s.applyFacts(ctx, tx, row, dm.Result, prepared, pinned, &staleVisualSpace); err != nil {
		return fmt.Errorf("Close: %w", err)
	}
	// Any pre-allocated optional keys in pinned that were NOT disarmed in applyFacts
	// (e.g. cc_key when CCState=absent, audio_key on silent video, avatar_key when
	// creator had no avatar) remain in obj_gc_queue; expedite them to NOW(3).
	if len(pinned.All()) > 0 {
		if err := objgc.Expedite(ctx, tx, pinned.All()...); err != nil {
			return fmt.Errorf("Close expedite unused out_keys: %w", err)
		}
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
	metrics.IncTaskClosed(row.Type, "done")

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

	s.cleanupTaskTmp(ctx, row.ID, dm.DispatchGen)
	s.writeStopTombstone(ctx, row.ID, dm.DispatchGen)
	s.live.Set(ctx, row.ID, 100, "完成")
	s.live.Log(ctx, row.GroupID, row.ID, row.Type, "info", "任务完成")
	s.notify(row.VideoItemID)

	for _, id := range nextIDs {
		s.DispatchTask(ctx, id)
	}
	return nil
}

func taskTypeOrUnknown(row *tasks.Row, fallback string) string {
	if row != nil && row.Type != "" {
		return row.Type
	}
	if fallback != "" {
		return fallback
	}
	return "UNKNOWN"
}

func checkAssetPrefix(key, prefix, field string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return "", nil
	}
	if !strings.HasPrefix(key, prefix) || strings.Contains(key, "..") {
		return "", fmt.Errorf("invalid %s %q (want prefix %q)", field, key, prefix)
	}
	return key, nil
}

func (s *Service) prepareOutputs(ctx context.Context, row *tasks.Row, res queue.DoneResult) (preparedOutputs, error) {
	var out preparedOutputs
	var err error
	vidPrefix := blob.VideoPrefix(row.VideoItemID)

	switch row.Type {
	case tasks.TypeFetch:
		if res.CCState == "found" && strings.TrimSpace(res.CCKey) == "" {
			return out, errors.New("cc_state=found without cc_key")
		}
		if out.video, err = checkAssetPrefix(res.VideoKey, vidPrefix, "video_key"); err != nil {
			return out, err
		}
		if out.audio, err = checkAssetPrefix(res.AudioKey, vidPrefix, "audio_key"); err != nil {
			return out, err
		}
		if out.cover, err = checkAssetPrefix(res.CoverKey, vidPrefix, "cover_key"); err != nil {
			return out, err
		}
		if out.avatar, err = checkAssetPrefix(res.AvatarKey, "avatars/", "avatar_key"); err != nil {
			return out, err
		}
		if out.cc, err = checkAssetPrefix(res.CCKey, vidPrefix, "cc_key"); err != nil {
			return out, err
		}

	case tasks.TypeDemux:
		if out.audio, err = checkAssetPrefix(res.AudioKey, vidPrefix, "audio_key"); err != nil {
			return out, err
		}
		if out.cover, err = checkAssetPrefix(res.CoverKey, vidPrefix, "cover_key"); err != nil {
			return out, err
		}

	case tasks.TypeASR:
		if out.asr, err = checkAssetPrefix(res.ASRKey, vidPrefix, "asr_key"); err != nil {
			return out, err
		}

	case tasks.TypeSprite:
		if out.sprite, err = checkAssetPrefix(res.SpriteKey, vidPrefix, "sprite_key"); err != nil {
			return out, err
		}

	case tasks.TypeSummary:
		if out.summary, err = checkAssetPrefix(res.SummaryKey, vidPrefix, "summary_key"); err != nil {
			return out, err
		}

	case tasks.TypeVisual:
		out.visualSpace = res.VisualSpace
		if out.visualSpace == "" {
			out.visualSpace = payloadString(row.Payload, "space")
		}
		out.visualDim = res.VisualDim
		if res.VisualTmpKey != "" && s.blob != nil {
			pts, parsedDim, gerr := loadVisualPoints(ctx, s.blob, res.VisualTmpKey)
			if gerr != nil {
				return out, fmt.Errorf("read visual points %s: %w", res.VisualTmpKey, gerr)
			}
			out.visualPoints = pts
			if out.visualDim <= 0 && parsedDim > 0 {
				out.visualDim = parsedDim
			}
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

// maxVisualBinBytes caps streamed visual.bin payloads at 1 GiB (~120k 2048-d
// cluster points) to reject corrupt/runaway objects without buffering into RAM.
const maxVisualBinBytes int64 = 1 << 30

func loadVisualPoints(ctx context.Context, bl *blob.Client, key string) ([]queue.VisualClusterPoint, int, error) {
	rc, contentLen, err := bl.GetStream(ctx, key)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rc.Close() }()

	if contentLen > maxVisualBinBytes {
		return nil, 0, fmt.Errorf("object size %d exceeds %d bytes", contentLen, maxVisualBinBytes)
	}
	return queue.ReadVisualPoints(rc, maxVisualBinBytes)
}

func disarmKeys(ctx context.Context, tx *sql.Tx, pinned queue.OutKeys, keys ...string) error {
	if len(pinned.All()) > 0 {
		return objgc.DisarmStaged(ctx, tx, keys...)
	}
	return objgc.Disarm(ctx, tx, keys...)
}

func (s *Service) applyFacts(ctx context.Context, tx *sql.Tx, row *tasks.Row, res queue.DoneResult, p preparedOutputs, pinned queue.OutKeys, staleVisualSpace *string) error {
	switch row.Type {
	case tasks.TypeFetch, tasks.TypeDemux:
		var (
			creatorID   uint64
			oldVideo    string
			oldAudio    string
			oldCover    string
			oldCC       string
			curDuration uint32
		)
		if err := tx.QueryRowContext(ctx,
			"SELECT creator_id, video_key, audio_key, cover_key, cc_key, duration_sec "+
				"FROM video_item WHERE id = ?",
			row.VideoItemID).Scan(&creatorID, &oldVideo, &oldAudio, &oldCover, &oldCC, &curDuration); err != nil {
			return fmt.Errorf("applyFacts(%s): %w", row.Type, err)
		}

		finalVideo := p.video
		if finalVideo == "" {
			finalVideo = oldVideo
		}
		if finalVideo == "" {
			return fmt.Errorf("applyFacts(%s): missing video_key", row.Type)
		}

		finalAudio := p.audio
		finalCover := oldCover
		if p.cover != "" {
			finalCover = p.cover
		}

		finalDuration := curDuration
		if res.DurationSec != nil && *res.DurationSec > 0 {
			finalDuration = uint32(math.Round(*res.DurationSec))
		}

		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET media_status = ?, video_key = ?, audio_key = ?, cover_key = ?, duration_sec = ? WHERE id = ?",
			tasks.TrackReady, finalVideo, finalAudio, finalCover, finalDuration, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts(%s): %w", row.Type, err)
		}
		if err := disarmKeys(ctx, tx, pinned, p.video, p.audio, p.cover); err != nil {
			return err
		}
		if err := objgc.RetireReplaced(ctx, tx, objgc.RetireGrace, oldVideo, finalVideo); err != nil {
			return err
		}
		if err := objgc.RetireReplaced(ctx, tx, objgc.RetireGrace, oldAudio, finalAudio); err != nil {
			return err
		}
		if p.cover != "" {
			if err := objgc.RetireReplaced(ctx, tx, objgc.RetireGrace, oldCover, finalCover); err != nil {
				return err
			}
		}

		if p.avatar != "" {
			// Lock creator row (strict video_item -> creator hierarchy) so concurrent
			// FETCH completions for the same creator never read stale oldAvatar and
			// leak intermediate avatar_key objects.
			var oldAvatar string
			if err := tx.QueryRowContext(ctx,
				"SELECT avatar_key FROM creator WHERE id = ? FOR UPDATE", creatorID).Scan(&oldAvatar); err != nil {
				return fmt.Errorf("applyFacts(%s) lock creator avatar: %w", row.Type, err)
			}
			if p.avatar != oldAvatar {
				if _, err := tx.ExecContext(ctx,
					"UPDATE creator SET avatar_key = ? WHERE id = ?", p.avatar, creatorID); err != nil {
					return fmt.Errorf("applyFacts(%s) avatar: %w", row.Type, err)
				}
				if err := disarmKeys(ctx, tx, pinned, p.avatar); err != nil {
					return err
				}
				if err := objgc.RetireReplaced(ctx, tx, objgc.RetireGrace, oldAvatar, p.avatar); err != nil {
					return err
				}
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
				"UPDATE video_item SET cc_status = ?, cc_key = ?, norm_version = 0 WHERE id = ?",
				tasks.TrackReady, p.cc, row.VideoItemID); err != nil {
				return fmt.Errorf("applyFacts(%s) cc found: %w", row.Type, err)
			}
			if err := disarmKeys(ctx, tx, pinned, p.cc); err != nil {
				return err
			}
			if err := objgc.RetireReplaced(ctx, tx, objgc.RetireGrace, oldCC, p.cc); err != nil {
				return err
			}
		case "absent":
			if _, err := tx.ExecContext(ctx,
				"UPDATE video_item SET cc_status = ?, cc_key = '', norm_version = 0 WHERE id = ?",
				tasks.TrackEmpty, row.VideoItemID); err != nil {
				return fmt.Errorf("applyFacts(%s) cc absent: %w", row.Type, err)
			}
			if err := objgc.RetireReplaced(ctx, tx, objgc.RetireGrace, oldCC, ""); err != nil {
				return err
			}
		case "unknown", "":
			// Preserve existing cc_status/cc_key (e.g. FILE_UPLOAD DEMUX stays EMPTY,
			// FETCH redo without credentials does not wipe an already READY CC track).
		}

	case tasks.TypeASR:
		var oldASR string
		if err := tx.QueryRowContext(ctx,
			"SELECT asr_key FROM video_item WHERE id = ?", row.VideoItemID).Scan(&oldASR); err != nil {
			return fmt.Errorf("applyFacts(ASR): %w", err)
		}
		status := tasks.TrackEmpty
		if p.asr != "" {
			status = tasks.TrackReady
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET asr_status = ?, asr_key = ?, norm_version = 0 WHERE id = ?",
			status, p.asr, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts(ASR): %w", err)
		}
		if p.asr != "" {
			if err := disarmKeys(ctx, tx, pinned, p.asr); err != nil {
				return err
			}
		}
		if err := objgc.RetireReplaced(ctx, tx, objgc.RetireGrace, oldASR, p.asr); err != nil {
			return err
		}

	case tasks.TypeSprite:
		var oldSprite string
		if err := tx.QueryRowContext(ctx,
			"SELECT sprite_key FROM video_item WHERE id = ?", row.VideoItemID).Scan(&oldSprite); err != nil {
			return fmt.Errorf("applyFacts(SPRITE): %w", err)
		}
		status := tasks.TrackEmpty
		if p.sprite != "" {
			status = tasks.TrackReady
		}
		var backfillDur uint32
		if res.DurationSec != nil && *res.DurationSec > 0 {
			backfillDur = uint32(math.Round(*res.DurationSec))
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET sprite_status = ?, sprite_key = ?, "+
				"duration_sec = CASE WHEN duration_sec = 0 AND ? > 0 THEN ? ELSE duration_sec END "+
				"WHERE id = ?",
			status, p.sprite, backfillDur, backfillDur, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts(SPRITE): %w", err)
		}
		if p.sprite != "" {
			if err := disarmKeys(ctx, tx, pinned, p.sprite); err != nil {
				return err
			}
		}
		if err := objgc.RetireReplaced(ctx, tx, objgc.RetireGrace, oldSprite, p.sprite); err != nil {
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
		var oldSummary string
		if err := tx.QueryRowContext(ctx,
			"SELECT summary_key FROM video_item WHERE id = ?", row.VideoItemID).Scan(&oldSummary); err != nil {
			return fmt.Errorf("applyFacts(SUMMARY): %w", err)
		}
		status := tasks.TrackEmpty
		if p.summary != "" {
			status = tasks.TrackReady
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_item SET summary_status = ?, summary_key = ? WHERE id = ?",
			status, p.summary, row.VideoItemID); err != nil {
			return fmt.Errorf("applyFacts(SUMMARY): %w", err)
		}
		if p.summary != "" {
			if err := disarmKeys(ctx, tx, pinned, p.summary); err != nil {
				return err
			}
		}
		if err := objgc.RetireReplaced(ctx, tx, objgc.RetireGrace, oldSummary, p.summary); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) cleanupTaskTmp(ctx context.Context, taskID uint64, dispatchGen int64) {
	if s.blob == nil || taskID == 0 {
		return
	}
	_ = s.blob.DeletePrefix(ctx, blob.TmpGenPrefix(taskID, dispatchGen))
}

// FailTask terminalizes a row regardless of dispatch generation (used by 24h
// stale sweep). Idempotent when the row is already terminal.
func (s *Service) FailTask(ctx context.Context, taskID uint64, reason string) error {
	return s.FailTaskWithGen(ctx, taskID, 0, reason)
}

// FailTaskWithGen terminalizes a row only when dispatchGen == 0 or matches the
// row's current dispatch_gen (used by DLQ and in-process Close retry fallback
// so a stale pre-retry dead letter never kills an active retry).
func (s *Service) FailTaskWithGen(ctx context.Context, taskID uint64, dispatchGen int64, reason string) error {
	row, settled, staleGen, err := s.settleFailureGen(ctx, taskID, dispatchGen, reason, func(st string) bool { return !tasks.IsTerminal(st) })
	if err != nil {
		return fmt.Errorf("FailTask: %w", err)
	}
	if staleGen {
		s.cleanupTaskTmp(ctx, taskID, dispatchGen)
		s.writeStopTombstone(ctx, taskID, dispatchGen)
		return nil
	}
	curGen := dispatchGen
	if curGen <= 0 && row != nil {
		curGen = extractDispatchGen(row.Payload)
	}
	if settled || row == nil || tasks.IsTerminal(row.Status) {
		s.writeStopTombstone(ctx, taskID, curGen)
	}
	if settled && row != nil {
		s.cleanupTaskTmp(ctx, taskID, curGen)
		s.live.Set(ctx, row.ID, 0, "失败："+trimLive(reason))
		s.live.Log(ctx, row.GroupID, row.ID, row.Type, "error", "任务失败："+trimLive(reason))
		s.notify(row.VideoItemID)
	}
	return nil
}

// FailPendingTask records a dispatch failure only while the row is still
// PENDING, propagating the failure to WAITING descendants under LockVideo.
func (s *Service) FailPendingTask(ctx context.Context, taskID uint64, reason string) error {
	row, settled, _, err := s.settleFailureGen(ctx, taskID, 0, reason, func(st string) bool { return st == tasks.StatusPending })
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

func (s *Service) settleFailureGen(ctx context.Context, taskID uint64, msgGen int64, reason string, allow func(status string) bool) (*tasks.Row, bool, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, false, err
	}
	defer func() { _ = tx.Rollback() }()

	row, err := tasks.GetByID(ctx, tx, taskID, false)
	if err != nil {
		return nil, false, false, err
	}
	if row == nil {
		return nil, false, false, nil
	}
	if msgGen > 0 && isStaleGen(row, msgGen) {
		return row, false, true, nil
	}
	if !allow(row.Status) {
		return row, false, false, nil
	}
	if err := tasks.LockVideo(ctx, tx, row.VideoItemID); err != nil {
		return nil, false, false, err
	}
	row, err = tasks.GetByID(ctx, tx, taskID, true)
	if err != nil {
		return nil, false, false, err
	}
	if row == nil {
		return nil, false, false, nil
	}
	if msgGen > 0 && isStaleGen(row, msgGen) {
		return row, false, true, nil
	}
	if !allow(row.Status) {
		return row, false, false, nil
	}
	if _, err := tx.ExecContext(ctx,
		"UPDATE video_task SET status = ?, error_msg = ?, updated_at = NOW(3) WHERE id = ?",
		tasks.StatusFailed, trimReason(reason), row.ID); err != nil {
		return nil, false, false, err
	}
	if err := objgc.ExpediteAfter(ctx, tx, objgc.CancelGrace, extractOutKeys(row.Payload).All()...); err != nil {
		return nil, false, false, err
	}
	if err := s.failDescendants(ctx, tx, row); err != nil {
		return nil, false, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, false, err
	}
	return row, true, false, nil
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
		videoKey    string
		audioKey    string
		coverKey    string
		ccKey       string
		asrKey      string
		spriteKey   string
		platform    string
		creatorName string
	)
	err = s.db.QueryRowContext(ctx,
		"SELECT v.creator_id, v.source_url, v.title, v.part_title, "+
			"COALESCE(v.description, ''), v.duration_sec, v.pub_time, v.tags_json, "+
			"v.video_key, v.audio_key, v.cover_key, v.cc_key, v.asr_key, v.sprite_key, "+
			"c.platform, c.name "+
			"FROM video_item v JOIN creator c ON c.id = v.creator_id WHERE v.id = ?",
		row.VideoItemID).Scan(
		&creatorID, &sourceURL, &title, &partTitle,
		&description, &durationSec, &pubTime, &tagsJSON,
		&videoKey, &audioKey, &coverKey, &ccKey, &asrKey, &spriteKey,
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
		VideoKey:    videoKey,
		AudioKey:    audioKey,
		CoverKey:    coverKey,
		CCKey:       ccKey,
		ASRKey:      asrKey,
		SpriteKey:   spriteKey,
		CreatorName: creatorName,
		Title:       title,
		PartTitle:   partTitle,
		Description: description,
		DurationSec: int(durationSec),
	}
	if pubTime.Valid {
		wm.PubTS = pubTime.Time.Unix()
	}

	var (
		pinSpace string
		pinModel string
	)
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
		if wm.VideoKey == "" {
			return nil, errors.New("DEMUX task missing video_item.video_key")
		}

	case tasks.TypeSprite:
		if wm.VideoKey == "" {
			return nil, errors.New("SPRITE task missing video_item.video_key")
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
		if wm.VideoKey == "" {
			return nil, errors.New("VISUAL task missing video_item.video_key")
		}
		pinnedSpace, _ := payloadMap["space"].(string)
		if s.cfg != nil {
			spec, serr := providers.VisualSpec(ctx, s.cfg, pinnedSpace)
			if serr != nil {
				return nil, serr
			}
			wm.ModelSpec = spec
			if pinnedSpace == "" && spec.Space != "" {
				pinSpace = spec.Space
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
				pinModel = spec.Model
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

	// Atomically lock the PENDING row, pin dispatch_gen + out_keys + space/model,
	// and stage out_keys in obj_gc_queue inside one short transaction so concurrent
	// ReconcilePending, cancelTaskGroup, or Close calls can never race on payload_json.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin pin dispatch tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	lockedRow, err := tasks.GetByID(ctx, tx, taskID, true)
	if err != nil {
		return nil, err
	}
	if lockedRow == nil || lockedRow.Status != tasks.StatusPending {
		return nil, nil
	}

	lockedMap := map[string]any{}
	if len(lockedRow.Payload) > 0 {
		_ = json.Unmarshal(lockedRow.Payload, &lockedMap)
	}
	dirty := false
	curGen := extractDispatchGen(lockedRow.Payload)
	if curGen <= 0 {
		curGen = 1
		lockedMap["dispatch_gen"] = curGen
		dirty = true
	}
	if pinSpace != "" {
		if _, has := lockedMap["space"]; !has {
			lockedMap["space"] = pinSpace
			dirty = true
		}
	}
	if pinModel != "" {
		if _, has := lockedMap["model"]; !has {
			lockedMap["model"] = pinModel
			dirty = true
		}
	}
	outKeys := extractOutKeys(lockedRow.Payload)
	if len(outKeys.All()) == 0 {
		outKeys = allocateOutKeys(lockedRow.Type, lockedRow.VideoItemID, creatorID)
		if len(outKeys.All()) > 0 {
			lockedMap["out_keys"] = outKeys
			dirty = true
		}
	}
	if dirty {
		raw, merr := json.Marshal(lockedMap)
		if merr != nil {
			return nil, fmt.Errorf("marshal dispatch payload: %w", merr)
		}
		if _, err := tx.ExecContext(ctx,
			"UPDATE video_task SET payload_json = ? WHERE id = ? AND status = ?",
			string(raw), lockedRow.ID, tasks.StatusPending); err != nil {
			return nil, fmt.Errorf("pin dispatch payload: %w", err)
		}
	}
	if len(outKeys.All()) > 0 {
		if err := objgc.Stage(ctx, tx, objgc.StageGrace, outKeys.All()...); err != nil {
			return nil, fmt.Errorf("stage output keys: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit dispatch pin: %w", err)
	}

	wm.DispatchGen = curGen
	wm.Out = outKeys

	return wm, nil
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
		var (
			childID      uint64
			childStatus  string
			childPayload []byte
		)
		err := tx.QueryRowContext(ctx,
			"SELECT id, status, payload_json FROM video_task WHERE group_id = ? AND task_type = ? ORDER BY id DESC LIMIT 1",
			parent.GroupID, child).Scan(&childID, &childStatus, &childPayload)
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
		if err := objgc.ExpediteAfter(ctx, tx, objgc.CancelGrace, extractOutKeys(childPayload).All()...); err != nil {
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
