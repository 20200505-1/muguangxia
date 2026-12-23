package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// 网站页的「全网搜」：一个关键词同时问遍收藏夹里每个站点自己的搜索页，
// 按真实响应速度排开——哪家快、哪家有货、哪家被验证码挡住，一屏看清，
// 不必一个个点进去试。
//
// 只测「这一下能不能出结果页」：拿首屏正文、数结果条数、认几个详情链接。
// 视频能不能播不在这一层判断（那要进详情页选线路，每家结构都不一样）。

type siteSearchItem struct {
	Title   string
	URL     string
	Pic     string
	Quality string
}

type siteSearchHit struct {
	Name  string // 站点名，直接用收藏夹里的名字
	Host  string
	URL   string // 这个站的搜索结果页；没有固定搜索路由时为空
	Ms    int64  // 首字节到拿完首屏的耗时
	State string // ok / spa / empty / blocked / timeout / direct
	Total int    // 页面自己报的结果条数，认不出就是 0
	Note  string
	Items []siteSearchItem
	// Links 是这一页上数出来的详情链接条数：卡片的「可点 N 条」。
	Links int
	// Quality 是结果里出现过的最高画质（4K / 1080P / 720P / HD / TC）。
	Quality string
	// Sources 是抽一部片子进详情页数出来的播放线路数，Episodes 是它的集数；
	// 数不出来就是 0，卡片上不显示。
	Sources  int
	Episodes int
}

type siteAggregate struct {
	kw      string
	at      time.Time
	running bool
	hits    []siteSearchHit
	mu      sync.Mutex
	// total 是这一趟要问几家；和 hits 的长度一比就知道还有多少在路上。
	total int
	// localLabel 是现在网页停着的那个站叫什么，用来给「只在这个站里搜」的
	// 回落按钮起名。
	localLabel string
}

const (
	// 单次探测的上限。这批站点普遍不快，又挨着被限流，第一次常常卡在 TLS
	// 握手上；所以超时要重试一次（见 probeSiteSearch），整体仍控制在十秒内。
	siteAggProbeTimeout = 5 * time.Second
	// 只读够用的那一截：这批搜索页大多几十 KB，整页拖下来又慢又容易吃限速，
	// 而条数与前几条结果都在前半部分。
	siteAggBodyLimit = 96 << 10
	siteAggAttempts  = 2
)

var (
	// 「共 17 部」「共 57 个结果」这类自带条数，抓到就能直接显示，比数链接准。
	reAggTotal = regexp.MustCompile(`共\s*(\d+)\s*(?:部|个|条)`)
	// 详情链接：各家路由不一样，认最常见的几种。
	reAggItem = regexp.MustCompile(`<a[^>]+href="([^"]*(?:/voddetail/|/detail/|/movie/|/vodplay/)[^"]*)"[^>]*>([^<]{2,60})</a>`)
	// 站方自己的门槛：访问密码、图形验证码、人机校验。
	reAggBlock = regexp.MustCompile(`需要密码访问|访问密码|请输入验证码|安全验证|人机验证|访问此数据需要`)
	// 结果靠前端脚本现拉的站（Vue/React 挂在 #app 上、整页只有脚本），
	// Go 这边读不到正文——别据此判成「没搜到」，那会冤枉人。
	reAggSpa = regexp.MustCompile(`(?i)<div id="app"|vue\.global|react(?:\.production)?\.min\.js|hls\.js|page-loader`)
)

// startSiteAggregate 起一次全网搜。站点清单在启动时就拷一份，搜索途中用户
// 增删站点不会让统计错位。
func (a *app) startSiteAggregate(kw, localLabel string) {
	kw = strings.TrimSpace(kw)
	if kw == "" {
		return
	}
	if len(a.web.sites) == 0 {
		a.setWebNotice("左侧还没有收藏的网站，先加一个再搜")
		return
	}
	agg := &siteAggregate{kw: kw, at: time.Now(), running: true, localLabel: localLabel}
	a.web.agg = agg
	sites := append([]webSite(nil), a.web.sites...)
	a.setWebNotice("正在问 " + strconv.Itoa(len(sites)) + " 个站点「" + kw + "」")
	go a.runSiteAggregate(agg, sites)
}

