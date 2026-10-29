package httpapi

import (
	"encoding/json"
	"testing"
)

func rawMap(pairs map[string]string) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(pairs))
	for k, v := range pairs {
		out[k] = json.RawMessage(v)
	}
	return out
}

func TestValidateSysConfig(t *testing.T) {
	cases := []struct {
		name string
		key  string
		m    map[string]string
		ok   bool
	}{
		{"retention valid", "task.retention", map[string]string{"done_days": "1", "failed_days": "90"}, true},
		{"retention zero", "task.retention", map[string]string{"done_days": "0", "failed_days": "90"}, false},
		{"retention null", "task.retention", map[string]string{"done_days": "null", "failed_days": "90"}, false},
		{"retention fraction", "task.retention", map[string]string{"done_days": "1.5"}, false},
		{"subtitle m zero", "search.subtitle.m", map[string]string{"m": "0"}, false},
		{"visual k zero", "search.visual.k", map[string]string{"k": "0"}, false},
		{"visual min valid", "search.visual.min_score", map[string]string{"min_score": "0.55"}, true},
		{"visual min zero", "search.visual.min_score", map[string]string{"min_score": "0"}, true},
		{"visual min one", "search.visual.min_score", map[string]string{"min_score": "1"}, true},
		{"visual min negative", "search.visual.min_score", map[string]string{"min_score": "-0.1"}, false},
		{"visual min above one", "search.visual.min_score", map[string]string{"min_score": "1.1"}, false},
		{"visual min string", "search.visual.min_score", map[string]string{"min_score": "\"0.55\""}, false},
		{"visual min null", "search.visual.min_score", map[string]string{"min_score": "null"}, false},
		{"ratelimit off", "ratelimit.login", map[string]string{"limit": "0", "window_sec": "60"}, true},
		{"ratelimit negative", "ratelimit.login", map[string]string{"limit": "-1"}, false},
		{"ratelimit window zero", "ratelimit.login", map[string]string{"window_sec": "0"}, false},
		{"bool string", "summary.auto", map[string]string{"enabled": "\"true\""}, false},
		{"sessdata null", "extractor.bilibili", map[string]string{"sessdata": "null"}, false},
		{"sessdata empty", "extractor.bilibili", map[string]string{"sessdata": "\"\""}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateSysConfig(tc.key, rawMap(tc.m))
			if (err == nil) != tc.ok {
				t.Fatalf("validateSysConfig() error = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

func TestMaskSessdata(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"secret", `{"sessdata":"secret"}`, `{"sessdata":"***"}`},
		{"empty", `{"sessdata":""}`, `{"sessdata":""}`},
		{"absent", `{"other":1}`, `{"other":1}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := string(maskSessdata(json.RawMessage(tc.in)))
			if got != tc.want {
				t.Fatalf("maskSessdata() = %s, want %s", got, tc.want)
			}
		})
	}
}
