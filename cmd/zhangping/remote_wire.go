package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"zhangping/internal/config"
	"zhangping/internal/iptv"
	"github.com/egoist/mygo/ui"
)

// startRemoteServer 在启动时把遥控服务挂起来。开不起来不影响主程序，
// 只把原因记在服务里，界面上的卡片会显示出来；上次关了开关就不开。
func (a *app) startRemoteServer() {
	a.remoteEnabled = !a.preferences.RemoteOff
	if !a.remoteEnabled {
		return
	}
	a.startRemoteListening()
}

// startRemoteListening 只负责把端口监听起来，开关和偏好由调用方管。
func (a *app) startRemoteListening() error {
	_, err := a.remote.start(a.remoteHooksForServer())
	if err == nil {
		a.applyPreferredRemoteHost()
	}
	if err != nil {
		a.remote.lastErr = err.Error()
	}
	return err
}

// applyPreferredRemoteHost 一开机就挑好地址，尽量不用人管：
// 上次那台手机所在网段 > 上次手工选的 > 默认（Wi-Fi 优先）。手机网段排
// 在最前，是为了换网络后能自己纠回来，不被旧的手工选择带偏。
func (a *app) applyPreferredRemoteHost() {
	hosts := a.remote.hostsNow()
	if len(hosts) == 0 {
		return
	}
	if client := a.preferences.RemoteClient; client != "" {
		if prefix := ipPrefix24(client); prefix != "" {
			for _, host := range hosts {
				if ipPrefix24(host.IP) == prefix {
					a.remote.useHost(host.IP)
					return
				}
			}
		}
	}
	if saved := a.preferences.RemoteHost; saved != "" {
		for _, host := range hosts {
			if host.IP == saved {
				a.remote.useHost(saved)
				return
			}
		}
	}
	// 都没有就用默认那个（lanHosts 已经把 Wi-Fi 排在最前）。
}

// ipPrefix24 取前三段，用来判断两个地址是不是在同一个 /24 网段。
func ipPrefix24(ip string) string {
	parts := strings.Split(strings.TrimSpace(ip), ".")
	if len(parts) != 4 {
		return ""
	}
	return parts[0] + "." + parts[1] + "." + parts[2]
}

// remoteLocalHit 手机每次连上来都会走一遍：这次落在这块网卡上，说明
// 这个地址手机能到，界面就默默切过来，下次开机也用它。
func (a *app) remoteLocalHit(ip string) {
	if ip == "" || ip == a.remote.currentHost() {
		return
	}
	dispatch := a.dispatch
	apply := func() {
		if a.closed {
			return
		}
		a.remote.useHost(ip)
		if a.remote.currentHost() != ip {
			return
		}
		a.preferences.RemoteHost = ip
		a.remoteQR = nil
		a.remoteQRURL = ""
		a.setNotice("手机连上了，遥控地址已自动切到 " + ip)
		_ = a.savePreferences()
	}
	if dispatch == nil {
		apply()
		return
	}
	dispatch(apply)
}

// remotePickHost 手工换一块网卡的地址：自动挑错了才用得上。
func (a *app) remotePickHost(ip string) {
	if ip == a.remote.currentHost() {
		return
	}
	a.remote.useHost(ip)
	if a.remote.currentHost() != ip {
		return
	}
	a.preferences.RemoteHost = ip
	a.remoteManualHost = ip
	a.remoteQR = nil
	a.remoteQRURL = ""
	a.setNotice("遥控地址换成 " + ip)
	_ = a.savePreferences()
}

// setRemoteEnabled 是界面上那颗开关：开就监听、关就彻底停掉端口，
// 同时记住这次的选择，下次启动照做。开关已经把 a.remoteEnabled 翻过
// 来了，这里只做「让它和真实监听状态一致」。
func (a *app) setRemoteEnabled() {
	on := a.remoteEnabled
	if on == a.remote.runningNow() {
		a.preferences.RemoteOff = !on
		_ = a.savePreferences()
		return
	}
	a.preferences.RemoteOff = !on
	a.remoteQR = nil
	a.remoteQRURL = ""
	if on {
		if err := a.startRemoteListening(); err != nil {
			a.setNotice("遥控服务没起来：" + err.Error())
		} else {
			a.setNotice("手机遥控已开启，手机扫二维码就能连上")
		}
	} else {
		a.remote.stop()
		a.setNotice("手机遥控已关闭，手机上已经打不开了")
	}
	_ = a.savePreferences()
}

