package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"zhangping/internal/config"
	"zhangping/internal/iptv"
)

const (
	// Channel cards per row: the live page fills the width beside the sidebar.
	liveChannelTwoColumnsAt = 500
	// Wide windows get a third column instead of stretching two cards.
	liveChannelThreeColumnsAt = 1000
)

// liveChannelColumns is how many channel cards fit side by side: one until the
// list is wide enough for two, and three on wide windows instead of stretching
// two cards across the window.
func liveChannelColumns(listWidth float32) int {
	switch {
	case listWidth >= liveChannelThreeColumnsAt:
		return 3
	case listWidth >= liveChannelTwoColumnsAt:
		return 2
	}
	return 1
}

type liveFilterCache struct {
	ptr        *iptv.Channel
	length     int
	group      string
	province   string
	query      string
	favVersion uint64
	// stamp 是缓存生成时的「分钟数」，只在带查询时非零：查询结果里包含
	// 「此刻在播的节目名」，节目换档后必须重算，所以缓存最多活一分钟。
	stamp   int64
	indices []int
	valid   bool
}

type liveBrowser struct {
	url, input, query, group string
	// province 是三级菜单选中的省份；只在分组本身跨多个省时才有值。
	province       string
	importOpen     bool
	restore        bool
	importWasOpen  bool
	importBackup   bool
	importErr      string
	importJobGen   uint64
	sources        []iptv.Source
	cachedChannels map[string][]iptv.Channel
	cachedEPG      map[string]string
	staleChannels  map[string]bool
	selectedSource int
	channels       []iptv.Channel
	epgURL         string
	xmltvCache     map[string]*iptv.EPG
	diypCache      map[string][]iptv.Program
	diypLoadingKey string
	epgErr         string
	epgClient      *http.Client
	cctvEPG        *iptv.EPG
	cctvEPGDay     string
	cctvEPGAt      time.Time
	cctvEPGTryAt   time.Time
	cctvEPGErr     string
	webEPG         *iptv.EPG
	webEPGDay      string
	webEPGAt       time.Time
	webEPGTryAt    time.Time
	webEPGErr      string
	streamSpeed    map[string]liveSpeed
	probeOff       bool
	nowFn          func() time.Time
	// programTitle 由 main 注入，返回频道此刻在播的节目名。节目单数据挂在
	// app 上，liveBrowser 只做过滤，所以这里用回调而不是字段快照——节目换档
	// 后下一次过滤就能拿到新标题。
	programTitle       func(iptv.Channel) string
	state              liveStateStore
	panelTab           int // 0=频道, 1=节目单
	catchupProgram     *iptv.Program
	groupsCache        []string
	groupCountsCache   map[string]int
	groupsCachePtr     *iptv.Channel
	groupsCacheLen     int
	groupsCacheValid   bool
	favCountCache      int
	favCountCachePtr   *iptv.Channel
	favCountCacheLen   int
	favCountCacheVer   uint64
	favCountCacheValid bool
	filteredAllCache   liveFilterCache
	filteredQueryCache liveFilterCache
	channelList        ui.ListState
	channelListCols    int
	panelChannelList   ui.ListState
	resetLists         bool
	playingChannel     int
	playingStream      int
	attempts           int
	pageURL            string // original playlist address for resolved HTTP streams
	canRefresh         bool
	started            time.Time
	// stalled 记「起播后一直转圈」的起点，超过 liveStallTimeout 就换线。
	stalled       time.Time
	skeletonSince time.Time
	// dead 记「这次运行里已经证实在这个网络下起不来的线路」，键是流地址。
	// 源站常见「端口通、HTTP 不答」的死线，切过去就是无限转圈；记下来之后
	// 排序、自动换线都绕开它，10 分钟后再给一次机会。
	dead map[string]time.Time
	// note 是加载期间给用户的一句实话：「线路 3 无响应，正在换线」。空串就是
	// 普通的「正在加载视频…」。
	note string
	// retries / retryAt 是单线路频道的自动重连：这类源（尤其是转发 php 的
	// 4K 台）会成片地回 403，过几十秒自己又好，换线没得换，只能等一等再连。
	retries int
	retryAt time.Time
}

func channelsPtr(channels []iptv.Channel) *iptv.Channel {
	if len(channels) == 0 {
		return nil
	}
	return &channels[0]
}

// now 是 liveBrowser 视角的当前时间，测试里用 nowFn 固定。
func (l *liveBrowser) now() time.Time {
	if l.nowFn != nil {
		return l.nowFn()
	}
	return time.Now()
}

func (l *liveBrowser) groups() []string {
	ptr, n := channelsPtr(l.channels), len(l.channels)
	if l.groupsCacheValid && l.groupsCachePtr == ptr && l.groupsCacheLen == n {
		return l.groupsCache
	}
	counts := make(map[string]int, 16)
	groups := make([]string, 0, 16)
	for _, channel := range l.channels {
		group := liveDisplayGroupOf(channel)
		if group == "" {
			continue
		}
		if counts[group] == 0 {
			groups = append(groups, group)
		}
		counts[group]++
	}
	l.groupsCache = groups
	l.groupCountsCache = counts
	l.groupsCachePtr = ptr
	l.groupsCacheLen = n
	l.groupsCacheValid = true
	return groups
}

func (l *liveBrowser) groupCount(group string) int {
	l.groups()
	return l.groupCountsCache[group]
}

func (l *liveBrowser) favoriteCount() int {
	ptr, n, ver := channelsPtr(l.channels), len(l.channels), l.state.version
	if l.favCountCacheValid && l.favCountCachePtr == ptr && l.favCountCacheLen == n && l.favCountCacheVer == ver {
		return l.favCountCache
	}
	count := 0
	if len(l.state.favSet) > 0 {
		for _, ch := range l.channels {
			if l.state.isFavorite(ch.Name) {
				count++
			}
		}
	}
	l.favCountCache = count
	l.favCountCachePtr = ptr
	l.favCountCacheLen = n
	l.favCountCacheVer = ver
	l.favCountCacheValid = true
	return count
}

// liveChannelMatchesQuery 判断一个频道是否命中搜索词：先看台名，再看它此刻
// 在播的节目名。搜索框占位符一直写着「搜索频道或节目」，以前只匹配台名，
// 输「新闻联播」是搜不到的。program 为 nil（没挂节目单）时只匹配台名。
func liveChannelMatchesQuery(ch iptv.Channel, query string, program func(iptv.Channel) string) bool {
	if strings.Contains(strings.ToLower(ch.Name), query) {
		return true
	}
	if program == nil {
		return false
	}
	title := strings.ToLower(program(ch))
	return title != "" && strings.Contains(title, query)
}

