package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"zhangping/internal/catalog"
	"zhangping/internal/library"
	"zhangping/internal/source"
)

// A search card can only state a picture size it has seen. vod_remarks usually
// carries the episode count instead ("更新至31集"), and the sites that do write
// "1080P" there are the exception, so the cards probe the stream itself once per
// title: detail → first episode → playlist → (master RESOLUTION | first TS
// segment's SPS). Two requests, a few hundred kilobytes at most, cached on disk
// so the next search is instant.

const (
	qualityStoreLimit = 2000
	// 普通站点详情+首分片实测 0.3–2 秒，15 秒够用；给死链留 60 秒会把后面
	// 真正有 4K 的站点堵在队列里（三线并行也扛不住）。
	qualityProbeTimeout = 15 * time.Second
	// 慢站（30 秒才回话的点播站，实测魔都资源 detail 2–30 s）单独放宽到 90 秒：
	// TLS 握手偶发超时，重试几次才抓得住一次能用的回答。
	qualityProbeSlowTimeout = 90 * time.Second
	qualityPlaylistMax      = 1 << 20
	qualitySegmentMax       = 192 << 10
	// qualitySegmentDeepMax 是首段 192 KB 里没找到 SPS 时的加读上限：
	// 直播分片可能从 GOP 中间开始，下一个关键帧的 SPS 常在 1～2 MB 处。
	qualitySegmentDeepMax = 3 << 20
	qualityWorkers          = 3
	maxQualitySources       = 8
	qualityTopLabel         = "4K"
)

// qualityEntry is one title's measured picture, and when it was measured.
type qualityEntry struct {
	Label  string    `json:"label"`
	Width  int       `json:"w,omitempty"`
	Height int       `json:"h,omitempty"`
	At     time.Time `json:"at"`
}

// qualityKey identifies one site's copy of a title. A title carried by two
// sites can genuinely differ in resolution, so the site is part of the key.
func qualityKey(item library.Item) string {
	return qualitySiteID(item) + "|" + string(item.Video.ID)
}

// qualitySiteID is a site's identity in the cache. A site added by hand may not
// have a config behind it yet, so fall back to the site's own key and API.
func qualitySiteID(item library.Item) string {
	if site := entryKey(item.Entry); site != "" {
		return site
	}
	return item.Entry.Site.Key + "@" + item.Entry.Site.API
}

// qualityStore keeps measured picture sizes. It holds no media address: the key
// is a site plus a video id, and the value is a label and a size.
type qualityStore struct {
	mu       sync.Mutex
	entries  map[string]qualityEntry
	siteRank map[string]int
	path     string
}

// qualitySiteKey drops the title id from a cache key, leaving the site identity:
// keys are "站点身份|片源 id".
func qualitySiteKey(key string) string {
	if i := strings.LastIndex(key, "|"); i > 0 {
		return key[:i]
	}
	return key
}

// rankSite records how good a picture a site has been seen serving. A site that
// once handed out a 4K master is asked first for every new title, whatever its
// response time. Callers hold s.mu.
func (s *qualityStore) rankSite(key, label string) {
	rank := qualityRankForLabel(label)
	if rank <= 0 {
		return
	}
	if s.siteRank == nil {
		s.siteRank = map[string]int{}
	}
	if site := qualitySiteKey(key); rank > s.siteRank[site] {
		s.siteRank[site] = rank
	}
}

// siteBest is the best picture rank this site was seen serving, 0 if none.
func (s *qualityStore) siteBest(item library.Item) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.siteRank[qualitySiteID(item)]
}

func (s *qualityStore) get(key string) (qualityEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entries[key]
	if !ok || e.Label == "" {
		return qualityEntry{}, false
	}
	return e, true
}

