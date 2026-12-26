package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 央视（cctv.com / cntv.cn / cctv.cn）这一族页面的播放器还是 Flash/ActiveX
// 控件，WebView2 早就没有 Flash 了，页面里只会剩一个“不支持此插件”的方块；
// DOM 里也没有 m3u8，磁力更没有。但央视自己的接口是通的：
//
//	GET vdn.apps.cntv.cn/api/getHttpVideoInfo.do?pid=<32 位 guid>
//	    -> chapters[i].url / video.chapters[i].url / hls_url，都是 m3u8
//
// guid 就在页面脚本里（var guid = "…"、videoCenterId: "…"），取出来喂给播放器
// 就能正常播，画质按接口给的码率走，比这个老控件还稳。这里把结果拼成和
// 第三方站完全一样的 webSiteParse，面板那套分组、测速、推荐一行都不用改。

var (
	// 页面里 guid 的几种写法，从紧到松依次试：先认带键名的，最后才认裸字符串。
	reCCTVGuid = []*regexp.Regexp{
		regexp.MustCompile(`(?i)videoCenterId["']?\s*[:=]\s*["']([0-9a-f]{32})["']`),
		regexp.MustCompile(`(?i)["']?guid["']?\s*[:=]\s*["']([0-9a-f]{32})["']`),
		regexp.MustCompile(`(?i)getHttpVideoInfo\.do\?pid=([0-9a-f]{32})`),
		regexp.MustCompile(`(?i)["']?pid["']?\s*[:=]\s*["']([0-9a-f]{32})["']`),
	}
	reCCTVTitle  = regexp.MustCompile(`(?is)<title>\s*(.*?)\s*</title>`)
	reCCTVIframe = regexp.MustCompile(`(?is)<iframe[^>]+src=["']([^"']+)["']`)
)

// cctvVideo 是 getHttpVideoInfo 返回里我们用得上的部分。接口在不同节目上
// 放的层级不一样（有的在 chapters，有的在 video.chapters），两边都收。
type cctvVideo struct {
	Title  string `json:"title"`
	HlsURL string `json:"hls_url"`
	// 有的接口用 ack 报错：ack=no 表示 guid 过期或不是点播。
	Ack      string `json:"ack"`
	Chapters []struct {
		URL   string `json:"url"`
		Title string `json:"title"`
	} `json:"chapters"`
	Video struct {
		Chapters []struct {
			URL   string `json:"url"`
			Title string `json:"title"`
		} `json:"chapters"`
		HlsURL string `json:"hls_url"`
	} `json:"video"`
}

// isCCTVHost 判断是不是央视自家的域。
func isCCTVHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	for _, suffix := range []string{"cctv.com", "cctv.cn", "cntv.cn"} {
		if h == suffix || strings.HasSuffix(h, "."+suffix) {
			return true
		}
	}
	return false
}

// cctvGuidFrom 从页面正文里取 32 位视频 ID；取不到返回空串。
func cctvGuidFrom(text string) string {
	for _, re := range reCCTVGuid {
		if m := re.FindStringSubmatch(text); len(m) > 1 {
			return strings.ToLower(m[1])
		}
	}
	return ""
}

// cctvPageTitle 取 <title>，去掉央视页面千篇一律的尾巴。
func cctvPageTitle(text string) string {
	m := reCCTVTitle.FindStringSubmatch(text)
	if len(m) < 2 {
		return ""
	}
	t := strings.TrimSpace(strings.ReplaceAll(m[1], "\n", " "))
	for _, tail := range []string{"_央视网(cctv.com)", "_CCTV节目官网", "_央视网", "-央视网(cctv.com)", "_CCTV.com"} {
		t = strings.ReplaceAll(t, tail, "")
	}
	return strings.TrimSpace(t)
}

// parseCCTVSite 是央视页面的兜底解析：页面 → guid → 官方接口 → m3u8 清单。
func parseCCTVSite(ctx context.Context, pageURL string) (*webSiteParse, error) {
	pageURL = strings.TrimSpace(pageURL)
	text, err := webSiteGetText(ctx, pageURL, "")
	if err != nil {
		return nil, errors.New("打开央视页面失败：" + err.Error())
	}
	guid := cctvGuidFrom(text)
	if guid == "" {
		// 有些专题页把播放器放在同源 iframe 里，guid 在子页里，往下追一层。
		if m := reCCTVIframe.FindStringSubmatch(text); len(m) > 1 {
			sub := strings.TrimSpace(m[1])
			if strings.HasPrefix(sub, "//") {
				sub = "https:" + sub
			} else if strings.HasPrefix(sub, "/") {
				if u, e := url.Parse(pageURL); e == nil {
					sub = u.Scheme + "://" + u.Host + sub
				}
			}
			if strings.HasPrefix(sub, "http") {
				if subText, e := webSiteGetText(ctx, sub, pageURL); e == nil {
					guid = cctvGuidFrom(subText)
					if guid != "" && cctvPageTitle(text) == "" {
						text = subText
					}
				}
			}
		}
	}
	if guid == "" {
		return nil, errors.New("央视页面里没找到视频 ID（这页可能不是视频详情页）")
	}
	return parseCCTVByGuid(ctx, guid, pageURL, cctvPageTitle(text))
}

