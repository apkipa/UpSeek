package worker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"upseek/internal/infer"
	"upseek/internal/queue"
	"upseek/internal/sprite"
	"upseek/internal/subtitle"
)

const (
	maxSubtitlePromptRunes       = 64_000
	maxSummaryRepairRounds       = 1
	maxChapterBoundaryOverlapSec = 10.0
	maxRepairRawRunes            = 16_000
)

const summarySystemPrompt = `你是资深中文视频内容编辑，负责为归档视频撰写高信息密度的「全文导读」与「章节目录（时间轴导航）」，帮助读者快速把握全片脉络并点击跳转到任意关键段落。

请综合视频标题、创作者、简介、总时长、（若提供）带时间码的字幕轨，以及（若提供）按时序排列的视频关键帧宫格图进行理解，并严格只输出一个合法 JSON 对象（禁止输出 Markdown 代码块或任何额外解释）：
{
  "overall_summary": "1~3 段精炼导读（视视频体量约 60~260 字）：点明视频体裁、核心主题/论点或演出内容、关键结论与整体看点；严禁空洞套话与留空",
  "chapters": [
    {
      "start": "00:00",
      "end": "02:02",
      "title": "直指该段核心内容的章节标题（4~20 字，严禁留空）",
      "summary": "该段的关键信息、核心论点、实操步骤或曲目舞台表现（1~3 句干货，严禁留空）"
    }
  ]
}

章节划分与撰写准则：
1. 按内容体裁自适应切章（不设固定章数上限，以「真实内容边界」为准）：
   - 演唱会 / 歌回 / 杂谈录播 / 多环节节目：按「每首独立曲目、每段独立 MC 串场互动、开场/安可/谢幕」逐一切分，有多少个独立曲目或环节就切多少章，严禁把多首不同歌曲强行合并成“串烧段落”。能从报幕、简介、画面文字或明确副歌确认曲名时直接标出《曲名》；无法确认歌名时客观概括曲风与舞台表现，切勿硬猜曲名。
   - 知识科普 / 技术教程 / 访谈 / 评测：按核心议题、论点转折、演示步骤或问答模块切分；标题直给具体主题或结论（避免“第一部分”“继续讲解”等无信息量标题），摘要写清具体讲了什么结论、方法或对比结果。
   - 单曲 MV / 翻唱单曲 / 1~3 分钟短片或预告 PV：保持克制，按大的叙事、制作信息或核心情报模块划分为 1~4 章即可（单首歌曲除非存在独立剧情转折或长间奏制作名单，不必把每段主副歌拆成七八个碎章；除不足 30 秒的超短视频外，单章时长原则上不少于 20 秒，避免十几秒一章的碎片化切分）。
2. 时间码规范（"MM:SS" / "HH:MM:SS"）：
   - 章节元素键名为 "start"、"end"、"title"、"summary"，其中 "start" 与 "end" 为字符串时间码（视频不足 1 小时用 "MM:SS"，满 1 小时用 "HH:MM:SS"），直接取用字幕前缀 [起始-结束] 或关键帧下方独立黑条印制的时间码。
   - 各章节按时间严格升序排列、首尾顺畅衔接，覆盖 00:00 至视频总时长（片头若有无词前奏或画面开场，首章从 "00:00" 起覆盖）。
   - 章节 "summary" 正文请聚焦内容、结论或舞台表现本身，避免在句中琐碎罗列大量具体秒数或时间点（确需点明关键时刻时统一用 MM:SS 格式，切勿写“727秒后”之类纯秒数）。
3. 字幕甄别与 ASR 抗噪（极重要）：
   - 若字幕标注为「ASR 自动语音识别」，其中（尤其歌唱歌词、外语/中日混杂、专有名词）可能含有同音错别字或音译乱码。
   - 请结合标题、简介与视频画面内嵌文字（如字幕卡、PPT 标题、Staff 名单）自动纠正明显的同音误识；对语义明显不通的谐音错词或拟声乱码，只提炼可确认的段落大意，严禁将讲不通的错别字词原样摘抄或加引号塞入导读。
   - 导读重在提炼信息增量与导航价值，避免逐句复述口水话或把整段歌词改写成散文流水账。
4. 多模态画面融合：
   - 若附有关键帧宫格图（每格下方独立黑条印有时间码），请结合画面识别无台词段落（前奏/间奏/实操演示）、场景或 PPT 翻页节点以及画面内嵌文字信息；行文中请直接描述视频内容本身，严禁出现“雪碧图”“宫格图”“第几格”等字眼。
5. 事实边界：严禁捏造标题、简介、字幕与视频画面中均未出现的外部信息；"overall_summary" 及每个章节的 "title"、"summary" 均不得为空。`

var summarySchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"overall_summary": map[string]any{"type": "string"},
		"chapters": map[string]any{
			"type": "array",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"start":   map[string]any{"type": "string"},
					"end":     map[string]any{"type": "string"},
					"title":   map[string]any{"type": "string"},
					"summary": map[string]any{"type": "string"},
				},
				"required": []string{"start", "end", "title", "summary"},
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
	SrcASRKey      string           `json:"src_asr_key"`
	SrcCCKey       string           `json:"src_cc_key"`
	SrcSpriteKey   string           `json:"src_sprite_key,omitempty"`
}

func formatPromptTimecode(sec int, useHours bool) string {
	if sec < 0 {
		sec = 0
	}
	if useHours || sec >= 3600 {
		return fmt.Sprintf("%02d:%02d:%02d", sec/3600, (sec%3600)/60, sec%60)
	}
	return fmt.Sprintf("%02d:%02d", sec/60, sec%60)
}

func resolveSummarySpriteConfig(cfg *queue.SummarySpriteSpec) sprite.SummaryConfig {
	sumCfg := sprite.SummaryConfig{
		MinIntervalSec: sprite.DefaultSummaryMinIntervalSec,
		Cols:           sprite.DefaultSummaryCols,
		Rows:           sprite.DefaultSummaryRows,
		MaxSheets:      sprite.DefaultSummaryMaxSheets,
	}
	if cfg != nil {
		if cfg.MinIntervalSec > 0 {
			sumCfg.MinIntervalSec = cfg.MinIntervalSec
		}
		if cfg.Cols > 0 {
			sumCfg.Cols = cfg.Cols
		}
		if cfg.Rows > 0 {
			sumCfg.Rows = cfg.Rows
		}
		sumCfg.MaxSheets = cfg.MaxSheets
	}
	return sumCfg
}

func (r *Runner) runSummary(ctx context.Context, wm queue.WorkMessage) (queue.DoneResult, error) {
	if wm.ModelSpec == nil {
		return queue.DoneResult{}, errors.New("SUMMARY missing model_spec")
	}
	spec := wm.ModelSpec
	sumCfg := resolveSummarySpriteConfig(wm.SummarySprite)
	canVisionSprite := spec.Vision && r.blob != nil && wm.SpriteKey != "" && sumCfg.MaxSheets > 0

	r.emitProgress(ctx, wm, 10, "读取字幕与画面素材")
	var subs string
	if wm.CCKey != "" || wm.ASRKey != "" {
		var err error
		subs, err = r.buildSubtitlePrompt(ctx, wm.CCKey, wm.ASRKey, wm.DurationSec)
		if err != nil {
			return queue.DoneResult{}, err
		}
	}
	subs = strings.TrimSpace(subs)
	visionOnly := subs == ""
	if visionOnly && !canVisionSprite {
		r.emitProgress(ctx, wm, 95, "无可用字幕与视觉雪碧图，按空导读收尾")
		r.emitLog(ctx, wm, "info", "双轨字幕皆为空，且当前未启用支持雪碧图的视觉导读模型，跳过 AI 导读生成并按 EMPTY 收尾")
		return queue.DoneResult{}, nil
	}
	if wm.Out.Summary == "" {
		return queue.DoneResult{}, errors.New("SUMMARY missing pre-allocated out.summary key")
	}
	if visionOnly {
		r.emitLog(ctx, wm, "info", fmt.Sprintf("无可用字幕，将基于雪碧图关键帧以纯视觉模式请求摘要模型 %s", spec.Model))
	} else {
		r.emitLog(ctx, wm, "info", fmt.Sprintf("字幕素材 %d 字节，准备以流式协议请求摘要模型 %s", len(subs), spec.Model))
	}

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

	doc, usedSprite, err := r.executeSummaryWithLLM(ctx, streamCtx, wm, spec, llm, user, sumCfg, visionOnly)
	if err != nil {
		return queue.DoneResult{}, err
	}
	doc.SrcASRKey = wm.ASRKey
	doc.SrcCCKey = wm.CCKey
	if usedSprite {
		doc.SrcSpriteKey = wm.SpriteKey
	}

	out, err := json.Marshal(doc)
	if err != nil {
		return queue.DoneResult{}, err
	}
	if err := r.blob.PutBytes(ctx, wm.Out.Summary, out, "application/json"); err != nil {
		return queue.DoneResult{}, fmt.Errorf("write summary: %w", err)
	}
	r.emitProgress(ctx, wm, 92, fmt.Sprintf("已生成 %d 个导读章节", len(doc.Chapters)))
	r.emitLog(ctx, wm, "info", fmt.Sprintf("AI 导读生成完成：%d 个章节", len(doc.Chapters)))

	return queue.DoneResult{
		SummaryKey: wm.Out.Summary,
	}, nil
}