// put stores a measurement and persists the store. Writes are synchronous and
// tiny; a failed write keeps the memory value so the card still shows it.
func (s *qualityStore) put(key string, e qualityEntry) {
	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]qualityEntry{}
	}
	if len(s.entries) >= qualityStoreLimit {
		oldest, at := "", time.Time{}
		for k, v := range s.entries {
			if at.IsZero() || v.At.Before(at) {
				oldest, at = k, v.At
			}
		}
		delete(s.entries, oldest)
	}
	s.entries[key] = e
	s.rankSite(key, e.Label)
	path := s.path
	snapshot := make(map[string]qualityEntry, len(s.entries))
	for k, v := range s.entries {
		snapshot[k] = v
	}
	s.mu.Unlock()
	if path != "" {
		_ = writeJSONFile(path, snapshot)
	}
}

func readQuality(path string) (map[string]qualityEntry, error) {
	return readJSONFile[map[string]qualityEntry](path, "读取画质记录")
}

func (a *app) restoreQuality() {
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	store := &a.quality
	store.path = filepath.Join(filepath.Dir(sourcePath), "quality-cache.json")
	entries, err := readQuality(store.path)
	if err != nil {
		return
	}
	// 分类口径改过（比如竖屏长画幅不再算 4K）就按记录的宽高重算，老缓存跟着更新。
	for key, e := range entries {
		if e.Width > 0 && e.Height > 0 {
			e.Label = qualityLabelForSize(e.Width, e.Height)
			entries[key] = e
		}
	}
	store.mu.Lock()
	store.entries = entries
	store.siteRank = map[string]int{}
	for key, e := range entries {
		store.rankSite(key, e.Label)
	}
	store.mu.Unlock()
}

// qualityProbeJob is one title waiting to be measured.
type qualityProbeJob struct {
	key   string
	items []library.Item
}

// qualityProbeState is the probe queue: at most one job per title, a bounded
// queue, and two workers so a search page neither floods the network nor stalls.
type qualityProbeState struct {
	mu   sync.Mutex
	seen map[string]bool
	jobs chan qualityProbeJob
	once sync.Once
}

// groupQualitySettled reports whether a group's picture can stop being asked
// about: either it already reached the top tier, or every source in the group
// has been measured. A group sitting at 1080P with an unmeasured source is not
// settled — 4K sometimes lives in exactly one of them (实测魔都资源 3840×2024),
// and the first version stopped at the group's first card, so that 4K never came.
func (a *app) groupQualitySettled(items []library.Item) bool {
	for _, item := range items {
		entry, ok := a.quality.get(qualityKey(item))
		if !ok {
			return false
		}
		if entry.Label == qualityTopLabel {
			return true
		}
	}
	return true
}

// ensureTitleQuality queues a probe for one search result if its picture is not
// known yet. The card calls this while it is drawn, so only cards the viewer
// actually reached ask for a probe.
func (a *app) ensureTitleQuality(items []library.Item) {
	if a.closed || len(items) == 0 || items[0].Video.ID == "" {
		return
	}
	// 先做一次便宜的判定：这一组都量过了就不再排版、不再排队。
	if a.groupQualitySettled(items) {
		return
	}
	// 先排版再取前八家：一个分组动辄十几家来源，截断在前会把历史上给过 4K 的
	// 慢站（实测魔都资源 3840×2024）直接砍掉，卡面永远只剩 1080P。
	// 排在前面的优先是历史上给过高画质的站点，量到 4K 立刻停手。
	items = a.qualityProbeOrder(items)
	if len(items) > maxQualitySources {
		// 慢站（30 秒才回话的点播站，唯一给 4K 的那家正是这种）排在最后，
		// 一刀切掉就永远证明不了自己：最多让出一半名额给它。
		var slow []library.Item
		for _, tail := range items[maxQualitySources:] {
			if len(slow) >= maxQualitySources/2 {
				break
			}
			if a.slowSites.isSlow(tail.Entry.Key()) {
				slow = append(slow, tail)
			}
		}
		kept := slices.Clone(items[:maxQualitySources-len(slow)])
		items = append(kept, slow...)
	}
	if a.groupQualitySettled(items) {
		return
	}
	key := qualityKey(items[0])
	// 来源集合也进幂等键：同一个片名后面又冒出没量过的来源（比如慢站终于
	// 进了结果页），这一组就该再问一次，而不是被第一次的记号挡住。
	sources := make([]string, len(items))
	for i, item := range items {
		sources[i] = item.Entry.Key()
	}
	sort.Strings(sources)
	key += "\x00" + strings.Join(sources, "\x00")
	st := &a.qualityProbe
	st.once.Do(func() {
		st.mu.Lock()
		st.seen = map[string]bool{}
		st.jobs = make(chan qualityProbeJob, 64)
		st.mu.Unlock()
		a.startQualityWorkers()
	})
	st.mu.Lock()
	if st.seen[key] {
		st.mu.Unlock()
		return
	}
	st.seen[key] = true
	jobs := st.jobs
	st.mu.Unlock()
	select {
	case jobs <- qualityProbeJob{key: key, items: items}:
	default:
		// Queue is full: drop the mark so a later frame can ask again.
		st.mu.Lock()
		delete(st.seen, key)
		st.mu.Unlock()
	}
}

