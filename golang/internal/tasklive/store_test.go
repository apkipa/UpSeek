package tasklive

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateTextKeepsRuneBoundary(t *testing.T) {
	value := strings.Repeat("任", 400)
	got := truncateText(value, 10)
	if len(got) > 10 {
		t.Fatalf("truncateText returned %d bytes, want <= 10", len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatalf("truncateText returned invalid UTF-8: %q", got)
	}
	if got != "任任任" {
		t.Fatalf("truncateText = %q, want three full runes", got)
	}
}

func TestTruncateTextKeepsShortValue(t *testing.T) {
	if got := truncateText("short", 10); got != "short" {
		t.Fatalf("truncateText = %q, want short", got)
	}
}

func TestNormalizeLevel(t *testing.T) {
	cases := map[string]string{
		"warn":    "warn",
		"warning": "warn",
		"ERROR":   "error",
		"info":    "info",
		"debug":   "info",
	}
	for input, want := range cases {
		if got := NormalizeLevel(input); got != want {
			t.Fatalf("NormalizeLevel(%q) = %q, want %q", input, got, want)
		}
	}
}
