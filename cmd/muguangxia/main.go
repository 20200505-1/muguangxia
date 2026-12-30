// Command zhangping browses user-provided sources and plays HTTP media.
package main

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	_ "github.com/egoist/mygo/locales/zh-Hans"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/video"

	mpvplayer "github.com/arixbit/mygo-player"
	"zhangping/internal/catalog"
	"zhangping/internal/danmaku"
	"zhangping/internal/pan"
	"zhangping/internal/proxy"
	"zhangping/internal/resolve"
)

// app is the window state; only the UI thread changes it. open is nil in the
// real process and uses mygo-player (macOS & Windows amd64/arm64) with system
// video.OpenURL fallback; tests replace open or openMPV.
type app struct {
	window *mygo.Window
	// windowReady is set when WhenReady assigns the real window.
	// Tests assign a zero mygo.Window instead; MyGo window methods
	// wait on the event loop, which never runs headless, so code
	// that touches the native window must check this first.
	windowReady bool
	// tray 是任务栏通知区图标，trayErr 记创建失败的原因（例如 Linux 没装
	// AppIndicator）。托盘不可用时关闭窗口绝不能被拦住，否则用户找不到入口。
	tray        *mygo.Tray
	trayErr     string
	trayPrefErr string
	// desktopIconMsg 和 desktopIconBusy 是设置页「桌面图标」卡片点创建/修复之后的状态。
	desktopIconMsg  string
	desktopIconBusy bool
	// setOpenAtLogin 写/删系统登录启动项；真进程接到 mygo.App.SetOpenAtLogin，
	// 无事件循环的测试留空并跳过真正写注册表。
	setOpenAtLogin func(bool) error
	// clipboardSeen 记住上次读到的剪贴板文本，同一段内容不重复提示。
	clipboardSeen string

	// rectSave 是窗口位置/大小写盘的攒批状态，见 window_rect.go。
	rectSave windowRectSaver

	// remote 是手机遥控的局域网服务，见 remote_server.go。
	remote remoteServer
	// share 是电脑和手机互相传文件的清单，见 share_store.go。
	share shareStore
	// ls 是「附近的设备」：跟极光妙传、LocalSend 说同一套协议，见 localsend.go。
	ls localSend
	// lan 是「局域网共享」：FTP + WebDAV，手机不装 App 也能连，见 lanshare.go。
	lan lanShare
	// lanShareOn 是共享总开关的界面状态，lanShareWrite 是「让不让手机传上来」。
	lanShareOn    bool
	lanShareWrite bool
	// lsReq 是眼下等用户点头的那次接收请求，界面画成卡片。
	lsReq lsPendingView
	// lsScannedAt 记上次搜附近设备的时间，互传页开着就隔几秒再扫一遍。
	lsScannedAt time.Time
	// lsScanning 是手动点「重新搜索」之后的搜索中状态，按钮要变成「搜索中…」。
	lsScanning bool
	// lsScanUntil 是这轮搜索结束的时间，到点给个「搜到几台」或「没搜到」的回话。
	lsScanUntil time.Time
	// lsOn 是「自动发现」的开关：关掉就停监听、停组播，互传页上开关跟着走。
	lsOn bool
	// lsConfirmOff 是「正在传，确定要关掉自动发现？」那一步确认。
	lsConfirmOff bool
	// lsDirect 存「直连」栏里填的地址，lsDirectBusy 是正在问对面的状态。
	lsDirect     string
	lsDirectBusy bool
	// shareDirectOpen 记着互传页「直连」那一段有没有展开。
	shareDirectOpen bool
	// remoteChannelsAt 限住遥控页催加载频道表的频率。
	remoteChannelsAt time.Time
	// remoteEnabled 是「手机遥控」总开关的当前状态，关掉就不监听端口。
	remoteEnabled bool
	// remoteShowHosts 记着卡片上「换地址」那一栏有没有展开。
	remoteShowHosts bool
	// remoteShowHelp 记着「连不上？」那份排查清单有没有展开。
	remoteShowHelp bool
	// shareGroupOpen 记着「手机传过来的」里每组设备是展开还是收着，
	// 只在用户点过之后才有值，没点过按文件多少自动决定。
	shareGroupOpen map[string]bool
	// lanShareOpen 记着 FTP / WebDAV 那段地址有没有展开：平时收起来，页面才干净。
	lanShareOpen bool
	// remoteQR 缓存手机地址对应的二维码图片，地址变了才重编。
	remoteQR    ui.ImageSource
	remoteQRURL string
	// remoteManualHost 记这次运行里人手工挑过的网卡地址：挑过就别再让
	// 「手机上次在哪个网段」自动把地址抢回去。
	remoteManualHost string
	// remoteLastClient 记最近连上来的那台手机，卡片上显示「谁连过」。
	remoteLastClient remoteClient
	rawURL           string
	referer          string
	ua               string
	status           string
	player           mediaPlayer
	proxy            *proxy.Proxy
	open             func(string) (*ui.VideoPlayer, error)
	openMPV          func(string, mpvplayer.OpenOptions) (mediaPlayer, error)
	sniff            resolve.Sniffer

	proxySession string
	panUI        panUIState
	pikPak       pikPakUIState
	// pikPakSaveFile is an injectable save dialog used by PikPak direct-link
	// exports; production wires mygo.Dialog.Save and tests capture the content.
	pikPakSaveFile func(defaultName, content string) (string, error)
	media          mediaServerUI
	smb            smbUI
	webdav         webDAVUI
	openList       openListUI
	privateSearch  privateSearchUI
	// cctv 是内置的央视片源，搜索时跟用户自己的片源一起被扫。
	cctv          cctvSource
	hanju         hanjuSource
	amj           amjSource
	panLogin      *panLoginSession
	startPanLogin func(pan.Provider, func())

	newDanmakuClient func(string) (*danmaku.Client, error)
	// openLocal plays a file from disk directly, without the proxy.
	// addRecent records a file in the system's recent documents.
	// notify posts a system notification; nowPlaying publishes to the
	// system Now Playing info. All are replaceable for headless
	// tests and wired to MyGo in main().
	openLocal        func(string) (*ui.VideoPlayer, error)
	pickLocalFile    func() ([]string, error)
	pickSubtitleFile func() ([]string, error)
	// pickShareFiles 是互传页「添加文件」用的选择框，可以多选、不限类型。
	pickShareFiles func() ([]string, error)
	// copyShareImage / saveShareFile 是分享卡片弹窗用的剪贴板与「另存为」，
	// 由 main() 接到系统实现，测试里换成替身。
	copyShareImage func([]byte) error
	saveShareFile  func(defaultName string) (string, error)
	fileDialogOpen bool
	addRecent      func(string) error
	notify         func(id, title, body string)
	nowPlaying     nowPlayingSink
	nowPlayingLast nowPlayingSnapshot
	playbackPower  playbackPower
	// pending holds file/URL events that arrived before the window
	// existed; they run in order once it does.
	pending []func()
	// Only the latest navigation waits for a configuration still loading.
	pendingLibrary func()

	nav    []routeKind
	navDir int // 1 push, -1 pop, 0 tab switch
	// jobsMu guards jobs: a job's finish can run off the UI thread
	// (in tests dispatch is nil), while cancelJob runs on the UI
	// thread, so a slot's cancel function and generation are never
	// touched without it.
	jobsMu         sync.Mutex
	jobs           [jobSlots]job
	browser        browser
	title          *titlePage
	library        libraryBrowser
	discovery      discoveryBrowser
	doubanCategory doubanCategoryBrowser
	live           liveBrowser
	history        historyStore
	// shareCard 是详情页/播放器里的分享卡片弹窗（上游 v0.11.4 之后新增）。
	// 注意跟 share（互传清单）不是一回事，别合并。
	shareCard shareState
	// 下载页「清理缓存」要显示当前占用，统计走磁盘，按 5 秒节流。
	cacheCheckedAt time.Time
	cacheShown     int64
	// 历史页的批量选择态：selecting 打开后行左侧出勾选圈，selected 按
	// dedupKey 记，换页时清掉，免得留下看不见的选中项。
	historySelecting bool
	historySelected  map[string]bool
	// 长按进多选：按住一行不动半秒就把这一条勾上并切进多选态，跟手机上长按
	// 列表一个手感。holdKey 是正在按住的那一条，holdFired 表示长按已经生效、
	// 松手那一下的点击要吞掉，否则会被当成"再点一次"把勾去掉。
	historyHoldKey   string
	historyHoldFired bool
	// 删除粒子消散（P2）：行矩形、这一行的主色都在构建时记下，删除时按矩形撒粒子。
	// debrisAllowed 是「这一帧能不能撒」——弱档、关档和系统减少动态效果都关。
	historyRowRects map[string]ui.Rect
	historyRowTints map[string]ui.Color
	posterTints     posterTintState
	debris          *debrisField
	debrisTint      ui.Color
	debrisAllowed   bool
	// 键盘导览（P3）：方向键第一下开导览，之后在登记的焦点位置之间走，
	// 焦点光画在覆盖层里，不依赖控件自己的焦点样式。
	focus           focusLayer
	localPoster     localPosterState
	localFileChecks map[string]localFileCheck
	favorites       favoriteStore
	searchHistory   searchHistoryStore
	searchFocused   bool
	// 顶栏搜索框常显，不再折叠成一枚图标按钮。
	searchFocus ui.Handle
	// 网站页地址栏是独立于搜索栏的第二个输入框（搜索栏搜站内、地址栏填网址），
	// 焦点得分开记，否则两个框会互相抢焦点。
	addrFocused      bool
	addrFocus        ui.Handle
	latency          latencyStore
	quality          qualityStore
	qualityProbe     qualityProbeState
	liveQuality      liveQualityStore
	liveQualityProbe liveQualityProbeState
	siteHealth       siteHealthStore
	slowSites        slowSiteStore
	siteCleanup      siteCleanupStore
	// webSiteClick 管站点卡片的单击/双击分家（见 web_site_click.go）。
	webSiteClick      webSiteClickState
	showFailedSites   bool
	homeResumeIdx     int
	homeResumeDir     int
	homeResumeCheck   string
	homeResumeEdit    bool
	homeResumeDraft   string
	homeResumeFocus   bool
	sourcesTab        int
	sourcesSiteFilter int
	speedTest         sourceSpeedTest
	netSpeed          netSpeedState
	sourceMemory      sourceMemoryStore
	sourceAttempt     sourcePlaybackAttempt
	seriesSkips       seriesSkipStore
	skipPlayback      seriesSkipPlayback
	focusSearchGrid   bool
	preferences       playerPreferences
	sidebarCollapsed  bool
	danmaku           danmakuState
	preferencesPath   string
	prefsReadErr      error
	sourcePath        string
	sourceProfiles    savedSource
	playbackWait      playbackWait
	playbackStarted   bool
	routeWalk         routeWalk
	midRecovery       midPlaybackRecovery
	playFailure       *episodeFailure
	failureUI         playerFailureUIState
	linkOpen          bool
	linkAdvanced      bool
	linkErr           string
	linkPreview       linkPreviewState
	themeOpen         bool
	download          downloadState
	web               webState
	webResume         *webResumeState
	webAddOpen        bool
	webAddURL         string
	webAddErr         string
	webRenameOpen     bool
	webRenameID       int64
	webRenameURL      string
	webRenameName     string
	// 网站侧栏的滚动位置与“按住拖动”手势，见 web_ui.go 的 trackSidebarDrag。
	sidebarScroll ui.ScrollState
	sidebarDrag   sidebarDragState
	sidebarOrder  sidebarOrderState
	navOrderDrag  sidebarOrderState
	closed        bool
	// quitting is set by OnBeforeQuit and cleared by OnQuitCanceled, so
	// the macOS close-to-hide intercept lets a real quit close the
	// window and run the cleanup in close.
	quitting        bool
	persist         bool
	dispatch        func(func())
	availableUpdate string
	update          appUpdateState

	toast        toastFeedback
	armed        armedConfirmState
	playerOSD    playerOSDState
	skipUndo     skipUndoState
	failoverUndo failoverUndoState

	playingLive       bool
	playingDirect     bool
	playingDirectMPV  bool
	playingDirectLive bool
	// playingFile is set for a local file opened from the file manager; playingName
	// is that file's name, shown in the header and Now Playing.
	playingFile         bool
	playingFilePath     string
	playingName         string
	playingMedia        bool
	playingMediaServer  string
	playingMediaUser    string
	playingMediaItem    string
	playingMediaName    string
	playingMediaEpisode string
	playingMediaPic     string
	playingMediaOrigin  string
	mediaPlayback       mediaPlaybackState
	// playingWeb is set while a line of an embedded site plays: the entry
	// goes to history as a site entry, restorable by reopening the page.
	playingWeb        bool
	playingWebPage    string
	playingWebSite    string
	playingWebLine    string
	playingWebEpisode string
	playingWebStream  string
	playingWebHash    string
	// playingWebBT / playingWebBTIndex 标记当前播的是内置 BT 引擎的本地流，
	// 以及正在播的是种子文件列表里的第几个文件（速度提示要量对文件）。
	playingWebBT      bool
	playingWebBTIndex int
	playingWebPic     string
	// playingWebLive 表示当前这条是直播流（m3u8 没有 ENDLIST）：直播窗口是
	// 滑动的，不能像点播那样往后跳，所以贴片广告检测对它不启用。
	playingWebLive bool
	// 站点播放页的选集清单（页面自己给的），用来在播放器里切上一集/下一集。
	playingWebEps  []webEpisode
	playingWebEp   int
	playingWebList *ui.ListState
	// panelReopenAfterSwitch 记住“这次换集是从选集面板点的”，新流起来后把面板留下。
	panelReopenAfterSwitch bool
	bt                     *btStreamer
	playingSMB             bool
	playingSMBToken        string
	playingSMBServer       string
	playingSMBPath         string
	playingSMBFile         string
	playingSMBName         string
	playingSMBEpisode      string
	playingSMBOrigin       string
	playingSMBPic          string
	smbPlayback            smbPlaybackState

	playingOpenListServer string

	localPlaylist     []string
	localPlaylistIdx  int
	playingSource     string
	playingEpisode    string
	episodeOpening    *episodeOpening
	playingSourceIdx  int
	playingEpisodeIdx int
	playingStreams    []catalog.Stream
	playingStreamIdx  int
	// playingURL/playingHeaders 记住当前播放的原始地址与请求头：画面数据坏
	// 掉时靠它重新拉流（直播），也方便重试。
	playingURL     string
	playingHeaders map[string]string
	pictureRepull  int
	resumeAt       time.Duration
	resumeIssued   bool
	resumeIssuedAt time.Time
	lastPosition   time.Duration
	// resolvedMedia keeps just-resolved playback addresses so reopening,
	// retrying or switching back to an episode skips resolution entirely.
	resolvedMedia resolve.Cache

	// speedBytes/speedAt/speedText are the last throughput sample
	// taken from the proxy: the bytes served then, when, and the
	// text the player shows for the rate since. speedLastLive*
	// briefly holds the last non-zero rate for the header indicator
	// so bursty segment fetches do not flicker on and off.
	speedBytes          int64
	speedAt             time.Time
	speedText           string
	speedLastLiveText   string
	speedLastLiveAt     time.Time
	panelSource         int
	panelChoice         *playerSourceChoice
	panelOpen           bool
	panelTouched        bool
	panelSkipOpen       bool
	panelWasShown       bool
	panelRevealEpisode  bool
	panelLastEpisodeKey string
	fullScreen          bool
	playerOverlay       playerOverlayState
	playerPopovers      playerPopoverState
	playerPointer       playerPointerState
	playerFocus         ui.Handle
	autoNext            bool
	autoNextPending     bool
	autoNextCanceled    bool
	muted               bool
	savedVolume         float64
	episodeEnd          playbackEnd
	playerExtra         playerExtraState
	marquee             hoverMarqueeState
	seekPreview         seekPreviewState
}

