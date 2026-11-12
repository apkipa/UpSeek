package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"

	blobpkg "upseek/internal/blob"
	"upseek/internal/db"
	"upseek/internal/extractor"
	"upseek/internal/imageio"
	"upseek/internal/orchestrator"
	"upseek/internal/tasks"
)

func blobDownload(ctx context.Context, hc *http.Client, s extractor.Stream, path string) (int64, error) {
	return blobpkg.DownloadURLToFile(ctx, hc, s.URL, s.Headers, path)
}

// Registry helper: dispatch by platform name (payloads store it explicitly).
func registryByPlatform(r *extractor.Registry, platform string) extractor.Extractor {
	if e := r.ByPlatform(platform); e != nil {
		return e
	}
	return r.Other()
}

type fetchPayload struct {
	Driver   string `json:"driver"`
	Platform string `json:"platform"`
	BVID     string `json:"bvid"`
	CID      string `json:"cid"`
	PageNo   int    `json:"page_no"`
}

// runMedia downloads the platform's separated streams into the permanent
// bucket, stores the cover and the platform subtitles, then lets the
// orchestrator flip media_ver/cc_ver.
func (d *Dispatcher) runMedia(ctx context.Context, row *tasks.Row) (orchestrator.Result, error) {
	var p fetchPayload
	if len(row.Payload) == 0 {
		return orchestrator.Result{}, fmt.Errorf("empty MEDIA payload")
	}
	if err := json.Unmarshal(row.Payload, &p); err != nil {
		return orchestrator.Result{}, err
	}
	if p.Driver != "fetch" {
		return orchestrator.Result{}, fmt.Errorf("unsupported MEDIA driver %q", p.Driver)
	}

	ext := registryByPlatform(d.extractors, p.Platform)
	if ext == nil {
		return orchestrator.Result{}, fmt.Errorf("no extractor for platform %q", p.Platform)
	}
	ids := extractor.IDs{Platform: p.Platform, ExternalID: p.BVID, PartID: p.CID, PageNo: p.PageNo}
	d.report(ctx, row, 5, "解析平台元数据")
	d.log(ctx, row, "info", fmt.Sprintf("开始抓取 %s 元数据", p.Platform))

	meta, err := ext.Meta(ctx, ids)
	if err != nil {
		return orchestrator.Result{}, fmt.Errorf("meta: %w", err)
	}
	if ids.PartID == "" && meta.PartID != "" {
		ids.PartID = meta.PartID
	}
	if meta.OwnerSpaceURL != "" {
		// The creator homepage is an asset fact, so MEDIA only carries it in the
		// payload and closeTask writes it in the same transaction as the rest of
		// the row (§3.1③).
		if err := d.mergePayload(ctx, row.ID, map[string]any{"owner_space": meta.OwnerSpaceURL}); err != nil {
			return orchestrator.Result{}, fmt.Errorf("owner space: %w", err)
		}
	}
	d.report(ctx, row, 15, "平台元数据已获取")
	d.log(ctx, row, "info", "标题、封面与创作者信息已获取")
	streams, err := ext.Streams(ctx, ids)
	if err != nil {
		return orchestrator.Result{}, fmt.Errorf("streams: %w", err)
	}
	d.report(ctx, row, 25, "已解析音视频流")
	d.log(ctx, row, "info", "已解析音视频流地址")

	dir, err := os.MkdirTemp("", "upseek-media-")
	if err != nil {
		return orchestrator.Result{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	hc := &http.Client{Timeout: 30 * time.Minute}
	audioKey := fmt.Sprintf("media/%d/audio.m4s", row.VideoItemID)
	videoKey := fmt.Sprintf("media/%d/video.m4s", row.VideoItemID)
	// Objects already in the permanent bucket are facts, so retry and redo
	// media only pull the streams that are actually missing.
	_, audioErr := d.blob.Head(ctx, d.blob.Perm, audioKey)
	_, videoErr := d.blob.Head(ctx, d.blob.Perm, videoKey)
	if d.cancelled(ctx, row.ID) {
		return orchestrator.Result{}, errTaskCancelled
	}
	if audioErr != nil {
		d.report(ctx, row, 30, "下载音频流")
		d.log(ctx, row, "info", "开始下载音频流")
		if _, err := d.blob.IngestURL(ctx, hc, streams.Audio.URL, streams.Audio.Headers, d.blob.Perm, audioKey, 8<<20); err != nil {
			return orchestrator.Result{}, fmt.Errorf("audio: %w", err)
		}
	} else {
		d.log(ctx, row, "info", "音频流已存在，跳过下载")
	}
	if d.cancelled(ctx, row.ID) {
		return orchestrator.Result{}, errTaskCancelled
	}
	d.report(ctx, row, 45, "音频流已就绪")
	if videoErr != nil {
		d.report(ctx, row, 50, "下载视频流")
		d.log(ctx, row, "info", "开始下载视频流")
		if _, err := d.blob.IngestURL(ctx, hc, streams.Video.URL, streams.Video.Headers, d.blob.Perm, videoKey, 8<<20); err != nil {
			return orchestrator.Result{}, fmt.Errorf("video: %w", err)
		}
	} else {
		d.log(ctx, row, "info", "视频流已存在，跳过下载")
	}
	// A cancel during the video transfer aborts the multipart session, but a
	// transfer that completed just before the context flipped must not keep
	// writing cover/avatar/subtitles for a cancelled MEDIA task.
	if d.cancelled(ctx, row.ID) {
		return orchestrator.Result{}, errTaskCancelled
	}
	d.report(ctx, row, 70, "音视频流已入库")
	d.log(ctx, row, "info", "音视频流已写入永久存储")
	if meta.CoverURL != "" {
		coverPath := filepath.Join(dir, "cover.img")
		if _, err := blobDownload(ctx, hc, extractor.Stream{URL: meta.CoverURL, Headers: streams.Audio.Headers}, coverPath); err == nil {
			if raw, rerr := os.ReadFile(coverPath); rerr == nil {
				if webp, werr := imageio.Thumbnail(raw, 640, 80); werr == nil {
					key := fmt.Sprintf("covers/%d.webp", row.VideoItemID)
					if uerr := d.blob.PutBytes(ctx, d.blob.Perm, key, webp, "image/webp"); uerr != nil {
						slog.Warn("cover upload", "video_id", row.VideoItemID, "err", uerr)
					}
				}
			}
		}
	}
	// Avatars are fetched once: only an empty creator.avatar_key triggers it.
	if meta.OwnerAvatarURL != "" {
		var (
			creatorID uint64
			avatarKey string
		)
		if err := d.db.QueryRowContext(ctx,
			"SELECT v.creator_id, c.avatar_key"+db.VideoJoin+" WHERE v.id = ?",
			row.VideoItemID).Scan(&creatorID, &avatarKey); err != nil {
			return orchestrator.Result{}, err
		}
		if avatarKey == "" {
			avatarPath := filepath.Join(dir, "avatar.img")
			if _, err := blobDownload(ctx, hc, extractor.Stream{URL: meta.OwnerAvatarURL}, avatarPath); err == nil {
				if raw, rerr := os.ReadFile(avatarPath); rerr == nil {
					if webp, werr := imageio.Thumbnail(raw, 256, 80); werr == nil {
						key := fmt.Sprintf("avatars/%d.webp", creatorID)
						if uerr := d.blob.PutBytes(ctx, d.blob.Perm, key, webp, "image/webp"); uerr != nil {
							slog.Warn("avatar upload", "video_id", row.VideoItemID, "err", uerr)
						}
					}
				}
			}
		}
	}

	d.report(ctx, row, 80, "抓取封面与创作者头像")
	d.log(ctx, row, "info", "封面与头像处理完成")
	segs, state, err := ext.Subtitles(ctx, ids)
	if err != nil {
		// CC API timeouts/error codes fail MEDIA just like a broken stream (§3.3);
		// retry or redo media then skips the already stored streams.
		return orchestrator.Result{}, fmt.Errorf("subtitles: %w", err)
	}
	if state == extractor.CCFound && len(segs) == 0 {
		// A found verdict must have at least one segment; normalize an empty
		// payload to absent so closeTask never Heads a missing CC object.
		state = extractor.CCAbsent
	}
	if err := d.mergePayload(ctx, row.ID, map[string]any{"cc_state": string(state)}); err != nil {
		return orchestrator.Result{}, fmt.Errorf("cc state: %w", err)
	}
	d.report(ctx, row, 90, "字幕状态已判定："+string(state))
	d.log(ctx, row, "info", "字幕状态："+string(state))
	if state == extractor.CCFound {
		raw, _ := json.Marshal(segs)
		key := fmt.Sprintf("content/%d/cc.%d.json", row.VideoItemID, row.ID)
		if err := d.blob.PutBytes(ctx, d.blob.Perm, key, raw, "application/json"); err != nil {
			return orchestrator.Result{}, err
		}
	}
	d.report(ctx, row, 95, "媒体产物已提交")
	return orchestrator.Result{}, nil
}