func (r *Runner) executeSummaryWithLLM(
	ctx, streamCtx context.Context,
	wm queue.WorkMessage,
	spec *queue.ModelSpec,
	llm infer.LLMClient,
	user string,
	sumCfg sprite.SummaryConfig,
	visionOnly bool,
) (summaryDoc, bool, error) {
	initialCall := func() ([]byte, bool, error) {
		if spec.Vision && r.blob != nil {
			vl, ok := llm.(infer.VisionLLM)
			if !ok {
				if visionOnly {
					return nil, false, errors.New("vision-only summary requires a VisionLLM driver")
				}
			} else {
				raw, usedSprite, err := r.tryVisionSummary(ctx, streamCtx, wm, vl, user, sumCfg, visionOnly)
				if err != nil {
					return nil, usedSprite, err
				}
				if raw != nil {
					return raw, usedSprite, nil
				}
			}
		}
		if visionOnly {
			return nil, false, errors.New("vision-only summary requires contact sheets and cannot fall back to text-only")
		}
		raw, err := llm.CompleteJSON(streamCtx, summarySystemPrompt, user, summarySchema)
		return raw, false, err
	}
	return r.generateAndValidateSummary(ctx, streamCtx, wm, llm, initialCall)
}

func (r *Runner) generateAndValidateSummary(
	ctx, streamCtx context.Context,
	wm queue.WorkMessage,
	llm infer.LLMClient,
	initialCall func() ([]byte, bool, error),
) (summaryDoc, bool, error) {
	raw, usedSprite, err := initialCall()
	var (
		lastRaw string
		lastErr error
	)
	if err == nil {
		r.emitProgress(ctx, wm, 82, "校验并解析导读结构")
		doc, valErr := parseAndValidateSummary(raw, wm.DurationSec)
		if valErr == nil {
			return doc, usedSprite, nil
		}
		lastRaw = string(raw)
		lastErr = valErr
	} else {
		var extractErr *infer.JSONExtractError
		if errors.As(err, &extractErr) && strings.TrimSpace(extractErr.Raw) != "" {
			lastRaw = extractErr.Raw
			lastErr = err
		} else {
			return summaryDoc{}, usedSprite, err
		}
	}

	for round := 1; round <= maxSummaryRepairRounds; round++ {
		if ctx.Err() != nil {
			return summaryDoc{}, usedSprite, ctx.Err()
		}
		slog.Warn("summary validation failed, attempting bounded self-repair",
			"task_id", wm.TaskID, "round", round, "max_rounds", maxSummaryRepairRounds, "err", lastErr)
		r.emitProgress(ctx, wm, 85, fmt.Sprintf("导读结构校验未通过，正在进行第 %d 次自动修复", round))
		r.emitLog(ctx, wm, "warn", fmt.Sprintf("导读结构校验未通过（%v），触发第 %d/%d 次修复请求", lastErr, round, maxSummaryRepairRounds))

		repairPrompt := buildSummaryRepairPrompt(wm, lastRaw, lastErr)
		repairedRaw, repErr := llm.CompleteJSON(streamCtx, summarySystemPrompt, repairPrompt, summarySchema)
		if repErr != nil {
			var extractErr *infer.JSONExtractError
			if errors.As(repErr, &extractErr) && strings.TrimSpace(extractErr.Raw) != "" {
				lastRaw = extractErr.Raw
				lastErr = repErr
				continue
			}
			return summaryDoc{}, usedSprite, fmt.Errorf("summary repair round %d: %w", round, repErr)
		}

		doc, valErr := parseAndValidateSummary(repairedRaw, wm.DurationSec)
		if valErr == nil {
			r.emitLog(ctx, wm, "info", fmt.Sprintf("导读第 %d 次自动修复校验通过（%d 个章节）", round, len(doc.Chapters)))
			return doc, usedSprite, nil
		}
		lastRaw = string(repairedRaw)
		lastErr = valErr
	}

	return summaryDoc{}, usedSprite, fmt.Errorf("summary validation failed after %d repair round(s): %w", maxSummaryRepairRounds, lastErr)
}