// startQualityWorkers runs the probe queue beside the UI. Results are applied on
// the UI thread, which also repaints the cards that were waiting.
// qualityItemCurrent reports whether an item still belongs to the app's current
// source configuration. A config refresh replaces the document pointers, so a
// queued probe for an old or removed site must not hit the network.
func (a *app) qualityItemCurrent(item library.Item) bool {
	if item.Entry.Config == nil {
		return true
	}
	for _, document := range a.library.reachableDocuments(nil) {
		for _, site := range document.doc.Sites {
			entry := library.Entry{Config: document.doc, Site: site, Line: document.line}
			if entry.Key() == item.Entry.Key() {
				return true
			}
		}
	}
	return false
}

func (a *app) startQualityWorkers() {
	jobs := a.qualityProbe.jobs
	dispatch := a.dispatch
	run := func() {
		for job := range jobs {
			// 一家一家量、量到就记下来：同一部片不同站点画质可以差好几档
			// （实测《银河护卫队3》魔都 3840×2024，别家 1920×1080），
			// 卡片最后取的是这一组里的最高档。
			for _, item := range job.items {
				if a.closed {
					break
				}
				// 配置刷新后，队列里可能还压着已被移除/改址的旧来源：它们
				// 已经不在当前片源里了，再探测只会白打请求。
				if !a.qualityItemCurrent(item) {
					continue
				}
				// 已经量过的来源不用再问，新来源才值得花一次网络往返。
				if entry, ok := a.quality.get(qualityKey(item)); ok {
					if entry.Label == qualityTopLabel {
						break
					}
					continue
				}
				entry, ok := a.probeTitleQuality(item)
				if !ok {
					continue
				}
				item, entry := item, entry
				apply := func() {
					key := qualityKey(item)
					if a.closed {
						return
					}
					if _, ok := a.quality.get(key); ok {
						return
					}
					a.quality.put(key, entry)
				}
				if dispatch == nil {
					apply()
				} else {
					dispatch(apply)
				}
				// 已经到顶了，再量也不会有更高的档。
				if entry.Label == qualityTopLabel {
					break
				}
			}
		}
	}
	for range qualityWorkers {
		go run()
	}
}

// qualityProbeOrder sorts a group's sources so the ones worth asking come first:
// a site already seen serving a better picture than the rest goes ahead of a fast
// site that only ever gives 720P, and inside that, the faster site wins. Sites
// never measured keep their search order at the back.
func (a *app) qualityProbeOrder(items []library.Item) []library.Item {
	if len(items) < 2 {
		return items
	}
	ranked := make([]library.Item, len(items))
	copy(ranked, items)
	sort.SliceStable(ranked, func(i, j int) bool {
		ri, rj := a.quality.siteBest(ranked[i]), a.quality.siteBest(ranked[j])
		if ri != rj {
			return ri > rj
		}
		di, iok := a.latency.get(ranked[i].Entry.Key())
		dj, jok := a.latency.get(ranked[j].Entry.Key())
		if iok != jok {
			return iok
		}
		if !iok {
			return false
		}
		return di < dj
	})
	return ranked
}

