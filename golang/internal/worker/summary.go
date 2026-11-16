package worker

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"upseek/internal/blob"
	"upseek/internal/infer"
	"upseek/internal/queue"
	"upseek/internal/sprite"
	"upseek/internal/subtitle"
)

const maxSubtitlePromptRunes = 48_000

const summarySystemPrompt = `你是专业的中文视频结构化导读编辑。请结合给定的视频标题、创作者、简介、总时长以及带精确秒数的字幕（涵盖知识口播、技术教程、访谈、剧情或歌曲翻唱/MV 等类型），提炼准确的全文导读与章节时间轴。

必须严格只输出一个合法的 JSON 对象，禁止输出 Markdown 代码块或任何额外说明。JSON 结构与字段契约如下：
{
  "overall_summary": "80~220 字的全片核心内容概述（口播/教程写核心观点与脉络；歌曲/翻唱写曲风主题、歌词意境与演绎信息；严禁留空）",
  "chapters": [
    {
      "start_sec": 0,
      "end_sec": 61,
      "title": "简练准确的章节标题（4~18 字，严禁留空）",
      "summary": "该时间段的具体内容、论点或段落意境摘要（20~100 字，严禁留空）"
    }
  ]
}

硬性约束：
1. 顶层键名必须严格为 "overall_summary" 与 "chapters"；章节元素键名必须严格为 "start_sec"、"end_sec"、"title"、"summary"。
2. "start_sec" 与 "end_sec" 必须是数字类型且单位为【秒】，请直接采用字幕行前缀 [Ns-Ms | MM:SS] 中的秒数 N、M，绝对不要把分:秒（如 01:25）错写成小数 1.25 或 125。
3. 按内容自然划分 2~10 个按 start_sec 升序排列的章节（超短视频可为 1 个章节），满足 0 <= start_sec < end_sec <= 视频总时长；若开场存在无词前奏或画面引入，首章可从 0 秒起覆盖。
4. 严禁编造字幕、简介、封面与关键帧雪碧图画面之外的事实；"overall_summary" 及所有章节的 "title"、"summary" 均不得为空字符串。`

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
	r.emitLog(ctx, wm, "info", fmt.Sprintf("字幕素材 %d 字节，准备以流式协议请求摘要模型 %s", len(subs), spec.Model))

	user := buildSummaryUserPrompt(wm, subs)

	llm, err := infer.BuildLLM(spec.Driver, spec.Endpoint, spec.Credential, spec.Model)
	if err != nil {
		return queue.DoneResult{}, err
	}

	r.emitProgress(ctx, wm, 35, "请求摘要模型流式生成导读")
	r.emitLog(ctx, wm, "info", "开始流式生成 AI 导读章节")

	var lastEmit time.Time
	streamCtx := infer.WithStreamProgress(ctx, func(p infer.StreamProgress) {
		now := time.Now()
		if now.Sub(lastEmit) < 1200*time.Millisecond {
			return
		}
		lastEmit = now
		if p.ContentChars == 0 && p.ReasoningChars > 0 {
			pct := min(54, 36+p.ReasoningChars/150)
			r.emitProgress(ctx, wm, pct, fmt.Sprintf("模型思考中（%d 字）", p.ReasoningChars))
			return
		}
		if p.ContentChars > 0 {
			pct := min(78, 55+p.ContentChars/35)
			r.emitProgress(ctx, wm, pct, fmt.Sprintf("流式接收导读结果（%d 字）", p.ContentChars))
		}
	})

	var raw []byte
	if spec.Vision && r.blob != nil {
		if vl, ok := llm.(infer.VisionLLM); ok {
			raw, err = r.tryVisionSummary(ctx, streamCtx, wm, vl, user)
			if err != nil {
				return queue.DoneResult{}, err
			}
		}
	}
	if raw == nil {
		raw, err = llm.CompleteJSON(streamCtx, summarySystemPrompt, user, summarySchema)
		if err != nil {
			return queue.DoneResult{}, err
		}
	}

	r.emitProgress(ctx, wm, 82, "校验并解析导读结构")
	doc, err := parseAndValidateSummary(raw, wm.DurationSec)
	if err != nil {
		return queue.DoneResult{}, err
	}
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
	r.emitProgress(ctx, wm, 92, fmt.Sprintf("已生成 %d 个导读章节", len(doc.Chapters)))
	r.emitLog(ctx, wm, "info", fmt.Sprintf("AI 导读生成完成：%d 个章节", len(doc.Chapters)))

	return queue.DoneResult{
		Summary: &queue.StagedBlob{TmpKey: tmpKey, SHA256: hashHex, Size: size},
	}, nil
}

