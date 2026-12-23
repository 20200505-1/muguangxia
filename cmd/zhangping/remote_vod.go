package main

import (
	"context"
	"errors"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"zhangping/internal/catalog"
	"zhangping/internal/config"
	"zhangping/internal/library"
)

// 手机遥控里的「搜影视」：手机上打字，电脑这边用同一个片库去搜，搜到的片名、
// 海报先回到手机上显示；点中一部就在电脑上打开它的详情，手机再挑线路和集数。
// 播放仍然走电脑上的播放器，手机只是遥控器。

// remoteSearchBudget 是手机搜片等多久：片子多，但手机上等半分钟就不耐烦了，
// 到点有多少给多少，先看到的先选。
const remoteSearchBudget = 8 * time.Second

// remoteSearchLimit 一次最多回这么多部，手机上翻太长的列表也不好用。
const remoteSearchLimit = 36

type remoteSearchItem struct {
	Title string `json:"title"`
	Pic   string `json:"pic"`
	Year  string `json:"year"`
	Note  string `json:"note"`
	Sites int    `json:"sites"`
}

type remoteSearchResult struct {
	Query string             `json:"query"`
	Items []remoteSearchItem `json:"items"`
	Err   string             `json:"err,omitempty"`
}

type remoteTitleLine struct {
	Name     string   `json:"name"`
	Episodes []string `json:"episodes"`
}

type remoteTitleState struct {
	Name  string            `json:"name"`
	Pic   string            `json:"pic"`
	Ready bool              `json:"ready"`
	Lines []remoteTitleLine `json:"lines"`
	Note  string            `json:"note,omitempty"`
}

// remoteVODSearch 拿片库搜一遍。扫描本身在 http 协程里跑，不占用主线程：
// 主线程只负责把片库快照递出来，搜完再把结果交回去。
func (a *app) remoteVODSearch(query string) remoteSearchResult {
	query = strings.TrimSpace(query)
	out := remoteSearchResult{Query: query, Items: []remoteSearchItem{}}
	if query == "" {
		out.Err = "先输个片名"
		return out
	}
	var root *config.Config
	var cached map[string]*config.Config
	var assets string
	var latency map[string]time.Duration
	var slow map[string]bool
	_ = a.onRemote(func() {
		root = a.library.root
		cached = maps.Clone(a.library.cached)
		assets = strings.TrimSpace(a.browser.assets)
		latency = a.latency.snapshot()
		slow = a.slowSites.snapshot()
	})
	if root == nil {
		out.Err = "电脑上还没加片源，先在「片源管理」里加一个"
		return out
	}

	ctx, cancel := context.WithTimeout(context.Background(), remoteSearchBudget)
	defer cancel()
	options := library.Options{
		Assets:      assets,
		Query:       query,
		Cached:      cached,
		Interactive: true,
		Timeout:     remoteSearchBudget,
		Latency:     latency,
		Slow:        slow,
	}

	var mu sync.Mutex
	index := map[string]int{}
	items := make([]remoteSearchItem, 0, 16)
	weak := make([]remoteSearchItem, 0, 8)
	weakIndex := map[string]int{}
	sites := map[string]map[string]bool{}
	_ = library.Scan(ctx, root, options, func(event library.Event) {
		if event.Result == nil || event.Err != nil {
			return
		}
		video, loose, ok := pickSearchVideo(event.Result.Page.Videos, query)
		if !ok {
			return
		}
		name := strings.TrimSpace(video.Name)
		key := titleKey(name)
		if key == "" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		// 站点不认关键词、硬塞一页无关结果的，先放兜底桶；真有对上片名的就不拿出来。
		if loose {
			if at, ok := weakIndex[key]; ok {
				weak[at].Sites++
				weak[at].Note = searchNote(weak[at].Sites)
				return
			}
			if len(weak) >= 8 {
				return
			}
			weakIndex[key] = len(weak)
			weak = append(weak, remoteSearchItem{
				Title: name,
				Pic:   strings.TrimSpace(video.Pic),
				Year:  strings.TrimSpace(video.Year),
				Note:  searchNote(1),
				Sites: 1,
			})
			return
		}
		if at, ok := index[key]; ok {
			items[at].Sites++
			items[at].Note = searchNote(items[at].Sites)
			return
		}
		if len(items) >= remoteSearchLimit {
			return
		}
		index[key] = len(items)
		sites[key] = nil
		items = append(items, remoteSearchItem{
			Title: name,
			Pic:   strings.TrimSpace(video.Pic),
			Year:  strings.TrimSpace(video.Year),
			Note:  searchNote(1),
			Sites: 1,
		})
	})
	if len(items) == 0 {
		items = weak
	}
	out.Items = items
	return out
}