func (l *liveBrowser) filteredChannels(withQuery bool) []int {
	query := ""
	cache := &l.filteredAllCache
	if withQuery {
		query = strings.ToLower(strings.TrimSpace(l.query))
		cache = &l.filteredQueryCache
	}
	ptr, n := channelsPtr(l.channels), len(l.channels)
	favVer := l.state.version
	// 搜索结果里混着「正在播什么」，节目表会换档，所以查询结果只缓存到当前
	// 这一分钟；不带查询的列表跟节目无关，stamp 恒为 0。
	var stamp int64
	if query != "" {
		stamp = l.now().Unix() / 60
	}
	if cache.valid && cache.ptr == ptr && cache.length == n && cache.group == l.group && cache.province == l.province && cache.query == query && cache.favVersion == favVer && cache.stamp == stamp {
		return cache.indices
	}
	indices := make([]int, 0, n)
	for i, channel := range l.channels {
		if l.group == liveGroupFavorites {
			if !l.state.isFavorite(channel.Name) {
				continue
			}
		} else if l.group != "" && liveDisplayGroupOf(channel) != l.group {
			continue
		}
		if l.province != "" {
			province := channelProvinceOf(channel)
			if province == "" {
				province = liveProvinceOther
			}
			if province != l.province {
				continue
			}
		}
		if query != "" && !liveChannelMatchesQuery(channel, query, l.programTitle) {
			continue
		}
		indices = append(indices, i)
	}
	// Float favorited/pinned channels to the top while preserving relative order.
	if len(l.state.favSet) > 0 && len(indices) > 1 {
		sort.SliceStable(indices, func(a, b int) bool {
			ra, oka := l.state.favoriteRank(l.channels[indices[a]].Name)
			rb, okb := l.state.favoriteRank(l.channels[indices[b]].Name)
			if oka != okb {
				return oka
			}
			if oka && okb {
				return ra < rb
			}
			return false
		})
	}
	*cache = liveFilterCache{
		ptr:        ptr,
		length:     n,
		group:      l.group,
		province:   l.province,
		query:      query,
		favVersion: favVer,
		stamp:      stamp,
		indices:    indices,
		valid:      true,
	}
	return indices
}

func liveSourceCacheKey(source iptv.Source) string {
	if source.URL == "" {
		return ""
	}
	if len(source.Headers) == 0 {
		return source.URL
	}
	keys := make([]string, 0, len(source.Headers))
	for k := range source.Headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(source.URL)
	for _, k := range keys {
		b.WriteByte('\x00')
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(source.Headers[k])
	}
	return b.String()
}

func cloneLiveChannels(channels []iptv.Channel) []iptv.Channel {
	if len(channels) == 0 {
		return nil
	}
	out := make([]iptv.Channel, len(channels))
	for i, ch := range channels {
		ch.Streams = make([]iptv.Stream, len(ch.Streams))
		for j, st := range channels[i].Streams {
			ch.Streams[j] = iptv.Stream{URL: st.URL, Headers: maps.Clone(st.Headers)}
		}
		out[i] = ch
	}
	return out
}

