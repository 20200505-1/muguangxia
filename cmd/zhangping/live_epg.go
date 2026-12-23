package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"zhangping/internal/iptv"
	"github.com/egoist/mygo/ui"
)

const liveGroupFavorites = "\x00favorites"

type liveLastChannel struct {
	SourceName  string    `json:"source_name,omitempty"`
	SourceURL   string    `json:"source_url,omitempty"`
	ChannelName string    `json:"channel_name"`
	Group       string    `json:"group,omitempty"`
	Logo        string    `json:"logo,omitempty"`
	StreamIndex int       `json:"stream_index,omitempty"`
	Updated     time.Time `json:"updated"`
}

type livePersistedState struct {
	Favorites []string         `json:"favorites,omitempty"`
	Last      *liveLastChannel `json:"last,omitempty"`
}

type liveStateStore struct {
	path      string
	favorites []string
	favSet    map[string]int // key -> order index for stable pinned sorting
	version   uint64
	last      *liveLastChannel
}

func liveFavoriteKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func (s *liveStateStore) rebuildIndex() {
	if len(s.favorites) == 0 {
		s.favSet = nil
		return
	}
	s.favSet = make(map[string]int, len(s.favorites))
	clean := s.favorites[:0]
	for _, raw := range s.favorites {
		k := liveFavoriteKey(raw)
		if k == "" {
			continue
		}
		if _, dup := s.favSet[k]; dup {
			continue
		}
		s.favSet[k] = len(clean)
		clean = append(clean, k)
	}
	s.favorites = clean
}

func (s *liveStateStore) isFavorite(name string) bool {
	if len(s.favSet) == 0 {
		return false
	}
	_, ok := s.favSet[liveFavoriteKey(name)]
	return ok
}

func (s *liveStateStore) favoriteRank(name string) (int, bool) {
	if len(s.favSet) == 0 {
		return 0, false
	}
	rank, ok := s.favSet[liveFavoriteKey(name)]
	return rank, ok
}

func (s *liveStateStore) toggleFavorite(name string) bool {
	k := liveFavoriteKey(name)
	if k == "" {
		return false
	}
	s.version++
	if _, exists := s.favSet[k]; exists {
		s.favorites = slices.DeleteFunc(s.favorites, func(v string) bool { return liveFavoriteKey(v) == k })
		s.rebuildIndex()
		return false
	}
	s.favorites = append([]string{k}, s.favorites...)
	s.rebuildIndex()
	return true
}

func readLiveState(path string) (livePersistedState, error) {
	return readJSONFile[livePersistedState](path, "读取直播收藏与历史")
}

func (a *app) restoreLiveState() {
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	path := filepath.Join(filepath.Dir(sourcePath), "live_state.json")
	a.live.state.path = path
	st, err := readLiveState(path)
	if err != nil {
		a.status = err.Error()
		return
	}
	a.live.state.favorites = st.Favorites
	a.live.state.last = st.Last
	a.live.state.rebuildIndex()
	a.live.state.version++
}

func (a *app) saveLiveState() {
	s := &a.live.state
	if s.path == "" {
		return
	}
	payload := livePersistedState{
		Favorites: s.favorites,
		Last:      s.last,
	}
	if err := writeJSONFile(s.path, payload); err != nil {
		a.status = "保存直播状态失败：" + err.Error()
	}
}

func (a *app) toggleLiveChannelFavorite(ch iptv.Channel) {
	added := a.live.state.toggleFavorite(ch.Name)
	a.saveLiveState()
	if added {
		a.setNotice("已收藏并置顶频道：" + ch.Name)
		if a.playingLive {
			a.showPlayerOSD("已收藏频道")
		}
	} else {
		if len(a.live.state.favorites) == 0 && a.live.group == liveGroupFavorites {
			a.live.group = ""
			a.live.resetLists = true
		}
		a.setNotice("已取消收藏：" + ch.Name)
		if a.playingLive {
			a.showPlayerOSD("已取消收藏")
		}
	}
}

