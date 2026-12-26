package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

// 网站页解析：第三方影视站把播放线路和磁力链接都写在详情页里，幕光匣在
// 页面里注入一个“解析本站”面板，把线路直接交给播放器，磁力交给幕光匣
// 内置的 BT 引擎下载或边下边播。播放中的条目会按网站类型记进历史，带观看进度。

// historyKindWeb 标记从内嵌网站播放的条目：ConfigURL 是站点详情页，
// 恢复时重新打开该页，按 Line 里的线路名再取一次流。
const historyKindWeb = "web"

const webUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// webPlayRequest 是页面面板交给幕光匣的一次播放请求。
type webPlayRequest struct {
	Page    string       `json:"page"`
	Title   string       `json:"title"`
	Pic     string       `json:"pic"`
	Line    string       `json:"line"`
	Episode string       `json:"episode"`
	URL     string       `json:"url"`
	Magnet  string       `json:"magnet"`
	At      float64      `json:"at"`
	Ep      int          `json:"ep"`
	Eps     []webEpisode `json:"eps"`
}

// webEpisode 是站点播放页里的一个选集：序号（页面上的数字）与它自己的地址。
type webEpisode struct {
	Num  int    `json:"n"`
	URL  string `json:"url"`
	Name string `json:"name,omitempty"`
}

// webResumeState 记住“从历史恢复的网站条目”：页面加载完后自动回到上次
// 的线路，并从记下的进度接着放。
type webResumeState struct {
	page    string
	name    string
	line    string
	episode string
	stream  string
	at      time.Duration
}

// injectWebSpider 在页面加载完成后注入解析面板；有待续播的网站条目时，
// 自动选中上次的线路，并带上进度。
func (a *app) injectWebSpider(view *mygo.WebView) {
	if view == nil || view.IsDestroyed() {
		return
	}
	go func() {
		time.Sleep(1200 * time.Millisecond)
		if view.IsDestroyed() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		res, err := view.Page().EvalContext(ctx, webSpiderScript)
		if err != nil {
			logWebPlay("面板注入失败：%v", err)
			return
		}
		logWebPlay("面板注入完成：%v", res)
		resume := a.webResume
		if resume == nil {
			return
		}
		a.webResume = nil
		lineJSON, _ := json.Marshal(resume.line)
		streamJSON, _ := json.Marshal(resume.stream)
		script := fmt.Sprintf("window.__xmSpider && window.__xmSpider.auto(%s, %f, %s)", lineJSON, resume.at.Seconds(), streamJSON)
		_, _ = view.Page().EvalContext(ctx, script)
	}()
}

// webBridge 是页面里的 window.mygo.call('webBridge.Xxx') 对应的服务。
type webBridge struct{ a *app }

// Play 把网站里的一条播放线路交给 mpv：url 是播放页时先取出页面里的
// m3u8，是直链时直接播放；播放状态写成网站历史。
func (b webBridge) Play(req webPlayRequest) (string, error) {
	if b.a == nil {
		return "", errors.New("播放器未就绪")
	}
	stream := strings.TrimSpace(req.URL)
	logWebPlay("Play 收到：线路=%q 集=%q 页=%q 地址=%q", req.Line, req.Episode, req.Page, stream)
	if stream == "" {
		logWebPlay("Play 失败：没有播放地址")
		return "", errors.New("这条线路没有播放地址")
	}
	if !isMediaStreamURL(stream) {
		start := time.Now()
		resolved, err := resolveWebStream(req.Page, stream)
		if err != nil {
			logWebPlay("取流失败（%s）：%v", time.Since(start).Round(time.Millisecond), err)
			return "", err
		}
		logWebPlay("取流成功（%s）：%s", time.Since(start).Round(time.Millisecond), resolved)
		stream = resolved
	}
	if isDRMStream(stream) && strings.TrimSpace(os.Getenv("ZHANGPING_ALLOW_DRM")) != "1" {
		// 地址里带 cdrm 的是央视的 DRM 加密流（页面用 wasm/EME 解密）。实测：把
		// 分片下载到本地、绕开代理和网络、用本地 HTTP 直接播，画面一样是满屏
		// 彩块，说明分片本身是加密数据，不是链路问题。直接拦下来，别让用户对
		// 着一屏彩色马赛克等。
		logWebPlay("这条是 DRM 加密流，解不了：%s", shortURL(stream))
		return "", errors.New("这条线路是央视 DRM 加密流（CDRM），幕光匣解不了；想看这个台可以走左侧「直播」里的线路")
	}
	start := time.Now()
	if !b.a.playWebStream(stream, req) {
		logWebPlay("播放失败（%s）：status=%q", time.Since(start).Round(time.Millisecond), b.a.status)
		return "", errors.New(b.a.status)
	}
	logWebPlay("开始播放（%s）：%s", time.Since(start).Round(time.Millisecond), stream)
	return "ok", nil
}

