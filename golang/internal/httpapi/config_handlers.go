package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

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

// listSysConfig returns every managed key with its effective value, its
// defaults and its row state, so the management page renders from one request
// instead of one probe per key.
func (s *Server) listSysConfig(c *gin.Context) {
	rows, err := s.cfg.Rows(c.Request.Context(), sysKeyIDs())
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": buildSysItems(rows)})
}

// patchSysConfig applies batched upserts and resets: the page submits only the
// keys it changed, and resetting drops the row so the key falls back to the
// default declared by the schema.
func (s *Server) patchSysConfig(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, (64<<10)+1)
	body, err := c.GetRawData()
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) || len(body) > 64<<10 {
		fail(c, http.StatusRequestEntityTooLarge, "config_too_large")
		return
	}
	if err != nil || len(body) == 0 {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	upserts, resets, fieldErrs, perr := planSysPatch(body)
	if perr != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	if len(fieldErrs) > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_config", "errors": fieldErrs})
		return
	}

	ctx := c.Request.Context()
	if raw, ok := upserts[sessdataKey]; ok && maskedSessdata(raw) {
		// The page sends the display form back when the credential was not
		// edited. Resolve it against the stored row here, not through the cache:
		// a value that is missing or already masked has nothing to reuse.
		rows, err := s.cfg.Rows(ctx, []string{sessdataKey})
		if err != nil {
			fail(c, http.StatusInternalServerError, "db_error")
			return
		}
		row, found := rows[sessdataKey]
		var stored struct {
			Sessdata string `json:"sessdata"`
		}
		if !found || json.Unmarshal(row.Value, &stored) != nil || stored.Sessdata == "" || stored.Sessdata == "***" {
			fail(c, http.StatusConflict, "stale_config")
			return
		}
		restored, err := json.Marshal(map[string]any{"sessdata": stored.Sessdata})
		if err != nil {
			fail(c, http.StatusBadRequest, "invalid_config")
			return
		}
		upserts[sessdataKey] = restored
	}

	if err := s.cfg.Patch(ctx, upserts, resets); err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	rows, err := s.cfg.Rows(ctx, sysKeyIDs())
	if err != nil {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": buildSysItems(rows)})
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

func (s *Server) prepareAIConfig(c *gin.Context) (string, json.RawMessage, bool) {
	key, ok := aiConfigKeys[c.Param("name")]
	if !ok {
		fail(c, http.StatusBadRequest, "unknown_config")
		return "", nil, false
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, (64<<10)+1)
	body, err := c.GetRawData()
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) || len(body) > 64<<10 {
		fail(c, http.StatusRequestEntityTooLarge, "config_too_large")
		return "", nil, false
	}
	if err != nil || len(body) == 0 {
		fail(c, http.StatusBadRequest, "invalid_request")
		return "", nil, false
	}
	ctx := c.Request.Context()
	existing, err := s.cfg.Get(ctx, key)
	if err != nil {
		if !errors.Is(err, db.ErrConfigNotFound) {
			fail(c, http.StatusInternalServerError, "db_error")
			return "", nil, false
		}
		existing = nil
	}
	merged, err := providers.MergeMasked(body, existing)
	if err != nil {
		fail(c, http.StatusBadRequest, "invalid_config")
		return "", nil, false
	}
	if err := providers.Validate(ctx, key, merged); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_config", "detail": err.Error()})
		return "", nil, false
	}
	return key, merged, true
}

// putAIConfig validates, probes and stores one provider config. A masked
// credential sent back unchanged is restored from the stored value.
func (s *Server) putAIConfig(c *gin.Context) {
	key, merged, ok := s.prepareAIConfig(c)
	if !ok {
		return
	}
	if err := s.cfg.Set(c.Request.Context(), key, merged); err != nil {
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
	key, merged, ok := s.prepareAIConfig(c)
	if !ok {
		return
	}
	masked, err := providers.Mask(merged)
	if err != nil {
		fail(c, http.StatusInternalServerError, "config_error")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "key": key, "config": json.RawMessage(masked)})
}

type listAIModelsRequest struct {
	ModelKey   string `json:"model_key"`
	Endpoint   string `json:"endpoint"`
	Credential string `json:"credential"`
}

// listAIModels fetches /models from an OpenAI-compatible endpoint so the admin
// drawer can offer a model picker without exposing stored credentials.
func (s *Server) listAIModels(c *gin.Context) {
	key, ok := aiConfigKeys[c.Param("name")]
	if !ok {
		fail(c, http.StatusBadRequest, "unknown_config")
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxSmallJSONBody)
	var req listAIModelsRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		fail(c, http.StatusBadRequest, "invalid_request")
		return
	}
	ctx := c.Request.Context()
	existing, err := s.cfg.Get(ctx, key)
	if err != nil && !errors.Is(err, db.ErrConfigNotFound) {
		fail(c, http.StatusInternalServerError, "db_error")
		return
	}
	models, err := providers.ListRemoteModels(ctx, req.Endpoint, req.Credential, req.ModelKey, existing)
	if err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_config", "detail": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"models": models})
}
