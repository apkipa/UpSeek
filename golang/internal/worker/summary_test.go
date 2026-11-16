package worker

import (
	"testing"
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