func (a *app) recordLastLiveChannel(index, streamIndex int) {
	if index < 0 || index >= len(a.live.channels) {
		return
	}
	ch := a.live.channels[index]
	var srcName, srcURL string
	if a.live.selectedSource >= 0 && a.live.selectedSource < len(a.live.sources) {
		srcName = a.live.sources[a.live.selectedSource].Name
		srcURL = a.live.sources[a.live.selectedSource].URL
	}
	a.live.state.last = &liveLastChannel{
		SourceName:  srcName,
		SourceURL:   srcURL,
		ChannelName: ch.Name,
		Group:       liveDisplayGroupOf(ch),
		Logo:        ch.Logo,
		StreamIndex: streamIndex,
		Updated:     a.liveNow(),
	}
	a.saveLiveState()
}

func (a *app) findLiveChannelByName(name string) int {
	key := liveFavoriteKey(name)
	if key == "" {
		return -1
	}
	for i, ch := range a.live.channels {
		if liveFavoriteKey(ch.Name) == key {
			return i
		}
	}
	return -1
}

func liveSourceMatches(src iptv.Source, last *liveLastChannel) bool {
	if last == nil {
		return false
	}
	if last.SourceURL != "" {
		return src.URL == last.SourceURL
	}
	return src.URL == "" && last.SourceName != "" && src.Name == last.SourceName
}

// lastLiveChannelTarget returns either an already loaded channel or a source
// to load first. Only older records without a source can match by name alone.
func (a *app) lastLiveChannelTarget(last *liveLastChannel) (source, channel int) {
	if last == nil || strings.TrimSpace(last.ChannelName) == "" {
		return -1, -1
	}
	if last.SourceURL == "" && last.SourceName == "" {
		return -1, a.findLiveChannelByName(last.ChannelName)
	}
	for i, src := range a.live.sources {
		if !liveSourceMatches(src, last) {
			continue
		}
		if i == a.live.selectedSource && len(a.live.channels) > 0 {
			return -1, a.findLiveChannelByName(last.ChannelName)
		}
		return i, -1
	}
	return -1, -1
}

func (a *app) resumeLastLiveChannel() {
	last := a.live.state.last
	if last == nil || strings.TrimSpace(last.ChannelName) == "" {
		return
	}
	play := func(idx int) {
		streamIdx := last.StreamIndex
		if streamIdx < 0 || streamIdx >= len(a.live.channels[idx].Streams) {
			streamIdx = 0
		}
		a.playLiveChannel(idx, streamIdx)
	}
	source, channel := a.lastLiveChannelTarget(last)
	if channel >= 0 {
		play(channel)
		return
	}
	// If the channel lives in another source, load that source and resume on arrival.
	if source >= 0 {
		a.prepareExternalPlayback()
		playGen := a.jobGen(jobPlay)
		a.loadLiveSourceThen(source, func() {
			if playGen != a.jobGen(jobPlay) {
				return
			}
			idx := a.findLiveChannelByName(last.ChannelName)
			if idx < 0 {
				a.setNotice("该直播源中已找不到频道：" + last.ChannelName)
				return
			}
			play(idx)
		})
		return
	}
	a.setNotice("当前直播源中未找到上次观看的频道：" + last.ChannelName)
}

// --- Channel Logo Rendering ---

func channelMonogram(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return "TV"
	}
	// 「卡塔尔 · 半岛电视台」这种带国名前缀的台名，方块里要写台自己的名字
	// （半岛），写「卡塔」只是把国名截一半，看不出是哪家台。
	if _, station, ok := strings.Cut(s, "·"); ok {
		if tail := strings.TrimSpace(station); tail != "" {
			s = tail
		}
	}
	// Keep short ASCII prefixes like "CCTV", "BTV", or first 2 CJK runes.
	var ascii []byte
	for i := 0; i < len(s) && len(ascii) < 4; i++ {
		ch := s[i]
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') {
			ascii = append(ascii, ch)
		} else if len(ascii) > 0 {
			break
		} else {
			break
		}
	}
	if len(ascii) >= 2 {
		return strings.ToUpper(string(ascii))
	}
	var b strings.Builder
	count := 0
	for len(s) > 0 && count < 2 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == ' ' || r == '-' || r == '_' {
			continue
		}
		b.WriteRune(r)
		count++
	}
	if b.Len() == 0 {
		return "TV"
	}
	return b.String()
}