// startSiteSearchFlow 是网站页顶栏搜索框的回车入口：不再只问眼前这个站，
// 而是先把收藏的每个站点都问一遍，按响应速度摊开给人挑。
func (a *app) startSiteSearchFlow(localLabel string) {
	kw := strings.TrimSpace(a.web.siteQuery)
	if kw == "" {
		a.setWebNotice("先输片名，再回车")
		return
	}
	a.startSiteAggregate(kw, localLabel)
}

func (a *app) runSiteAggregate(agg *siteAggregate, sites []webSite) {
	// 谁先回来谁先上榜：慢站还在问的时候，快的几家已经能点开了。
	// 排序放在渲染那边做（见 webAggregatePanel），这里只管收。
	agg.mu.Lock()
	agg.total = len(sites)
	agg.mu.Unlock()

	done := make(chan siteSearchHit, len(sites))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i := range sites {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			done <- probeSiteSearch(sites[i], agg.kw)
		}(i)
	}
	go func() {
		wg.Wait()
		close(done)
	}()
	for hit := range done {
		agg.mu.Lock()
		agg.hits = append(agg.hits, hit)
		agg.mu.Unlock()
	}

	agg.mu.Lock()
	agg.running = false
	agg.mu.Unlock()
}

// sortSiteSearchHits 先分组：有货的（首页正文里就能数出结果、或者结果由站内
// 脚本现拉的）排前面，并且这一组内部按耗时从快到慢——用户要的就是「谁快」；
// 没有固定搜索地址、只能进站自己搜的跟在后面；没搜到、要验证码、连不上的垫底。
func sortSiteSearchHits(hits []siteSearchHit) {
	rank := func(s string) int {
		switch s {
		case "ok", "spa":
			return 0
		case "direct":
			return 1
		}
		return 2
	}
	sort.SliceStable(hits, func(i, j int) bool {
		ri, rj := rank(hits[i].State), rank(hits[j].State)
		if ri != rj {
			return ri < rj
		}
		// 没有实测耗时的（站内搜）按站名排，别让它拿 0ms 冒充最快。
		if hits[i].Ms == 0 || hits[j].Ms == 0 {
			return hits[i].Name < hits[j].Name
		}
		return hits[i].Ms < hits[j].Ms
	})
}

// probeSiteSearch 问一个站点的搜索页。有固定路由就拼地址直连；没有的标成
// direct，让面板那边的按钮改走「打开这个站 + 用它自己的搜索框」。
func probeSiteSearch(site webSite, kw string) siteSearchHit {
	hit := siteSearchHit{Name: site.Name, Host: webHost(site.URL)}
	target, _ := siteSearchURLForHost(hit.Host, kw)
	if target == "" {
		hit.State = "direct"
		hit.Note = "站内搜"
		return hit
	}
	hit.URL = target

	// 一次不通再来一次：这批站对首包很不客气，第一次往往卡在握手上，
	// 第二次蹭上已经打通的连接就快了。次数有上限，别把面板拖成白板。
	var body []byte
	var lastErr error
	var ms int64
	for attempt := 0; attempt < siteAggAttempts; attempt++ {
		b, m, err := fetchSiteSearchPage(target)
		ms += m
		if err == nil {
			body, lastErr = b, nil
			break
		}
		lastErr = err
		if !isProbeTimeout(err) {
			break
		}
		if attempt+1 < siteAggAttempts {
			time.Sleep(200 * time.Millisecond)
		}
	}
	hit.Ms = ms
	if lastErr != nil {
		hit.State = "timeout"
		switch {
		case isProbeTimeout(lastErr):
			hit.Note = "响应超时"
		case errors.Is(lastErr, errSiteAggStatus):
			hit.Note = "站点报错"
		default:
			hit.Note = "连不上"
		}
		return hit
	}
	if len(body) == 0 {
		hit.State = "timeout"
		hit.Note = "响应超时"
		return hit
	}
	classifySiteSearchPage(&hit, string(body))
	// 有货就顺手进详情页数一下线路，卡片要显示「几条线能播」。
	if hit.State == "ok" && len(hit.Items) > 0 {
		probeFirstDetail(&hit)
	}
	return hit
}

// fetchSiteSearchPage 取一页搜索结果的正文，返回耗时与错误。
func fetchSiteSearchPage(target string) ([]byte, int64, error) {
	return fetchPage(target, siteAggProbeTimeout)
}

