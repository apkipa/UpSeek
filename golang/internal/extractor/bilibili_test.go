package extractor

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestBilibiliLive(t *testing.T) {
	if os.Getenv("UPSEEK_LIVE_BILIBILI") == "" {
		t.Skip("set UPSEEK_LIVE_BILIBILI=1 to hit the real API")
	}
	b := NewBilibili("")
	ids, err := b.Analyze("https://www.bilibili.com/video/BV1GJ411x7h7?p=1")
	if err != nil {
		t.Fatalf("analyze: %v", err)
	}
	if ids.BVID != "BV1GJ411x7h7" || ids.PageNo != 1 {
		t.Fatalf("ids %+v", ids)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	meta, err := b.Meta(ctx, ids)
	if err != nil {
		t.Fatalf("meta: %v", err)
	}
	if meta.Title == "" || meta.DurationSec == 0 {
		t.Fatalf("meta %+v", meta)
	}
	t.Logf("meta: title=%q dur=%d owner=%q cover=%v", meta.Title, meta.DurationSec, meta.OwnerName, meta.CoverURL != "")

	streams, err := b.Streams(ctx, ids)
	if err != nil {
		t.Fatalf("streams: %v", err)
	}
	if streams.Audio.URL == "" || streams.Video.URL == "" {
		t.Fatalf("streams empty")
	}
	t.Logf("audio=%s", streams.Audio.URL[:min(len(streams.Audio.URL), 80)])
	t.Logf("video=%s", streams.Video.URL[:min(len(streams.Video.URL), 80)])

	if _, state, err := b.Subtitles(ctx, ids); err != nil {
		t.Fatalf("subtitles: %v", err)
	} else {
		t.Logf("subtitles state=%s", state)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func TestBilibiliDynamicSessdata(t *testing.T) {
	v := "first"
	b := NewBilibiliDynamic(func() string { return v })
	if got := b.sess(); got != "first" {
		t.Fatalf("sess = %q", got)
	}
	v = "second"
	if got := b.sess(); got != "second" {
		t.Fatalf("hot sess = %q", got)
	}
	if static := NewBilibili("fixed"); static.sess() != "fixed" {
		t.Fatalf("static constructor broken")
	}
}
