package pipeline

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"upseek/internal/db"
	"upseek/internal/infer"
	"upseek/internal/orchestrator"
	"upseek/internal/providers"
	"upseek/internal/subtitle"
	"upseek/internal/tasks"
)

var summarySchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"overall_summary": map[string]any{"type": "string"},
		"chapters": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"start_sec": map[string]any{"type": "number"},
					"end_sec":   map[string]any{"type": "number"},
					"title":     map[string]any{"type": "string"},
					"summary":   map[string]any{"type": "string"},
				},
				"required": []string{"start_sec", "end_sec", "title", "summary"},
			},
		},
	},
	"required": []string{"overall_summary", "chapters"},
}

type summaryDoc struct {
	OverallSummary string `json:"overall_summary"`
	Chapters       []struct {
		StartSec float64 `json:"start_sec"`
		EndSec   float64 `json:"end_sec"`
		Title    string  `json:"title"`
		Summary  string  `json:"summary"`
	} `json:"chapters"`
	SrcASRVer int64 `json:"src_asr_ver"`
	SrcCCVer  int64 `json:"src_cc_ver"`
}

func (d *Dispatcher) runSummary(ctx context.Context, row *tasks.Row) (orchestrator.Result, error) {
	d.report(ctx, row, 5, "读取标题与字幕版本")
	var (
		title       string
		partTitle   string
		desc        sql.NullString
		ccVer       sql.NullInt64
		asrVer      sql.NullInt64
		durationSec uint32
		coverKey    string
		creatorName string
	)
	if err := d.db.QueryRowContext(ctx,
		"SELECT v.title, v.part_title, v.description, v.cc_ver, v.asr_ver, v.duration_sec, v.cover_key, c.name"+
			db.VideoJoin+" WHERE v.id = ?",
		row.VideoItemID).Scan(&title, &partTitle, &desc, &ccVer, &asrVer, &durationSec, &coverKey, &creatorName); err != nil {
		return orchestrator.Result{}, err
	}

	d.report(ctx, row, 15, "拼接双轨字幕")
	subs, err := d.subtitleText(ctx, row.VideoItemID, ccVer, asrVer)
	if err != nil {
		return orchestrator.Result{}, err
	}
	if strings.TrimSpace(subs) == "" {
		return orchestrator.Result{}, fmt.Errorf("no subtitles to summarize")
	}
	d.log(ctx, row, "info", fmt.Sprintf("字幕素材 %d 字符，准备请求摘要模型", len(subs)))

	user := "标题：" + title + "\n" + "分P：" + partTitle + "\n" + "创作者：" + creatorName + "\n" + "简介：" + desc.String + "\n" +
		"时长：" + fmt.Sprint(durationSec) + " 秒" + "\n" + "\n" + "字幕：" + "\n" + subs
	system := "你是视频内容编辑。只输出 JSON，不要解释。"

	// Snapshot the active model at claim time; later config edits must not change
	// what this task reports it used (§6.1).
	if len(row.Payload) == 0 || string(row.Payload) == "null" {
		snap, _ := json.Marshal(map[string]string{"model": providers.LLMName(ctx, d.cfg)})
		if err := d.updateRunningPayload(ctx, row.ID, snap); err != nil {
			return orchestrator.Result{}, err
		}
	}
	llm, err := providers.LoadLLM(ctx, d.cfg)
	if err != nil {
		return orchestrator.Result{}, err
	}
	d.report(ctx, row, 35, "请求摘要模型生成章节")
	d.log(ctx, row, "info", "开始生成 AI 导读章节")
	var raw []byte
	if providers.LLMVision(ctx, d.cfg) && coverKey != "" {
		if vl, ok := llm.(infer.VisionLLM); ok {
			if u, perr := d.blob.PresignGet(ctx, d.blob.Perm, coverKey, time.Hour); perr == nil {
				raw, err = vl.CompleteJSONWithImage(ctx, system, user, u, summarySchema)
				if err != nil {
					return orchestrator.Result{}, err
				}
			} else {
				slog.Warn("presign cover failed, falling back to text", "task_id", row.ID, "cover", coverKey, "err", perr)
			}
		}
	}
	if raw == nil {
		raw, err = llm.CompleteJSON(ctx, system, user, summarySchema)
		if err != nil {
			return orchestrator.Result{}, err
		}
	}

	d.report(ctx, row, 80, "解析模型输出")
	var doc summaryDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return orchestrator.Result{}, fmt.Errorf("decode summary: %w", err)
	}
	doc.SrcCCVer = ccVer.Int64
	doc.SrcASRVer = asrVer.Int64
	if len(doc.Chapters) == 0 {
		return orchestrator.Result{}, fmt.Errorf("summary has no chapters")
	}
	// The detail page renders chapters as a timeline; an LLM is free to emit
	// them out of order, so normalize before persisting (DESIGN_v2 §1.3).
	sort.SliceStable(doc.Chapters, func(i, j int) bool {
		return doc.Chapters[i].StartSec < doc.Chapters[j].StartSec
	})
	d.report(ctx, row, 90, fmt.Sprintf("写入 %d 个章节", len(doc.Chapters)))
	d.log(ctx, row, "info", fmt.Sprintf("AI 导读生成完成：%d 个章节", len(doc.Chapters)))

	out, err := json.Marshal(doc)
	if err != nil {
		return orchestrator.Result{}, err
	}
	key := fmt.Sprintf("content/%d/summary.%d.json", row.VideoItemID, row.ID)
	if err := d.blob.PutBytes(ctx, d.blob.Perm, key, out, "application/json"); err != nil {
		return orchestrator.Result{}, err
	}
	return orchestrator.Result{}, nil
}

// subtitleText renders both tracks as [mm:ss] (speaker) text lines.
func (d *Dispatcher) subtitleText(ctx context.Context, videoID uint64, ccVer, asrVer sql.NullInt64) (string, error) {
	var b strings.Builder
	appendTrack := func(track string, ver sql.NullInt64) error {
		if !ver.Valid || ver.Int64 <= 0 {
			return nil
		}
		key := fmt.Sprintf("content/%d/%s.%d.json", videoID, track, ver.Int64)
		raw, err := d.blob.GetBytes(ctx, d.blob.Perm, key)
		if err != nil {
			return fmt.Errorf("subtitleText: %w", err)
		}
		var segs []subtitle.Segment
		if err := json.Unmarshal(raw, &segs); err != nil {
			return fmt.Errorf("subtitleText: %w", err)
		}
		for _, s := range segs {
			sec := s.StartMs / 1000
			stamp := fmt.Sprintf("[%02d:%02d]", sec/60, sec%60)
			if s.Spk != "" {
				b.WriteString(stamp + " (" + s.Spk + ") " + s.Text + "\n")
			} else {
				b.WriteString(stamp + " " + s.Text + "\n")
			}
		}
		return nil
	}
	if err := appendTrack("cc", ccVer); err != nil {
		return "", err
	}
	if err := appendTrack("asr", asrVer); err != nil {
		return "", err
	}
	return b.String(), nil
}
