package pipeline

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"upseek/internal/blob"
	"upseek/internal/imageio"
	"upseek/internal/media"
	"upseek/internal/orchestrator"
	"upseek/internal/search"
	"upseek/internal/tasks"
	"upseek/internal/vector"
)

// runVisual encodes the surviving frames, folds them into representative
// clusters and writes a new Qdrant generation.
func (d *Dispatcher) runVisual(ctx context.Context, row *tasks.Row) (orchestrator.Result, error) {
	d.report(ctx, row, 5, "加载视觉模型")
	visual, err := d.visualFor(ctx, row)
	if err != nil {
		return orchestrator.Result{}, err
	}
	d.log(ctx, row, "info", fmt.Sprintf("视觉模型 %s 就绪（%d 维）", visual.Space, visual.Embedder.Dimension()))
	d.report(ctx, row, 10, "准备帧清单")

	var (
		creatorID uint64
		pubTime   sql.NullTime
	)
	if err := d.db.QueryRowContext(ctx,
		"SELECT creator_id, pub_time FROM video_item WHERE id = ?", row.VideoItemID).
		Scan(&creatorID, &pubTime); err != nil {
		return orchestrator.Result{}, err
	}
	var platform string
	_ = d.db.QueryRowContext(ctx, "SELECT platform FROM creator WHERE id = ?", creatorID).Scan(&platform)

	var framesTask uint64
	if err := d.db.QueryRowContext(ctx,
		"SELECT id FROM video_task WHERE group_id = ? AND task_type = ? AND status = ? ORDER BY id DESC LIMIT 1",
		row.GroupID, tasks.TypeFrames, tasks.StatusDone).Scan(&framesTask); err != nil {
		return orchestrator.Result{}, fmt.Errorf("no completed FRAMES in group: %w", err)
	}

	key := fmt.Sprintf("items/%d/frames/t%d/manifest.json", row.VideoItemID, framesTask)
	raw, err := d.blob.GetBytes(ctx, d.blob.Tmp, key)
	if err != nil {
		if !blob.IsNotFound(err) {
			return orchestrator.Result{}, fmt.Errorf("manifest: %w", err)
		}
		// tmp expired: rebuild the anchor frames from the permanent media (§3.3).
		slog.Info("frame manifest expired, regenerating from media", "task_id", row.ID)
		raw, err = d.regenerateFrames(ctx, row)
		if err != nil {
			return orchestrator.Result{}, fmt.Errorf("regenerate frames: %w", err)
		}
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return orchestrator.Result{}, err
	}
	if len(m.Frames) == 0 {
		if err := d.mergePayload(ctx, row.ID, map[string]any{"points": 0}); err != nil {
			return orchestrator.Result{}, err
		}
		d.report(ctx, row, 95, "没有可索引的画面")
		d.log(ctx, row, "warn", "帧清单为空，本次不写入向量")
		return orchestrator.Result{}, nil
	}
	d.log(ctx, row, "info", fmt.Sprintf("帧清单 %d 帧，准备向量化", len(m.Frames)))

	urls := make([]string, len(m.Frames))
	for i, f := range m.Frames {
		u, err := d.blob.PresignGet(ctx, d.blob.Tmp, f.Key, time.Hour)
		if err != nil {
			return orchestrator.Result{}, err
		}
		urls[i] = u
	}

	batchSize := visual.BatchSize()
	dim := visual.Embedder.Dimension()
	vecPrefix := fmt.Sprintf("items/%d/vec/t%d/", row.VideoItemID, row.ID)
	cached, err := d.loadVecBatches(ctx, vecPrefix, dim)
	if err != nil {
		return orchestrator.Result{}, err
	}

	batchCount := (len(urls) + batchSize - 1) / batchSize
	// Keep the expiry anchored to the first temporary artifact across retries;
	// a retry must not extend the tmp lifetime (§6.1).
	var priorExpire int64
	if len(row.Payload) > 0 {
		var prior map[string]any
		if json.Unmarshal(row.Payload, &prior) == nil {
			if v, ok := prior["expire_at"].(float64); ok {
				priorExpire = int64(v)
			}
		}
	}
	snap := map[string]any{
		"space":         visual.Space,
		"driver":        visual.Model.Driver,
		"endpoint":      visual.Model.Endpoint,
		"credential":    visual.Model.Credential,
		"model":         visual.Model.Model,
		"dim":           dim,
		"batch_size":    batchSize,
		"total_batches": batchCount,
	}
	if priorExpire > 0 {
		snap["expire_at"] = priorExpire
	}
	if err := d.mergePayload(ctx, row.ID, snap); err != nil {
		return orchestrator.Result{}, err
	}
	if len(cached) > 0 {
		slog.Info("resuming cached embedding batches", "task_id", row.ID, "cached", len(cached), "batches", batchCount)
	}
	d.report(ctx, row, 30, fmt.Sprintf("开始向量化（%d 批）", batchCount))
	vecs := make([][]float32, 0, len(urls))
	var firstBatch time.Time
	for b := 0; b < batchCount; b++ {
		if d.cancelled(ctx, row.ID) {
			return orchestrator.Result{}, errTaskCancelled
		}
		if done, ok := cached[b]; ok {
			vecs = append(vecs, done...)
			pct := 30 + int(float64(b+1)/float64(batchCount)*45)
			d.report(ctx, row, pct, fmt.Sprintf("向量化 %d/%d 批（复用缓存）", b+1, batchCount))
			continue
		}
		start := b * batchSize
		end := start + batchSize
		if end > len(urls) {
			end = len(urls)
		}
		batch, err := visual.Embedder.EmbedImages(ctx, urls[start:end])
		if err != nil {
			return orchestrator.Result{}, err
		}
		if len(batch) != end-start {
			return orchestrator.Result{}, fmt.Errorf("batch %d: %d vectors for %d frames", b, len(batch), end-start)
		}
		raw, err := encodeVecs(batch, dim)
		if err != nil {
			return orchestrator.Result{}, err
		}
		// Per-batch files make a retry resume instead of re-encoding everything.
		if err := d.blob.PutBytes(ctx, d.blob.Tmp, fmt.Sprintf("%s%d.bin", vecPrefix, b), raw, "application/octet-stream"); err != nil {
			return orchestrator.Result{}, err
		}
		if firstBatch.IsZero() {
			firstBatch = time.Now()
		}
		vecs = append(vecs, batch...)
		pct := 30 + int(float64(b+1)/float64(batchCount)*45)
		d.report(ctx, row, pct, fmt.Sprintf("向量化 %d/%d 批", b+1, batchCount))
		if b == 0 || b == batchCount-1 || (b+1)%10 == 0 {
			d.log(ctx, row, "info", fmt.Sprintf("已编码 %d/%d 批", b+1, batchCount))
		}
	}
	d.report(ctx, row, 80, "向量化完成")
	if len(vecs) != len(m.Frames) {
		return orchestrator.Result{}, fmt.Errorf("embedding count %d != frames %d", len(vecs), len(m.Frames))
	}
	// expire_at must follow the earliest temporary artifact. A retry that
	// reuses cached batches and also writes new ones would otherwise push the
	// deadline past the older cached batch (§6.1).
	expire := int64(0)
	if !firstBatch.IsZero() {
		expire = firstBatch.Add(72 * time.Hour).Unix()
	}
	if priorExpire > 0 && (expire == 0 || priorExpire < expire) {
		expire = priorExpire
	}
	if expire == 0 {
		expire = time.Now().Add(72 * time.Hour).Unix()
	}
	if err := d.mergePayload(ctx, row.ID, map[string]any{"expire_at": expire}); err != nil {
		return orchestrator.Result{}, err
	}

	d.report(ctx, row, 85, "按相似度聚簇代表帧")
	clusters := vector.ClusterVectors(vecs, 0.96)
	d.report(ctx, row, 90, fmt.Sprintf("聚簇完成：%d 个代表帧", len(clusters)))
	d.log(ctx, row, "info", fmt.Sprintf("聚簇完成：%d 帧合并为 %d 个代表帧", len(vecs), len(clusters)))
	points := make([]vector.Point, 0, len(clusters))
	var pubTS int64
	if pubTime.Valid {
		pubTS = pubTime.Time.Unix()
	}
	for _, c := range clusters {
		points = append(points, vector.Point{
			ID:     uuidV4(),
			Vector: vecs[c.Medoid],
			// The searcher decodes exactly this type; keeping the literal and the
			// reader on one struct is what makes a field rename fail to compile.
			Payload: search.VisualFramePayload{
				VideoItemID: row.VideoItemID,
				VisualVer:   row.ID,
				CreatorID:   creatorID,
				Platform:    platform,
				PubTS:       pubTS,
				FrameCount:  len(c.Members),
				RepSec:      m.Frames[c.Medoid].StartSec,
				Intervals:   intervalsOf(c.Members, m.Frames),
			},
		})
	}

	collection := "visual_frames_" + visual.Space
	if err := d.vectors.EnsureCollection(ctx, collection, visual.Embedder.Dimension()); err != nil {
		return orchestrator.Result{}, err
	}
	// Step 1 of the four-step generation: drop leftovers from a previous attempt
	// of this very task before appending.
	if err := d.vectors.DeleteByFilter(ctx, collection, vector.Filter{Must: []vector.Condition{
		vector.Eq("video_item_id", row.VideoItemID),
		vector.Eq("visual_ver", row.ID),
	}}); err != nil {
		return orchestrator.Result{}, err
	}
	d.report(ctx, row, 95, fmt.Sprintf("写入 %d 个向量点", len(points)))
	if err := d.vectors.Upsert(ctx, collection, points); err != nil {
		return orchestrator.Result{}, err
	}
	d.log(ctx, row, "info", fmt.Sprintf("向量点已写入 %s：%d 个", collection, len(points)))
	if err := d.mergePayload(ctx, row.ID, map[string]any{"points": len(points)}); err != nil {
		return orchestrator.Result{}, err
	}
	return orchestrator.Result{}, nil
}