func (a *app) view(c *ui.Context) {
	a.marquee.beginFrame()
	a.focusBeginFrame()
	defer a.observeNowPlaying()
	defer a.syncPlaybackPower(time.Now())
	defer a.focusEndFrame(a.player != nil, c.Now(), c.WindowActive())
	// 导览吃方向键/确认键，得排在页面自己的快捷键之前。
	if a.player == nil {
		a.handleFocusNav(c)
	}
	a.handleKeyboard(c)
	// 粒子的两个前置：这一帧能不能撒（档位 + 减少动态效果），以及上一场撒完没。
	a.debrisAllowed = currentLightLevel != lightWeak && currentLightLevel != lightOff &&
		!c.Preferences().ReduceMotion
	a.tickDebris(c.Now())
	if c.Vibrancy() {
		c.Root().Background(ui.Transparent)
	}
	ui.Box(c.Key("app-stage")).Fill().Children(func() {
		if a.player != nil {
			ui.Box(c.Key("player-stage")).Fill().Transition(transPlayerStage).Children(func() {
				a.playerScreen(c)
			})
		} else {
			ui.Box(c.Key("shell-stage")).Fill().Transition(transTabPage).Children(func() {
				a.shell(c)
			})
		}
		// 焦点光压在内容之上、粒子和窗口按钮之下。
		a.focusRingLayer(c)
		// 删行撒出来的粒子压在内核内容之上、窗口按钮之下。
		a.debrisLayer(c)
		// 无边框窗口：最小化/最大化/关闭由应用自己画，压在内容之上，
		// 播放页也保留（全屏时让位）。
		a.windowChrome(c)
	})
}

