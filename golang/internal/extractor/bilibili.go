package extractor

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"upseek/internal/retry"
	"upseek/internal/subtitle"
	"upseek/internal/throttle"
)

const (
	biliAPI     = "https://api.bilibili.com"
	biliReferer = "https://www.bilibili.com"
	biliUA      = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36"
	wbiTTL      = 24 * time.Hour
)

var (
	bvIDRe    = regexp.MustCompile(`^BV[0-9A-Za-z]{10}$`)
	bvPattern = regexp.MustCompile(`(BV[0-9A-Za-z]{10})`)
	avPattern = regexp.MustCompile(`(?i)(?:^|/)av([1-9][0-9]{0,18})(?:$|/)`)
)

const (
	biliXORCode  int64 = 23442827791579
	biliMaskCode int64 = 2251799813685247
	biliMaxAID   int64 = 1 << 51
	biliAlphabet       = "FcwAPNKTMug3GV5Lj7EJnHpWsx4tb8haYeviqBz6rkCy12mUSDQX9RdoZf"
)

var biliAlphabetRev = func() [128]int8 {
	var rev [128]int8
	for i := range rev {
		rev[i] = -1
	}
	for i := 0; i < len(biliAlphabet); i++ {
		rev[biliAlphabet[i]] = int8(i)
	}
	return rev
}()

// BVToAV converts a Bilibili BV1 identifier to its numeric aid offline using
// Bilibili's 51-bit Base58/XOR bijection (0 external HTTP requests).
func BVToAV(bvid string) (int64, bool) {
	if len(bvid) != 12 || !strings.HasPrefix(bvid, "BV1") {
		return 0, false
	}
	b := []byte(bvid)
	b[3], b[9] = b[9], b[3]
	b[4], b[7] = b[7], b[4]
	var tmp int64
	for i := 3; i < 12; i++ {
		c := b[i]
		if c >= 128 || biliAlphabetRev[c] < 0 {
			return 0, false
		}
		tmp = tmp*58 + int64(biliAlphabetRev[c])
	}
	aid := (tmp & biliMaskCode) ^ biliXORCode
	if aid <= 0 || aid >= biliMaxAID {
		return 0, false
	}
	return aid, true
}

// AVToBV converts a numeric Bilibili aid to its canonical BV1 identifier offline.
func AVToBV(aid int64) (string, bool) {
	if aid <= 0 || aid >= biliMaxAID {
		return "", false
	}
	b := [12]byte{'B', 'V', '1', '0', '0', '0', '0', '0', '0', '0', '0', '0'}
	idx := 11
	tmp := (biliMaxAID | aid) ^ biliXORCode
	for tmp > 0 && idx >= 3 {
		b[idx] = biliAlphabet[tmp%58]
		tmp /= 58
		idx--
	}
	if tmp != 0 {
		return "", false
	}
	b[3], b[9] = b[9], b[3]
	b[4], b[7] = b[7], b[4]
	return string(b[:]), true
}

func parseBilibiliURL(rawURL string) (*url.URL, bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, false
	}
	host := strings.ToLower(u.Hostname())
	if host == "bilibili.com" || strings.HasSuffix(host, ".bilibili.com") {
		return u, true
	}
	return nil, false
}

const biliViewTTL = 45 * time.Second

type biliViewCache struct {
	resp viewResp
	exp  time.Time
}

// Bilibili talks the WBI-signed web API and DASH streams.
type Bilibili struct {
	hc   *http.Client
	sess func() string
	lim  *throttle.Limiter

	mu       sync.Mutex
	mixin    string
	mixinExp time.Time
	buvid    string
	buvidExp time.Time
	views    map[string]biliViewCache
}

type biliSessKey struct{}

// WithBiliSessdata attaches a per-task SESSDATA credential carried inside a
// stateless WorkMessage so standalone Workers do not need a sys_config handle.
func WithBiliSessdata(ctx context.Context, sessdata string) context.Context {
	if sessdata == "" {
		return ctx
	}
	return context.WithValue(ctx, biliSessKey{}, sessdata)
}

