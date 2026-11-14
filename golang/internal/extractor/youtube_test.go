package extractor

import (
	"context"
	"os"
	"strings"
	"testing"
)

func TestYouTubeAnalyze(t *testing.T) {
	y := NewYouTube("yt-dlp")
	cases := map[string]string{
		"https://www.youtube.com/watch?v=jNQXAC9IVRw":   "jNQXAC9IVRw",
		"https://youtu.be/jNQXAC9IVRw?t=3":              "jNQXAC9IVRw",
		"https://www.youtube.com/shorts/jNQXAC9IVRw":    "jNQXAC9IVRw",
		"https://www.youtube.com/embed/jNQXAC9IVRw":     "jNQXAC9IVRw",
		"https://www.youtube.com/live/jNQXAC9IVRw?si=x": "jNQXAC9IVRw",
	}
	for raw, want := range cases {
		ids, err := y.Analyze(raw)
		if err != nil {
			t.Fatalf("Analyze(%q): %v", raw, err)
		}
		if ids.ExternalID != want {
			t.Fatalf("Analyze(%q) = %q, want %q", raw, ids.ExternalID, want)
		}
	}
	if !y.Match("https://www.youtube.com/@jawed") {
		t.Fatal("channel URL should match")
	}
}

func TestYouTubeSecurityAndRenderFallbacks(t *testing.T) {
	y := NewYouTube("yt-dlp")
	unsafe := []string{
		"-o /tmp/pwn",
		"--exec=id",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"http://169.254.169.254/watch?v=jNQXAC9IVRw",
		"https://evil-youtube.com/watch?v=jNQXAC9IVRw",
		"https://youtube.com.evil.example/watch?v=jNQXAC9IVRw",
	}
	for _, raw := range unsafe {
		if y.Match(raw) {
			t.Fatalf("Match(%q) = true, want false", raw)
		}
		if _, err := y.Analyze(raw); err == nil {
			t.Fatalf("Analyze(%q) succeeded, want error", raw)
		}
	}

	chURL, ok := canonicalYtChannelURL("https://m.youtube.com/@李子柒/videos?sub_confirmation=1")
	if !ok || !strings.HasPrefix(chURL, "https://www.youtube.com/@") || strings.Contains(chURL, "?") {
		t.Fatalf("canonicalYtChannelURL = (%q, %v)", chURL, ok)
	}
	if !y.Match("https://www.youtube.com/@李子柒/videos") {
		t.Fatal("unicode @handle channel URL should Match")
	}

	if got := y.RenderURL("", 30); got != "" {
		t.Fatalf("RenderURL(empty) = %q, want empty", got)
	}
	if got := y.RenderURL("javascript:alert(1)", 30); got != "" {
		t.Fatalf("RenderURL(javascript:) = %q, want empty", got)
	}
	if tokens := y.SearchTokens("https://youtu.be/jNQXAC9IVRw?t=3"); len(tokens) != 1 || tokens[0] != "jNQXAC9IVRw" {
		t.Fatalf("SearchTokens(yt) = %v", tokens)
	}
}

func TestParseVTT(t *testing.T) {
	raw := []byte("WEBVTT\n\n00:00:01.200 --> 00:00:03.360\nAll right, so here we are,\nin front of the\nelephants\n\n00:00:04.000 --> 00:00:05.000\n<v jawed>Hello &amp; welcome</v>\n")
	segs := parseVTT(raw)
	if len(segs) != 2 {
		t.Fatalf("segments = %d, want 2", len(segs))
	}
	if segs[0].StartMs != 1200 || segs[0].EndMs != 3360 {
		t.Fatalf("first cue = %d..%d", segs[0].StartMs, segs[0].EndMs)
	}
	if segs[0].Text != "All right, so here we are, in front of the elephants" {
		t.Fatalf("first text = %q", segs[0].Text)
	}
	if segs[1].Text != "Hello & welcome" {
		t.Fatalf("second text = %q", segs[1].Text)
	}
}

