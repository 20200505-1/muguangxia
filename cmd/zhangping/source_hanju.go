package main

// 韩剧TV（hanju-vod.com）接入片库搜索。
//
// 这个站是 maccms 的皮，搜索页 /vodsearch.html 对非浏览器请求直接 403，
// 但它的联想接口和正文页都是好的，所以走这三步：
//   - 搜索：/index.php/ajax/suggest?mid=1&wd= 拿标题、封面、id；
//   - 详情：/nf-detail/<id>.html 里每个 /nf-play/<id>-<sid>-<nid>.html
//     就是一条分集，按 sid 分组当线路；
//   - 播放：分集不在这里解析成 m3u8（一集一个请求、几十集太慢），而是返回
//     本地环回上的 /play?... ；播放器点开时这个地址现场抓播放页，把
//     player_aaaa 里的 m3u8 用 302 甩过去，mpv 跟过去就开播。
//
// 只监听 127.0.0.1 的随机端口，不写磁盘。

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"zhangping/internal/config"
)

const (
	hanjuSiteKey = "hanju-vod"
	hanjuHome    = "https://hanju-vod.com"
)

type hanjuSource struct {
	once sync.Once
	api  string
	err  error
}

func (s *hanjuSource) start() (string, error) {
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

func (s *hanjuSource) site() (config.Site, bool) {
	api, err := s.start()
	if err != nil || api == "" {
		return config.Site{}, false
	}
	return config.Site{
		Key:        hanjuSiteKey,
		Name:       "韩剧TV",
		Type:       1,
		API:        api,
		Kind:       config.KindJSON,
		Searchable: json.RawMessage(`"1"`),
	}, true
}

// withHanjuSource 把韩剧TV 拼进配置；已经有就跳过。
func (a *app) withHanjuSource(doc *config.Config) *config.Config {
	if doc == nil {
		return nil
	}
	for _, site := range doc.Sites {
		if site.Key == hanjuSiteKey {
			return doc
		}
	}
	site, ok := a.hanju.site()
	if !ok {
		logWebPlay("韩剧TV 搜索源：本地接口起不来，跳过注入")
		return doc
	}
	doc.Sites = append(doc.Sites, site)
	return doc
}

func (s *hanjuSource) serve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	// 分集播放：现场解析，302 甩到真正的 m3u8。接口挂在 /cms 下，
	// 播放地址是 /cms/play，这里按后缀认，别把 /cms/play 当成首页列表。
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

func (s *hanjuSource) writeHome(ctx context.Context, enc *json.Encoder) {
	items, err := hanjuHomeItems(ctx)
	if err != nil {
		logWebPlay("韩剧TV 搜索源：首页失败 (err=%v)", err)
		_ = enc.Encode(map[string]any{"class": []any{}, "list": []any{}, "pagecount": "1"})
		return
	}
	list := make([]map[string]string, 0, len(items))
	for _, it := range items {
		list = append(list, map[string]string{
			"vod_id":      it.URL,
			"vod_name":    it.Title,
			"vod_pic":     it.Pic,
			"vod_remarks": it.Remark,
			"vod_content": "韩剧TV",
		})
	}
	_ = enc.Encode(map[string]any{
		"class":     []map[string]string{{"type_id": "hot", "type_name": "热播"}},
		"list":      list,
		"pagecount": "1",
	})
}

func (s *hanjuSource) writeSearch(ctx context.Context, enc *json.Encoder, kw string) {
	items, err := hanjuSuggest(ctx, kw)
	if err != nil {
		logWebPlay("韩剧TV 搜索源：搜「%s」失败 (err=%v)", kw, err)
		_ = enc.Encode(map[string]any{"list": []any{}, "pagecount": "1"})
		return
	}
	list := make([]map[string]string, 0, len(items))
	for _, it := range items {
		list = append(list, map[string]string{
			"vod_id":      it.URL,
			"vod_name":    it.Title,
			"vod_pic":     it.Pic,
			"vod_remarks": "韩剧TV",
			"vod_content": it.Desc,
		})
	}
	logWebPlay("韩剧TV 搜索源：搜「%s」得到 %d 条", kw, len(list))
	_ = enc.Encode(map[string]any{"list": list, "pagecount": "1"})
}

func (s *hanjuSource) writeDetail(ctx context.Context, enc *json.Encoder, ids string) {
	page := strings.TrimSpace(strings.Split(ids, ",")[0])
	id := hanjuIDFromURL(page)
	if id == "" {
		logWebPlay("韩剧TV 搜索源：看不懂的详情地址 %s", page)
		_ = enc.Encode(map[string]any{"list": []any{}})
		return
	}
	detailURL := hanjuHome + "/nf-detail/" + id + ".html"
	text, err := webSiteGetText(ctx, detailURL, hanjuHome+"/")
	if err != nil {
		logWebPlay("韩剧TV 搜索源：打开详情失败 %s (err=%v)", detailURL, err)
		_ = enc.Encode(map[string]any{"list": []any{}})
		return
	}
	name := hanjuTitle(text)
	if name == "" {
		name = id
	}
	pic := hanjuPic(text)
	lines := hanjuEpisodes(text, id)
	if len(lines) == 0 {
		logWebPlay("韩剧TV 搜索源：详情 %s 没解析到分集", name)
		_ = enc.Encode(map[string]any{"list": []any{}})
		return
	}
	api, _ := s.start()
	froms := make([]string, 0, len(lines))
	plays := make([]string, 0, len(lines))
	for i, eps := range lines {
		froms = append(froms, fmt.Sprintf("线路%d", i+1))
		parts := make([]string, 0, len(eps))
		for _, ep := range eps {
			name := strings.ReplaceAll(strings.ReplaceAll(ep.Name, "$", " "), "#", " ")
			parts = append(parts, fmt.Sprintf("%s$%s/play?id=%s&sid=%d&nid=%d", name, api, id, ep.Sid, ep.Nid))
		}
		plays = append(plays, strings.Join(parts, "#"))
	}
	logWebPlay("韩剧TV 搜索源：详情 %s → %d 条线路", name, len(froms))
	_ = enc.Encode(map[string]any{"list": []map[string]any{{
		"vod_id":        detailURL,
		"vod_name":      name,
		"vod_pic":       pic,
		"vod_content":   hanjuIntro(text),
		"vod_play_from": strings.Join(froms, "$$$"),
		"vod_play_url":  strings.Join(plays, "$$$"),
	}}})
}

// servePlay 抓播放页，取 player_aaaa 里的 url，302 给播放器。
func (s *hanjuSource) servePlay(w http.ResponseWriter, r *http.Request) {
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
	playURL := fmt.Sprintf("%s/nf-play/%s-%d-%d.html", hanjuHome, id, sid, nid)
	text, err := webSiteGetText(ctx, playURL, hanjuHome+"/")
	if err != nil {
		logWebPlay("韩剧TV 搜索源：解析分集失败 %s (err=%v)", playURL, err)
		http.Error(w, "解析失败", http.StatusBadGateway)
		return
	}
	stream := hanjuPlayURL(text)
	if stream == "" {
		logWebPlay("韩剧TV 搜索源：分集里没有 m3u8 %s", playURL)
		http.Error(w, "没有播放地址", http.StatusNotFound)
		return
	}
	logWebPlay("韩剧TV 搜索源：%s → %s", playURL, stream)
	http.Redirect(w, r, stream, http.StatusFound)
}

type hanjuItem struct {
	ID     string
	URL    string
	Title  string
	Pic    string
	Desc   string
	Remark string
}

var (
	reHanjuSidNid  = regexp.MustCompile(`/nf-play/(\d+)-(\d+)-(\d+)\.html`)
	reHanjuDetail  = regexp.MustCompile(`/nf-detail/(\d+)\.html`)
	reHanjuOGImage = regexp.MustCompile(`(?i)<meta[^>]+property="og:image"[^>]+content="([^"]+)"`)
	reHanjuOGAlt   = regexp.MustCompile(`(?i)<meta[^>]+property="og:image:alt"[^>]+content="([^"]+)"`)
	reHanjuTitle   = regexp.MustCompile(`(?is)<h1[^>]*>(.*?)</h1>`)
	reHanjuPageTag = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reHanjuIntro   = regexp.MustCompile(`(?is)<div class="vod-content">(.*?)</div>`)
	reHanjuPlayURL = regexp.MustCompile(`"url":"([^"]+)"`)
	reHanjuTag     = regexp.MustCompile(`(?is)<[^>]+>`)
	reHanjuEPName  = regexp.MustCompile(`(?is)<a[^>]+href="/nf-play/\d+-\d+-\d+\.html"[^>]*>(.*?)</a>`)
)

// hanjuSuggest 走联想接口：搜索页本身 403，这个接口是通的。
func hanjuSuggest(ctx context.Context, kw string) ([]hanjuItem, error) {
	raw := hanjuHome + "/index.php/ajax/suggest?mid=1&wd=" + url.QueryEscape(kw)
	text, err := webSiteGetText(ctx, raw, hanjuHome+"/")
	if err != nil {
		return nil, err
	}
	var payload struct {
		List []struct {
			ID   json.Number `json:"id"`
			Name string      `json:"name"`
			Pic  string      `json:"pic"`
		} `json:"list"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &payload); err != nil {
		return nil, err
	}
	out := make([]hanjuItem, 0, len(payload.List))
	for _, it := range payload.List {
		id := it.ID.String()
		if id == "" || id == "0" {
			continue
		}
		out = append(out, hanjuItem{
			ID:    id,
			URL:   hanjuHome + "/nf-detail/" + id + ".html",
			Title: strings.TrimSpace(it.Name),
			Pic:   strings.ReplaceAll(it.Pic, "\\/", "/"),
		})
	}
	return out, nil
}

// hanjuHomeItems 抓 /nf-type/1.html 的第一页，当首页内容。
func hanjuHomeItems(ctx context.Context) ([]hanjuItem, error) {
	text, err := webSiteGetText(ctx, hanjuHome+"/nf-type/1.html", hanjuHome+"/")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := make([]hanjuItem, 0, 36)
	for _, m := range reHanjuDetail.FindAllStringSubmatch(text, -1) {
		id := m[1]
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, hanjuItem{
			ID:     id,
			URL:    hanjuHome + "/nf-detail/" + id + ".html",
			Title:  "韩剧TV " + id,
			Remark: "韩剧TV",
		})
		if len(out) >= 36 {
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("类型页没有条目")
	}
	// 类型页里链接和标题成对出现，补一次标题和封面。
	for i := range out {
		if name, pic := hanjuCardMeta(text, out[i].ID); name != "" {
			out[i].Title = name
			out[i].Pic = pic
		}
	}
	return out, nil
}

var (
	reHanjuCard = regexp.MustCompile(`(?is)<a[^>]+href="/nf-detail/(\d+)\.html"[^>]*>(.*?)</a>`)
	reHanjuImg  = regexp.MustCompile(`(?i)(?:data-original|data-src|src)="([^"]+)"`)
	reHanjuTtl  = regexp.MustCompile(`(?i)title="([^"]{1,80})"`)
)