func (b *Bilibili) sessdata(ctx context.Context) string {
	if v, ok := ctx.Value(biliSessKey{}).(string); ok && v != "" {
		return v
	}
	if b.sess != nil {
		return b.sess()
	}
	return ""
}

// NewBilibili keeps a static credential; main uses NewBilibiliDynamic so a
// sys_config edit takes effect without restarting the process.
func NewBilibili(sessdata string) *Bilibili {
	return NewBilibiliDynamic(func() string { return sessdata })
}

func NewBilibiliDynamic(get func() string) *Bilibili {
	return &Bilibili{
		hc:    &http.Client{Timeout: 60 * time.Second},
		sess:  get,
		lim:   throttle.New(2, 2),
		views: map[string]biliViewCache{},
	}
}

func (b *Bilibili) Platform() string { return "bilibili" }

var spaceRe = regexp.MustCompile(`space\.bilibili\.com/(\d+)`)

// Preview returns one item for a video link or the newest videos of a creator
// space link.
func (b *Bilibili) Preview(ctx context.Context, rawURL string, limit int) ([]PreviewItem, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	if u, ok := parseBilibiliURL(rawURL); ok && strings.EqualFold(u.Hostname(), "space.bilibili.com") {
		if m := spaceRe.FindStringSubmatch(u.Host + u.Path); m != nil {
			if err := b.lim.Wait(ctx); err != nil {
				return nil, err
			}
			return b.spaceVideos(ctx, m[1], limit)
		}
	}
	ids, err := b.Analyze(rawURL)
	if err != nil {
		return nil, err
	}
	// Expand every part so the user can pick individual P pages.
	v, err := b.view(ctx, ids)
	if err != nil {
		return nil, err
	}
	ownerUID := ""
	ownerSpace := ""
	if v.Data.Owner.Mid > 0 {
		ownerUID = strconv.FormatInt(v.Data.Owner.Mid, 10)
		ownerSpace = "https://space.bilibili.com/" + ownerUID
	}
	items := make([]PreviewItem, 0, len(v.Data.Pages))
	for _, page := range v.Data.Pages {
		items = append(items, PreviewItem{
			SourceURL:     fmt.Sprintf("https://www.bilibili.com/video/%s?p=%d", ids.ExternalID, page.Page),
			SourceKey:     fmt.Sprintf("%s:%d", ids.ExternalID, page.CID),
			Title:         v.Data.Title,
			PartTitle:     page.Part,
			DurationSec:   page.Duration,
			CoverURL:      v.Data.Pic,
			OwnerName:     v.Data.Owner.Name,
			OwnerUID:      ownerUID,
			OwnerSpaceURL: ownerSpace,
		})
	}
	if len(items) == 0 {
		items = append(items, PreviewItem{
			SourceURL:     "https://www.bilibili.com/video/" + ids.ExternalID,
			SourceKey:     ids.ExternalID,
			Title:         v.Data.Title,
			DurationSec:   v.Data.Duration,
			CoverURL:      v.Data.Pic,
			OwnerName:     v.Data.Owner.Name,
			OwnerUID:      ownerUID,
			OwnerSpaceURL: ownerSpace,
		})
	}
	// A multi-part video can expand past the caller's preview budget; the UI
	// archives at most N items per submit, so the preview must obey the same N.
	if len(items) > limit {
		items = items[:limit]
	}
	return items, nil
}

