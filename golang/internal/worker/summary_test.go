package worker

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"upseek/internal/infer"
	"upseek/internal/queue"
	"upseek/internal/retry"
	"upseek/internal/sprite"
)

func TestParseAndValidateSummaryRejectsEmptyShellsAndNormalizesRanges(t *testing.T) {
	// Exact failure mode previously observed when LLM ignored json_schema without prompt contract:
	// empty overall_summary, empty chapter summaries, and all-zero timestamps.
	emptyShell := []byte(`{
		"overall_summary": "",
		"chapters": [
			{"start_sec": 0, "end_sec": 0, "title": "前奏/封面", "summary": ""},
			{"start_sec": 0, "end_sec": 0, "title": "主歌1", "summary": ""}
		]
	}`)
	if _, err := parseAndValidateSummary(emptyShell, 315); err == nil {
		t.Fatal("expected empty shell summary to fail validation")
	}

	collapsedZeros := []byte(`{
		"overall_summary": "一段有效概述",
		"chapters": [
			{"start": "00:00", "end": "00:00", "title": "第一章", "summary": "有内容"},
			{"start": "00:00", "end": "00:00", "title": "第二章", "summary": "也有内容"}
		]
	}`)
	if _, err := parseAndValidateSummary(collapsedZeros, 315); err == nil {
		t.Fatal("expected collapsed start=00:00 chapters to fail validation")
	}

	validOutOfOrder := []byte(`{
		"overall_summary": "  泠鸢翻唱方文山作词经典曲目《茶汤》，细腻演绎茶园守望与渡江思念。 ",
		"chapters": [
			{"start_sec": 61, "end_sec": 0, "title": " 副歌：熬茶寄望 ", "summary": " 进入核心副歌，表达怕爱人渡江手冻僵的牵挂。 "},
			{"start_sec": 0, "end_sec": 61, "title": " 前奏与主歌铺陈 ", "summary": " 山峦云烟与茶园梯田意象铺垫离别情绪。 "}
		]
	}`)
	doc, err := parseAndValidateSummary(validOutOfOrder, 315)
	if err != nil {
		t.Fatalf("unexpected error on valid summary: %v", err)
	}
	if doc.OverallSummary == "" || len(doc.Chapters) != 2 {
		t.Fatalf("unexpected doc: %+v", doc)
	}
	if doc.Chapters[0].StartSec != 0 || doc.Chapters[0].EndSec != 61 {
		t.Fatalf("chapter 0 = %+v", doc.Chapters[0])
	}
	// Missing end_sec on the final chapter is inferred from video duration (315s).
	if doc.Chapters[1].StartSec != 61 || doc.Chapters[1].EndSec != 315 {
		t.Fatalf("chapter 1 = %+v", doc.Chapters[1])
	}
}

func TestParseAndValidateSummaryTimecodesMMSSAndHHMMSS(t *testing.T) {
	mmssAndHHMMSS := []byte(`{
		"overall_summary": "长视频时间码解析校验。",
		"chapters": [
			{"start": "00:00", "end": "02:05", "title": "开场", "summary": "介绍背景"},
			{"start": "02:05", "end": "65:12", "title": "主体讲解", "summary": "兼容超过60分钟的MM:SS写法"},
			{"start": "01:05:12", "end": "", "title": "总结问答", "summary": "兼容HH:MM:SS并补齐末尾时长"}
		]
	}`)
	doc, err := parseAndValidateSummary(mmssAndHHMMSS, 4200)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(doc.Chapters) != 3 {
		t.Fatalf("chapters = %d, want 3", len(doc.Chapters))
	}
	if doc.Chapters[0].StartSec != 0 || doc.Chapters[0].EndSec != 125 {
		t.Fatalf("ch0 = %+v, want 0..125", doc.Chapters[0])
	}
	if doc.Chapters[1].StartSec != 125 || doc.Chapters[1].EndSec != 3912 {
		t.Fatalf("ch1 = %+v, want 125..3912", doc.Chapters[1])
	}
	if doc.Chapters[2].StartSec != 3912 || doc.Chapters[2].EndSec != 4200 {
		t.Fatalf("ch2 = %+v, want 3912..4200", doc.Chapters[2])
	}

	invalidSeconds := []byte(`{
		"overall_summary": "非法秒数应被拦截",
		"chapters": [
			{"start": "01:75", "end": "02:30", "title": "错误时间码", "summary": "秒超过59"}
		]
	}`)
	if _, err := parseAndValidateSummary(invalidSeconds, 300); err == nil {
		t.Fatal("expected 01:75 timecode to be rejected")
	}
}

