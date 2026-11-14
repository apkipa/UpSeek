package worker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"

	"upseek/internal/blob"
	"upseek/internal/infer"
	"upseek/internal/queue"
	"upseek/internal/subtitle"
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

type summaryChapter struct {
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
	Title    string  `json:"title"`
	Summary  string  `json:"summary"`
}

type summaryDoc struct {
	OverallSummary string           `json:"overall_summary"`
	Chapters       []summaryChapter `json:"chapters"`
	SrcASRHash     string           `json:"src_asr_hash"`
	SrcCCHash      string           `json:"src_cc_hash"`
}

func (r *Runner) runSummary(ctx context.Context, wm queue.WorkMessage) (queue.DoneResult, error) {
	if wm.ModelSpec == nil {
		return queue.DoneResult{}, errors.New("SUMMARY missing model_spec")
	}
	spec := wm.ModelSpec

	r.emitProgress(ctx, wm, 10, "读取双轨字幕对象")
	if wm.CCHash == "" && wm.ASRHash == "" {
		r.emitProgress(ctx, wm, 95, "无可用字幕，按空导读收尾")
		r.emitLog(ctx, wm, "info", "双轨字幕皆为空，跳过 AI 导读生成并按 EMPTY 收尾")
		return queue.DoneResult{}, nil
	}
	subs, err := r.buildSubtitlePrompt(ctx, wm.CCHash, wm.ASRHash)
	if err != nil {
		return queue.DoneResult{}, err
	}
	if strings.TrimSpace(subs) == "" {
		r.emitProgress(ctx, wm, 95, "无可用字幕，按空导读收尾")
		r.emitLog(ctx, wm, "info", "字幕文本为空，跳过 AI 导读生成并按 EMPTY 收尾")
		return queue.DoneResult{}, nil
	}
	r.emitLog(ctx, wm, "info", fmt.Sprintf("字幕素材 %d 字节，准备请求摘要模型", len(subs)))

	user := "标题：" + wm.Title + "\n" +
		"分P：" + wm.PartTitle + "\n" +
		"创作者：" + wm.CreatorName + "\n" +
		"简介：" + wm.Description + "\n" +
		"时长：" + fmt.Sprint(wm.DurationSec) + " 秒\n\n字幕：\n" + subs
	system := "你是视频内容编辑。只输出 JSON，不要解释。"

	llm, err := infer.BuildLLM(spec.Driver, spec.Endpoint, spec.Credential, spec.Model, wm.DurationSec)
	if err != nil {
		return queue.DoneResult{}, err
	}

	r.emitProgress(ctx, wm, 35, "请求摘要模型生成章节")
	r.emitLog(ctx, wm, "info", "开始生成 AI 导读章节")

	var raw []byte
	if spec.Vision && wm.CoverHash != "" {
		if vl, ok := llm.(infer.VisionLLM); ok {
			if coverBytes, cerr := r.blob.GetBytes(ctx, blob.CASKey(wm.CoverHash)); cerr == nil && len(coverBytes) > 0 {
				dataURI := "data:image/webp;base64," + base64.StdEncoding.EncodeToString(coverBytes)
				raw, err = vl.CompleteJSONWithImage(ctx, system, user, dataURI, summarySchema)
				if err != nil {
					return queue.DoneResult{}, err
				}
			} else if cerr != nil {
				slog.Warn("read cover blob for vision summary failed, falling back to text", "task_id", wm.TaskID, "err", cerr)
			}
		}
	}
	if raw == nil {
		raw, err = llm.CompleteJSON(ctx, system, user, summarySchema)
		if err != nil {
			return queue.DoneResult{}, err
		}
	}

	r.emitProgress(ctx, wm, 80, "解析模型输出")
	var doc summaryDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return queue.DoneResult{}, fmt.Errorf("decode summary: %w", err)
	}
	if len(doc.Chapters) == 0 {
		return queue.DoneResult{}, errors.New("summary has no chapters")
	}
	sort.SliceStable(doc.Chapters, func(i, j int) bool {
		return doc.Chapters[i].StartSec < doc.Chapters[j].StartSec
	})
	doc.SrcASRHash = wm.ASRHash
	doc.SrcCCHash = wm.CCHash

	out, err := json.Marshal(doc)
	if err != nil {
		return queue.DoneResult{}, err
	}
	tmpKey := blob.TmpAttemptPrefix(wm.TaskID, wm.Attempt) + "summary.json"
	hashHex, size, err := r.blob.PutBytesHashed(ctx, tmpKey, out, "application/json")
	if err != nil {
		return queue.DoneResult{}, fmt.Errorf("stage summary: %w", err)
	}
	r.emitProgress(ctx, wm, 90, fmt.Sprintf("已生成 %d 个导读章节", len(doc.Chapters)))
	r.emitLog(ctx, wm, "info", fmt.Sprintf("AI 导读生成完成：%d 个章节", len(doc.Chapters)))

	return queue.DoneResult{
		Summary: &queue.StagedBlob{TmpKey: tmpKey, SHA256: hashHex, Size: size},
	}, nil
}

func (r *Runner) buildSubtitlePrompt(ctx context.Context, ccHash, asrHash string) (string, error) {
	var b strings.Builder
	appendTrack := func(hashHex string) error {
		if hashHex == "" {
			return nil
		}
		raw, err := r.blob.GetBytes(ctx, blob.CASKey(hashHex))
		if err != nil {
			return fmt.Errorf("read subtitle blob %s: %w", hashHex, err)
		}
		var segs []subtitle.Segment
		if err := json.Unmarshal(raw, &segs); err != nil {
			return fmt.Errorf("decode subtitle blob %s: %w", hashHex, err)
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
	if err := appendTrack(ccHash); err != nil {
		return "", err
	}
	if err := appendTrack(asrHash); err != nil {
		return "", err
	}
	return b.String(), nil
}