// spaceVideos reads the creator's newest uploads, following pages until the
// preview budget is filled. Unauthenticated space requests are risk-controlled
// by bilibili (code -352), so this path requires extractor.bilibili.sessdata.
func (b *Bilibili) spaceVideos(ctx context.Context, mid string, limit int) ([]PreviewItem, error) {
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	type spaceVideo struct {
		BVID    string `json:"bvid"`
		Title   string `json:"title"`
		Author  string `json:"author"`
		Pic     string `json:"pic"`
		Length  string `json:"length"`
		Created int64  `json:"created"`
	}
	type spaceResp struct {
		Code int `json:"code"`
		Data struct {
			List struct {
				VList []spaceVideo `json:"vlist"`
			} `json:"list"`
		} `json:"data"`
	}
	cookie := "buvid3=" + b.buvid3(ctx)
	if sd := b.sessdata(ctx); sd != "" {
		cookie += "; SESSDATA=" + sd
	}
	ownerSpace := "https://space.bilibili.com/" + mid
	items := make([]PreviewItem, 0, limit)
	seen := make(map[string]bool, limit)
	for pn := 1; pn <= 10 && len(items) < limit; pn++ {
		q := url.Values{}
		q.Set("mid", mid)
		q.Set("ps", strconv.Itoa(limit))
		q.Set("pn", strconv.Itoa(pn))
		q.Set("order", "pubdate")
		q.Set("platform", "web")
		q.Set("web_location", "1550101")
		signed, err := b.sign(ctx, q)
		if err != nil {
			return nil, err
		}
		var out spaceResp
		if err := b.getJSONWithCookie(ctx, biliAPI+"/x/space/wbi/arc/search?"+signed, cookie, &out); err != nil {
			return nil, fmt.Errorf("%w (space listing is risk-controlled without extractor.bilibili.sessdata)", err)
		}
		if out.Code != 0 {
			if out.Code == -352 {
				return nil, retry.After(fmt.Errorf("bilibili space code -352 (risk control)"), 0)
			}
			return nil, fmt.Errorf("bilibili space code %d", out.Code)
		}
		list := out.Data.List.VList
		if len(list) == 0 {
			break
		}
		for _, v := range list {
			if v.BVID == "" || seen[v.BVID] {
				continue
			}
			seen[v.BVID] = true
			items = append(items, PreviewItem{
				SourceURL:     "https://www.bilibili.com/video/" + v.BVID,
				SourceKey:     v.BVID,
				Title:         v.Title,
				DurationSec:   parseClock(v.Length),
				CoverURL:      v.Pic,
				OwnerName:     v.Author,
				OwnerUID:      mid,
				OwnerSpaceURL: ownerSpace,
			})
			if len(items) >= limit {
				break
			}
		}
	}
	return items, nil
}

// parseClock turns "mm:ss" / "hh:mm:ss" into seconds.
func parseClock(s string) int {
	parts := strings.Split(strings.TrimSpace(s), ":")
	total := 0
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return 0
		}
		total = total*60 + n
	}
	return total
}

func (b *Bilibili) Match(rawURL string) bool {
	u, ok := parseBilibiliURL(rawURL)
	if !ok {
		return false
	}
	return bvPattern.MatchString(u.Path) || avPattern.MatchString(u.Path) || strings.EqualFold(u.Hostname(), "space.bilibili.com")
}

func (b *Bilibili) Analyze(rawURL string) (IDs, error) {
	u, ok := parseBilibiliURL(rawURL)
	if !ok {
		return IDs{}, fmt.Errorf("not a valid bilibili URL: %q", rawURL)
	}
	var bvid string
	if m := bvPattern.FindStringSubmatch(u.Path); len(m) >= 2 && bvIDRe.MatchString(m[1]) {
		bvid = m[1]
	} else if m := avPattern.FindStringSubmatch(u.Path); len(m) >= 2 {
		aid, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return IDs{}, fmt.Errorf("invalid av id in %q", rawURL)
		}
		converted, convOK := AVToBV(aid)
		if !convOK {
			return IDs{}, fmt.Errorf("av id out of range in %q", rawURL)
		}
		bvid = converted
	}
	if bvid == "" {
		return IDs{}, fmt.Errorf("no BV/av id in %q", rawURL)
	}
	pageNo := 1
	if p := u.Query().Get("p"); p != "" {
		if n, err := strconv.Atoi(p); err == nil && n > 0 {
			pageNo = n
		}
	}
	canonical := "https://www.bilibili.com/video/" + bvid
	if pageNo > 1 {
		canonical = fmt.Sprintf("%s?p=%d", canonical, pageNo)
	}
	return IDs{
		Platform:     "bilibili",
		ExternalID:   bvid,
		PageNo:       pageNo,
		CanonicalURL: canonical,
		RawURL:       strings.TrimSpace(rawURL),
	}, nil
}

