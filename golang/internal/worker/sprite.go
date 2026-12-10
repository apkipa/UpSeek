package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"upseek/internal/blob"
	"upseek/internal/media"
	"upseek/internal/queue"
	"upseek/internal/sprite"
)

func (r *Runner) runSprite(ctx context.Context, wm queue.WorkMessage) (queue.DoneResult, error) {
	if wm.VideoKey == "" {
		return queue.DoneResult{}, errors.New("SPRITE missing video_key")
	}
	if wm.Out.Sprite == "" {
		return queue.DoneResult{}, errors.New("SPRITE missing pre-allocated out.sprite key")
	}

	minInterval := sprite.DefaultMasterMinIntervalSec
	maxSheets := sprite.DefaultMasterMaxSheets
	if wm.SpriteSpec != nil {
		if wm.SpriteSpec.MinIntervalSec > 0 {
			minInterval = wm.SpriteSpec.MinIntervalSec
		}
		if wm.SpriteSpec.MaxSheets > 0 {
			maxSheets = wm.SpriteSpec.MaxSheets
		}
	}
	maxFrames := sprite.MasterCols * sprite.MasterRows * maxSheets

	r.emitProgress(ctx, wm, 10, "下载视频对象准备截取雪碧图")
	r.emitLog(ctx, wm, "info", fmt.Sprintf("开始生成母版雪碧图（最小步长 %ds，上限 %d 页 / %d 帧）", minInterval, maxSheets, maxFrames))

	dir, err := os.MkdirTemp("", "upseek-sprite-")
	if err != nil {
		return queue.DoneResult{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()

	localVideo := filepath.Join(dir, "video.m4s")
	if err := r.blob.DownloadTo(ctx, wm.VideoKey, localVideo); err != nil {
		return queue.DoneResult{}, fmt.Errorf("download video object: %w", err)
	}
	if r.isCancelled(ctx, wm.TaskID, wm.DispatchGen) {
		return queue.DoneResult{}, errTaskCancelled
	}

	r.emitProgress(ctx, wm, 35, "关键帧跳解抽样")
	// Runner.watchCancel already polls tmp/cancel/{task_id} every 2s and cancels ctx;
	// keep the inner decode callback pure in-memory (ctx.Err) without blocking S3 RPCs.
	frames, probedDur, err := media.ExtractSpriteFrames(
		localVideo,
		sprite.TileWidth,
		sprite.TileHeight,
		float64(minInterval),
		maxFrames,
		float64(wm.DurationSec),
		func() bool {
			return ctx.Err() != nil
		},
	)
	if err != nil {
		if errors.Is(err, media.ErrExtractCancelled) || ctx.Err() != nil {
			return queue.DoneResult{}, errTaskCancelled
		}
		if errors.Is(err, media.ErrNoVideoStream) {
			r.emitProgress(ctx, wm, 95, "文件不含视频流，按空雪碧图收尾")
			r.emitLog(ctx, wm, "info", "媒体对象无视频流，雪碧图按 EMPTY 收尾")
			return queue.DoneResult{}, nil
		}
		return queue.DoneResult{}, fmt.Errorf("extract sprite frames: %w", err)
	}
	if len(frames) == 0 {
		r.emitProgress(ctx, wm, 95, "未解码到有效视频帧，按空雪碧图收尾")
		r.emitLog(ctx, wm, "info", "未提取到有效画面帧，按 EMPTY 收尾")
		return queue.DoneResult{}, nil
	}

	r.emitProgress(ctx, wm, 75, fmt.Sprintf("编码拼装 %d 帧雪碧图分页", len(frames)))
	tiles := make([]sprite.Tile, len(frames))
	for i, f := range frames {
		tiles[i] = sprite.Tile{TS: f.TS, RGB: f.RGB}
	}
	packBytes, manifest, err := sprite.BuildPack(
		tiles,
		sprite.TileWidth,
		sprite.TileHeight,
		sprite.MasterCols,
		sprite.MasterRows,
		sprite.MasterWebPQuality,
	)
	if err != nil {
		return queue.DoneResult{}, fmt.Errorf("pack sprite: %w", err)
	}
	if r.isCancelled(ctx, wm.TaskID, wm.DispatchGen) {
		return queue.DoneResult{}, errTaskCancelled
	}

	if err := r.blob.PutBytesWithCache(ctx, wm.Out.Sprite, packBytes, "application/octet-stream", blob.CacheControlImmutable); err != nil {
		return queue.DoneResult{}, fmt.Errorf("write sprite pack: %w", err)
	}
	r.emitProgress(ctx, wm, 95, fmt.Sprintf("雪碧图已打包（%d 帧 / %d 页）", len(frames), len(manifest.Pages)))
	r.emitLog(ctx, wm, "info", fmt.Sprintf("母版雪碧图生成完成：%d 帧，共 %d 页（%.1f KB）", len(frames), len(manifest.Pages), float64(len(packBytes))/1024.0))

	var resolvedDur *float64
	if wm.DurationSec == 0 && probedDur > 0 {
		d := probedDur
		resolvedDur = &d
	}
	return queue.DoneResult{
		DurationSec: resolvedDur,
		SpriteKey:   wm.Out.Sprite,
	}, nil
}
