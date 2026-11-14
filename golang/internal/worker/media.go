package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"upseek/internal/blob"
	"upseek/internal/extractor"
	"upseek/internal/imageio"
	"upseek/internal/media"
	"upseek/internal/queue"
)

func registryByPlatform(r *extractor.Registry, platform string) extractor.Extractor {
	if e := r.ByPlatform(platform); e != nil {
		return e
	}
	return r.Other()
}

func (r *Runner) runMediaFetch(ctx context.Context, wm queue.WorkMessage) (queue.DoneResult, error) {
	ext := registryByPlatform(r.extractors, wm.Platform)
	if ext == nil {
		return queue.DoneResult{}, fmt.Errorf("no extractor for platform %q", wm.Platform)
	}
	if wm.BiliSessdata != "" {
		ctx = extractor.WithBiliSessdata(ctx, wm.BiliSessdata)
	}

	ids, err := r.extractors.ResolveFetchIDs(wm.Platform, wm.SourceURL, wm.FetchParams)
	if err != nil {
		return queue.DoneResult{}, fmt.Errorf("resolve fetch ids: %w", err)
	}

	r.emitProgress(ctx, wm, 5, "解析平台元数据")
	r.emitLog(ctx, wm, "info", fmt.Sprintf("开始抓取 %s 元数据", wm.Platform))

	meta, err := ext.Meta(ctx, ids)
	if err != nil {
		return queue.DoneResult{}, fmt.Errorf("meta: %w", err)
	}
	if ids.PartID == "" && meta.PartID != "" {
		ids.PartID = meta.PartID
	}

	r.emitProgress(ctx, wm, 15, "平台元数据已获取")
	r.emitLog(ctx, wm, "info", "标题、封面与创作者信息已获取")

	streams, err := ext.Streams(ctx, ids)
	if err != nil {
		return queue.DoneResult{}, fmt.Errorf("streams: %w", err)
	}
	r.emitProgress(ctx, wm, 25, "已解析音视频流")
	r.emitLog(ctx, wm, "info", "已解析音视频流地址")

	dir, err := os.MkdirTemp("", "upseek-media-")
	if err != nil {
		return queue.DoneResult{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	if r.isCancelled(ctx, wm.TaskID) {
		return queue.DoneResult{}, errTaskCancelled
	}

	hc := &http.Client{Timeout: 30 * time.Minute}
	prefix := blob.TmpAttemptPrefix(wm.TaskID, wm.Attempt)

	var res queue.DoneResult
	res.OwnerSpace = meta.OwnerSpaceURL
	if meta.DurationSec > 0 {
		dur := float64(meta.DurationSec)
		res.DurationSec = &dur
	}

	r.emitProgress(ctx, wm, 30, "下载音频流")
	r.emitLog(ctx, wm, "info", "开始下载音频流")
	audioTmpKey := prefix + "audio.m4s"
	audioHash, audioSize, err := r.blob.IngestURL(ctx, hc, streams.Audio.URL, streams.Audio.Headers, audioTmpKey, 8<<20)
	if err != nil {
		return queue.DoneResult{}, fmt.Errorf("audio: %w", err)
	}
	res.Audio = &queue.StagedBlob{TmpKey: audioTmpKey, SHA256: audioHash, Size: audioSize}

	if r.isCancelled(ctx, wm.TaskID) {
		return queue.DoneResult{}, errTaskCancelled
	}

	r.emitProgress(ctx, wm, 50, "下载视频流")
	r.emitLog(ctx, wm, "info", "开始下载视频流")
	videoTmpKey := prefix + "video.m4s"
	videoHash, videoSize, err := r.blob.IngestURL(ctx, hc, streams.Video.URL, streams.Video.Headers, videoTmpKey, 8<<20)
	if err != nil {
		return queue.DoneResult{}, fmt.Errorf("video: %w", err)
	}
	res.Video = &queue.StagedBlob{TmpKey: videoTmpKey, SHA256: videoHash, Size: videoSize}

	if r.isCancelled(ctx, wm.TaskID) {
		return queue.DoneResult{}, errTaskCancelled
	}
	r.emitProgress(ctx, wm, 70, "音视频流已写入暂存区")
	r.emitLog(ctx, wm, "info", "音视频流下载完成")

	// Cover: prefer platform cover image; if missing or broken, log warning and
	// fall back to decoding the first non-black frame of the video stream.
	coverOK := false
	if meta.CoverURL != "" {
		coverPath := filepath.Join(dir, "cover.img")
		if _, derr := blob.DownloadURLToFile(ctx, hc, meta.CoverURL, streams.Audio.Headers, coverPath); derr != nil {
			slog.Warn("download platform cover failed, falling back to video frame", "task_id", wm.TaskID, "url", meta.CoverURL, "err", derr)
			r.emitLog(ctx, wm, "warn", "平台封面下载失败，回退为首帧截取")
		} else if raw, rerr := os.ReadFile(coverPath); rerr != nil {
			slog.Warn("read platform cover failed", "task_id", wm.TaskID, "err", rerr)
		} else if webp, werr := imageio.Thumbnail(raw, 640, 80); werr != nil {
			slog.Warn("transcode platform cover failed, falling back to video frame", "task_id", wm.TaskID, "err", werr)
			r.emitLog(ctx, wm, "warn", "平台封面解码失败，回退为首帧截取")
		} else {
			coverTmpKey := prefix + "cover.webp"
			if cHash, cSize, uerr := r.blob.PutBytesHashed(ctx, coverTmpKey, webp, "image/webp"); uerr != nil {
				slog.Warn("stage cover failed", "task_id", wm.TaskID, "err", uerr)
			} else {
				res.Cover = &queue.StagedBlob{TmpKey: coverTmpKey, SHA256: cHash, Size: cSize}
				coverOK = true
			}
		}
	}
	if !coverOK {
		localVideo := filepath.Join(dir, "fallback_video.m4s")
		if derr := r.blob.DownloadTo(ctx, videoTmpKey, localVideo); derr == nil {
			if webp, dur, ferr := extractFirstCover(localVideo); ferr == nil && len(webp) > 0 {
				coverTmpKey := prefix + "cover.webp"
				if cHash, cSize, uerr := r.blob.PutBytesHashed(ctx, coverTmpKey, webp, "image/webp"); uerr == nil {
					res.Cover = &queue.StagedBlob{TmpKey: coverTmpKey, SHA256: cHash, Size: cSize}
				}
				if res.DurationSec == nil && dur > 0 {
					d := dur
					res.DurationSec = &d
				}
			}
		}
	}

	// Creator avatar: always fetch & normalize to 256p WebP when available;
	// Master deduplicates identical avatar_hash values via CAS.
	if meta.OwnerAvatarURL != "" {
		avatarPath := filepath.Join(dir, "avatar.img")
		if _, derr := blob.DownloadURLToFile(ctx, hc, meta.OwnerAvatarURL, streams.Audio.Headers, avatarPath); derr != nil {
			slog.Warn("download creator avatar failed", "task_id", wm.TaskID, "url", meta.OwnerAvatarURL, "err", derr)
		} else if raw, rerr := os.ReadFile(avatarPath); rerr == nil {
			if webp, werr := imageio.Thumbnail(raw, 256, 80); werr == nil {
				avatarTmpKey := prefix + "avatar.webp"
				if aHash, aSize, uerr := r.blob.PutBytesHashed(ctx, avatarTmpKey, webp, "image/webp"); uerr == nil {
					res.Avatar = &queue.StagedBlob{TmpKey: avatarTmpKey, SHA256: aHash, Size: aSize}
				}
			}
		}
	}

	r.emitProgress(ctx, wm, 80, "封面与创作者头像已处理")
	r.emitLog(ctx, wm, "info", "封面与创作者头像处理完成")

	segs, state, err := ext.Subtitles(ctx, ids)
	if err != nil {
		return queue.DoneResult{}, fmt.Errorf("subtitles: %w", err)
	}
	if state == extractor.CCFound && len(segs) == 0 {
		state = extractor.CCAbsent
	}
	res.CCState = string(state)
	r.emitProgress(ctx, wm, 90, "字幕状态已判定："+res.CCState)
	r.emitLog(ctx, wm, "info", "平台字幕状态："+res.CCState)

	if state == extractor.CCFound {
		raw, err := json.Marshal(segs)
		if err != nil {
			return queue.DoneResult{}, err
		}
		ccTmpKey := prefix + "cc.json"
		ccHash, ccSize, err := r.blob.PutBytesHashed(ctx, ccTmpKey, raw, "application/json")
		if err != nil {
			return queue.DoneResult{}, fmt.Errorf("stage cc: %w", err)
		}
		res.CC = &queue.StagedBlob{TmpKey: ccTmpKey, SHA256: ccHash, Size: ccSize}
	}

	return res, nil
}

// runMediaDemux prepares cover, duration, and demuxed audio for a video
// uploaded by the browser and already promoted into blobs/{video_hash}.
func (r *Runner) runMediaDemux(ctx context.Context, wm queue.WorkMessage) (queue.DoneResult, error) {
	if wm.VideoHash == "" {
		return queue.DoneResult{}, errors.New("demux missing video_hash")
	}

	dir, err := os.MkdirTemp("", "upseek-demux-")
	if err != nil {
		return queue.DoneResult{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	r.emitProgress(ctx, wm, 10, "读取已入库视频对象")
	r.emitLog(ctx, wm, "info", "开始提取本地上传视频元数据、首帧封面与音轨")

	localVideo := filepath.Join(dir, "video.mp4")
	if err := r.blob.DownloadTo(ctx, blob.CASKey(wm.VideoHash), localVideo); err != nil {
		return queue.DoneResult{}, fmt.Errorf("download video blob: %w", err)
	}
	if r.isCancelled(ctx, wm.TaskID) {
		return queue.DoneResult{}, errTaskCancelled
	}

	var res queue.DoneResult
	prefix := blob.TmpAttemptPrefix(wm.TaskID, wm.Attempt)

	r.emitProgress(ctx, wm, 40, "截取首帧封面与探测时长")
	coverWebP, durSec, err := extractFirstCover(localVideo)
	if err != nil {
		return queue.DoneResult{}, fmt.Errorf("probe/extract cover: %w", err)
	}
	if durSec > 0 {
		d := durSec
		res.DurationSec = &d
	}
	if len(coverWebP) > 0 {
		coverTmpKey := prefix + "cover.webp"
		cHash, cSize, err := r.blob.PutBytesHashed(ctx, coverTmpKey, coverWebP, "image/webp")
		if err != nil {
			return queue.DoneResult{}, fmt.Errorf("stage cover: %w", err)
		}
		res.Cover = &queue.StagedBlob{TmpKey: coverTmpKey, SHA256: cHash, Size: cSize}
	}

	if r.isCancelled(ctx, wm.TaskID) {
		return queue.DoneResult{}, errTaskCancelled
	}

	r.emitProgress(ctx, wm, 65, "无损提取独立音轨")
	localAudio := filepath.Join(dir, "audio.mka")
	if err := media.RemuxAudio(localVideo, localAudio); err != nil {
		if errors.Is(err, media.ErrNoAudio) {
			r.emitLog(ctx, wm, "info", "未检测到音轨，按静音视频收尾")
			return res, nil
		}
		return queue.DoneResult{}, fmt.Errorf("remux audio: %w", err)
	}

	audioTmpKey := prefix + "audio.mka"
	audioHash, audioSize, err := r.blob.UploadFileMultipart(ctx, audioTmpKey, localAudio, 8<<20)
	if err != nil {
		return queue.DoneResult{}, fmt.Errorf("stage audio: %w", err)
	}
	res.Audio = &queue.StagedBlob{TmpKey: audioTmpKey, SHA256: audioHash, Size: audioSize}
	r.emitLog(ctx, wm, "info", "首帧封面与独立音轨提取完成")
	return res, nil
}

// extractFirstCover decodes at most the first 300 frames and stops immediately
// once the first non-black frame is encoded to 640p WebP (falling back to frame
// 0 if the entire opening is dark).
func extractFirstCover(videoPath string) ([]byte, float64, error) {
	dec, err := media.OpenDecoder(videoPath)
	if err != nil {
		return nil, 0, err
	}
	defer dec.Close()

	info := dec.Info()
	w, h := fitLongSide(info.Width, info.Height, 640)

	var fallbackRGB []byte
	var chosenRGB []byte
	var lastTS float64

	for i := 0; i < 300; i++ {
		ts, _, ok, err := dec.Next()
		if err != nil {
			return nil, info.DurationSec, err
		}
		if !ok {
			break
		}
		if ts > lastTS {
			lastTS = ts
		}
		rgb, err := dec.RGB(w, h)
		if err != nil {
			return nil, info.DurationSec, err
		}
		if fallbackRGB == nil {
			fallbackRGB = append([]byte(nil), rgb...)
		}
		if !isBlackRGB(rgb) {
			chosenRGB = rgb
			break
		}
	}
	if chosenRGB == nil {
		chosenRGB = fallbackRGB
	}
	dur := info.DurationSec
	if dur <= 0 && lastTS > 0 {
		dur = lastTS
	}
	if len(chosenRGB) == 0 {
		return nil, dur, nil
	}
	webp, err := imageio.EncodeWebPRGB(chosenRGB, w, h, w*3, 80)
	if err != nil {
		return nil, dur, err
	}
	return webp, dur, nil
}

func fitLongSide(w, h, maxSide int) (int, int) {
	long := w
	if h > long {
		long = h
	}
	if long <= maxSide || long == 0 {
		return evenAtLeast2(w), evenAtLeast2(h)
	}
	scale := float64(maxSide) / float64(long)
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
