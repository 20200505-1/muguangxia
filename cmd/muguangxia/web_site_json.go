package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// 有一类站点（星际穿越.com 这一族）整站是 Vue 单页，详情页里没有可抓的磁力
// <a>，线路也不是 .py-tabs/ul.player，而是塞在接口返回的 JSON 里：
//
//	GET /res/downurl/{dir}/{id}  ->  downlist（磁力）+ playlist（线路）+ panlist（网盘）
//	GET /py/{线路码}/{集数}       ->  _obj.player，里面才是真正的 m3u8
//
// 面板脚本那套 DOM 采集在这种站点上只能拿到一两条，所以这里在 Go 侧直接走接口，
// 把结果拼成和 DOM 采集完全一样的字段（key/name/href/episode、dn/q/size），
// 前端 render/测速/推荐那套逻辑一行都不用改。

type webSiteLine struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Href    string `json:"href"`
	Episode string `json:"episode"`
}

type webSiteMag struct {
	Key    string `json:"key"`
	Href   string `json:"href"`
	DN     string `json:"dn"`
	Around string `json:"around"`
	Q      string `json:"q"`
	Size   string `json:"size"`
	Seeds  int    `json:"seeds"`
}

type webSiteParse struct {
	Title   string        `json:"title"`
	Summary string        `json:"summary"`
	Lines   []webSiteLine `json:"lines"`
	Mags    []webSiteMag  `json:"mags"`
	Note    string        `json:"note"`
}

var (
	// 详情页里用 const id='rwLxv';const dir='mv' 两个常量告诉前端去哪个接口取资源。
	reSiteIDDir = regexp.MustCompile(`const\s+id\s*=\s*'([A-Za-z0-9]{3,32})'\s*;\s*const\s+dir\s*=\s*'([a-z]{2,8})'`)
	reSiteTitle = regexp.MustCompile(`"title"\s*:\s*"([^"]{1,160})"`)
	reSiteSum   = regexp.MustCompile(`"summary"\s*:\s*"([^"]{1,900})"`)
)

// 同一个详情页连着点两次“解析本站”、或者测完线路再点一次，没必要把
// 两次页面请求 + 一次 PoW 再走一遍：45 秒内同一个地址直接复用上次结果。
const (
	webParseTTL   = 45 * time.Second
	webParseLimit = 32
)

type webParseEntry struct {
	res *webSiteParse
	at  time.Time
}

type webParseCall struct {
	done chan struct{}
	res  *webSiteParse
	err  error
}

var (
	webParseMu     sync.Mutex
	webParseCache  = map[string]webParseEntry{}
	webParseFlight = map[string]*webParseCall{}
)