func TestParseAndValidateSummaryOverlapRules(t *testing.T) {
	// Minor boundary overlap (<= 10s) where both start and end advance is clamped cleanly.
	minorOverlap := []byte(`{
		"overall_summary": "微小边界交叠自动钳位。",
		"chapters": [
			{"start": "00:00", "end": "01:05", "title": "第一章", "summary": "开场铺垫"},
			{"start": "01:00", "end": "02:30", "title": "第二章", "summary": "核心推导"}
		]
	}`)
	doc, err := parseAndValidateSummary(minorOverlap, 150)
	if err != nil {
		t.Fatalf("expected minor boundary overlap to clamp cleanly, got err=%v", err)
	}
	if doc.Chapters[0].EndSec != 60 || doc.Chapters[1].StartSec != 60 {
		t.Fatalf("chapters after clamp = %+v", doc.Chapters)
	}

	// Major overlap (> 10s) must be rejected so bounded self-repair can fix it.
	majorOverlap := []byte(`{
		"overall_summary": "大段交叠应被拒绝。",
		"chapters": [
			{"start": "00:00", "end": "01:30", "title": "第一章", "summary": "段落一"},
			{"start": "01:00", "end": "02:30", "title": "第二章", "summary": "段落二"}
		]
	}`)
	if _, err := parseAndValidateSummary(majorOverlap, 150); err == nil {
		t.Fatal("expected >10s overlap to fail validation")
	}

	// Contained / swallowed chapter must be rejected.
	contained := []byte(`{
		"overall_summary": "嵌套吞并章节应被拒绝。",
		"chapters": [
			{"start": "00:00", "end": "02:00", "title": "总章", "summary": "覆盖全片"},
			{"start": "00:30", "end": "01:30", "title": "子章", "summary": "被完全吞并"}
		]
	}`)
	if _, err := parseAndValidateSummary(contained, 150); err == nil {
		t.Fatal("expected contained chapter to fail validation")
	}

	// Duplicate start_sec among non-degenerate chapters must be rejected.
	dupStart := []byte(`{
		"overall_summary": "重复起点章节应被拒绝。",
		"chapters": [
			{"start": "00:00", "end": "01:00", "title": "第一章A", "summary": "起点重复"},
			{"start": "00:00", "end": "01:30", "title": "第一章B", "summary": "起点重复"},
			{"start": "01:30", "end": "02:30", "title": "第二章", "summary": "正常段落"}
		]
	}`)
	if _, err := parseAndValidateSummary(dupStart, 150); err == nil {
		t.Fatal("expected duplicate start_sec chapters to fail validation")
	}
}

type stubSummaryLLM struct {
	repairPrompts []string
	repairReply   []byte
	repairErr     error
}

func (s *stubSummaryLLM) Name() string { return "stub-llm" }

func (s *stubSummaryLLM) CompleteJSON(_ context.Context, _, user string, _ map[string]any) ([]byte, error) {
	s.repairPrompts = append(s.repairPrompts, user)
	return s.repairReply, s.repairErr
}

