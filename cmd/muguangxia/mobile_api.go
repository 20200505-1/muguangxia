package main

// 手机端的接口：手机 App（幕光匣·手机版）把电脑当成「片源引擎」。
//
// 为什么这么做：电脑上那套片源（直播源表 + 影视站点 + 网盘/解析）是重活，
// 手机端不该重新实现一遍，也不该像遥控器那样只能远控电脑。所以手机只管
// 界面和播放：频道表、搜索结果、剧集、单集地址全部由电脑这边算，算完用
// JSON 递过去。这样手机上看到的片源跟电脑是同一份，功能自然对齐。
//
// 所有接口都走遥控服务的配对码校验（?t= 或 X-Remote-Token），见
// remote_server.go 的 authorized()。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"zhangping/internal/catalog"
	"zhangping/internal/config"
	"zhangping/internal/pan"
	"zhangping/internal/source"
)

const (
	// mobileMaxChannels 是手机一次最多拿多少个频道：频道表再大，手机端
	// 也没必要一口气收全，界面上下滑也滑不到那么远。
	mobileMaxChannels = 1200
	// mobileProgressFile 是手机端播放进度存在电脑上的文件名。
	mobileProgressFile = "mobile-progress.json"
	// mobileProgressLimit 是「继续观看」最多回多少条。
	mobileProgressLimit = 60
	// mobileResolveBudget 是给手机解析一集地址留的时间：解析要过站点、
	// 有时还要过网盘，手机上等这么久还算能接受。
	mobileResolveBudget = 30 * time.Second
)

// mobileChannel 是一个频道，跟遥控页那份不同：这里带上可以直接播放的地址，
// 手机拿过去就能自己播，不用回电脑。
type mobileChannel struct {
	Index   int               `json:"index"`
	Name    string            `json:"name"`
	Group   string            `json:"group"`
	Logo    string            `json:"logo,omitempty"`
	URL     string            `json:"url,omitempty"`
	URLs    []string          `json:"urls,omitempty"` // 同台全部互备线路（第一条就是 url），手机播放页可切换
	Headers map[string]string `json:"headers,omitempty"`
}

// mobilePlayback 是把一集解析出来的结果：手机直接用 url 播。
type mobilePlayback struct {
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Line    string            `json:"line,omitempty"`
	Episode string            `json:"episode,omitempty"`
	Err     string            `json:"err,omitempty"`
}

// mobileProgressItem 是「继续观看」的一条：手机上看过的，和电脑上看过的
// 会并到一起，Source 标出是在哪台设备上看到的。
type mobileProgressItem struct {
	Name     string    `json:"name"`
	Pic      string    `json:"pic,omitempty"`
	Kind     string    `json:"kind,omitempty"` // live / vod
	Group    string    `json:"group,omitempty"`
	Line     string    `json:"line,omitempty"`
	Episode  string    `json:"episode,omitempty"`
	URL      string    `json:"url,omitempty"`
	Position float64   `json:"position"`
	Duration float64   `json:"duration"`
	Updated  time.Time `json:"updated"`
	Source   string    `json:"source,omitempty"` // phone / pc
}

// mobileProgressMu 护着 mobile-progress.json 的读写：手机上进度是隔几秒
// 报一次，几次请求可能同时到。
var mobileProgressMu sync.Mutex

// mobileChannels 把当前直播频道表连地址一起交给手机。频道表是按需加载的，
// 还没加载就先催一下，这次先告诉手机「在同步」，让它过一会儿再来拿。
func (a *app) mobileChannels() ([]mobileChannel, bool) {
	list := make([]mobileChannel, 0, 256)
	loading := false
	_ = a.onRemote(func() {
		if len(a.live.channels) == 0 {
			loading = true
			if len(a.live.sources) > 0 && time.Since(a.remoteChannelsAt) > 10*time.Second {
				a.remoteChannelsAt = time.Now()
				if a.live.selectedSource < 0 || a.live.selectedSource >= len(a.live.sources) {
					a.live.selectedSource = 0
				}
				a.loadLiveSource(a.live.selectedSource)
			}
			return
		}
		limit := len(a.live.channels)
		if limit > mobileMaxChannels {
			limit = mobileMaxChannels
		}
		for i := 0; i < limit; i++ {
			ch := a.live.channels[i]
			item := mobileChannel{Index: i, Name: ch.Name, Group: ch.Group, Logo: strings.TrimSpace(ch.Logo)}
			if len(ch.Streams) > 0 {
				item.URL = strings.TrimSpace(ch.Streams[0].URL)
				if len(ch.Streams[0].Headers) > 0 {
					item.Headers = ch.Streams[0].Headers
				}
				// 同一台的多条线路全发给手机（去空、去重、保持源表顺序）：
				// 手机播放页的「线路 1/N」就能切，某条播不了也会自动试下一条。
				seen := make(map[string]bool, len(ch.Streams))
				for _, stream := range ch.Streams {
					u := strings.TrimSpace(stream.URL)
					if u == "" || seen[u] {
						continue
					}
					seen[u] = true
					item.URLs = append(item.URLs, u)
				}
			}
			list = append(list, item)
		}
	})
	return list, loading
}

