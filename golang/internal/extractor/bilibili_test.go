package extractor

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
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
	if got := reg.RenderURL("bilibili", "https://www.bilibili.com/video/BV1GJ411x7h7?p=2", 134); got != "https://www.bilibili.com/video/BV1GJ411x7h7?p=2&t=134" {
		t.Fatalf("bilibili render = %q", got)
	}
	if got := reg.RenderURL("bilibili", "https://www.bilibili.com/video/BV1GJ411x7h7", 12); got != "https://www.bilibili.com/video/BV1GJ411x7h7?p=1&t=12" {
		t.Fatalf("bilibili page clamp = %q", got)
	}
	if got := reg.RenderURL("bilibili", "https://www.bilibili.com/video/av170001?p=3", 20); got != "https://www.bilibili.com/video/BV17x411w7KC?p=3&t=20" {
		t.Fatalf("bilibili av render = %q", got)
	}
	if got := reg.RenderURL("youtube", "https://youtu.be/jNQXAC9IVRw", 42); got != "https://www.youtube.com/watch?v=jNQXAC9IVRw&t=42s" {
		t.Fatalf("youtube render = %q", got)
	}
	if got := reg.RenderURL("other", "https://example.com/v", 99); got != "https://example.com/v" {
		t.Fatalf("other fallback = %q", got)
	}
	if got := (*Registry)(nil).RenderURL("bilibili", "https://fallback", 5); got != "https://fallback" {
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

	if got := b.RenderURL("", 15); got != "" {
		t.Fatalf("RenderURL(empty) = %q, want empty", got)
	}
	if got := b.RenderURL("javascript:alert(1)", 15); got != "" {
		t.Fatalf("RenderURL(javascript:) = %q, want empty", got)
	}
	reg := NewRegistry([]Extractor{b}, nil)
	if got := reg.RenderURL("other", "javascript:alert(1)", 10); got != "" {
		t.Fatalf("otherRenderer RenderURL(javascript:) = %q, want empty", got)
	}
}

func TestBilibiliAVBVBijectionAndSearchTokens(t *testing.T) {
	pairs := []struct {
		bvid string
		aid  int64
	}{
		{"BV17x411w7KC", 170001},
		{"BV1GJ411x7h7", 80433022},
		{"BV1FqpfzkEVS", 115240247298097},
		{"BV1QNRVBZEGS", 116501273117755},
	}
	for _, p := range pairs {
		gotAID, ok := BVToAV(p.bvid)
		if !ok || gotAID != p.aid {
			t.Fatalf("BVToAV(%q) = (%d, %v), want (%d, true)", p.bvid, gotAID, ok, p.aid)
		}
		gotBV, ok := AVToBV(p.aid)
		if !ok || gotBV != p.bvid {
			t.Fatalf("AVToBV(%d) = (%q, %v), want (%q, true)", p.aid, gotBV, ok, p.bvid)
		}
	}

	b := NewBilibili("")
	ids, err := b.Analyze("https://www.bilibili.com/video/av170001?p=2&spm_id_from=333.999")
	if err != nil {
		t.Fatalf("Analyze(av170001): %v", err)
	}
	if ids.ExternalID != "BV17x411w7KC" || ids.PageNo != 2 || ids.CanonicalURL != "https://www.bilibili.com/video/BV17x411w7KC?p=2" {
		t.Fatalf("Analyze(av170001) = %+v", ids)
	}
	if sk := SourceKey(ids, Meta{PartID: "27446949"}); sk != "BV17x411w7KC:27446949" {
		t.Fatalf("SourceKey = %q", sk)
	}

	reg := NewRegistry([]Extractor{b, NewYouTube("yt-dlp")}, nil)
	tokens := reg.SearchTokens("https://www.bilibili.com/video/BV17x411w7KC")
	if len(tokens) != 2 || tokens[0] != "BV17x411w7KC" || tokens[1] != "av170001" {
		t.Fatalf("SearchTokens(bili) = %v", tokens)
	}
	pageTokens := reg.SearchTokens("https://www.bilibili.com/video/BV17x411w7KC?p=2")
	if len(pageTokens) != 3 || pageTokens[0] != "BV17x411w7KC?p=2" || pageTokens[1] != "BV17x411w7KC" {
		t.Fatalf("SearchTokens(bili p=2) = %v", pageTokens)
	}
	resolved, err := reg.ResolveFetchIDs("bilibili", "https://www.bilibili.com/video/BV17x411w7KC?p=2", map[string]any{
		"cid": "27446949",
	})
	if err != nil {
		t.Fatalf("ResolveFetchIDs: %v", err)
	}
	if resolved.ExternalID != "BV17x411w7KC" || resolved.PartID != "27446949" || resolved.PageNo != 2 {
		t.Fatalf("ResolveFetchIDs = %+v", resolved)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBilibiliPreviewOwnerAndViewCache(t *testing.T) {
	var hits atomic.Int32
	b := NewBilibili("")
	b.hc = &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			hits.Add(1)
			body := `{"code":0,"data":{"bvid":"BV1GJ411x7h7","title":"Multi Part","pic":"https://i0.hdslb.com/cover.jpg","duration":120,"owner":{"mid":123456,"name":"测试UP"},"pages":[{"cid":1001,"page":1,"part":"第一集","duration":60},{"cid":1002,"page":2,"part":"第二集","duration":60}]}}`
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(body)),
				Header:     make(http.Header),
			}, nil
		}),
	}

	items, err := b.Preview(context.Background(), "https://www.bilibili.com/video/BV1GJ411x7h7", 20)
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if len(items) != 2 || items[0].OwnerName != "测试UP" || items[0].OwnerUID != "123456" || items[0].OwnerSpaceURL != "https://space.bilibili.com/123456" {
		t.Fatalf("unexpected preview items: %+v", items)
	}

	for _, pageURL := range []string{items[0].SourceURL, items[1].SourceURL} {
		ids, err := b.Analyze(pageURL)
		if err != nil {
			t.Fatalf("Analyze(%s): %v", pageURL, err)
		}
		meta, err := b.Meta(context.Background(), ids)
		if err != nil {
			t.Fatalf("Meta(%s): %v", pageURL, err)
		}
		if meta.OwnerName != "测试UP" || meta.PartTitle == "" {
			t.Fatalf("unexpected meta for %s: %+v", pageURL, meta)
		}
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("view HTTP calls = %d, want 1 (cached across Preview + multi-part Meta)", got)
	}
}
