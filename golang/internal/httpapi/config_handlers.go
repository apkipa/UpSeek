package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"upseek/internal/db"
	"upseek/internal/providers"
)

// aiConfigKeys maps the URL name to the sys_config key.
var aiConfigKeys = map[string]string{
	"visual": providers.KeyVisual,
	"asr":    providers.KeyASR,
	"llm":    providers.KeyLLM,
}

// genericConfigKeys are the non-AI runtime knobs an ADMIN may edit through the
// API. AI provider configs keep their validating/probing endpoints above.
var genericConfigKeys = map[string]bool{
	"extractor.bilibili":      true,
	"summary.auto":            true,
	"task.retention":          true,
	"search.subtitle.m":       true,
	"search.visual.k":         true,
	"search.visual.min_score": true,
	"ratelimit.login":         true,
	"ratelimit.search":        true,
	"ratelimit.ingest":        true,
	"ratelimit.summary":       true,
}

func isMaskedSessdata(v json.RawMessage) bool {
	var s string
	return json.Unmarshal(v, &s) == nil && s == "***"
}

// maskSessdata is the single read/write boundary for the Bilibili credential.
// An empty value stays empty so the UI can show "cleared"; a non-empty value is
// reduced to a display form and never returned to the management surface.
func maskSessdata(raw json.RawMessage) json.RawMessage {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return raw
	}
	v, ok := m["sessdata"]
	if !ok {
		return raw
	}
	if s, ok := v.(string); ok && s == "" {
		return raw
	}
	m["sessdata"] = "***"
	out, err := json.Marshal(m)
	if err != nil {
		return raw
	}
	return out
}

func validateIntField(m map[string]json.RawMessage, name string, min int) error {
	raw, ok := m[name]
	if !ok {
		return nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return fmt.Errorf("%s must be an integer", name)
	}
	var n int
	if err := json.Unmarshal(raw, &n); err != nil {
		return fmt.Errorf("%s must be an integer", name)
	}
	if n < min {
		return fmt.Errorf("%s must be >= %d", name, min)
	}
	return nil
}

func validateBoolField(m map[string]json.RawMessage, name string) error {
	raw, ok := m[name]
	if !ok {
		return nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return fmt.Errorf("%s must be a boolean", name)
	}
	var b bool
	if err := json.Unmarshal(raw, &b); err != nil {
		return fmt.Errorf("%s must be a boolean", name)
	}
	return nil
}

func validateFloatField(m map[string]json.RawMessage, name string, min, max float64) error {
	raw, ok := m[name]
	if !ok {
		return nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return fmt.Errorf("%s must be a number", name)
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err != nil {
		return fmt.Errorf("%s must be a number", name)
	}
	if n < min {
		return fmt.Errorf("%s must be >= %v", name, min)
	}
	if n > max {
		return fmt.Errorf("%s must be <= %v", name, max)
	}
	return nil
}

func validateStringField(m map[string]json.RawMessage, name string) error {
	raw, ok := m[name]
	if !ok {
		return nil
	}
	if strings.TrimSpace(string(raw)) == "null" {
		return fmt.Errorf("%s must be a string", name)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return fmt.Errorf("%s must be a string", name)
	}
	return nil
}

// validateSysConfig enforces the numeric/type boundaries the UI and the
// consumers rely on. Without this an empty number input becomes 0 and can
// disable login throttling or make cleanup delete every terminal task group.
func validateSysConfig(key string, m map[string]json.RawMessage) error {
	switch {
	case key == "extractor.bilibili":
		return validateStringField(m, "sessdata")
	case key == "summary.auto":
		return validateBoolField(m, "enabled")
	case key == "task.retention":
		if err := validateIntField(m, "done_days", 1); err != nil {
			return err
		}
		return validateIntField(m, "failed_days", 1)
	case key == "search.subtitle.m":
		return validateIntField(m, "m", 1)
	case key == "search.visual.k":
		return validateIntField(m, "k", 1)
	case key == "search.visual.min_score":
		return validateFloatField(m, "min_score", 0, 1)
	case strings.HasPrefix(key, "ratelimit."):
		if err := validateIntField(m, "limit", 0); err != nil {
			return err
		}
		return validateIntField(m, "window_sec", 1)
	default:
		return nil
	}
}

func (s *Server) getSysConfig(c *gin.Context) {
	key := c.Param("key")
	if !genericConfigKeys[key] {
		fail(c, http.StatusBadRequest, "unknown_config")
		return
	}
	raw, err := s.cfg.Get(c.Request.Context(), key)
	if err != nil {
		if errors.Is(err, db.ErrConfigNotFound) {
			fail(c, http.StatusNotFound, "not_found")
		} else {
			fail(c, http.StatusInternalServerError, "db_error")
		}
		return
	}
	if key == "extractor.bilibili" {
		raw = maskSessdata(raw)
	}
	c.JSON(http.StatusOK, gin.H{"key": key, "config": json.RawMessage(raw)})
}

func (s *Server) putSysConfig(c *gin.Context) {
	key := c.Param("key")
	if !genericConfigKeys[key] {
		fail(c, http.StatusBadRequest, "unknown_config")
		return
	}
	body, err := c.GetRawData()
	if err != nil || len(body) == 0 {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	if len(body) > 64<<10 {
		fail(c, http.StatusRequestEntityTooLarge, "config_too_large")
		return
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		fail(c, http.StatusBadRequest, "invalid_config")
		return
	}
	if err := validateSysConfig(key, m); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_config", "detail": err.Error()})
		return
	}
	ctx := c.Request.Context()
	if key == "extractor.bilibili" {
		if v, ok := m["sessdata"]; ok && isMaskedSessdata(v) {
			old, oerr := s.cfg.Get(ctx, key)
			if errors.Is(oerr, db.ErrConfigNotFound) {
				fail(c, http.StatusConflict, "stale_config")
				return
			}
			if oerr != nil {
				fail(c, http.StatusInternalServerError, "db_error")
				return
			}
			var prev map[string]json.RawMessage
			if json.Unmarshal(old, &prev) != nil {
				fail(c, http.StatusConflict, "stale_config")
				return
			}
			var prevSess string
			if err := json.Unmarshal(prev["sessdata"], &prevSess); err != nil || prevSess == "" || prevSess == "***" {
				fail(c, http.StatusConflict, "stale_config")
				return
			}
			m["sessdata"] = prev["sessdata"]
		}
	}
	merged, err := json.Marshal(m)
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_config")
		return
	}
	if err := s.cfg.Set(ctx, key, merged); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"key": key, "config": json.RawMessage(maskSessdata(merged))})
}