func (a *app) renderChannelLogo(c *ui.Context, ch iptv.Channel, w, h float32) {
	fg := ui.RGBA(240, 244, 255, 0.85)
	// 优先用随程序发的本地台标（已裁掉透明边，内容顶满边界），
	// 其次源里的 tvg-logo。
	var src ui.ImageSource
	if bmp := a.channelLogoBitmap(channelLogoFile(ch.Name)); bmp != nil {
		src = bmp
	} else if logo := strings.TrimSpace(ch.Logo); logo != "" {
		src = a.poster(c, logo)
	}
	if src != nil {
		// 有图就不垫底板：台标图本身是透明的横条，套个方块底会在
		// 卡片上多出一层壳。
		box := ui.Box(c).Size(w, h).Center()
		box.Children(func() {
			ui.Image(c, src).Fill().Fit(ui.Contain)
		})
		return
	}
	// 拿不到图的频道只剩两个字的缩写，给一块极淡的圆角底垫着，
	// 否则它会孤零零浮在卡片上。字号按槽宽放大：76×44 的槽放 17 号，
	// 两个字刚好撑起这块面积，不显得空。
	fontSize := float32(17)
	if w < 40 {
		fontSize = 10
	}
	tile := ui.Box(c).Size(w, h).Radius(8).Background(ui.RGBA(255, 255, 255, 0.05)).Center()
	tile.Children(func() {
		ui.Text(c, channelMonogram(ch.Name)).FontSize(fontSize).Bold().TextColor(fg).SingleLine()
	})
}

// --- EPG & Catchup ---

// isLiveStream reports whether playback is a real-time live broadcast
// rather than a seekable catchup replay or on-demand video.
func (a *app) isLiveStream() bool {
	if a.playingLive {
		return a.live.catchupProgram == nil
	}
	return a.playingDirectLive
}

func (a *app) liveNow() time.Time {
	if a.live.nowFn != nil {
		return a.live.nowFn()
	}
	return time.Now()
}

func (a *app) activeEPGURL() string {
	if a.live.epgURL != "" {
		return a.live.epgURL
	}
	if a.live.selectedSource >= 0 && a.live.selectedSource < len(a.live.sources) {
		return strings.TrimSpace(a.live.sources[a.live.selectedSource].EPG)
	}
	return ""
}

// cctvEPGTTL is how long a fetched official CCTV guide stays fresh before the
// next live view asks for a new one.
const cctvEPGTTL = 20 * time.Minute

// webEPGTTL is how long the public satellite guide stays fresh. Its source
// publishes once a day, so refreshing often only costs requests.
const webEPGTTL = 2 * time.Hour

// ensureCCTVEPG loads the official 直播大全 program guide (api.cntv.cn) for the
// CCTV channels of the current playlist. It works even when the playlist itself
// carries no EPG address, which is the normal case for local .m3u files.
func (a *app) ensureCCTVEPG() {
	if len(a.live.channels) == 0 {
		return
	}
	now := a.liveNow()
	day := now.Local().Format("2006-01-02")
	if a.live.cctvEPG != nil && a.live.cctvEPGDay == day && now.Sub(a.live.cctvEPGAt) < cctvEPGTTL {
		return
	}
	// One attempt per minute at most, so a failed fetch does not retry on every
	// repaint of the program panel.
	if !a.live.cctvEPGTryAt.IsZero() && now.Sub(a.live.cctvEPGTryAt) < time.Minute {
		return
	}
	if a.running(jobCCTVEPG) {
		return
	}
	// 请求时间单独记：cctvEPGAt 只在真的拿到节目单时写，否则顶栏那行
	// 「央视节目单 16:42」会在抓取失败时也报一个当下时间，等于骗人。
	a.live.cctvEPGTryAt = now
	channels := a.live.channels
	client := a.live.epgClient
	a.run(jobCCTVEPG, "", func(ctx context.Context) (jobResult, error) {
		guide, err := iptv.FetchCCTVEPG(ctx, client, channels, now)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			a.live.cctvEPG = guide
			a.live.cctvEPGDay = day
			a.live.cctvEPGAt = time.Now()
			a.live.cctvEPGErr = ""
			// The satellite pass needs this guide to know which channels are
			// still uncovered, so it runs once the CCTV answer is in.
			a.ensureWebEPG()
		}}, nil
	}, func(err error) {
		a.live.cctvEPGErr = err.Error()
	})
}