// encodeVecs packs one batch of float32 vectors little-endian for S3.
func encodeVecs(batch [][]float32, dim int) ([]byte, error) {
	out := make([]byte, 0, len(batch)*dim*4)
	var buf [4]byte
	for _, v := range batch {
		if len(v) != dim {
			return nil, fmt.Errorf("vector dim %d != %d", len(v), dim)
		}
		for _, x := range v {
			binary.LittleEndian.PutUint32(buf[:], math.Float32bits(x))
			out = append(out, buf[:]...)
		}
	}
	return out, nil
}

// loadVecBatches restores the batches a previous attempt already encoded.
func (d *Dispatcher) loadVecBatches(ctx context.Context, prefix string, dim int) (map[int][][]float32, error) {
	keys, err := d.blob.ListKeys(ctx, d.blob.Tmp, prefix)
	if err != nil {
		return nil, err
	}
	out := make(map[int][][]float32, len(keys))
	for _, key := range keys {
		base := strings.TrimSuffix(strings.TrimPrefix(key, prefix), ".bin")
		idx, err := strconv.Atoi(base)
		if err != nil {
			continue
		}
		raw, err := d.blob.GetBytes(ctx, d.blob.Tmp, key)
		if err != nil {
			return nil, err
		}
		if dim <= 0 || len(raw)%(4*dim) != 0 {
			return nil, fmt.Errorf("vector batch %s has %d bytes for dim %d", key, len(raw), dim)
		}
		n := len(raw) / (4 * dim)
		flat := make([]float32, n*dim)
		for i := range flat {
			flat[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
		}
		batch := make([][]float32, n)
		for i := range batch {
			batch[i] = flat[i*dim : (i+1)*dim]
		}
		out[idx] = batch
	}
	return out, nil
}

// intervalsOf merges member frame spans that are adjacent within one second.
func intervalsOf(members []int, frames []manifestFrame) []search.Interval {
	spans := make([]search.Interval, 0, len(members))
	for _, m := range members {
		spans = append(spans, search.Interval{StartSec: frames[m].StartSec, EndSec: frames[m].EndSec})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].StartSec < spans[j].StartSec })

	out := make([]search.Interval, 0, len(spans))
	for _, s := range spans {
		if n := len(out); n > 0 && s.StartSec-out[n-1].EndSec <= 1.0 {
			if s.EndSec > out[n-1].EndSec {
				out[n-1].EndSec = s.EndSec
			}
			continue
		}
		out = append(out, s)
	}
	return out
}