func cloneLiveChannelsMap(m map[string][]iptv.Channel) map[string][]iptv.Channel {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string][]iptv.Channel, len(m))
	for k, v := range m {
		if len(v) > 0 {
			out[k] = cloneLiveChannels(v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if v = strings.TrimSpace(v); v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (a *app) activeLiveChannelCache() map[string][]iptv.Channel {
	if a.live.url != "" {
		return a.live.cachedChannels
	}
	return a.library.liveChannels
}

func (a *app) setActiveLiveChannelCache(key string, channels []iptv.Channel) {
	copied := cloneLiveChannels(channels)
	if a.live.url != "" {
		if a.live.cachedChannels == nil {
			a.live.cachedChannels = map[string][]iptv.Channel{}
		}
		a.live.cachedChannels[key] = copied
		return
	}
	if a.library.liveChannels == nil {
		a.library.liveChannels = map[string][]iptv.Channel{}
	}
	a.library.liveChannels[key] = copied
}

func (a *app) activeLiveEPGCache() map[string]string {
	if a.live.url != "" {
		return a.live.cachedEPG
	}
	return a.library.liveEPG
}

func (a *app) setActiveLiveEPGCache(key, epgURL string) {
	epgURL = strings.TrimSpace(epgURL)
	if a.live.url != "" {
		if epgURL == "" {
			delete(a.live.cachedEPG, key)
			return
		}
		if a.live.cachedEPG == nil {
			a.live.cachedEPG = map[string]string{}
		}
		a.live.cachedEPG[key] = epgURL
		return
	}
	if epgURL == "" {
		delete(a.library.liveEPG, key)
		return
	}
	if a.library.liveEPG == nil {
		a.library.liveEPG = map[string]string{}
	}
	a.library.liveEPG[key] = epgURL
}

func (a *app) applyLivePlaylist(index int, channels []iptv.Channel, epgURL string) {
	a.live.channels, a.live.selectedSource = channels, index
	a.live.group, a.live.query, a.live.province = "", "", ""
	a.live.skeletonSince = time.Time{}
	a.live.channelList, a.live.panelChannelList = ui.ListState{}, ui.ListState{}
	if epgURL == "" && index >= 0 && index < len(a.live.sources) {
		epgURL = a.live.sources[index].EPG
	}
	a.live.epgURL = strings.TrimSpace(epgURL)
	a.live.epgErr = ""
	a.live.diypLoadingKey = ""
	a.cancelJob(jobEPG)
	a.ensureEPGLoaded()
	a.ensureCCTVEPG()
	a.ensureWebEPG()
}

func (a *app) setLiveSources(sources []iptv.Source) {
	a.cancelJob(jobEPG)
	a.live.sources = sources
	a.live.channels = nil
	a.live.selectedSource = -1
	a.live.epgURL = ""
	a.live.epgErr = ""
	a.live.diypLoadingKey = ""
	a.live.group, a.live.query, a.live.province = "", "", ""
	a.live.channelList, a.live.panelChannelList = ui.ListState{}, ui.ListState{}
}

// showLive loads what the live tab needs when it comes on show.
func (a *app) showLive() {
	if a.live.restore {
		a.importLive(a.live.url)
	} else if a.live.selectedSource < 0 && len(a.live.sources) > 0 {
		a.loadLiveSource(0)
	}
}

func (a *app) importLive(raw string) {
	a.loadLiveImport(raw, true)
}

func (a *app) refreshLive(raw string) {
	a.loadLiveImport(raw, false)
}

func (a *app) openLiveDialog() {
	a.live.importBackup = false
	a.live.input = a.live.url
	a.live.importErr = ""
	a.live.importJobGen = 0
	a.live.importOpen = true
}

func (a *app) loadLiveImport(raw string, switchToLive bool) {
	a.loadLiveImportMode(raw, switchToLive, false)
}

func (a *app) loadLiveImportFromDialog(raw string) {
	if a.live.importBackup {
		if err := a.saveSourceProfile(true, sourceProfile{URL: raw}); err != nil {
			a.live.importErr = err.Error()
			return
		}
		a.live.importOpen = false
		a.setNotice("已保存备用直播源")
		return
	}
	a.loadLiveImportMode(raw, true, true)
}

func (a *app) loadLiveImportMode(raw string, switchToLive, fromDialog bool) {
	raw = cleanUserURL(raw)
	if raw == "" {
		msg := "请先粘贴直播频道表地址"
		if a.live.importOpen {
			a.live.importErr = msg
		} else {
			a.setNotice(msg)
		}
		return
	}
	a.live.importErr = ""
	a.run(jobLive, "导入直播", func(ctx context.Context) (jobResult, error) {
		doc, err := config.Load(ctx, raw, "", nil)
		if err != nil {
			return jobResult{}, err
		}
		if len(doc.Lives) == 0 {
			return jobResult{}, fmt.Errorf("这个地址里没有直播频道，请粘贴 M3U、TXT 频道表或含直播的影视配置")
		}
		return jobResult{apply: func() {
			if fromDialog {
				a.live.importJobGen = 0
			}
			a.applyLiveImport(raw, doc.Lives, switchToLive)
		}}, nil
	}, func(err error) {
		if fromDialog {
			a.live.importJobGen = 0
		}
		msg := jobError("导入直播", err)
		if a.live.importOpen {
			a.live.importErr = msg
		} else if !switchToLive {
			a.setBackgroundError(msg)
		} else {
			a.status = msg
		}
	})
	if fromDialog {
		a.live.importJobGen = a.jobGen(jobLive)
	}
}

// applyLiveImport makes a channel list the live source. A list imported on its
// own takes priority over the lives of the film library.
func (a *app) applyLiveImport(raw string, sources []iptv.Source, switchToLive bool) {
	a.setLiveImport(raw, sources)
	if switchToLive {
		a.switchTab(routeLive)
	} else {
		a.setNotice("直播源已刷新")
	}
	if a.persist {
		if err := a.saveLiveSource(raw); err != nil {
			msg := "保存直播地址失败：" + err.Error()
			if !switchToLive {
				a.setBackgroundError(msg)
			} else {
				a.status = msg
			}
		}
	}
}

func (a *app) setLiveImport(raw string, sources []iptv.Source) {
	prevURL := a.live.url
	if prevURL != raw {
		a.live.cachedChannels = nil
		a.live.cachedEPG = nil
		a.live.staleChannels = nil
	} else if len(a.live.cachedChannels) > 0 {
		a.live.staleChannels = make(map[string]bool, len(a.live.cachedChannels))
		for k := range a.live.cachedChannels {
			a.live.staleChannels[k] = true
		}
	}
	a.setLiveSources(sources)
	a.live.url, a.live.input, a.live.restore, a.live.importOpen, a.live.importErr = raw, raw, false, false, ""
}

// removeLive forgets the separately imported list; the lives of the film
// library, if any, show again.
func (a *app) removeLive() {
	a.cancelJob(jobLive)
	a.live.url, a.live.input, a.live.restore = "", "", false
	a.live.cachedChannels = nil
	a.live.cachedEPG = nil
	a.live.staleChannels = nil
	var lives []iptv.Source
	if root := a.library.root; root != nil {
		lives = append(lives, root.Lives...)
	}
	for _, document := range a.library.documents {
		if document.doc != a.library.root {
			lives = append(lives, document.doc.Lives...)
		}
	}
	a.setLiveSources(lives)
	a.setNotice("已移除直播源")
	if a.persist {
		if err := a.saveLiveSource(""); err != nil {
			a.status = "移除直播源失败：" + err.Error()
		}
	}
}

func (a *app) loadLiveSource(index int) {
	a.loadLiveSourceThen(index, nil)
}

func (a *app) loadLiveSourceThen(index int, after func()) {
	if index < 0 || index >= len(a.live.sources) {
		return
	}
	apply := func(channels []iptv.Channel, epg string) {
		a.applyLivePlaylist(index, channels, epg)
		if after != nil {
			after()
		}
	}
	source := a.live.sources[index]
	key := liveSourceCacheKey(source)
	var cached []iptv.Channel
	stale := false
	if key != "" {
		cached = a.activeLiveChannelCache()[key]
		if a.live.url != "" && a.live.staleChannels[key] {
			stale = true
		}
	}
	if !stale && len(cached) > 0 {
		a.cancelJob(jobLive)
		cachedEPG := source.EPG
		if cachedEPG == "" {
			cachedEPG = a.activeLiveEPGCache()[key]
		}
		apply(cloneLiveChannels(cached), cachedEPG)
		return
	}
	expectedLiveURL := a.live.url
	expectedConfigURL := a.browser.configURL
	var fail func(error)
	if stale && len(cached) > 0 {
		fallback := cloneLiveChannels(cached)
		fallbackEPG := source.EPG
		if fallbackEPG == "" {
			fallbackEPG = a.activeLiveEPGCache()[key]
		}
		fail = func(err error) {
			if a.live.url == expectedLiveURL && a.browser.configURL == expectedConfigURL &&
				index < len(a.live.sources) && liveSourceCacheKey(a.live.sources[index]) == key {
				delete(a.live.staleChannels, key)
				apply(fallback, fallbackEPG)
			}
			a.status = jobError("加载频道", err)
		}
	}
	a.run(jobLive, "加载频道", func(ctx context.Context) (jobResult, error) {
		pl, err := config.LivePlaylist(ctx, source, nil)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if a.live.url != expectedLiveURL || a.browser.configURL != expectedConfigURL ||
				index >= len(a.live.sources) || liveSourceCacheKey(a.live.sources[index]) != key {
				return
			}
			apply(pl.Channels, pl.EPG)
			if key != "" {
				delete(a.live.staleChannels, key)
				a.setActiveLiveChannelCache(key, pl.Channels)
				a.setActiveLiveEPGCache(key, pl.EPG)
				if a.persist {
					if a.live.url != "" {
						_ = a.saveLiveCache()
					} else if a.library.root != nil && a.browser.configURL != "" {
						_ = a.saveConfigCache()
					}
				}
			}
		}}, nil
	}, fail)
}

func (a *app) playLiveChannel(index, streamIndex int) {
	if index < 0 || index >= len(a.live.channels) || streamIndex < 0 || streamIndex >= len(a.live.channels[index].Streams) {
		return
	}
	a.prepareExternalPlayback()
	// A pending playlist switch would make the player's channel index point
	// to a different list after playback starts.
	a.cancelJob(jobLive)
	// 用户主动点开，等于重新给这条线路一次机会：重连计数和退避都归零。
	a.live.retries, a.live.retryAt = 0, time.Time{}
	// Skip a line already measured as dead so the first attempt does not spend
	// seconds failing, and prefer the highest-resolution line that works.
	if streamIndex == 0 {
		streamIndex = a.liveStreamPick(index)
	}
	a.startLiveChannel(index, streamIndex, 0)
	a.probeLiveStreams(index)
}

func (a *app) startLiveChannel(index, streamIndex, attempts int) bool {
	channel := a.live.channels[index]
	wasLive := a.playingLive && a.player != nil
	open, touched := a.panelOpen, a.panelTouched
	for attempts < len(channel.Streams) {
		stream := channel.Streams[streamIndex]
		attempts++
		u, err := url.Parse(strings.TrimSpace(stream.URL))
		scheme := ""
		if err == nil {
			scheme = strings.ToLower(u.Scheme)
		}
		started := time.Now()
		var opened bool
		target, needsResolve, httpOK := liveHTTPTarget(stream.URL)
		switch {
		case httpOK && needsResolve:
			a.resolveLivePage(index, streamIndex, attempts, stream.URL, target, stream.Headers, wasLive, open, touched)
			return true
		case httpOK:
			opened = a.playURL(target, stream.Headers)
		case err == nil && u.Host != "" && (scheme == "rtsp" || scheme == "rtmp") && (mpvBackendSupported() || a.openMPV != nil):
			opened = a.playDirectMPVURL(stream.URL, stream.Headers)
		default:
			if mpvBackendSupported() {
				a.status = "该频道使用暂不支持的直播协议（当前支持 HTTP/HTTPS、RTSP、RTMP）"
			} else {
				a.status = "该频道使用非 HTTP 直播协议，桌面端暂不支持直接播放"
			}
		}
		// Keep a still-playing channel's identity if a switch failed before
		// reaching the player backend.
		if opened || a.player == nil {
			a.live.playingChannel, a.live.playingStream = index, streamIndex
			a.live.started, a.live.attempts = started, attempts
		}
		if opened {
			a.finishLiveOpen(index, streamIndex, "", wasLive, open, touched)
			return true
		}
		streamIndex = (streamIndex + 1) % len(channel.Streams)
	}
	return false
}

// liveGroupRow renders a live channel group item in the left sidebar, matching
// the player channel panel's coral selection styling.
func liveGroupRow(c *ui.Context, key, label, a11yLabel string, count int, selected bool, icon *ui.SVG, iconColor ui.Color) ui.Element {
	p := paletteFor(c)
	if a11yLabel == "" {
		a11yLabel = label
	}
	row := ui.Row(c.Key(key)).FillWidth().Height(36).Padding(0, 10, 0, 12).Gap(7).Radius(10).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(a11yLabel)
	targetBg := ui.Transparent
	targetBorder := ui.Transparent
	targetFg := p.textMuted
	countColor := p.textFaint
	if selected {
		// 选中的分组只留底色和左边那条竖线。再描一圈边就成了「框里套框」，
		// 上面那行「直播」自己也是选中态，两层叠在一起特别明显。
		targetBg = p.accentSoft
		targetBorder = ui.Transparent
		targetFg = p.text
		countColor = p.accentLightText
	} else if row.Hovered() {
		targetBg = p.surfaceHover
		targetFg = p.text
	}
	fg := animateButtonChrome(row, "lgrp", targetBg, targetBorder, targetFg)
	animCount := row.AnimateColor("lgrp-cnt", countColor, animColor)
	applyPressPose(row)
	row.Children(func() {
		if selected {
			ui.Box(c.Key("lgrp-ind-" + key)).Absolute().Left(4).Top(8).Bottom(8).Width(3).Radius(2).
				Background(p.accent).Transition(transMatchIndicator(liveGroupIndicatorMatch{}, true)).PassThrough()
		}
		if icon != nil {
			ui.Icon(c, icon).Size(12, 12).TextColor(iconColor).PassThrough()
		}
		text := ui.Text(c, label).FontSize(13).SingleLine().TextColor(fg).Grow(1).MinWidth(0).PassThrough()
		if selected {
			text.Bold()
		}
		if count >= 0 {
			ui.Text(c, fmt.Sprintf("%d", count)).FontSize(11.5).FontFeatures("tnum").TextColor(animCount).
				SingleLine().ContentTransition(ctNumeric).PassThrough()
		}
	})
	return row
}

func liveChannelMeta(channel iptv.Channel) string {
	streamCount := len(channel.Streams)
	// 分组名统一用合并后的叫法：广东分组里的台和三处地方台一样，都写「地方频道」，
	// 否则同一组里的卡片一半写地方台、一半写广东。
	group := liveDisplayGroupOf(channel)
	switch {
	case group != "" && streamCount > 0:
		return fmt.Sprintf("%s · %d 条线路", group, streamCount)
	case group != "":
		return group
	case streamCount > 0:
		return fmt.Sprintf("%d 条线路", streamCount)
	default:
		return ""
	}
}

// liveQualityDot 是台名左边那颗推荐色点：绿＝量到画质且不慢，黄＝量到但
// 超过 1.5 秒，灰＝能连上但量不出画面尺寸（多半是 mp4 线路，点开能播），
// 红＝这条路连不上。颜色和搜索卡的三色点同一套口径。
func liveQualityDot(c *ui.Context, key, state string, ms int64) ui.Element {
	p := paletteFor(c)
	color, tip := p.danger, "这条线路连不上，点开大概率也黑屏"
	switch state {
	case "ok":
		color, tip = p.success, "线路正常，响应快"
	case "slow":
		color, tip = p.warning, "线路正常，但响应偏慢"
	case "plain":
		color, tip = p.textFaint, "线路能连上，但量不出画面尺寸（多半不是 HLS）"
	}
	if ms > 0 {
		tip = tip + "（" + liveLatencyText(ms) + "）"
	}
	return ui.Box(c.Key(key)).Size(5, 5).Radius(3).Background(color).Tooltip(tip).PassThrough()
}

// liveLatencyText 把探测耗时写成人话：1.2s / 320ms。
func liveLatencyText(ms int64) string {
	if ms >= 1500 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
	return fmt.Sprintf("%dms", ms)
}

// liveGroupRadio 是纯音频广播频道的分组名（频道表的 group-title 就是这个）。
// 这些台只有 AAC 音频轨，没有视频轨，`probeLiveQuality` 永远量不到分辨率，
// 画质标那一格会一直空着，看着像「还没测完」。卡片上给它们单独打一个标。
const liveGroupRadio = "广播频道"

// liveIsRadio 判断频道是不是纯音频广播台：只看分组名，不额外探测——这 72 个
// 台是离线抽帧巡检时按「有音频轨、无视频轨」筛出来单独归组的，分组名就是
// 判定结果，运行时不必再解一次流。
func liveIsRadio(channel iptv.Channel) bool {
	return liveDisplayGroupOf(channel) == liveGroupRadio
}

// liveChannelNamed4K reports whether the channel itself is a 4K feed, so the
// card can mark it 4K before (or without) a successful resolution probe.
func liveChannelNamed4K(channel iptv.Channel) bool {
	name := strings.ToLower(channel.Name)
	return strings.Contains(name, "4k") || strings.Contains(name, "2160") || strings.Contains(name, "超高清")
}

// liveRadioPill 是广播台在画质标位置上的替代标：喇叭图标 +「广播」。
// 尺寸、内边距、圆角和 liveQualityPill 完全一致（同一行同一槽位），所以
// 有没有这个标，卡片高度和台名的截断宽度都不变。
func liveRadioPill(c *ui.Context, key string) ui.Element {
	p := paletteFor(c)
	pill := ui.Box(c.Key(key)).Padding(0.5, 5, 2.5, 4).Radius(4).Center().Background(p.surfaceSubtle).
		Label("纯音频广播频道，只有声音没有画面").PassThrough()
	pill.Children(func() {
		ui.Row(c).Gap(3).AlignItems(ui.Center).PassThrough().Children(func() {
			ui.Icon(c, iconVolumeHigh).Size(9, 9).TextColor(p.textMuted).PassThrough()
			ui.Text(c, "广播").FontSize(9.5).Bold().TextColor(p.textMuted).SingleLine().PassThrough()
		})
	})
	return pill
}

// liveQualityPill 是频道卡上的实测画质标。4K 用强调色提一下，其余按
// 普通灰字，避免整屏都是彩色块。高度只在 9.5 字号 + 1.5 内边距里长，
// 台名那一行 18 的槽位装得下，卡片高度不会因为有没有标而变。
func liveQualityPill(c *ui.Context, key, label string) ui.Element {
	p := paletteFor(c)
	bg, fg := p.surfaceSubtle, p.textMuted
	switch label {
	case "4K":
		bg, fg = p.accentSoft, p.accentLightText
	case "1080P":
		fg = p.text
	}
	// 「4K」「1080P」都是没有下伸笔画的字身，行盒按基准线居中会把墨迹顶高
	// 一点（实测上 6 下 4），所以上内边距给 0.5、下给 2.5，墨迹上下各留 5。
	pill := ui.Box(c.Key(key)).Padding(0.5, 5, 2.5, 5).Radius(4).Center().Background(bg).
		Label("画质 " + label).PassThrough()
	pill.Children(func() {
		ui.Text(c, label).FontSize(9.5).Bold().TextColor(fg).SingleLine().PassThrough()
	})
	return pill
}

// 直播频道卡的固定几何：卡片高度、内边距、三段文字槽位全是常量，
// 窗口怎么缩放只改变每行放几张卡（列数），卡片自身的高度和每一行的
// 落点都不变。有节目（三行）和没节目（两行）走同一套槽位，缺的那段
// 留空但照样占高度，所以同一行里任何两张卡的水平线都对得齐。
const (
	liveCardHeight    = 72
	liveCardPadY      = 10
	liveCardInner     = liveCardHeight - 2*liveCardPadY // 52
	liveCardTitleSlot = 18                              // 13.5 字号行高
	liveCardEPGSlot   = 15                              // 11.5 字号行高
	liveCardMetaSlot  = 14                              // 10.5 字号行高
	liveCardGap       = 2
	liveCardGridGap   = 10
	// liveCardInset 是直播频道网格四周留给「悬停放大 1.02、上浮 2.6px」的余量。
	// List 的裁切边原来贴着第一列/第一行卡片（左侧内边距 0、顶部内边距 0），
	// 一悬停卡片就往外长：最左一列的台标被切掉一截、标题贴上沿。跟海报
	// 网格的 cardCellInset 同一个思路，把这圈余量让出来，卡片本身不再被裁。
	liveCardInset    float32 = 6
	liveCardMinWidth         = 200
	liveCardColumn           = liveCardTitleSlot + liveCardEPGSlot + liveCardMetaSlot + 2*liveCardGap // 51
	// 台标槽做成横条：CCTV、卫视这类台标都是宽扁的横排图，
	// 放在正方形槽里只占中间一细条，看着小又糊。76×44 能装下
	// 常见的 2:1 ~ 6:1 台标，各卡片的占位也完全一致。
	liveLogoWidth  = 76
	liveLogoHeight = 44
	// 台标不再垫底板，直接贴卡片边，所以左侧内边距比右侧小。
	liveCardPadX = 12
	liveCardPadL = 6
)

func (a *app) liveChannelCard(c *ui.Context, index int, isLast bool, width float32, listRow int) {
	live := &a.live
	channel := live.channels[index]
	p := paletteFor(c)
	fav := live.state.isFavorite(channel.Name)

	card := ui.Row(c).Key(fmt.Sprintf("live-channel-%d", index)).Width(width).MinWidth(0).Height(liveCardHeight).
		Padding(liveCardPadY, liveCardPadX, liveCardPadY, liveCardPadL).Gap(10).AlignItems(ui.Center)
	applyInteractiveSurface(card, p, 14, card.Hovered())
	if isLast {
		card.Border(1, card.AnimateColor("lcard-last-bd", p.accentBorder, animColor))
	}
	card.Children(func() {
		mainArea := ui.Row(c).Grow(1).MinWidth(0).Height(liveCardInner).Gap(10).AlignItems(ui.Center).
			Cursor(ui.CursorPointer).Label("播放 " + channel.Name)
		applyPressPose(mainArea)
		mainArea.Children(func() {
			a.renderChannelLogo(c, channel, liveLogoWidth, liveLogoHeight)
			// 三段槽位永远存在：台名、节目行、分组说明各自落在同一条水平
			// 线上。节目行没内容时留空，列高固定、顶部对齐，不靠父级居中
			// 或占位元素的隐式行为。
			qualityLabel, qualityMs, qualityState := a.liveChannelQuality(index)
			// 台名里写着 4K/超高清/2160 的频道，在探测还没量到分辨率时也挂
			// 4K 标；一旦量到实际画质（哪怕只有 1080P），仍以实测为准。
			if qualityLabel == "" && liveChannelNamed4K(channel) {
				qualityLabel = "4K"
			}
			ui.Column(c).Grow(1).MinWidth(0).Height(liveCardColumn).
				Gap(liveCardGap).Justify(ui.Start).Children(func() {
				// 台名和实测画质同处第一行：名字占满，色点与画质标贴右，名字
				// 太长由 SingleLine 截断，标记永远不会被挤掉。
				ui.Row(c).FillWidth().Height(liveCardTitleSlot).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, channel.Name).FontSize(13.5).Bold().TextColor(p.text).SingleLine().Grow(1).MinWidth(0)
					// 广播台不画推荐色点：它们没有视频轨，色点只能是灰的，
					// tooltip 还会说「量不出画面尺寸（多半不是 HLS）」，对广播台
					// 是误导。右边那个「广播」标已经把话说清楚了。
					if qualityState != "" && !liveIsRadio(channel) {
						liveQualityDot(c, fmt.Sprintf("live-dot-%d", index), qualityState, qualityMs)
					}
					if qualityLabel != "" {
						liveQualityPill(c, fmt.Sprintf("live-quality-%d", index), qualityLabel)
					} else if liveIsRadio(channel) {
						// 广播台没有视频轨，画质标注定是空的，用「广播」标顶上，
						// 这一格不留白。
						liveRadioPill(c, fmt.Sprintf("live-radio-%d", index))
					}
				})
				// 节目行永远是一个 Row，只是没节目时里面空着——占位必须和真
				// 内容同一种元素，高度才真的对得上（换成一个空 Box 时实测比
				// 有节目的卡矮了几个像素）。
				cur, _ := a.channelEPGCurrent(channel)
				ui.Row(c).FillWidth().Height(liveCardEPGSlot).Gap(5).AlignItems(ui.Center).Children(func() {
					if cur == nil {
						return
					}
					dotColor := p.success
					if isLast {
						dotColor = p.accent
					}
					ui.Box(c).Size(5, 5).Radius(3).Background(dotColor).PassThrough()
					ui.Text(c, "正在播出："+cur.Title).FontSize(11.5).TextColor(p.textMuted).SingleLine().Grow(1).MinWidth(0)
				})
				// 延时和画质是同一路的实测结果，写在分组后面：地方频道 · 1 条线路 · 212ms。
				meta := liveChannelMeta(channel)
				if qualityMs > 0 {
					latency := "延时 " + liveLatencyText(qualityMs)
					if meta == "" {
						meta = latency
					} else {
						meta = meta + " · " + latency
					}
				}
				if meta != "" {
					ui.Text(c, meta).FontSize(10.5).TextColor(p.textFaint).SingleLine().Height(liveCardMetaSlot)
				} else {
					ui.Box(c).FillWidth().Height(liveCardMetaSlot).PassThrough()
				}
			})
		})
		if mainArea.Clicked() {
			a.playLiveChannel(index, 0)
		}
		starIcon := iconStarOutline
		starLabel := "收藏 " + channel.Name
		starBg := p.surfaceSubtle
		starBorder := p.border
		starFg := p.textMuted
		if fav {
			starIcon = iconStarFilled
			starLabel = "取消收藏 " + channel.Name
			starBg = p.goldSoft
			starBorder = p.goldBorder
			starFg = p.gold
		}
		starBtn := ui.ButtonBase(c.Key(fmt.Sprintf("live-fav-%d", index))).Size(30, 30).Radius(8).Center().
			Cursor(ui.CursorPointer).Label(starLabel).Tooltip(starLabel)
		if !fav && starBtn.Hovered() {
			starBg = p.surfaceHover
			starBorder = p.borderControl
			starFg = p.text
		}
		animStarFg := animateButtonChrome(starBtn, "lfav", starBg, starBorder, starFg)
		applyPressPose(starBtn)
		starBtn.ContentTransition(ctIcon).DrawOver(iconPaintAuto(starIcon, animStarFg))
		if starBtn.Clicked() {
			a.toggleLiveChannelFavorite(channel)
		}
	})
	// 导览（P3）：一张频道卡一块焦点位置，确认键等于点这张卡开始播放；
	// 落点在视口外时让列表按行滚过去。
	a.focusStop("live:"+channel.Name, "main", card, 14, func() {
		a.playLiveChannel(index, 0)
	}, func() {
		a.live.channelList.ScrollIntoView(listRow)
	})
}