// Magnet 把磁力链接加入幕光匣自己的下载任务，由内置 BT 引擎下载整部资源。
func (b webBridge) Magnet(name, magnet string) (string, error) {
	magnet = strings.TrimSpace(magnet)
	if extracted := extractMagnet(magnet); extracted != "" {
		magnet = extracted
	}
	if !strings.HasPrefix(strings.ToLower(magnet), "magnet:") {
		return "", errors.New("不是磁力链接")
	}
	if b.a == nil {
		return "", errors.New("下载器未就绪")
	}
	title := name
	if title == "" {
		title = magnetDisplayName(magnet)
	}
	b.a.startMagnetDownload(magnet, title, false)
	if b.a.download.err != "" {
		return "", errors.New(b.a.download.err)
	}
	return "已加入幕光匣下载任务，可在「下载」页查看进度", nil
}

// MagnetPlay 用内置的 BT 引擎播磁力：先连 75 秒拿到种子信息，挑出最大的
// 视频文件，再走本地 HTTP 服务边下边播。
func (b webBridge) MagnetPlay(req webPlayRequest) (string, error) {
	if b.a == nil {
		return "", errors.New("播放器未就绪")
	}
	magnet := strings.TrimSpace(req.URL)
	if magnet == "" {
		magnet = strings.TrimSpace(req.Magnet)
	}
	if !strings.HasPrefix(strings.ToLower(magnet), "magnet:") {
		return "", errors.New("不是磁力链接")
	}
	if b.a.bt == nil {
		b.a.bt = &btStreamer{}
	}
	logWebPlay("MagnetPlay 收到：%s", magnet)
	start := time.Now()
	stream, err := b.a.bt.open(context.Background(), magnet)
	if err != nil {
		logWebPlay("BT 取流失败（%s）：%v", time.Since(start).Round(time.Millisecond), err)
		return "", err
	}
	logWebPlay("BT 本地流就绪（%s）：%s", time.Since(start).Round(time.Millisecond), stream.StreamURL)
	if !b.a.playWebStream(stream.StreamURL, req) {
		logWebPlay("BT 播放失败：status=%q", b.a.status)
		return "", errors.New(b.a.status)
	}
	b.a.playingWebStream = magnet
	b.a.playingWebHash = stream.Hash
	b.a.playingWebBTIndex = stream.Index
	b.a.startBTSpeedReport(stream.Hash, stream.Index, req.Line, stream.Title)
	return "ok", nil
}

// ProbeMagnets 并发给几条磁力做体检，返回 JSON 数组。并发度控制在 2：再多
// 会互相抢带宽，测出来的速度反而失真。
func (b webBridge) ProbeMagnets(raw string) ([]webProbeResult, error) {
	if b.a == nil {
		return nil, errors.New("播放器未就绪")
	}
	var targets []webProbeTarget
	if err := json.Unmarshal([]byte(raw), &targets); err != nil {
		return nil, errors.New("参数无效")
	}
	if len(targets) > 6 {
		targets = targets[:6]
	}
	if b.a.bt == nil {
		b.a.bt = &btStreamer{}
	}
	results := make([]webProbeResult, len(targets))
	sem := make(chan struct{}, 2)
	var wg sync.WaitGroup
	for i := range targets {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			start := time.Now()
			results[i] = b.a.bt.probe(targets[i].URL, b.a)
			// probe 只认磁力地址，不知道前端拿什么 key 回来找结果，这里补上，
			// 否则前端按 key 回填会全部落空（面板永远显示“未测速”）。
			results[i].Key = targets[i].Key
			if results[i].Kind == "" {
				results[i].Kind = "magnet"
			}
			if results[i].Quality == "" {
				results[i].Quality = targets[i].Quality
			}
			logWebPlay("磁力测速（%s）：ok=%v 高度=%d 速度=%.2fMbps 节点=%d 说明=%q 目标=%s",
				time.Since(start).Round(time.Millisecond), results[i].OK, results[i].Height,
				results[i].Mbps, results[i].Peers, results[i].Note, shortURL(targets[i].URL))
		}(i)
	}
	wg.Wait()
	logWebPlay("磁力测速返回 %d 条", len(results))
	return results, nil
}

// shortURL 只留磁力地址的前 80 个字符，日志里够认人就行。
func shortURL(s string) string {
	if len(s) > 80 {
		return s[:80] + "…"
	}
	return s
}

// isMediaStreamURL 判断一个地址是不是能直接交给播放器的媒体地址。
func isMediaStreamURL(raw string) bool {
	lower := strings.ToLower(raw)
	for _, suffix := range []string{".m3u8", ".mp4", ".flv", ".mkv", ".ts"} {
		if strings.Contains(lower, suffix) {
			return true
		}
	}
	return false
}

// webPlayerURL 从播放页的 player_ 配置里取视频地址。站点把中文都写成
// \uXXXX、斜杠写成 \/，所以匹配前先把正文里的 \/ 还原，只在 player_ 之后
// 的片段里找一个 http 开头的 url，避免误取站点自己的域名配置。
var (
	webPlayerURL = regexp.MustCompile(`"url"\s*:\s*"(https?://[^"]+)"`)
	webM3U8URL   = regexp.MustCompile(`https?://[^\s"'<>]+\.m3u8[^\s"'<>]*`)
	webMP4URL    = regexp.MustCompile(`https?://[^\s"'<>]+\.(?:mp4|flv|mkv|ts)[^\s"'<>]*`)
)