func hanjuCardMeta(text, id string) (string, string) {
	for _, m := range reHanjuCard.FindAllStringSubmatch(text, -1) {
		if m[1] != id {
			continue
		}
		block := m[2]
		name := ""
		if t := reHanjuTtl.FindStringSubmatch(block); len(t) > 1 {
			name = strings.TrimSpace(t[1])
		}
		if name == "" {
			name = strings.TrimSpace(plainText(block))
		}
		pic := ""
		if p := reHanjuImg.FindStringSubmatch(block); len(p) > 1 {
			pic = strings.TrimSpace(p[1])
			if strings.HasPrefix(pic, "//") {
				pic = "https:" + pic
			}
		}
		return name, pic
	}
	return "", ""
}

func hanjuIDFromURL(raw string) string {
	if m := reHanjuDetail.FindStringSubmatch(raw); len(m) > 1 {
		return m[1]
	}
	if _, err := strconv.Atoi(raw); err == nil {
		return raw
	}
	return ""
}

func hanjuTitle(text string) string {
	if m := reHanjuTitle.FindStringSubmatch(text); len(m) > 1 {
		if t := strings.TrimSpace(plainText(m[1])); t != "" {
			return t
		}
	}
	if m := reHanjuPageTag.FindStringSubmatch(text); len(m) > 1 {
		t := strings.TrimSpace(plainText(m[1]))
		if i := strings.IndexAny(t, "-_|"); i > 0 {
			t = strings.TrimSpace(t[:i])
		}
		return t
	}
	return ""
}

