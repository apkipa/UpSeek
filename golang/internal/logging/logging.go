// Package logging builds the process logger. Call sites use the standard
// log/slog API and the sink is zap: zap is already in the module graph (the
// rocketmq client pulls it in) and adds level filtering, JSON encoding and
// per-record caller attribution, which slog's default handler does not do.
package logging

import (
	"io"
	"log/slog"
	"os"
	"strings"

	"go.uber.org/zap"
	"go.uber.org/zap/exp/zapslog"
	"go.uber.org/zap/zapcore"
)

// Config is read from the environment so verbosity can change without a config
// file; empty values keep the defaults (info, json).
type Config struct {
	Level  string // debug|info|warn|error
	Format string // json|text
}

// FromEnv reads UPSEEK_LOG_LEVEL and UPSEEK_LOG_FORMAT.
func FromEnv() Config {
	return Config{Level: os.Getenv("UPSEEK_LOG_LEVEL"), Format: os.Getenv("UPSEEK_LOG_FORMAT")}
}

// New builds the process logger and installs it as slog's default, so records
// written through the package-level slog functions land in the same sink with
// the same level filter.
func New(cfg Config) *slog.Logger {
	logger := newLogger(cfg, os.Stderr)
	slog.SetDefault(logger)
	return logger
}

// newLogger is the seam the tests use: the sink is the only thing that changes
// between the process logger and an assertion on the encoded record.
func newLogger(cfg Config, w io.Writer) *slog.Logger {
	encCfg := zap.NewProductionEncoderConfig()
	encCfg.EncodeTime = zapcore.ISO8601TimeEncoder
	encCfg.EncodeDuration = zapcore.MillisDurationEncoder

	var enc zapcore.Encoder
	if strings.EqualFold(strings.TrimSpace(cfg.Format), "text") {
		enc = zapcore.NewConsoleEncoder(encCfg)
	} else {
		enc = zapcore.NewJSONEncoder(encCfg)
	}
	return slog.New(zapslog.NewHandler(
		zapcore.NewCore(enc, zapcore.Lock(zapcore.AddSync(w)), level(cfg.Level)),
		zapslog.WithCaller(true),
	))
}

func level(name string) zapcore.Level {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "debug":
		return zapcore.DebugLevel
	case "warn", "warning":
		return zapcore.WarnLevel
	case "error":
		return zapcore.ErrorLevel
	default:
		return zapcore.InfoLevel
	}
}