func (a *app) liveLoadingPlaceholder(c *ui.Context) {
	if skeletonReady(c, &a.live.skeletonSince, true, skeletonShowDelay) {
		liveChannelListSkeleton(c, "live-skeleton", "正在加载频道…")
	} else {
		ui.Box(c.Key("live-wait")).Grow(1).FillWidth().Label("正在加载频道…").PassThrough()
	}
}

func (a *app) liveView(c *ui.Context) {
	live := &a.live
	p := paletteFor(c)
	restoring := len(live.sources) == 0 && a.running(jobLive) && live.url != "" && !live.importOpen
	if len(live.sources) == 0 && !restoring {
		live.skeletonSince = time.Time{}
		emptyStateWithAction(c, "添加直播源，开始看电视", "支持 M3U、TXT 频道表，以及影视配置中附带的直播。", "添加直播源", func() {
			a.openLiveDialog()
		})
		return
	}
	ui.Column(c).Fill().Gap(12).Children(func() {
		showSources := len(live.sources) > 1
		showCount := len(live.channels) > 0
		showLoading := !showSources && len(live.channels) == 0 && a.running(jobLive)
		if showSources || showCount || showLoading {
			ui.Column(c).FillWidth().Padding(0, scrollGutter, 0, 0).Gap(0).Children(func() {
				ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
					if showSources {
						ui.ScrollHorizontal(c).Grow(1).MinWidth(0).Gap(18).Scrollbars(false).Children(func() {
							for i, source := range live.sources {
								if underlineTab(c, "live-source", fmt.Sprintf("live-source-%d", i), source.Name, i == live.selectedSource).Clicked() {
									a.loadLiveSource(i)
								}
							}
						})
					} else {
						ui.Spacer(c)
					}
					// 搜频道、节目单更新时间都搬到顶栏那一个搜索框旁边了，这一行
					// 只负责来源切换和频道计数。
					if showCount {
						var countText string
						switch {
						case live.province != "":
							// 三级菜单选中省份时，说清楚现在看的是哪一段。
							countText = fmt.Sprintf("%s · %s · %d 个频道", live.group, live.province, len(live.filteredChannels(false)))
						case len(live.sources) > 1:
							countText = fmt.Sprintf("共 %d 个频道 · %d 个直播来源", len(live.channels), len(live.sources))
						default:
							countText = fmt.Sprintf("共 %d 个频道", len(live.channels))
						}
						ui.Text(c, countText).FontSize(listSummaryFontSize).FontFeatures("tnum").TextColor(p.textFaint).SingleLine().ContentTransition(ctNumeric)
					} else if showLoading {
						ui.Text(c, "正在读取频道…").FontSize(listSummaryFontSize).TextColor(p.textFaint).SingleLine()
					}
				})
			})
		}
		// 三级菜单选了省份就把来路写在页面上：地方台 › 吉林 · 23 个频道，
		// 免得看着一屏频道不知道自己在哪一层。
		if live.province != "" && len(live.channels) > 0 {
			ui.Row(c.Key("live-province-crumb")).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, live.group).FontSize(12).TextColor(p.textMuted).SingleLine()
				ui.Text(c, "›").FontSize(12).TextColor(p.textFaint)
				ui.Text(c, live.province).FontSize(12).Bold().TextColor(p.text).SingleLine()
				ui.Text(c, fmt.Sprintf("%d 个频道", len(live.filteredChannels(false)))).
					FontSize(12).FontFeatures("tnum").TextColor(p.textFaint).SingleLine().ContentTransition(ctNumeric)
				ui.Spacer(c)
				if glassButton(c, "看全部省份").Clicked() {
					live.province = ""
					live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
				}
			})
		}
		if len(live.channels) == 0 {
			if a.running(jobLive) {
				a.liveLoadingPlaceholder(c)
			} else {
				live.skeletonSince = time.Time{}
				emptyStateWithAction(c, "这个直播来源没有频道", "可切换上方其他直播来源，或更换直播源地址。", "更换直播源", func() {
					a.openLiveDialog()
				})
			}
			return
		}
		live.skeletonSince = time.Time{}
		resumeSource, resumeChannel := a.lastLiveChannelTarget(live.state.last)
		if resumeSource >= 0 || resumeChannel >= 0 {
			a.liveLastResumeBar(c, resumeChannel)
		}
		hasFavs := len(live.state.favorites) > 0
		if !hasFavs && live.group == liveGroupFavorites {
			live.group, live.province = "", ""
			live.resetLists = true
		}
		if live.resetLists {
			live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
			live.resetLists = false
		}
		indices := live.filteredChannels(true)
		if len(indices) == 0 {
			emptyStateWithAction(c, "没有找到匹配的频道", "可以清空当前筛选条件，查看全部频道。", "清空筛选", func() {
				live.query = ""
				live.group, live.province = "", ""
				live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
			})
			return
		}
		winW, _ := c.Size()
		sideW, _ := activeSidebarWidth(winW)
		listWidth := max(0, winW-20-sideW-10-16-scrollGutter-2*liveCardInset)
		cols := liveChannelColumns(listWidth + scrollGutter + 2*liveCardInset)
		// 一行的格子宽度只算一次，所有行都按这个宽度摆：每行是 cols 个
		// 等宽格子，最后一行不满也留空格子，卡片本身永远不会因为这一行
		// 只剩一张而被拉宽。
		cardW := max(liveCardMinWidth, (listWidth-float32(cols-1)*liveCardGridGap)/float32(cols))
		if live.channelListCols != cols {
			live.channelListCols = cols
			live.channelList = ui.ListState{}
		}
		rowCount := (len(indices) + cols - 1) / cols
		live.channelList.Key = func(row int) any {
			start := row * cols
			if start >= len(indices) {
				return row
			}
			key := [3]int{-1, -1, -1}
			for col := range key {
				if pos := start + col; pos < len(indices) {
					key[col] = indices[pos]
				}
			}
			return key
		}
		live.channelList.Label = func(row int) string {
			start := row * cols
			if start >= len(indices) {
				return ""
			}
			names := make([]string, 0, cols)
			for pos := start; pos < start+cols && pos < len(indices); pos++ {
				names = append(names, live.channels[indices[pos]].Name)
			}
			return strings.Join(names, " / ")
		}
		list := ui.List(c, &live.channelList, rowCount, func(rowIndex int) {
			start := rowIndex * cols
			ui.Row(c).FillWidth().Gap(liveCardGridGap).Children(func() {
				for col := 0; col < cols; col++ {
					pos := start + col
					if pos >= len(indices) {
						ui.Box(c).Width(cardW).MinWidth(0)
						continue
					}
					idx := indices[pos]
					a.liveChannelCard(c, idx, idx == resumeChannel, cardW, pos/cols)
				}
			})
		}).Grow(1).MinWidth(0).FillHeight().FillWidth().Padding(liveCardInset, scrollGutter, liveCardInset, liveCardInset).Gap(10).ScrollbarStyle(appScrollbar)
		_ = list
	})
}

