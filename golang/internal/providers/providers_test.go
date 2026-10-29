package providers

import "testing"

func TestFromSnapshotBuildsStubEmbedder(t *testing.T) {
	v, err := FromSnapshot(VisualSnapshot{Space: "stub_8", Driver: DriverStub, Dim: 8})
	if err != nil {
		t.Fatalf("FromSnapshot: %v", err)
	}
	if v.Space != "stub_8" || v.Embedder.Dimension() != 8 {
		t.Fatalf("space=%q dim=%d", v.Space, v.Embedder.Dimension())
	}
}

func TestSnapshotRoundTripsModel(t *testing.T) {
	v := Visual{Space: "wemm_2b_2048d", Model: Model{
		Driver: DriverLocalPython, Endpoint: "http://127.0.0.1:8102",
		Model: "tencent/WeMM-Embedding-2B", Dim: 2048, BatchSize: 32,
	}}
	snap := v.Snapshot()
	if snap.Model != v.Model.Model {
		t.Fatalf("snapshot model = %q, want %q", snap.Model, v.Model.Model)
	}
	back, err := FromSnapshot(snap)
	if err != nil {
		t.Fatalf("FromSnapshot: %v", err)
	}
	if back.Model.Model != v.Model.Model {
		t.Fatalf("round-trip model = %q, want %q", back.Model.Model, v.Model.Model)
	}
}

func TestFromSnapshotRequiresEndpointForHTTP(t *testing.T) {
	if _, err := FromSnapshot(VisualSnapshot{Space: "wemm", Driver: DriverLocalPython}); err == nil {
		t.Fatal("expected an error without an endpoint")
	}
}

func TestParseRejectsEmptyActiveModel(t *testing.T) {
	if _, err := parse([]byte(`{"models":{}}`)); err == nil {
		t.Fatal("expected an error for an empty active_model")
	}
}

func TestParseModelsAreSpaces(t *testing.T) {
	cfg, err := parse([]byte(`{"active_model":"a","models":{"a":{"driver":"stub","dim":4},"b":{"driver":"stub","dim":4}}}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(cfg.Models) != 2 || cfg.Models[cfg.ActiveModel].Dim != 4 {
		t.Fatalf("unexpected config: %+v", cfg)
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
