package worker

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/google/uuid"

	"upseek/internal/blob"
	"upseek/internal/cluster"
	"upseek/internal/imageio"
	"upseek/internal/infer"
	"upseek/internal/media"
	"upseek/internal/queue"
)

type foldedFrame struct {
	seq     int
	dataURI string
}

type foldResult struct {
	frames []media.Frame
	info   media.Info
	err    error
}

// runVisual merges frame folding + visual embedding + Medoid-Ball clustering
// into a single streaming pipeline backed by a bounded Go channel so FFmpeg
// decode backpressures naturally on GPU embedding without writing intermediate
// frames to S3 or unbounded RAM (DESIGN_v2 §3.3, §4.1).
func (r *Runner) runVisual(ctx context.Context, wm queue.WorkMessage) (queue.DoneResult, error) {
	if wm.VideoHash == "" {
		return queue.DoneResult{}, errors.New("VISUAL missing video_hash")
	}
	if wm.ModelSpec == nil {
		return queue.DoneResult{}, errors.New("VISUAL missing model_spec")
	}
	spec := wm.ModelSpec

	emb, err := infer.BuildEmbedder(spec.Space, spec.Driver, spec.Endpoint, spec.Credential, spec.Model, spec.Dim)
	if err != nil {
		return queue.DoneResult{}, err
	}
	batchSize := infer.EffectiveBatchSize(spec.Driver, spec.BatchSize)
	dim := emb.Dimension()

	r.emitProgress(ctx, wm, 5, "下载视频对象准备抽帧与编码")
	r.emitLog(ctx, wm, "info", fmt.Sprintf("视觉模型 %s 就绪（%d 维，批大小 %d）", spec.Space, dim, batchSize))

	dir, err := os.MkdirTemp("", "upseek-visual-")
	if err != nil {
		return queue.DoneResult{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	localVideo := filepath.Join(dir, "video.m4s")
	if err := r.blob.DownloadTo(ctx, blob.CASKey(wm.VideoHash), localVideo); err != nil {
		return queue.DoneResult{}, fmt.Errorf("download video blob: %w", err)
	}
	if r.isCancelled(ctx, wm.TaskID) {
		return queue.DoneResult{}, errTaskCancelled
	}

	r.emitProgress(ctx, wm, 20, "流式抽帧与视觉向量化")
	foldOpts := media.DefaultFold
	clusterTau := cluster.DefaultClusterTau
	if wm.VisualFrames != nil {
		if wm.VisualFrames.MADThreshold > 0 {
			foldOpts.MADThreshold = wm.VisualFrames.MADThreshold
		}
		if wm.VisualFrames.MaxGapSec > 0 {
			foldOpts.MaxGapSec = float64(wm.VisualFrames.MaxGapSec)
		}
		if wm.VisualFrames.ClusterTau > 0 && wm.VisualFrames.ClusterTau <= 1 {
			clusterTau = wm.VisualFrames.ClusterTau
		}
	}
	r.emitLog(ctx, wm, "info", fmt.Sprintf("开始流式静态段折叠与批量向量化（MAD<=%.1f, MaxGap=%ds, τ=%.3f）",
		foldOpts.MADThreshold, int(foldOpts.MaxGapSec), clusterTau))

	foldCtx, cancelFold := context.WithCancel(ctx)
	defer cancelFold()

	frameCh := make(chan foldedFrame, batchSize*2)
	doneCh := make(chan foldResult, 1)

	go func() {
		defer close(frameCh)
		frames, info, ferr := media.Fold(localVideo, foldOpts, func(seq int, info media.Info, render func(w, h int) ([]byte, error)) error {
			select {
			case <-foldCtx.Done():
				return foldCtx.Err()
			default:
			}
			if seq > 0 && seq%64 == 0 && r.isCancelled(foldCtx, wm.TaskID) {
				return errTaskCancelled
			}
			w, h := fitLongSide(info.Width, info.Height, 640)
			rgb, rerr := render(w, h)
			if rerr != nil {
				return rerr
			}
			webp, werr := imageio.EncodeWebPRGB(rgb, w, h, w*3, 80)
			if werr != nil {
				return werr
			}
			uri := "data:image/webp;base64," + base64.StdEncoding.EncodeToString(webp)
			select {
			case frameCh <- foldedFrame{seq: seq, dataURI: uri}:
				return nil
			case <-foldCtx.Done():
				return foldCtx.Err()
			}
		})
		doneCh <- foldResult{frames: frames, info: info, err: ferr}
	}()

	var (
		vecs      [][]float32
		batchURIs = make([]string, 0, batchSize)
		batches   int
	)

	flushBatch := func() error {
		if len(batchURIs) == 0 {
			return nil
		}
		if r.isCancelled(foldCtx, wm.TaskID) {
			return errTaskCancelled
		}
		out, berr := emb.EmbedImages(foldCtx, batchURIs)
		if berr != nil {
			return berr
		}
		if len(out) != len(batchURIs) {
			return fmt.Errorf("visual batch %d: got %d vectors, want %d", batches, len(out), len(batchURIs))
		}
		vecs = append(vecs, out...)
		batchURIs = batchURIs[:0]
		batches++
		pct := 25 + min(55, batches*3)
		r.emitProgress(foldCtx, wm, pct, fmt.Sprintf("已编码 %d 批（%d 帧）", batches, len(vecs)))
		if batches == 1 || batches%10 == 0 {
			r.emitLog(foldCtx, wm, "info", fmt.Sprintf("已编码 %d 批（累计 %d 锚点帧）", batches, len(vecs)))
		}
		return nil
	}

	var embedErr error
	for ff := range frameCh {
		batchURIs = append(batchURIs, ff.dataURI)
		if len(batchURIs) >= batchSize {
			if err := flushBatch(); err != nil {
				embedErr = err
				cancelFold()
				break
			}
		}
	}
	// Drain channel if we exited early so producer goroutine finishes promptly.
	for range frameCh {
	}
	fRes := <-doneCh

	if embedErr != nil {
		return queue.DoneResult{}, embedErr
	}
	if fRes.err != nil {
		return queue.DoneResult{}, fRes.err
	}
	if err := flushBatch(); err != nil {
		return queue.DoneResult{}, err
	}

	frames := fRes.frames
	r.emitLog(ctx, wm, "info", formatStage1FoldLog(fRes.info.DecodedFrames, len(frames)))
	if len(frames) == 0 {
		r.emitProgress(ctx, wm, 95, "没有可索引的画面")
		r.emitLog(ctx, wm, "warn", "有效画面帧为空，按空视觉轨收尾")
		return queue.DoneResult{
			VisualSpace: spec.Space,
			VisualDim:   dim,
			VisualCount: 0,
		}, nil
	}
	if len(vecs) != len(frames) {
		return queue.DoneResult{}, fmt.Errorf("visual count mismatch: %d vectors != %d frames", len(vecs), len(frames))
	}

	r.emitProgress(ctx, wm, 85, "Medoid-Ball 聚簇代表帧")
	r.emitLog(ctx, wm, "info", fmt.Sprintf("开始单线程 Medoid-Ball 聚簇（%d 锚点帧，τ=%.3f）", len(vecs), clusterTau))
	clusterStart := time.Now()
	clusters := cluster.ClusterVectors(vecs, clusterTau)
	r.emitProgress(ctx, wm, 90, fmt.Sprintf("聚簇完成：%d 个代表帧", len(clusters)))
	r.emitLog(ctx, wm, "info", formatStage2ClusterLog(fRes.info.DecodedFrames, len(vecs), len(clusters), time.Since(clusterStart)))

	points := make([]queue.VisualClusterPoint, 0, len(clusters))
	for _, c := range clusters {
		points = append(points, queue.VisualClusterPoint{
			ID:         uuid.NewString(),
			Vector:     vecs[c.Medoid],
			FrameCount: len(c.Members),
			RepSec:     frames[c.Medoid].StartSec,
			Intervals:  mergeVisualIntervals(c.Members, frames),
		})
	}

	localVisual := filepath.Join(dir, "visual.json")
	if err := writeVisualPointsJSON(localVisual, points); err != nil {
		return queue.DoneResult{}, fmt.Errorf("write visual points: %w", err)
	}
	tmpKey := blob.TmpAttemptPrefix(wm.TaskID, wm.Attempt) + "visual.json"
	if _, _, err := r.blob.UploadFileMultipart(ctx, tmpKey, localVisual, 8<<20); err != nil {
		return queue.DoneResult{}, fmt.Errorf("stage visual points: %w", err)
	}

	return queue.DoneResult{
		VisualSpace:  spec.Space,
		VisualDim:    dim,
		VisualTmpKey: tmpKey,
		VisualCount:  len(points),
	}, nil
}

// mergeVisualIntervals merges member frame spans whose gap is <= 1.0 second.
func mergeVisualIntervals(members []int, frames []media.Frame) []queue.VisualInterval {
	spans := make([]queue.VisualInterval, 0, len(members))
	for _, m := range members {
		spans = append(spans, queue.VisualInterval{
			StartSec: frames[m].StartSec,
			EndSec:   frames[m].EndSec,
		})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].StartSec < spans[j].StartSec })

	out := make([]queue.VisualInterval, 0, len(spans))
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

func writeVisualPointsJSON(path string, points []queue.VisualClusterPoint) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 256<<10)
	if err := bw.WriteByte('['); err != nil {
		_ = f.Close()
		return err
	}
	for i := range points {
		if i > 0 {
			if err := bw.WriteByte(','); err != nil {
				_ = f.Close()
				return err
			}
		}
		item, err := json.Marshal(&points[i])
		if err != nil {
			_ = f.Close()
			return err
		}
		if _, err := bw.Write(item); err != nil {
			_ = f.Close()
			return err
		}
	}
	if err := bw.WriteByte(']'); err != nil {
		_ = f.Close()
		return err
	}
	if err := bw.Flush(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func formatStage1FoldLog(decoded, anchors int) string {
	decoded = max(decoded, anchors)
	folded := decoded - anchors
	var pct float64
	if decoded > 0 {
		pct = float64(folded) * 100 / float64(decoded)
	}
	return fmt.Sprintf("静帧折叠完成：解码 %d 帧，折叠 %d 静帧（%.1f%%），保留 %d 锚点帧", decoded, folded, pct, anchors)
}

func formatStage2ClusterLog(decoded, anchors, clusters int, elapsed time.Duration) string {
	decoded = max(decoded, anchors)
	denom := max(1, clusters)
	stage2Ratio := float64(anchors) / float64(denom)
	totalRatio := float64(decoded) / float64(denom)
	return fmt.Sprintf("聚簇完成：%d 锚点帧合并为 %d 个代表帧（Stage-2 压缩 %.1f×，总压缩 %.1f×，耗时 %.2fs）",
		anchors, clusters, stage2Ratio, totalRatio, elapsed.Seconds())
}
