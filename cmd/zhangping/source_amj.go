package main

// 爱美剧（amj68.com）接入片库搜索。
//
// 这个站是 maccms 的皮，但 /api.php/provide/vod 是 404（接口关了），只剩网页，
// 好在三页都够用：
//   - 搜索：/vodsearch/-------------.html?wd=<词>，结果在 article.film-card 里，
//     标题、海报、年份地区、「共30集」都是现成的；
//   - 详情：/voddetail/<id>.html，h1 是标题，img.pk-detail-poster 是海报，
//     .pk-synopsis 是简介；线路名在 a.amj-source-option[data-source-sid]，
//     每一集是 /vodplay/<id>-<sid>-<n>.html，按 sid 分组就是一条线路。
//     一部片子通常挂十几二十条线路，正好喂给「这条不行就换一条」；
//   - 播放：/vodplay/... 页里 script#amj-player-data 是一段 JSON，url 就是 m3u8。
//
// 分集不预先解析成 m3u8（一集一个请求，几十集太慢），而是返回本地环回上的
// /play?...；播放器点开时现场抓播放页，把 m3u8 用 302 甩过去。
// 只监听 127.0.0.1 的随机端口，不写磁盘。

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"zhangping/internal/config"
)

const (
	amjSiteKey = "amj-vod"
	amjHome    = "https://amj68.com"
)

type amjSource struct {
	once sync.Once
	api  string
	err  error

	mu        sync.Mutex
	cache     map[string]amjStreamEntry
	resolveMu sync.Mutex
}

// amjStreamEntry 缓一下「这一集解析出来的地址」：播放器会对同一个地址发不止一次
// 请求（探测一次、真播一次），不缓存就得把播放页抓两遍。
type amjStreamEntry struct {
	stream string
	at     time.Time
}

func (s *amjSource) start() (string, error) {
	s.once.Do(func() {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			s.err = err
			return
		}
		srv := &http.Server{
			Handler:           http.HandlerFunc(s.serve),
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() { _ = srv.Serve(ln) }()
		s.api = "http://" + ln.Addr().String() + "/cms"
	})
	return s.api, s.err
}

func (s *amjSource) site() (config.Site, bool) {
	api, err := s.start()
	if err != nil || api == "" {
		return config.Site{}, false
	}
	return config.Site{
		Key:        amjSiteKey,
		Name:       "爱美剧",
		Type:       1,
		API:        api,
		Kind:       config.KindJSON,
		Searchable: json.RawMessage(`"1"`),
	}, true
}

// withAmjSource 把爱美剧拼进配置；已经有就跳过。
func (a *app) withAmjSource(doc *config.Config) *config.Config {
	if doc == nil || inTestBinary() {
		return doc
	}
	for _, site := range doc.Sites {
		if site.Key == amjSiteKey {
			return doc
		}
	}
	site, ok := a.amj.site()
	if !ok {
		logWebPlay("爱美剧 搜索源：本地接口起不来，跳过注入")
		return doc
	}
	doc.Sites = append(doc.Sites, site)
	return doc
}

// inTestBinary 判断自己是不是跑在 go test 里。
// 爱美剧是真网站，用例里注入进去会联网、还会把站点数和结果条数搅乱。
func inTestBinary() bool {
	return flag.Lookup("test.v") != nil
}

func (s *amjSource) serve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	// 接口挂在 /cms 下，播放地址是 /cms/play；按后缀认，别把它当成列表。
	if strings.HasSuffix(r.URL.Path, "/play") {
		s.servePlay(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)

	if ids := strings.TrimSpace(q.Get("ids")); ids != "" {
		s.writeDetail(ctx, enc, ids)
		return
	}
	if wd := strings.TrimSpace(q.Get("wd")); wd != "" {
		s.writeSearch(ctx, enc, wd)
		return
	}
	s.writeHome(ctx, enc)
}