func buildSummaryUserPrompt(wm queue.WorkMessage, subs string) string {
	useHours := wm.DurationSec >= 3600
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
		b.WriteString(fmt.Sprintf("视频总时长：%s\n", formatPromptTimecode(wm.DurationSec, useHours)))
	}
	if subs != "" {
		b.WriteString("\n字幕时间轴（前缀格式为 [起始时间-结束时间]）：\n")
		b.WriteString(subs)
	} else {
		b.WriteString("\n说明：本视频没有可用语音或字幕轨（纯画面 / 动画 / 音乐 / 实操演示类视频）。请严格依据下方附送的按时序排列的视频关键帧宫格图与画面内嵌文字理解全片内容并划分章节，时间码直接取用关键帧下方黑条印制的时间码；严禁脱离画面凭标题臆造细节。\n")
	}
	return b.String()
}

func buildSummaryRepairPrompt(wm queue.WorkMessage, prevRaw string, valErr error) string {
	useHours := wm.DurationSec >= 3600
	var b strings.Builder
	b.WriteString("你上一次输出的导读结果未通过格式与时间轴校验，请在不捏造新事实的前提下修正并重新输出一个严格合法的 JSON 对象。\n\n")
	b.WriteString("视频信息：\n")
	b.WriteString("- 标题：")
	b.WriteString(strings.TrimSpace(wm.Title))
	b.WriteByte('\n')
	if wm.DurationSec > 0 {
		b.WriteString(fmt.Sprintf("- 视频总时长：%s（%d 秒）\n", formatPromptTimecode(wm.DurationSec, useHours), wm.DurationSec))
	}
	b.WriteString("\n校验失败原因：\n")
	b.WriteString(valErr.Error())
	b.WriteString("\n\n修正要求：\n")
	b.WriteString("1. 只输出一个合法 JSON 对象（禁止 Markdown 代码块或任何额外解释），包含非空 overall_summary 与非空 chapters 数组。\n")
	b.WriteString("2. 每个章节的 title、summary 均不得为空；start、end 使用合法的 MM:SS 或 HH:MM:SS 时间码，且满足 00:00 <= start < end <= 视频总时长。\n")
	b.WriteString("3. 所有章节按 start 严格升序排列，不得出现相同起点、区间嵌套吞并或超过 10 秒的重叠。\n")
	b.WriteString("\n你上一次的原始输出如下（请基于此修正）：\n")
	b.WriteString(truncateRunes(strings.TrimSpace(prevRaw), maxRepairRawRunes))
	return b.String()
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	var b strings.Builder
	count := 0
	for _, r := range s {
		if count >= maxRunes {
			break
		}
		b.WriteRune(r)
		count++
	}
	b.WriteString("\n…（已截断）")
	return b.String()
}

