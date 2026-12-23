package main

import (
	"context"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// 直播画质只认实测。列表里带「4K」「超高清」的名字有一半是挂名（实测
// 「东方卫视4K」= 1920×1080），所以卡片上的画质标必须来自这条流本身：
// master 播放列表的 RESOLUTION，或首个分片 H.264 SPS 里的宽高。
//
// 分辨率一个频道几季才换一次，缓存给一天；探不通的地址半小时后再问，
// 免得死链每一帧都重新排队。缓存以流地址为键——同一个频道名下的几条
// 线路画质确实可能不同，4K 往往只在其中一条上。

const (
	// liveQualityTTL 是实测画质在卡片上可用的时长。
	liveQualityTTL = 24 * time.Hour
	// liveQualityFailTTL 是「探过但没拿到宽高」的重试间隔。
	liveQualityFailTTL = 30 * time.Minute
	liveQualityLimit   = 4000
	// 三条并发够铺满一屏：一个频道一次往返，卡住的那条不挡住别的卡。
	liveQualityWorkers = 3
	liveQualityTimeout = 12 * time.Second
	// rawTSProbeTimeout 是量裸 MPEG-TS 流（无播放列表）的单路上限：udpxy 转发
	// 起播慢，给到 15 秒，超时就当量不出。
	rawTSProbeTimeout = 15 * time.Second
	liveQualityQueue  = 256
)

// liveQualityEntry 是一路直播流的实测画质。Label 为空表示探过但没量到。
type liveQualityEntry struct {
	Label  string `json:"label,omitempty"`
	Width  int    `json:"w,omitempty"`
	Height int    `json:"h,omitempty"`
	// Ms 是这一路探测拿到首个字节加量出宽高的总耗时，卡片上写成延时。
	Ms int64 `json:"ms,omitempty"`
	// Reach 记「这个地址连通吗」：连得上但量不出画质（mp4、非 HLS 线路）
	// 和连不上要分开——前者不能报成打不开。
	Reach bool      `json:"reach,omitempty"`
	At    time.Time `json:"at"`
}

type liveQualityStore struct {
	mu      sync.Mutex
	entries map[string]liveQualityEntry
	path    string
}

// lookup reports the cached measurement and whether this address has been asked
// already. asked=false 时调用方应当排队探测；asked=true 且 Label 为空说明
// 探过、量不出来，卡片就先不写画质，只画一个红点。
func (s *liveQualityStore) lookup(url string, now time.Time) (liveQualityEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.entries[url]
	if !ok {
		return liveQualityEntry{}, false
	}
	ttl := liveQualityTTL
	if entry.Label == "" {
		ttl = liveQualityFailTTL
	}
	if now.Sub(entry.At) > ttl {
		return liveQualityEntry{}, false
	}
	return entry, true
}

func (s *liveQualityStore) put(url string, entry liveQualityEntry) {
	s.mu.Lock()
	if s.entries == nil {
		s.entries = map[string]liveQualityEntry{}
	}
	if len(s.entries) >= liveQualityLimit {
		oldest, at := "", time.Time{}
		for key, value := range s.entries {
			if at.IsZero() || value.At.Before(at) {
				oldest, at = key, value.At
			}
		}
		if oldest != "" {
			delete(s.entries, oldest)
		}
	}
	s.entries[url] = entry
	path := s.path
	snapshot := make(map[string]liveQualityEntry, len(s.entries))
	for key, value := range s.entries {
		snapshot[key] = value
	}
	s.mu.Unlock()
	if path != "" {
		_ = writeJSONFile(path, snapshot)
	}
}

func readLiveQuality(path string) (map[string]liveQualityEntry, error) {
	return readJSONFile[map[string]liveQualityEntry](path, "读取直播画质记录")
}

func (a *app) restoreLiveQuality() {
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	store := &a.liveQuality
	store.path = filepath.Join(filepath.Dir(sourcePath), "live-quality.json")
	entries, err := readLiveQuality(store.path)
	if err != nil {
		return
	}
	// 分类口径改过（竖屏长画幅不再算 4K）就按记录的宽高重算，老缓存跟着更新。
	for url, entry := range entries {
		if entry.Width > 0 && entry.Height > 0 {
			entry.Label = qualityLabelForSize(entry.Width, entry.Height)
			entries[url] = entry
		}
	}
	store.mu.Lock()
	store.entries = entries
	store.mu.Unlock()
}

// liveQualityProbeState 是探测队列：同一个地址只排一次，队列满了就放掉
// 记号，等下一帧再问。
type liveQualityProbeState struct {
	mu   sync.Mutex
	seen map[string]bool
	jobs chan string
	once sync.Once
}

// liveChannelQualityURL is the stream a card would actually start on: 画质最高
// 那条能用线路。空地址的线路跳过。
func (a *app) liveChannelQualityURL(index int) string {
	if index < 0 || index >= len(a.live.channels) {
		return ""
	}
	streams := a.live.channels[index].Streams
	if len(streams) == 0 {
		return ""
	}
	pick := a.liveStreamPick(index)
	for offset := 0; offset < len(streams); offset++ {
		stream := streams[(pick+offset)%len(streams)]
		if url := strings.TrimSpace(stream.URL); url != "" {
			return url
		}
	}
	return ""
}

// liveChannelQuality 给频道卡返回实测画质、延时和推荐状态：
// "ok"＝量到画质且不慢，绿点；"slow"＝量到但偏慢，黄点；
// "fail"＝探过、这条路打不开，红点；""＝还没测出来，先不画点。
//
// 一个频道可能有好几条线路，画质各不相同，所以这里把每条都排进探测队列，
// 再把最好的那条（分辨率高、延时短）报给卡片——跟点开时选线路的口径一致。
// 卡片绘制时调用，只有真正滚到眼前的频道才花网络往返去量。
func (a *app) liveChannelQuality(index int) (label string, ms int64, state string) {
	if a.closed || index < 0 || index >= len(a.live.channels) {
		return "", 0, ""
	}
	now := a.liveNow()
	var best liveQualityEntry
	haveBest := false
	for _, stream := range a.live.channels[index].Streams {
		url := strings.TrimSpace(stream.URL)
		if url == "" {
			continue
		}
		entry, asked := a.liveQuality.lookup(url, now)
		if !asked {
			if !a.live.probeOff {
				a.queueLiveQualityProbe(url)
			}
			continue
		}
		if !haveBest || liveQualityBetter(entry, best) {
			best, haveBest = entry, true
		}
	}
	if !haveBest {
		return "", 0, ""
	}
	return best.Label, best.Ms, liveQualityState(best)
}

// liveStreamOrder 按实测画质给线路排队：分辨率高的在前，量不出画质的（打不开、
// 非 HLS）排在最后——它们还能切过去，但不该占着「线路 1」。
// 播放器那条「线路 2/3」按这个顺序报位置，切换也按这个顺序走，避免一个 4K 台
// 的第二条其实是 480P、点一下画面就塌下来。
//
// 同画质之间只按原顺序，不按延时排：切一次线路 app 就会重新测一遍延时，延时抖动
// 会让「线路 n/N」里的 n 跳回 1，看起来像没切成功。分辨率不会抖，拿它当唯一依据
// 才能保证「点一下、号往前走一格」。
func (a *app) liveStreamOrder(index int) []int {
	if index < 0 || index >= len(a.live.channels) {
		return nil
	}
	streams := a.live.channels[index].Streams
	now := a.liveNow()
	order := make([]int, 0, len(streams))
	for i, stream := range streams {
		if strings.TrimSpace(stream.URL) == "" {
			continue
		}
		// 这次运行里已经证实起不来的线路不再占一个号：切过去只会无限转圈，
		// 用户宁可看见「线路 1/2」也不想在死线上耗 8 秒。全死了才照旧列出来。
		if a.liveLineDead(stream.URL, now) {
			continue
		}
		order = append(order, i)
	}
	if len(order) == 0 {
		for i, stream := range streams {
			if strings.TrimSpace(stream.URL) != "" {
				order = append(order, i)
			}
		}
	}
	pixels := func(i int) int {
		entry, asked := a.liveQuality.lookup(streams[i].URL, now)
		if !asked {
			return 0
		}
		return entry.Width * entry.Height
	}
	sort.SliceStable(order, func(x, y int) bool {
		return pixels(order[x]) > pixels(order[y])
	})
	return order
}

// liveStreamLabel 返回某条线路的实测画质标（"1080P"、"480P"），没量到就是空串。
func (a *app) liveStreamLabel(index, stream int) string {
	if index < 0 || index >= len(a.live.channels) {
		return ""
	}
	streams := a.live.channels[index].Streams
	if stream < 0 || stream >= len(streams) {
		return ""
	}
	entry, asked := a.liveQuality.lookup(streams[stream].URL, a.liveNow())
	if !asked {
		return ""
	}
	return entry.Label
}

// liveQualityBetter 比较两条线路的实测：先看画质（有宽高的优先，像素多的优先），
// 画质一样再看延时，连不上的排最后。
func liveQualityBetter(a, b liveQualityEntry) bool {
	aPixels, bPixels := a.Width*a.Height, b.Width*b.Height
	if aPixels != bPixels {
		return aPixels > bPixels
	}
	if a.Reach != b.Reach {
		return a.Reach
	}
	if a.Ms != b.Ms {
		if a.Ms == 0 {
			return false
		}
		if b.Ms == 0 {
			return true
		}
		return a.Ms < b.Ms
	}
	return false
}

// liveQualityState 把一次实测折成卡片上那个点的颜色：绿＝量到画质、延时不到
// 1.5 秒；黄＝量到但慢；灰＝能连上但量不出画质（mp4、非 HLS 线路，点开多半
// 能播）；红＝这条路连不上。
func liveQualityState(entry liveQualityEntry) string {
	switch {
	case entry.Label != "" && entry.Ms > 1500:
		return "slow"
	case entry.Label != "":
		return "ok"
	case entry.Reach:
		return "plain"
	default:
		return "fail"
	}
}

func (a *app) queueLiveQualityProbe(url string) {
	st := &a.liveQualityProbe
	st.once.Do(func() {
		st.mu.Lock()
		st.seen = map[string]bool{}
		st.jobs = make(chan string, liveQualityQueue)
		st.mu.Unlock()
		a.startLiveQualityWorkers()
	})
	st.mu.Lock()
	if st.seen[url] {
		st.mu.Unlock()
		return
	}
	st.seen[url] = true
	jobs := st.jobs
	st.mu.Unlock()
	select {
	case jobs <- url:
	default:
		st.mu.Lock()
		delete(st.seen, url)
		st.mu.Unlock()
	}
}

// startLiveQualityWorkers 在 UI 线程之外量画质，结果回到 UI 线程写缓存，
// 正在显示的那几张卡下一帧就有标了。
func (a *app) startLiveQualityWorkers() {
	jobs := a.liveQualityProbe.jobs
	dispatch := a.dispatch
	run := func() {
		for url := range jobs {
			if a.closed {
				return
			}
			// 探不通时 entry 只有耗时，Label 空——照样写进缓存，卡片用红点
			// 表示这条路走不通，30 分钟后再试。
			entry := probeLiveQuality(url)
			entry.At = time.Now()
			apply := func() {
				if a.closed {
					return
				}
				a.liveQuality.put(url, entry)
			}
			if dispatch == nil {
				apply()
			} else {
				dispatch(apply)
			}
		}
	}
	for range liveQualityWorkers {
		go run()
	}
}

// probeLiveQuality measures one live stream. 直播地址多为纯媒体列表，没有
// RESOLUTION，probeMediaSize 会退回读首个分片的 SPS，和播放器实际解码的
// 分辨率一致。
func probeLiveQuality(mediaURL string) liveQualityEntry {
	ctx, cancel := context.WithTimeout(context.Background(), liveQualityTimeout)
	defer cancel()
	client := &http.Client{Timeout: liveQualityTimeout}
	start := time.Now()
	// 先看这条路通不通：通但量不出宽高（mp4、非 HLS）不能算打不开。
	reachable := liveStreamReachable(ctx, client, mediaURL)
	width, height, ok := probeMediaSize(ctx, client, mediaURL)
	if !ok {
		// udpxy 那种 rtp 转发是裸 MPEG-TS，没有播放列表可读，只能顺着字节流
		// 找 SPS；量出来才知道它是 4K 还是 1080P。
		width, height, ok = probeRawTSSize(mediaURL)
	}
	elapsed := time.Since(start).Milliseconds()
	if !ok || width <= 0 || height <= 0 {
		return liveQualityEntry{Ms: elapsed, Reach: reachable}
	}
	return liveQualityEntry{
		Label:  qualityLabelForSize(width, height),
		Width:  width,
		Height: height,
		Ms:     elapsed,
		Reach:  true,
	}
}

// probeRawTSSize 量一条裸 MPEG-TS 直播流的画面尺寸。这类地址（udpxy 的
// /rtp/239.x.x.x:port 是最常见的一种）不是 HLS，没有分片也没有播放列表，
// 只能一边读字节一边找 SPS。先用几个包确认它确实是 TS，免得把网页当流解析。
func probeRawTSSize(mediaURL string) (int, int, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), rawTSProbeTimeout)
	defer cancel()
	client := &http.Client{Timeout: rawTSProbeTimeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return 0, 0, false
	}
	req.Header.Set("User-Agent", qualityUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, 0, false
	}
	const budget = 6 << 20
	chunk := make([]byte, 64<<10)
	acc := make([]byte, 0, budget)
	nextCheck := 0
	read := 0
	for read < budget {
		n, err := resp.Body.Read(chunk)
		read += n
		acc = append(acc, chunk[:n]...)
		if !looksLikeTS(acc) {
			return 0, 0, false
		}
		// 每攒够 256KB 才扫一次，免得在同一个缓冲区上反复全量扫描。
		if len(acc) >= nextCheck {
			if w, h, ok := tsSPS(acc); ok {
				return w, h, true
			}
			nextCheck = len(acc) + 256<<10
		}
		if err != nil {
			break
		}
	}
	if w, h, ok := tsSPS(acc); ok {
		return w, h, true
	}
	return 0, 0, false
}

// looksLikeTS 用开头几个包判断这是不是 MPEG-TS：188 字节一个包，包首是 0x47。
func looksLikeTS(data []byte) bool {
	if len(data) < 188*3 {
		return true // 还看不出来，接着读
	}
	for i := 0; i < 3; i++ {
		if data[i*188] != 0x47 {
			return false
		}
	}
	return true
}

// liveStreamReachable 只问一句「这个地址回不回 200」，读到第一块字节就断开。
func liveStreamReachable(ctx context.Context, client *http.Client, mediaURL string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/131.0 Safari/537.36")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	buf := make([]byte, 512)
	n, _ := resp.Body.Read(buf)
	return n > 0
}