func (s *amjSource) writeHome(ctx context.Context, enc *json.Encoder) {
	items, err := amjHomeItems(ctx)
	if err != nil {
		logWebPlay("爱美剧 搜索源：首页失败 (err=%v)", err)
		_ = enc.Encode(map[string]any{"class": []any{}, "list": []any{}, "pagecount": "1"})
		return
	}
	list := make([]map[string]string, 0, len(items))
	for _, it := range items {
		list = append(list, map[string]string{
			"vod_id":      it.URL,
			"vod_name":    it.Title,
			"vod_pic":     it.Pic,
			"vod_remarks": amjRemark(it),
			"vod_content": it.Desc,
		})
	}
	_ = enc.Encode(map[string]any{
		"class":     []map[string]string{{"type_id": "hot", "type_name": "热播"}},
		"list":      list,
		"pagecount": "1",
	})
}

func (s *amjSource) writeSearch(ctx context.Context, enc *json.Encoder, kw string) {
	items, err := amjSearch(ctx, kw)
	if err != nil {
		logWebPlay("爱美剧 搜索源：搜「%s」失败 (err=%v)", kw, err)
		_ = enc.Encode(map[string]any{"list": []any{}, "pagecount": "1"})
		return
	}
	list := make([]map[string]string, 0, len(items))
	for _, it := range items {
		list = append(list, map[string]string{
			"vod_id":      it.URL,
			"vod_name":    it.Title,
			"vod_pic":     it.Pic,
			"vod_remarks": amjRemark(it),
			"vod_content": it.Desc,
		})
	}
	logWebPlay("爱美剧 搜索源：搜「%s」得到 %d 条", kw, len(list))
	_ = enc.Encode(map[string]any{"list": list, "pagecount": "1"})
}

func (s *amjSource) writeDetail(ctx context.Context, enc *json.Encoder, ids string) {
	page := strings.TrimSpace(strings.Split(ids, ",")[0])
	id := amjIDFromURL(page)
	if id == "" {
		logWebPlay("爱美剧 搜索源：看不懂的详情地址 %s", page)
		_ = enc.Encode(map[string]any{"list": []any{}})
		return
	}
	detailURL := amjHome + "/voddetail/" + id + ".html"
	text, err := webSiteGetText(ctx, detailURL, amjHome+"/")
	if err != nil {
		logWebPlay("爱美剧 搜索源：打开详情失败 %s (err=%v)", detailURL, err)
		_ = enc.Encode(map[string]any{"list": []any{}})
		return
	}
	detail := amjParseDetail(text, id)
	if detail.Name == "" {
		detail.Name = id
	}
	if len(detail.Lines) == 0 {
		logWebPlay("爱美剧 搜索源：详情 %s 没解析到分集", detail.Name)
		_ = enc.Encode(map[string]any{"list": []any{}})
		return
	}
	api, err := s.start()
	if err != nil {
		logWebPlay("爱美剧 搜索源：本地接口不可用 (err=%v)", err)
		_ = enc.Encode(map[string]any{"list": []any{}})
		return
	}
	froms := make([]string, 0, len(detail.Lines))
	plays := make([]string, 0, len(detail.Lines))
	for _, line := range detail.Lines {
		name := strings.TrimSpace(line.Name)
		if name == "" {
			name = fmt.Sprintf("线路%d", line.Sid)
		}
		froms = append(froms, amjSafeName(name))
		parts := make([]string, 0, len(line.Episodes))
		for _, ep := range line.Episodes {
			parts = append(parts, fmt.Sprintf("%s$%s/play?id=%s&sid=%d&nid=%d",
				amjSafeName(ep.Name), api, id, ep.Sid, ep.Nid))
		}
		plays = append(plays, strings.Join(parts, "#"))
	}
	logWebPlay("爱美剧 搜索源：详情 %s → %d 条线路、%d 集", detail.Name, len(froms), len(detail.Lines[0].Episodes))
	_ = enc.Encode(map[string]any{"list": []map[string]any{{
		"vod_id":        detailURL,
		"vod_name":      detail.Name,
		"vod_pic":       detail.Pic,
		"vod_content":   detail.Intro,
		"vod_play_from": strings.Join(froms, "$$$"),
		"vod_play_url":  strings.Join(plays, "$$$"),
	}}})
}