func (r *Runner) tryVisionSummary(
	ctx, streamCtx context.Context,
	wm queue.WorkMessage,
	vl infer.VisionLLM,
	basePrompt string,
	sumCfg sprite.SummaryConfig,
	visionOnly bool,
) ([]byte, bool, error) {
	if wm.SpriteKey != "" && sumCfg.MaxSheets > 0 {
		packBytes, gerr := r.blob.GetBytes(ctx, wm.SpriteKey)
		if gerr != nil || len(packBytes) == 0 {
			if visionOnly {
				if gerr != nil {
					return nil, false, fmt.Errorf("vision-only summary: read sprite pack %s: %w", wm.SpriteKey, gerr)
				}
				return nil, false, fmt.Errorf("vision-only summary: sprite pack %s is empty", wm.SpriteKey)
			}
			if gerr != nil {
				slog.Warn("read sprite pack for vision summary failed, falling back to cover", "task_id", wm.TaskID, "err", gerr)
			}
		} else {
			sheets, berr := sprite.BuildContactSheets(packBytes, float64(wm.DurationSec), sumCfg)
			if berr != nil || len(sheets) == 0 {
				if visionOnly {
					if berr != nil {
						return nil, false, fmt.Errorf("vision-only summary: build contact sheets: %w", berr)
					}
					return nil, false, errors.New("vision-only summary: no contact sheets built from sprite pack")
				}
				if berr != nil {
					slog.Warn("resample contact sheets failed, falling back to cover", "task_id", wm.TaskID, "err", berr)
				}
			} else {
				imgs := make([]string, len(sheets))
				for i, s := range sheets {
					imgs[i] = s.DataURI
				}
				promptWithGrid := appendContactSheetLegend(basePrompt, sheets, wm.DurationSec)
				r.emitLog(ctx, wm, "info", fmt.Sprintf("附送 %d 张 %d×%d 画面雪碧图参与多模态导读", len(sheets), sumCfg.Cols, sumCfg.Rows))
				raw, cerr := vl.CompleteJSONWithImages(streamCtx, summarySystemPrompt, promptWithGrid, imgs, summarySchema)
				if cerr == nil {
					return raw, true, nil
				}
				if ctx.Err() == nil && isMultimodalRejected(cerr) {
					if visionOnly {
						return nil, false, fmt.Errorf("vision-only summary rejected by model gateway: %w", cerr)
					}
					slog.Warn("multi-image contact sheet rejected, falling back to cover", "task_id", wm.TaskID, "sheets", len(sheets), "err", cerr)
					r.emitLog(ctx, wm, "warn", "网关未接受多图雪碧图输入，自动回退单张封面重试")
				} else {
					return nil, true, cerr
				}
			}
		}
	}

	if visionOnly {
		return nil, false, errors.New("vision-only summary: sprite contact sheets unavailable")
	}

	if wm.CoverKey != "" {
		if coverBytes, cerr := r.blob.GetBytes(ctx, wm.CoverKey); cerr == nil && len(coverBytes) > 0 {
			dataURI := "data:image/webp;base64," + base64.StdEncoding.EncodeToString(coverBytes)
			raw, verr := vl.CompleteJSONWithImage(streamCtx, summarySystemPrompt, basePrompt, dataURI, summarySchema)
			if verr == nil {
				return raw, false, nil
			}
			if ctx.Err() == nil && isMultimodalRejected(verr) {
				slog.Warn("vision cover summary rejected, falling back to text-only", "task_id", wm.TaskID, "err", verr)
				r.emitLog(ctx, wm, "warn", "模型未接受图像输入，自动回退纯文本流式生成")
				return nil, false, nil
			}
			return nil, false, verr
		} else if cerr != nil {
			slog.Warn("read cover object for vision summary failed, falling back to text", "task_id", wm.TaskID, "err", cerr)
		}
	}
	return nil, false, nil
}

func isMultimodalRejected(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "llm: 400") || strings.Contains(msg, "llm: 413") || strings.Contains(msg, "llm: 422")
}