func TestParseSRV3AndJSON3(t *testing.T) {
	srv := []byte(`<timedtext><body><p t="1200" d="2160"><s>All right</s><s>, so here we are</s></p><p t="4000" d="1000">Hello</p></body></timedtext>`)
	segs, err := parseSRV3(srv)
	if err != nil || len(segs) != 2 {
		t.Fatalf("srv3: %v %d", err, len(segs))
	}
	if segs[0].Text != "All right, so here we are" || segs[0].StartMs != 1200 {
		t.Fatalf("srv3 first = %+v", segs[0])
	}

	js := []byte(`{"events":[{"tStartMs":1200,"dDurationMs":2160,"segs":[{"utf8":"All right"},{"utf8":", so here we are"}]}]}`)
	segs, err = parseJSON3(js)
	if err != nil || len(segs) != 1 {
		t.Fatalf("json3: %v %d", err, len(segs))
	}
	if segs[0].Text != "All right, so here we are" {
		t.Fatalf("json3 text = %q", segs[0].Text)
	}
}

func TestPickYtStreams(t *testing.T) {
	formats := []ytFormat{
		{FormatID: "a", URL: "a", Protocol: "https", VCodec: "none", ACodec: "opus", ABR: 50},
		{FormatID: "b", URL: "b", Protocol: "https", VCodec: "none", ACodec: "mp4a", ABR: 130},
		{FormatID: "hls", URL: "hls", Protocol: "m3u8_native", VCodec: "avc1", ACodec: "none", Height: 240},
		{FormatID: "v144", URL: "v144", Protocol: "https", VCodec: "avc1.4D400B", ACodec: "none", Height: 144},
		{FormatID: "v360", URL: "v360", Protocol: "https", VCodec: "avc1.4D401E", ACodec: "none", Height: 360},
		{FormatID: "v720", URL: "v720", Protocol: "https", VCodec: "avc1.4D401F", ACodec: "none", Height: 720},
	}
	if got := pickYtAudio(formats); got.FormatID != "b" {
		t.Fatalf("audio = %s", got.FormatID)
	}
	if got := pickYtVideo(formats); got.FormatID != "v360" {
		t.Fatalf("video = %s", got.FormatID)
	}
}

// TestLiveYouTube hits the network; run with UPSEEK_LIVE_YOUTUBE=1 and a
// UPSEEK_YTDLP path to verify the real service contract.
func TestLiveYouTube(t *testing.T) {
	if os.Getenv("UPSEEK_LIVE_YOUTUBE") == "" {
		t.Skip("UPSEEK_LIVE_YOUTUBE not set")
	}
	y := NewYouTube(os.Getenv("UPSEEK_YTDLP"))
	ctx := context.Background()
	ids, err := y.Analyze("https://www.youtube.com/watch?v=jNQXAC9IVRw")
	if err != nil {
		t.Fatal(err)
	}
	meta, err := y.Meta(ctx, ids)
	if err != nil {
		t.Fatalf("meta: %v", err)
	}
	if meta.Title == "" || meta.DurationSec == 0 || meta.OwnerUID == "" {
		t.Fatalf("meta incomplete: %+v", meta)
	}
	streams, err := y.Streams(ctx, ids)
	if err != nil {
		t.Fatalf("streams: %v", err)
	}
	if streams.Audio.URL == "" || streams.Video.URL == "" {
		t.Fatalf("streams empty: %+v", streams)
	}
	if strings.Contains(streams.Video.URL, "manifest.googlevideo") {
		t.Fatalf("video URL is an HLS manifest, not a direct stream: %s", streams.Video.URL)
	}
	segs, state, err := y.Subtitles(ctx, ids)
	if err != nil {
		t.Fatalf("subtitles: %v", err)
	}
	t.Logf("meta=%q dur=%d owner=%s audio=%.40s video=%.40s cc=%s segs=%d",
		meta.Title, meta.DurationSec, meta.OwnerUID, streams.Audio.URL, streams.Video.URL, state, len(segs))
}