// sidebarLiveGroups unfolds the 直播 entry: its channel categories, indented
// under the tab. The channels themselves stay in the page beside the sidebar.
func (a *app) sidebarLiveGroups(c *ui.Context, rowH float32) {
	live := &a.live
	p := paletteFor(c)
	groups := live.groups()
	hasFavs := len(live.state.favorites) > 0
	_, winH := c.Size()
	// Bounded so a source with many categories cannot push the utilities off
	// the sidebar; the list scrolls instead. 高度给到能装下「全部 13 个分组 +
	// 展开的省份卡」，不然点了地方频道，省份卡只能露出四行。
	maxH := min(float32(560), max(float32(280), winH-360))
	rowH = min(rowH-4, 32)
	// 三级菜单（省份）就展开在选中的那个分组行下面，像树一样缩进一层。展开
	// 以后这块的高度要连省份一起算：给「全体分组 + 省份卡」留出刚好放得下的
	// 空间，既不会把「历史/追剧/网站」顶出可视区，也不用再滚一次分组列表。
	// 省份卡自己封顶（见 sidebarLiveProvinces），省得多的分组在里面滚。
	// 封顶高度按窗口给够：以前是「分组列表剩多少给它多少」，13 个分组占掉
	// 五百来像素后只剩 96，一次只露出四个省（现在地方频道有 22 个省），要
	// 一格格滚着找。改成按窗口高度给到 240 上下，分组列表自己在上面滚。
	provH := float32(0)
	if len(live.groupProvinces(live.group)) > 1 {
		provH = min(float32(240), max(float32(96), winH*0.26))
	}
	selectGroup := func(group string) {
		if live.group != group {
			live.group, live.province = group, ""
			live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
		}
	}
	ui.Column(c.Key("sidebar-live-groups")).FillWidth().Padding(0, 0, 2, 16).Gap(2).
		Transition(transInlineReveal).Children(func() {
		ui.Scroll(c).FillWidth().MaxHeight(maxH).Gap(2).Padding(0, scrollGutter, 0, 0).ScrollbarStyle(appScrollbar).Children(func() {
			if liveGroupRow(c, "grp-all", "全部频道", "全部频道", len(live.channels), live.group == "", nil, ui.Transparent).Height(rowH).Clicked() {
				selectGroup("")
			}
			if hasFavs {
				if liveGroupRow(c, "grp-fav", "收藏频道", "收藏频道", live.favoriteCount(), live.group == liveGroupFavorites, iconStarFilled, p.gold).Height(rowH).Clicked() {
					selectGroup(liveGroupFavorites)
				}
			}
			drawGroup := func(group string) {
				row := liveGroupRow(c, "grp-"+group, group, group, live.groupCount(group), live.group == group, nil, ui.Transparent).Height(rowH)
				if row.Clicked() {
					selectGroup(group)
				}
				// 省份紧跟在选中分组下面，不再甩到整个列表末尾：排到最下面
				// 时它离点的那一行隔着好几组，看着像是别的分组展开了。
				if group == live.group {
					a.sidebarLiveProvinces(c, provH)
				}
			}
			for _, group := range groups {
				drawGroup(group)
			}
		})
	})
}