func (a *app) play() {
	a.linkErr = ""
	raw := cleanUserURL(a.rawURL)
	if magnet := extractMagnet(raw); magnet != "" {
		a.linkOpen = false
		a.playMagnetLink(magnet)
		return
	}
	if isMagnetLink(raw) {
		a.linkOpen = false
		a.playMagnetLink(strings.TrimSpace(raw))
		return
	}
	if isTorrentURL(raw) {
		a.linkOpen = false
		a.playTorrentLink(raw)
		return
	}
	if strings.HasPrefix(strings.ToLower(raw), "ed2k://") || extractEd2k(raw) != "" {
		a.linkErr = "暂不支持直接播放 eD2k 电驴链接，请改用磁力链接、网盘分享或 http/https 视频直链"
		return
	}
	if ref, ok := pan.ParseShareURL(raw); ok {
		if !ref.Provider.Supported() {
			a.linkErr = fmt.Sprintf("暂不支持直接播放%s分享链接（当前已内置夸克、UC、阿里云盘、百度网盘、115网盘、PikPak）", ref.Provider.Label())
			return
		}
		a.openPanShare(ref)
		return
	}
	if shareURL, _, ok := extractCloudShare(raw); ok {
		host := shareURL
		if u, err := url.Parse(shareURL); err == nil && u.Hostname() != "" {
			host = u.Hostname()
		}
		a.linkErr = fmt.Sprintf("暂不支持直接解析 %s 的分享链接（当前已内置夸克、UC、阿里云盘、百度网盘、115网盘、PikPak）", host)
		return
	}
	if a.playDirectURL(raw, playbackHeaders(a.referer, a.ua)) {
		a.linkOpen = false
		a.linkErr = ""
	} else if a.linkOpen {
		a.linkErr = a.status
		a.clearStatus()
	}
}

