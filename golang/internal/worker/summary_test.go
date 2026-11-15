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
			{"start_sec": 0, "end_sec": 0, "title": "第一章", "summary": "有内容"},
			{"start_sec": 0, "end_sec": 0, "title": "第二章", "summary": "也有内容"}
		]
	}`)
	if _, err := parseAndValidateSummary(collapsedZeros, 315); err == nil {
		t.Fatal("expected collapsed start_sec=0 chapters to fail validation")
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
