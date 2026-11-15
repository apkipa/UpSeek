package extractor

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"upseek/internal/retry"
	"upseek/internal/subtitle"
	"upseek/internal/throttle"
)

// YouTube wraps yt-dlp: DESIGN_v2 2.2 specifies -J --no-playlist --skip-download
// for metadata and manual CC subtitles, with the stream split coming from
// yt-dlp's formats[].
const (
	ytdlpTTL  = 10 * time.Minute
	ytMaxEdge = 360
)

var (
	ytVideoIDRe     = regexp.MustCompile(`^[A-Za-z0-9_-]{11}$`)
	ytVideoRe       = regexp.MustCompile(`(?:v=|youtu\.be/|/shorts/|/embed/|/live/)([A-Za-z0-9_-]{11})`)
	ytChannelPathRe = regexp.MustCompile(`^/(?:@[^/]+|(?:channel|c|user)/[^/]+)(?:/(?:videos|shorts|streams|featured))?/?$`)
)

func parseYouTubeURL(rawURL string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, false
	}
	switch strings.ToLower(u.Hostname()) {
	case "youtube.com", "www.youtube.com", "m.youtube.com", "music.youtube.com", "youtu.be", "www.youtu.be":
		return u, true
	default:
		return nil, false
	}
}

func extractYtVideoID(u *url.URL) string {
	if u == nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "youtu.be" || host == "www.youtu.be" {
		seg := strings.TrimPrefix(u.Path, "/")
		if i := strings.IndexByte(seg, '/'); i >= 0 {
			seg = seg[:i]
		}
		if ytVideoIDRe.MatchString(seg) {
			return seg
		}
		return ""
	}
	if v := u.Query().Get("v"); ytVideoIDRe.MatchString(v) {
		return v
	}
	for _, prefix := range []string{"/shorts/", "/embed/", "/live/", "/v/"} {
		if strings.HasPrefix(u.Path, prefix) {
			seg := strings.TrimPrefix(u.Path, prefix)
			if i := strings.IndexByte(seg, '/'); i >= 0 {
				seg = seg[:i]
			}
			if ytVideoIDRe.MatchString(seg) {
				return seg
			}
		}
	}
	return ""
}