func hanjuPic(text string) string {
	if m := reHanjuOGImage.FindStringSubmatch(text); len(m) > 1 {
		return strings.TrimSpace(m[1])
	}
	return ""
}

func hanjuIntro(text string) string {
	// 这个站的简介是 <div class="vod-content"><div class="title">简介:</div>
	// <div class="intro">…<div>正文</div>…</div></div>，正文嵌了三层。
	// 以前用非贪婪正则截到第一个 </div>，正好停在「简介:」这个标题上，
	// 详情页就只剩一个光秃秃的「简介：」。改成按 DOM 取整块文本再删标题。
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(text))
	if err != nil {
		if m := reHanjuIntro.FindStringSubmatch(text); len(m) > 1 {
			return m[1]
		}
		return ""
	}
	block := doc.Find(".vod-content").First()
	if block.Length() == 0 {
		return ""
	}
	block.Find(".title, script, style").Remove()
	return strings.Join(strings.Fields(block.Text()), " ")
}

// hanjuPlayURL 从播放页的 player_aaaa 里取 m3u8。
func hanjuPlayURL(text string) string {
	for _, m := range reHanjuPlayURL.FindAllStringSubmatch(text, -1) {
		u := strings.ReplaceAll(m[1], `\/`, "/")
		if strings.Contains(u, ".m3u8") {
			return u
		}
	}
	return ""
}