func TestGenerateAndValidateSummaryBoundedRepair(t *testing.T) {
	validJSON := []byte(`{
		"overall_summary": "火柴人在数学世界中从基础运算演化到欧拉恒等式的无对白动画。",
		"chapters": [
			{"start": "00:00", "end": "02:00", "title": "苏醒与加减乘除", "summary": "火柴人探索基础算术规律。"},
			{"start": "02:00", "end": "05:00", "title": "虚数与欧拉恒等式", "summary": "引入 i 与复平面旋转并完成对决。"}
		]
	}`)
	invalidJSON := []byte(`{
		"overall_summary": "包含吞并章节的错误结果。",
		"chapters": [
			{"start": "00:00", "end": "04:00", "title": "大章", "summary": "覆盖过长"},
			{"start": "01:00", "end": "03:00", "title": "内嵌章", "summary": "被完全包含"}
		]
	}`)
	wm := queue.WorkMessage{TaskID: 55, VideoItemID: 21, TaskType: typeSummary, Title: "火柴人 VS 数学", DurationSec: 300}

	t.Run("valid initial output skips repair", func(t *testing.T) {
		r := New(nil, &capturePublisher{}, nil)
		llm := &stubSummaryLLM{repairReply: validJSON}
		doc, usedSprite, err := r.generateAndValidateSummary(context.Background(), context.Background(), wm, llm, func() ([]byte, bool, error) {
			return validJSON, true, nil
		})
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if !usedSprite || len(doc.Chapters) != 2 || len(llm.repairPrompts) != 0 {
			t.Fatalf("usedSprite=%v chapters=%d repairCalls=%d", usedSprite, len(doc.Chapters), len(llm.repairPrompts))
		}
	})

	t.Run("validation error triggers exactly one repair round and succeeds", func(t *testing.T) {
		r := New(nil, &capturePublisher{}, nil)
		llm := &stubSummaryLLM{repairReply: validJSON}
		doc, usedSprite, err := r.generateAndValidateSummary(context.Background(), context.Background(), wm, llm, func() ([]byte, bool, error) {
			return invalidJSON, true, nil
		})
		if err != nil {
			t.Fatalf("expected repair to succeed, got %v", err)
		}
		if !usedSprite || len(doc.Chapters) != 2 || len(llm.repairPrompts) != 1 {
			t.Fatalf("usedSprite=%v chapters=%d repairCalls=%d", usedSprite, len(doc.Chapters), len(llm.repairPrompts))
		}
		if !strings.Contains(llm.repairPrompts[0], "overlaps/contains") || !strings.Contains(llm.repairPrompts[0], "内嵌章") {
			t.Fatalf("repair prompt missing error/context: %s", llm.repairPrompts[0])
		}
	})

	t.Run("non-JSON extract error triggers bounded repair and preserves usedSprite", func(t *testing.T) {
		r := New(nil, &capturePublisher{}, nil)
		llm := &stubSummaryLLM{repairReply: validJSON}
		doc, usedSprite, err := r.generateAndValidateSummary(context.Background(), context.Background(), wm, llm, func() ([]byte, bool, error) {
			return nil, true, &infer.JSONExtractError{Raw: "好的，这是视频总结：火柴人学数学", Err: errors.New("llm: response does not contain a JSON object")}
		})
		if err != nil {
			t.Fatalf("expected extract error repair to succeed, got %v", err)
		}
		if !usedSprite || len(doc.Chapters) != 2 || len(llm.repairPrompts) != 1 {
			t.Fatalf("usedSprite=%v chapters=%d repairCalls=%d", usedSprite, len(doc.Chapters), len(llm.repairPrompts))
		}
	})

	t.Run("still invalid after max repair rounds stops cleanly", func(t *testing.T) {
		r := New(nil, &capturePublisher{}, nil)
		llm := &stubSummaryLLM{repairReply: invalidJSON}
		_, _, err := r.generateAndValidateSummary(context.Background(), context.Background(), wm, llm, func() ([]byte, bool, error) {
			return invalidJSON, false, nil
		})
		if err == nil || !strings.Contains(err.Error(), "after 1 repair round") {
			t.Fatalf("expected bounded repair failure, got %v", err)
		}
		if len(llm.repairPrompts) != 1 {
			t.Fatalf("repairCalls = %d, want 1", len(llm.repairPrompts))
		}
	})

	t.Run("retryable 503 error bypasses repair and preserves retry delay", func(t *testing.T) {
		r := New(nil, &capturePublisher{}, nil)
		llm := &stubSummaryLLM{repairReply: validJSON}
		retryErr := retry.After(errors.New("llm: 503 Service Unavailable"), 30*time.Second)
		_, _, err := r.generateAndValidateSummary(context.Background(), context.Background(), wm, llm, func() ([]byte, bool, error) {
			return nil, false, retryErr
		})
		if d, ok := retry.Delay(err); !ok || d != 30*time.Second {
			t.Fatalf("expected retryable 30s error untouched, got delay=%v ok=%v err=%v", d, ok, err)
		}
		if len(llm.repairPrompts) != 0 {
			t.Fatalf("repair should not run on retryable transport error, calls=%d", len(llm.repairPrompts))
		}
	})
}

func TestVisionOnlyPromptAndNoTextFallback(t *testing.T) {
	wm := queue.WorkMessage{
		TaskID:      77,
		VideoItemID: 21,
		TaskType:    typeSummary,
		Title:       "火柴人 VS 数学",
		DurationSec: 843,
		SpriteKey:   "videos/21/sprite_abc.pack",
	}
	prompt := buildSummaryUserPrompt(wm, "")
	if strings.Contains(prompt, "字幕时间轴") || !strings.Contains(prompt, "没有可用语音或字幕轨") {
		t.Fatalf("unexpected vision-only prompt: %s", prompt)
	}

	r := New(nil, &capturePublisher{}, nil)
	llm := &stubSummaryLLM{}
	spec := &queue.ModelSpec{Model: "vlm", Vision: true}
	_, _, err := r.executeSummaryWithLLM(
		context.Background(), context.Background(),
		wm, spec, llm, prompt,
		sprite.SummaryConfig{MinIntervalSec: 5, Cols: 4, Rows: 4, MaxSheets: 18},
		true,
	)
	if err == nil {
		t.Fatal("expected vision-only mode without contact sheets to refuse text-only fallback")
	}
	if len(llm.repairPrompts) != 0 {
		t.Fatalf("text CompleteJSON must not be called in vision-only fallback, calls=%d", len(llm.repairPrompts))
	}
}
