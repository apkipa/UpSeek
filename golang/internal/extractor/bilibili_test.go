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
	if ids.ExternalID != "BV1GJ411x7h7" || ids.PageNo != 1 {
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

func TestRegistryRenderPolymorphicDispatch(t *testing.T) {
	reg := NewRegistry([]Extractor{NewBilibili(""), NewYouTube("yt-dlp")}, nil)
	if got := reg.Render(IDs{Platform: "bilibili", ExternalID: "BV1GJ411x7h7", PageNo: 2}, 134); got != "https://www.bilibili.com/video/BV1GJ411x7h7?p=2&t=134" {
		t.Fatalf("bilibili render = %q", got)
	}
	if got := reg.Render(IDs{Platform: "bilibili", ExternalID: "BV1GJ411x7h7", PageNo: 0}, 12); got != "https://www.bilibili.com/video/BV1GJ411x7h7?p=1&t=12" {
		t.Fatalf("bilibili page clamp = %q", got)
	}
	if got := reg.Render(IDs{Platform: "youtube", ExternalID: "jNQXAC9IVRw"}, 42); got != "https://www.youtube.com/watch?v=jNQXAC9IVRw&t=42s" {
		t.Fatalf("youtube render = %q", got)
	}
	if got := reg.Render(IDs{Platform: "other", RawURL: "https://example.com/v"}, 99); got != "https://example.com/v" {
		t.Fatalf("other fallback = %q", got)
	}
	if got := (*Registry)(nil).Render(IDs{Platform: "bilibili", RawURL: "https://fallback"}, 5); got != "https://fallback" {
		t.Fatalf("nil registry fallback = %q", got)
	}
}

func TestBilibiliSecurityAndRenderFallbacks(t *testing.T) {
	b := NewBilibili("")
	unsafe := []string{
		"javascript:alert(1)",
		"http://127.0.0.1/video/BV1GJ411x7h7",
		"https://evilbilibili.com/video/BV1GJ411x7h7",
		"https://bilibili.com.evil.example/video/BV1GJ411x7h7",
	}
	for _, raw := range unsafe {
		if b.Match(raw) {
			t.Fatalf("Match(%q) = true, want false", raw)
		}
		if _, err := b.Analyze(raw); err == nil {
			t.Fatalf("Analyze(%q) succeeded, want error", raw)
		}
	}

	if got := b.Render(IDs{Platform: "bilibili", ExternalID: "up_550e8400"}, 15); got != "" {
		t.Fatalf("Render(up_*) = %q, want empty", got)
	}
	if got := b.Render(IDs{Platform: "bilibili", ExternalID: "url_abcd", RawURL: "javascript:alert(1)"}, 15); got != "" {
		t.Fatalf("Render(javascript:) = %q, want empty", got)
	}
	reg := NewRegistry([]Extractor{b}, nil)
	if got := reg.Render(IDs{Platform: "other", RawURL: "javascript:alert(1)"}, 10); got != "" {
		t.Fatalf("otherRenderer Render(javascript:) = %q, want empty", got)
	}
}
