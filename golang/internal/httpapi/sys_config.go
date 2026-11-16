package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"upseek/internal/cluster"
	"upseek/internal/db"
	"upseek/internal/media"
	"upseek/internal/ratelimit"
	"upseek/internal/retention"
	"upseek/internal/search"
	"upseek/internal/sprite"
)

// Field kinds decide how a raw JSON value is parsed and which control the
// management page renders, so an int can never be stored as a float.
const (
	kindInt    = "int"
	kindFloat  = "float"
	kindBool   = "bool"
	kindString = "string"
)

// sessdataKey is the only sys_config key whose value is a credential rather than
// a plain scalar, so it keeps a masked read/write boundary of its own.
const sessdataKey = "extractor.bilibili"

// sysField is one scalar inside a sys_config object. Bounds and the default live
// here only; the defaults reference the runtime fallbacks instead of copying
// them, so the page cannot advertise a value the consumers ignore.
type sysField struct {
	Name           string
	Kind           string
	Min, Max       float64
	HasMin, HasMax bool
	Step           float64
	Default        any
}

func (f sysField) spec() sysFieldSpec {
	spec := sysFieldSpec{Name: f.Name, Type: f.Kind, Step: f.Step}
	if spec.Step == 0 {
		spec.Step = 1
	}
	if f.HasMin {
		min := f.Min
		spec.Min = &min
	}
	if f.HasMax {
		max := f.Max
		spec.Max = &max
	}
	return spec
}

// parse converts one raw JSON field value and enforces its bounds. An explicit
// null is rejected before decoding: encoding/json accepts it for every scalar
// and would leave a zero value instead of reporting the mistake.
func (f sysField) parse(raw json.RawMessage) (any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, errors.New("must be a " + f.Kind)
	}
	switch f.Kind {
	case kindInt:
		var n int
		if err := json.Unmarshal(trimmed, &n); err != nil {
			return nil, errors.New("must be an integer")
		}
		if f.HasMin && float64(n) < f.Min {
			return nil, fmt.Errorf("must be >= %v", f.Min)
		}
		if f.HasMax && float64(n) > f.Max {
			return nil, fmt.Errorf("must be <= %v", f.Max)
		}
		return n, nil
	case kindFloat:
		var n float64
		if err := json.Unmarshal(trimmed, &n); err != nil {
			return nil, errors.New("must be a number")
		}
		if f.HasMin && n < f.Min {
			return nil, fmt.Errorf("must be >= %v", f.Min)
		}
		if f.HasMax && n > f.Max {
			return nil, fmt.Errorf("must be <= %v", f.Max)
		}
		return n, nil
	case kindBool:
		var b bool
		if err := json.Unmarshal(trimmed, &b); err != nil {
			return nil, errors.New("must be a boolean")
		}
		return b, nil
	case kindString:
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return nil, errors.New("must be a string")
		}
		return strings.TrimSpace(s), nil
	default:
		return nil, errors.New("unsupported field type")
	}
}

// sysKey is one sys_config key an ADMIN may edit through the generic config API.
type sysKey struct {
	Key    string
	Fields []sysField
}

func (k sysKey) defaults() map[string]any {
	out := make(map[string]any, len(k.Fields))
	for _, f := range k.Fields {
		out[f.Name] = f.Default
	}
	return out
}

func (k sysKey) fieldSpecs() []sysFieldSpec {
	out := make([]sysFieldSpec, len(k.Fields))
	for i, f := range k.Fields {
		out[i] = f.spec()
	}
	return out
}

func ratelimitField(scope, name string, pick func(ratelimit.Rule) int, min int) sysField {
	rule := ratelimit.Defaults[scope]
	f := sysField{Name: name, Kind: kindInt, HasMin: true, Min: float64(min), Step: 1, Default: pick(rule)}
	return f
}