// mobileResolve 把「某条线路的第几集」解析成手机能直接播的地址。
// 解析走的是电脑上同一套 resolver，所以站点怎么处理、要不要过解析，都和
// 电脑上一致；解析结果不是直链（网盘、需要解析页）就明说让电脑播。
func (a *app) mobileResolve(line string, index int) (mobilePlayback, error) {
	var session source.Session
	var detail catalog.Detail
	var parsers []config.Parser
	ready := false
	_ = a.onRemote(func() {
		t := a.title
		if t == nil || t.detail == nil || t.session == nil {
			return
		}
		detail = *t.detail
		session = t.session
		parsers = entryParsers(t.item.Entry)
		ready = true
	})
	if !ready {
		return mobilePlayback{}, errors.New("电脑上还没打开这部片，先在手机上点开它")
	}
	at := -1
	for i, src := range detail.Sources {
		if strings.TrimSpace(src.Name) == strings.TrimSpace(line) {
			at = i
			break
		}
	}
	if at < 0 {
		return mobilePlayback{}, errors.New("没有这条线路")
	}
	episodes := detail.Sources[at].Episodes
	if index < 0 || index >= len(episodes) {
		return mobilePlayback{}, errors.New("没有这一集")
	}

	ctx, cancel := context.WithTimeout(context.Background(), mobileResolveBudget)
	defer cancel()
	play, _, episode, _, err := resolvePlayableLine(ctx, session, a.newResolver(parsers), detail, at, episodes[index])
	if err != nil {
		return mobilePlayback{}, err
	}
	if strings.TrimSpace(play.PanShare) != "" {
		return mobilePlayback{Err: "网盘线路要在电脑上播"}, errors.New("网盘线路要在电脑上播")
	}
	if play.Parse || play.JX {
		return mobilePlayback{Err: "这条线路要过解析，投到电脑上播更稳"}, errors.New("这条线路要过解析，投到电脑上播更稳")
	}
	url := strings.TrimSpace(play.URL)
	if url == "" {
		url = strings.TrimSpace(play.PlayURL)
	}
	if url == "" {
		return mobilePlayback{}, errors.New("这条线路没给出播放地址")
	}
	return mobilePlayback{URL: url, Headers: play.Headers, Line: detail.Sources[at].Name, Episode: episode.Name}, nil
}

// mobileProgressPath 是手机进度落在哪个文件：跟偏好、历史放在同一个目录。
func (a *app) mobileProgressPath() string {
	dir := a.userDataDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, mobileProgressFile)
}

// mobileReadProgress 读手机报上来的进度，文件不在就当空的。
func (a *app) mobileReadProgress() []mobileProgressItem {
	path := a.mobileProgressPath()
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var items []mobileProgressItem
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	return items
}

// mobileSaveProgress 把手机报上来的这一条并进去：同名同集只留最新那条，
// 已经看完（剩不到一分钟）的不再进「继续观看」。
func (a *app) mobileSaveProgress(item mobileProgressItem) error {
	if strings.TrimSpace(item.Name) == "" {
		return errors.New("片名为空")
	}
	item.Source = "phone"
	item.Updated = time.Now()
	mobileProgressMu.Lock()
	defer mobileProgressMu.Unlock()
	items := a.mobileReadProgress()
	key := titleKey(item.Name) + "|" + item.Episode
	out := make([]mobileProgressItem, 0, len(items)+1)
	out = append(out, item)
	for _, old := range items {
		if titleKey(old.Name)+"|"+old.Episode == key {
			continue
		}
		out = append(out, old)
	}
	if item.Duration > 0 && item.Duration-item.Position < 60 {
		out = out[1:]
	}
	if len(out) > mobileProgressLimit {
		out = out[:mobileProgressLimit]
	}
	path := a.mobileProgressPath()
	if path == "" {
		return errors.New("找不到数据目录")
	}
	raw, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o644)
}

// mobileProgressList 把手机上看过的和电脑上看过的并成一份「继续观看」：
// 手机上那条带直链，点了就能接着播；电脑上那条只给片名，手机去搜同名片。
func (a *app) mobileProgressList() []mobileProgressItem {
	items := a.mobileReadProgress()
	_ = a.onRemote(func() {
		for _, e := range a.history.entries {
			if len(items) >= mobileProgressLimit*2 {
				break
			}
			if e.isLocal() || e.isNAS() || e.isMedia() {
				continue
			}
			if e.Name == "" || e.Position <= 0 {
				continue
			}
			items = append(items, mobileProgressItem{
				Name:     e.Name,
				Pic:      e.Pic,
				Kind:     "vod",
				Line:     e.Line,
				Episode:  e.Episode,
				Position: e.Position,
				Duration: e.Duration,
				Updated:  e.Updated,
				Source:   "pc",
			})
		}
	})
	sort.SliceStable(items, func(i, j int) bool { return items[i].Updated.After(items[j].Updated) })
	// 同一部片在手机上、电脑上都看过时只留一行：手机那条带直链，优先用它，
	// 进度取最靠后的那个位置，界面上不会出现两条同名片。
	out := make([]mobileProgressItem, 0, len(items))
	seen := map[string]int{}
	for _, item := range items {
		if item.Duration > 0 && item.Duration-item.Position < 60 {
			continue
		}
		key := titleKey(item.Name)
		if key == "" {
			continue
		}
		at, ok := seen[key]
		if !ok {
			seen[key] = len(out)
			out = append(out, item)
			continue
		}
		kept := out[at]
		if kept.URL == "" && item.URL != "" {
			kept.URL, kept.Line, kept.Episode = item.URL, item.Line, item.Episode
		}
		if item.Position > kept.Position {
			kept.Position = item.Position
		}
		if kept.Pic == "" {
			kept.Pic = item.Pic
		}
		if item.Source == "phone" {
			kept.Source = "phone"
		}
		out[at] = kept
	}
	items = out
	if len(items) > mobileProgressLimit {
		items = items[:mobileProgressLimit]
	}
	return items
}