// ensureWebEPG loads the public guide for whatever the CCTV endpoint does not
// cover: satellite channels, plus the CCTV ids it skips (CCTV-14 among them).
func (a *app) ensureWebEPG() {
	if len(a.live.channels) == 0 {
		return
	}
	now := a.liveNow()
	day := now.Local().Format("2006-01-02")
	if a.live.webEPG != nil && a.live.webEPGDay == day && now.Sub(a.live.webEPGAt) < webEPGTTL {
		return
	}
	if !a.live.webEPGTryAt.IsZero() && now.Sub(a.live.webEPGTryAt) < 2*time.Minute {
		return
	}
	if a.running(jobWebEPG) || a.running(jobCCTVEPG) {
		return
	}
	missing := missingGuideChannels(a.live.cctvEPG, a.live.channels)
	if len(missing) == 0 {
		return
	}
	// 同上：只记尝试时间，webEPGAt 留到真正成功再写。
	a.live.webEPGTryAt = now
	client := a.live.epgClient
	a.run(jobWebEPG, "", func(ctx context.Context) (jobResult, error) {
		guide, err := iptv.FetchWebEPG(ctx, client, missing, now)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			a.live.webEPG = guide
			a.live.webEPGDay = day
			a.live.webEPGAt = time.Now()
			a.live.webEPGErr = ""
		}}, nil
	}, func(err error) {
		a.live.webEPGErr = err.Error()
	})
}


// missingGuideChannels picks the channels worth asking the public guide about:
// satellite channels and any CCTV channel the official endpoint skipped. Local
// and other groups are left alone, since that guide does not carry them.
func missingGuideChannels(guide *iptv.EPG, channels []iptv.Channel) []iptv.Channel {
	out := make([]iptv.Channel, 0, 48)
	for _, ch := range channels {
		if guide != nil && guide.Covers(ch) {
			continue
		}
		if iptv.WebEPGChannelName(ch.Name) == "" && iptv.WebEPGChannelName(ch.TVGName) == "" {
			continue
		}
		isSatellite := strings.Contains(ch.Group, "卫视")
		isCCTV := iptv.CCTVEPGChannelID(ch.Name) != "" || iptv.CCTVEPGChannelID(ch.TVGName) != ""
		// Without the CCTV guide there is no way to tell which CCTV channels are
		// actually missing, so leave them to the next pass.
		if !isSatellite && !(isCCTV && guide != nil) {
			continue
		}
		out = append(out, ch)
	}
	return out
}

func (a *app) ensureEPGLoaded() {
	epgURL := a.activeEPGURL()
	if epgURL == "" || iptv.IsTemplateEPG(epgURL) {
		return
	}
	if a.live.xmltvCache != nil && a.live.xmltvCache[epgURL] != nil {
		return
	}
	var headers map[string]string
	if a.live.selectedSource >= 0 && a.live.selectedSource < len(a.live.sources) {
		headers = a.live.sources[a.live.selectedSource].Headers
	}
	client := a.live.epgClient
	a.live.diypLoadingKey = ""
	a.live.epgErr = ""
	a.run(jobEPG, "", func(ctx context.Context) (jobResult, error) {
		epg, err := iptv.FetchXMLTV(ctx, client, epgURL, headers)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if a.live.xmltvCache == nil {
				a.live.xmltvCache = map[string]*iptv.EPG{}
			}
			a.live.xmltvCache[epgURL] = epg
			a.live.epgErr = ""
		}}, nil
	}, func(err error) {
		a.live.epgErr = err.Error()
	})
}