// servePlay 抓播放页，取 amj-player-data 里的 url，302 给播放器。
func (s *amjSource) servePlay(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := strings.TrimSpace(q.Get("id"))
	sid, _ := strconv.Atoi(q.Get("sid"))
	nid, _ := strconv.Atoi(q.Get("nid"))
	if id == "" || sid <= 0 || nid <= 0 {
		http.Error(w, "参数不全", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	playURL := fmt.Sprintf("%s/vodplay/%s-%d-%d.html", amjHome, id, sid, nid)
	if cached, ok := s.cachedStream(playURL); ok {
		http.Redirect(w, r, cached, http.StatusFound)
		return
	}
	// 播放器常把同一个地址同时要两遍（探测一遍、真播一遍）。串一下，
	// 让第二个请求直接吃第一个的结果，别把播放页抓四遍。
	s.resolveMu.Lock()
	defer s.resolveMu.Unlock()
	if cached, ok := s.cachedStream(playURL); ok {
		http.Redirect(w, r, cached, http.StatusFound)
		return
	}
	text, err := webSiteGetText(ctx, playURL, amjHome+"/")
	if err != nil {
		logWebPlay("爱美剧 搜索源：解析分集失败 %s (err=%v)", playURL, err)
		http.Error(w, "解析失败", http.StatusBadGateway)
		return
	}
	stream := amjStream(text)
	if stream == "" {
		// 有些线路（优酷那种）播放页里是加密串，本地解不了，但页面自己留了
		// 一条「同集换到这条线路」的 link（例如 /vodplay/<id>-1-<n>.html）。
		// 跟着它走一次，多半就能拿到明文的 m3u8。
		if alt := amjAltPlayLink(text, id); alt != "" && alt != playURL {
			if altText, altErr := webSiteGetText(ctx, alt, amjHome+"/"); altErr == nil {
				if altStream := amjStream(altText); altStream != "" {
					logWebPlay("爱美剧 搜索源：%s 是加密线路，改走 %s", playURL, alt)
					stream = altStream
					playURL = alt
				}
			}
		}
	}
	if stream == "" {
		logWebPlay("爱美剧 搜索源：分集里没有播放地址 %s (query=%s)", playURL, r.URL.RawQuery)
		http.Error(w, "没有播放地址", http.StatusNotFound)
		return
	}
	logWebPlay("爱美剧 搜索源：%s → %s", playURL, stream)
	s.putStream(playURL, stream)
	http.Redirect(w, r, stream, http.StatusFound)
}

const amjStreamTTL = 3 * time.Minute

func (s *amjSource) cachedStream(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.cache[key]
	if !ok || time.Since(entry.at) > amjStreamTTL {
		return "", false
	}
	return entry.stream, true
}

func (s *amjSource) putStream(key, stream string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cache == nil || len(s.cache) > 128 {
		s.cache = map[string]amjStreamEntry{}
	}
	s.cache[key] = amjStreamEntry{stream: stream, at: time.Now()}
}

type amjItem struct {
	ID    string
	URL   string
	Title string
	Pic   string
	Desc  string
	State string
}

func amjRemark(it amjItem) string {
	if it.State != "" {
		return it.State
	}
	return "爱美剧"
}

type amjEpisode struct {
	Sid  int
	Nid  int
	Name string
}

type amjLine struct {
	Sid      int
	Name     string
	Episodes []amjEpisode
}

type amjDetail struct {
	Name  string
	Pic   string
	Intro string
	Lines []amjLine
}

var (
	reAmjDetailURL = regexp.MustCompile(`/voddetail/(\d+)\.html`)
	reAmjPlayURL   = regexp.MustCompile(`/vodplay/(\d+)-(\d+)-(\d+)\.html`)
	reAmjStream    = regexp.MustCompile(`"url"\s*:\s*"((?:[^"\\]|\\.)*)"`)
)

func amjIDFromURL(raw string) string {
	if m := reAmjDetailURL.FindStringSubmatch(raw); len(m) > 1 {
		return m[1]
	}
	if _, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil {
		return strings.TrimSpace(raw)
	}
	return ""
}

// amjSearch 走搜索页：结果条目是 article.film-card。
func amjSearch(ctx context.Context, kw string) ([]amjItem, error) {
	raw := amjHome + "/vodsearch/-------------.html?wd=" + url.QueryEscape(kw)
	text, err := webSiteGetText(ctx, raw, amjHome+"/")
	if err != nil {
		return nil, err
	}
	items := amjCards(text)
	if len(items) == 0 {
		return nil, fmt.Errorf("搜索页没有解析到条目（%d 字节，可能被当成验证页了）", len(text))
	}
	return amjDedupeTitles(amjDropTrailers(items)), nil
}

// amjDedupeTitles 同名条目只留第一条：站里同一部剧常挂好几份（「谷雨 共30集」
// 「谷雨 更新至15集」「谷雨 更新至20集」），合并到详情页就是三个一模一样的
// 「爱美剧」按钮，点哪个都一样。站方的排序就是相关度，留第一条即可。
func amjDedupeTitles(items []amjItem) []amjItem {
	if len(items) <= 1 {
		return items
	}
	seen := map[string]bool{}
	out := make([]amjItem, 0, len(items))
	for _, it := range items {
		key := amjTitleKey(it.Title)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, it)
	}
	if len(out) == 0 {
		return items
	}
	return out
}

func amjTitleKey(title string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(title)) {
		switch r {
		case ' ', '\t', '　', '·', '・', ':', '：', '-', '—', '(', ')', '（', '）', '[', ']', '【', '】':
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// amjDropTrailers 把预告/花絮/解说这类条目从搜索结果里摘掉：它们本来就没有正片，
// 混在结果里只会让「谷雨」这种词冒出三条同名来源，分不清点哪个。
// 全是这类条目时（比如搜的就是「预告片」）原样返回，不至于搜出空白。
func amjDropTrailers(items []amjItem) []amjItem {
	if len(items) <= 1 {
		return items
	}
	keep := make([]amjItem, 0, len(items))
	for _, it := range items {
		if amjIsTrailer(it.Title) {
			continue
		}
		keep = append(keep, it)
	}
	if len(keep) == 0 {
		return items
	}
	return keep
}

func amjIsTrailer(title string) bool {
	for _, word := range []string{"预告", "花絮", "解说", "特辑", "片花"} {
		if strings.Contains(title, word) {
			return true
		}
	}
	return false
}

// amjHomeItems 抓首页的推荐卡片；首页就是最新更新，够当入口。
func amjHomeItems(ctx context.Context) ([]amjItem, error) {
	text, err := webSiteGetText(ctx, amjHome+"/", amjHome+"/")
	if err != nil {
		return nil, err
	}
	items := amjCards(text)
	if len(items) == 0 {
		return nil, fmt.Errorf("首页没有解析到条目")
	}
	if len(items) > 48 {
		items = items[:48]
	}
	return items, nil
}

// amjCards 从任意一页里挑出 article.film-card。
func amjCards(text string) []amjItem {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(text))
	if err != nil {
		return nil
	}
	out := make([]amjItem, 0, 24)
	seen := map[string]bool{}
	doc.Find("article.film-card").Each(func(_ int, card *goquery.Selection) {
		href, _ := card.Find("a.poster-link").Attr("href")
		id := amjIDFromURL(href)
		if id == "" {
			if id = amjIDFromURL(card.Find("h3 a").AttrOr("href", "")); id == "" {
				return
			}
		}
		if seen[id] {
			return
		}
		seen[id] = true
		name := strings.TrimSpace(card.Find("h3").First().Text())
		if name == "" {
			name = strings.TrimSpace(card.Find("img").AttrOr("alt", ""))
			name = strings.TrimSuffix(name, "海报")
		}
		img := strings.TrimSpace(card.Find("img").AttrOr("data-src", ""))
		if img == "" {
			img = strings.TrimSpace(card.Find("img").AttrOr("src", ""))
		}
		out = append(out, amjItem{
			ID:    id,
			URL:   amjHome + "/voddetail/" + id + ".html",
			Title: name,
			Pic:   img,
			Desc:  strings.TrimSpace(card.Find("p").First().Text()),
			State: strings.TrimSpace(card.Find(".film-state").First().Text()),
		})
	})
	return out
}

// amjParseDetail 解析详情页：标题、海报、简介，以及按线路分好的分集。
func amjParseDetail(text, id string) amjDetail {
	out := amjDetail{}
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(text))
	if err != nil {
		return out
	}
	out.Name = strings.TrimSpace(doc.Find("h1").First().Text())
	out.Pic = strings.TrimSpace(doc.Find("img.pk-detail-poster").First().AttrOr("src", ""))
	if out.Pic == "" {
		out.Pic = strings.TrimSpace(doc.Find("meta[property='og:image']").AttrOr("content", ""))
	}
	if syn := doc.Find(".pk-synopsis").First(); syn.Length() > 0 {
		syn.Find("script, style").Remove()
		out.Intro = strings.Join(strings.Fields(syn.Text()), " ")
	}
	names := map[int]string{}
	doc.Find("a.amj-source-option").Each(func(_ int, s *goquery.Selection) {
		sid, err := strconv.Atoi(strings.TrimSpace(s.AttrOr("data-source-sid", "")))
		if err != nil || sid <= 0 {
			return
		}
		names[sid] = strings.TrimSpace(s.AttrOr("data-source-name", ""))
	})
	doc.Find("div[data-pk-source-panel]").Each(func(_ int, panel *goquery.Selection) {
		sid, err := strconv.Atoi(strings.TrimSpace(panel.AttrOr("data-pk-source-panel", "")))
		if err != nil || sid <= 0 {
			return
		}
		line := amjLine{Sid: sid, Name: names[sid]}
		panel.Find("a.module-play-list-link").Each(func(_ int, a *goquery.Selection) {
			href := a.AttrOr("href", "")
			m := reAmjPlayURL.FindStringSubmatch(href)
			if len(m) < 4 || m[1] != id {
				return
			}
			lineSid, _ := strconv.Atoi(m[2])
			nid, _ := strconv.Atoi(m[3])
			if lineSid != sid || nid <= 0 {
				return
			}
			name := strings.TrimSpace(a.Text())
			if name == "" {
				name = fmt.Sprintf("第%d集", nid)
			}
			line.Episodes = append(line.Episodes, amjEpisode{Sid: sid, Nid: nid, Name: name})
		})
		if len(line.Episodes) > 0 {
			out.Lines = append(out.Lines, line)
		}
	})
	return out
}

// amjStream 从播放页里取 m3u8。数据在 script#amj-player-data 的 JSON 里，
// 斜杠是转义过的，JSON 解不出来时再退一步用正则捞。
func amjStream(text string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(text))
	if err == nil {
		raw := strings.TrimSpace(doc.Find("#amj-player-data").First().Text())
		if raw != "" {
			var payload struct {
				URL string `json:"url"`
			}
			if json.Unmarshal([]byte(raw), &payload) == nil {
				if u := amjCleanStream(payload.URL); u != "" {
					return u
				}
			}
		}
	}
	for _, m := range reAmjStream.FindAllStringSubmatch(text, -1) {
		if u := amjCleanStream(m[1]); u != "" {
			return u
		}
	}
	return ""
}