func (b *Bilibili) SearchTokens(rawURL string) []string {
	ids, err := b.Analyze(rawURL)
	if err != nil || ids.ExternalID == "" {
		return nil
	}
	tokens := make([]string, 0, 3)
	if ids.PageNo > 1 {
		tokens = append(tokens, fmt.Sprintf("%s?p=%d", ids.ExternalID, ids.PageNo))
	}
	tokens = append(tokens, ids.ExternalID)
	if aid, ok := BVToAV(ids.ExternalID); ok {
		tokens = append(tokens, fmt.Sprintf("av%d", aid))
	}
	return tokens
}

type viewResp struct {
	Code int `json:"code"`
	Data struct {
		BVID     string `json:"bvid"`
		AID      int64  `json:"aid"`
		Title    string `json:"title"`
		Desc     string `json:"desc"`
		Pic      string `json:"pic"`
		Pubdate  int64  `json:"pubdate"`
		Duration int    `json:"duration"`
		Owner    struct {
			Mid  int64  `json:"mid"`
			Name string `json:"name"`
			Face string `json:"face"`
		} `json:"owner"`
		TName string `json:"tname"`
		Pages []struct {
			CID      int64  `json:"cid"`
			Page     int    `json:"page"`
			Part     string `json:"part"`
			Duration int    `json:"duration"`
		} `json:"pages"`
	} `json:"data"`
}

func (b *Bilibili) view(ctx context.Context, ids IDs) (viewResp, error) {
	if ids.ExternalID != "" {
		b.mu.Lock()
		cached, ok := b.views[ids.ExternalID]
		b.mu.Unlock()
		if ok && time.Now().Before(cached.exp) {
			return cached.resp, nil
		}
	}
	if b.lim != nil {
		if err := b.lim.Wait(ctx); err != nil {
			return viewResp{}, err
		}
	}
	var out viewResp
	q := url.Values{}
	q.Set("bvid", ids.ExternalID)
	if err := b.getJSON(ctx, biliAPI+"/x/web-interface/wbi/view?"+q.Encode(), &out); err != nil {
		return out, err
	}
	if out.Code != 0 {
		return out, fmt.Errorf("bilibili view code %d", out.Code)
	}
	if ids.ExternalID != "" {
		now := time.Now()
		b.mu.Lock()
		if b.views == nil {
			b.views = map[string]biliViewCache{}
		}
		for k, v := range b.views {
			if !now.Before(v.exp) {
				delete(b.views, k)
			}
		}
		if len(b.views) >= 64 {
			for k := range b.views {
				delete(b.views, k)
				break
			}
		}
		b.views[ids.ExternalID] = biliViewCache{resp: out, exp: now.Add(biliViewTTL)}
		b.mu.Unlock()
	}
	return out, nil
}

func (b *Bilibili) Meta(ctx context.Context, ids IDs) (Meta, error) {
	v, err := b.view(ctx, ids)
	if err != nil {
		return Meta{}, err
	}
	m := Meta{
		Title:          v.Data.Title,
		Description:    v.Data.Desc,
		DurationSec:    v.Data.Duration,
		CoverURL:       v.Data.Pic,
		OwnerUID:       strconv.FormatInt(v.Data.Owner.Mid, 10),
		OwnerName:      v.Data.Owner.Name,
		OwnerSpaceURL:  "https://space.bilibili.com/" + strconv.FormatInt(v.Data.Owner.Mid, 10),
		OwnerAvatarURL: v.Data.Owner.Face,
	}
	if v.Data.TName != "" {
		m.Tags = []string{v.Data.TName}
	}
	if v.Data.Pubdate > 0 {
		t := time.Unix(v.Data.Pubdate, 0)
		m.PubTime = &t
	}
	for _, p := range v.Data.Pages {
		if p.Page == ids.PageNo {
			m.PartTitle = p.Part
			m.PartID = strconv.FormatInt(p.CID, 10)
			if p.Duration > 0 {
				m.DurationSec = p.Duration
			}
			break
		}
	}
	if m.PartID == "" && len(v.Data.Pages) == 1 {
		m.PartID = strconv.FormatInt(v.Data.Pages[0].CID, 10)
	}
	return m, nil
}

