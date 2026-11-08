package pipeline

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"upseek/internal/infer"
	"upseek/internal/media"
	"upseek/internal/orchestrator"
	"upseek/internal/providers"
	"upseek/internal/tasks"
)

const (
	segmentMs      int64 = 540_000
	overlapMs      int64 = 10_000
	serviceLimitMs int64 = 600_000
)

// runASR produces content/{id}/asr.{task}.json from the media audio track.
func (d *Dispatcher) runASR(ctx context.Context, row *tasks.Row) (orchestrator.Result, error) {
	var (
		durationSec uint32
		creatorID   uint64
	)
	if err := d.db.QueryRowContext(ctx,
		"SELECT duration_sec, creator_id FROM video_item WHERE id = ?", row.VideoItemID).
		Scan(&durationSec, &creatorID); err != nil {
		return orchestrator.Result{}, err
	}

	client, err := providers.LoadASR(ctx, d.cfg)
	if err != nil {
		return orchestrator.Result{}, err
	}
	hotwords := d.hotwords(ctx, creatorID, row.VideoItemID)

	dir, err := os.MkdirTemp("", "upseek-asr-")
	if err != nil {
		return orchestrator.Result{}, err
	}
	defer os.RemoveAll(dir)

	audioKey := fmt.Sprintf("media/%d/audio.m4s", row.VideoItemID)
	src := filepath.Join(dir, "audio.m4s")
	if _, err := d.blob.Head(ctx, d.blob.Perm, audioKey); err == nil {
		if err := d.blob.DownloadTo(ctx, d.blob.Perm, audioKey, src); err != nil {
			return orchestrator.Result{}, err
		}
	} else {
		// Upload entries may lack the permanent audio object: demux it once into
		// upseek-tmp so later stages and retries reuse the same object (§6.3).
		tmpKey := fmt.Sprintf("items/%d/audio/t%d/audio.m4s", row.VideoItemID, row.ID)
		if _, err := d.blob.Head(ctx, d.blob.Tmp, tmpKey); err == nil {
			if err := d.blob.DownloadTo(ctx, d.blob.Tmp, tmpKey, src); err != nil {
				return orchestrator.Result{}, err
			}
		} else {
			videoSrc := filepath.Join(dir, "video.m4s")
			if err := d.blob.DownloadTo(ctx, d.blob.Perm, fmt.Sprintf("media/%d/video.m4s", row.VideoItemID), videoSrc); err != nil {
				return orchestrator.Result{}, err
			}
			remuxed := filepath.Join(dir, "audio.mp4")
			if err := media.RemuxAudio(videoSrc, remuxed); err != nil {
				if errors.Is(err, media.ErrNoAudio) {
					return orchestrator.Result{}, nil
				}
				return orchestrator.Result{}, err
			}
			if err := d.blob.UploadFileMultipart(ctx, d.blob.Tmp, tmpKey, remuxed, 8<<20); err != nil {
				return orchestrator.Result{}, err
			}
			src = remuxed
		}
	}
	// A container without an audio stream settles as an empty track (asr_ver=0),
	// not a failed stage (§3.3 ASR); the segment remuxer reports it as ErrNoAudio.
	info, err := media.Probe(src)
	if err != nil {
		return orchestrator.Result{}, fmt.Errorf("probe audio: %w", err)
	}
	durationMs := int64(info.DurationSec * 1000)
	if durationMs <= 0 {
		durationMs = int64(durationSec) * 1000
	}

	if durationMs > serviceLimitMs {
		total := 0
		for start := int64(0); start < durationMs; start += segmentMs - overlapMs {
			total++
		}
		asrSnap, _ := json.Marshal(map[string]any{
			"segment_ms":     segmentMs,
			"overlap_ms":     overlapMs,
			"total_segments": total,
		})
		if err := d.updateRunningPayload(ctx, row.ID, asrSnap); err != nil {
			return orchestrator.Result{}, err
		}
	}
	prefix := fmt.Sprintf("items/%d/asr/t%d", row.VideoItemID, row.ID)
	d.report(ctx, row, 20, "准备音频并开始转写")
	d.log(ctx, row, "info", fmt.Sprintf("开始语音识别，音频时长 %.1fs", float64(durationMs)/1000))
	segments, err := d.transcribe(ctx, client, src, prefix, durationMs, hotwords, row)
	if err != nil {
		return orchestrator.Result{}, err
	}
	if len(segments) == 0 {
		// Empty track: nothing is stored and the version stamp becomes 0.
		d.report(ctx, row, 95, "音频为空，按空字幕轨收尾")
		d.log(ctx, row, "info", "未检测到有效语音，按空字幕轨收尾")
		return orchestrator.Result{}, nil
	}
	d.report(ctx, row, 90, fmt.Sprintf("转写完成：%d 条字幕", len(segments)))
	d.log(ctx, row, "info", fmt.Sprintf("语音识别完成：%d 条字幕", len(segments)))

	raw, err := json.Marshal(segments)
	if err != nil {
		return orchestrator.Result{}, err
	}
	key := fmt.Sprintf("content/%d/asr.%d.json", row.VideoItemID, row.ID)
	if err := d.blob.PutBytes(ctx, d.blob.Perm, key, raw, "application/json"); err != nil {
		return orchestrator.Result{}, err
	}
	return orchestrator.Result{}, nil
}