// searchNote 是片名下面那行小字：几家站点有这部片，手机上据此判断能不能播。
func searchNote(sites int) string {
	if sites <= 1 {
		return "1 个站点"
	}
	return strconv.Itoa(sites) + " 个站点"
}

// pickSearchVideo 在一页结果里挑出最像用户要的那一部：名字里带查询词的优先。
// 第二个返回值 loose 表示这页只是兜底猜的、片名并不真对上，交给上层决定要不要用。
func pickSearchVideo(videos []catalog.Video, query string) (catalog.Video, bool, bool) {
	if len(videos) == 0 {
		return catalog.Video{}, false, false
	}
	want := titleKey(query)
	for _, video := range videos {
		if titleKey(video.Name) == want {
			return video, false, true
		}
	}
	for _, video := range videos {
		key := titleKey(video.Name)
		if key == "" {
			continue
		}
		if strings.Contains(key, want) || strings.Contains(want, key) {
			return video, false, true
		}
	}
	return videos[0], true, true
}

// remoteOpenTitle 在电脑上打开这一部：详情页会自己去找能用的站点，
// 手机上只等结果，不用管中间过程。
func (a *app) remoteOpenTitle(name, pic string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("片名为空")
	}
	var inner error
	if err := a.onRemote(func() {
		if a.library.root == nil && !a.hasPrivateLibrary() {
			inner = errors.New("电脑上还没加片源")
			return
		}
		a.openTitle(name, strings.TrimSpace(pic), nil)
	}); err != nil {
		return err
	}
	return inner
}

// remoteTitleState 把电脑上那部片的线路和集数报给手机。
func (a *app) remoteTitleState() remoteTitleState {
	out := remoteTitleState{Lines: []remoteTitleLine{}}
	_ = a.onRemote(func() {
		t := a.title
		if t == nil {
			out.Note = "还没打开片子"
			return
		}
		out.Name, out.Pic = t.name, t.pic
		if t.detail == nil {
			out.Note = "正在找能播的站点…"
			return
		}
		out.Ready = true
		for i, source := range t.detail.Sources {
			if i >= 12 {
				break
			}
			names := make([]string, 0, len(source.Episodes))
			for j, episode := range source.Episodes {
				if j >= 300 {
					break
				}
				names = append(names, episode.Name)
			}
			out.Lines = append(out.Lines, remoteTitleLine{Name: source.Name, Episodes: names})
		}
		if len(out.Lines) == 0 {
			out.Note = "这部片没有能播的线路"
		}
	})
	return out
}

// remotePlayEpisode 手机上点了某一集的播放：电脑上按这条线路开播。
func (a *app) remotePlayEpisode(line string, index int) error {
	var inner error
	_ = a.onRemote(func() {
		t := a.title
		if t == nil || t.detail == nil {
			inner = errors.New("这部片的详情还没读出来")
			return
		}
		for _, source := range t.detail.Sources {
			if source.Name != line {
				continue
			}
			if index < 0 || index >= len(source.Episodes) {
				inner = errors.New("没有这一集")
				return
			}
			// Walking：这条线路打不开时自动换下一条，手机上不用再点一次。
			a.playEpisodeWalking(source.Name, source.Episodes[index], 0)
			return
		}
		inner = errors.New("没有这条线路")
	})
	return inner
}