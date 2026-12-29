package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 线路与磁力的智能测速。
//
// 一部片的详情页常挂着十几条线路和二十几个磁力，光看名字分不出哪条真能
// 流畅播。这里对每条候选实际拉一次清单和一段真实分片，换算出可持续速度，
// 再按“这个画质需要多少带宽、实测撑不撑得住”给出推荐顺序。

type webProbeTarget struct {
	Key     string `json:"key"`
	Kind    string `json:"kind"`
	Page    string `json:"page"`
	URL     string `json:"url"`
	Quality string `json:"quality"`
	Label   string `json:"label"`
}

type webProbeResult struct {
	Key     string  `json:"key"`
	Kind    string  `json:"kind"`
	Quality string  `json:"quality"`
	Height  int     `json:"height"`
	Mbps    float64 `json:"mbps"`
	TTFBms  int64   `json:"ttfb"`
	Peers   int     `json:"peers"`
	Size    int64   `json:"size"`
	OK      bool    `json:"ok"`
	Note    string  `json:"note"`
}

// qualityNeedMbps 是各档画质流畅播放需要的持续带宽（留了余量）。
var qualityNeedMbps = map[int]float64{
	2160: 25, 1440: 15, 1080: 8, 720: 4.5, 480: 2.5, 360: 1.5,
}

func needMbpsFor(height int) float64 {
	best := 0.0
	for h, need := range qualityNeedMbps {
		if height >= h && need > best {
			best = need
		}
	}
	if best == 0 {
		best = 4.5
	}
	return best
}

// heightFromName 从文件名或线路标签里猜画质高度，前端也会传一份，这里兜底。
func heightFromName(s string) int {
	t := strings.ToLower(s)
	switch {
	case strings.Contains(t, "2160p") || strings.Contains(t, "4k") || strings.Contains(t, "uhd"):
		return 2160
	case strings.Contains(t, "1440p") || strings.Contains(t, "2k"):
		return 1440
	case strings.Contains(t, "1080p") || strings.Contains(t, "fhd"):
		return 1080
	case strings.Contains(t, "720p") || strings.Contains(t, "hd"):
		return 720
	case strings.Contains(t, "480p"):
		return 480
	case strings.Contains(t, "360p"):
		return 360
	}
	return 0
}

// probeWebLine 测一条播放线路：取清单 → 挑最高分辨率 → 实拉一段分片测速。
func probeWebLine(t webProbeTarget) webProbeResult {
	res := webProbeResult{Key: t.Key, Kind: "line", Quality: t.Quality}
	start := time.Now()
	stream := strings.TrimSpace(t.URL)
	if !isMediaStreamURL(stream) {
		resolved, err := resolveWebStreamQuick(t.Page, stream, 15*time.Second)
		if err != nil {
			res.Note = err.Error()
			res.TTFBms = time.Since(start).Milliseconds()
			return res
		}
		stream = resolved
	}
	height, mbps, ttfb, note, err := measureStream(stream, t.Page, 15*time.Second)
	res.TTFBms = ttfb
	if err != nil {
		res.Note = err.Error()
		return res
	}
	if h := heightFromName(t.Quality + " " + t.Label); h > height {
		height = h
	}
	res.Height = height
	res.Mbps = round1(mbps)
	res.OK = true
	if height > 0 {
		res.Note = streamNote(height, mbps)
	} else {
		res.Note = "画质未知，只测到速度"
	}
	_ = note
	return res
}

// streamNote 把速度翻译成一句人话：够不够这个画质用。
func streamNote(height int, mbps float64) string {
	need := needMbpsFor(height)
	if mbps >= need*1.4 {
		return "流畅"
	}
	if mbps >= need {
		return "够用"
	}
	return "可能卡顿"
}

func round1(v float64) float64 {
	if v < 0 || v > 100000 {
		return 0
	}
	return float64(int(v*10+0.5)) / 10
}

var (
	reResolution = regexp.MustCompile(`RESOLUTION=\d+x(\d+)`)
	reBandwidth  = regexp.MustCompile(`BANDWIDTH=(\d+)`)
	reAttrURI    = regexp.MustCompile(`URI="([^"]+)"`)
)

