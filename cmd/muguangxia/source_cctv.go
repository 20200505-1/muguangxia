package main

import (
	"context"
	"encoding/json"
	"html"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"zhangping/internal/config"
)

// cctvSiteKey 是内置央视片源的固定 key，用来避免重复注入。
const cctvSiteKey = "cctv-search"

// cctvSource 把央视网的节目库包成一路内置片源。做法是本地回环上起一个
// TVBox JSON（type 1）接口，让片库搜索像对待普通站点那样请求它：
//   - 搜索：search.cctv.com 是服务端渲染的，直接抓结果列表；
//   - 详情：节目页里的 32 位视频 ID 交给 vdn 接口换 m3u8（web_cctv.go），
//     分集清单直接当播放地址返回，点开就是直链，不用再走网页接管。
//
// 只监听 127.0.0.1 的随机端口，不出网、不写磁盘。
type cctvSource struct {
	once sync.Once
	api  string
	err  error
}

// start 懒启动本地接口，返回站点的 API 地址。
func (s *cctvSource) start() (string, error) {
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

// site 返回可以直接塞进片库配置的站点条目。
func (s *cctvSource) site() (config.Site, bool) {
	api, err := s.start()
	if err != nil || api == "" {
		return config.Site{}, false
	}
	return config.Site{
		Key:        cctvSiteKey,
		Name:       "央视",
		Type:       1,
		API:        api,
		Kind:       config.KindJSON,
		Searchable: json.RawMessage(`"1"`),
	}, true
}

func (s *cctvSource) serve(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	q := r.URL.Query()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	enc := json.NewEncoder(w)

	if ids := strings.TrimSpace(q.Get("ids")); ids != "" {
		s.writeDetail(ctx, enc, ids)
		return
	}
	if wd := strings.TrimSpace(q.Get("wd")); wd != "" {
		s.writeSearch(ctx, wd, enc)
		return
	}
	// 首页与分类：片库体检要求「分类里有片、点开有分集」，所以这里给一份
	// 长期在线的央视纪录片精选，央视真正的内容还是从搜索进来。
	list := make([]map[string]string, 0, len(cctvFeatured))
	for _, f := range cctvFeatured {
		list = append(list, map[string]string{
			"vod_id":      f.URL,
			"vod_name":    f.Name,
			"vod_pic":     f.Pic,
			"vod_remarks": f.Remark,
			"vod_content": "央视网节目库",
		})
	}
	_ = enc.Encode(map[string]any{
		"class":     []map[string]string{{"type_id": "cctv", "type_name": "央视"}},
		"list":      list,
		"pagecount": "1",
	})
}

// cctvFeatured 是央视网节目库里长期稳定的几部纪录片，只用来让片库在首页/
// 分类里看得见内容、并通过片库体检；每条的节目页都能解析出完整分集。
var cctvFeatured = []struct {
	Name   string
	URL    string
	Pic    string
	Remark string
}{
	{
		Name:   "超级工程",
		URL:    "https://tv.cctv.com/2012/12/10/VIDA1355149961979490.shtml",
		Remark: "央视 · 12 集",
	},
	{
		Name:   "如果国宝会说话",
		URL:    "https://tv.cctv.com/2017/12/29/VIDAMZlRMuEdLK4MFt2vlhmC171229.shtml",
		Remark: "央视 · 12 集",
	},
	{
		Name:   "航拍中国（第四季）",
		URL:    "https://tv.cctv.com/2022/11/18/VIDAcOEyu03TQNjJL8FpNJDh221118.shtml",
		Pic:    "https://p1.img.cctvpic.com/fmspic/vms/image/13231c868dc55b411a669271656ce6ca.jpg",
		Remark: "央视 · 11 集",
	},
	{
		Name:   "水下中国",
		URL:    "https://tv.cctv.com/2020/08/10/VIDAPTKTf7qNyOwA8aipqQ34200810.shtml",
		Pic:    "https://p1.img.cctvpic.com/fmspic/vms/image/1596439992537.jpg",
		Remark: "央视 · 10 集",
	},
	{
		Name:   "河西走廊（2022）",
		URL:    "https://tv.cctv.com/2022/07/04/VIDAvNhIUgppFT0adfBhvj0M220704.shtml",
		Pic:    "https://p1.img.cctvpic.com/fmspic/vms/image/ea8063f3bd0d1a4b21f419fa03b7eaca.jpg",
		Remark: "央视 · 10 集",
	},
	{
		Name:   "人民的胜利",
		URL:    "https://tv.cctv.com/2013/11/12/VIDA1384241231659340.shtml",
		Pic:    "https://p4.img.cctvpic.com/fmspic/vms/image/2013/11/12/VSET_1384241156981651.JPG",
		Remark: "央视 · 8 集",
	},
	{
		Name:   "大国重器（第二季）",
		URL:    "https://tv.cctv.com/2018/02/27/VIDAKSb4a3bi941nyEfQCusf180227.shtml",
		Remark: "央视 · 8 集",
	},
	{
		Name:   "舌尖上的中国 第二季",
		URL:    "https://tv.cctv.com/2014/06/09/VIDA1402305877952729.shtml",
		Pic:    "https://p1.img.cctvpic.com/fmspic/vms/image/2014/06/09/VSET_1402305917299606.jpg",
		Remark: "央视 · 6 集",
	},
}

func (s *cctvSource) writeSearch(ctx context.Context, kw string, enc *json.Encoder) {
	items, err := cctvSearchItems(ctx, kw)
	if err != nil {
		logWebPlay("央视搜索源：搜「%s」失败 (err=%v)", kw, err)
		_ = enc.Encode(map[string]any{"list": []any{}, "pagecount": "1"})
		return
	}
	list := make([]map[string]string, 0, len(items))
	for _, it := range items {
		list = append(list, map[string]string{
			"vod_id":      it.URL,
			"vod_name":    it.Title,
			"vod_pic":     it.Pic,
			"vod_remarks": "央视",
			"vod_content": it.Desc,
		})
	}
	logWebPlay("央视搜索源：搜「%s」得到 %d 条", kw, len(list))
	_ = enc.Encode(map[string]any{"list": list, "pagecount": "1"})
}

func (s *cctvSource) writeDetail(ctx context.Context, enc *json.Encoder, ids string) {
	page := strings.TrimSpace(strings.Split(ids, ",")[0])
	if u, err := url.Parse(page); err != nil || !isCCTVHost(u.Host) {
		logWebPlay("央视搜索源：详情地址不是央视域名 %s", page)
		_ = enc.Encode(map[string]any{"list": []any{}})
		return
	}
	text, err := webSiteGetText(ctx, page, "")
	if err != nil {
		logWebPlay("央视搜索源：打开节目页失败 %s (err=%v)", page, err)
		_ = enc.Encode(map[string]any{"list": []any{}})
		return
	}
	title := cctvPageTitle(text)
	guids := cctvGuidsFrom(text)
	res, err := parseCCTVGuids(ctx, guids, page, title)
	if err != nil {
		logWebPlay("央视搜索源：解析失败 %s (err=%v)", page, err)
		_ = enc.Encode(map[string]any{"list": []any{}})
		return
	}

	eps := make([]string, 0, len(res.Lines))
	seen := map[string]bool{}
	for _, line := range res.Lines {
		href := strings.TrimSpace(line.Href)
		if href == "" || seen[href] {
			continue
		}
		seen[href] = true
		name := strings.TrimSpace(strings.TrimPrefix(line.Name, "CCTV · "))
		if strings.TrimSpace(line.Episode) != "" {
			name = strings.TrimSpace(line.Episode)
		}
		if name == "" {
			name = "第" + itoa(len(eps)+1) + "集"
		}
		eps = append(eps, strings.ReplaceAll(name, "$", " ")+"$"+href)
	}
	if len(eps) == 0 {
		logWebPlay("央视搜索源：%s 没有可播线路", page)
		_ = enc.Encode(map[string]any{"list": []any{}})
		return
	}
	logWebPlay("央视搜索源：详情 %s → %d 集", res.Title, len(eps))
	_ = enc.Encode(map[string]any{"list": []any{map[string]any{
		"vod_id":        page,
		"vod_name":      res.Title,
		"vod_pic":       "",
		"vod_content":   res.Summary,
		"vod_play_from": "央视",
		"vod_play_url":  strings.Join(eps, "#"),
	}}})
}

// withCCTVSource 把央视片源挂进当前片库配置。片库为空时不挂（搜索本来就
// 需要片库），已经有同一个 key 的站点也不重复挂。
func (a *app) withCCTVSource(doc *config.Config) *config.Config {
	if doc == nil {
		return nil
	}
	for _, site := range doc.Sites {
		if site.Key == cctvSiteKey {
			return doc
		}
	}
	site, ok := a.cctv.site()
	if !ok {
		logWebPlay("央视搜索源：本地接口起不来，跳过注入")
		return doc
	}
	doc.Sites = append(doc.Sites, site)
	return doc
}

// cctvItem 是搜索结果里的一条节目。
type cctvItem struct {
	URL   string
	Title string
	Pic   string
	Desc  string
}

var (
	reCCTVSearchAnchor = regexp.MustCompile(`(?s)<a[^>]+href="(https?://tv\.cctv\.com/\d{4}/\d{2}/\d{2}/VID[AE][0-9A-Za-z]+\.shtml)"[^>]*>(.*?)</a>`)
	reCCTVSearchImg    = regexp.MustCompile(`(?i)<img[^>]+src="([^"]+\.(?:jpg|jpeg|png))"`)
	reCCTVSearchDesc   = regexp.MustCompile(`(?s)<p class="bre">(.*?)</p>`)
	reCCTVTag          = regexp.MustCompile(`(?s)<[^>]+>`)
	// 选集列表整块（dl id="fpy_ind04"）以及块里的封面 guid。
	reCCTVEpisodeList = regexp.MustCompile(`(?s)<dl[^>]*id="fpy_[^"]*"[^>]*>(.*?)</dl>`)
	reCCTVPicGuid     = regexp.MustCompile(`(?i)fmspic/[^"']{0,80}?([0-9a-f]{32})-`)
)

// cctvSearchItems 抓 search.cctv.com 的视频结果。这页是服务端渲染的老式 HTML，
// 每条结果里缩略图、标题、简介各占一个块，按文本量最大的那个锚点认标题。
func cctvSearchItems(ctx context.Context, kw string) ([]cctvItem, error) {
	searchURL := "https://search.cctv.com/search.php?qtext=" + url.QueryEscape(kw) + "&type=video"
	text, err := webSiteGetText(ctx, searchURL, "https://search.cctv.com/")
	if err != nil {
		return nil, err
	}
	return cctvItemsFrom(text), nil
}

func cctvItemsFrom(text string) []cctvItem {
	type slot struct {
		first int
		title string
	}
	order := make([]string, 0, 8)
	slots := map[string]*slot{}
	for _, m := range reCCTVSearchAnchor.FindAllStringSubmatchIndex(text, -1) {
		raw := text[m[2]:m[3]]
		title := cctvCleanText(text[m[4]:m[5]])
		if !cctvUsableTitle(title) {
			continue
		}
		key := cctvNormalURL(raw)
		s := slots[key]
		if s == nil {
			slots[key] = &slot{first: m[0], title: title}
			order = append(order, key)
			continue
		}
		if len([]rune(title)) > len([]rune(s.title)) {
			s.title = title
		}
	}

	items := make([]cctvItem, 0, len(order))
	for _, key := range order {
		s := slots[key]
		item := cctvItem{URL: key, Title: s.title}
		if s.first < len(text) {
			// 封面在缩略图锚点前面，简介在标题后面，各自就近取一次。
			head := text[max(0, s.first-1600):s.first]
			if pics := reCCTVSearchImg.FindAllStringSubmatch(head, -1); len(pics) > 0 {
				item.Pic = html.UnescapeString(pics[len(pics)-1][1])
			}
			tail := text[s.first:min(len(text), s.first+1400)]
			if d := reCCTVSearchDesc.FindStringSubmatch(tail); len(d) > 1 {
				item.Desc = cctvCleanText(d[1])
			}
		}
		items = append(items, item)
		if len(items) >= 20 {
			break
		}
	}
	return items
}

func cctvCleanText(s string) string {
	s = reCCTVTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.Join(strings.Fields(s), " ")
}

// cctvUsableTitle 过滤掉“查看详情》《官网链接》这类导航文字。
func cctvUsableTitle(t string) bool {
	if len([]rune(t)) < 2 {
		return false
	}
	switch t {
	case "查看详情》", "查看详情", "官网链接》", "官网链接", "播放", "更多", "查看详情>>":
		return false
	}
	return true
}

// cctvNormalURL 把 http/https 两个版本合并成同一个 key，避免同一条结果算两次。
func cctvNormalURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return strings.TrimSpace(raw)
	}
	u.Scheme = "https"
	u.Fragment = ""
	return u.String()
}

