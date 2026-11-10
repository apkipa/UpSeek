package db

import (
	"reflect"
	"testing"
)

func TestNormalizeTags(t *testing.T) {
	got := NormalizeTags([]string{"  Redis ", "", "redis", "分布式锁", "REDIS  "})
	want := []string{"Redis", "分布式锁"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}

	if NormalizeTags(nil) != nil || NormalizeTags([]string{" ", ""}) != nil {
		t.Fatal("empty input must stay nil so the column is written as NULL")
	}
}