// sidebarLiveProvinces 是三级菜单：选中的分组如果跨多个省份，就在那个分组
// 行下面再展开一层省份，点省份把页面里的频道卡过滤到那个省。
func (a *app) sidebarLiveProvinces(c *ui.Context, provH float32) {
	live := &a.live
	provinces := live.groupProvinces(live.group)
	if len(provinces) < 2 || provH <= 0 {
		return
	}
	// 缩进一层、字号小一号，读起来是二级分组的子项。省份卡自己封顶并在内部
	// 滚动（地方台三十多个省），高度由 sidebarLiveGroups 按剩余空间算好传进来。
	ui.Column(c.Key("sidebar-live-provinces")).FillWidth().Padding(4, 6, 6, 12).Gap(1).Radius(10).
		Background(ui.RGBA(255, 255, 255, 0.035)).
		Transition(transInlineReveal).Children(func() {
		ui.Scroll(c.Key("sidebar-live-province-scroll")).FillWidth().MaxHeight(provH - 10).Gap(1).
			ScrollbarStyle(appScrollbar).Children(func() {
			if liveProvinceRow(c, "prov-all", "全部省份", "", live.province == "", live.provinceChannelCount(live.group)).Clicked() {
				if live.province != "" {
					live.province = ""
					live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
				}
			}
			for _, province := range provinces {
				item := province
				if liveProvinceRow(c, "prov-"+item.name, item.name, item.name, live.province == item.name, item.count).Clicked() {
					if live.province != item.name {
						live.province = item.name
						live.channelList, live.panelChannelList = ui.ListState{}, ui.ListState{}
					}
				}
			}
		})
	})
}