func appendContactSheetLegend(basePrompt string, sheets []sprite.ContactSheet, durationSec int) string {
	useHours := durationSec >= 3600
	var b strings.Builder
	b.WriteString(basePrompt)
	b.WriteString("\n\n附视频关键帧宫格图（每格按左→右、上→下时序排列，每格画面正下方独立黑条已印有对应时间码）：\n")
	for i, s := range sheets {
		b.WriteString(fmt.Sprintf("- 第 %d 张（%d×%d）：", i+1, s.Cols, s.Rows))
		for j, ts := range s.Timestamps {
			if j > 0 {
				b.WriteString(", ")
			}
			sec := int(math.Round(ts))
			b.WriteString(formatPromptTimecode(sec, useHours))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

type rawSummaryChapter struct {
	Start    json.RawMessage `json:"start"`
	End      json.RawMessage `json:"end"`
	StartSec json.RawMessage `json:"start_sec"`
	EndSec   json.RawMessage `json:"end_sec"`
	Title    string          `json:"title"`
	Summary  string          `json:"summary"`
}

type rawSummaryDoc struct {
	OverallSummary string              `json:"overall_summary"`
	Chapters       []rawSummaryChapter `json:"chapters"`
}

// parseFlexibleTimestamp parses "MM:SS", "HH:MM:SS" (including MM >= 60),
// "125s", or a JSON number into finite seconds.
func parseFlexibleTimestamp(raw json.RawMessage) (float64, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false, nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return 0, false, err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, false, nil
		}
		if strings.Contains(s, ":") {
			parts := strings.Split(s, ":")
			switch len(parts) {
			case 2:
				mm, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
				ss, err2 := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
				if err1 != nil || err2 != nil || mm < 0 || ss < 0 || ss >= 60 || math.IsNaN(ss) || math.IsInf(ss, 0) {
					return 0, false, fmt.Errorf("invalid MM:SS timecode %q", s)
				}
				return float64(mm)*60 + ss, true, nil
			case 3:
				hh, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
				mm, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
				ss, err3 := strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
				if err1 != nil || err2 != nil || err3 != nil || hh < 0 || mm < 0 || mm >= 60 || ss < 0 || ss >= 60 || math.IsNaN(ss) || math.IsInf(ss, 0) {
					return 0, false, fmt.Errorf("invalid HH:MM:SS timecode %q", s)
				}
				return float64(hh)*3600 + float64(mm)*60 + ss, true, nil
			default:
				return 0, false, fmt.Errorf("invalid timecode %q", s)
			}
		}
		numStr := strings.TrimRight(s, "sS秒 ")
		v, err := strconv.ParseFloat(numStr, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return 0, false, fmt.Errorf("invalid timestamp %q", s)
		}
		return v, true, nil
	}

	var v float64
	if err := json.Unmarshal(trimmed, &v); err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false, fmt.Errorf("invalid numeric timestamp %s", string(trimmed))
	}
	return v, true, nil
}

func resolveChapterBound(primary, legacy json.RawMessage) (float64, bool, error) {
	v, ok, err := parseFlexibleTimestamp(primary)
	if err != nil || ok {
		return v, ok, err
	}
	return parseFlexibleTimestamp(legacy)
}