func (a *app) ensureChannelDIYPEPG(ch iptv.Channel) {
	epgURL := a.activeEPGURL()
	if epgURL == "" || !iptv.IsTemplateEPG(epgURL) {
		return
	}
	now := a.liveNow()
	key := diypCacheKey(epgURL, ch, now)
	if a.live.diypCache != nil {
		if _, ok := a.live.diypCache[key]; ok {
			a.live.epgErr = ""
			return
		}
	}
	if a.live.diypLoadingKey == key && a.running(jobEPG) {
		return
	}
	a.live.diypLoadingKey = key
	a.live.epgErr = ""
	var headers map[string]string
	if a.live.selectedSource >= 0 && a.live.selectedSource < len(a.live.sources) {
		headers = a.live.sources[a.live.selectedSource].Headers
	}
	client := a.live.epgClient
	a.run(jobEPG, "", func(ctx context.Context) (jobResult, error) {
		progs, err := iptv.FetchDIYPChannel(ctx, client, epgURL, ch, now, headers)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if a.live.diypLoadingKey == key {
				a.live.diypLoadingKey = ""
			}
			if a.live.diypCache == nil {
				a.live.diypCache = map[string][]iptv.Program{}
			}
			a.live.diypCache[key] = progs
			a.live.epgErr = ""
		}}, nil
	}, func(err error) {
		if a.live.diypLoadingKey == key {
			a.live.diypLoadingKey = ""
		}
		a.live.epgErr = err.Error()
	})
}

func diypCacheKey(epgURL string, ch iptv.Channel, day time.Time) string {
	return epgURL + "\x00" + liveFavoriteKey(ch.Name) + "\x00" + day.Local().Format("2006-01-02")
}

func (a *app) channelEPGPrograms(ch iptv.Channel) []iptv.Program {
	epgURL := a.activeEPGURL()
	now := a.liveNow()
	if progs := a.sourceEPGPrograms(epgURL, ch, now); len(progs) > 0 {
		return progs
	}
	if guide := a.builtinGuide(ch); guide != nil {
		return guide.ProgramsForDay(ch, now)
	}
	return nil
}

// sourceEPGPrograms reads the playlist's own guide: an XMLTV document, or a
// per-channel DIYP/TVBox template.
func (a *app) sourceEPGPrograms(epgURL string, ch iptv.Channel, now time.Time) []iptv.Program {
	if epgURL == "" {
		return nil
	}
	if iptv.IsTemplateEPG(epgURL) {
		if a.live.diypCache != nil {
			return a.live.diypCache[diypCacheKey(epgURL, ch, now)]
		}
		return nil
	}
	if a.live.xmltvCache != nil {
		if guide := a.live.xmltvCache[epgURL]; guide != nil {
			return guide.ProgramsForDay(ch, now)
		}
	}
	return nil
}

func (a *app) channelEPGCurrent(ch iptv.Channel) (current, next *iptv.Program) {
	epgURL := a.activeEPGURL()
	now := a.liveNow()
	if epgURL != "" {
		if iptv.IsTemplateEPG(epgURL) {
			if a.live.diypCache != nil {
				if cur, nxt := iptv.CurrentAndNextPrograms(a.live.diypCache[diypCacheKey(epgURL, ch, now)], now); cur != nil {
					return cur, nxt
				}
			}
		} else if a.live.xmltvCache != nil {
			if guide := a.live.xmltvCache[epgURL]; guide != nil {
				if cur, nxt := guide.CurrentAndNext(ch, now); cur != nil {
					return cur, nxt
				}
			}
		}
	}
	if guide := a.builtinGuide(ch); guide != nil {
		return guide.CurrentAndNext(ch, now)
	}
	return nil, nil
}

// liveProgramTitleOf 返回频道此刻在播的节目名，给搜索框按节目搜索用。
// 没有节目单的时候返回空串，搜索就退化成只匹配台名。
func (a *app) liveProgramTitleOf(ch iptv.Channel) string {
	if cur, _ := a.channelEPGCurrent(ch); cur != nil {
		return cur.Title
	}
	return ""
}

// builtinGuide returns whichever built-in guide covers ch for the current day.
func (a *app) builtinGuide(ch iptv.Channel) *iptv.EPG {
	if guide := a.cctvGuide(); guide != nil && guide.Covers(ch) {
		return guide
	}
	if guide := a.webGuide(); guide != nil && guide.Covers(ch) {
		return guide
	}
	return nil
}

// cctvGuide returns the official CCTV guide when it covers the current day.
func (a *app) cctvGuide() *iptv.EPG {
	if a.live.cctvEPG == nil {
		return nil
	}
	if a.live.cctvEPGDay != a.liveNow().Local().Format("2006-01-02") {
		return nil
	}
	return a.live.cctvEPG
}