// probeTitleQuality measures one title: its own site's detail, its first
// playable episode, and the stream behind it. Every step is best effort — a site
// that needs a web page resolved before it will play is skipped rather than
// guessed at.
func (a *app) probeTitleQuality(item library.Item) (qualityEntry, bool) {
	if a.closed {
		return qualityEntry{}, false
	}
	budget := qualityProbeTimeout
	slow := a.slowSites.isSlow(item.Entry.Key())
	if slow {
		budget = qualityProbeSlowTimeout
	}
	client := &http.Client{Timeout: budget}
	// 探测不挂在某一次搜索的 scope 上：新搜索会取消旧的 library ctx，慢站点
	// （魔都要 3–20 秒才回）就会被打断。自己带超时，跟着进程走。
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	release, err := source.AcquireBackground(ctx)
	if err != nil {
		return qualityEntry{}, false
	}
	defer release()
	session, err := source.OpenContent(ctx, item.Entry.Site, strings.TrimSpace(a.browser.assets))
	if err != nil {
		return qualityEntry{}, false
	}
	defer session.Close()
	// 详情接口偶发 TLS 握手超时/连接被重置（实测魔都资源一次 10 秒握手超时、
	// 一次 14–19 秒才收完正文），一次失败不代表这站点没有片源。慢站多试几次，
	// 每次都还能吃剩下的预算；快站只补问一次，免得死站占着队列。
	attempts := 2
	if slow {
		attempts = 4
	}
	var detail catalog.Detail
	for attempt := 0; attempt < attempts; attempt++ {
		if detail, err = session.Detail(ctx, string(item.Video.ID)); err == nil {
			break
		}
		if ctx.Err() != nil {
			return qualityEntry{}, false
		}
		select {
		case <-ctx.Done():
			return qualityEntry{}, false
		case <-time.After(400 * time.Millisecond):
		}
	}
	if err != nil {
		return qualityEntry{}, false
	}
	// The first line and its first episode answer for the title; a line that
	// fails to play falls through to the next one.
	for i, src := range detail.Sources {
		if i >= 3 || ctx.Err() != nil {
			break
		}
		for j, ep := range src.Episodes {
			if j >= 2 {
				break
			}
			playback, err := session.Play(ctx, string(item.Video.ID), ep)
			if err != nil {
				continue
			}
			if label, w, h, ok := readPlaybackQuality(ctx, client, playback); ok {
				return qualityEntry{Label: label, Width: w, Height: h, At: time.Now()}, true
			}
		}
	}
	return qualityEntry{}, false
}

// readPlaybackQuality reads a picture size out of what a site returned for one
// episode: a quality label the site already names, a master playlist's
// RESOLUTION, or the SPS in the first segment of a plain HLS playlist.
func readPlaybackQuality(ctx context.Context, client *http.Client, pb catalog.Playback) (string, int, int, bool) {
	// 播放器线路自己标了画质，直接用它给的词。
	for _, st := range pb.Streams {
		if label := normaliseQualityLabel(st.Quality); label != "" {
			return label, 0, 0, true
		}
	}
	// 需要网页二次解析的源，Playback 里还是网页地址；但线路里若已有可播的 HLS
	// 直链，那条链就是真片源，能量。
	if !pb.Parse && !pb.JX {
		for _, st := range pb.Streams {
			if !st.IsHLS {
				continue
			}
			if w, h, ok := probeMediaSize(ctx, client, st.URL); ok {
				return qualityLabelForSize(w, h), w, h, true
			}
		}
	}
	mediaURL := strings.TrimSpace(pb.PlayURL)
	if mediaURL == "" && !pb.Parse && !pb.JX {
		mediaURL = strings.TrimSpace(pb.URL)
	}
	if mediaURL == "" || !looksLikeHLS(mediaURL, pb.Streams) {
		return "", 0, 0, false
	}
	if w, h, ok := probeMediaSize(ctx, client, mediaURL); ok {
		return qualityLabelForSize(w, h), w, h, true
	}
	return "", 0, 0, false
}