func uuidV4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// regenerateFrames rebuilds the FRAMES artefacts under the VISUAL task id when
// the original tmp manifest has expired (§3.3). It uses the same fold and WebP
// encoding as FRAMES and never touches the permanent media.
func (d *Dispatcher) regenerateFrames(ctx context.Context, row *tasks.Row) ([]byte, error) {
	dir, err := os.MkdirTemp("", "upseek-reframes-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	src := filepath.Join(dir, "video.m4s")
	if err := d.blob.DownloadTo(ctx, d.blob.Perm, fmt.Sprintf("media/%d/video.m4s", row.VideoItemID), src); err != nil {
		return nil, err
	}
	info, err := media.Probe(src)
	if err != nil {
		return nil, err
	}
	prefix := fmt.Sprintf("items/%d/frames/t%d", row.VideoItemID, row.ID)
	keys := make(map[int]string)
	frames, _, err := media.Fold(src, media.DefaultFold, func(seq int, render func(w, h int) ([]byte, error)) error {
		if seq%64 == 0 && d.cancelled(ctx, row.ID) {
			return errTaskCancelled
		}
		w, h := fitLongSide(info.Width, info.Height, 640)
		rgb, err := render(w, h)
		if err != nil {
			return fmt.Errorf("regenerateFrames: %w", err)
		}
		buf, err := imageio.EncodeWebP(rgbaFromRGB(rgb), w, h, w*4, 80)
		if err != nil {
			return fmt.Errorf("regenerateFrames: %w", err)
		}
		key := fmt.Sprintf("%s/%d.webp", prefix, seq)
		if err := d.blob.PutBytes(ctx, d.blob.Tmp, key, buf, "image/webp"); err != nil {
			return fmt.Errorf("regenerateFrames: %w", err)
		}
		keys[seq] = key
		return nil
	})
	if err != nil {
		return nil, err
	}
	m := manifest{VideoItemID: row.VideoItemID, TaskID: row.ID}
	for _, f := range frames {
		key, ok := keys[f.Seq]
		if !ok {
			return nil, fmt.Errorf("frame %d has no rendered image", f.Seq)
		}
		m.Frames = append(m.Frames, manifestFrame{Seq: f.Seq, StartSec: f.StartSec, EndSec: f.EndSec, Key: key})
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if err := d.blob.PutBytes(ctx, d.blob.Tmp, prefix+"/manifest.json", raw, "application/json"); err != nil {
		return nil, err
	}
	return raw, nil
}
