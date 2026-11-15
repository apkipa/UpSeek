package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"upseek/internal/infer"
)

// Admin-facing helpers for DESIGN_v2 2.3: a write validates the active model,
// probes the endpoint and never echoes credentials back.

const probeTimeout = 3 * time.Second

// Validate parses one config document and checks every model entry, then probes
// the active endpoint when one is selected. Callers own the write; validation is read-only.
func Validate(ctx context.Context, key string, raw json.RawMessage) error {
	cfg, err := parseForKey(key, raw)
	if err != nil {
		// Surfaced verbatim as the invalid_config detail, so keep it readable.
		return err
	}
	for name, m := range cfg.Models {
		if err := validateModel(key, name, m); err != nil {
			return err
		}
	}
	if cfg.ActiveModel == "" {
		if key == KeyLLM {
			return nil
		}
		return errors.New("active_model is empty")
	}
	if _, ok := cfg.Models[cfg.ActiveModel]; !ok {
		return fmt.Errorf("active_model %q is not in models", cfg.ActiveModel)
	}
	return probeModel(ctx, key, cfg.ActiveModel, cfg.Models[cfg.ActiveModel])
}

func validateModel(key, name string, m Model) error {
	if m.Driver == "" {
		return fmt.Errorf("model %q has no driver", name)
	}
	if !allowedDriver(key, m.Driver) {
		return fmt.Errorf("model %q driver %q is not allowed for %s", name, m.Driver, key)
	}
	if m.Endpoint == "" {
		return fmt.Errorf("model %q needs an endpoint", name)
	}
	u, err := url.Parse(m.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("model %q endpoint %q is not an http(s) URL", name, m.Endpoint)
	}
	if key == KeyVisual && m.Dim > 0 && !validDim(m.Dim) {
		return fmt.Errorf("model %q dim %d is not one of 64/128/256/512/1024/2048", name, m.Dim)
	}
	return nil
}

func allowedDriver(key, driver string) bool {
	switch key {
	case KeyASR:
		return driver == DriverLocalPython
	case KeyVisual:
		switch driver {
		case DriverLocalPython, DriverOpenAICompat, DriverBailian:
			return true
		}
	case KeyLLM:
		return driver == DriverOpenAICompat
	}
	return false
}

// ListRemoteModels queries an OpenAI-compatible /models endpoint and returns
// its sorted model IDs. A masked credential is resolved from existing[modelKey]
// when present so saved secrets stay server-side.
func ListRemoteModels(ctx context.Context, endpoint, credential, modelKey string, existing json.RawMessage) ([]string, error) {
	ep := strings.TrimSpace(endpoint)
	if ep == "" {
		return nil, errors.New("endpoint is empty")
	}
	u, err := url.Parse(ep)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("endpoint %q is not an http(s) URL", ep)
	}
	resolvedCred := strings.TrimSpace(credential)
	if strings.Contains(resolvedCred, "***") {
		resolvedCred = ""
		if modelKey != "" && len(existing) > 0 {
			var old config
			if json.Unmarshal(existing, &old) == nil {
				if prev, ok := old.Models[modelKey]; ok {
					resolvedCred = prev.Credential
				}
			}
		}
	}

	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	var out struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	base := infer.OpenAIBaseURL(ep)
	client := &http.Client{Timeout: probeTimeout}
	if err := getJSON(ctx, client, base+"/models", resolvedCred, &out); err != nil {
		return nil, fmt.Errorf("probe %s/models: %w", base, err)
	}
	seen := make(map[string]struct{}, len(out.Data))
	ids := make([]string, 0, len(out.Data))
	for _, d := range out.Data {
		id := strings.TrimSpace(d.ID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

// probeModel asks the endpoint whether it serves the declared model. Local
// Python services expose /readyz; OpenAI-compatible ones expose /models.
func probeModel(ctx context.Context, key, name string, m Model) error {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	client := &http.Client{Timeout: probeTimeout}
	switch m.Driver {
	case DriverLocalPython:
		var out struct {
			Model  string `json:"model"`
			MRDims []int  `json:"mrl_dims"`
			MaxSeq int    `json:"max_seq"`
		}
		base := strings.TrimRight(m.Endpoint, "/")
		if err := getJSON(ctx, client, base+"/readyz", m.Credential, &out); err != nil {
			return fmt.Errorf("model %q probe %s/readyz: %w", name, base, err)
		}
		if m.Model != "" {
			if out.Model == "" {
				return fmt.Errorf("model %q endpoint /readyz did not report a model, config says %q", name, m.Model)
			}
			if out.Model != m.Model {
				return fmt.Errorf("model %q endpoint serves %q, config says %q", name, out.Model, m.Model)
			}
		}
		if key == KeyVisual && m.Dim > 0 && len(out.MRDims) > 0 && !containsInt(out.MRDims, m.Dim) {
			return fmt.Errorf("model %q dim %d is not offered by the endpoint %v", name, m.Dim, out.MRDims)
		}
		return nil
	default:
		var out struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		base := infer.OpenAIBaseURL(m.Endpoint)
		if err := getJSON(ctx, client, base+"/models", m.Credential, &out); err != nil {
			return fmt.Errorf("model %q probe %s/models: %w", name, base, err)
		}
		if m.Model != "" {
			found := false
			for _, d := range out.Data {
				if d.ID == m.Model || strings.HasSuffix(d.ID, "/"+m.Model) {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("model %q endpoint does not offer %q", name, m.Model)
			}
		}
		return nil
	}
}

func getJSON(ctx context.Context, client *http.Client, endpoint, credential string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("getJSON: %w", err)
	}
	if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("getJSON: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func validDim(dim int) bool {
	switch dim {
	case 64, 128, 256, 512, 1024, 2048:
		return true
	}
	return false
}

func containsInt(list []int, want int) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// Mask returns the config with every credential reduced to a display form.
func Mask(raw []byte) (json.RawMessage, error) {
	var cfg config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, err
	}
	if cfg.Models == nil {
		cfg.Models = map[string]Model{}
	}
	for name, m := range cfg.Models {
		if m.Driver == "stub" {
			delete(cfg.Models, name)
			if cfg.ActiveModel == name {
				cfg.ActiveModel = ""
			}
			continue
		}
		if m.Credential != "" {
			m.Credential = maskCredential(m.Credential)
			cfg.Models[name] = m
		}
	}
	return json.Marshal(cfg)
}

// MergeMasked restores credentials a masked read sent back unchanged, so an
// admin can edit a config without ever holding the secret.
func MergeMasked(incoming, existing json.RawMessage) (json.RawMessage, error) {
	var in config
	if err := json.Unmarshal(incoming, &in); err != nil {
		return nil, err
	}
	if in.Models == nil {
		in.Models = map[string]Model{}
	}
	if len(existing) > 0 {
		var old config
		if err := json.Unmarshal(existing, &old); err == nil {
			for name, m := range in.Models {
				if !strings.Contains(m.Credential, "***") {
					continue
				}
				if prev, ok := old.Models[name]; ok {
					m.Credential = prev.Credential
					in.Models[name] = m
				}
			}
		}
	}
	return json.Marshal(in)
}

func maskCredential(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 6 {
		return "***"
	}
	return s[:3] + "***"
}