// remoteClientConnected 在一台手机第一次连上时把提示弹到电脑上：
// 谁连的、从哪个地址来的，都写清楚，出了问题能马上发现。
func (a *app) remoteClientConnected(client remoteClient) {
	dispatch := a.dispatch
	show := func() {
		a.remoteLastClient = client
		a.setNotice("手机已连上遥控：" + client.Label + " · " + client.IP)
		// 记住这台手机的网段：下次开机优先选和它同一个网的地址。
		if client.IP != "" && ipPrefix24(client.IP) != ipPrefix24(a.preferences.RemoteClient) {
			a.preferences.RemoteClient = client.IP
			_ = a.savePreferences()
		}
	}
	if dispatch == nil {
		show()
		return
	}
	dispatch(show)
}

// remoteCurrentKindLabel 说清楚现在用的是哪块网卡的地址，界面上不摆 IP。
func (a *app) remoteCurrentKindLabel() string {
	current := a.remote.currentHost()
	for _, host := range a.remote.hostsNow() {
		if host.IP == current {
			return remoteHostKindLabel(host.Kind)
		}
	}
	return "本机"
}

// remoteQRImage 生成 / 复用手机地址的二维码：地址没变就用上次那张，
// 不然每帧都重新编码一遍二维码。
func (a *app) remoteQRImage(addr string) ui.ImageSource {
	if addr == "" {
		return nil
	}
	if a.remoteQR != nil && a.remoteQRURL == addr {
		return a.remoteQR
	}
	src, err := remoteQRBitmap(addr)
	if err != nil {
		return nil
	}
	a.remoteQR = src
	a.remoteQRURL = addr
	return src
}

// 遥控与播放器之间的桥：HTTP 协程只解析请求，真正的动作一律回到主线程做，
// 播放器、界面状态都不跨协程碰。
func (a *app) remoteHooksForServer() remoteHooks {
	return remoteHooks{
		State:       a.remoteState,
		Command:     a.remoteCommand,
		PlayURL:     a.remotePlayURL,
		PlayChannel: a.remotePlayChannel,
		Channels:    a.remoteChannels,
		AddSource:   a.remoteAddSource,
		Search:      a.remoteVODSearch,
		OpenTitle:   a.remoteOpenTitle,
		TitleState:  a.remoteTitleState,
		PlayEpisode: a.remotePlayEpisode,
		Share:       &a.share,
		Connected:   a.remoteClientConnected,
		LocalHit:    a.remoteLocalHit,
		LiveChannels:   a.mobileChannels,
		ResolveEpisode: a.mobileResolve,
		ProgressSave:   a.mobileSaveProgress,
		ProgressList:   a.mobileProgressList,
		FavoriteList:   a.mobileFavorites,
		FavoriteSet:    a.mobileSetFavorite,
		ShareList:      a.mobileShareList,
		ShareSave:      a.mobileShareSave,
	}
}

// onRemote 把一件事挪到主线程执行并等它做完：手机点了按钮，得知道成没成。
func (a *app) onRemote(fn func()) error {
	dispatch := a.dispatch
	if dispatch == nil {
		fn()
		return nil
	}
	done := make(chan struct{})
	dispatch(func() {
		defer close(done)
		fn()
	})
	select {
	case <-done:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("电脑端没有响应")
	}
}