// sysKeys is the complete set of keys this API manages, in the order the page
// reads them. Keys owned by the AI provider endpoints (ai.*) are deliberately
// absent: they validate and probe a remote endpoint instead of a scalar shape.
var sysKeys = []sysKey{
	{Key: "search.subtitle.candidates", Fields: []sysField{
		{Name: "c", Kind: kindInt, HasMin: true, Min: 50, HasMax: true, Max: 5000, Step: 1, Default: search.DefaultCandidateDocs},
	}},
	{Key: "search.subtitle.m", Fields: []sysField{
		{Name: "m", Kind: kindInt, HasMin: true, Min: 1, Step: 1, Default: search.DefaultMaxHits},
	}},
	{Key: "search.visual.k", Fields: []sysField{
		{Name: "k", Kind: kindInt, HasMin: true, Min: 1, Step: 1, Default: search.DefaultVisualK},
	}},
	{Key: search.KeyVisualPrompts, Fields: []sysField{
		{Name: "text", Kind: kindString, Default: search.DefaultVisualTextPrompt},
		{Name: "image", Kind: kindString, Default: search.DefaultVisualImagePrompt},
		{Name: "image_text", Kind: kindString, Default: search.DefaultVisualImageTextPrompt},
	}},
	{Key: "summary.auto", Fields: []sysField{
		{Name: "enabled", Kind: kindBool, Default: false},
	}},
	{Key: "visual.frames", Fields: []sysField{
		{Name: "mad_threshold", Kind: kindFloat, HasMin: true, Min: 0.5, HasMax: true, Max: 15, Step: 0.5, Default: media.DefaultFold.MADThreshold},
		{Name: "max_gap_sec", Kind: kindInt, HasMin: true, Min: 2, HasMax: true, Max: 60, Step: 1, Default: int(media.DefaultFold.MaxGapSec)},
		{Name: "cluster_tau", Kind: kindFloat, HasMin: true, Min: 0.85, HasMax: true, Max: 0.995, Step: 0.005, Default: cluster.DefaultClusterTau},
	}},
	{Key: "sprite.master", Fields: []sysField{
		{Name: "min_interval_sec", Kind: kindInt, HasMin: true, Min: 1, HasMax: true, Max: 60, Step: 1, Default: sprite.DefaultMasterMinIntervalSec},
		{Name: "max_sheets", Kind: kindInt, HasMin: true, Min: 1, HasMax: true, Max: 36, Step: 1, Default: sprite.DefaultMasterMaxSheets},
	}},
	{Key: "summary.sprite", Fields: []sysField{
		{Name: "min_interval_sec", Kind: kindInt, HasMin: true, Min: 1, HasMax: true, Max: 300, Step: 1, Default: sprite.DefaultSummaryMinIntervalSec},
		{Name: "cols", Kind: kindInt, HasMin: true, Min: 2, HasMax: true, Max: 6, Step: 1, Default: sprite.DefaultSummaryCols},
		{Name: "rows", Kind: kindInt, HasMin: true, Min: 2, HasMax: true, Max: 6, Step: 1, Default: sprite.DefaultSummaryRows},
		{Name: "max_sheets", Kind: kindInt, HasMin: true, Min: 0, HasMax: true, Max: 36, Step: 1, Default: sprite.DefaultSummaryMaxSheets},
	}},
	{Key: "task.retention", Fields: []sysField{
		{Name: "done_days", Kind: kindInt, HasMin: true, Min: 1, Step: 1, Default: retention.DefaultDoneDays},
		{Name: "failed_days", Kind: kindInt, HasMin: true, Min: 1, Step: 1, Default: retention.DefaultFailedDays},
	}},
	{Key: "ratelimit.login", Fields: []sysField{
		ratelimitField("login", "limit", func(r ratelimit.Rule) int { return r.Limit }, 0),
		ratelimitField("login", "window_sec", func(r ratelimit.Rule) int { return r.WindowSec }, 1),
	}},
	{Key: "ratelimit.search", Fields: []sysField{
		ratelimitField("search", "limit", func(r ratelimit.Rule) int { return r.Limit }, 0),
		ratelimitField("search", "window_sec", func(r ratelimit.Rule) int { return r.WindowSec }, 1),
	}},
	{Key: "ratelimit.ingest", Fields: []sysField{
		ratelimitField("ingest", "limit", func(r ratelimit.Rule) int { return r.Limit }, 0),
		ratelimitField("ingest", "window_sec", func(r ratelimit.Rule) int { return r.WindowSec }, 1),
	}},
	{Key: "ratelimit.summary", Fields: []sysField{
		ratelimitField("summary", "limit", func(r ratelimit.Rule) int { return r.Limit }, 0),
		ratelimitField("summary", "window_sec", func(r ratelimit.Rule) int { return r.WindowSec }, 1),
	}},
	{Key: sessdataKey, Fields: []sysField{
		{Name: "sessdata", Kind: kindString, Default: ""},
	}},
}

