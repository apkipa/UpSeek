package providers

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestSnapshotRoundTripsModelWithoutLeakingCredential(t *testing.T) {
	v := Visual{Space: "wemm_2b_2048d", Model: Model{
		Driver: DriverOpenAICompat, Endpoint: "http://127.0.0.1:8102",
		Credential: "sk-secret-must-not-persist",
		Model:      "tencent/WeMM-Embedding-2B", Dim: 2048, BatchSize: 32,
	}}
	snap := v.Snapshot()
	if snap.Model.Model != v.Model.Model {
		t.Fatalf("snapshot model = %q, want %q", snap.Model.Model, v.Model.Model)
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if strings.Contains(string(raw), "sk-secret") || strings.Contains(string(raw), "credential") {
		t.Fatalf("snapshot leaked credential: %s", raw)
	}
	back, err := FromSnapshot(context.Background(), nil, snap)
	if err != nil {
		t.Fatalf("FromSnapshot: %v", err)
	}
	if back.Model.Model != v.Model.Model {
		t.Fatalf("round-trip model = %q, want %q", back.Model.Model, v.Model.Model)
	}
}

func TestFromSnapshotRequiresEndpointForHTTP(t *testing.T) {
	if _, err := FromSnapshot(context.Background(), nil, VisualSnapshot{Space: "wemm", Model: Model{Driver: DriverLocalPython}}); err == nil {
		t.Fatal("expected an error without an endpoint")
	}
}

func TestParseRejectsEmptyActiveModelForVisual(t *testing.T) {
	if _, err := parse([]byte(`{"models":{}}`)); err == nil {
		t.Fatal("expected an error for an empty active_model on visual")
	}
	cfg, err := parseForKey(KeyLLM, []byte(`{"active_model":"","models":{}}`))
	if err != nil {
		t.Fatalf("KeyLLM should allow unconfigured empty state: %v", err)
	}
	if cfg.ActiveModel != "" || len(cfg.Models) != 0 {
		t.Fatalf("unexpected KeyLLM empty config: %+v", cfg)
	}
}

func TestParseModelsAreSpaces(t *testing.T) {
	cfg, err := parse([]byte(`{"active_model":"a","models":{"a":{"driver":"local_python","endpoint":"http://127.0.0.1:8102","dim":1024},"b":{"driver":"local_python","endpoint":"http://127.0.0.1:8103","dim":512}}}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(cfg.Models) != 2 || cfg.Models[cfg.ActiveModel].Dim != 1024 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestStripLegacyStubCleansPreMigrationRows(t *testing.T) {
	cleaned, changed := stripLegacyStub(KeyLLM, []byte(`{"active_model":"stub","models":{"stub":{"driver":"stub"}}}`))
	if !changed {
		t.Fatal("expected legacy stub row to be migrated")
	}
	if string(cleaned) != `{"active_model":"","models":{}}` {
		t.Fatalf("cleaned = %s", cleaned)
	}
}

func TestBailianBatchCap(t *testing.T) {
	v := Visual{Model: Model{Driver: DriverBailian, BatchSize: 32}}
	if got := v.BatchSize(); got != 10 {
		t.Fatalf("bailian batch = %d", got)
	}
	v.Model.BatchSize = 5
	if got := v.BatchSize(); got != 5 {
		t.Fatalf("bailian custom batch = %d", got)
	}
	if got := (Visual{Model: Model{Driver: DriverLocalPython}}).BatchSize(); got != 32 {
		t.Fatalf("local batch = %d", got)
	}
}

func TestParseVisionFlag(t *testing.T) {
	cfg, err := parse([]byte(`{"active_model":"v","models":{"v":{"driver":"openai_compat","endpoint":"http://x","vision":true}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Models["v"].Vision {
		t.Fatal("vision flag lost")
	}
}