func (b *Bilibili) cid(ctx context.Context, ids IDs) (int64, error) {
	if ids.PartID != "" {
		if parsed, err := strconv.ParseInt(ids.PartID, 10, 64); err == nil && parsed > 0 {
			return parsed, nil
		}
	}
	v, err := b.view(ctx, ids)
	if err != nil {
		return 0, err
	}
	for _, p := range v.Data.Pages {
		if p.Page == ids.PageNo {
			return p.CID, nil
		}
	}
	if len(v.Data.Pages) == 1 {
		return v.Data.Pages[0].CID, nil
	}
	return 0, fmt.Errorf("page %d not found in %s", ids.PageNo, ids.ExternalID)
}

type playURLResp struct {
	Code int `json:"code"`
	Data struct {
		Dash struct {
			Audio []struct {
				BaseURL string `json:"baseUrl"`
				ID      int    `json:"id"`
			} `json:"audio"`
			Video []struct {
				BaseURL string `json:"baseUrl"`
				ID      int    `json:"id"`
				Height  int    `json:"height"`
				Codecs  string `json:"codecs"`
			} `json:"video"`
		} `json:"dash"`
	} `json:"data"`
}

func (b *Bilibili) Streams(ctx context.Context, ids IDs) (Streams, error) {
	if err := b.lim.Wait(ctx); err != nil {
		return Streams{}, err
	}
	cid, err := b.cid(ctx, ids)
	if err != nil {
		return Streams{}, err
	}
	q := url.Values{}
	q.Set("bvid", ids.ExternalID)
	q.Set("cid", strconv.FormatInt(cid, 10))
	q.Set("fnval", "16")
	q.Set("fnver", "0")
	q.Set("fourk", "0")
	signed, err := b.sign(ctx, q)
	if err != nil {
		return Streams{}, err
	}

	var out playURLResp
	if err := b.getJSON(ctx, biliAPI+"/x/player/wbi/playurl?"+signed, &out); err != nil {
		return Streams{}, err
	}
	if out.Code != 0 {
		return Streams{}, fmt.Errorf("playurl code %d", out.Code)
	}
	if len(out.Data.Dash.Audio) == 0 || len(out.Data.Dash.Video) == 0 {
		return Streams{}, fmt.Errorf("no dash streams")
	}

	// Prefer the highest stream at or below 360p, breaking ties toward avc1 for
	// player compatibility. Falling back to the lowest available stream keeps
	// odd sources (only 480p+) usable without downloading 4K.
	pick := out.Data.Dash.Video[0]
	found := false
	for _, v := range out.Data.Dash.Video {
		if v.Height > 360 {
			continue
		}
		if !found || v.Height > pick.Height ||
			(v.Height == pick.Height && strings.HasPrefix(v.Codecs, "avc1") && !strings.HasPrefix(pick.Codecs, "avc1")) {
			pick = v
			found = true
		}
	}
	if !found {
		for _, v := range out.Data.Dash.Video {
			if v.Height < pick.Height {
				pick = v
			}
		}
	}

	h := map[string]string{"Referer": biliReferer, "User-Agent": biliUA}
	return Streams{
		Audio: Stream{URL: out.Data.Dash.Audio[0].BaseURL, Headers: h},
		Video: Stream{URL: pick.BaseURL, Headers: h},
	}, nil
}

type playerV2Resp struct {
	Code int `json:"code"`
	Data struct {
		Subtitle struct {
			NeedLoginSubtitle bool `json:"need_login_subtitle"`
			Subtitles         []struct {
				Lan         string `json:"lan"`
				SubtitleURL string `json:"subtitle_url"`
			} `json:"subtitles"`
		} `json:"subtitle"`
	} `json:"data"`
}