// measureStream 拉一次清单和一段分片，返回（高度、Mbps、首字节毫秒、备注、错误）。
func measureStream(stream, referer string, budget time.Duration) (int, float64, int64, string, error) {
	deadline := time.Now().Add(budget)
	body, base, ttfb, err := fetchPlaylist(stream, referer, deadline)
	if err != nil {
		return 0, 0, ttfb, "", err
	}
	lower := strings.ToLower(stream)
	if !strings.Contains(lower, ".m3u8") && !strings.Contains(body, "#EXTM3U") {
		// 直链 mp4/flv：直接量一段。
		mbps, err := measureURL(stream, referer, 2<<20, 6*time.Second)
		if err != nil {
			return 0, 0, ttfb, "", err
		}
		return 0, mbps, ttfb, "直链", nil
	}

	master := parseMaster(body)
	height := 0
	if len(master) > 0 {
		sort.Slice(master, func(i, j int) bool { return master[i].height > master[j].height })
		pick := master[0]
		height = pick.height
		// 再看有没有更高码率的同分辨率档，挑带宽最大的那路。
		for _, v := range master {
			if v.height == height && v.bandwidth > pick.bandwidth {
				pick = v
			}
		}
		if u := resolveRef(base, pick.uri); u != "" {
			if nextBody, nextBase, _, err := fetchPlaylist(u, referer, deadline); err == nil {
				body, base = nextBody, nextBase
				if h := maxResolution(body); h > 0 {
					height = h
				}
			}
		}
	}
	if height == 0 {
		height = maxResolution(body)
	}
	seg := pickSegment(body, base)
	if seg == "" {
		return height, 0, ttfb, "", errors.New("清单里没有分片，这条线路可能是空的")
	}
	mbps, err := measureURL(seg, referer, 3<<20, 6*time.Second)
	if err != nil {
		return height, 0, ttfb, "", err
	}
	// 单个分片可能正好落在慢节点上：测出来只是“差一点够用”时，换个位置
	// 再量一次，取快的那次。差得远的不重测，省得十几条线路测上三分钟。
	need := needMbpsFor(height)
	if need <= 0 {
		need = 4.5
	}
	if mbps < need && mbps > need*0.4 {
		if alt := pickSegmentFar(body, base); alt != "" && alt != seg {
			if m2, err2 := measureURL(alt, referer, 3<<20, 5*time.Second); err2 == nil && m2 > mbps {
				mbps = m2
			}
		}
	}
	return height, mbps, ttfb, "", nil
}

// pickSegmentFar 挑一个离中段较远的分片（总长的四分之三处），用来复核
// 慢分片到底是线路慢还是那一片所在的节点慢。
func pickSegmentFar(body, base string) string {
	var segs []string
	for _, line := range strings.Split(body, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if u := resolveRef(base, s); u != "" {
			segs = append(segs, u)
		}
	}
	if len(segs) < 3 {
		return ""
	}
	return segs[len(segs)*3/4]
}

type m3u8Variant struct {
	uri       string
	height    int
	bandwidth int
}

func parseMaster(body string) []m3u8Variant {
	var out []m3u8Variant
	lines := strings.Split(body, "\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "#EXT-X-STREAM-INF") {
			continue
		}
		v := m3u8Variant{}
		if m := reResolution.FindStringSubmatch(line); len(m) > 1 {
			v.height, _ = strconv.Atoi(m[1])
		}
		if m := reBandwidth.FindStringSubmatch(line); len(m) > 1 {
			v.bandwidth, _ = strconv.Atoi(m[1])
		}
		for j := i + 1; j < len(lines); j++ {
			next := strings.TrimSpace(lines[j])
			if next == "" || strings.HasPrefix(next, "#") {
				continue
			}
			v.uri = next
			i = j
			break
		}
		if v.uri != "" {
			out = append(out, v)
		}
	}
	return out
}

func maxResolution(body string) int {
	best := 0
	for _, m := range reResolution.FindAllStringSubmatch(body, -1) {
		if len(m) > 1 {
			if h, _ := strconv.Atoi(m[1]); h > best {
				best = h
			}
		}
	}
	return best
}

// pickSegment 从媒体清单里挑一个分片；优先取中段，避开开头那几个可能来自
// 边缘缓存、测出来虚高的分片。
func pickSegment(body, base string) string {
	var segs []string
	for _, line := range strings.Split(body, "\n") {
		s := strings.TrimSpace(line)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		if u := resolveRef(base, s); u != "" {
			segs = append(segs, u)
		}
	}
	if len(segs) == 0 {
		return ""
	}
	idx := len(segs) / 3
	return segs[idx]
}