// 同一个页面同时被两个人要（面板点一次、续播又自己解析一次），只跑一趟：
// 第二个调用等第一趟的结果，不重复取页面、不重复解 PoW。
func parseJSONSiteCached(ctx context.Context, pageURL string) (*webSiteParse, error) {
	key := strings.TrimSpace(pageURL)
	webParseMu.Lock()
	if e, ok := webParseCache[key]; ok && time.Since(e.at) < webParseTTL {
		webParseMu.Unlock()
		return e.res, nil
	}
	if call, ok := webParseFlight[key]; ok {
		webParseMu.Unlock()
		select {
		case <-call.done:
			return call.res, call.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &webParseCall{done: make(chan struct{})}
	webParseFlight[key] = call
	webParseMu.Unlock()

	call.res, call.err = parseJSONSite(ctx, key)

	webParseMu.Lock()
	delete(webParseFlight, key)
	if call.err == nil {
		if len(webParseCache) >= webParseLimit {
			webParseCache = map[string]webParseEntry{}
		}
		webParseCache[key] = webParseEntry{res: call.res, at: time.Now()}
	}
	webParseMu.Unlock()
	close(call.done)
	return call.res, call.err
}

type siteDownResp struct {
	Code     int    `json:"code"`
	Msg      string `json:"msg"`
	Downlist struct {
		Type struct {
			A []string `json:"a"`
			B []string `json:"b"`
		} `json:"type"`
		List struct {
			M []string `json:"m"`
			T []string `json:"t"`
			S []string `json:"s"`
			E []int    `json:"e"`
			P []string `json:"p"`
			U []string `json:"u"`
			N []string `json:"n"`
		} `json:"list"`
	} `json:"downlist"`
	Playlist []struct {
		I    string   `json:"i"`
		T    string   `json:"t"`
		List []string `json:"list"`
	} `json:"playlist"`
}

// parseJSONSite 把这类单页站的详情页解析成线路 + 磁力清单。
func parseJSONSite(ctx context.Context, pageURL string) (*webSiteParse, error) {
	raw := strings.TrimSpace(pageURL)
	if !strings.HasPrefix(raw, "http://") && !strings.HasPrefix(raw, "https://") {
		return nil, errors.New("这不是一个网页地址")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, errors.New("地址解析失败")
	}
	origin := u.Scheme + "://" + u.Host

	// 央视这一族先走官方接口：页面是 Flash 控件，DOM 里什么都抓不到。
	if isCCTVHost(u.Host) {
		res, cerr := parseCCTVSite(ctx, raw)
		if cerr == nil {
			logWebPlay("央视接口解析：%s · %s 线路 %d", shortURL(raw), res.Title, len(res.Lines))
			return res, nil
		}
		logWebPlay("央视接口解析没成：%s (err=%v)，继续按普通站点抓 DOM", shortURL(raw), cerr)
	}

	text, err := webSiteGetText(ctx, raw, "")
	if err != nil {
		return nil, err
	}
	m := reSiteIDDir.FindStringSubmatch(text)
	if len(m) < 3 {
		return nil, errors.New("not-json-site")
	}
	id, dir := m[1], m[2]

	apiURL := origin + "/res/downurl/" + url.PathEscape(dir) + "/" + url.PathEscape(id)
	body, err := webSiteGetText(ctx, apiURL, raw)
	if err != nil {
		return nil, err
	}
	return buildSiteParse(text, body, origin)
}

// buildSiteParse 把详情页正文和资源接口的 JSON 拼成面板要的清单。
// 单独拆出来是为了能拿抓到的样本离线校验字段映射，不用每次都连站点。
func buildSiteParse(text, body, origin string) (*webSiteParse, error) {
	m := reSiteIDDir.FindStringSubmatch(text)
	if len(m) < 3 {
		// 不是这一族站点，交给前端走 DOM 采集。
		return nil, errors.New("not-json-site")
	}

	res := &webSiteParse{}
	if t := reSiteTitle.FindStringSubmatch(text); len(t) > 1 {
		res.Title = strings.TrimSpace(t[1])
	}
	if s := reSiteSum.FindStringSubmatch(text); len(s) > 1 {
		res.Summary = strings.TrimSpace(strings.ReplaceAll(s[1], `\/`, "/"))
	}
	return buildSiteParseBody(body, origin, res.Title, res.Summary)
}

// buildSiteParseBody 只吃 /res/downurl 的 JSON，页面已经把正文和标题拿到的场景
// 直接用这个（页面内 fetch 那条路），不用再解析详情页 HTML。
func buildSiteParseBody(body, origin, title, summary string) (*webSiteParse, error) {
	res := &webSiteParse{Title: strings.TrimSpace(title), Summary: strings.TrimSpace(summary)}
	if res.Title == "" {
		res.Title = "本站资源"
	}
	origin = strings.TrimRight(strings.TrimSpace(origin), "/")

	var d siteDownResp
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		return nil, errors.New("站点资源接口返回的不是 JSON（可能需要登录）")
	}
	if d.Code != 200 {
		msg := strings.TrimSpace(d.Msg)
		if msg == "" {
			msg = "站点资源接口拒绝访问（可能需要登录）"
		}
		return nil, errors.New(msg)
	}

	// 线路：playlist[i].i 是线路码，拼成 /py/{码}/1。
	for _, p := range d.Playlist {
		code := strings.TrimSpace(p.I)
		if code == "" {
			continue
		}
		ep := ""
		if len(p.List) > 0 {
			ep = strings.TrimSpace(p.List[0])
		}
		name := strings.TrimSpace(p.T)
		if name == "" {
			name = "线路 " + code
		}
		if ep != "" {
			name = name + " · " + ep
		}
		res.Lines = append(res.Lines, webSiteLine{
			Key:     code,
			Name:    name,
			Href:    origin + "/py/" + url.PathEscape(code) + "/1",
			Episode: ep,
		})
	}

	// 磁力：list 里是并行的数组，p 是品质代码，用 type.b -> type.a 翻译成 4K/1080P。
	qual := map[string]string{}
	for i := 0; i < len(d.Downlist.Type.B) && i < len(d.Downlist.Type.A); i++ {
		qual[strings.TrimSpace(d.Downlist.Type.B[i])] = strings.TrimSpace(d.Downlist.Type.A[i])
	}
	l := d.Downlist.List
	n := len(l.M)
	for i := 0; i < n; i++ {
		hash := strings.ToLower(strings.TrimSpace(l.M[i]))
		if hash == "" {
			continue
		}
		title := strings.TrimSpace(pickStr(l.T, i))
		size := strings.TrimSpace(pickStr(l.S, i))
		code := strings.TrimSpace(pickStr(l.P, i))
		q := qual[code]
		if q == "" {
			q = qualityFromText(title)
		}
		seeds := 0
		if i < len(l.E) {
			seeds = l.E[i]
		}
		link := "magnet:?xt=urn:btih:" + hash
		if title != "" {
			link += "&dn=" + url.QueryEscape(title)
		}
		around := size
		if seeds > 0 {
			if around != "" {
				around += " "
			}
			around += itoa(seeds) + " 个做种"
		}
		res.Mags = append(res.Mags, webSiteMag{
			Key:    hash,
			Href:   link,
			DN:     title,
			Around: around,
			Q:      q,
			Size:   size,
			Seeds:  seeds,
		})
	}
	// 先按画质高低、同一画质里按做种数降序：折叠起来时露出的第一条就是最热的。
	sort.SliceStable(res.Mags, func(i, j int) bool {
		ri, rj := magQualityRank(res.Mags[i].Q), magQualityRank(res.Mags[j].Q)
		if ri != rj {
			return ri < rj
		}
		return res.Mags[i].Seeds > res.Mags[j].Seeds
	})

	if len(res.Lines) == 0 && len(res.Mags) == 0 {
		return nil, errors.New("这个页面没有解析出线路或磁力")
	}
	res.Note = "接口解析"
	return res, nil
}

func pickStr(list []string, i int) string {
	if i >= 0 && i < len(list) {
		return list[i]
	}
	return ""
}

// magQualityRank 给画质排个先后，越小越前。
func magQualityRank(q string) int {
	switch q {
	case "4K", "2160P", "中字4K":
		return 0
	case "原盘":
		return 1
	case "1440P":
		return 2
	case "1080P", "中字1080P":
		return 3
	case "720P", "中字720P":
		return 4
	case "480P":
		return 5
	}
	return 6
}

// qualityFromText 从标题里认画质，站点没给品质代码时兜底。
func qualityFromText(s string) string {
	up := strings.ToUpper(s)
	for _, q := range []string{"2160P", "1440P", "1080P", "720P", "480P"} {
		if strings.Contains(up, q) {
			return q
		}
	}
	if strings.Contains(up, "4K") {
		return "4K"
	}
	if strings.Contains(s, "原盘") {
		return "原盘"
	}
	if strings.Contains(s, "蓝光") {
		return "蓝光"
	}
	return ""
}

// ParseSiteData 是页面内 fetch 那条路的入口：页面自己带着浏览器会话去请求
// /res/downurl，把原文和标题一起交回来，我这边只做字段映射。
// 这类站点会按 TLS/UA/时序判定「不是浏览器」，Go 直读哪怕借了 cookie 也可能
// 被重新挑战，页面自己发请求就绕开了这层。
func (b webBridge) ParseSiteData(raw string) (string, error) {
	var p struct {
		Body    string `json:"body"`
		Origin  string `json:"origin"`
		Title   string `json:"title"`
		Summary string `json:"summary"`
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return "", errors.New("页面交回来的数据格式不对")
	}
	res, err := buildSiteParseBody(p.Body, p.Origin, p.Title, p.Summary)
	if err != nil {
		return "", err
	}
	logWebPlay("页面内解析站点：%s · %s 线路 %d / 磁力 %d", shortURL(p.Origin), res.Title, len(res.Lines), len(res.Mags))
	data, err := json.Marshal(res)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// Note 让面板脚本把关键差错写进 web-play.log，页面上只弹个 4 秒的提示，
// 事后排障看不到，落到日志里才查得动。
func (b webBridge) Note(raw string) (string, error) {
	msg := strings.TrimSpace(raw)
	if msg == "" {
		return "", nil
	}
	if len(msg) > 400 {
		msg = msg[:400]
	}
	logWebPlay("面板：%s", msg)
	return "", nil
}

// ParseSite 给面板脚本用的桥接入口：前端在 DOM 采集拿不到东西时叫这里，
// 我把线路/磁力整理成同样的字段回给它，前端照旧分组、测速、推荐。
func (b webBridge) ParseSite(raw string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	t0 := time.Now()
	res, err := parseJSONSiteCached(ctx, raw)
	if err != nil {
		logWebPlay("接口解析站点失败：%s 用时 %dms (err=%v)", shortURL(raw), time.Since(t0).Milliseconds(), err)
		return "", err
	}
	logWebPlay("接口解析站点：%s · %s 线路 %d / 磁力 %d 用时 %dms", shortURL(raw), res.Title, len(res.Lines), len(res.Mags), time.Since(t0).Milliseconds())
	data, err := json.Marshal(res)
	if err != nil {
		return "", err
	}
	return string(data), nil
}