func (b *Bilibili) Subtitles(ctx context.Context, ids IDs) ([]subtitle.Segment, CCState, error) {
	if err := b.lim.Wait(ctx); err != nil {
		return nil, CCUnknown, err
	}
	sd := b.sessdata(ctx)
	if sd == "" {
		return nil, CCUnknown, nil
	}
	cid, err := b.cid(ctx, ids)
	if err != nil {
		return nil, CCUnknown, err
	}
	q := url.Values{}
	q.Set("bvid", ids.ExternalID)
	q.Set("cid", strconv.FormatInt(cid, 10))
	signed, err := b.sign(ctx, q)
	if err != nil {
		return nil, CCUnknown, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, biliAPI+"/x/player/wbi/v2?"+signed, nil)
	if err != nil {
		return nil, CCUnknown, err
	}
	req.Header.Set("User-Agent", biliUA)
	req.Header.Set("Referer", biliReferer)
	req.AddCookie(&http.Cookie{Name: "SESSDATA", Value: sd})

	var pv playerV2Resp
	if err := b.doJSON(req, &pv); err != nil {
		return nil, CCUnknown, err
	}
	if pv.Code != 0 {
		if pv.Code == -101 && sd != "" {
			slog.Warn("SESSDATA_STALE: bilibili rejected the login", "bvid", ids.ExternalID, "code", pv.Code)
			return nil, CCUnknown, nil
		}
		if pv.Code == -352 {
			return nil, CCUnknown, retry.After(fmt.Errorf("player v2 code -352 (risk control)"), 0)
		}
		return nil, CCUnknown, fmt.Errorf("player v2 code %d", pv.Code)
	}
	if len(pv.Data.Subtitle.Subtitles) == 0 {
		if sd != "" && pv.Data.Subtitle.NeedLoginSubtitle {
			slog.Warn("SESSDATA_STALE: bilibili requires login for subtitles", "bvid", ids.ExternalID)
			return nil, CCUnknown, nil
		}
		return nil, CCAbsent, nil
	}

	su := pv.Data.Subtitle.Subtitles[0].SubtitleURL
	if strings.HasPrefix(su, "//") {
		su = "https:" + su
	}
	var body struct {
		Body []struct {
			From    float64 `json:"from"`
			To      float64 `json:"to"`
			Content string  `json:"content"`
		} `json:"body"`
	}
	if err := b.getJSON(ctx, su, &body); err != nil {
		return nil, CCUnknown, err
	}
	if len(body.Body) == 0 {
		// The player advertises a subtitle entry whose JSON body is empty. That is
		// a confirmed "no subtitles" verdict, not a found object that went
		// missing: returning found here would make closeTask fail forever on a
		// Head for an object fetch_worker never wrote (§3.3).
		return nil, CCAbsent, nil
	}
	segs := make([]subtitle.Segment, 0, len(body.Body))
	for _, c := range body.Body {
		segs = append(segs, subtitle.Segment{
			StartMs: int64(c.From * 1000),
			EndMs:   int64(c.To * 1000),
			Text:    c.Content,
		})
	}
	return segs, CCFound, nil
}

func (b *Bilibili) RenderURL(sourceURL string, sec int) string {
	ids, err := b.Analyze(sourceURL)
	if err != nil || !bvIDRe.MatchString(ids.ExternalID) {
		trimmed := strings.TrimSpace(sourceURL)
		if IsHTTPURL(trimmed) {
			return trimmed
		}
		return ""
	}
	return fmt.Sprintf("https://www.bilibili.com/video/%s?p=%d&t=%d", ids.ExternalID, max(ids.PageNo, 1), max(sec, 0))
}

// sign applies the WBI mixin-key signature required by the web API.
func (b *Bilibili) sign(ctx context.Context, q url.Values) (string, error) {
	mixin, err := b.mixinKey(ctx)
	if err != nil {
		return "", err
	}
	q.Set("wts", strconv.FormatInt(time.Now().Unix(), 10))
	query := q.Encode()
	sum := md5.Sum([]byte(query + mixin))
	return query + "&w_rid=" + hex.EncodeToString(sum[:]), nil
}

