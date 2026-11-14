package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"upseek/internal/blob"
	"upseek/internal/infer"
	"upseek/internal/media"
	"upseek/internal/queue"
	"upseek/internal/subtitle"
)

const (
	segmentMs      int64 = 540_000
	overlapMs      int64 = 10_000
	serviceLimitMs int64 = 600_000
)

func (r *Runner) runASR(ctx context.Context, wm queue.WorkMessage) (queue.DoneResult, error) {
	if wm.AudioHash == "" {
		r.emitProgress(ctx, wm, 95, "无音轨，按空字幕轨收尾")
		r.emitLog(ctx, wm, "info", "视频无独立音轨，ASR 按空轨收尾")
		return queue.DoneResult{}, nil
	}
	if wm.ModelSpec == nil {
		return queue.DoneResult{}, errors.New("ASR missing model_spec")
	}

	client, err := infer.BuildASR(wm.ModelSpec.Driver, wm.ModelSpec.Endpoint)
	if err != nil {
		return queue.DoneResult{}, err
	}

	dir, err := os.MkdirTemp("", "upseek-asr-")
	if err != nil {
		return queue.DoneResult{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	r.emitProgress(ctx, wm, 10, "下载音频流")
	src := filepath.Join(dir, "audio.m4s")
	if err := r.blob.DownloadTo(ctx, blob.CASKey(wm.AudioHash), src); err != nil {
		return queue.DoneResult{}, fmt.Errorf("download audio blob: %w", err)
	}
	if r.isCancelled(ctx, wm.TaskID) {
		return queue.DoneResult{}, errTaskCancelled
	}

	info, err := media.Probe(src)
	if err != nil {
		return queue.DoneResult{}, fmt.Errorf("probe audio: %w", err)
	}
	durationMs := int64(info.DurationSec * 1000)
	if durationMs <= 0 && wm.DurationSec > 0 {
		durationMs = int64(wm.DurationSec) * 1000
	}

	r.emitProgress(ctx, wm, 20, "开始流式推送语音识别")
	r.emitLog(ctx, wm, "info", fmt.Sprintf("开始语音识别，音频时长 %.1fs", float64(durationMs)/1000))

	segments, err := r.transcribeAudio(ctx, client, src, dir, durationMs, wm)
	if err != nil {
		return queue.DoneResult{}, err
	}
	if len(segments) == 0 {
		r.emitProgress(ctx, wm, 95, "未检测到有效人声，按空字幕轨收尾")
		r.emitLog(ctx, wm, "info", "未检测到有效语音，按空字幕轨收尾")
		return queue.DoneResult{}, nil
	}

	r.emitProgress(ctx, wm, 90, fmt.Sprintf("转写完成：%d 条字幕", len(segments)))
	r.emitLog(ctx, wm, "info", fmt.Sprintf("语音识别完成：%d 条字幕", len(segments)))

	raw, err := json.Marshal(segments)
	if err != nil {
		return queue.DoneResult{}, err
	}
	tmpKey := blob.TmpAttemptPrefix(wm.TaskID, wm.Attempt) + "asr.json"
	hashHex, size, err := r.blob.PutBytesHashed(ctx, tmpKey, raw, "application/json")
	if err != nil {
		return queue.DoneResult{}, fmt.Errorf("stage asr: %w", err)
	}
	return queue.DoneResult{
		ASR: &queue.StagedBlob{TmpKey: tmpKey, SHA256: hashHex, Size: size},
	}, nil
}

func (r *Runner) transcribeAudio(ctx context.Context, client *infer.ASRClient, src, dir string, durationMs int64, wm queue.WorkMessage) ([]subtitle.Segment, error) {
	if durationMs <= serviceLimitMs {
		segs, err := client.TranscribeFile(ctx, src, wm.Hotwords)
		if err != nil {
			return nil, err
		}
		r.emitProgress(ctx, wm, 85, "单段音频转写完成")
		return segs, nil
	}

	stride := segmentMs - overlapMs
	total := int((durationMs + stride - 1) / stride)
	r.emitLog(ctx, wm, "info", fmt.Sprintf("音频超过 10 分钟，本地切片为 %d 段流式识别", total))

	var merged []subtitle.Segment
	for k, start := int64(0), int64(0); start < durationMs; k, start = k+1, start+stride {
		if r.isCancelled(ctx, wm.TaskID) {
			return nil, errTaskCancelled
		}
		end := start + segmentMs
		if end > durationMs {
			end = durationMs
		}
		segPath := filepath.Join(dir, fmt.Sprintf("seg_%d.mka", k))
		if err := media.RemuxSegment(src, segPath, start, end); err != nil {
			if errors.Is(err, media.ErrNoAudio) {
				continue
			}
			return nil, err
		}
		part, err := client.TranscribeFile(ctx, segPath, wm.Hotwords)
		_ = os.Remove(segPath)
		if err != nil {
			return nil, err
		}
		tagSpeakers(part, int(k))
		for i := range part {
			part[i].StartMs += start
			part[i].EndMs += start
		}
		if len(merged) == 0 {
			merged = part
		} else if len(part) > 0 {
			merged = mergeSeam(merged, part, start, start+overlapMs)
		}
		pct := 20 + int(float64(k+1)/float64(total)*65)
		r.emitProgress(ctx, wm, pct, fmt.Sprintf("转写第 %d/%d 段", k+1, total))
		r.emitLog(ctx, wm, "info", fmt.Sprintf("第 %d/%d 段转写完成", k+1, total))
		if end >= durationMs {
			break
		}
	}
	return merged, nil
}

// tagSpeakers marks the local part number for segmented audio (§6.3 S01@k).
func tagSpeakers(segs []subtitle.Segment, part int) {
	for i := range segs {
		if segs[i].Spk != "" {
			segs[i].Spk = fmt.Sprintf("%s@%d", segs[i].Spk, part)
		}
	}
}

// mergeSeam keeps the left side before the overlap window and the right side
// after it, handing over at the sentence boundary closest to the midpoint.
func mergeSeam(left, right []subtitle.Segment, s, e int64) []subtitle.Segment {
	mid := (s + e) / 2

	bestLeft := int64(1 << 62)
	bestRight := int64(1 << 62)
	iCut, jCut := -1, -1
	for i, seg := range left {
		if d := abs64(seg.EndMs - mid); d < bestLeft {
			bestLeft, iCut = d, i
		}
	}
	for j, seg := range right {
		if d := abs64(seg.StartMs - mid); d < bestRight {
			bestRight, jCut = d, j
		}
	}
	if iCut < 0 {
		iCut = len(left) - 1
	}
	if jCut < 0 {
		return left
	}

	out := append([]subtitle.Segment{}, left[:iCut+1]...)
	tail := right[jCut:]
	if len(out) > 0 && len(tail) > 0 {
		tail[0].Text = dedupeText(out[len(out)-1].Text, tail[0].Text)
	}
	return append(out, tail...)
}

// dedupeText aligns the two seam sentences by their longest common substring
// (LCS) and removes the duplicated span from next (§4.2).
func dedupeText(prev, next string) string {
	pr := []rune(prev)
	nr := []rune(next)
	if len(pr) == 0 || len(nr) == 0 {
		return next
	}
	dp := make([][]int, len(pr)+1)
	for i := range dp {
		dp[i] = make([]int, len(nr)+1)
	}
	bestLen, bestN := 0, 0
	for i := 1; i <= len(pr); i++ {
		for j := 1; j <= len(nr); j++ {
			if pr[i-1] != nr[j-1] {
				continue
			}
			l := dp[i-1][j-1] + 1
			dp[i][j] = l
			p, n := i-l, j-l
			if p+l != len(pr) && n != 0 {
				continue
			}
			if l > bestLen {
				bestLen, bestN = l, n
			}
		}
	}
	if bestLen == 0 {
		return next
	}
	return string(nr[:bestN]) + string(nr[bestN+bestLen:])
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