// liveProvinceRow 是三级菜单里的一行：缩进深一点、字号小一号，选中时左边
// 亮一条细光条；鼠标划过底色缓入缓出，不抢二级菜单的视觉重量。
func liveProvinceRow(c *ui.Context, key, label, a11yLabel string, selected bool, count int) ui.Element {
	p := paletteFor(c)
	if a11yLabel == "" {
		a11yLabel = label
	}
	row := ui.Row(c.Key(key)).FillWidth().Height(26).Padding(0, 10, 0, 24).Gap(6).Radius(8).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(a11yLabel)
	targetBg := ui.Transparent
	targetBorder := ui.Transparent
	targetFg := p.textFaint
	countColor := p.textFaint
	if selected {
		// 和二级分组一致：只留底色 + 小圆点，不描边，免得一层套一层。
		targetBg = p.accentSoft
		targetBorder = ui.Transparent
		targetFg = p.text
		countColor = p.accentLightText
	} else if row.Hovered() {
		targetBg = p.surfaceHover
		targetFg = p.text
	}
	fg := animateButtonChrome(row, "lprov", targetBg, targetBorder, targetFg)
	animCount := row.AnimateColor("lprov-cnt", countColor, animColor)
	applyPressPose(row)
	row.Children(func() {
		dot := ui.Box(c.Key("lprov-dot-" + key)).Width(4).Height(4).Radius(2).
			Background(p.accent).Opacity(0.0).PassThrough()
		if selected {
			dot.Transition(transMatchIndicator(liveGroupIndicatorMatch{}, true)).Opacity(0.9)
		}
		text := ui.Text(c, label).FontSize(12.5).SingleLine().TextColor(fg).Grow(1).MinWidth(0).PassThrough()
		if selected {
			text.Bold()
		}
		if count >= 0 {
			ui.Text(c, fmt.Sprintf("%d", count)).FontSize(11).FontFeatures("tnum").TextColor(animCount).
				SingleLine().ContentTransition(ctNumeric).PassThrough()
		}
	})
	return row
}

func (a *app) liveDialog(c *ui.Context) {
	live := &a.live
	if live.importOpen && !live.importWasOpen {
		if !live.importBackup && live.input == "" && live.url != "" {
			live.input = live.url
		}
		live.importWasOpen = true
	}
	p := paletteFor(c)
	_, winH := c.Size()
	keyedDialog(c, "dlg-live", &live.importOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(520).MaxWidth(520).MaxHeight(max(float32(240), winH-32)).Padding(24).Gap(12).Radius(26).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)
		title := "添加直播源"
		hint := "粘贴直播频道表地址（支持 M3U、TXT 或含直播的影视配置）。"
		if live.url != "" {
			title = "更换直播源"
			hint = "导入成功后启用新地址。原地址保留在片源管理，你的频道收藏都会保留。"
		}
		if live.importBackup {
			title = "添加备用直播源"
			hint = "保存频道表地址后，可在「片源管理」中手动启用。"
		}
		ui.Text(c, title).FontSize(dialogTitleFontSize).Bold()
		ui.Scroll(c).FillWidth().MaxHeight(max(float32(120), winH-176)).Gap(12).ScrollbarStyle(appScrollbar).Children(func() {
			dialogLead(c, hint)
			if ui.TextInput(c, &live.input).Label("直播地址").Placeholder("https://example.com/channels.m3u").FillWidth().Height(44).AutoFocus().Submitted() {
				if !a.running(jobLive) {
					a.loadLiveImportFromDialog(live.input)
				}
			}
			if live.importErr != "" {
				ui.Text(c.Key("live-import-err"), live.importErr).FontSize(13).TextColor(p.warning).Transition(transInlineBanner)
			}
		})
		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
			if glassButton(c, "取消").Clicked() {
				live.importOpen = false
			}
			submitLabel := "导入"
			if live.importBackup {
				submitLabel = "保存备用"
			} else if a.running(jobLive) {
				submitLabel = "导入中…"
			}
			if primaryButton(c, submitLabel).Disabled(a.running(jobLive)).Clicked() {
				a.loadLiveImportFromDialog(live.input)
			}
		})
	})
	if !live.importOpen && live.importWasOpen {
		live.importWasOpen = false
		live.importErr = ""
		if live.importJobGen != 0 {
			a.cancelJobIfGen(jobLive, live.importJobGen)
			live.importJobGen = 0
		}
	}
}

