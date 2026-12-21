// Package providers resolves the ai.visual.config / ai.asr.config /
// ai.llm.config rows from sys_config into the clients the pipeline and search
// use. DESIGN_v2 2.3 puts every hot-swappable model parameter there; the
// process environment only carries deployment wiring.
package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"upseek/internal/db"
	"upseek/internal/infer"
	"upseek/internal/queue"
	"upseek/internal/sprite"
	"upseek/internal/tasks"
)

// sys_config keys and driver names from DESIGN_v2 2.3.
const (
	KeyVisual = "ai.visual.config"
	KeyASR    = "ai.asr.config"
	KeyLLM    = "ai.llm.config"

	DriverLocalPython  = "local_python"
	DriverOpenAICompat = "openai_compat"
	DriverBailian      = "bailian"

	defaultDim       = 2048
	defaultBatchSize = 32
)

// ErrLLMNotConfigured reports that ai.llm.config has no active model selected.
var ErrLLMNotConfigured = errors.New("providers: llm active_model is not configured")

// Model is one entry of a config's models map.
type Model struct {
	Driver     string `json:"driver"`
	Endpoint   string `json:"endpoint,omitempty"`
	Credential string `json:"credential,omitempty"`
	Model      string `json:"model,omitempty"`
	Dim        int    `json:"dim,omitempty"`
	BatchSize  int    `json:"batch_size,omitempty"`
	Vision     bool   `json:"vision,omitempty"`
}

type config struct {
	ActiveModel string           `json:"active_model"`
	Models      map[string]Model `json:"models"`
}

// Visual is a resolved encoding target: the Qdrant space identifier plus the
// encoder bound to it.
type Visual struct {
	Space    string
	Model    Model
	Embedder infer.Embedder
}

// BatchSize returns the encode batch size for this model entry.
func (v Visual) BatchSize() int {
	if v.Model.Driver == DriverBailian {
		// The hosted API rejects batches above ten items (§4.1).
		if v.Model.BatchSize <= 0 || v.Model.BatchSize > 10 {
			return 10
		}
		return v.Model.BatchSize
	}
	if v.Model.BatchSize > 0 {
		return v.Model.BatchSize
	}
	return defaultBatchSize
}

// VisualSnapshot is pinned into a VISUAL task payload on first claim so a
// mid-run config change cannot mix model spaces (§2.3, §6.1). Credentials stay
// in sys_config and are never copied into task rows.
type VisualSnapshot struct {
	Space string `json:"space"`
	Model
}

// Snapshot flattens the resolution for storage in payload_json without secrets.
func (v Visual) Snapshot() VisualSnapshot {
	m := v.Model
	m.Credential = ""
	if v.Embedder != nil {
		m.Dim = v.Embedder.Dimension()
	} else if m.Dim <= 0 {
		m.Dim = defaultDim
	}
	m.BatchSize = v.BatchSize()
	return VisualSnapshot{Space: v.Space, Model: m}
}

// FromSnapshot rebuilds a visual target from a pinned payload, resolving the
// space's current credential from store when provided.
func FromSnapshot(ctx context.Context, store *db.SysConfig, s VisualSnapshot) (Visual, error) {
	if s.Space == "" {
		return Visual{}, errors.New("providers: snapshot without space")
	}
	m := s.Model
	m.Credential = ""
	if store != nil {
		raw, err := store.Get(ctx, KeyVisual)
		if err != nil && !errors.Is(err, db.ErrConfigNotFound) {
			return Visual{}, fmt.Errorf("providers: read %s: %w", KeyVisual, err)
		}
		if err == nil {
			cfg, err := parse(raw)
			if err != nil {
				return Visual{}, fmt.Errorf("providers: %s: %w", KeyVisual, err)
			}
			if cur, ok := cfg.Models[s.Space]; ok {
				m.Credential = cur.Credential
			}
		}
	}
	emb, err := visualEmbedder(s.Space, m)
	if err != nil {
		return Visual{}, err
	}
	return Visual{Space: s.Space, Model: m, Embedder: emb}, nil
}