func sysKeyByID(key string) (sysKey, bool) {
	for _, k := range sysKeys {
		if k.Key == key {
			return k, true
		}
	}
	return sysKey{}, false
}

func sysKeyIDs() []string {
	out := make([]string, len(sysKeys))
	for i, k := range sysKeys {
		out[i] = k.Key
	}
	return out
}

// sysFieldSpec is the client-facing field shape: bounds only, because the
// default travels once per key in defaultValue.
type sysFieldSpec struct {
	Name string   `json:"name"`
	Type string   `json:"type"`
	Min  *float64 `json:"min,omitempty"`
	Max  *float64 `json:"max,omitempty"`
	Step float64  `json:"step"`
}

// sysConfigItem is one key as the page sees it: the effective value (defaults
// overlaid by the stored row), those defaults, whether the row changes anything,
// and the bounds needed to render and pre-validate the controls.
type sysConfigItem struct {
	Key          string         `json:"key"`
	Value        map[string]any `json:"value"`
	DefaultValue map[string]any `json:"defaultValue"`
	IsOverridden bool           `json:"isOverridden"`
	UpdatedAt    *string        `json:"updatedAt"`
	Fields       []sysFieldSpec `json:"fields"`
}

// buildSysItems merges the defaults with the stored rows. Any stored field the
// schema does not declare is ignored: the consumers ignore it too, so showing it
// would promise behaviour that does not exist.
func buildSysItems(rows map[string]db.StoredConfig) []sysConfigItem {
	out := make([]sysConfigItem, 0, len(sysKeys))
	for _, spec := range sysKeys {
		defaults := spec.defaults()
		item := sysConfigItem{Key: spec.Key, DefaultValue: defaults, Fields: spec.fieldSpecs()}
		value := spec.defaults()
		row, stored := rows[spec.Key]
		if stored {
			if !row.UpdatedAt.IsZero() {
				at := row.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z07:00")
				item.UpdatedAt = &at
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(row.Value, &fields) == nil {
				for _, f := range spec.Fields {
					raw, ok := fields[f.Name]
					if !ok {
						continue
					}
					parsed, err := f.parse(raw)
					if err != nil {
						// A row the schema rejects keeps its default in the page; the
						// next save rewrites it in the declared shape.
						continue
					}
					value[f.Name] = parsed
				}
			}
		}
		// A row that merely repeats the defaults changes nothing at runtime, so
		// it is not reported as overridden; that keeps "restore default" visible
		// only where it has an effect.
		item.IsOverridden = stored && !reflect.DeepEqual(value, defaults)
		if spec.Key == sessdataKey {
			maskSessdataValue(value)
		}
		item.Value = value
		out = append(out, item)
	}
	return out
}

// maskSessdataValue is the read boundary for the Bilibili credential: a
// non-empty stored value is reduced to its display form. An empty value stays
// empty so the page can tell a cleared credential from a configured one.
func maskSessdataValue(value map[string]any) {
	if s, ok := value["sessdata"].(string); ok && s != "" {
		value["sessdata"] = "***"
	}
}

// maskedSessdata reports whether a patch still carries that display form back.
func maskedSessdata(raw json.RawMessage) bool {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return false
	}
	var s string
	return json.Unmarshal(obj["sessdata"], &s) == nil && s == "***"
}