// transcribe runs one service call for short audio and 530s-stride segments
// with a 10s overlap for long audio, merging at the seam.
func (d *Dispatcher) transcribe(ctx context.Context, client *infer.ASRClient, src, prefix string, durationMs int64, hotwords []string, row *tasks.Row) ([]infer.Segment, error) {
	dir, err := os.MkdirTemp("", "upseek-asr-seg-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	call := func(idx int, startMs, endMs int64) ([]infer.Segment, error) {
		cacheKey := fmt.Sprintf("%s/%d.json", prefix, idx)
		if raw, err := d.blob.GetBytes(ctx, d.blob.Tmp, cacheKey); err == nil {
			var cached []infer.Segment
			if json.Unmarshal(raw, &cached) == nil {
				log.Printf("asr %d: reusing cached segment %d (%d cues)", row.ID, idx, len(cached))
				return cached, nil
			}
		}
		segPath := filepath.Join(dir, fmt.Sprintf("seg_%d.mp4", idx))
		if err := media.RemuxSegment(src, segPath, startMs, endMs); err != nil {
			if errors.Is(err, media.ErrNoAudio) {
				return nil, nil
			}
			return nil, err
		}
		key := fmt.Sprintf("%s/seg_%d.m4s", prefix, idx)
		if err := d.blob.UploadFileMultipart(ctx, d.blob.Tmp, key, segPath, 8<<20); err != nil {
			return nil, err
		}
		url, err := d.blob.PresignGet(ctx, d.blob.Tmp, key, time.Hour)
		if err != nil {
			return nil, err
		}
		segs, err := client.Transcribe(ctx, url, hotwords)
		if err != nil {
			return nil, err
		}
		if raw, err := json.Marshal(segs); err == nil {
			_ = d.blob.PutBytes(ctx, d.blob.Tmp, cacheKey, raw, "application/json")
		}
		return segs, nil
	}

	if durationMs <= serviceLimitMs {
		out, err := call(0, 0, durationMs)
		if err == nil {
			d.report(ctx, row, 85, "单段音频转写完成")
		}
		return out, err
	}

	stride := segmentMs - overlapMs
	total := int((durationMs + stride - 1) / stride)
	d.log(ctx, row, "info", fmt.Sprintf("音频超过 10 分钟，拆分为 %d 段识别", total))
	var merged []infer.Segment
	for k, start := int64(0), int64(0); start < durationMs; k, start = k+1, start+stride {
		if d.cancelled(ctx, row.ID) {
			return nil, errTaskCancelled
		}
		end := start + segmentMs
		if end > durationMs {
			end = durationMs
		}
		part, err := call(int(k), start, end)
		if err != nil {
			return nil, err
		}
		tagSpeakers(part, int(k))
		for i := range part {
			part[i].StartMs += start
			part[i].EndMs += start
		}
		if k == 0 {
			merged = part
		} else {
			merged = mergeSeam(merged, part, start, start+overlapMs)
		}
		pct := 20 + int(float64(k+1)/float64(total)*65)
		d.report(ctx, row, pct, fmt.Sprintf("转写第 %d/%d 段", k+1, total))
		d.log(ctx, row, "info", fmt.Sprintf("第 %d/%d 段转写完成", k+1, total))
	}
	return merged, nil
}

// tagSpeakers marks the local part number for segmented audio (§6.3 S01@k).
func tagSpeakers(segs []infer.Segment, part int) {
	for i := range segs {
		if segs[i].Spk != "" {
			segs[i].Spk = fmt.Sprintf("%s@%d", segs[i].Spk, part)
		}
	}
}

// mergeSeam keeps the left side before the overlap window and the right side
// after it, handing over at the sentence boundary closest to the midpoint.
func mergeSeam(left, right []infer.Segment, s, e int64) []infer.Segment {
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

	out := append([]infer.Segment{}, left[:iCut+1]...)
	tail := right[jCut:]
	if len(out) > 0 && len(tail) > 0 {
		tail[0].Text = dedupeText(out[len(out)-1].Text, tail[0].Text)
	}
	return append(out, tail...)
}

// dedupeText aligns the two seam sentences by their longest common substring
// (LCS) and removes the duplicated span from next (§4.2). Only matches anchored
// at prev's end or next's start count: a mid-sentence common phrase is ordinary
// language, not a transcription double-write.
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
	// Drop the occurrence inside next; text before it may be a unique lead-in
	// that the left side never transcribed.
	return string(nr[:bestN]) + string(nr[bestN+bestLen:])
}

func wavFile(pcm []byte) []byte {
	dataLen := uint32(len(pcm))
	hdr := make([]byte, 44)
	copy(hdr[0:], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:], 36+dataLen)
	copy(hdr[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(hdr[16:], 16)
	binary.LittleEndian.PutUint16(hdr[20:], 1)
	binary.LittleEndian.PutUint16(hdr[22:], 1)
	binary.LittleEndian.PutUint32(hdr[24:], 16000)
	binary.LittleEndian.PutUint32(hdr[28:], 32000)
	binary.LittleEndian.PutUint16(hdr[32:], 2)
	binary.LittleEndian.PutUint16(hdr[34:], 16)
	copy(hdr[36:], "data")
	binary.LittleEndian.PutUint32(hdr[40:], dataLen)
	return append(hdr, pcm...)
}

// hotwords mirrors §4.2: creator name plus short tags, never long text.
func (d *Dispatcher) hotwords(ctx context.Context, creatorID, videoID uint64) []string {
	var name string
	_ = d.db.QueryRowContext(ctx, "SELECT name FROM creator WHERE id = ?", creatorID).Scan(&name)

	out := make([]string, 0, 8)
	if name != "" {
		out = append(out, name)
	}
	// video_tag already holds trimmed, de-duplicated tags, so only the length
	// ceiling from §4.2 is left to apply.
	rows, err := d.db.QueryContext(ctx, "SELECT tag_raw FROM video_tag WHERE video_item_id = ? ORDER BY tag_norm", videoID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var tag string
		if rows.Scan(&tag) != nil {
			continue
		}
		if tag != "" && utf8.RuneCountInString(tag) <= 15 {
			out = append(out, tag)
		}
	}
	return out
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}