// getAIConfig returns the three provider configs with credentials masked.
func (s *Server) getAIConfig(c *gin.Context) {
	ctx := c.Request.Context()
	out := gin.H{}
	for short, key := range aiConfigKeys {
		raw, err := s.cfg.Get(ctx, key)
		if err != nil {
			if errors.Is(err, db.ErrConfigNotFound) {
				out[short] = nil
				continue
			}
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		masked, err := providers.Mask(raw)
		if err != nil {
			fail(c, http.StatusInternalServerError, "config_error")
			return
		}
		out[short] = masked
	}
	c.JSON(http.StatusOK, gin.H{"configs": out})
}

// putAIConfig validates, probes and stores one provider config. A masked
// credential sent back unchanged is restored from the stored value.
func (s *Server) putAIConfig(c *gin.Context) {
	short := c.Param("name")
	key, ok := aiConfigKeys[short]
	if !ok {
		fail(c, http.StatusBadRequest, "unknown_config")
		return
	}
	body, err := c.GetRawData()
	if err != nil || len(body) == 0 {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	if len(body) > 64<<10 {
		fail(c, http.StatusRequestEntityTooLarge, "config_too_large")
		return
	}

	ctx := c.Request.Context()
	existing, err := s.cfg.Get(ctx, key)
	if err != nil {
		if !errors.Is(err, db.ErrConfigNotFound) {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		existing = nil
	}
	merged, err := providers.MergeMasked(body, existing)
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_config")
		return
	}
	if err := providers.Validate(ctx, key, merged); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_config", "detail": err.Error()})
		return
	}
	if err := s.cfg.Set(ctx, key, merged); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	masked, err := providers.Mask(merged)
	if err != nil {
		fail(c, http.StatusInternalServerError, "config_error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"key": key, "config": json.RawMessage(masked)})
}

// testAIConfig validates and probes a draft without persisting it, so the
// management UI can test a connection before an admin commits the change.
func (s *Server) testAIConfig(c *gin.Context) {
	short := c.Param("name")
	key, ok := aiConfigKeys[short]
	if !ok {
		fail(c, http.StatusBadRequest, "unknown_config")
		return
	}
	body, err := c.GetRawData()
	if err != nil || len(body) == 0 {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	if len(body) > 64<<10 {
		fail(c, http.StatusRequestEntityTooLarge, "config_too_large")
		return
	}
	ctx := c.Request.Context()
	existing, err := s.cfg.Get(ctx, key)
	if err != nil {
		if !errors.Is(err, db.ErrConfigNotFound) {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		existing = nil
	}
	merged, err := providers.MergeMasked(body, existing)
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_config")
		return
	}
	if err := providers.Validate(ctx, key, merged); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_config", "detail": err.Error()})
		return
	}
	masked, err := providers.Mask(merged)
	if err != nil {
		fail(c, http.StatusInternalServerError, "config_error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "key": key, "config": json.RawMessage(masked)})
}