// 直播线路的两个时限。源站里「TCP 通、HTTP 永远不答」的死线很常见（实测
// 59.39.89.130:60901 连得上但 12 秒拿不到播放列表），空等 15 秒等于替死线
// 站台，压到 8 秒；起来后一直转圈的黑屏再给 12 秒。
const (
	liveStartTimeout = 8 * time.Second
	liveStallTimeout = 12 * time.Second
	// liveDeadTTL 是被判死线路的冷藏时间：网络是浮动的，10 分钟后允许重试。
	liveDeadTTL = 10 * time.Minute
	// liveRetryMax 是单线路频道断线后自动重连的次数。转发型 4K 源（如江苏卫视
	// 4K 的 jsws4k.php）会成片几分钟回 403，之后自己恢复，等一等往往就通了。
	liveRetryMax = 5
)

// liveRetryDelay 是一次重连要等多久：2、3、4、6、8 秒，总共二十几秒，
// 刚好覆盖源站那种一阵一阵的 403。
func liveRetryDelay(attempt int) time.Duration {
	switch attempt {
	case 1:
		return 2 * time.Second
	case 2:
		return 3 * time.Second
	case 3:
		return 4 * time.Second
	case 4:
		return 6 * time.Second
	default:
		return 8 * time.Second
	}
}

// markLiveLineDead 记下一条起不来的线路，排序和自动换线都会先绕开它。
func (a *app) markLiveLineDead(streamURL string, now time.Time) {
	streamURL = strings.TrimSpace(streamURL)
	if streamURL == "" {
		return
	}
	if a.live.dead == nil {
		a.live.dead = map[string]time.Time{}
	}
	a.live.dead[streamURL] = now
}

// liveLineDead 报告这条线路是不是刚被证死过。
func (a *app) liveLineDead(streamURL string, now time.Time) bool {
	if len(a.live.dead) == 0 {
		return false
	}
	at, ok := a.live.dead[strings.TrimSpace(streamURL)]
	if !ok {
		return false
	}
	if now.Sub(at) > liveDeadTTL {
		delete(a.live.dead, streamURL)
		return false
	}
	return true
}

// advanceLive tries each alternative once when the player fails or never starts.
func (a *app) advanceLive(p mediaPlayer) {
	if !a.playingLive || a.live.catchupProgram != nil || p == nil || a.running(jobPlay) || a.live.playingChannel < 0 || a.live.playingChannel >= len(a.live.channels) {
		return
	}
	now := time.Now()
	// A webpage-live player that reached its end renews the original page once
	// before giving up the line, without consuming a backup attempt.
	if a.live.pageURL != "" && a.live.canRefresh && p.Err() == nil && p.Ended() {
		a.live.canRefresh = false
		index, line := a.live.playingChannel, a.live.playingStream
		if a.liveResolveCurrent(index, line, a.live.pageURL) {
			a.startLiveChannel(index, line, a.live.attempts-1)
			return
		}
	}
	// 单线路频道的重连到点了：原路重开一次，不换线、不判死。
	if !a.live.retryAt.IsZero() {
		if now.Before(a.live.retryAt) {
			return
		}
		a.live.retryAt = time.Time{}
		if a.startLiveChannel(a.live.playingChannel, a.live.playingStream, 0) {
			return
		}
		// 重开也没起来，落到下面的失败判定里继续退避。
	} else {
		switch {
		case p.Err() != nil:
			// 后端已经报错，马上换。
		case a.live.pageURL != "" && p.Ended():
			// 网页线路已经结束且刷新次数用完了，换下一条线路。
		case p.Ready() && !p.Buffering():
			// 真出画面了：清掉等待提示，这条线路这次算通过。
			a.live.note = ""
			a.live.retries = 0
			if a.live.pageURL != "" && now.Sub(a.live.started) >= 15*time.Second && p.Playing() {
				a.live.canRefresh = true
			}
			return
		case p.Ready():
			// 起播了却一直转圈：给 12 秒，还不走就换线。
			if a.live.stalled.IsZero() {
				a.live.stalled = now
			}
			if now.Sub(a.live.stalled) < liveStallTimeout {
				return
			}
			a.live.note = fmt.Sprintf("线路 %d 卡住了，正在换线路…", a.liveStreamNumber(a.live.playingChannel, a.live.playingStream))
		default:
			// 连播放列表都没等到。
			if now.Sub(a.live.started) < liveStartTimeout {
				return
			}
			a.live.note = fmt.Sprintf("线路 %d 无响应，正在换线路…", a.liveStreamNumber(a.live.playingChannel, a.live.playingStream))
		}
	}
	a.live.stalled = time.Time{}
	channel := a.live.channels[a.live.playingChannel]
	count := len(channel.Streams)
	// 只有一条线的频道没有「换线」可换。这类源断线多半是一阵一阵的 403，
	// 过几十秒自己就好了，所以先原地等一会儿重连，别急着宣告它死了。
	if count <= 1 && a.live.retries < liveRetryMax {
		a.live.retries++
		delay := liveRetryDelay(a.live.retries)
		a.live.retryAt = now.Add(delay)
		a.live.note = fmt.Sprintf("线路波动，%d 秒后重连（%d/%d）…", int(delay/time.Second), a.live.retries, liveRetryMax)
		a.status = a.live.note
		return
	}
	if a.live.attempts >= count {
		a.live.note = ""
		if count <= 1 {
			a.live.retries = 0
			a.status = "这条线路反复中断，稍后再点一次试试"
			return
		}
		a.status = fmt.Sprintf("该频道的 %d 条线路均未能启动，请稍后重试", count)
		return
	}
	// 这一条已经证实起不来，记下来：排序里排到最后、自动换线时跳过，省得下一次
	// 点开又在这里等 8 秒。
	if a.live.playingStream >= 0 && a.live.playingStream < len(channel.Streams) {
		a.markLiveLineDead(channel.Streams[a.live.playingStream].URL, now)
	}
	a.live.pageURL, a.live.canRefresh = "", false
	next := a.liveNextStream(a.live.playingChannel, a.live.playingStream)
	if !a.startLiveChannel(a.live.playingChannel, next, a.live.attempts) {
		a.live.attempts = count
	}
}

// liveNextStream 是自动换线时的下一条：按线路表的顺序往后找，跳过刚刚被判死的
// 线路；全都死了就退回顺序里下一个。
func (a *app) liveNextStream(index, from int) int {
	if index < 0 || index >= len(a.live.channels) {
		return 0
	}
	streams := a.live.channels[index].Streams
	if len(streams) == 0 {
		return 0
	}
	now := a.liveNow()
	for offset := 1; offset <= len(streams); offset++ {
		candidate := (from + offset) % len(streams)
		if !a.liveLineDead(streams[candidate].URL, now) {
			return candidate
		}
	}
	return (from + 1) % len(streams)
}

// liveNoteForStream 是还没轮到自动换线时的兜底说明，语气跟 note 一致：告诉
// 用户在等哪条线，而不是让「正在加载视频…」一直转。
func (a *app) liveNoteForStream() string {
	if a.live.playingChannel < 0 || a.live.playingChannel >= len(a.live.channels) {
		return ""
	}
	return fmt.Sprintf("线路 %d 响应很慢，还在等…", a.liveStreamNumber(a.live.playingChannel, a.live.playingStream))
}

// liveStreamNumber 是某条线路在底栏「线路 n/N」里显示的位置号，从 1 开始。
func (a *app) liveStreamNumber(index, stream int) int {
	order := a.liveStreamOrder(index)
	for position, candidate := range order {
		if candidate == stream {
			return position + 1
		}
	}
	return stream + 1
}