// parseCCTVByGuid 只拿 guid 去换 m3u8。页面自己跑在浏览器里时走这条路：
// 央视不少专题页对裸请求直接甩 error.html，浏览器里却是好的，所以 guid 让
// 页面自己从 DOM 里捞出来交给我，接口由我这边请求（接口对来源页面没要求）。
func parseCCTVByGuid(ctx context.Context, guid, pageURL, pageTitle string) (*webSiteParse, error) {
	guid = strings.ToLower(strings.TrimSpace(guid))
	if len(guid) != 32 {
		return nil, errors.New("视频 ID 不对（不是 32 位）")
	}
	now := strconv.FormatInt(time.Now().UnixMilli(), 10)
	api := "https://vdn.apps.cntv.cn/api/getHttpVideoInfo.do?pid=" + guid +
		"&client=flash&im=0&tsp=" + now + "&vn=20170706&vc=&uid=&wlan=&_=" + now
	body, err := webSiteGetText(ctx, api, pageURL)
	if err != nil {
		return nil, errors.New("央视接口请求失败：" + err.Error())
	}
	res, err := buildCCTVParse(body, pageTitle, pageURL, guid)
	if err != nil {
		return nil, err
	}
	logWebPlay("央视接口命中：guid=%s 标题=%s 线路=%d", guid, res.Title, len(res.Lines))
	return res, nil
}