// playMagnetLink resolves a magnet with the built-in BT engine in the
// background and starts local range playback when metadata arrives. The link
// dialog closes while connecting; errors reopen it with the reason.
func (a *app) playMagnetLink(magnet string) {
	a.playMagnetLinkAt(magnet, -1)
}

// playMagnetLinkAt resolves a magnet (optionally starting from a chosen file
// index) and opens the built-in BT stream; the other video files in the same
// torrent become a playlist for continuous playback.
func (a *app) playMagnetLinkAt(magnet string, index int) {
	if a.bt == nil {
		a.bt = &btStreamer{}
	}
	name := magnetDisplayName(magnet)
	if name == "" {
		name = "磁力在线播放"
	}
	a.run(jobMagnetPlay, "解析磁力资源", func(ctx context.Context) (jobResult, error) {
		res, err := a.bt.openAt(ctx, magnet, index)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			a.linkOpen = false
			a.linkErr = ""
			a.startBTPlayback(res, magnet, "磁力在线播放", name)
		}}, nil
	}, func(err error) {
		a.linkOpen = true
		a.linkErr = jobError("解析磁力", err)
		a.clearStatus()
	})
}

// playTorrentLink 下载并解析 .torrent 种子文件，挑出最大的视频文件交给内置
// BT 引擎边下边播。失败时和磁力一样重新打开链接弹窗显示原因。
func (a *app) playTorrentLink(rawURL string) {
	a.playTorrentLinkAt(rawURL, -1)
}

// playTorrentLinkAt is playTorrentLink with an optional chosen file index.
func (a *app) playTorrentLinkAt(rawURL string, index int) {
	if a.bt == nil {
		a.bt = &btStreamer{}
	}
	name := torrentDisplayName(rawURL)
	a.run(jobMagnetPlay, "解析种子资源", func(ctx context.Context) (jobResult, error) {
		res, err := a.bt.openTorrentAt(ctx, rawURL, index)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			a.linkOpen = false
			a.linkErr = ""
			a.startBTPlayback(res, rawURL, "种子边下边播", name)
		}}, nil
	}, func(err error) {
		a.linkOpen = true
		a.linkErr = jobError("解析种子", err)
		a.clearStatus()
	})
}

// startBTPlayback starts a local BT stream and attaches every video in the
// torrent as a web-style playlist so next/auto-next and the 选集 panel work.
func (a *app) startBTPlayback(res btOpenResult, raw, line, fallback string) bool {
	display := strings.TrimSpace(res.Title)
	if display == "" {
		display = fallback
	}
	eps := a.bt.videoEpisodes(res.Hash)
	epNum, epName := 0, ""
	for _, ep := range eps {
		if ep.URL == res.StreamURL {
			epNum, epName = ep.Num, ep.Name
			break
		}
	}
	if epNum == 0 {
		epNum = 1
	}
	req := webPlayRequest{Title: display, Line: line, Episode: epName, URL: raw, Eps: eps, Ep: epNum}
	if !a.playWebStream(res.StreamURL, req) {
		a.status = strings.TrimSpace(line) + "播放失败"
		return false
	}
	a.playingWebStream = raw
	a.playingWebHash = res.Hash
	a.playingWebBT = true
	a.playingWebBTIndex = res.Index
	a.playingWebPage = ""
	a.playingWebList = nil
	a.startBTSpeedReport(res.Hash, res.Index, line, display)
	return true
}

// startBTSpeedReport 在边下边播开始几秒后采样一次真实速度，用 OSD 告诉用户
// 当前速度撑不撑得住正在看的画质；离开当前 BT 播放后不再打扰。
func (a *app) startBTSpeedReport(hash string, index int, line, name string) {
	if hash == "" || a.bt == nil {
		return
	}
	bt := a.bt
	go func() {
		sample := bt.sampleSpeedAt(hash, index, btSpeedWarmup, btSpeedWindow)
		if !sample.OK {
			return
		}
		msg := btSpeedMessage(name, sample)
		if msg == "" {
			return
		}
		apply := func() {
			if a.closed || !a.playingWeb || a.playingWebHash != hash || a.playingWebBTIndex != index {
				return
			}
			if line != "" && a.playingWebLine != "" && a.playingWebLine != line {
				return
			}
			a.showPlayerOSD(msg)
		}
		if a.dispatch != nil {
			a.dispatch(apply)
			return
		}
		apply()
	}()
}

func (a *app) closeCurrentPlayer() {
	a.closeShareDialog()
	a.episodeOpening = nil
	a.clearWebDAVPlayback()
	a.playingOpenListServer = ""
	a.resetSeekPreview()
	a.stopDanmaku()
	a.cancelJob(jobSubtitle)
	a.releaseRightKeyHold(a.player)
	if a.player != nil {
		a.player.Close()
		a.player = nil
	}
}