func (a *app) remoteState() remoteState {
	st := remoteState{}
	if a.closed {
		st.Error = "窗口已关闭"
		return st
	}
	_ = a.onRemote(func() {
		if a.player != nil {
			st.Playing = a.player.Playing()
			st.Position = a.player.Position().Seconds()
			st.Duration = a.player.Duration().Seconds()
			st.Volume = a.player.Volume()
			if err := a.player.Err(); err != nil {
				st.Error = err.Error()
			}
		}
		// 没在播的时候 nowPlayingTitle 会退到「直链播放」这类占位说法，
		// 手机上该显示「未在播放」，别让占位词冒充片名。
		if a.player != nil && (st.Playing || st.Duration > 0) {
			st.Title = a.nowPlayingTitle()
			st.Live = a.playingLive
		}
		if a.player == nil {
			st.Volume = a.preferences.Volume
		}
		st.Channels = len(a.live.channels)
	})
	return st
}

func (a *app) remoteCommand(cmd string, value float64) error {
	if a.closed {
		return errors.New("窗口已关闭")
	}
	var inner error
	if err := a.onRemote(func() {
		if a.player == nil {
			inner = errors.New("电脑上还没开始播放")
			return
		}
		switch strings.ToLower(strings.TrimSpace(cmd)) {
		case "toggle":
			if a.player.Playing() {
				a.player.Pause()
			} else {
				a.player.Play()
			}
		case "play":
			a.player.Play()
		case "pause":
			a.player.Pause()
		case "stop":
			a.closeCurrentPlayer()
		case "volume":
			if value < 0 {
				value = 0
			}
			if value > 1 {
				value = 1
			}
			a.player.SetVolume(value)
			// 静音状态下动音量，先把静音解掉，否则拖了滑块没声音。
			if a.muted && value > 0 {
				a.muted = false
			}
		case "seek":
			if value < 0 {
				value = 0
			}
			a.player.Seek(time.Duration(value * float64(time.Second)))
		default:
			inner = fmt.Errorf("不认识的指令：%s", cmd)
		}
	}); err != nil {
		return err
	}
	return inner
}

func (a *app) remotePlayURL(raw string) error {
	raw = cleanUserURL(raw)
	if raw == "" {
		return errors.New("地址为空")
	}
	var opened bool
	if err := a.onRemote(func() { opened = a.playURL(raw, nil) }); err != nil {
		return err
	}
	if !opened {
		return errors.New("这个地址打不开，检查一下链接是否还有效")
	}
	return nil
}

func (a *app) remotePlayChannel(index int) error {
	var inner error
	if err := a.onRemote(func() {
		if index < 0 || index >= len(a.live.channels) {
			inner = errors.New("没有这个频道，先在电脑上刷新直播列表")
			return
		}
		a.playLiveChannel(index, 0)
		a.switchTab(routeLive)
	}); err != nil {
		return err
	}
	return inner
}

func (a *app) remoteChannels() []remoteChannel {
	list := make([]remoteChannel, 0, 64)
	_ = a.onRemote(func() {
		// 手机上要切台，但频道表是按需加载的：还没加载过就先催一下，
		// 十秒内只催一次，免得每次轮询都重新拉一遍直播列表。
		if len(a.live.channels) == 0 && len(a.live.sources) > 0 && time.Since(a.remoteChannelsAt) > 10*time.Second {
			a.remoteChannelsAt = time.Now()
			if a.live.selectedSource < 0 || a.live.selectedSource >= len(a.live.sources) {
				a.live.selectedSource = 0
			}
			a.loadLiveSource(a.live.selectedSource)
		}
		limit := len(a.live.channels)
		if limit > 500 {
			limit = 500
		}
		for i := 0; i < limit; i++ {
			ch := a.live.channels[i]
			list = append(list, remoteChannel{Index: i, Name: ch.Name, Group: ch.Group})
		}
	})
	return list
}