// resolveWebStream 打开播放页，取出它指向的视频直链。
func resolveWebStream(pageURL, playURL string) (string, error) {
	text, err := fetchWebText(playURL, pageURL)
	if err != nil {
		return "", err
	}
	text = unescapeWebURL(text)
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
	return "", errors.New("这个播放页里没有取到视频地址，换一条线路再试")
}

// unescapeWebURL 还原页面里的 \/ 转义。
func unescapeWebURL(raw string) string {
	return strings.ReplaceAll(raw, `\/`, "/")
}

// fetchWebText 取一个页面的 HTML：带浏览器 UA 和来源页，站点对 Referer
// 的要求比裸请求宽松得多。站点偶尔会拖到十几秒才响应，所以给两次机会。
func fetchWebText(raw, referer string) (string, error) {
	var lastErr string
	for attempt := 0; attempt < 2; attempt++ {
		text, err := fetchWebTextOnce(raw, referer)
		if err == nil {
			return text, nil
		}
		lastErr = err.Error()
		time.Sleep(400 * time.Millisecond)
	}
	return "", errors.New(lastErr)
}

func fetchWebTextOnce(raw, referer string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// 走站点守卫：带内嵌浏览器的登录态，碰到人机验证页会自己算过去。
	text, err := webSiteGetText(ctx, raw, referer)
	if err != nil {
		return "", errors.New("打开播放页失败：" + err.Error())
	}
	return text, nil
}

// clearPlayingWeb drops the embedded-site playback state when the player is
// replaced by another source.
func (a *app) clearPlayingWeb() {
	a.playingWeb = false
	a.playingWebPage = ""
	a.playingWebSite = ""
	a.playingWebLine = ""
	a.playingWebEpisode = ""
	a.playingWebStream = ""
	a.playingWebHash = ""
	a.playingWebBT = false
	a.playingWebBTIndex = -1
	a.playingWebPic = ""
	a.playingWebEps = nil
	a.playingWebEp = 0
}

// playWebStream 播放网站里的一条线路，并把状态记成可恢复的网站播放。
func (a *app) playWebStream(stream string, req webPlayRequest) bool {
	headers := map[string]string{"Referer": req.Page, "User-Agent": webUserAgent}
	if isLocalStreamURL(stream) {
		// 内置 BT 引擎的本地地址不带站点来源，mpv 也不需要 Referer。
		headers = map[string]string{"User-Agent": webUserAgent}
	}
	name := strings.TrimSpace(req.Title)
	if name == "" {
		name = "网站播放"
	}
	if !a.playDirectURL(stream, headers) {
		return false
	}
	a.playingWeb = true
	a.playingName = name
	a.playingWebPage = req.Page
	a.playingWebSite = webHost(req.Page)
	a.playingWebLine = strings.TrimSpace(req.Line)
	a.playingWebEpisode = strings.TrimSpace(req.Episode)
	a.playingWebStream = ""
	a.playingWebPic = strings.TrimSpace(req.Pic)
	// 直播和点播要区别对待：直播窗口是滑动的，往后跳会把画面撕坏，
	// 所以先按点播放行，稍后异步确认它是直播就把贴片广告检测关掉。
	a.playingWebLive = false
	if strings.Contains(strings.ToLower(stream), ".m3u8") {
		liveStream := stream
		go func() {
			if !isLiveHLS(liveStream) {
				return
			}
			logWebPlay("这条是直播流，贴片广告检测不启用：%s", shortURL(liveStream))
			if a.dispatch != nil {
				a.dispatch(func() { a.playingWebLive = true })
				return
			}
			a.playingWebLive = true
		}()
	}
	// 页面报上来的选集清单：有了它，播放器里才知道这是第几集、有没有上一集。
	a.playingWebEps = req.Eps
	a.playingWebEp = req.Ep
	if req.At > 0 {
		a.resumeAt = time.Duration(req.At * float64(time.Second))
		a.resumeIssued = false
	}
	a.revealContinueWatching(name)
	a.syncNowPlaying()
	logWebPlay("播放状态：route=%d player=%v", int(a.route()), a.player != nil)
	// 这次播放是从网页里的按钮触发的，界面不会自己重画：不主动请求一帧，
	// 窗口就停在网站页，内嵌网页（原生子窗口）还压着播放画面，看起来像
	// 点了没反应。请求一帧后播放器界面接管；返回时仍是网站页。
	if a.window != nil {
		a.window.Invalidate()
	}
	logWebPlay("播放界面已刷新：route=%d", int(a.route()))
	return true
}

// isLocalStreamURL 判断地址是不是内置 BT 引擎开出来的本地流。
func isLocalStreamURL(raw string) bool {
	lower := strings.ToLower(raw)
	return strings.HasPrefix(lower, "http://127.0.0.1:") || strings.HasPrefix(lower, "http://localhost:")
}