// builtinGuideErr reports the last error from either built-in guide source.
func (a *app) builtinGuideErr() string {
	if a.live.cctvEPGErr != "" {
		return a.live.cctvEPGErr
	}
	return a.live.webEPGErr
}

// webGuide returns the public satellite guide when it covers the current day.
func (a *app) webGuide() *iptv.EPG {
	if a.live.webEPG == nil {
		return nil
	}
	if a.live.webEPGDay != a.liveNow().Local().Format("2006-01-02") {
		return nil
	}
	return a.live.webEPG
}

func (a *app) playCatchupProgram(channelIndex, streamIndex int, prog iptv.Program) bool {
	if channelIndex < 0 || channelIndex >= len(a.live.channels) {
		return false
	}
	ch := a.live.channels[channelIndex]
	if streamIndex < 0 || streamIndex >= len(ch.Streams) {
		streamIndex = 0
	}
	replayURL, ok := iptv.CatchupURL(ch, streamIndex, prog, a.liveNow())
	if !ok {
		a.setNotice("该频道暂不支持回看或节目已超出回看天数")
		return false
	}
	a.prepareExternalPlayback()
	a.cancelJob(jobLive)
	headers := ch.Streams[streamIndex].Headers
	started := time.Now()
	var opened bool
	lower := strings.ToLower(replayURL)
	if (strings.HasPrefix(lower, "rtsp://") || strings.HasPrefix(lower, "rtmp://")) && (mpvBackendSupported() || a.openMPV != nil) {
		opened = a.playDirectMPVURL(replayURL, headers)
	} else {
		opened = a.playURL(replayURL, headers)
	}
	if !opened {
		return false
	}
	a.playingLive = true
	a.live.playingChannel, a.live.playingStream = channelIndex, streamIndex
	a.live.started = started
	cp := prog
	a.live.catchupProgram = &cp
	a.syncNowPlaying()
	a.showPlayerOSD("开始回看：" + prog.Title)
	return true
}

