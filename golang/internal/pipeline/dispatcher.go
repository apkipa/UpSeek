package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/blevesearch/bleve/v2"

	"upseek/internal/blob"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/imageio"
	"upseek/internal/media"
	"upseek/internal/orchestrator"
	"upseek/internal/progress"
	"upseek/internal/providers"
	"upseek/internal/queue"
	"upseek/internal/retry"
	"upseek/internal/tasklive"
	"upseek/internal/tasks"
	"upseek/internal/vector"
)

// errTaskCancelled lets a long worker stop at a batch boundary; the row is
// already CANCELLED, so Close drops the late report (§3.1.3⑦).
var errTaskCancelled = errors.New("task cancelled")

// Dispatcher is the interim in-process driver for PENDING task rows. It claims
// rows with the same CAS the MQ consumer uses, so switching transports later
// does not change the state machine.
type Dispatcher struct {
	db         *db.DB
	blob       *blob.Client
	orch       *orchestrator.Service
	index      bleve.Index
	vectors    *vector.Client
	cfg        *db.SysConfig
	hub        *progress.Hub
	extractors *extractor.Registry
	live       *tasklive.Store
	pub        queue.Publisher
	interval   time.Duration
	workers    map[string]func(context.Context, *tasks.Row) (orchestrator.Result, error)
}

func New(database *db.DB, bl *blob.Client, orch *orchestrator.Service, idx bleve.Index, vectors *vector.Client, cfg *db.SysConfig, hub *progress.Hub, extractors *extractor.Registry) *Dispatcher {
	d := &Dispatcher{db: database, blob: bl, orch: orch, index: idx, vectors: vectors, cfg: cfg, hub: hub, extractors: extractors, interval: 2 * time.Second}
	d.workers = map[string]func(context.Context, *tasks.Row) (orchestrator.Result, error){
		tasks.TypeMedia:   d.runMedia,
		tasks.TypeFrames:  d.runFrames,
		tasks.TypeASR:     d.runASR,
		tasks.TypeIndex:   d.runIndex,
		tasks.TypeVisual:  d.runVisual,
		tasks.TypeSummary: d.runSummary,
	}
	return d
}

// WithTaskLive attaches the transient Redis progress/log store. It is optional:
// task state stays correct when Redis is unavailable, only the UI telemetry
// disappears.
func (d *Dispatcher) WithTaskLive(live *tasklive.Store) *Dispatcher {
	d.live = live
	return d
}

func (d *Dispatcher) report(ctx context.Context, row *tasks.Row, percent int, text string) {
	if d.live != nil {
		d.live.Set(ctx, row.ID, percent, text)
	}
}

func (d *Dispatcher) log(ctx context.Context, row *tasks.Row, level, message string) {
	if d.live != nil {
		d.live.Log(ctx, row.GroupID, row.ID, row.Type, level, message)
	}
}

func (d *Dispatcher) Run(ctx context.Context) {
	t := time.NewTicker(d.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.tick(ctx)
		}
	}
}

func (d *Dispatcher) tick(ctx context.Context) {
	for i := 0; i < 4; i++ {
		row, err := d.claim(ctx)
		if err != nil {
			slog.Warn("claim lease", "err", err)
			return
		}
		if row == nil {
			return
		}
		d.execute(ctx, row)
	}
}

func (d *Dispatcher) claim(ctx context.Context) (*tasks.Row, error) {
	for taskType := range d.workers {
		var id uint64
		query := "SELECT id FROM video_task WHERE status = ? AND task_type = ?"
		if taskType == tasks.TypeMedia {
			// A PENDING upload MEDIA row is driven by the browser's multipart
			// calls, never by a worker (§3.2); claiming it here would race
			// upload/init and turn a valid session into a spurious failure.
			query += " AND COALESCE(JSON_UNQUOTE(JSON_EXTRACT(payload_json, '$.driver')), '') <> 'upload'"
		}
		query += " ORDER BY id LIMIT 1"
		err := d.db.QueryRowContext(ctx, query, tasks.StatusPending, taskType).Scan(&id)
		if err != nil {
			continue
		}
		res, err := d.db.ExecContext(ctx,
			"UPDATE video_task SET status = ?, updated_at = NOW(3) WHERE id = ? AND status = ?",
			tasks.StatusRunning, id, tasks.StatusPending)
		if err != nil {
			return nil, err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			continue
		}
		row, err := tasks.GetByID(ctx, d.db, id, false)
		if err != nil {
			return nil, err
		}
		d.publish(row.VideoItemID)
		return row, nil
	}
	return nil, nil
}