func buildSummaryUserPrompt(wm queue.WorkMessage, subs string) string {
	var b strings.Builder
	b.WriteString("标题：")
	b.WriteString(strings.TrimSpace(wm.Title))
	b.WriteByte('\n')
	if pt := strings.TrimSpace(wm.PartTitle); pt != "" && pt != strings.TrimSpace(wm.Title) {
		b.WriteString("分P：")
		b.WriteString(pt)
		b.WriteByte('\n')
	}
	if cn := strings.TrimSpace(wm.CreatorName); cn != "" {
		b.WriteString("创作者：")
		b.WriteString(cn)
		b.WriteByte('\n')
	}
	if desc := strings.TrimSpace(wm.Description); desc != "" {
		b.WriteString("简介：\n")
		b.WriteString(desc)
		b.WriteByte('\n')
	}
	if wm.DurationSec > 0 {
		b.WriteString(fmt.Sprintf("视频总时长：%d 秒（%02d:%02d）\n", wm.DurationSec, wm.DurationSec/60, wm.DurationSec%60))
	}
	b.WriteString("\n字幕时间轴（前缀格式为 [起始秒-结束秒 | 分:秒]）：\n")
	b.WriteString(subs)
	return b.String()
}

func (r *Runner) tryVisionSummary(
	ctx, streamCtx context.Context,
	wm queue.WorkMessage,
	vl infer.VisionLLM,
	basePrompt string,
) ([]byte, error) {
	sumCfg := sprite.SummaryConfig{
		MinIntervalSec: sprite.DefaultSummaryMinIntervalSec,
		Cols:           sprite.DefaultSummaryCols,
		Rows:           sprite.DefaultSummaryRows,
		MaxSheets:      sprite.DefaultSummaryMaxSheets,
	}
	if wm.SummarySprite != nil {
		if wm.SummarySprite.MinIntervalSec > 0 {
			sumCfg.MinIntervalSec = wm.SummarySprite.MinIntervalSec
		}
		if wm.SummarySprite.Cols > 0 {
			sumCfg.Cols = wm.SummarySprite.Cols
		}
		if wm.SummarySprite.Rows > 0 {
			sumCfg.Rows = wm.SummarySprite.Rows
		}
		sumCfg.MaxSheets = wm.SummarySprite.MaxSheets
	}

	if wm.SpriteHash != "" && sumCfg.MaxSheets > 0 {
		if packBytes, gerr := r.blob.GetBytes(ctx, blob.CASKey(wm.SpriteHash)); gerr == nil && len(packBytes) > 0 {
			sheets, berr := sprite.BuildContactSheets(packBytes, float64(wm.DurationSec), sumCfg)
			if berr != nil {
				slog.Warn("resample contact sheets failed, falling back to cover", "task_id", wm.TaskID, "err", berr)
			} else if len(sheets) > 0 {
				imgs := make([]string, len(sheets))
				for i, s := range sheets {
					imgs[i] = s.DataURI
				}
				promptWithGrid := appendContactSheetLegend(basePrompt, sheets)
				r.emitLog(ctx, wm, "info", fmt.Sprintf("附送 %d 张 %d×%d 画面雪碧图参与多模态导读", len(sheets), sumCfg.Cols, sumCfg.Rows))
				raw, cerr := vl.CompleteJSONWithImages(streamCtx, summarySystemPrompt, promptWithGrid, imgs, summarySchema)
				if cerr == nil {
					return raw, nil
				}
				if ctx.Err() == nil && isMultimodalRejected(cerr) {
					slog.Warn("multi-image contact sheet rejected, falling back to cover", "task_id", wm.TaskID, "sheets", len(sheets), "err", cerr)
					r.emitLog(ctx, wm, "warn", "网关未接受多图雪碧图输入，自动回退单张封面重试")
				} else {
					return nil, cerr
				}
			}
		} else if gerr != nil {
			slog.Warn("read sprite pack for vision summary failed, falling back to cover", "task_id", wm.TaskID, "err", gerr)
		}
	}

	if wm.CoverHash != "" {
		if coverBytes, cerr := r.blob.GetBytes(ctx, blob.CASKey(wm.CoverHash)); cerr == nil && len(coverBytes) > 0 {
			dataURI := "data:image/webp;base64," + base64.StdEncoding.EncodeToString(coverBytes)
			raw, verr := vl.CompleteJSONWithImage(streamCtx, summarySystemPrompt, basePrompt, dataURI, summarySchema)
			if verr == nil {
				return raw, nil
			}
			if ctx.Err() == nil && isMultimodalRejected(verr) {
				slog.Warn("vision cover summary rejected, falling back to text-only", "task_id", wm.TaskID, "err", verr)
				r.emitLog(ctx, wm, "warn", "模型未接受图像输入，自动回退纯文本流式生成")
				return nil, nil
			}
			return nil, verr
		} else if cerr != nil {
			slog.Warn("read cover blob for vision summary failed, falling back to text", "task_id", wm.TaskID, "err", cerr)
		}
	}
	return nil, nil
}