func parseAndValidateSummary(raw []byte, durationSec int) (summaryDoc, error) {
	var rawDoc rawSummaryDoc
	if err := json.Unmarshal(raw, &rawDoc); err != nil {
		return summaryDoc{}, fmt.Errorf("decode summary: %w", err)
	}
	overall := strings.TrimSpace(rawDoc.OverallSummary)
	if overall == "" {
		return summaryDoc{}, errors.New("invalid summary: overall_summary is empty")
	}
	if len(rawDoc.Chapters) == 0 {
		return summaryDoc{}, errors.New("invalid summary: chapters is empty")
	}

	doc := summaryDoc{
		OverallSummary: overall,
		Chapters:       make([]summaryChapter, len(rawDoc.Chapters)),
	}
	for i, rc := range rawDoc.Chapters {
		title := strings.TrimSpace(rc.Title)
		summary := strings.TrimSpace(rc.Summary)
		if title == "" {
			return summaryDoc{}, fmt.Errorf("invalid summary: chapter %d title is empty", i+1)
		}
		if summary == "" {
			return summaryDoc{}, fmt.Errorf("invalid summary: chapter %d summary is empty", i+1)
		}
		startSec, hasStart, err := resolveChapterBound(rc.Start, rc.StartSec)
		if err != nil {
			return summaryDoc{}, fmt.Errorf("invalid summary: chapter %d start: %w", i+1, err)
		}
		if !hasStart {
			return summaryDoc{}, fmt.Errorf("invalid summary: chapter %d missing start timestamp", i+1)
		}
		endSec, _, err := resolveChapterBound(rc.End, rc.EndSec)
		if err != nil {
			return summaryDoc{}, fmt.Errorf("invalid summary: chapter %d end: %w", i+1, err)
		}
		if startSec < 0 {
			startSec = 0
		}
		doc.Chapters[i] = summaryChapter{
			StartSec: math.Round(startSec*100) / 100,
			EndSec:   math.Round(endSec*100) / 100,
			Title:    title,
			Summary:  summary,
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

	for i := 0; i+1 < len(doc.Chapters); i++ {
		cur := &doc.Chapters[i]
		next := &doc.Chapters[i+1]
		if cur.StartSec == next.StartSec {
			return summaryDoc{}, fmt.Errorf("invalid summary: chapters %d and %d share start_sec %.1f", i+1, i+2, cur.StartSec)
		}
		if cur.EndSec >= next.EndSec {
			return summaryDoc{}, fmt.Errorf(
				"invalid summary: chapter %d [%.1f, %.1f] overlaps/contains chapter %d [%.1f, %.1f]",
				i+1, cur.StartSec, cur.EndSec, i+2, next.StartSec, next.EndSec,
			)
		}
		if cur.EndSec > next.StartSec {
			overlap := cur.EndSec - next.StartSec
			if overlap <= maxChapterBoundaryOverlapSec {
				cur.EndSec = next.StartSec
			} else {
				return summaryDoc{}, fmt.Errorf(
					"invalid summary: chapter %d [%.1f, %.1f] overlaps chapter %d [%.1f, %.1f] by %.1fs",
					i+1, cur.StartSec, cur.EndSec, i+2, next.StartSec, next.EndSec, overlap,
				)
			}
		}
	}

	return doc, nil
}

func (r *Runner) buildSubtitlePrompt(ctx context.Context, ccKey, asrKey string, durationSec int) (string, error) {
	hasBoth := ccKey != "" && asrKey != ""
	useHours := durationSec >= 3600
	perTrackRuneBudget := maxSubtitlePromptRunes
	if hasBoth {
		perTrackRuneBudget = maxSubtitlePromptRunes / 2
	}

	var b strings.Builder
	appendTrack := func(header, subKey string) error {
		if subKey == "" {
			return nil
		}
		raw, err := r.blob.GetBytes(ctx, subKey)
		if err != nil {
			return fmt.Errorf("read subtitle object %s: %w", subKey, err)
		}
		var segs []subtitle.Segment
		if err := json.Unmarshal(raw, &segs); err != nil {
			return fmt.Errorf("decode subtitle object %s: %w", subKey, err)
		}

		lines := make([]string, 0, len(segs))
		totalRunes := 0
		for _, s := range segs {
			text := strings.TrimSpace(s.Text)
			if text == "" {
				continue
			}
			startSec := int(max(0, s.StartMs/1000))
			endSec := int(max(int64(startSec), (s.EndMs+999)/1000))
			prefix := fmt.Sprintf("[%s-%s]", formatPromptTimecode(startSec, useHours), formatPromptTimecode(endSec, useHours))
			var line string
			if s.Spk != "" {
				line = fmt.Sprintf("%s (%s) %s\n", prefix, s.Spk, text)
			} else {
				line = fmt.Sprintf("%s %s\n", prefix, text)
			}
			lines = append(lines, line)
			totalRunes += utf8.RuneCountInString(line)
		}
		if len(lines) == 0 {
			return nil
		}

		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(header)
		b.WriteByte('\n')

		if totalRunes <= perTrackRuneBudget {
			for _, line := range lines {
				b.WriteString(line)
			}
			return nil
		}

		// Multi-hour transcript exceeds rune budget: stride-sample evenly across
		// the full timeline instead of chopping off the back half of the video.
		stride := max(2, int(math.Ceil(float64(totalRunes)/float64(perTrackRuneBudget))))
		usedRunes := 0
		for i := 0; i < len(lines); i += stride {
			rc := utf8.RuneCountInString(lines[i])
			if usedRunes+rc > perTrackRuneBudget {
				break
			}
			b.WriteString(lines[i])
			usedRunes += rc
		}
		if lastIdx := len(lines) - 1; lastIdx%stride != 0 {
			rc := utf8.RuneCountInString(lines[lastIdx])
			if usedRunes+rc <= perTrackRuneBudget+256 {
				b.WriteString(lines[lastIdx])
			}
		}
		b.WriteString("（注：超长字幕已按全片时间轴均匀抽样保留首尾覆盖）\n")
		return nil
	}

	const (
		ccHeader  = "=== 原生 CC 字幕（源站字幕轨，准确度高） ==="
		asrHeader = "=== ASR 自动语音识别字幕（可能含同音错别字或歌声/外语误识，请结合标题、简介与画面文字甄别，勿照搬不通顺错词） ==="
	)
	if err := appendTrack(ccHeader, ccKey); err != nil {
		return "", err
	}
	if err := appendTrack(asrHeader, asrKey); err != nil {
		return "", err
	}
	return b.String(), nil
}