func amjCleanStream(raw string) string {
	u := strings.TrimSpace(raw)
	u = strings.ReplaceAll(u, `\/`, "/")
	u = strings.ReplaceAll(u, `\u0026`, "&")
	if !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return ""
	}
	if !strings.Contains(u, ".m3u8") && !strings.Contains(u, ".mp4") {
		return ""
	}
	return u
}

// amjAltPlayLink 读播放页 JSON 里的 link：同一集在另一条线路上的地址。
func amjAltPlayLink(text, id string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(text))
	if err != nil {
		return ""
	}
	raw := strings.TrimSpace(doc.Find("#amj-player-data").First().Text())
	if raw == "" {
		return ""
	}
	var payload struct {
		Link string `json:"link"`
	}
	if json.Unmarshal([]byte(raw), &payload) != nil {
		return ""
	}
	link := strings.ReplaceAll(strings.TrimSpace(payload.Link), `\/`, "/")
	if link == "" {
		return ""
	}
	if m := reAmjPlayURL.FindStringSubmatch(link); len(m) < 4 || m[1] != id {
		return ""
	}
	if strings.HasPrefix(link, "http://") || strings.HasPrefix(link, "https://") {
		return link
	}
	return amjHome + "/" + strings.TrimPrefix(link, "/")
}

// amjSafeName 去掉 CMS 列表里当分隔符用的 $ 和 #。
func amjSafeName(raw string) string {
	name := strings.TrimSpace(raw)
	name = strings.ReplaceAll(name, "$", " ")
	name = strings.ReplaceAll(name, "#", " ")
	if name == "" {
		return "正片"
	}
	return name
}