func resolveRef(base, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	b, err := url.Parse(base)
	if err != nil {
		return ref
	}
	r, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	return b.ResolveReference(r).String()
}

// fetchPlaylist 拉一份清单，返回正文、最终地址（相对分片要按它解析）和首字节耗时。
func fetchPlaylist(raw, referer string, deadline time.Time) (string, string, int64, error) {
	remain := time.Until(deadline)
	if remain <= 0 {
		return "", "", 0, errors.New("测速超时")
	}
	ctx, cancel := context.WithTimeout(context.Background(), remain)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", "", 0, errors.New("地址无效")
	}
	req.Header.Set("User-Agent", webUserAgent)
	req.Header.Set("Accept", "*/*")
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	start := time.Now()
	resp, err := probeClient.Do(req)
	if err != nil {
		return "", "", time.Since(start).Milliseconds(), errors.New("连不上这路片源")
	}
	defer resp.Body.Close()
	ttfb := time.Since(start).Milliseconds()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil && len(body) == 0 {
		return "", "", ttfb, errors.New("清单读取失败")
	}
	final := raw
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	return string(body), final, ttfb, nil
}

// measureURL 实拉一段数据算速度：带 Range 请求，读够 want 字节或到时限就停。
func measureURL(raw, referer string, want int64, limit time.Duration) (float64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return 0, errors.New("分片地址无效")
	}
	req.Header.Set("User-Agent", webUserAgent)
	req.Header.Set("Accept", "*/*")
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", want-1))
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	start := time.Now()
	resp, err := probeClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, errors.New("分片超时，片源太慢")
		}
		return 0, errors.New("分片拉取失败")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return 0, fmt.Errorf("片源返回 %d", resp.StatusCode)
	}
	var got int64
	buf := make([]byte, 64<<10)
	budget := time.Now().Add(limit)
	for got < want {
		if time.Now().After(budget) {
			break
		}
		n, err := resp.Body.Read(buf)
		got += int64(n)
		if err != nil {
			break
		}
	}
	elapsed := time.Since(start).Seconds()
	if elapsed < 0.05 {
		elapsed = 0.05
	}
	if got == 0 {
		return 0, errors.New("分片没有数据返回")
	}
	return float64(got) * 8 / elapsed / 1e6, nil
}

// probeClient 用独立连接池，测速的短连接不要拖累正片播放的连接。
// 共享站点 cookie 罐：人机验证换来的通行证、登录态要跟着测速请求一起走，
// 否则同一台机器上“页面能看、测速全挂”。
var probeClient = &http.Client{
	Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       20 * time.Second,
		TLSHandshakeTimeout:   8 * time.Second,
		ExpectContinueTimeout: time.Second,
	},
}

func init() {
	probeClient.Jar = webSiteJar
}

// resolveWebStreamQuick 是 resolveWebStream 的短超时版本：测速时每条线路最多
// 等十几秒，不能像正片播放那样重试两次三十秒。
func resolveWebStreamQuick(pageURL, playURL string, budget time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	// 站点守卫：带登录态 cookie，遇到人机验证页会算过去再读。
	page, err := webSiteGetText(ctx, playURL, pageURL)
	if err != nil {
		return "", err
	}
	text := unescapeWebURL(page)
	
	if i := strings.Index(text, "player_"); i >= 0 {
		seg := text[i:]
		if len(seg) > 16000 {
			seg = seg[:16000]
		}
		if m := webPlayerURL.FindStringSubmatch(seg); len(m) > 1 && m[1] != "" {
			return m[1], nil
		}
	}
	if m := webPlayerURL.FindStringSubmatch(text); len(m) > 1 && m[1] != "" {
		return m[1], nil
	}
	if m := webM3U8URL.FindString(text); m != "" {
		return m, nil
	}
	if m := webMP4URL.FindString(text); m != "" {
		return m, nil
	}
	return "", errors.New("这条线路没取到视频地址")
}

// probeWebBridgeLines 并发测一批线路，返回 JSON 数组。
func (b webBridge) ProbeLines(raw string) ([]webProbeResult, error) {
	var targets []webProbeTarget
	if err := json.Unmarshal([]byte(raw), &targets); err != nil {
		return nil, errors.New("参数无效")
	}
	if len(targets) > 24 {
		targets = targets[:24]
	}
	results := make([]webProbeResult, len(targets))
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for i := range targets {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			results[i] = probeWebLine(targets[i])
		}(i)
	}
	wg.Wait()
	return results, nil
}