// probeMediaSize reads a real picture size out of one playlist address.
func probeMediaSize(ctx context.Context, client *http.Client, mediaURL string) (int, int, bool) {
	playlist, final, err := fetchPlaylistFinal(ctx, client, mediaURL, qualityPlaylistMax)
	if err != nil {
		return 0, 0, false
	}
	return probeListedSize(ctx, client, string(playlist), final, 0)
}

// probeListedSize 量一个播放列表的画质。主列表写了 RESOLUTION 就直接用；
// 咪咕那种「单码率主列表」只有 BANDWIDTH、没有 RESOLUTION，得往里走一层，
// 量真正的媒体列表里的分片，否则这些台永远显示不出画质。
func probeListedSize(ctx context.Context, client *http.Client, playlist, playlistURL string, depth int) (int, int, bool) {
	if w, h, ok := hlsMasterResolution(playlist); ok {
		return w, h, true
	}
	if strings.Contains(playlist, "#EXT-X-STREAM-INF") {
		if depth < 2 {
			if variant := hlsFirstVariant(playlist, playlistURL); variant != "" && variant != playlistURL {
				if sub, subFinal, err := fetchPlaylistFinal(ctx, client, variant, qualityPlaylistMax); err == nil {
					return probeListedSize(ctx, client, string(sub), subFinal, depth+1)
				}
			}
		}
		return 0, 0, false
	}
	// 单码率播放列表：只能量分片本身——首个 TS 分片的 SPS，或 fMP4 的初始化段。
	return probeSegmentSize(ctx, client, playlist, playlistURL)
}

// probeSegmentSize reads the picture size from the media behind a playlist.
func probeSegmentSize(ctx context.Context, client *http.Client, playlist, playlistURL string) (int, int, bool) {
	if initURL := hlsInitSegment(playlist, playlistURL); initURL != "" {
		if data, err := fetchLimited(ctx, client, initURL, 256<<10); err == nil {
			if w, h, ok := mp4TrackSize(data); ok {
				return w, h, true
			}
		}
	}
	segment := hlsFirstSegment(playlist, playlistURL)
	if segment == "" {
		return 0, 0, false
	}
	if w, h, ok := segmentPictureSize(ctx, client, segment); ok {
		return w, h, true
	}
	// 有牌照的 IPTV 回源把已经过期的分片还挂在列表开头（排在
	// #EXT-X-MEDIA-SEQUENCE 之前），首个分片取回来是 404；退到列表最后
	// 一条（最新分片）再量，不然这类 1080P 线路会被当成「量不出画质」。
	if last := hlsLastSegment(playlist, playlistURL); last != "" && last != segment {
		return segmentPictureSize(ctx, client, last)
	}
	return 0, 0, false
}

// segmentPictureSize fetches one media segment and reads its picture size out
// of the SPS in the MPEG-TS payload.
func segmentPictureSize(ctx context.Context, client *http.Client, segment string) (int, int, bool) {
	if w, h, ok := segmentSPS(ctx, client, segment, qualitySegmentMax); ok {
		return w, h, true
	}
	// 直播分片若从 GOP 中间截起，SPS 要到下一个关键帧才出现（实测有到 1～2 MB
	// 之后的），只读头 192 KB 会把这类 1080P 线路误判成「量不出画质」。
	return segmentSPS(ctx, client, segment, qualitySegmentDeepMax)
}

func segmentSPS(ctx context.Context, client *http.Client, segment string, limit int64) (int, int, bool) {
	data, err := fetchLimited(ctx, client, segment, limit)
	if err != nil || len(data) < 4096 {
		return 0, 0, false
	}
	return tsSPS(data)
}