// adoptPlayer makes p the current player and resets the per-play state.
// Episode replacements close the old player here, once the new one opens.
func (a *app) adoptPlayer(p mediaPlayer) {
	a.closeCurrentPlayer()
	a.player = p
	a.resetPerVideoExtraState()
	a.applyPlayerPreferences(p)
	a.playbackWait = playbackWait{}
	a.playFailure = nil
	a.resetFailureUI()
	// A new episode starts with no flow yet, so the speed reads
	// neutral until the first sample a second later.
	a.speedAt = time.Time{}
	a.speedText = "—"
	a.speedLastLiveText = ""
	a.speedLastLiveAt = time.Time{}
	a.resumeAt, a.lastPosition = 0, 0
	a.resumeIssued = false
	a.panelOpen, a.panelTouched, a.panelSource = false, false, -1
	a.panelSkipOpen, a.panelWasShown, a.panelRevealEpisode, a.panelLastEpisodeKey = true, false, true, ""
	// 在选集面板里点了一集：新流起来之后把面板留在原位，方便连着换几集。
	if a.panelReopenAfterSwitch {
		a.panelOpen, a.panelTouched = true, true
		a.panelReopenAfterSwitch = false
	}
	a.clearPlayerOverlay()
	a.closePlayerPopovers()
	a.playerPointer = playerPointerState{}
	a.autoNextPending = false
	a.autoNextCanceled = false
	a.skipUndo = skipUndoState{}
	a.failoverUndo = failoverUndoState{}
	a.playerOSD = playerOSDState{}
	if a.muted {
		p.SetMuted(true)
	}
	a.episodeEnd = playbackEnd{}
	a.live.catchupProgram = nil
	a.playingDirectMPV = false
	a.playingDirectLive = false
	a.playingFile = false
	a.playingFilePath = ""
	a.playingName = ""
	a.clearPlayingMedia()
	a.clearPlayingSMB()
	a.clearPlayingWeb()
	a.localPlaylist = nil
	a.localPlaylistIdx = -1
	a.playingSource, a.playingEpisode = "", ""
	a.playingSourceIdx, a.playingEpisodeIdx = -1, -1
	a.playingStreams, a.playingStreamIdx = nil, 0
	a.playingURL, a.playingHeaders = "", nil
	a.pictureRepull = 0
	// 每个新播放器都盯一次解码错误：画面数据坏了要能自己跳过去或重拉。
	a.watchPictureHealth(p)
}

func (a *app) ensureProxy() (*proxy.Proxy, error) {
	if a.proxy != nil {
		return a.proxy, nil
	}
	p, err := proxy.Start(nil)
	if err != nil {
		return nil, err
	}
	p.SetM3U8Purify(!a.preferences.M3U8PurifyOff)
	a.proxy = p
	return p, nil
}

// openProxySession serves one playback stream on the shared loopback proxy
// using an isolated /s/<id>/... session so episode switches, line changes, and
// retries keep the existing upstream TCP/TLS connection pool warm while leaving
// the current player untouched until the replacement actually opens.
func (a *app) openProxySession(cfg proxy.SessionConfig, keepCurrent bool) bool {
	p, err := a.ensureProxy()
	if err != nil {
		a.status = "代理启动失败：" + err.Error()
		return false
	}
	oldSession := a.proxySession
	if !keepCurrent {
		a.closeCurrentPlayer()
		if oldSession != "" {
			p.RemoveSession(oldSession)
			a.proxySession = ""
			oldSession = ""
		}
	}
	sessID, localURL := p.RegisterSession(cfg)
	player, err := a.openMediaURL(localURL)
	if err != nil {
		p.RemoveSession(sessID)
		a.status = "无法打开：" + err.Error()
		a.syncNowPlaying()
		return false
	}
	a.adoptPlayer(player)
	a.playingURL, a.playingHeaders = cfg.URL, cfg.Headers
	if oldSession != "" && oldSession != sessID {
		p.RemoveSession(oldSession)
	}
	a.proxySession = sessID
	a.setSeekPreviewMedia(seekPreviewMedia{target: localURL})
	a.playingLive, a.playingDirect = false, false
	a.status = "正在播放"
	return true
}

// openPlaybackStream serves a stream through an isolated proxy session that
// preserves its filename extension and applies bounded range prefetch for
// non-HLS cloud-drive media.
func (a *app) openPlaybackStream(stream catalog.Stream, keepCurrent bool) bool {
	raw := strings.TrimSpace(stream.URL)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		a.status = "请输入 http 或 https 播放地址"
		return false
	}
	return a.openProxySession(proxy.SessionConfig{
		URL:      raw,
		Headers:  stream.Headers,
		Filename: stream.Filename,
		Prefetch: !stream.IsHLS,
	}, keepCurrent)
}

func (a *app) openMediaURL(localURL string) (mediaPlayer, error) {
	if a.open != nil {
		vp, err := a.open(localURL)
		if err != nil {
			return nil, err
		}
		return wrapSystemPlayer(vp), nil
	}
	if a.openMPV != nil {
		return a.openMPV(localURL, mpvplayer.OpenOptions{})
	}
	return openMediaWithFallback(localURL, mpvplayer.OpenOptions{}, video.OpenURL)
}

func (a *app) openMediaFile(path string, subtitles []string) (mediaPlayer, error) {
	if a.openLocal != nil {
		vp, err := a.openLocal(path)
		if err != nil {
			return nil, err
		}
		return wrapSystemPlayer(vp), nil
	}
	opts := mpvplayer.OpenOptions{Subtitles: subtitles}
	if a.openMPV != nil {
		return a.openMPV(path, opts)
	}
	return openMediaWithFallback(path, opts, video.Open)
}

func mpvOpenOptionsForHeaders(headers map[string]string) mpvplayer.OpenOptions {
	var opts mpvplayer.OpenOptions
	if len(headers) == 0 {
		return opts
	}
	extra := make(map[string]string, len(headers))
	for k, v := range headers {
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if k == "" || v == "" {
			continue
		}
		switch {
		case strings.EqualFold(k, "User-Agent"):
			opts.UserAgent = v
		case strings.EqualFold(k, "Referer"), strings.EqualFold(k, "Referrer"):
			opts.Referrer = v
		default:
			extra[k] = v
		}
	}
	if len(extra) > 0 {
		opts.Headers = extra
	}
	return opts
}

// playDirectMPVURL opens non-HTTP streaming protocols (such as RTSP/RTMP)
// directly with mygo-player (libmpv) and passes per-stream headers natively.
func (a *app) playDirectMPVURL(raw string, headers map[string]string) bool {
	raw = strings.TrimSpace(raw)
	if a.proxy != nil && a.proxySession != "" {
		a.proxy.RemoveSession(a.proxySession)
		a.proxySession = ""
	}
	a.closeCurrentPlayer()
	opts := mpvOpenOptionsForHeaders(headers)
	var (
		player mediaPlayer
		err    error
	)
	if a.openMPV != nil {
		player, err = a.openMPV(raw, opts)
	} else {
		player, err = openMPVPlayer(raw, opts)
	}
	if err != nil {
		a.status = "无法打开：" + err.Error()
		a.syncNowPlaying()
		return false
	}
	a.adoptPlayer(player)
	a.playingURL, a.playingHeaders = raw, headers
	a.setSeekPreviewMedia(seekPreviewMedia{target: raw, opts: opts})
	a.playingLive, a.playingDirect, a.playingDirectMPV = false, false, true
	a.status = "正在播放"
	return true
}

