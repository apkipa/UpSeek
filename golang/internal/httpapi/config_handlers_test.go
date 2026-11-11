package httpapi

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"upseek/internal/db"
	"upseek/internal/retention"
	"upseek/internal/search"
)

func TestValidateSysValue(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		value string
		ok    bool
	}{
		{"retention valid", "task.retention", `{"done_days": 1, "failed_days": 90}`, true},
		{"retention zero", "task.retention", `{"done_days": 0, "failed_days": 90}`, false},
		{"retention null", "task.retention", `{"done_days": null, "failed_days": 90}`, false},
		{"retention fraction", "task.retention", `{"done_days": 1.5, "failed_days": 90}`, false},
		{"retention missing sibling", "task.retention", `{"done_days": 7}`, false},
		{"retention unknown field", "task.retention", `{"done_days": 7, "failed_days": 9, "x": 1}`, false},
		{"subtitle m zero", "search.subtitle.m", `{"m": 0}`, false},
		{"subtitle m default", "search.subtitle.m", `{"m": 2000}`, true},
		{"visual k zero", "search.visual.k", `{"k": 0}`, false},
		{"visual min valid", "search.visual.min_score", `{"min_score": 0.55}`, true},
		{"visual min zero", "search.visual.min_score", `{"min_score": 0}`, true},
		{"visual min one", "search.visual.min_score", `{"min_score": 1}`, true},
		{"visual min negative", "search.visual.min_score", `{"min_score": -0.1}`, false},
		{"visual min above one", "search.visual.min_score", `{"min_score": 1.1}`, false},
		{"visual min string", "search.visual.min_score", `{"min_score": "0.55"}`, false},
		{"visual min null", "search.visual.min_score", `{"min_score": null}`, false},
		{"ratelimit off", "ratelimit.login", `{"limit": 0, "window_sec": 60}`, true},
		{"ratelimit negative", "ratelimit.login", `{"limit": -1, "window_sec": 60}`, false},
		{"ratelimit window zero", "ratelimit.login", `{"limit": 20, "window_sec": 0}`, false},
		{"ratelimit object", "ratelimit.login", `[]`, false},
		{"bool string", "summary.auto", `{"enabled": "true"}`, false},
		{"bool valid", "summary.auto", `{"enabled": false}`, true},
		{"sessdata empty", sessdataKey, `{"sessdata": ""}`, true},
		{"sessdata string", sessdataKey, `{"sessdata": "secret"}`, true},
		{"sessdata number", sessdataKey, `{"sessdata": 1}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec, found := sysKeyByID(tc.key)
			if !found {
				t.Fatalf("key %s is not in the schema", tc.key)
			}
			canonical, errs := validateSysValue(spec, json.RawMessage(tc.value))
			if ok := len(errs) == 0; ok != tc.ok {
				t.Fatalf("ok = %v, want %v (errors: %v)", ok, tc.ok, errs)
			}
			if tc.ok && !json.Valid(canonical) {
				t.Fatalf("canonical value is not valid JSON: %s", canonical)
			}
		})
	}
}

func TestValidateSysValueCanonicalisesNumbers(t *testing.T) {
	spec, _ := sysKeyByID("search.visual.min_score")
	canonical, errs := validateSysValue(spec, json.RawMessage(`{"min_score": 0.550}`))
	if len(errs) != 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	if string(canonical) != `{"min_score":0.55}` {
		t.Fatalf("canonical = %s", canonical)
	}
}

func TestPlanSysPatch(t *testing.T) {
	upserts, resets, errs, err := planSysPatch([]byte(`{
		"upserts": {
			"ratelimit.login": {"limit": 30, "window_sec": 60},
			"summary.auto": {"enabled": true}
		},
		"resets": ["search.subtitle.m", "search.subtitle.m"]
	}`))
	if err != nil || len(errs) != 0 {
		t.Fatalf("err = %v, field errors = %v", err, errs)
	}
	if len(upserts) != 2 {
		t.Fatalf("upserts = %d", len(upserts))
	}
	if len(resets) != 1 || resets[0] != "search.subtitle.m" {
		t.Fatalf("resets = %v", resets)
	}
	if string(upserts["summary.auto"]) != `{"enabled":true}` {
		t.Fatalf("canonical = %s", upserts["summary.auto"])
	}
}

func TestPlanSysPatchRejects(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		if _, _, _, err := planSysPatch([]byte(`{}`)); !errors.Is(err, errEmptyPatch) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("malformed", func(t *testing.T) {
		if _, _, _, err := planSysPatch([]byte(`[]`)); !errors.Is(err, errMalformedPatch) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("unknown key", func(t *testing.T) {
		_, _, errs, err := planSysPatch([]byte(`{"upserts": {"ai.llm.config": {}}}`))
		if err != nil || len(errs) != 1 || errs[0].Key != "ai.llm.config" {
			t.Fatalf("err = %v, field errors = %v", err, errs)
		}
	})
	t.Run("unknown reset key", func(t *testing.T) {
		_, _, errs, err := planSysPatch([]byte(`{"resets": ["ai.visual.config"]}`))
		if err != nil || len(errs) != 1 {
			t.Fatalf("err = %v, field errors = %v", err, errs)
		}
	})
	t.Run("upsert and reset", func(t *testing.T) {
		_, _, errs, err := planSysPatch([]byte(`{"upserts": {"summary.auto": {"enabled": true}}, "resets": ["summary.auto"]}`))
		if err != nil || len(errs) != 1 || errs[0].Key != "summary.auto" {
			t.Fatalf("err = %v, field errors = %v", err, errs)
		}
	})
	t.Run("bad field", func(t *testing.T) {
		_, _, errs, err := planSysPatch([]byte(`{"upserts": {"ratelimit.login": {"limit": -1, "window_sec": 60}}}`))
		if err != nil || len(errs) != 1 || errs[0].Field != "limit" || errs[0].Message != "must be >= 0" {
			t.Fatalf("err = %v, field errors = %v", err, errs)
		}
	})
}

func TestBuildSysItems(t *testing.T) {
	at := time.Date(2026, 11, 11, 9, 30, 0, 0, time.UTC)
	rows := map[string]db.StoredConfig{
		"search.subtitle.m": {Value: json.RawMessage(`{"m": 3500}`), UpdatedAt: at},
		"summary.auto":      {Value: json.RawMessage(`{"enabled": false}`), UpdatedAt: at},
		"task.retention":    {Value: json.RawMessage(`{"done_days": 7, "failed_days": 9, "legacy": 1}`), UpdatedAt: at},
		sessdataKey:         {Value: json.RawMessage(`{"sessdata": "secret"}`), UpdatedAt: at},
	}
	items := buildSysItems(rows)
	byKey := make(map[string]sysConfigItem, len(items))
	for _, item := range items {
		byKey[item.Key] = item
	}

	subtitle := byKey["search.subtitle.m"]
	if !subtitle.IsOverridden || subtitle.Value["m"] != 3500 || subtitle.DefaultValue["m"] != search.DefaultMaxHits {
		t.Fatalf("subtitle item = %+v", subtitle)
	}
	if subtitle.UpdatedAt == nil || *subtitle.UpdatedAt != "2026-11-11T09:30:00Z" {
		t.Fatalf("updatedAt = %v", subtitle.UpdatedAt)
	}

	// A row that only repeats the defaults changes nothing at runtime.
	if auto := byKey["summary.auto"]; auto.IsOverridden {
		t.Fatalf("default-valued row reported as overridden: %+v", auto)
	}

	// Unknown stored fields are dropped; the consumers ignore them too.
	retentionItem := byKey["task.retention"]
	if retentionItem.Value["done_days"] != 7 {
		t.Fatalf("retention = %+v", retentionItem.Value)
	}
	if _, ok := retentionItem.Value["legacy"]; ok {
		t.Fatalf("unknown field leaked into the page: %+v", retentionItem.Value)
	}
	if retentionItem.DefaultValue["done_days"] != retention.DefaultDoneDays {
		t.Fatalf("defaults = %+v", retentionItem.DefaultValue)
	}

	// The credential never leaves the process; a configured value shows as ***.
	credential := byKey[sessdataKey]
	if credential.Value["sessdata"] != "***" || !credential.IsOverridden {
		t.Fatalf("credential = %+v", credential)
	}

	// A key with no row uses the defaults and is not overridden.
	login := byKey["ratelimit.login"]
	if login.IsOverridden || login.UpdatedAt != nil || login.Value["limit"] != 20 || login.Value["window_sec"] != 60 {
		t.Fatalf("login = %+v", login)
	}
}
