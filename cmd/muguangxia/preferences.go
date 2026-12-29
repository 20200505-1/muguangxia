package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

type subtitlePreferences struct {
	Scale         float64 `json:"scale"`
	Pos           int     `json:"pos"`
	PreferChinese bool    `json:"prefer_chinese"`
	ASSRTToken    string  `json:"assrt_token,omitempty"`
}

func defaultSubtitlePreferences() subtitlePreferences {
	return subtitlePreferences{Scale: 1.0, Pos: 100, PreferChinese: true}
}

func (p subtitlePreferences) normalized() subtitlePreferences {
	if math.IsNaN(p.Scale) || p.Scale < 0.5 || p.Scale > 2.0 {
		p.Scale = 1.0
	}
	if p.Pos < 50 || p.Pos > 100 {
		p.Pos = 100
	}
	p.ASSRTToken = strings.TrimSpace(p.ASSRTToken)
	return p
}

type playerPreferences struct {
	Volume    float64             `json:"volume"`
	Rate      float64             `json:"rate"`
	AutoNext  bool                `json:"auto_next"`
	Danmaku   danmakuPreferences  `json:"danmaku"`
	Subtitle  subtitlePreferences `json:"subtitle"`
	TMDBToken string              `json:"tmdb_token,omitempty"`
	// SharePage 是分享卡片二维码的默认落点（下载页/官网）。网盘分享来的片子会用
	// 那条分享链接、磁力任务来的用磁力链接，都轮不上它时才用这里的地址。
	SharePage string `json:"share_page,omitempty"`

	DisableAutoLocalPoster bool `json:"disable_auto_local_poster,omitempty"`
	DisableAutoFailover    bool `json:"disable_auto_failover,omitempty"`
	// PinControls 记住控制条上那颗图钉：钉住就一直显示，不跟着鼠标跑。
	PinControls bool `json:"pin_controls,omitempty"`

	// NavOrder 记住侧栏菜单被拖成的顺序：存 routeKind 的数值，用逗号连着，缺的条目按默认顺序补在后面。
	NavOrder string `json:"nav_order,omitempty"`

	// Theme 记住界面主题：lx（深空蓝，默认）、cinema（影院深色）或 glass（玻璃拟态）。
	// 空值按深空蓝处理，老配置文件不用迁移；用户主动选过别的主题则沿用其选择。
	Theme string `json:"theme,omitempty"`

	// Light 记住「沉浸光感」档位：strong / balanced / weak / off。
	// 空值按 balanced 处理，老配置文件不用迁移。它决定要不要磨砂材质、
	// 背景光斑画几层，是低端设备（老安卓、电视盒子）省算力的总闸。
	Light string `json:"light,omitempty"`

	// RemoteOff 记住「手机遥控」的总开关关过：默认开，关掉就不监听端口，
	// 存成反向字段，让老配置文件（没有这一项）默认落在「开」上。
	RemoteOff bool `json:"remote_off,omitempty"`

	// RemoteHost 记住手机遥控用的是哪块网卡的地址：电脑插着网线又连着
	// Wi-Fi 时有两个网段，手机在哪边只有用户知道，选了就记下来。
	RemoteHost string `json:"remote_host,omitempty"`

	// RemoteClient 记住最后一台连上来的手机地址，用来推断它和电脑在
	// 哪个网段，下次开机优先挑同一个网段的地址给二维码。
	RemoteClient string `json:"remote_client,omitempty"`

	// SidebarCollapsed 记住侧边栏是否被手动折叠（折叠后只留一列图标）。
	SidebarCollapsed bool `json:"sidebar_collapsed,omitempty"`

	// LanShareOn 记住「局域网共享」开过：这是 FTP + WebDAV，手机不装 App
	// 也能连上来。默认关着，用户点了才开监听。
	LanShareOn bool `json:"lan_share_on,omitempty"`

	// LanShareWrite 记住共享让不让手机传上来：默认只读，只能看和下载。
	LanShareWrite bool `json:"lan_share_write,omitempty"`

	// LocalSendOff 记住「附近的设备」被关掉过：关着就不监听 53317、也不
	// 发组播，等用户想用再打开。默认是开着的，所以记的是「关」。
	LocalSendOff bool `json:"localsend_off,omitempty"`

	// AutoUpdateOff 记住「自动更新」被关掉过：默认开启（启动时自动检查并
	// 下载新版本，退出软件时自动覆盖安装）。存反向字段让老配置默认落在「开」。
	AutoUpdateOff bool `json:"auto_update_off,omitempty"`

	// CloseToTrayOff 记住「关闭窗口时最小化到托盘」被关掉过：默认开启，
	// 点关闭只收进托盘，互传、下载和手机遥控继续在后台跑。存反向字段让
	// 老配置不用迁移就落在「开」上。
	CloseToTrayOff bool `json:"close_to_tray_off,omitempty"`

	// AutoStart 记住「开机自动启动」开关；真正写系统启动项由
	// mygo.App.SetOpenAtLogin 完成。
	AutoStart bool `json:"auto_start,omitempty"`

	// StartMinimized 记住「启动时最小化到托盘」：手动打开或开机启动都
	// 先把主窗口留在托盘里，不闪一下主界面。
	StartMinimized bool `json:"start_minimized,omitempty"`

	// M3U8PurifyOff 记住「M3U8 净化」被关掉过：默认开启，播放 HLS 时自动
	// 清理清单里的插播广告片段。存反向字段让老配置默认落在「开」上。
	M3U8PurifyOff bool `json:"m3u8_purify_off,omitempty"`
}