func (d *Dispatcher) runWorker(ctx context.Context, row *tasks.Row) (orchestrator.Result, error) {
	worker := d.workers[row.Type]
	if worker == nil {
		return orchestrator.Result{}, fmt.Errorf("no worker for %s", row.Type)
	}
	return worker(ctx, row)
}

// visualFor pins the active model entry into the task payload on first claim so
// a mid-run config switch cannot mix vector spaces (§2.3). A retry reuses the
// pinned snapshot instead of the current config.
func (d *Dispatcher) visualFor(ctx context.Context, row *tasks.Row) (providers.Visual, error) {
	if len(row.Payload) > 0 {
		var snap providers.VisualSnapshot
		// Stub entries carry no upstream model id; HTTP drivers require either an
		// explicit model or a post-model-field snapshot.
		if err := json.Unmarshal(row.Payload, &snap); err == nil && snap.Space != "" && (snap.Model.Model != "" || snap.Driver == providers.DriverStub) {
			return providers.FromSnapshot(ctx, d.cfg, snap)
		}
	}
	visual, err := providers.LoadVisual(ctx, d.cfg)
	if err != nil {
		return providers.Visual{}, err
	}
	raw, err := json.Marshal(visual.Snapshot())
	if err != nil {
		return providers.Visual{}, err
	}
	var kv map[string]any
	if err := json.Unmarshal(raw, &kv); err != nil {
		return providers.Visual{}, err
	}
	// Merge rather than overwrite so an earlier attempt's expire_at/total_batches
	// survive when upgrading an incomplete legacy snapshot (§6.1).
	if err := d.mergeRowPayload(ctx, row, kv); err != nil {
		return providers.Visual{}, err
	}
	return visual, nil
}

// cancelled reports a user cancel so batch loops can exit early. The task
// context is already cancelled when a worker notices, so detach the probe from
// that cancellation; otherwise the SELECT would fail and report "not cancelled".
func (d *Dispatcher) cancelled(ctx context.Context, taskID uint64) bool {
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	var status string
	if err := d.db.QueryRowContext(qctx, "SELECT status FROM video_task WHERE id = ?", taskID).Scan(&status); err != nil {
		return false
	}
	return status == tasks.StatusCancelled
}

// taskContext cancels a worker as soon as its row leaves RUNNING. The dispatcher
// cannot rely on the HTTP cancel handler to reach a worker: with MQ enabled the
// cancel request and the consumer may live in different processes. Polling the
// same row that settlement uses keeps cancellation transport-independent.
func (d *Dispatcher) taskContext(ctx context.Context, taskID uint64) (context.Context, context.CancelFunc) {
	taskCtx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-taskCtx.Done():
				return
			case <-t.C:
				if d.cancelled(ctx, taskID) {
					cancel()
					return
				}
			}
		}
	}()
	return taskCtx, cancel
}

func (d *Dispatcher) execute(ctx context.Context, row *tasks.Row) {
	for {
		attempt := row.RetryCount + 1
		d.report(ctx, row, 1, fmt.Sprintf("第 %d 次执行", attempt))
		d.log(ctx, row, "info", fmt.Sprintf("任务开始（第 %d 次）", attempt))
		taskCtx, cancelTask := d.taskContext(ctx, row.ID)
		res, err := d.runWorker(taskCtx, row)
		cancelTask()
		if err != nil {
			d.log(ctx, row, "warn", "阶段失败："+trimErrText(err.Error()))
			if delay, ok := retry.Delay(err); ok && row.RetryCount < maxWorkAttempts {
				next := row.RetryCount + 1
				if _, uerr := d.db.ExecContext(ctx,
					"UPDATE video_task SET retry_count = ?, error_msg = ? WHERE id = ? AND status = ?",
					next, trimErrText(err.Error()), row.ID, tasks.StatusRunning); uerr == nil {
					row.RetryCount = next
					d.report(ctx, row, 5, fmt.Sprintf("等待重试（%s）", delay))
					d.log(ctx, row, "warn", fmt.Sprintf("将在 %s 后重试（第 %d 次）", delay, next))
					slog.Warn("task retry", "task_id", row.ID, "type", row.Type, "delay_ms", delay.Milliseconds(), "attempt", next, "err", err)
					d.publish(row.VideoItemID)
					select {
					case <-time.After(delay):
					case <-ctx.Done():
						return
					}
					continue
				}
			}
		}
		if err == nil {
			d.report(ctx, row, 99, "写入任务结果")
		}
		if cerr := d.orch.Close(ctx, row.ID, err, res); cerr != nil {
			d.log(ctx, row, "error", "写入任务结果失败："+trimErrText(cerr.Error()))
			slog.Error("close task", "task_id", row.ID, "err", cerr)
			return
		}
		if err == nil {
			if d.cancelled(ctx, row.ID) {
				d.report(ctx, row, 0, "已取消")
				d.log(ctx, row, "warn", "任务已取消")
			} else {
				d.report(ctx, row, 100, "完成")
				d.log(ctx, row, "info", "任务完成")
			}
		} else {
			d.report(ctx, row, 0, "失败："+trimErrText(err.Error()))
			d.log(ctx, row, "error", "任务失败："+trimErrText(err.Error()))
		}
		d.afterSettled(ctx, row.VideoItemID, row.ID, row.Type, err == nil)
		return
	}
}