// playURL opens HTTP media through the proxy. The caller publishes Now
// Playing after assigning the episode, channel or direct-play state.
func (a *app) playURL(raw string, headers map[string]string) bool {
	return a.openPlaybackURL(raw, headers, false)
}

// openPlaybackURL serves HTTP media on the shared loopback proxy so episode
// switches, line changes, and retries keep the upstream TCP/TLS connection pool
// warm. Replacement opens stage headers under an isolated /u?sid=... session so
// the current player stays unaffected until the new stream actually opens.
func (a *app) openPlaybackURL(raw string, headers map[string]string, keepCurrent bool) bool {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		a.status = "请输入 http 或 https 播放地址"
		return false
	}
	p, err := a.ensureProxy()
	if err != nil {
		a.status = "代理启动失败：" + err.Error()
		return false
	}
	oldSession := a.proxySession
	var sessID, localURL string
	if keepCurrent {
		sessID, localURL = p.RegisterWrapSession(raw, headers)
	} else {
		a.closeCurrentPlayer()
		if oldSession != "" {
			p.RemoveSession(oldSession)
			a.proxySession = ""
			oldSession = ""
		}
		p.SetHeadersFor(raw, headers)
		localURL = p.Wrap(raw)
	}
	player, err := a.openMediaURL(localURL)
	if err != nil {
		if sessID != "" {
			p.RemoveSession(sessID)
		}
		a.status = "无法打开：" + err.Error()
		a.syncNowPlaying()
		return false
	}
	a.adoptPlayer(player)
	a.playingURL, a.playingHeaders = raw, headers
	if keepCurrent {
		p.SetHeadersFor(raw, headers)
	}
	if oldSession != "" && oldSession != sessID {
		p.RemoveSession(oldSession)
	}
	a.proxySession = sessID
	a.setSeekPreviewMedia(seekPreviewMedia{target: localURL})
	a.playingLive, a.playingDirect = false, false
	a.status = "正在播放"
	return true
}

func playbackHeaders(referer, ua string) map[string]string {
	h := map[string]string{}
	if v := strings.TrimSpace(referer); v != "" {
		h["Referer"] = v
	}
	if v := strings.TrimSpace(ua); v != "" {
		h["User-Agent"] = v
	}
	return h
}

// shouldHideOnClose reports whether closing the main window hides it
// instead of closing: macOS keeps the app running with no window, but a
// quit in progress must let the window close so the cleanup in close
// runs and the process can exit.
func shouldHideOnClose(goos string, quitting bool) bool {
	return goos == "darwin" && !quitting
}

// shouldShowOnActivate reports whether re-activating the app (a Dock
// icon click on macOS) brings the main window back: only when no window
// is visible, which is the state close-to-hide leaves behind.
func shouldShowOnActivate(goos string, hasVisibleWindows bool) bool {
	return goos == "darwin" && !hasVisibleWindows
}

// showMainWindow brings the main window forward: Restore un-minimizes
// it and Show shows and focuses it. A hidden window (macOS
// close-to-hide) comes back with its page and state intact. Without
// a real window (headless tests assign a zero Window) it is a no-op:
// Restore and Show wait on the MyGo event loop, which never runs
// there, so calling them would block forever.
func (a *app) showMainWindow() {
	if w := a.window; w != nil && a.windowReady {
		w.Restore()
		w.Show()
		w.Focus()
	}
}

// pauseForWindowHide pauses playback and saves progress when the main
// window hides instead of closing (macOS). The player and page state
// stay, so showing the window again resumes where playback left off;
// only the sound stops.
func (a *app) pauseForWindowHide() {
	if a.player != nil {
		if a.player.Playing() {
			a.player.Pause()
		}
		// Persist the current position once playback and any resume seek settle.
		if a.player.Ready() && a.player.Err() == nil && a.playFailure == nil &&
			a.resumeAt == 0 && !a.autoNextPending {
			a.recordHistory(a.player, time.Now())
		}
	}
	a.flushHistory()
	a.syncNowPlayingState()
}