func defaultPlayerPreferences() playerPreferences {
	return playerPreferences{
		Volume:   1,
		Rate:     1,
		AutoNext: true,
		Danmaku:  defaultDanmakuPreferences(),
		Subtitle: defaultSubtitlePreferences(),
	}
}

func readPlayerPreferences(path string) (playerPreferences, error) {
	p := defaultPlayerPreferences()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(data, &p); err != nil {
		return defaultPlayerPreferences(), fmt.Errorf("读取播放偏好：%w", err)
	}
	if math.IsNaN(p.Volume) || p.Volume < 0 || p.Volume > 1 {
		p.Volume = 1
	}
	switch p.Rate {
	case 1, 1.25, 1.5, 2:
	default:
		p.Rate = 1
	}
	p.Danmaku = p.Danmaku.normalized()
	p.Subtitle = p.Subtitle.normalized()
	p.TMDBToken = strings.TrimSpace(p.TMDBToken)
	return p, nil
}

func (a *app) restorePreferences() {
	a.preferences = defaultPlayerPreferences()
	a.autoNext = a.preferences.AutoNext
	a.sidebarCollapsed = a.preferences.SidebarCollapsed
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	a.preferencesPath = filepath.Join(filepath.Dir(sourcePath), "preferences.json")
	a.preferences, a.prefsReadErr = readPlayerPreferences(a.preferencesPath)
	a.autoNext = a.preferences.AutoNext
	a.playerOverlay.pinned = a.preferences.PinControls
	currentUITheme = themeFromName(a.preferences.Theme)
	currentLightLevel = lightFromName(a.preferences.Light)
	a.sidebarCollapsed = a.preferences.SidebarCollapsed
	if a.prefsReadErr != nil {
		a.status = a.prefsReadErr.Error()
	}
}

func (a *app) ensurePreferences() {
	if a.preferences.Rate == 0 {
		disableFailover := a.preferences.DisableAutoFailover
		a.preferences = defaultPlayerPreferences()
		a.preferences.DisableAutoFailover = disableFailover
	}
	a.preferences.Danmaku = a.preferences.Danmaku.normalized()
	a.preferences.Subtitle = a.preferences.Subtitle.normalized()
}

func (a *app) savePreferences() error {
	a.ensurePreferences()
	a.preferences.AutoNext = a.autoNext
	a.preferences.SidebarCollapsed = a.sidebarCollapsed
	if a.preferencesPath != "" {
		err := a.prefsReadErr
		if err == nil {
			err = writeJSONFile(a.preferencesPath, a.preferences)
		}
		if err != nil {
			a.status = "保存播放偏好失败：" + err.Error()
			return err
		}
	}
	return nil
}

func (a *app) autoFailoverEnabled() bool {
	return !a.preferences.DisableAutoFailover
}

func (a *app) applyPlayerPreferences(p mediaPlayer) {
	if p == nil {
		return
	}
	a.ensurePreferences()
	p.SetVolume(a.preferences.Volume)
	p.SetRate(a.preferences.Rate)
	a.applySubtitlePreferences(p)
}