func fetchPage(target string, timeout time.Duration) ([]byte, int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", webUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*")

	start := time.Now()
	resp, err := probeClient.Do(req)
	if err != nil {
		return nil, time.Since(start).Milliseconds(), err
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, siteAggBodyLimit))
	ms := time.Since(start).Milliseconds()

	if resp.StatusCode >= 500 {
		return nil, ms, errSiteAggStatus
	}
	if readErr != nil && len(body) == 0 {
		return nil, ms, context.DeadlineExceeded
	}
	return body, ms, nil
}

var errSiteAggStatus = errors.New("aggregate: site returned 5xx")

func isProbeTimeout(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "timeout") ||
		strings.Contains(err.Error(), "timed out") || strings.Contains(err.Error(), "TLS handshake")
}

// classifySiteSearchPage 认三种页面：被站方门槛挡住的、有结果的、空结果的。
// 有结果的这一档顺手把卡片要用的东西抽出来：能点进去的条目（带封面）、
// 结果里出现过的最高画质。
func classifySiteSearchPage(hit *siteSearchHit, body string) {
	if reAggBlock.MatchString(body) {
		hit.State = "blocked"
		hit.Note = "要过验证码/密码"
		return
	}
	if m := reAggTotal.FindStringSubmatch(body); len(m) > 1 {
		hit.Total, _ = strconv.Atoi(m[1])
	}
	if doc, err := goquery.NewDocumentFromReader(strings.NewReader(body)); err == nil {
		seen := map[string]bool{}
		doc.Find("a[href]").EachWithBreak(func(_ int, s *goquery.Selection) bool {
			href, _ := s.Attr("href")
			href = strings.TrimSpace(href)
			if !isDetailHref(href) || seen[href] {
				return true
			}
			seen[href] = true
			hit.Links++
			if len(hit.Items) >= 4 {
				return true
			}
			title := aggCleanTitle(s.Text())
			if len([]rune(title)) < 2 {
				// 图在 <a> 里、字在外面（MacCMS 的列表常这么写）：先看图片自己的
				// alt/title，那才是站方给这张海报写的片名；都没有再往上找一行。
				title = aggCleanTitle(imgTitle(s))
			}
			if len([]rune(title)) < 2 {
				if p := s.Parent(); p.Length() > 0 {
					title = aggCleanTitle(p.Text())
				}
			}
			pic := ""
			if img := s.Find("img").First(); img.Length() > 0 {
				pic, _ = img.Attr("src")
				if strings.TrimSpace(pic) == "" {
					pic, _ = img.Attr("data-original")
				}
			}
			// 画质多半不在 <a> 里，而是这一行旁边的「1080P」：父节点够短就当这一行读。
			rowText := ""
			if p := s.Parent(); p.Length() > 0 {
				if t := aggCleanTitle(p.Text()); len([]rune(t)) <= 120 {
					rowText = t
				}
			}
			hit.Items = append(hit.Items, siteSearchItem{
				Title:   truncateRunes(title, 28),
				URL:     absURL(hit.URL, href),
				Pic:     absURL(hit.URL, pic),
				Quality: bestQuality(title, href, rowText),
			})
			return true
		})
		for i := range hit.Items {
			hit.Quality = higherQuality(hit.Quality, hit.Items[i].Quality)
		}
		if hit.Quality == "" {
			hit.Quality = bestQuality(body)
		}
	}
	if hit.Links == 0 && len(hit.Items) == 0 {
		// 老路子兜底：goquery 没解析出东西时，用正则再试一遍。
		for _, m := range reAggItem.FindAllStringSubmatch(body, 12) {
			title := aggCleanTitle(stripHTML(m[2]))
			if len([]rune(title)) < 2 {
				continue
			}
			hit.Items = append(hit.Items, siteSearchItem{Title: truncateRunes(title, 28), URL: absURL(hit.URL, m[1]),
				Quality: bestQuality(title)})
			hit.Links++
			if len(hit.Items) >= 4 {
				break
			}
		}
	}
	switch {
	case hit.Total > 0 || hit.Links > 0:
		hit.State = "ok"
		if hit.Total == 0 {
			hit.Total = hit.Links
		}
	case reAggSpa.MatchString(body):
		// 页面是个空壳，结果由站内脚本去拉：链接本身有效，点开就能看到结果。
		hit.State = "spa"
		hit.Note = "结果在网页里"
	default:
		hit.State = "empty"
		hit.Note = "没搜到"
	}
}