func isMultimodalRejected(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "llm: 400") || strings.Contains(msg, "llm: 413") || strings.Contains(msg, "llm: 422")
}

func appendContactSheetLegend(basePrompt string, sheets []sprite.ContactSheet) string {
	var b strings.Builder
	b.WriteString(basePrompt)
	b.WriteString("\n\n附视频关键帧雪碧图（每格按左→右、上→下时序排列，左下角已印有精确秒数）：\n")
	for i, s := range sheets {
		b.WriteString(fmt.Sprintf("- 第 %d 张（%d×%d）：", i+1, s.Cols, s.Rows))
		for j, ts := range s.Timestamps {
			if j > 0 {
				b.WriteString(", ")
			}
			sec := int(math.Round(ts))
			b.WriteString(fmt.Sprintf("%ds(%02d:%02d)", sec, sec/60, sec%60))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func parseAndValidateSummary(raw []byte, durationSec int) (summaryDoc, error) {
	var doc summaryDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return summaryDoc{}, fmt.Errorf("decode summary: %w", err)
	}
	doc.OverallSummary = strings.TrimSpace(doc.OverallSummary)
	if doc.OverallSummary == "" {
		return summaryDoc{}, errors.New("invalid summary: overall_summary is empty")
	}
	if len(doc.Chapters) == 0 {
		return summaryDoc{}, errors.New("invalid summary: chapters is empty")
	}

	for i := range doc.Chapters {
		ch := &doc.Chapters[i]
		ch.Title = strings.TrimSpace(ch.Title)
		ch.Summary = strings.TrimSpace(ch.Summary)
		if ch.Title == "" {
			return summaryDoc{}, fmt.Errorf("invalid summary: chapter %d title is empty", i+1)
		}
		if ch.Summary == "" {
			return summaryDoc{}, fmt.Errorf("invalid summary: chapter %d summary is empty", i+1)
		}
		if math.IsNaN(ch.StartSec) || math.IsInf(ch.StartSec, 0) || math.IsNaN(ch.EndSec) || math.IsInf(ch.EndSec, 0) {
			return summaryDoc{}, fmt.Errorf("invalid summary: chapter %d has non-finite timestamp", i+1)
		}
		if ch.StartSec < 0 {
			ch.StartSec = 0
		}
	}

	sort.SliceStable(doc.Chapters, func(i, j int) bool {
		if doc.Chapters[i].StartSec != doc.Chapters[j].StartSec {
			return doc.Chapters[i].StartSec < doc.Chapters[j].StartSec
		}
		return doc.Chapters[i].EndSec < doc.Chapters[j].EndSec
	})

	maxDur := float64(durationSec)
	for i := range doc.Chapters {
		ch := &doc.Chapters[i]
		if maxDur > 0 && ch.StartSec >= maxDur {
			return summaryDoc{}, fmt.Errorf("invalid summary: chapter %d start_sec %.1f >= duration %.1f", i+1, ch.StartSec, maxDur)
		}
		if maxDur > 0 && ch.EndSec > maxDur {
			ch.EndSec = maxDur
		}
		if ch.EndSec <= ch.StartSec {
			if i+1 < len(doc.Chapters) && doc.Chapters[i+1].StartSec > ch.StartSec {
				ch.EndSec = doc.Chapters[i+1].StartSec
			} else if maxDur > ch.StartSec {
				ch.EndSec = maxDur
			}
		}
		if ch.EndSec <= ch.StartSec {
			return summaryDoc{}, fmt.Errorf("invalid summary: chapter %d has invalid range [%.1f, %.1f]", i+1, ch.StartSec, ch.EndSec)
		}
	}

	if len(doc.Chapters) > 1 && doc.Chapters[0].StartSec == doc.Chapters[len(doc.Chapters)-1].StartSec {
		return summaryDoc{}, errors.New("invalid summary: all chapters collapsed to the same start_sec")
	}

	return doc, nil
}

func (r *Runner) buildSubtitlePrompt(ctx context.Context, ccHash, asrHash string) (string, error) {
	hasBoth := ccHash != "" && asrHash != ""
	perTrackRuneBudget := maxSubtitlePromptRunes
	if hasBoth {
		perTrackRuneBudget = maxSubtitlePromptRunes / 2
	}

	var b strings.Builder
	appendTrack := func(header, hashHex string) error {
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
		var trackBuf strings.Builder
		usedRunes := 0
		truncated := false
		for _, s := range segs {
			text := strings.TrimSpace(s.Text)
			if text == "" {
				continue
			}
			startSec := max(0, s.StartMs/1000)
			endSec := max(startSec, (s.EndMs+999)/1000)
			var line string
			if s.Spk != "" {
				line = fmt.Sprintf("[%ds-%ds | %02d:%02d] (%s) %s\n", startSec, endSec, startSec/60, startSec%60, s.Spk, text)
			} else {
				line = fmt.Sprintf("[%ds-%ds | %02d:%02d] %s\n", startSec, endSec, startSec/60, startSec%60, text)
			}
			lineRunes := utf8.RuneCountInString(line)
			if usedRunes+lineRunes > perTrackRuneBudget {
				truncated = true
				break
			}
			trackBuf.WriteString(line)
			usedRunes += lineRunes
		}
		if trackBuf.Len() == 0 {
			return nil
		}
		if header != "" {
			b.WriteString(header)
			b.WriteByte('\n')
		}
		b.WriteString(trackBuf.String())
		if truncated {
			b.WriteString("（后续超长字幕已按上下文上限截断）\n")
		}
		return nil
	}

	ccHeader := ""
	asrHeader := ""
	if hasBoth {
		ccHeader = "=== 原生 CC 字幕 ==="
		asrHeader = "=== ASR 语音识别字幕 ==="
	}
	if err := appendTrack(ccHeader, ccHash); err != nil {
		return "", err
	}
	if err := appendTrack(asrHeader, asrHash); err != nil {
		return "", err
	}
	return b.String(), nil
}