// mergePayload records worker facts on the task row. The TASK_DONE contract
// only carries FRAMES duration, so CC state and vector counts live here (§6.3).
func (d *Dispatcher) mergePayload(ctx context.Context, taskID uint64, kv map[string]any) error {
	_, err := d.mergeTaskPayload(ctx, taskID, kv)
	return err
}

func (d *Dispatcher) mergeRowPayload(ctx context.Context, row *tasks.Row, kv map[string]any) error {
	b, err := d.mergeTaskPayload(ctx, row.ID, kv)
	if err != nil {
		return err
	}
	row.Payload = b
	return nil
}

func (d *Dispatcher) mergeTaskPayload(ctx context.Context, taskID uint64, kv map[string]any) ([]byte, error) {
	var raw []byte
	if err := d.db.QueryRowContext(ctx,
		"SELECT payload_json FROM video_task WHERE id = ?", taskID).Scan(&raw); err != nil {
		return nil, fmt.Errorf("mergePayload: %w", err)
	}
	m := map[string]any{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	for k, v := range kv {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("mergePayload: %w", err)
	}
	if err := d.updateRunningPayload(ctx, taskID, b); err != nil {
		return nil, err
	}
	return b, nil
}

// updateRunningPayload persists resumable facts (segment plan, model snapshot,
// vector batch count, temp artifact expiry) on the worker's own row. The CAS
// keeps progress inside the RUNNING lease: once closeTask or cancel settled the
// row, a late batch must not resurrect stale payload state (§3.1③).
func (d *Dispatcher) updateRunningPayload(ctx context.Context, taskID uint64, raw []byte) error {
	res, err := d.db.ExecContext(ctx,
		"UPDATE video_task SET payload_json = ? WHERE id = ? AND status = ?",
		string(raw), taskID, tasks.StatusRunning)
	if err != nil {
		slog.Error("update task payload", "task_id", taskID, "err", err)
		return fmt.Errorf("updateRunningPayload: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// The row left RUNNING under us (cancel or close); the fact is stale, not
		// an error the worker should retry against a settled row.
		slog.Info("update task payload skipped", "task_id", taskID, "reason", "row left RUNNING")
	}
	return nil
}

func (d *Dispatcher) afterSettled(ctx context.Context, videoID, taskID uint64, taskType string, succeeded bool) {
	d.publish(videoID)
	if succeeded && taskType == tasks.TypeVisual {
		// Step four of the generation swap runs even for an empty generation so
		// every non-current point is removed (§4.1).
		if space := d.payloadValue(ctx, taskID, "space"); space != "" {
			d.cleanupVisual(ctx, videoID, taskID, space)
		}
	}
}

func (d *Dispatcher) payloadValue(ctx context.Context, taskID uint64, key string) string {
	var raw []byte
	if err := d.db.QueryRowContext(ctx,
		"SELECT payload_json FROM video_task WHERE id = ?", taskID).Scan(&raw); err != nil {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	v, _ := m[key].(string)
	return v
}

// cleanupVisual drops every generation except the one just stamped and any
// generation still in flight. A redo may create a fresh group and write points
// after this close committed but before cleanup ran; those points must survive
// until their own close, while failed/cancelled generations must not leak
// forever (DESIGN_v2 §4.1 step 4).
func (d *Dispatcher) cleanupVisual(ctx context.Context, videoID, taskID uint64, model string) {
	// Only a generation that actually won the flip may evict older points. A
	// cancel racing the worker's success leaves visual_ver untouched; cleaning
	// then would delete the still-current generation. A zero-point generation
	// stamps visual_ver = 0 but still won: its older points must go, while a
	// newer in-flight generation (visual_ver > taskID) is preserved below.
	var (
		current uint64
		status  string
	)
	if err := d.db.QueryRowContext(ctx,
		"SELECT COALESCE(v.visual_ver, 0), t.status FROM video_item v JOIN video_task t ON t.id = ? WHERE v.id = ?",
		taskID, videoID).Scan(&current, &status); err != nil {
		return
	}
	if current != taskID && (current != 0 || status != tasks.StatusDone) {
		return
	}
	collection := "visual_frames_" + model
	// Preserve the winning generation plus every generation whose task is still
	// unsettled. Everything else (older successes, failed and cancelled redo
	// attempts) is garbage per §4.1 step 4.
	keep := []vector.Condition{vector.Eq("visual_ver", taskID)}
	rows, err := d.db.QueryContext(ctx,
		"SELECT id FROM video_task WHERE video_item_id = ? AND task_type = ? AND status IN (?, ?, ?) AND id <> ?",
		videoID, tasks.TypeVisual, tasks.StatusWaiting, tasks.StatusPending, tasks.StatusRunning, taskID)
	if err == nil {
		for rows.Next() {
			var id uint64
			if rows.Scan(&id) == nil {
				keep = append(keep, vector.Eq("visual_ver", id))
			}
		}
		if rerr := rows.Err(); rerr != nil {
			// A partial keep-list would delete the points of a generation that
			// is still unsettled, so skip the cleanup rather than run it short.
			slog.Warn("cleanup vectors skipped: generation scan failed", "video_id", videoID, "err", rerr)
			_ = rows.Close()
			return
		}
		_ = rows.Close()
	}
	if derr := d.vectors.DeleteByFilter(ctx, collection, vector.Filter{
		Must:    []vector.Condition{vector.Eq("video_item_id", videoID)},
		MustNot: keep,
	}); derr != nil {
		slog.Warn("cleanup vectors", "video_id", videoID, "err", derr)
	}
}

// WithPublisher switches this dispatcher to out-of-band dispatch.
func (d *Dispatcher) WithPublisher(p queue.Publisher) *Dispatcher {
	d.pub = p
	return d
}

func (d *Dispatcher) publish(videoID uint64) {
	if d.hub != nil {
		d.hub.Publish(videoID)
	}
}

type manifestFrame struct {
	Seq      int     `json:"seq"`
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
	Key      string  `json:"key"`
}

type manifest struct {
	VideoItemID uint64          `json:"video_item_id"`
	TaskID      uint64          `json:"task_id"`
	Frames      []manifestFrame `json:"frames"`
}

// runFrames decodes the permanent media object, folds static runs, uploads the
// surviving frames plus manifest to upseek-tmp and reports the duration.
func (d *Dispatcher) runFrames(ctx context.Context, row *tasks.Row) (orchestrator.Result, error) {
	var (
		mediaVer *uint64
		coverKey string
	)
	if err := d.db.QueryRowContext(ctx,
		"SELECT media_ver, cover_key FROM video_item WHERE id = ?", row.VideoItemID).Scan(&mediaVer, &coverKey); err != nil {
		return orchestrator.Result{}, err
	}
	if mediaVer == nil || *mediaVer == 0 {
		return orchestrator.Result{}, fmt.Errorf("media not ready")
	}
	d.report(ctx, row, 5, "媒体已就绪，准备抽帧")
	d.log(ctx, row, "info", "媒体版本已就绪")

	dir, err := os.MkdirTemp("", "upseek-frames-")
	if err != nil {
		return orchestrator.Result{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	local := filepath.Join(dir, "video.m4s")
	if err := d.blob.DownloadTo(ctx, d.blob.Perm, fmt.Sprintf("media/%d/video.m4s", row.VideoItemID), local); err != nil {
		return orchestrator.Result{}, fmt.Errorf("download media: %w", err)
	}
	d.report(ctx, row, 25, "已下载媒体文件")
	d.log(ctx, row, "info", "已下载媒体文件")
	d.report(ctx, row, 40, "开始抽帧")
	d.log(ctx, row, "info", "开始抽帧与静态段折叠")

	out, err := d.extractFramesToTmp(ctx, row, local, coverKey == "")
	if err != nil {
		return orchestrator.Result{}, err
	}
	d.report(ctx, row, 80, fmt.Sprintf("抽帧完成：%d 个锚点", out.count))
	d.log(ctx, row, "info", fmt.Sprintf("抽帧完成：%d 个锚点", out.count))

	// expire_at is a fast estimate anchored to the earliest temporary artifact,
	// not to each retry; missing artifacts are regenerated from permanent media
	// regardless (§6.1).
	frameSnap, _ := json.Marshal(map[string]any{
		"manifest_key": out.manifestKey,
		"expire_at":    out.firstArtifact.Add(72 * time.Hour).Unix(),
	})
	if err := d.updateRunningPayload(ctx, row.ID, frameSnap); err != nil {
		return orchestrator.Result{}, err
	}
	d.report(ctx, row, 90, "抽帧清单已写入")
	d.log(ctx, row, "info", "抽帧清单已写入临时存储")

	dur := out.info.DurationSec
	res := orchestrator.Result{DurationSec: &dur}
	if out.coverWebP != nil {
		key := fmt.Sprintf("covers/%d.webp", row.VideoItemID)
		if err := d.blob.PutBytes(ctx, d.blob.Perm, key, out.coverWebP, "image/webp"); err != nil {
			return orchestrator.Result{}, err
		}
		d.log(ctx, row, "info", "封面已生成")
	}
	d.report(ctx, row, 95, "抽帧结果已提交")
	return res, nil
}

type extractedFrames struct {
	raw           []byte
	manifestKey   string
	info          media.Info
	count         int
	firstArtifact time.Time
	coverWebP     []byte
}

// extractFramesToTmp folds static runs from local video, writes 640p WebP
// anchors plus manifest.json under items/{video}/frames/t{task}/, and optionally
// captures the first non-black frame as a fallback cover (§3.3, §4.1).
func (d *Dispatcher) extractFramesToTmp(ctx context.Context, row *tasks.Row, localPath string, captureCover bool) (extractedFrames, error) {
	prefix := fmt.Sprintf("items/%d/frames/t%d", row.VideoItemID, row.ID)
	needCover := captureCover
	var (
		firstArtifact time.Time
		coverWebP     []byte
	)
	keys := make(map[int]string)
	frames, info, err := media.Fold(localPath, media.DefaultFold, func(seq int, info media.Info, render func(w, h int) ([]byte, error)) error {
		if seq%64 == 0 && d.cancelled(ctx, row.ID) {
			return errTaskCancelled
		}
		w, h := fitLongSide(info.Width, info.Height, 640)
		rgb, err := render(w, h)
		if err != nil {
			return err
		}
		buf, err := imageio.EncodeWebPRGB(rgb, w, h, w*3, 80)
		if err != nil {
			return err
		}
		key := fmt.Sprintf("%s/%d.webp", prefix, seq)
		if err := d.blob.PutBytes(ctx, d.blob.Tmp, key, buf, "image/webp"); err != nil {
			return err
		}
		keys[seq] = key
		if firstArtifact.IsZero() {
			firstArtifact = time.Now()
		}
		if needCover && !isBlackRGB(rgb) {
			needCover = false
			coverWebP = buf
		}
		return nil
	})
	if err != nil {
		return extractedFrames{}, err
	}
	m := manifest{VideoItemID: row.VideoItemID, TaskID: row.ID, Frames: make([]manifestFrame, 0, len(frames))}
	for _, f := range frames {
		key, ok := keys[f.Seq]
		if !ok {
			return extractedFrames{}, fmt.Errorf("frame %d has no rendered image", f.Seq)
		}
		m.Frames = append(m.Frames, manifestFrame{Seq: f.Seq, StartSec: f.StartSec, EndSec: f.EndSec, Key: key})
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return extractedFrames{}, err
	}
	manifestKey := prefix + "/manifest.json"
	if err := d.blob.PutBytes(ctx, d.blob.Tmp, manifestKey, raw, "application/json"); err != nil {
		return extractedFrames{}, err
	}
	if firstArtifact.IsZero() {
		firstArtifact = time.Now()
	}
	return extractedFrames{
		raw:           raw,
		manifestKey:   manifestKey,
		info:          info,
		count:         len(frames),
		firstArtifact: firstArtifact,
		coverWebP:     coverWebP,
	}, nil
}

func fitLongSide(w, h, max int) (int, int) {
	long := w
	if h > long {
		long = h
	}
	if long <= max || long == 0 {
		return evenAtLeast2(w), evenAtLeast2(h)
	}
	scale := float64(max) / float64(long)
	return evenAtLeast2(int(math.Round(float64(w) * scale))), evenAtLeast2(int(math.Round(float64(h) * scale)))
}

func evenAtLeast2(v int) int {
	if v < 2 {
		return 2
	}
	if v%2 != 0 {
		return v - 1
	}
	return v
}

// isBlackRGB rejects all-dark frames as cover candidates (BT.601 luma < 16).
func isBlackRGB(rgb []byte) bool {
	if len(rgb) < 3 {
		return true
	}
	var sum, n int
	for i := 0; i+2 < len(rgb); i += 3 {
		sum += 299*int(rgb[i]) + 587*int(rgb[i+1]) + 114*int(rgb[i+2])
		n++
	}
	return n == 0 || sum/(1000*n) < 16
}