// remoteAddSource 处理手机传上来的地址：先认它是不是已经在用，再把内容读出来
// 判断是影视配置还是直播源，加进去之后回一句里面有多少东西。
func (a *app) remoteAddSource(raw string) remoteReport {
	raw = cleanUserURL(raw)
	if raw == "" {
		return remoteReport{Err: "地址为空"}
	}
	if kind := a.knownSourceKind(raw); kind != "" {
		return remoteReport{Kind: kind, Duplicate: true, Detail: "这个地址已经在用了，换个新的试试"}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// 影视配置优先：TVBox 配置里可能同时带直播，但用户投它多半是要片库。
	doc, readErr := config.Read(ctx, raw, nil)
	if readErr == nil {
		sites, pan := countConfigSites(doc)
		if sites > 0 || len(doc.Lines) > 0 {
			report := remoteReport{Kind: "vod", Detail: fmt.Sprintf("%d 个站点", sites)}
			if pan > 0 {
				report.Detail += fmt.Sprintf("（网盘站 %d 个）", pan)
			}
			if err := a.onRemote(func() { a.applyConfigFull(raw, doc, false, false, true, "") }); err != nil {
				return remoteReport{Err: err.Error()}
			}
			return report
		}
		if len(doc.Lives) > 0 {
			sources := doc.Lives
			if err := a.onRemote(func() { a.applyLiveImport(raw, sources, false) }); err != nil {
				return remoteReport{Err: err.Error()}
			}
			return remoteReport{Kind: "live", Detail: fmt.Sprintf("%d 个直播来源", len(sources))}
		}
	}

	liveDoc, liveErr := config.Load(ctx, raw, "", nil)
	if liveErr == nil && len(liveDoc.Lives) > 0 {
		sources := liveDoc.Lives
		if err := a.onRemote(func() { a.applyLiveImport(raw, sources, false) }); err != nil {
			return remoteReport{Err: err.Error()}
		}
		detail := fmt.Sprintf("%d 个直播来源", len(sources))
		if channels := countLiveChannels(ctx, sources); channels > 0 {
			detail += fmt.Sprintf("，%d 个频道", channels)
		}
		return remoteReport{Kind: "live", Detail: detail}
	}

	switch {
	case readErr != nil && liveErr != nil:
		return remoteReport{Err: "这个地址读不出来：" + liveErr.Error()}
	case liveErr != nil:
		return remoteReport{Err: "这个地址里没有影视站点也没有直播频道"}
	default:
		return remoteReport{Err: "这个地址里没有内容，可能是空配置"}
	}
}

// countConfigSites 数站点和网盘站，只统计能用的类型（jar 爬虫本站不支持）。
func countConfigSites(doc *config.Config) (sites, pan int) {
	if doc == nil {
		return 0, 0
	}
	for _, site := range doc.Sites {
		if site.Kind.Unsupported() {
			continue
		}
		sites++
		if isPanSiteKind(site.Kind) {
			pan++
		}
	}
	return sites, pan
}

// countLiveChannels 取第一个能读的直播源数一下频道，读不出来就报 0，
// 不因为数不出来就把整次添加判失败。
func countLiveChannels(ctx context.Context, sources []iptv.Source) int {
	for _, source := range sources {
		playlist, err := config.LivePlaylist(ctx, source, nil)
		if err != nil {
			continue
		}
		if len(playlist.Channels) > 0 {
			return len(playlist.Channels)
		}
	}
	return 0
}

// knownSourceKind 判断这个地址是不是已经在用：正在用的影视配置、正在用的
// 直播源、以及备用源列表都算。
func (a *app) knownSourceKind(raw string) string {
	target := normalizeSourceURL(raw)
	if target == "" {
		return ""
	}
	var kind string
	_ = a.onRemote(func() {
		switch {
		case normalizeSourceURL(a.browser.configURL) == target:
			kind = "vod"
		case normalizeSourceURL(a.live.url) == target:
			kind = "live"
		default:
			for _, profile := range a.sourceProfiles.VODProfiles {
				if normalizeSourceURL(profile.URL) == target {
					kind = "vod"
					return
				}
			}
			for _, profile := range a.sourceProfiles.LiveProfiles {
				if normalizeSourceURL(profile.URL) == target {
					kind = "live"
					return
				}
			}
		}
	})
	return kind
}

// normalizeSourceURL 只做「同一个地址」的判断：忽略大小写、末尾斜杠和
// 查询串顺序，别的一律不动——地址里的路径是有意义的。
func normalizeSourceURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return strings.ToLower(strings.TrimRight(raw, "/"))
	}
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Scheme = strings.ToLower(parsed.Scheme)
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	parsed.RawQuery = parsed.Query().Encode()
	return parsed.String()
}