// sysPatchError is one rejected key or field. The page maps field to a control
// label, so the message is a rule fragment and not a sentence.
type sysPatchError struct {
	Key     string `json:"key"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

var (
	errEmptyPatch     = errors.New("patch has no changes")
	errMalformedPatch = errors.New("patch body is not an object")
)

// validateSysValue checks one key's object and returns the canonical JSON to
// store. Every declared field is required: a partial object would make the
// missing sibling fall back to its default on the next read, silently reverting
// a value nobody touched.
func validateSysValue(spec sysKey, raw json.RawMessage) (json.RawMessage, []sysPatchError) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return nil, []sysPatchError{{Key: spec.Key, Message: "must be a JSON object"}}
	}
	known := make(map[string]bool, len(spec.Fields))
	for _, f := range spec.Fields {
		known[f.Name] = true
	}
	var errs []sysPatchError
	for name := range fields {
		if !known[name] {
			errs = append(errs, sysPatchError{Key: spec.Key, Field: name, Message: "is not a field of this key"})
		}
	}
	out := make(map[string]any, len(spec.Fields))
	for _, f := range spec.Fields {
		raw, ok := fields[f.Name]
		if !ok {
			errs = append(errs, sysPatchError{Key: spec.Key, Field: f.Name, Message: "is required"})
			continue
		}
		parsed, err := f.parse(raw)
		if err != nil {
			errs = append(errs, sysPatchError{Key: spec.Key, Field: f.Name, Message: err.Error()})
			continue
		}
		out[f.Name] = parsed
	}
	if len(errs) > 0 {
		return nil, errs
	}
	// Re-encode from the parsed values so numbers are stored in the declared
	// shape (an int field cannot keep 3.0 or an exponent form).
	canonical, err := json.Marshal(out)
	if err != nil {
		return nil, []sysPatchError{{Key: spec.Key, Message: "cannot encode value"}}
	}
	return canonical, nil
}

// planSysPatch validates a whole batch. Nothing is written when any key fails:
// the page reports every rejected field and the stored rows stay untouched.
func planSysPatch(body []byte) (map[string]json.RawMessage, []string, []sysPatchError, error) {
	var req struct {
		Upserts map[string]json.RawMessage `json:"upserts"`
		Resets  []string                   `json:"resets"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return nil, nil, nil, errMalformedPatch
	}
	upserts := make(map[string]json.RawMessage, len(req.Upserts))
	var errs []sysPatchError
	// Walk the schema, not the map, so the error order is stable.
	for _, spec := range sysKeys {
		raw, ok := req.Upserts[spec.Key]
		if !ok {
			continue
		}
		canonical, fieldErrs := validateSysValue(spec, raw)
		if len(fieldErrs) > 0 {
			errs = append(errs, fieldErrs...)
			continue
		}
		upserts[spec.Key] = canonical
	}
	for key := range req.Upserts {
		if _, ok := sysKeyByID(key); !ok {
			errs = append(errs, sysPatchError{Key: key, Message: "is not a managed config key"})
		}
	}

	var resets []string
	seen := make(map[string]bool, len(req.Resets))
	for _, key := range req.Resets {
		if _, ok := sysKeyByID(key); !ok {
			errs = append(errs, sysPatchError{Key: key, Message: "is not a managed config key"})
			continue
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		resets = append(resets, key)
	}
	for _, key := range resets {
		if _, dup := upserts[key]; dup {
			errs = append(errs, sysPatchError{Key: key, Message: "cannot be written and reset in the same request"})
		}
	}
	if len(errs) > 0 {
		return nil, nil, errs, nil
	}
	if len(upserts) == 0 && len(resets) == 0 {
		return nil, nil, nil, errEmptyPatch
	}
	return upserts, resets, nil, nil
}