func main() {
	// An elevated helper only changes the system DNS and reports back; it must
	// run before the single-instance lock so it never forwards to the app.
	if handleDNSCommand() {
		return
	}
	// One instance only, before touching any state: a file opened with
	// the app, or a zhangping:// link clicked, while zhangping runs must reach
	// the running instance instead of starting another one that would
	// read and write the same history. The second instance forwards its
	// command line to the first and exits here.
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	// 旧版程序文件名 / 数据目录自动迁移：Zhangping.exe -> 幕光匣.exe，
	// %APPDATA%\zhangping 等旧目录 -> %APPDATA%\幕光匣，并带走 WebView2 登录态。
	migrateLegacyExecutable()
	migrateBrandData()
	// A portable folder installs itself on first launch: the data directory is
	// linked to the resources next to the executable and the source paths are
	// rewritten for this machine.
	bootstrapInstall()
	// 旧版本的应用标识 com.zhangping.desktop 还留在开机启动项和文件关联里，
	// 读偏好之前先搬到新标识 com.muguangxia.desktop，启动项就能接着用。
	migrateLegacyIdentity()
	// 「启动时最小化到托盘」得在 NewWindow 前读出来，否则窗口会先弹出来
	// 再藏回去，白闪一下；只多读一个很小的 preferences.json。
	startMinimized := startupStartMinimized()
	// 片源缓存和 SMB 索引可能有几百 KB，趁 MyGo 还在起窗口、主题还没落定的
	// 这段时间在后台解成结构体，等首帧出来再同步灌进去。
	startup := preloadStartup()
	// The app speaks Chinese: MyGo's own strings (the text field menus of
	// the address bar among them) come from the bundled zh-Hans catalog.
	// The language must be listed as one the app is written in, or
	// SetLocale falls back to the only one there is, English.
	mygo.App.SetLanguages("zh-Hans")
	mygo.App.SetLocale("zh-Hans")
	// Zhangping always uses a unified cinema dark appearance across all pages,
	// regardless of the OS light/dark setting.
	mygo.Theme.SetSource(mygo.ThemeDark)
	// The interface is drawn for a desktop sitting further from the eye than a
	// laptop: text and icons go up a notch so the channel strip, the programme
	// panel and the sidebar stay readable at 100% scaling.
	ui.SetTextScale(uiTextScale)
	ui.SetIconScale(uiIconScale)
	a := &app{autoNext: true, persist: true}
	// 搜索框除了台名也认节目名（「新闻联播」「焦点访谈」直接找正在播的台），
	// 节目单在 app 手里，所以把取标题的回调交给直播页。
	a.live.programTitle = a.liveProgramTitleOf
	a.localPoster.workerURL = posterWorkerURL
	a.initUpdates()
	a.notify = postNotification
	a.addRecent = mygo.App.AddRecentDocument
	a.nowPlaying = mygo.NowPlaying
	a.playbackPower.keepAwake = mygo.Power.KeepAwake
	a.setOpenAtLogin = mygo.App.SetOpenAtLogin
	// 网站视图里的解析面板通过这个桥把线路交给播放器、把磁力交给下载器。
	mygo.Bind(&webBridge{a: a})
	// System entry points. All are registered before Run so a file or
	// link that launched the app is delivered too; the handlers queue
	// with deferUntilReady when the window does not exist yet.
	mygo.App.OnOpenFile(func(path string) {
		a.deferUntilReady(func() { a.openLocalFile(path) })
	})
	mygo.App.OnOpenURL(func(raw string) {
		a.deferUntilReady(func() { a.handleDeepLink(raw) })
	})
	mygo.App.OnNotificationClick(func(id string) {
		a.deferUntilReady(func() { a.handleNotificationClick(id) })
	})
	mygo.App.OnDidBecomeActive(func() { mygo.ClearNotifications() })
	mygo.App.OnSecondInstance(func(args []string, workingDir string) {
		// The forwarded file or link reaches OnOpenFile/OnOpenURL
		// after this; bring the window forward first.
		a.showMainWindow()
	})
	// macOS close-to-hide: a quit closes every window through OnClose,
	// so track it here — set before the windows close, cleared if the
	// quit is canceled — and let the window close for real while it
	// runs. Clicking the Dock icon with no visible window brings the
	// hidden main window back.
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) { a.quitting = true })
	mygo.App.OnQuitCanceled(func() { a.quitting = false })
	mygo.App.OnActivate(func(hasVisibleWindows bool) {
		if shouldShowOnActivate(runtime.GOOS, hasVisibleWindows) {
			a.showMainWindow()
		}
	})
	mygo.NowPlaying.OnCommand(func(cmd mygo.MediaCommand, position time.Duration) {
		a.handleMediaCommand(cmd, position)
	})
	// Claim muguangxia:// (and the legacy zhangping://) scheme for this install.
	// It is declared in mygo.json (urlSchemes), so the built .app lists it in
	// Info.plist and the Windows installer registers it; registering at launch
	// makes the app the default handler.
	if !mygo.IsDev() {
		_ = mygo.App.RegisterURLScheme("muguangxia")
		_ = mygo.App.RegisterURLScheme("zhangping")
	}
	mygo.App.WhenReady(func() {
		// The window asks for the language it shows as it is made, so set it
		// here, once the app is ready, and not only at startup.
		mygo.App.SetLocale("zh-Hans")
		startW, startH := defaultWindowSize()
		opts := mygo.WindowOptions{
			Title:     "幕光匣",
			Width:     startW,
			Height:    startH,
			MinWidth:  640,
			MinHeight: 420,
			// 无边框窗口：内容铺满整个窗口矩形。带隐藏标题栏的窗口会留一圈
			// 8px 的非客户区（Windows 的缩放热区），那块不归应用绘制，是透明的，
			// 底下是什么就透出什么——压在动画页面上时，窗口四周就有一圈跟着跳
			// 的光影。FullBleed 让客户区连这圈缩放边一起吃掉，缩放交给窗口边缘
			// 的热区，内容真正画到窗口边缘。
			Frameless:         true,
			FullBleed:         true,
			HideWindowButtons: false,
			BackgroundColor:   "#0b1530",
			Vibrancy:          mygo.VibrancyNone,
			// 开机自启/启动时最小化到托盘：先不显示主窗口，托盘建好后再决定
			// 是留给托盘还是（托盘不可用时）立刻显示出来。
			Hidden:  startMinimized,
			Content: ui.View(a.view),
		}
		// 上次退出时的位置和大小优先于按屏幕算出来的默认值。
		if rect, maximized, ok := a.restoreWindowRect(); ok {
			opts.X, opts.Y = rect.X, rect.Y
			opts.Width, opts.Height = rect.Width, rect.Height
			opts.Maximized = maximized
		}
		win := mygo.NewWindow(opts)
		a.window = win
		a.windowReady = true
		applyWindowIcon()
		// 托盘要在窗口之后建：右键菜单和单击恢复都要用到主窗口。
		a.createTray()
		if startMinimized {
			if a.tray == nil {
				// 托盘不可用（例如 Linux 没装 AppIndicator）时不能让用户
				// 对着一个永远不出现的窗口干等，直接把主界面显示出来。
				win.Show()
			} else if !mygo.App.WasOpenedAtLogin() {
				// 手动启动却直接收进托盘时给一句提示；开机自启保持安静。
				// 用包级 postNotification 从后台 goroutine 发，不阻塞首帧。
				go postNotification(trayStartNotificationID, "幕光匣已在后台运行", "点击任务栏托盘图标打开主界面；互传、下载和手机遥控会继续工作。")
			}
		}
		a.dispatch = win.Update
		// 缓存都等首帧出来再读：片源、直播、画质和延时记录加起来几百 KB，
		// 在窗口显现前同步解析会让主题闪一下再卡住。先让窗口按骨架画出来，
		// 下一帧再把数据灌进去。
		time.AfterFunc(40*time.Millisecond, func() {
			win.Update(func() {
				if a.closed {
					return
				}
				a.restoreStartupState(startup)
			})
		})
		if runtime.GOOS == "windows" {
			// The content under the caption buttons always has a dark background.
			win.SetWindowButtonsTheme(mygo.ThemeDark)
			fitMainWindow(win)
			win.OnUnmaximize(func() { win.Update(func() { fitMainWindow(win) }) })
		}
		a.setFullScreen(win.IsFullScreen())
		win.OnFileDrop(func(e *mygo.FileDropEvent) {
			if e == nil || len(e.Paths) == 0 {
				return
			}
			paths := append([]string(nil), e.Paths...)
			win.Update(func() {
				if a.closed {
					return
				}
				// 互传页上拖进来的是「要发给手机」的文件，别当视频打开。
				if a.route() == routeShare {
					a.addShareFiles(paths)
					return
				}
				a.handleDroppedFiles(paths)
			})
		})
		win.OnEnterFullScreen(func() { win.Update(func() { a.setFullScreen(true) }) })
		win.OnLeaveFullScreen(func() {
			win.Update(func() {
				a.setFullScreen(false)
				if runtime.GOOS == "windows" {
					fitMainWindow(win)
				}
			})
		})
		win.OnClosed(a.close)
		// 窗口位置：拖动/缩放停稳后记一次，退出时再记一次（见 window_rect.go）。
		win.OnMove(func() { win.Update(func() { a.noteWindowRect() }) })
		win.OnResize(func() { win.Update(func() { a.noteWindowRect() }) })
		mygo.App.OnBeforeQuit(func(*mygo.QuitEvent) { a.saveWindowRect() })
		// 关闭主窗口：macOS 保持「关窗不退出」；Windows/Linux 参考 MoeKoe Music
		// 的做法，默认把窗口收进托盘继续在后台跑（互传、下载、手机遥控不断），
		// 正在播放的视频暂停并保存进度。只有托盘不可用、用户关了这项设置，或在
		// 真正退出/重启时才让窗口真正关闭。
		win.OnClose(func(e *mygo.CloseEvent) {
			if !a.shouldHideMainWindowOnClose() {
				return
			}
			e.PreventDefault()
			win.Update(func() {
				a.pauseForWindowHide()
				win.Hide()
			})
		})
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

type startupData struct {
	ready   sync.WaitGroup
	sources startupSources
	shares  startupSMB
}

// Decode the two potentially large local caches while MyGo starts. Neither
// reader touches the window or starts network work.
func preloadStartup() *startupData {
	data := &startupData{}
	data.ready.Go(func() { data.sources = readStartupSources(savedSourcePath()) })
	data.ready.Go(func() { data.shares = readStartupSMB("") })
	return data
}

// restoreStartupState loads the caches after the window's first frame, so
// opening the app shows its skeleton immediately instead of stalling on a few
// hundred kilobytes of JSON while the theme is still settling.
func (a *app) restoreStartupState(data *startupData) {
	var timing *os.File
	if path := os.Getenv("XM_STARTUP_TIMING"); path != "" {
		if file, err := os.Create(path); err == nil {
			timing = file
			defer timing.Close()
		}
	}
	total := time.Now()
	step := func(name string, fn func()) {
		start := time.Now()
		fn()
		if timing != nil {
			fmt.Fprintf(timing, "%6dms  %s\n", time.Since(start).Milliseconds(), name)
		}
	}
	step("ads", startWebAdRules)
	step("ad-watcher", a.startAdWatcher)
	step("updates", a.watchUpdates)
	step("discovery", a.initDiscovery)
	step("history", a.restoreHistory)
	step("favorites", a.restoreFavorites)
	step("live-state", a.restoreLiveState)
	step("search-history", a.restoreSearchHistory)
	step("latency", a.restoreLatency)
	step("quality", a.restoreQuality)
	step("live-quality", a.restoreLiveQuality)
	step("site-health", a.restoreSiteHealth)
	step("slow-sites", a.restoreSlowSites)
	step("site-cleanup", a.restoreSiteCleanup)
	step("auto-clean", func() { a.maybeAutoCleanSites(false) })
	step("preferences", a.restorePreferences)
	step("auto-start", a.syncAutoStartEntry)
	step("auto-update", a.startAutoUpdateWatcher)
	step("clipboard", a.startClipboardWatch)
	step("share", a.restoreShare)
	step("remote", a.startRemoteServer)
	step("localsend", a.startLocalSend)
	step("lanshare", a.startLanShare)
	// 上次若被强杀或崩了，退出清理没跑成：WebView2 起来之前先收一次
	// 能再生的缓存（bt-cache、页面缓存、过期日志）。
	step("cleanup", func() { cleanupAtStartup(a.userDataDir()) })
	step("downloads", a.restoreDownloads)
	step("download-hygiene", a.downloadHygieneHint)
	step("web-sites", a.restoreWebSites)
	step("series-skips", a.restoreSeriesSkips)
	step("source-memory", a.restoreSourceMemory)
	step("pan-credentials", a.restorePanCredentials)
	step("media-servers", a.restoreMediaServers)
	// 预读在后台已经跑了一整段时间，这里只是等它收尾；没预读到的（配置
	// 目录读失败之类）走同一个 apply，错误照样进 status。
	data.ready.Wait()
	step("smb", func() { a.applyStartupSMB(data.shares) })
	step("webdav", a.restoreWebDAV)
	step("open-list", a.restoreOpenList)
	step("saved-source", func() { a.applyStartupSources(data.sources) })
	step("pending", a.drainPending)
	if timing != nil {
		fmt.Fprintf(timing, "%6dms  TOTAL\n", time.Since(total).Milliseconds())
	}
}

// MyGo can center an oversized window outside the Windows work area or
// restore a saved rectangle that is only partially visible.
func fitMainWindow(win *mygo.Window) {
	if win.IsMaximized() || win.IsFullScreen() {
		return
	}
	bounds := win.Bounds()
	work := mygo.Screen.DisplayMatching(bounds).WorkArea
	if fitted := windowBoundsInWorkArea(bounds, work); fitted != bounds {
		win.SetBounds(fitted)
	}
}

func windowBoundsInWorkArea(bounds, work mygo.Rectangle) mygo.Rectangle {
	if work.Width <= 0 || work.Height <= 0 || bounds.Width <= 0 || bounds.Height <= 0 {
		return bounds
	}
	bounds.Width = min(bounds.Width, work.Width)
	bounds.Height = min(bounds.Height, work.Height)
	bounds.X = min(max(bounds.X, work.X), work.X+work.Width-bounds.Width)
	bounds.Y = min(max(bounds.Y, work.Y), work.Y+work.Height-bounds.Height)
	return bounds
}