type hanjuEpisode struct {
	Sid  int
	Nid  int
	Name string
}

// hanjuEpisodes 按 sid 分组分集；详情页里每一集都是一个 /nf-play 链接。
func hanjuEpisodes(text, id string) [][]hanjuEpisode {
	groups := map[int][]hanjuEpisode{}
	order := []int{}
	for _, m := range reHanjuSidNid.FindAllStringSubmatchIndex(text, -1) {
		if m[2] < 0 {
			continue
		}
		if text[m[2]:m[3]] != id {
			continue
		}
		sid, _ := strconv.Atoi(text[m[4]:m[5]])
		nid, _ := strconv.Atoi(text[m[6]:m[7]])
		if sid <= 0 || nid <= 0 {
			continue
		}
		name := ""
		if em := reHanjuEPName.FindStringSubmatch(text[m[0]:]); len(em) > 1 {
			name = strings.TrimSpace(plainText(em[1]))
		}
		if name == "" {
			name = fmt.Sprintf("第%02d集", nid)
		}
		if _, ok := groups[sid]; !ok {
			order = append(order, sid)
		}
		groups[sid] = append(groups[sid], hanjuEpisode{Sid: sid, Nid: nid, Name: name})
	}
	// 线路按 sid 从小到大排，页面里先出现哪条都不影响「线路1/线路2」的顺序。
	sort.Ints(order)
	out := make([][]hanjuEpisode, 0, len(order))
	for _, sid := range order {
		eps := groups[sid]
		// 同一集可能在页面上出现两次（选集格子 + 播放按钮），按 nid 去重。
		seen := map[int]bool{}
		uniq := make([]hanjuEpisode, 0, len(eps))
		for _, ep := range eps {
			if seen[ep.Nid] {
				continue
			}
			seen[ep.Nid] = true
			uniq = append(uniq, ep)
		}
		out = append(out, uniq)
	}
	return out
}

func plainText(raw string) string {
	if raw == "" {
		return ""
	}
	return strings.TrimSpace(reHanjuTag.ReplaceAllString(raw, ""))
}