func canonicalYtChannelURL(rawURL string) (string, bool) {
	u, ok := parseYouTubeURL(rawURL)
	if !ok {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "youtu.be" || host == "www.youtu.be" {
		return "", false
	}
	if !ytChannelPathRe.MatchString(u.Path) {
		return "", false
	}
	return (&url.URL{
		Scheme: "https",
		Host:   "www.youtube.com",
		Path:   u.Path,
	}).String(), true
}

type YouTube struct {
	bin string
	hc  *http.Client
	lim *throttle.Limiter

	mu    sync.Mutex
	cache map[string]ytCache
}

type ytCache struct {
	info ytInfo
	exp  time.Time
}

func NewYouTube(bin string) *YouTube {
	if bin == "" {
		bin = "yt-dlp"
	}
	return &YouTube{bin: bin, hc: &http.Client{Timeout: 60 * time.Second}, lim: throttle.New(1, 1), cache: map[string]ytCache{}}
}

func (y *YouTube) Platform() string { return "youtube" }

func (y *YouTube) Match(rawURL string) bool {
	u, ok := parseYouTubeURL(rawURL)
	if !ok {
		return false
	}
	if extractYtVideoID(u) != "" {
		return true
	}
	_, chanOK := canonicalYtChannelURL(rawURL)
	return chanOK
}

func (y *YouTube) Analyze(rawURL string) (IDs, error) {
	u, ok := parseYouTubeURL(rawURL)
	if !ok {
		return IDs{}, fmt.Errorf("not a valid youtube URL: %q", rawURL)
	}
	id := extractYtVideoID(u)
	if id == "" {
		return IDs{}, fmt.Errorf("no youtube video id in %q", rawURL)
	}
	return IDs{
		Platform:     "youtube",
		ExternalID:   id,
		PartID:       id,
		PageNo:       1,
		CanonicalURL: "https://www.youtube.com/watch?v=" + id,
		RawURL:       strings.TrimSpace(rawURL),
	}, nil
}

func (y *YouTube) SearchTokens(rawURL string) []string {
	ids, err := y.Analyze(rawURL)
	if err != nil || ids.ExternalID == "" {
		return nil
	}
	return []string{ids.ExternalID}
}

func (y *YouTube) Meta(ctx context.Context, ids IDs) (Meta, error) {
	info, err := y.infoFor(ctx, ids.ExternalID)
	if err != nil {
		return Meta{}, err
	}
	m := Meta{
		PartID:        ids.ExternalID,
		Title:         info.Title,
		Description:   info.Description,
		DurationSec:   info.durationSec(),
		CoverURL:      info.Thumbnail,
		OwnerUID:      info.ChannelID,
		OwnerName:     firstNonEmpty(info.Channel, info.Uploader),
		OwnerSpaceURL: ytChannelURL(info.ChannelID),
		Tags:          info.Tags,
	}
	if info.UploadDate != "" {
		if t, perr := time.Parse("20060102", info.UploadDate); perr == nil {
			m.PubTime = &t
		}
	}
	return m, nil
}

func (y *YouTube) Streams(ctx context.Context, ids IDs) (Streams, error) {
	info, err := y.infoFor(ctx, ids.ExternalID)
	if err != nil {
		return Streams{}, err
	}
	audio := pickYtAudio(info.Formats)
	if audio.URL == "" {
		return Streams{}, errors.New("youtube: no audio-only format")
	}
	video := pickYtVideo(info.Formats)
	if video.URL == "" {
		return Streams{}, errors.New("youtube: no video-only format at or below 360p")
	}
	return Streams{
		Audio: Stream{URL: audio.URL, Headers: mergeYtHeaders(info.HTTPHeaders, audio.HTTPHeaders)},
		Video: Stream{URL: video.URL, Headers: mergeYtHeaders(info.HTTPHeaders, video.HTTPHeaders)},
	}, nil
}

func (y *YouTube) Subtitles(ctx context.Context, ids IDs) ([]subtitle.Segment, CCState, error) {
	info, err := y.infoFor(ctx, ids.ExternalID)
	if err != nil {
		return nil, CCUnknown, err
	}
	if len(info.Subtitles) == 0 {
		return nil, CCAbsent, nil
	}
	lang := "en"
	if _, ok := info.Subtitles[lang]; !ok {
		langs := make([]string, 0, len(info.Subtitles))
		for k := range info.Subtitles {
			langs = append(langs, k)
		}
		sort.Strings(langs)
		lang = langs[0]
	}
	sub := pickYtSub(info.Subtitles[lang])
	if sub.URL == "" {
		return nil, CCUnknown, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sub.URL, nil)
	if err != nil {
		return nil, CCUnknown, err
	}
	req.Header.Set("User-Agent", biliUA)
	resp, err := y.hc.Do(req)
	if err != nil {
		return nil, CCUnknown, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, CCUnknown, fmt.Errorf("youtube subtitles: http %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, CCUnknown, err
	}
	segs, err := parseYtSubtitles(sub.Ext, raw)
	if err != nil {
		return nil, CCUnknown, err
	}
	if len(segs) == 0 {
		return nil, CCAbsent, nil
	}
	return segs, CCFound, nil
}

func (y *YouTube) RenderURL(sourceURL string, sec int) string {
	ids, err := y.Analyze(sourceURL)
	if err != nil || !ytVideoIDRe.MatchString(ids.ExternalID) {
		trimmed := strings.TrimSpace(sourceURL)
		if IsHTTPURL(trimmed) {
			return trimmed
		}
		return ""
	}
	return fmt.Sprintf("https://www.youtube.com/watch?v=%s&t=%ds", ids.ExternalID, max(sec, 0))
}

// Preview returns the video itself or the newest entries of a channel page.
func (y *YouTube) Preview(ctx context.Context, rawURL string, limit int) ([]PreviewItem, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	if chanURL, ok := canonicalYtChannelURL(rawURL); ok {
		return y.previewChannel(ctx, chanURL, limit)
	}
	ids, err := y.Analyze(rawURL)
	if err != nil {
		return nil, err
	}
	meta, err := y.Meta(ctx, ids)
	if err != nil {
		return nil, err
	}
	return []PreviewItem{{
		SourceURL:     "https://www.youtube.com/watch?v=" + ids.ExternalID,
		SourceKey:     ids.ExternalID,
		Title:         meta.Title,
		DurationSec:   meta.DurationSec,
		CoverURL:      meta.CoverURL,
		OwnerName:     meta.OwnerName,
		OwnerUID:      meta.OwnerUID,
		OwnerSpaceURL: meta.OwnerSpaceURL,
	}}, nil
}

func (y *YouTube) previewChannel(ctx context.Context, chanURL string, limit int) ([]PreviewItem, error) {
	out, err := y.run(ctx, "-J", "--flat-playlist", "--playlist-end", strconv.Itoa(limit), "--", chanURL)
	if err != nil {
		return nil, err
	}
	var pl struct {
		Channel    string `json:"channel"`
		Uploader   string `json:"uploader"`
		ChannelID  string `json:"channel_id"`
		UploaderID string `json:"uploader_id"`
		Entries    []struct {
			ID         string      `json:"id"`
			Title      string      `json:"title"`
			URL        string      `json:"url"`
			Duration   json.Number `json:"duration"`
			Thumbnails []struct {
				URL string `json:"url"`
			} `json:"thumbnails"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(out, &pl); err != nil {
		return nil, err
	}
	ownerName := firstNonEmpty(pl.Channel, pl.Uploader)
	ownerUID := firstNonEmpty(pl.ChannelID, pl.UploaderID)
	ownerSpace := ytChannelURL(pl.ChannelID)
	if ownerSpace == "" {
		ownerSpace = chanURL
	}
	items := make([]PreviewItem, 0, len(pl.Entries))
	for _, e := range pl.Entries {
		id := e.ID
		if id == "" {
			if m := ytVideoRe.FindStringSubmatch(e.URL); m != nil {
				id = m[1]
			}
		}
		if id == "" {
			continue
		}
		dur, _ := strconv.ParseFloat(e.Duration.String(), 64)
		cover := ""
		if len(e.Thumbnails) > 0 {
			cover = e.Thumbnails[len(e.Thumbnails)-1].URL
		}
		items = append(items, PreviewItem{
			SourceURL:     "https://www.youtube.com/watch?v=" + id,
			SourceKey:     id,
			Title:         e.Title,
			DurationSec:   int(dur),
			CoverURL:      cover,
			OwnerName:     ownerName,
			OwnerUID:      ownerUID,
			OwnerSpaceURL: ownerSpace,
		})
	}
	return items, nil
}

type ytFormat struct {
	FormatID    string            `json:"format_id"`
	URL         string            `json:"url"`
	VCodec      string            `json:"vcodec"`
	ACodec      string            `json:"acodec"`
	Ext         string            `json:"ext"`
	Protocol    string            `json:"protocol"`
	Height      int               `json:"height"`
	ABR         float64           `json:"abr"`
	HTTPHeaders map[string]string `json:"http_headers"`
}

type ytSub struct {
	Ext  string `json:"ext"`
	URL  string `json:"url"`
	Name string `json:"name"`
}

type ytInfo struct {
	ID          string             `json:"id"`
	Title       string             `json:"title"`
	Description string             `json:"description"`
	Duration    json.Number        `json:"duration"`
	Thumbnail   string             `json:"thumbnail"`
	ChannelID   string             `json:"channel_id"`
	Channel     string             `json:"channel"`
	Uploader    string             `json:"uploader"`
	UploadDate  string             `json:"upload_date"`
	Tags        []string           `json:"tags"`
	Subtitles   map[string][]ytSub `json:"subtitles"`
	Formats     []ytFormat         `json:"formats"`
	HTTPHeaders map[string]string  `json:"http_headers"`
}

func (i ytInfo) durationSec() int {
	v, err := strconv.ParseFloat(i.Duration.String(), 64)
	if err != nil {
		return 0
	}
	return int(v)
}

func (y *YouTube) infoFor(ctx context.Context, videoID string) (ytInfo, error) {
	if !ytVideoIDRe.MatchString(videoID) {
		return ytInfo{}, fmt.Errorf("youtube: invalid video id %q", videoID)
	}
	y.mu.Lock()
	e, ok := y.cache[videoID]
	y.mu.Unlock()
	if ok && time.Now().Before(e.exp) {
		return e.info, nil
	}
	out, err := y.run(ctx, "-J", "--no-playlist", "--skip-download", "--",
		"https://www.youtube.com/watch?v="+videoID)
	if err != nil {
		return ytInfo{}, err
	}
	var info ytInfo
	if err := json.Unmarshal(out, &info); err != nil {
		return ytInfo{}, fmt.Errorf("youtube: decode yt-dlp json: %w", err)
	}
	now := time.Now()
	y.mu.Lock()
	for k, v := range y.cache {
		if !now.Before(v.exp) {
			delete(y.cache, k)
		}
	}
	y.cache[videoID] = ytCache{info: info, exp: now.Add(ytdlpTTL)}
	y.mu.Unlock()
	return info, nil
}

func (y *YouTube) run(ctx context.Context, args ...string) ([]byte, error) {
	if err := y.lim.Wait(ctx); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, y.bin, args...)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			msg := strings.TrimSpace(string(ee.Stderr))
			if strings.Contains(msg, "429") || strings.Contains(strings.ToLower(msg), "too many requests") {
				return nil, retry.After(fmt.Errorf("yt-dlp: %s", msg), 0)
			}
			return nil, fmt.Errorf("yt-dlp: %s", msg)
		}
		return nil, fmt.Errorf("yt-dlp: %w", err)
	}
	return out, nil
}

func pickYtAudio(formats []ytFormat) ytFormat {
	var best ytFormat
	for _, f := range formats {
		if f.URL == "" || !directProtocol(f.Protocol) || f.VCodec != "none" || f.ACodec == "" || f.ACodec == "none" {
			continue
		}
		if f.ABR > best.ABR {
			best = f
		}
	}
	return best
}

func pickYtVideo(formats []ytFormat) ytFormat {
	var best ytFormat
	for _, f := range formats {
		if f.URL == "" || !directProtocol(f.Protocol) || f.ACodec != "none" || f.VCodec == "" || f.VCodec == "none" {
			continue
		}
		if f.Height <= 0 || f.Height > ytMaxEdge {
			continue
		}
		switch {
		case best.FormatID == "":
			best = f
		case f.Height > best.Height:
			best = f
		case f.Height == best.Height && strings.HasPrefix(f.VCodec, "avc") && !strings.HasPrefix(best.VCodec, "avc"):
			best = f
		}
	}
	return best
}

// directProtocol keeps only progressive http(s) URLs: the S3 downloader speaks
// Range, not HLS/DASH manifests.
func directProtocol(p string) bool {
	return p == "https" || p == "http"
}

func pickYtSub(subs []ytSub) ytSub {
	prefer := []string{"vtt", "srv3", "json3", "srt", "srv1"}
	for _, ext := range prefer {
		for _, s := range subs {
			if s.Ext == ext && s.URL != "" {
				return s
			}
		}
	}
	for _, s := range subs {
		if s.URL != "" {
			return s
		}
	}
	return ytSub{}
}

func mergeYtHeaders(base, format map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range format {
		out[k] = v
	}
	if out["User-Agent"] == "" {
		out["User-Agent"] = biliUA
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// parseYtSubtitles dispatches on the subtitle format yt-dlp offered.
func parseYtSubtitles(ext string, raw []byte) ([]subtitle.Segment, error) {
	switch ext {
	case "vtt":
		return parseVTT(raw), nil
	case "srv3", "srv2", "srv1":
		return parseSRV3(raw)
	case "json3":
		return parseJSON3(raw)
	default:
		return parseVTT(raw), nil
	}
}

var vttCueRe = regexp.MustCompile(`^\s*(\d{1,2}:\d{2}:\d{2}\.\d{3}|\d{2}:\d{2}\.\d{3})\s+-->\s+(\d{1,2}:\d{2}:\d{2}\.\d{3}|\d{2}:\d{2}\.\d{3})`)

func parseVTT(raw []byte) []subtitle.Segment {
	lines := strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	var (
		segs  []subtitle.Segment
		start int64 = -1
		end   int64
		text  []string
	)
	flush := func() {
		if start < 0 {
			return
		}
		s := cleanYTText(strings.Join(text, " "))
		if s != "" {
			segs = append(segs, subtitle.Segment{StartMs: start, EndMs: end, Text: s})
		}
		start, text = -1, nil
	}
	for _, line := range lines {
		if m := vttCueRe.FindStringSubmatch(line); m != nil {
			flush()
			start = vttMillis(m[1])
			end = vttMillis(m[2])
			continue
		}
		if strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		if start >= 0 {
			text = append(text, strings.TrimSpace(line))
		}
	}
	flush()
	return segs
}

func vttMillis(s string) int64 {
	parts := strings.Split(s, ":")
	var h, m int64
	sec := parts[len(parts)-1]
	if len(parts) >= 3 {
		h, _ = strconv.ParseInt(parts[0], 10, 64)
		m, _ = strconv.ParseInt(parts[1], 10, 64)
	} else if len(parts) == 2 {
		m, _ = strconv.ParseInt(parts[0], 10, 64)
	}
	var ms int64
	if i := strings.IndexByte(sec, '.'); i >= 0 {
		frac := sec[i+1:]
		for len(frac) < 3 {
			frac += "0"
		}
		ms, _ = strconv.ParseInt(frac[:3], 10, 64)
		sec = sec[:i]
	}
	sv, _ := strconv.ParseInt(sec, 10, 64)
	return h*3600000 + m*60000 + sv*1000 + ms
}

type srv3Doc struct {
	Body struct {
		P []struct {
			T int64 `xml:"t,attr"`
			D int64 `xml:"d,attr"`
			S []struct {
				Text string `xml:",chardata"`
			} `xml:"s"`
			Text string `xml:",chardata"`
		} `xml:"p"`
	} `xml:"body"`
}

func parseSRV3(raw []byte) ([]subtitle.Segment, error) {
	var doc srv3Doc
	if err := xml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	segs := make([]subtitle.Segment, 0, len(doc.Body.P))
	for _, p := range doc.Body.P {
		var b strings.Builder
		for _, s := range p.S {
			b.WriteString(s.Text)
		}
		if b.Len() == 0 {
			b.WriteString(p.Text)
		}
		txt := cleanYTText(b.String())
		if txt == "" {
			continue
		}
		segs = append(segs, subtitle.Segment{StartMs: p.T, EndMs: p.T + p.D, Text: txt})
	}
	return segs, nil
}

type json3Doc struct {
	Events []struct {
		TStartMs    int64 `json:"tStartMs"`
		DDurationMs int64 `json:"dDurationMs"`
		Segs        []struct {
			UTF8 string `json:"utf8"`
		} `json:"segs"`
	} `json:"events"`
}

func parseJSON3(raw []byte) ([]subtitle.Segment, error) {
	var doc json3Doc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	segs := make([]subtitle.Segment, 0, len(doc.Events))
	for _, e := range doc.Events {
		var b strings.Builder
		for _, s := range e.Segs {
			b.WriteString(s.UTF8)
		}
		txt := cleanYTText(b.String())
		if txt == "" {
			continue
		}
		segs = append(segs, subtitle.Segment{StartMs: e.TStartMs, EndMs: e.TStartMs + e.DDurationMs, Text: txt})
	}
	return segs, nil
}

var (
	ytTagRe = regexp.MustCompile(`<[^>]+>`)
	ytEntRe = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", "\"", "&#39;", "'", "&nbsp;", " ")
)

// cleanYTText strips inline tags and entities from cue text.
func cleanYTText(s string) string {
	s = ytTagRe.ReplaceAllString(s, "")
	s = ytEntRe.Replace(s)
	s = strings.Join(strings.Fields(s), " ")
	if s == "[Music]" || s == "[Applause]" || s == "[Laughter]" {
		return ""
	}
	return s
}

func ytChannelURL(channelID string) string {
	if channelID == "" {
		return ""
	}
	return "https://www.youtube.com/channel/" + channelID
}
