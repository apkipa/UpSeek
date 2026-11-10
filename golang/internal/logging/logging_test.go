package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"go.uber.org/zap/zapcore"
)

func TestLevel(t *testing.T) {
	cases := map[string]zapcore.Level{
		"":         zapcore.InfoLevel,
		"info":     zapcore.InfoLevel,
		" DEBUG ":  zapcore.DebugLevel,
		"warn":     zapcore.WarnLevel,
		"warning":  zapcore.WarnLevel,
		"error":    zapcore.ErrorLevel,
		"nonsense": zapcore.InfoLevel,
	}
	for in, want := range cases {
		if got := level(in); got != want {
			t.Fatalf("level(%q) = %v, want %v", in, got, want)
		}
	}
}

// The sink decides what reaches the output, so the configured level has to be
// visible through slog's Enabled; a logger that answers true for everything
// would write every debug line in production.
func TestNewFiltersByLevel(t *testing.T) {
	logger := New(Config{Level: "warn"})
	if logger.Enabled(context.Background(), slog.LevelInfo) {
		t.Fatal("info record passed a warn-level logger")
	}
	if !logger.Enabled(context.Background(), slog.LevelError) {
		t.Fatal("error record was filtered out")
	}
}

// The record has to be machine-readable: level, message, caller and the
// structured fields are what makes a log line searchable after the fact.
func TestJSONRecord(t *testing.T) {
	var buf bytes.Buffer
	logger := newLogger(Config{Level: "debug"}, &buf)
	logger.Error("upload part", "task_id", 331, "err", "boom")

	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("not one JSON object per line: %v (%q)", err, buf.String())
	}
	for _, key := range []string{"level", "msg", "caller", "task_id", "err"} {
		if _, ok := rec[key]; !ok {
			t.Fatalf("missing %q in %v", key, rec)
		}
	}
	if rec["level"] != "error" || rec["msg"] != "upload part" || rec["task_id"] != float64(331) {
		t.Fatalf("unexpected record: %v", rec)
	}
}

func TestTextFormat(t *testing.T) {
	var buf bytes.Buffer
	logger := newLogger(Config{Level: "info", Format: "text"}, &buf)
	logger.Info("hello", "k", "v")
	out := buf.String()
	if strings.HasPrefix(strings.TrimSpace(out), "{") {
		t.Fatalf("text format produced JSON: %q", out)
	}
	// zap's console encoder appends non-builtin fields as one JSON object.
	if !strings.Contains(out, "hello") || !strings.Contains(out, "\"k\"") || !strings.Contains(out, "\"v\"") {
		t.Fatalf("text record lost message or field: %q", out)
	}
}