// cctvGuidsFrom 认页面上的视频 ID。优先级：
//  1. 右栏“选集列表”（dl id="fpy_ind04"）里的 cover 图，一条 dd 一个 guid，
//     顺序就是集数顺序；
//  2. videoCenterId / pid / guid 这几种显式写法（老专题页常用）；
//  3. 都认不出来时只取页面第一个 fmspic 封面 guid，绝不把满页推荐位的
//     32 位串当成同一部剧的分集。
func cctvGuidsFrom(text string) []string {
	if list := cctvEpisodeGuids(text); len(list) > 0 {
		return list
	}
	type hit struct {
		at int
		id string
	}
	var hits []hit
	seen := map[string]bool{}
	add := func(at int, g string) {
		if len(g) != 32 || seen[g] {
			return
		}
		seen[g] = true
		hits = append(hits, hit{at: at, id: g})
	}
	for _, re := range reCCTVGuid {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			if len(m) < 4 {
				continue
			}
			add(m[0], strings.ToLower(strings.TrimSpace(text[m[2]:m[3]])))
		}
	}
	// 按在页面里出现的先后排序，分集顺序才对得上。
	sort.Slice(hits, func(i, j int) bool { return hits[i].at < hits[j].at })
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.id)
		if len(out) >= 12 {
			break
		}
	}
	if len(out) == 0 {
		if m := reCCTVPicGuid.FindStringSubmatch(text); len(m) > 1 {
			out = append(out, strings.ToLower(m[1]))
		}
	}
	return out
}

// cctvEpisodeGuids 只看“选集列表”这一块，取出里面按顺序排列的集数 guid。
func cctvEpisodeGuids(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, block := range reCCTVEpisodeList.FindAllStringSubmatch(text, -1) {
		for _, m := range reCCTVPicGuid.FindAllStringSubmatch(block[1], -1) {
			g := strings.ToLower(m[1])
			if seen[g] {
				continue
			}
			seen[g] = true
			out = append(out, g)
			if len(out) >= 12 {
				return out
			}
		}
	}
	return out
}