// mobileRoutes 把手机端要用的接口挂到遥控服务上。配对码校验由外层统一做。
func (s *remoteServer) mobileRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/m/info", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		channels, loading := []mobileChannel(nil), false
		if s.hooks.LiveChannels != nil {
			channels, loading = s.hooks.LiveChannels()
		}
		writeRemoteJSON(w, map[string]any{
			"app":      "zhangping",
			"proto":    2,
			"name":     remoteDeviceName(),
			"channels": len(channels),
			"loading":  loading,
		})
	})
	mux.HandleFunc("/api/m/live", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		if s.hooks.LiveChannels == nil {
			writeRemoteError(w, http.StatusServiceUnavailable, "直播还没就绪")
			return
		}
		channels, loading := s.hooks.LiveChannels()
		if channels == nil {
			channels = []mobileChannel{}
		}
		writeRemoteJSON(w, map[string]any{"channels": channels, "loading": loading})
	})
	mux.HandleFunc("/api/m/url", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		if s.hooks.ResolveEpisode == nil {
			writeRemoteError(w, http.StatusServiceUnavailable, "解析还没就绪")
			return
		}
		index, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("index")))
		play, err := s.hooks.ResolveEpisode(strings.TrimSpace(r.URL.Query().Get("line")), index)
		if err != nil {
			writeRemoteError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeRemoteJSON(w, play)
	})
	// 手机端分享播放：手机只发分享链接，由电脑用本机已登录的网盘账号解析；
	// 账号凭证与授权令牌始终留在电脑，手机只收到临时播放地址。
	mux.HandleFunc("/api/m/pan/play", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		raw := strings.TrimSpace(r.URL.Query().Get("url"))
		if r.Method == http.MethodPost {
			var body struct {
				URL string `json:"url"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err == nil &&
				strings.TrimSpace(body.URL) != "" {
				raw = strings.TrimSpace(body.URL)
			}
		}
		if raw == "" {
			writeRemoteError(w, http.StatusBadRequest, "请先粘贴网盘分享链接")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 75*time.Second)
		defer cancel()
		play, err := pan.ResolveEpisode(ctx, raw)
		if err != nil {
			if _, needAuth := pan.AuthRequiredProvider(err); needAuth {
				writeRemoteError(w, http.StatusBadRequest, "请先在电脑端登录对应网盘账号，再试一次")
				return
			}
			writeRemoteError(w, http.StatusBadRequest, err.Error())
			return
		}
		url := strings.TrimSpace(play.URL)
		if url == "" {
			url = strings.TrimSpace(play.PlayURL)
		}
		if url == "" {
			writeRemoteError(w, http.StatusBadRequest, "没有解析到可播放的视频地址")
			return
		}
		episode := strings.TrimSpace(play.Filename)
		if episode == "" {
			episode = "网盘视频"
		}
		result := mobilePlayback{URL: url, Headers: play.Headers, Episode: episode}
		writeRemoteJSON(w, result)
	})
	mux.HandleFunc("/api/m/progress", func(w http.ResponseWriter, r *http.Request) {
		if !s.authorized(r) {
			writeRemoteError(w, http.StatusForbidden, "配对码不对")
			return
		}
		switch r.Method {
		case http.MethodPost:
			if s.hooks.ProgressSave == nil {
				writeRemoteError(w, http.StatusServiceUnavailable, "进度还没就绪")
				return
			}
			var item mobileProgressItem
			if err := json.NewDecoder(r.Body).Decode(&item); err != nil {
				writeRemoteError(w, http.StatusBadRequest, "请求格式不对")
				return
			}
			if err := s.hooks.ProgressSave(item); err != nil {
				writeRemoteError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeRemoteJSON(w, map[string]bool{"ok": true})
		default:
			if s.hooks.ProgressList == nil {
				writeRemoteJSON(w, map[string]any{"items": []mobileProgressItem{}})
				return
			}
			items := s.hooks.ProgressList()
			if items == nil {
				items = []mobileProgressItem{}
			}
			writeRemoteJSON(w, map[string]any{"items": items})
		}
	})
}