// hlsInitSegment returns the #EXT-X-MAP address of an fMP4 playlist.
func hlsInitSegment(playlist, playlistURL string) string {
	for _, line := range strings.Split(playlist, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#EXT-X-MAP:") {
			continue
		}
		rest := strings.TrimPrefix(line, "#EXT-X-MAP:")
		for _, attr := range strings.Split(rest, ",") {
			attr = strings.TrimSpace(attr)
			if !strings.HasPrefix(attr, "URI=") {
				continue
			}
			value := strings.Trim(strings.TrimPrefix(attr, "URI="), `"`)
			return resolveURL(playlistURL, value)
		}
	}
	return ""
}

// mp4TrackSize reads width and height from the first avc1/hvc1 sample entry,
// which is where an fMP4 init segment states its picture size.
func mp4TrackSize(data []byte) (int, int, bool) {
	for _, tag := range [][]byte{[]byte("avc1"), []byte("hvc1"), []byte("hev1"), []byte("av01")} {
		idx := indexBytes(data, tag)
		if idx < 0 || idx+4+28 > len(data) {
			// The box type sits in the box header: payload starts 4 bytes after
			// the type. Width and height are 24 and 26 bytes into the payload.
			continue
		}
		payload := idx + 4
		w := int(data[payload+24])<<8 | int(data[payload+25])
		h := int(data[payload+26])<<8 | int(data[payload+27])
		if w >= 64 && h >= 64 && w <= 8192 && h <= 8192 {
			return w, h, true
		}
	}
	return 0, 0, false
}

func indexBytes(haystack, needle []byte) int {
	if len(needle) == 0 || len(haystack) < len(needle) {
		return -1
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		match := true
		for j := range needle {
			if haystack[i+j] != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}

// looksLikeHLS reports whether a media address or its stream metadata says HLS.
func looksLikeHLS(mediaURL string, streams []catalog.Stream) bool {
	lower := strings.ToLower(mediaURL)
	if strings.Contains(lower, ".m3u8") {
		return true
	}
	for _, st := range streams {
		if st.IsHLS {
			return true
		}
	}
	return false
}

// normaliseQualityLabel maps a label a site already uses onto the card's own
// vocabulary. A site's own word for it beats probing.
func normaliseQualityLabel(q string) string {
	s := strings.ToUpper(strings.TrimSpace(q))
	switch {
	case s == "":
		return ""
	case strings.Contains(s, "4K") || strings.Contains(s, "2160") || strings.Contains(s, "超清"):
		return "4K"
	case strings.Contains(s, "1080") || strings.Contains(s, "蓝光") || strings.Contains(s, "高清"):
		return "1080P"
	case strings.Contains(s, "720"):
		return "720P"
	case strings.Contains(s, "480"):
		return "480P"
	case strings.Contains(s, "360"):
		return "360P"
	}
	return ""
}

// qualityRankForLabel orders measured labels the way the card's dot needs.
func qualityRankForLabel(label string) int {
	switch label {
	case "4K":
		return 6
	case "1080P":
		return 5
	case "720P":
		return 4
	case "480P":
		return 3
	case "360P":
		return 2
	}
	return 0
}

// fetchLimited GETs at most limit bytes. The Range header keeps a probe to a
// single segment's head; a server that ignores it is still cut off by the
// reader, so a slow host cannot stream a whole file through us.
func fetchLimited(ctx context.Context, client *http.Client, mediaURL string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", limit-1))
	req.Header.Set("User-Agent", qualityUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}

const qualityUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36"

// fetchPlaylist 读一个播放列表，顺便带回落地的地址：mg.cttv.vip 这类中转
// 会 302 到咪咕官方 CDN，里面写的是相对路径，必须按跳转后的地址解析。
func fetchPlaylistFinal(ctx context.Context, client *http.Client, mediaURL string, limit int64) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", limit-1))
	req.Header.Set("User-Agent", qualityUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, "", fmt.Errorf("http %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, "", err
	}
	final := mediaURL
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	return body, final, nil
}

// resolveURL joins a possibly relative address against its playlist.
func resolveURL(base, ref string) string {
	if ref == "" {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil {
		return ref
	}
	refURL, err := url.Parse(ref)
	if err != nil {
		return ref
	}
	return u.ResolveReference(refURL).String()
}