// isDetailHref 认详情页链接：各家路由不一样，认最常见的几种词根。
func isDetailHref(href string) bool {
	if href == "" || strings.HasPrefix(href, "#") || strings.HasPrefix(href, "javascript:") {
		return false
	}
	for _, k := range []string{"/voddetail/", "/detail/", "/movie/", "/vodplay/", "/vod/", "detail-", "&id=", "?id="} {
		if strings.Contains(href, k) {
			return true
		}
	}
	return false
}

// imgTitle 取 <a> 里那张海报自带的片名：MacCMS 的列表把字写在 <a> 外面，
// 但 alt 里往往就有一份，比把整行文字（序号＋状态＋画质）当片名准得多。
func imgTitle(s *goquery.Selection) string {
	img := s.Find("img").First()
	if img.Length() == 0 {
		return ""
	}
	for _, attr := range []string{"alt", "title"} {
		if v, ok := img.Attr(attr); ok && len([]rune(strings.TrimSpace(v))) >= 2 {
			return v
		}
	}
	return ""
}

// aggCleanTitle 把列表里的片名收拾干净：合并连续空白，去掉站方排在标题前面的
// 序号（「1 已完结 剑侠」「02、八仙传」）——那是这一页的行号，不是片名。
func aggCleanTitle(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return reAggTitleIdx.ReplaceAllString(s, "")
}

var reAggTitleIdx = regexp.MustCompile(`^\s*\d{1,3}\s*[、.．:：]?\s*`)

// absURL 把页面里的相对地址补成绝对地址；补不出来就原样返回。
func absURL(base, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "//") {
		if strings.HasPrefix(raw, "//") {
			return "https:" + raw
		}
		return ""
	}
	bu, err := url.Parse(base)
	if err != nil {
		return raw
	}
	ru, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return bu.ResolveReference(ru).String()
}

func truncateRunes(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n]) + "…"
}

// aggQualities 从低到高排：卡片上只报最高的那一档。
var aggQualities = []struct{ key, label string }{
	{"tc", "TC"}, {"枪版", "TC"},
	{"hd", "HD"}, {"高清", "HD"},
	{"bd", "BD"}, {"蓝光", "BD"},
	{"720", "720P"},
	{"1080", "1080P"},
	{"4k", "4K"}, {"2160", "4K"},
}

// bestQuality 在给定文本里找画质标记，返回最高那一档；认不出返回空。
func bestQuality(texts ...string) string {
	best := ""
	bestRank := -1
	for _, t := range texts {
		if t == "" {
			continue
		}
		low := strings.ToLower(t)
		for i, q := range aggQualities {
			if strings.Contains(low, q.key) && i > bestRank {
				bestRank, best = i, q.label
			}
		}
	}
	return best
}

// higherQuality 取两档里更高的那个。
func higherQuality(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	rank := func(s string) int {
		for i, q := range aggQualities {
			if q.label == s {
				return i
			}
		}
		return -1
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

// probeFirstDetail 拿第一条结果进详情页，数这部片子有几条播放线路、多少集。
// 搜索页只给标题和链接，「这个站有几条线能播」要到详情页才看得到；数不出来
// 就留 0，卡片上不显示这一项，不编。
func probeFirstDetail(hit *siteSearchHit) {
	if len(hit.Items) == 0 || hit.Items[0].URL == "" {
		return
	}
	body, _, err := fetchPage(hit.Items[0].URL, 3500*time.Millisecond)
	if err != nil || len(body) == 0 {
		return
	}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(string(body)))
	if err != nil {
		return
	}
	sids := map[string]bool{}
	eps := 0
	doc.Find("a[href]").Each(func(_ int, s *goquery.Selection) {
		href, _ := s.Attr("href")
		if sid, ok := playSID(href); ok {
			sids[sid] = true
			eps++
		}
	})
	hit.Sources, hit.Episodes = len(sids), eps
	if q := bestQuality(string(body)); q != "" {
		hit.Quality = higherQuality(hit.Quality, q)
	}
}

// playSID 从播放地址里认出「第几条线路」：MacCMS 的 /vodplay/123-2-5.html 中间
// 那个数就是线路号，带 ?sid= 的也认。
func playSID(href string) (string, bool) {
	low := strings.ToLower(href)
	if !strings.Contains(low, "play") {
		return "", false
	}
	if m := regexp.MustCompile(`[?&]sid=(\d+)`).FindStringSubmatch(low); len(m) > 1 {
		return m[1], true
	}
	if m := regexp.MustCompile(`(\d+)-(\d+)-(\d+)\.html`).FindStringSubmatch(low); len(m) > 2 {
		return m[2], true
	}
	return "", false
}