// panelChannelEPG renders the current channel's daily program schedule and
// clickable catchup replay buttons for past broadcasts.
func (a *app) panelChannelEPG(c *ui.Context, pad float32) {
	live := &a.live
	if live.playingChannel < 0 || live.playingChannel >= len(live.channels) {
		return
	}
	ch := live.channels[live.playingChannel]
	epgURL := a.activeEPGURL()
	progs := a.channelEPGPrograms(ch)
	if len(progs) == 0 && epgURL == "" {
		ui.Box(c).FillWidth().Padding(0, pad).Children(func() {
			if a.running(jobCCTVEPG) || a.running(jobWebEPG) {
				ui.Text(c, "正在加载节目单…").FontSize(13).TextColor(ui.RGBA(248, 249, 255, 0.75))
			} else if msg := a.builtinGuideErr(); live.cctvEPG == nil && live.webEPG == nil && msg != "" {
				ui.Text(c, "节目单加载失败："+msg).FontSize(12).TextColor(ui.RGB(255, 166, 130))
			} else {
				ui.Text(c, "该频道暂无今日节目单。").FontSize(13).TextColor(ui.RGBA(248, 249, 255, 0.72))
			}
		})
		return
	}
	if len(progs) == 0 {
		ui.Box(c).FillWidth().Padding(0, pad).Children(func() {
			switch {
			case a.running(jobEPG) || a.running(jobCCTVEPG) || a.running(jobWebEPG):
				ui.Text(c, "正在加载节目单…").FontSize(13).TextColor(ui.RGBA(248, 249, 255, 0.75))
			case live.epgErr != "":
				ui.Text(c, "节目单加载失败："+live.epgErr).FontSize(12).TextColor(ui.RGB(255, 166, 130))
			default:
				ui.Text(c, "暂无该频道今日节目单").FontSize(13).TextColor(ui.RGBA(248, 249, 255, 0.72))
			}
		})
		return
	}
	now := a.liveNow()
	scrollOuterRight, scrollContentRight := panelScrollInsets(pad)
	ui.Box(c).FillWidth().Grow(1).MinHeight(0).Padding(0, scrollOuterRight, 0, 0).Children(func() {
		ui.Scroll(c).FillWidth().FillHeight().Padding(0, scrollContentRight, 0, pad).Gap(6).ScrollbarStyle(panelScrollbar).KeepScrollbars(true).Children(func() {
			for i, prog := range progs {
				isLive := prog.LiveAt(now)
				isCatchup := live.catchupProgram != nil && live.catchupProgram.Start.Equal(prog.Start) && live.catchupProgram.Title == prog.Title
				canReplay := prog.EndedAt(now) && iptv.SupportsCatchup(ch)
				if canReplay {
					_, canReplay = iptv.CatchupURL(ch, live.playingStream, prog, now)
				}
				bg := ui.RGBA(255, 255, 255, 0.05)
				border := ui.RGBA(255, 255, 255, 0.08)
				if isLive || isCatchup {
					bg = playerCoralSoft
					border = playerCoralBorder
				}
				ui.Row(c.Key(fmt.Sprintf("epg-%d", i))).FillWidth().Padding(8, 10).Gap(8).Radius(11).
					AlignItems(ui.Center).
					Background(bg).Border(1, border).Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Text(c, prog.TimeRange()).FontSize(11).TextColor(playerMutedText).SingleLine()
							if isCatchup {
								ui.Text(c, "回看中").FontSize(10).Bold().TextColor(ui.RGB(255, 198, 130)).SingleLine()
							} else if isLive {
								ui.Text(c, "播出中").FontSize(10).Bold().TextColor(ui.RGB(142, 230, 178)).SingleLine()
							}
						})
						title := ui.Text(c, prog.Title).FontSize(12.5).SingleLine()
						if isLive || isCatchup {
							title.Bold()
						}
					})
					if canReplay {
						if playerPopoverSmallChip(c, "回看", "回看 "+prog.Title, "回看 "+prog.Title).Clicked() {
							a.playCatchupProgram(live.playingChannel, live.playingStream, prog)
						}
					}
				})
			}
		})
	})
}

func (a *app) liveLastResumeBar(c *ui.Context, channel int) {
	if (a.live.group != "" && a.live.group != liveGroupFavorites) || strings.TrimSpace(a.live.query) != "" {
		return
	}
	last := a.live.state.last
	p := paletteFor(c)
	sub := last.Group
	if channel >= 0 {
		if cur, _ := a.channelEPGCurrent(a.live.channels[channel]); cur != nil {
			sub = "正在播出：" + cur.Title
		}
	}
	bar := ui.Row(c).Key("live-last-resume").FillWidth().Margin(0, scrollGutter, 0, 0).Padding(10, 14).Gap(10).AlignItems(ui.Center).
		Transition(transInlineReveal)
	applySurface(bar, p, 11).Children(func() {
		ui.Box(c.Key("live-resume-dot")).Size(7, 7).Radius(4).Background(p.accent).PassThrough()
		ui.Row(c).Grow(1).MinWidth(0).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "上次观看 · "+last.ChannelName).FontSize(13).Bold().TextColor(p.text).SingleLine()
			if sub != "" {
				ui.Text(c, "·  "+sub).FontSize(12.5).TextColor(p.textMuted).SingleLine().Grow(1).MinWidth(0)
			}
		})
		resumeBtn := ui.ButtonBase(c.Key("live-last-resume-btn")).Height(32).Padding(0, 14).Gap(6).Radius(9).
			AlignItems(ui.Center).Cursor(ui.CursorPointer).Label("恢复上次频道")
		bg := p.accent
		if resumeBtn.Hovered() {
			bg = p.accentHover
		}
		resumeBtn.Background(resumeBtn.AnimateColor("lres-bg", bg, animColor))
		applyPressPose(resumeBtn)
		resumeBtn.Children(func() {
			ui.Icon(c, iconPlay).Size(11, 11).TextColor(p.accentText).PassThrough()
			ui.Text(c, "继续观看").FontSize(12.5).Bold().TextColor(p.accentText).SingleLine().PassThrough()
		})
		if resumeBtn.Clicked() {
			a.resumeLastLiveChannel()
		}
	})
}