// CCTV 是面板脚本的桥接入口：页面把 guid（或一组 guids）、地址、标题交上来，
// 我换回线路清单。
func (b webBridge) CCTV(raw string) (string, error) {
	var p struct {
		Guid  string   `json:"guid"`
		Guids []string `json:"guids"`
		Page  string   `json:"page"`
		Title string   `json:"title"`
	}
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return "", errors.New("页面交回来的参数格式不对")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	guids := p.Guids
	if len(guids) == 0 && strings.TrimSpace(p.Guid) != "" {
		guids = []string{p.Guid}
	}
	res, err := parseCCTVGuids(ctx, guids, p.Page, p.Title)
	if err != nil {
		logWebPlay("央视解析失败：ids=%v (err=%v)", guids, err)
		return "", err
	}
	data, err := json.Marshal(res)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// parseCCTVGuids 一次解析页面上的多个视频 ID：专题页每一集的 guid 都写在页面上，
// 全解析出来，面板里就是一份可以点着换的集表，而不是只有页面上默认那一集。
// 并发 4 路，任何一条失败都不影响其它（会议、片段、已下线的 guid 都会返回 ack=no）。
func parseCCTVGuids(ctx context.Context, guids []string, pageURL, pageTitle string) (*webSiteParse, error) {
	uniq := make([]string, 0, len(guids))
	seen := map[string]bool{}
	for _, g := range guids {
		g = strings.ToLower(strings.TrimSpace(g))
		if len(g) != 32 || seen[g] {
			continue
		}
		seen[g] = true
		uniq = append(uniq, g)
	}
	if len(uniq) == 0 {
		return nil, errors.New("页面里没有可用的视频 ID")
	}
	if len(uniq) > 12 {
		uniq = uniq[:12]
	}
	if len(uniq) == 1 {
		return parseCCTVByGuid(ctx, uniq[0], pageURL, pageTitle)
	}

	type one struct {
		i   int
		res *webSiteParse
	}
	got := make(chan one, len(uniq))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, g := range uniq {
		wg.Add(1)
		go func(i int, g string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			r, err := parseCCTVByGuid(ctx, g, pageURL, pageTitle)
			if err != nil {
				logWebPlay("央视接口没这条：guid=%s (err=%v)", g, err)
				return
			}
			got <- one{i: i, res: r}
		}(i, g)
	}
	wg.Wait()
	close(got)

	var list []one
	for o := range got {
		list = append(list, o)
	}
	if len(list) == 0 {
		return nil, errors.New("这一页的视频央视接口都不认（可能已下线）")
	}
	sort.Slice(list, func(a, b int) bool { return list[a].i < list[b].i })

	res := &webSiteParse{Title: strings.TrimSpace(pageTitle), Note: "CCTV 接口解析"}
	if strings.TrimSpace(list[0].res.Title) != "" {
		res.Title = strings.TrimSpace(list[0].res.Title)
	}
	seenStream := map[string]bool{}
	for _, o := range list {
		for _, l := range o.res.Lines {
			if seenStream[l.Href] {
				continue
			}
			seenStream[l.Href] = true
			label := cctvLineLabel(o.res.Title)
			if label == "" {
				label = "第" + itoa(len(res.Lines)+1) + "条"
			}
			res.Lines = append(res.Lines, webSiteLine{
				Key:     l.Key,
				Name:    "CCTV · " + label,
				Href:    l.Href,
				Episode: label,
			})
		}
	}
	if len(res.Lines) == 0 {
		return nil, errors.New("央视接口没给出可用的 m3u8")
	}
	logWebPlay("央视多集解析：%d 个 ID → %d 条线路", len(uniq), len(res.Lines))
	return res, nil
}

// cctvLineLabel 从接口标题里挑出能当集名的片段：“《特别呈现》 20171018 超级工程Ⅲ
// 第一集 食物供应” → “第一集 食物供应”。没有“第…集”就原样截断。
func cctvLineLabel(title string) string {
	t := strings.TrimSpace(title)
	if t == "" {
		return ""
	}
	for _, key := range []string{"第一集", "第二集", "第三集", "第四集", "第五集", "第六集",
		"第七集", "第八集", "第九集", "第十集"} {
		if i := strings.Index(t, key); i >= 0 {
			return strings.TrimSpace(t[i:])
		}
	}
	if i := strings.Index(t, "集 "); i > 0 && i < 12 {
		if j := strings.LastIndex(t[:i], "第"); j >= 0 {
			return strings.TrimSpace(t[j:])
		}
	}
	r := []rune(t)
	if len(r) > 28 {
		return string(r[:28]) + "…"
	}
	return t
}

// buildCCTVParse 把接口返回拼成面板清单。单独拆出来是为了能离线拿样本校验，
// 不用每次都连央视。
func buildCCTVParse(body, pageTitle, pageURL, guid string) (*webSiteParse, error) {
	var v cctvVideo
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		return nil, errors.New("央视接口返回的不是 JSON（这个节目可能已下线）")
	}
	if strings.EqualFold(strings.TrimSpace(v.Ack), "no") {
		return nil, errors.New("央视接口没有这个视频（可能已下线或需要登录）")
	}

	type ep struct{ url, title string }
	var eps []ep
	seen := map[string]bool{}
	add := func(u, title string) {
		u = strings.TrimSpace(strings.ReplaceAll(u, `\/`, "/"))
		if u == "" || seen[u] || !isMediaStreamURL(u) {
			return
		}
		// 接口会顺手把纯音频轨也列出来（/asp/audio/、hlsaudio、mp3），
		// 当成线路列出去就是三条一样的“频道”，这里只要视频。
		low := strings.ToLower(u)
		if strings.Contains(low, "/asp/audio/") || strings.Contains(low, "hlsaudio") ||
			strings.Contains(low, "mp3/") || strings.Contains(low, "audio.mp4") {
			return
		}
		seen[u] = true
		eps = append(eps, ep{url: u, title: strings.TrimSpace(title)})
	}
	for _, c := range v.Chapters {
		add(c.URL, c.Title)
	}
	for _, c := range v.Video.Chapters {
		add(c.URL, c.Title)
	}
	add(v.HlsURL, "")
	add(v.Video.HlsURL, "")
	if len(eps) == 0 {
		return nil, errors.New("央视接口没给出可用的 m3u8（这个节目可能只支持客户端播放）")
	}

	title := strings.TrimSpace(v.Title)
	if title == "" {
		title = strings.TrimSpace(pageTitle)
	}
	if title == "" {
		title = "央视节目"
	}

	res := &webSiteParse{Title: title, Note: "CCTV 接口解析"}
	for i, e := range eps {
		name := "CCTV 官方线路"
		epName := ""
		if len(eps) > 1 {
			name = "CCTV 第" + itoa(i+1) + "集"
			epName = itoa(i + 1)
			if e.title != "" {
				name += " · " + e.title
				epName = e.title
			}
		}
		res.Lines = append(res.Lines, webSiteLine{
			Key:     guid + "-" + itoa(i),
			Name:    name,
			Href:    e.url,
			Episode: epName,
		})
	}
	return res, nil
}