// LoadVisual reads the active visual model.
func LoadVisual(ctx context.Context, store *db.SysConfig) (Visual, error) {
	active, entry, err := loadActive(ctx, store, KeyVisual)
	if err != nil {
		return Visual{}, err
	}
	emb, err := visualEmbedder(active, entry)
	if err != nil {
		return Visual{}, err
	}
	return Visual{Space: active, Model: entry, Embedder: emb}, nil
}

// VisualSpaces lists every registered vector space, active first.
func VisualSpaces(ctx context.Context, store *db.SysConfig) []string {
	raw, err := store.Get(ctx, KeyVisual)
	if err != nil {
		return nil
	}
	cfg, err := parse(raw)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(cfg.Models))
	if cfg.ActiveModel != "" {
		out = append(out, cfg.ActiveModel)
	}
	rest := make([]string, 0, len(cfg.Models))
	for key := range cfg.Models {
		if key != cfg.ActiveModel {
			rest = append(rest, key)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// HasSpace reports whether a model key is still registered.
func HasSpace(ctx context.Context, store *db.SysConfig, space string) bool {
	raw, err := store.Get(ctx, KeyVisual)
	if err != nil {
		return false
	}
	cfg, err := parse(raw)
	if err != nil {
		return false
	}
	_, ok := cfg.Models[space]
	return ok
}

// ResolveVisualState returns READY, EMPTY, PENDING, or OUTDATED depending on
// whether the item's visual_model still matches the active space (DESIGN_v2 §2.3).
func ResolveVisualState(ctx context.Context, store *db.SysConfig, visualStatus, visualModel, activeSpace string, activeOK bool) string {
	if visualStatus != tasks.TrackReady {
		if visualStatus == "" {
			return tasks.TrackPending
		}
		return visualStatus
	}
	if !activeOK || visualModel == "" || visualModel != activeSpace || !HasSpace(ctx, store, visualModel) {
		return "OUTDATED"
	}
	return tasks.TrackReady
}

// LoadASR resolves the active transcription client. Phase one implements the
// local_python multipart/JSON contract only.
func LoadASR(ctx context.Context, store *db.SysConfig) (*infer.ASRClient, error) {
	active, entry, err := loadActive(ctx, store, KeyASR)
	if err != nil {
		return nil, err
	}
	switch entry.Driver {
	case DriverLocalPython:
	default:
		return nil, fmt.Errorf("providers: asr driver %q is not supported yet (want %s)", entry.Driver, DriverLocalPython)
	}
	if entry.Endpoint == "" {
		return nil, fmt.Errorf("providers: asr model %q needs an endpoint", active)
	}
	return infer.NewASR(entry.Endpoint), nil
}

// LLMConfigured reports whether ai.llm.config has an active model configured.
func LLMConfigured(ctx context.Context, store *db.SysConfig) bool {
	if store == nil {
		return false
	}
	_, _, err := loadActive(ctx, store, KeyLLM)
	return err == nil
}

// LoadLLM resolves the active summary model.
func LoadLLM(ctx context.Context, store *db.SysConfig) (infer.LLMClient, error) {
	active, entry, err := loadActive(ctx, store, KeyLLM)
	if err != nil {
		return nil, err
	}
	switch entry.Driver {
	case DriverOpenAICompat:
		if entry.Endpoint == "" {
			return nil, fmt.Errorf("providers: llm model %q needs an endpoint", active)
		}
		model := entry.Model
		if model == "" {
			model = active
		}
		return infer.NewHTTPLLM(entry.Endpoint, entry.Credential, model), nil
	default:
		return nil, fmt.Errorf("providers: unsupported llm driver %q for %s", entry.Driver, active)
	}
}

// LLMVision reports whether the active LLM entry accepts an image alongside
// the text prompt (§4.3).
func LLMVision(ctx context.Context, store *db.SysConfig) bool {
	if store == nil {
		return false
	}
	_, entry, err := loadActive(ctx, store, KeyLLM)
	return err == nil && entry.Vision
}

// LLMVisionSpriteEnabled reports whether the active LLM accepts images and
// summary contact-sheet resampling is enabled (summary.sprite.max_sheets > 0),
// which allows vision-only summaries when a video has no subtitles (§4.3).
func LLMVisionSpriteEnabled(ctx context.Context, store *db.SysConfig) bool {
	if !LLMVision(ctx, store) {
		return false
	}
	return store.Int(ctx, "summary.sprite", "max_sheets", sprite.DefaultSummaryMaxSheets) > 0
}

// LLMName returns the configured model name for task payloads; an unresolvable
// config yields an empty name rather than blocking dispatch.
func LLMName(ctx context.Context, store *db.SysConfig) string {
	active, entry, err := loadActive(ctx, store, KeyLLM)
	if err != nil {
		return ""
	}
	if entry.Model != "" {
		return entry.Model
	}
	return active
}

// VisualSpec resolves a WorkMessage ModelSpec for VISUAL dispatch. When
// pinnedSpace is non-empty (e.g., pinned in payload_json on group creation),
// that space's model entry is used; otherwise the current active_model is used.
func VisualSpec(ctx context.Context, store *db.SysConfig, pinnedSpace string) (*queue.ModelSpec, error) {
	if store == nil {
		return nil, errors.New("providers: nil sys_config store")
	}
	raw, err := store.Get(ctx, KeyVisual)
	if err != nil {
		return nil, fmt.Errorf("providers: read %s: %w", KeyVisual, err)
	}
	cfg, err := parse(raw)
	if err != nil {
		return nil, fmt.Errorf("providers: %s: %w", KeyVisual, err)
	}
	space := pinnedSpace
	if space == "" {
		space = cfg.ActiveModel
	}
	entry, ok := cfg.Models[space]
	if !ok {
		return nil, fmt.Errorf("providers: visual space %q is not in models", space)
	}
	dim := entry.Dim
	if dim <= 0 {
		dim = defaultDim
	}
	modelName := entry.Model
	if modelName == "" {
		modelName = space
	}
	v := Visual{Space: space, Model: entry}
	return &queue.ModelSpec{
		Space:      space,
		Driver:     entry.Driver,
		Endpoint:   entry.Endpoint,
		Credential: entry.Credential,
		Model:      modelName,
		Dim:        dim,
		BatchSize:  v.BatchSize(),
	}, nil
}

// ASRSpec resolves the active ASR ModelSpec for stateless Worker dispatch.
// local_python uses no bearer credential, so Credential is omitted from MQ payloads.
func ASRSpec(ctx context.Context, store *db.SysConfig) (*queue.ModelSpec, error) {
	if store == nil {
		return nil, errors.New("providers: nil sys_config store")
	}
	active, entry, err := loadActive(ctx, store, KeyASR)
	if err != nil {
		return nil, err
	}
	return &queue.ModelSpec{
		Space:    active,
		Driver:   entry.Driver,
		Endpoint: entry.Endpoint,
		Model:    entry.Model,
	}, nil
}

// LLMSpec resolves the active LLM ModelSpec for stateless SUMMARY dispatch.
func LLMSpec(ctx context.Context, store *db.SysConfig) (*queue.ModelSpec, error) {
	if store == nil {
		return nil, errors.New("providers: nil sys_config store")
	}
	active, entry, err := loadActive(ctx, store, KeyLLM)
	if err != nil {
		return nil, err
	}
	modelName := entry.Model
	if modelName == "" {
		modelName = active
	}
	return &queue.ModelSpec{
		Space:      active,
		Driver:     entry.Driver,
		Endpoint:   entry.Endpoint,
		Credential: entry.Credential,
		Model:      modelName,
		Vision:     entry.Vision,
	}, nil
}

func visualEmbedder(space string, m Model) (infer.Embedder, error) {
	dim := m.Dim
	if dim <= 0 {
		dim = defaultDim
	}
	switch m.Driver {
	case DriverLocalPython, DriverOpenAICompat, DriverBailian:
		if m.Endpoint == "" {
			return nil, fmt.Errorf("providers: visual model %q needs an endpoint", space)
		}
		model := m.Model
		if model == "" {
			model = space
		}
		return infer.NewHTTPEmbedder(m.Endpoint, model, dim, m.Credential, m.Driver), nil
	default:
		return nil, fmt.Errorf("providers: unsupported visual driver %q for %s", m.Driver, space)
	}
}

func loadActive(ctx context.Context, store *db.SysConfig, key string) (string, Model, error) {
	raw, err := store.Get(ctx, key)
	if err != nil {
		return "", Model{}, fmt.Errorf("providers: read %s: %w", key, err)
	}
	cfg, err := parseForKey(key, raw)
	if err != nil {
		return "", Model{}, fmt.Errorf("providers: %s: %w", key, err)
	}
	if cfg.ActiveModel == "" {
		if key == KeyLLM {
			return "", Model{}, ErrLLMNotConfigured
		}
		return "", Model{}, errors.New("active_model is empty")
	}
	entry, ok := cfg.Models[cfg.ActiveModel]
	if !ok {
		return "", Model{}, fmt.Errorf("providers: %s active_model %q is not in models", key, cfg.ActiveModel)
	}
	return cfg.ActiveModel, entry, nil
}

func parse(raw []byte) (config, error) {
	return parseForKey(KeyVisual, raw)
}

func parseForKey(key string, raw []byte) (config, error) {
	var cfg config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return config{}, err
	}
	if cfg.Models == nil {
		return config{}, errors.New("models is required")
	}
	if key != KeyLLM && cfg.ActiveModel == "" {
		return config{}, errors.New("active_model is empty")
	}
	return cfg, nil
}

// stripLegacyStub removes obsolete driver=="stub" entries from pre-migration rows.
func stripLegacyStub(key string, raw []byte) ([]byte, bool) {
	var cfg config
	if err := json.Unmarshal(raw, &cfg); err != nil || cfg.Models == nil {
		return raw, false
	}
	changed := false
	for name, m := range cfg.Models {
		if m.Driver == "stub" {
			delete(cfg.Models, name)
			if cfg.ActiveModel == name {
				cfg.ActiveModel = ""
			}
			changed = true
		}
	}
	if !changed {
		return raw, false
	}
	if key != KeyLLM && cfg.ActiveModel == "" && len(cfg.Models) == 0 {
		return []byte(defaults[key]), true
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		return raw, false
	}
	return out, true
}

// Deployment defaults for the provider configs, written only when a key is
// absent. ai.llm.config starts unconfigured (active_model: "", models: {}).
var defaults = map[string]string{
	KeyVisual: `{"active_model":"wemm_2b_2048d","models":{"wemm_2b_2048d":{"driver":"local_python","endpoint":"http://127.0.0.1:8102","model":"tencent/WeMM-Embedding-2B","dim":2048,"batch_size":32}}}`,
	KeyASR:    `{"active_model":"moss_transcribe","models":{"moss_transcribe":{"driver":"local_python","endpoint":"http://127.0.0.1:8101"}}}`,
	KeyLLM:    `{"active_model":"","models":{}}`,
}

// SeedDefaults installs the defaults above for missing keys, cleans up any
// obsolete stub entries left over from earlier builds, and reports written keys.
func SeedDefaults(ctx context.Context, store *db.SysConfig) ([]string, error) {
	var seeded []string
	for _, key := range []string{KeyVisual, KeyASR, KeyLLM} {
		existing, err := store.Get(ctx, key)
		if err == nil {
			if cleaned, ok := stripLegacyStub(key, existing); ok {
				if err := store.Set(ctx, key, json.RawMessage(cleaned)); err != nil {
					return seeded, err
				}
			}
			continue
		} else if !errors.Is(err, db.ErrConfigNotFound) {
			return seeded, err
		}
		if err := store.Set(ctx, key, json.RawMessage(defaults[key])); err != nil {
			return seeded, err
		}
		seeded = append(seeded, key)
	}
	return seeded, nil
}