var mixinTab = []int{
	46, 47, 18, 2, 53, 8, 23, 32, 15, 50, 10, 31, 58, 3, 45, 35, 27, 43, 5, 49,
	33, 9, 42, 19, 29, 28, 14, 39, 12, 38, 41, 13, 37, 48, 7, 16, 24, 55, 40, 61,
	26, 17, 0, 1, 60, 51, 30, 4, 22, 25, 54, 21, 56, 59, 6, 63, 57, 62, 11, 36,
	20, 34, 44, 52,
}

func (b *Bilibili) mixinKey(ctx context.Context) (string, error) {
	b.mu.Lock()
	if b.mixin != "" && time.Now().Before(b.mixinExp) {
		key := b.mixin
		b.mu.Unlock()
		return key, nil
	}
	b.mu.Unlock()

	var nav struct {
		Data struct {
			WBI struct {
				ImgURL string `json:"img_url"`
				SubURL string `json:"sub_url"`
			} `json:"wbi_img"`
		} `json:"data"`
	}
	if err := b.getJSON(ctx, biliAPI+"/x/web-interface/nav", &nav); err != nil {
		return "", err
	}
	img := strings.TrimSuffix(nav.Data.WBI.ImgURL[strings.LastIndex(nav.Data.WBI.ImgURL, "/")+1:], ".png")
	sub := strings.TrimSuffix(nav.Data.WBI.SubURL[strings.LastIndex(nav.Data.WBI.SubURL, "/")+1:], ".png")
	if len(img)+len(sub) < 64 {
		return "", fmt.Errorf("wbi keys not available")
	}
	raw := img + sub
	out := make([]byte, 0, 32)
	for _, i := range mixinTab {
		out = append(out, raw[i])
	}
	key := string(out)

	b.mu.Lock()
	b.mixin = key
	b.mixinExp = time.Now().Add(wbiTTL)
	b.mu.Unlock()
	return key, nil
}

// getJSONWithCookie attaches the platform cookies (SESSDATA / buvid3).
func (b *Bilibili) getJSONWithCookie(ctx context.Context, target, cookie string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("getJSONWithCookie: %w", err)
	}
	req.Header.Set("User-Agent", biliUA)
	req.Header.Set("Referer", biliReferer)
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	return b.doJSON(req, out)
}

func (b *Bilibili) getJSON(ctx context.Context, target string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return fmt.Errorf("getJSON: %w", err)
	}
	req.Header.Set("User-Agent", biliUA)
	req.Header.Set("Referer", biliReferer)
	return b.doJSON(req, out)
}

func (b *Bilibili) doJSON(req *http.Request, out any) error {
	resp, err := b.hc.Do(req)
	if err != nil {
		return fmt.Errorf("doJSON: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusTooManyRequests {
		return retry.After(fmt.Errorf("bilibili http 429"), retry.HeaderAfter(resp))
	}
	if resp.StatusCode == http.StatusPreconditionFailed {
		return retry.After(fmt.Errorf("bilibili http 412 (risk control)"), 0)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("bilibili http %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// buvid3 fetches and caches the anonymous fingerprint cookie the space API expects.
func (b *Bilibili) buvid3(ctx context.Context) string {
	b.mu.Lock()
	if b.buvid != "" && time.Now().Before(b.buvidExp) {
		v := b.buvid
		b.mu.Unlock()
		return v
	}
	b.mu.Unlock()

	var spi struct {
		Code int `json:"code"`
		Data struct {
			B3 string `json:"b_3"`
		} `json:"data"`
	}
	if err := b.getJSON(ctx, biliAPI+"/x/frontend/finger/spi", &spi); err != nil || spi.Data.B3 == "" {
		return ""
	}
	b.mu.Lock()
	b.buvid = spi.Data.B3
	b.buvidExp = time.Now().Add(wbiTTL)
	b.mu.Unlock()
	return spi.Data.B3
}
