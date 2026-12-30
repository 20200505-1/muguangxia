package main

import (
	"context"
	_ "embed"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo/plugins/updater"
	"github.com/egoist/mygo/ui"
)

// routeKind names a page. The first five are the sidebar's tabs; the others
// are pushed above a tab and left with the back button.
type routeKind int

const (
	routeHome routeKind = iota
	routeLive
	routeHistory
	routeFavorites
	routeSources
	routeSearch
	routeDetail
	routeSite
	routeMedia
	routeSMB
	routePrivateSeries
	routeWebDAV
	routeOpenList
	routeDownload
	routeWeb
	routeShare
	routeSettings
	routeDoubanCategories
	routeNetSpeed
)

var tabs = []struct {
	kind  routeKind
	label string
}{
	{routeHome, "首页"},
	{routeLive, "直播"},
	{routeHistory, "历史"},
	{routeFavorites, "追剧"},
	{routeWeb, "网站"},
	{routeShare, "互传"},
}

// orderedTabs 按用户拖出来的顺序排菜单，没记过的按默认顺序补在后面。
func (a *app) orderedTabs() []struct {
	kind  routeKind
	label string
} {
	out := make([]struct {
		kind  routeKind
		label string
	}, 0, len(tabs))
	seen := map[routeKind]bool{}
	for _, field := range strings.Split(a.preferences.NavOrder, ",") {
		kind, err := strconv.Atoi(strings.TrimSpace(field))
		if err != nil {
			continue
		}
		for _, tab := range tabs {
			if int(tab.kind) == kind && !seen[tab.kind] {
				out = append(out, tab)
				seen[tab.kind] = true
			}
		}
	}
	for _, tab := range tabs {
		if !seen[tab.kind] {
			out = append(out, tab)
		}
	}
	return out
}

// commitNavOrder 把菜单行挪位置，顺序记进 preferences.json。
func (a *app) commitNavOrder(from, to int) {
	ordered := a.orderedTabs()
	if from < 0 || from >= len(ordered) || to < 0 || to >= len(ordered) || from == to {
		return
	}
	moved := ordered[from]
	rest := make([]struct {
		kind  routeKind
		label string
	}, 0, len(ordered))
	for i, tab := range ordered {
		if i == from {
			continue
		}
		if len(rest) == to {
			rest = append(rest, moved)
		}
		rest = append(rest, tab)
	}
	if len(rest) < len(ordered) {
		rest = append(rest, moved)
	}
	order := make([]string, 0, len(rest))
	for _, tab := range rest {
		order = append(order, strconv.Itoa(int(tab.kind)))
	}
	a.preferences.NavOrder = strings.Join(order, ",")
	_ = a.savePreferences()
}

const (
	// HarmonyOS-style breakpoints: the navigation keeps a comfortable width,
	// then tightens to a compact pane and finally to an icon rail.
	sidebarWidth        = 224
	sidebarCompactWidth = 176
	sidebarRailWidth    = 64
	sidebarCompactAt    = 800
	sidebarRailAt       = 600
)

var librarySearchIcon = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="10" cy="10" r="6" fill="none" stroke="currentColor" stroke-width="2.35"/><path d="M15 15L21 21" stroke="currentColor" stroke-width="2.35" stroke-linecap="round"/></svg>`))

// iconMic 是搜索框右边那个语音键。
var iconMic = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="8.8" y="3.2" width="6.4" height="10" rx="3.2" fill="none" stroke="currentColor" stroke-width="2.05"/><path d="M5.9 11.4a6.1 6.1 0 0 0 12.2 0M12 17.5V21M8.8 21h6.4" fill="none" stroke="currentColor" stroke-width="2.05" stroke-linecap="round"/></svg>`))

// sidebarLogoSVG matches zhangping-icon/zhangping-icon-light.svg.
//
//go:embed assets/sidebar-logo.svg
var sidebarLogoSVG []byte
var sidebarLogo = ui.MustParseSVG(sidebarLogoSVG)

func glassButton(c *ui.Context, label string) ui.Element {
	p := paletteFor(c)
	btn := ui.Button(c, label).Radius(9).Padding(7, 14)
	bg := p.controlBg
	border := p.borderControl
	if btn.Hovered() {
		bg = p.controlHover
		border = ui.RGBA(255, 255, 255, 0.20)
	}
	btn.Background(btn.AnimateColor("glass-bg", bg, animColor)).
		Border(1, btn.AnimateColor("glass-bd", border, animColor)).
		TextColor(p.text)
	return applyPressPose(btn)
}
func ghostButton(c *ui.Context, label string) ui.Element {
	p := paletteFor(c)
	btn := ui.Button(c, label).Radius(9).Padding(7, 13)
	bg := p.surfaceSubtle
	border := p.border
	fg := p.textMuted
	if btn.Hovered() {
		bg = p.surfaceHover
		border = p.borderControl
		fg = p.text
	}
	btn.TextColor(animateButtonChrome(btn, "ghost", bg, border, fg))
	return applyPressPose(btn)
}

// flatButton 是浮层里那种「只要字、不要框」的按钮：浮层自己已经是一层框，
// 里面的按钮再描一圈就成了框里套框。用 ButtonBase：它不带主题自带的那层
// 底色和描边，画什么全由这里说了算。
func flatButton(c *ui.Context, label string) ui.Element {
	p := paletteFor(c)
	btn := ui.ButtonBase(c).Radius(8).Padding(4, 10)
	fg := p.textMuted
	bg := ui.Transparent
	if btn.Hovered() {
		bg = p.surfaceHover
		fg = p.text
	}
	btn.Background(bg)
	tx := btn.AnimateColor("flat-tx", fg, animColor)
	btn.Children(func() {
		ui.Text(c, label).FontSize(13).TextColor(tx).PassThrough()
	})
	return applyPressPose(btn)
}

func primaryButton(c *ui.Context, label string) ui.Element {
	p := paletteFor(c)
	btn := ui.Button(c, label).Radius(9).Padding(7, 16).Bold().TextColor(p.accentText)
	bg := p.accent
	if btn.Hovered() {
		bg = p.accentHover
	}
	btn.Background(btn.AnimateColor("primary-bg", bg, animColor))
	return applyPressPose(btn)
}

// route is the page on show; root is the tab it was reached from.
func (a *app) route() routeKind {
	if len(a.nav) == 0 {
		return routeHome
	}
	return a.nav[len(a.nav)-1]
}
func (a *app) root() routeKind {
	if len(a.nav) == 0 {
		return routeHome
	}
	return a.nav[0]
}
func (a *app) inStack(kind routeKind) bool {
	for _, k := range a.nav {
		if k == kind {
			return true
		}
	}
	return false
}
func (a *app) push(kind routeKind) {
	if len(a.nav) == 0 {
		a.nav = []routeKind{routeHome}
	}
	if a.route() != kind {
		if a.route() == routeSources {
			a.cancelJob(jobSourceProfile)
		}
		a.nav = append(a.nav, kind)
		a.navDir = 1
		a.clearArmed()
	}
}
func (a *app) canGoBack() bool {
	return len(a.nav) > 1 || a.route() == routeDownload || a.route() == routeMedia && len(a.media.stack) > 1 || a.route() == routeSMB && len(a.smb.stack) > 1
}

// openDownloadPage 从设置、链接弹窗或资源预览进入下载页时保留来路，
// 顶栏就能出现返回键并回到原来的页面；已经在下载页时不重复入栈。
func (a *app) openDownloadPage() {
	if a.route() == routeDownload {
		return
	}
	a.push(routeDownload)
}

// goBack moves up one media-library folder, or leaves the current page.
func (a *app) goBack() {
	if a.route() == routeMedia && a.mediaBackTo(len(a.media.stack)-2) {
		return
	}
	if a.route() == routeSMB && a.smbBack() {
		return
	}
	if a.route() == routeWebDAV && a.webDAVBack() {
		return
	}
	if a.route() == routeOpenList && a.openListBack() {
		return
	}
	// 下载页即使是被直接唤起的（没有来路页面），返回键也回首页。
	if a.route() == routeDownload && len(a.nav) <= 1 {
		a.switchTab(routeHome)
		return
	}
	a.pop()
}

// pop leaves the page on show, stopping the work only that page needed.
func (a *app) pop() {
	if len(a.nav) <= 1 {
		return
	}
	left := a.route()
	a.nav = a.nav[:len(a.nav)-1]
	a.navDir = -1
	a.clearArmed()
	switch left {
	case routeDetail:
		a.clearTitle()
		if !a.inStack(routeSearch) {
			a.stopScan(&a.library.search)
		}
	case routeSearch:
		a.stopScan(&a.library.search)
		a.library.stoppedResults = nil
		a.browser.query = ""
		a.stopPrivateSearch()
		a.cancelJob(jobPlay)
		a.privateSearch = privateSearchUI{}
	case routeSite:
		a.cancelJob(jobSite)
		a.closeSite()
	case routeMedia:
		a.closeMediaBrowse()
	case routeSMB:
		a.closeSMBBrowse()
	case routeWebDAV:
		a.closeWebDAVBrowse()
	case routeOpenList:
		a.closeOpenList()
	case routeDoubanCategories:
		a.stopDoubanCategory()
	case routeNetSpeed:
		a.leaveNetSpeed()
	case routePrivateSeries:
		a.cancelJob(jobPrivateSeries)
		a.cancelJob(jobPlay)
		a.privateSearch.series = privateSearchResult{}
		a.privateSearch.episodes = nil
		a.privateSearch.seriesErr = ""
	}
	a.clearStatus()
}
func (a *app) switchTab(kind routeKind) {
	if a.route() == routeSources && kind != routeSources {
		a.cancelJob(jobSourceProfile)
	}
	a.cancelJob(jobTitle)
	a.cancelJob(jobPlay)
	for len(a.nav) > 1 {
		a.pop()
	}
	if a.root() == routeMedia && kind != routeMedia {
		a.closeMediaBrowse()
	}
	if a.root() == routeSMB && kind != routeSMB {
		a.closeSMBBrowse()
	}
	a.nav = []routeKind{kind}
	a.navDir = 0
	a.clearArmed()
	a.clearStatus()
	switch kind {
	case routeHome:
		a.loadDiscoveryTab(false)
	case routeLive:
		a.showLive()
	case routeWeb:
		// 点「网站」菜单＝想跨站找片：顶栏那个框切成「搜全部网站」。点开左边
		// 某一家会把它切回「只在这家搜」（见 openWebSite）。
		a.web.searchAll = true
		a.setWebNotice("顶栏搜索现在问全部 " + strconv.Itoa(len(a.web.sites)) + " 个网站；点左边任意一家就只搜它")
	case routeSources:
		if a.library.root == nil && (a.live.url != "" || len(a.live.sources) > 0) {
			a.sourcesTab = 1
		}
	}
}

func (a *app) pageTitle() string {
	switch a.route() {
	case routeSearch:
		return "搜索结果"
	case routePrivateSeries:
		return a.privateSearch.series.title()
	case routeDetail:
		return ""
	case routeDoubanCategories:
		return ""
	case routeSite:
		return a.browser.site.Label()
	case routeMedia:
		if len(a.media.stack) > 0 {
			return a.media.stack[0].Title
		}
		return "媒体库"
	case routeSMB:
		if len(a.smb.stack) > 0 {
			return a.smb.stack[len(a.smb.stack)-1].Title
		}
		return "SMB"
	case routeWebDAV:
		return "WebDAV"
	case routeOpenList:
		return a.openList.server.displayName()
	case routeDownload:
		return "下载"
	case routeSources:
		// 片源管理现在从「设置」进，标题还是得说清自己在哪。
		return "片源管理"
	case routeSettings:
		return "设置"
	case routeNetSpeed:
		return "网络测速"
	case routeShare:
		return "局域网互传"
	case routeWeb:
		return "网站"
	}
	for _, tab := range tabs {
		if tab.kind == a.route() {
			return tab.label
		}
	}
	return ""
}

// dragStripHeight is the height of the title bar band, or 0 in full
// screen, where the window has no title bar and cannot be dragged. The
// window is frameless now, so the band is the app's own toolbar: the system
// reports no title bar, and dragging comes from ui.Element.DragWindow.
func dragStripHeight(c *ui.Context) float32 {
	if bar := c.TitleBar(); bar != (ui.TitleBar{}) {
		return max(bar.Height, 32)
	}
	return 34
}
func activeSidebarWidth(windowWidth float32) (width float32, rail bool) {
	switch {
	case windowWidth > 0 && windowWidth < sidebarRailAt:
		return sidebarRailWidth, true
	case windowWidth > 0 && windowWidth < sidebarCompactAt:
		return sidebarCompactWidth, false
	default:
		return sidebarWidth, false
	}
}

// sidebarLayout is the sidebar's effective width: a manual collapse wins
// at any window size, and narrow windows still force the icon rail.
func (a *app) sidebarLayout(windowWidth float32) (width float32, rail bool) {
	if a.sidebarCollapsed {
		return sidebarRailWidth, true
	}
	return activeSidebarWidth(windowWidth)
}

// toggleSidebar flips the manual collapse preference. Toggling while a
// narrow window forces the rail clears the preference instead, so widening
// the window expands the sidebar again.
func (a *app) toggleSidebar(windowWidth float32) {
	_, rail := a.sidebarLayout(windowWidth)
	a.sidebarCollapsed = !rail
	a.savePreferences()
}

func sidebarShortcutHint() string {
	if runtime.GOOS == "darwin" {
		return "⌘\\"
	}
	return "Ctrl+\\"
}

// sidebarCollapseButton sits on the right end of the expanded brand row.
// Keep it 20pt tall like the logo so the brand row keeps its exact height.
func (a *app) sidebarCollapseButton(c *ui.Context) ui.Element {
	p := paletteFor(c)
	label := "收起侧边栏"
	// 图标按侧栏其它图标的口径给到 18，按钮跟着放大两格，否则 18 的图会被压扁。
	btn := ui.ButtonBase(c.Key("sidebar-toggle")).Size(26, 22).Radius(6).Center().Shrink(0).
		Cursor(ui.CursorPointer).Label(label).Tooltip(label + " (" + sidebarShortcutHint() + ")")
	bg, border, fg := ui.Transparent, ui.Transparent, p.textMuted
	if btn.Hovered() {
		bg, border, fg = p.surfaceHover, p.border, p.text
	}
	fg = animateButtonChrome(btn, "side-toggle", bg, border, fg)
	applyPressPose(btn)
	btn.Children(func() {
		ui.Icon(c.Key("sidebar-toggle-ico"), navIconSidebarCollapse).Size(19, 19).TextColor(fg).PassThrough()
	})
	return btn
}

// sidebarRailBrandButton centers the Zhangping logo at the top of the
// collapsed icon rail and swaps to an expand icon on hover so the brand
// row stays uncluttered.
func (a *app) sidebarRailBrandButton(c *ui.Context, shortWin bool) ui.Element {
	p := paletteFor(c)
	label := "展开侧边栏"
	h := float32(36)
	if shortWin {
		h = 30
	}
	btn := ui.ButtonBase(c.Key("sidebar-toggle")).FillWidth().Height(h).Radius(12).Center().
		Cursor(ui.CursorPointer).Label(label).Tooltip(label + " (" + sidebarShortcutHint() + ")")
	bg, fg := ui.Transparent, p.textMuted
	if btn.Hovered() {
		bg, fg = p.surfaceHover, p.text
	}
	btn.Background(btn.AnimateColor("rail-brand-bg", bg, animColor))
	fg = btn.AnimateColor("rail-brand-fg", fg, animColor)
	applyPressPose(btn)
	btn.Children(func() {
		if btn.Hovered() {
			ui.Icon(c.Key("sidebar-toggle-ico"), navIconSidebarExpand).Size(19, 19).TextColor(fg).PassThrough()
		} else {
			ui.Image(c, sidebarLogo).Size(26, 26).Fit(ui.Contain).PassThrough()
		}
	})
	return btn
}

// sidebarMediaMonogram extracts a single uppercase/CJK glyph for a
// private media library badge in the collapsed icon rail.
func sidebarMediaMonogram(name string) string {
	for _, r := range strings.TrimSpace(name) {
		if unicode.IsSpace(r) {
			continue
		}
		return string(unicode.ToUpper(r))
	}
	return "M"
}

func railMediaButton(c *ui.Context, key, name, tooltip string, selected bool, height float32) ui.Element {
	p := paletteFor(c)
	if tooltip == "" {
		tooltip = name
	}
	btn := ui.ButtonBase(c.Key(key)).FillWidth().Height(height).Radius(12).
		Center().Cursor(ui.CursorPointer).Label(name).Tooltip(tooltip).
		Role(ui.RoleTab).AccessSelected(selected)
	bg, border, fg := ui.Transparent, ui.Transparent, p.textMuted
	badgeBg, badgeBorder, badgeFg := p.surfaceSubtle, p.border, p.textMuted
	if selected {
		bg, border, fg = p.surfaceSelected, p.border, p.text
		badgeBg, badgeBorder, badgeFg = p.accentSoft, p.accentBorder, p.accentLightText
	} else if btn.Hovered() {
		bg, fg = p.surfaceHover, p.text
		badgeBg, badgeBorder, badgeFg = p.controlHover, p.borderControl, p.text
	}
	_ = animateButtonChrome(btn, "rail-media", bg, border, fg)
	animBadgeBg := btn.AnimateColor("rail-media-bbg", badgeBg, animColor)
	animBadgeBd := btn.AnimateColor("rail-media-bbd", badgeBorder, animColor)
	animBadgeFg := btn.AnimateColor("rail-media-bfg", badgeFg, animColor)
	applyPressPose(btn).Children(func() {
		if selected {
			ui.Box(c).Absolute().Left(0).Top(8).Bottom(8).Width(3).Radius(2).Background(p.accent).PassThrough()
		}
		ui.Box(c).Size(26, 26).Radius(8).Center().
			Background(animBadgeBg).Border(1, animBadgeBd).PassThrough().Children(func() {
			ui.Text(c, sidebarMediaMonogram(name)).FontSize(12).Bold().SingleLine().
				TextColor(animBadgeFg).PassThrough()
		})
	})
	return btn
}

// shell is every page but the player: the adaptive backdrop, floating sidebar,
// persistent page host (so routeDetail push/pop and toolbar-back never lose
// continuity), and unified toolbar.
func (a *app) shell(c *ui.Context) {
	ui.Themed(c.Key("app-shell"), appDarkTheme(c)).Fill().Background(ui.Transparent).Children(func() {
		p := paletteFor(c)
		tb := a.toolbarLayout(c)
		shellBg := ui.Box(c).Fill().LinearGradient(p.backdrop).TextColor(p.text)
		if currentUITheme == themeGlass {
			// 光斑画在背景元素自己的 Draw 里，位置在背景之后、children 之前。
			// 早先版本用三个 Absolute Box，而 Absolute 元素在 mygo 里一律
			// 画在普通流元素之上，整页内容会被糊上一层渐变。
			shellBg.Draw(glassBackdropBlobs)
		} else if currentUITheme == themeLx {
			// 「深空蓝」同样要一层光斑：底色的彩色渐变靠它才活起来。
			shellBg.Draw(lxBackdropGlows)
		}
		shellBg.Children(func() {
			ui.Row(c).Fill().Padding(10).Gap(10).Children(func() {
				a.sidebar(c)
				ui.Box(c.Key("shell-main")).Grow(1).FillHeight().MinWidth(0).Clip().Children(func() {
					rt := routeTransition(a.navDir)
					pageHost := ui.Box(c.Key("page-host")).Fill().Clip()
					// 顶栏上方这一整条（窗口最上沿到网页顶端之间）只有中间几个控件能点，
					// 其余全是空白：标题字旁边、搜索框上沿、网页顶上那几像素，按下去都拖不动
					// 窗口，手一歪就以为卡了。铺一层透明的拖动带盖住整条，控件和网页画在它
					// 上面照常能点。详情页没有顶栏垫高那一段，铺上去会挡住返回栏，跳过。
					if a.route() != routeDetail {
						// 网站页往下多铺一截：网页上方那行状态字（「线路 221ms」）和
						// 它下面的空白也归拖动，一直算到网页顶端（状态行 20 + 间距 10）。
						// 状态行自己标了 PassThrough，空白处才落得到这条带上。
						band := float32(4 + 44 + 8)
						if a.route() == routeWeb {
							// 全网搜占着网页区时，它自己的标题行就画在状态行下面，
							// 按钮顶在 y≈70；这一带再铺拖动带会把「只在本站搜」
							// 和「关闭」压住点不动，所以只铺到状态行。
							if a.web.agg == nil {
								band += 20 + 10
							}
						}
						ui.Box(c.Key("drag-band")).Absolute().Top(0).Left(0).Right(0).Height(band).
							DragWindow().Label("拖动窗口")
					}
					if rt.Exit != nil {
						pageHost.ChildExit(*rt.Exit)
					}
					pageHost.Children(func() {
						route := a.route()
						page := ui.Box(c.Key(route)).Fill().Transition(rt)
						if route != routeDetail {
							if route == routeWeb {
								// 网站页是浏览器，网页自己就是内容：四周再垫 8px
								// 会看着像嵌在卡片里，只留外壳那一层边（10px），
								// 网页更贴边、显示面积也更大。
								page.Padding(4+tb.height+8, 0, 0, 0)
							} else if route == routeShare {
								// 互传页整页都是卡片，四周那圈留白收窄一档，
								// 卡片才贴着窗口边，不然看着像浮在中间。
								page.Padding(4+tb.height+10, 4, 4, 4)
							} else {
								page.Padding(4+tb.height+14, 8, 8, 8)
							}
						}
						page.Children(func() {
							switch route {
							case routeDetail:
								a.detailView(c)
							case routeLive:
								a.liveView(c)
							case routeHistory:
								a.historyView(c)
							case routeFavorites:
								a.favoritesView(c)
							case routeSources:
								a.sourcesView(c)
							case routeSearch:
								a.searchView(c)
							case routeSite:
								a.siteView(c)
							case routeMedia:
								a.mediaLibraryView(c)
							case routeSMB:
								a.smbLibraryView(c)
							case routeWebDAV:
								a.webDAVView(c)
							case routeOpenList:
								a.openListView(c)
							case routeDownload:
								a.downloadView(c)
							case routeShare:
								a.shareView(c)
							case routeSettings:
								a.settingsView(c)
							case routeNetSpeed:
								a.netSpeedView(c)
							case routeDoubanCategories:
								a.doubanCategoryView(c)
							case routeWeb:
								a.webView(c)
							case routePrivateSeries:
								a.privateSeriesView(c)
							default:
								a.homeView(c)
							}
						})
					})
					ui.Box(c.Key("toolbar-host")).Absolute().Top(4).Left(8).Right(8).Children(func() {
						a.toolbar(c, tb)
					})
				})
			})
			a.statusView(c)
			a.importDialog(c)
			a.liveDialog(c)
			a.linkDialog(c)
			a.themeDialog(c)
			a.webAddDialog(c)
			a.webRenameDialog(c)
			a.panAuthPromptDialog(c)
			a.panManualDialog(c)
			a.ucTVDialog(c)
			a.mediaServerDialog(c)
			a.localPosterDialog(c)
			a.localPosterSettingsDialog(c)
			a.shareDialog(c)
			a.localSendRequestDialog(c)
			a.panPickDialog(c)
			a.pikPakDialog(c)
		})
	})
}
func (a *app) sidebar(c *ui.Context) {
	p := paletteFor(c)
	winW, winH := c.Size()
	sideW, rail := a.sidebarLayout(winW)
	shortWin := winH > 0 && winH < 480
	top := max(float32(52), c.TitleBar().Bottom+14)
	if p.reduceTransparency {
		top = max(float32(51), c.TitleBar().Bottom+13)
	}
	padX, gap, padBottom := float32(10), float32(4), float32(10)
	if rail {
		padX = 8
	}
	if shortWin {
		gap = 2
		padBottom = 6
	}
	side := ui.Column(c.Key("sidebar")).Radius(20).Padding(top, padX, padBottom, padX).Gap(gap)
	// 侧栏必须给一个确定的物理高度：只写 FillHeight 时这一列会按内容的自然高度
	// 撑开（内容高了整列就冲出窗口），里面的 Scroll 于是永远“装得下”，
	// MaxY 恒为 0，既滚不动也拖不动。
	if winH > 0 {
		side.Height(max(float32(160), winH-20))
	} else {
		side.FillHeight()
	}
	// 宽度在展开/收起之间做弹簧过渡，窗口本身被拖拽时则跟手不补间。
	lastWinW := ui.Local(side, "sidebar-win-w", func() float32 { return winW })
	if *lastWinW != winW {
		*lastWinW = winW
		side.Jump("sidebar-width", sideW)
	}
	side.Width(side.AnimateTo("sidebar-width", sideW, animSurface))
	if p.reduceTransparency {
		side.Background(p.sidebarBg).Border(1, p.sidebarBorder)
	} else if p.highContrast {
		side.Border(1, p.sidebarBorder)
	}
	if dragStripHeight(c) > 0 {
		side.DragWindow().Label("拖动窗口（侧边栏）")
	}
	side.Children(func() {
		titleBottom := float32(12)
		if shortWin {
			titleBottom = 6
		}
		if rail {
			ui.Box(c.Key("sidebar-brand")).FillWidth().Padding(0, 0, titleBottom-4, 0).Children(func() {
				if a.sidebarRailBrandButton(c, shortWin).Clicked() {
					a.toggleSidebar(winW)
				}
			})
		} else {
			brand := ui.Row(c.Key("sidebar-brand")).FillWidth().AlignItems(ui.Center).
				Padding(0, 12, titleBottom, 12).Gap(8)
			brand.Children(func() {
				ui.Image(c, sidebarLogo).Size(25, 25).Fit(ui.Contain).Shrink(0).PassThrough()
				ui.Text(c, "幕光匣").FontSize(20).Bold().SingleLine()
				ui.Spacer(c)
				if a.sidebarCollapseButton(c).Clicked() {
					a.toggleSidebar(winW)
				}
			})
		}
		current := a.root()
		if a.route() == routeMedia {
			current = routeMedia
		}
		if a.route() == routeSMB {
			current = routeSMB
		}
		rowH := float32(36)
		if rail {
			rowH = 40
		}
		if shortWin {
			rowH = 28
		}
		drawTabs := func() {
			hasNewFollow := a.hasAnyFollowingNew()
			for pos, tab := range a.orderedTabs() {
				if tab.kind == routeSources {
					continue
				}
				badge := tab.kind == routeFavorites && hasNewFollow
				selected := current == tab.kind
				dragging := a.navOrderDrag.active && a.navOrderDrag.moved && a.navOrderDrag.from == pos
				var row ui.Element
				if rail {
					row = railNavButton(c, tab.kind, tab.label, selected, badge, rowH)
					if row.Clicked() {
						a.switchTab(tab.kind)
					}
				} else {
					row = navTabRow(c, tab.kind, tab.label, selected, badge).Height(rowH)
					if dragging {
						row.ZIndex(20).Shadow(0, 16, 34, 0, ui.RGBA(0, 0, 0, 0.55))
					}
					row.Translate(0, a.rowShift(&a.navOrderDrag, pos))
					if row.Clicked() && !a.sidebarDragSwallowed() {
						a.switchTab(tab.kind)
					}
					a.trackSidebarReorder(side, row, &a.navOrderDrag, pos, len(a.orderedTabs()), a.commitNavOrder)
				}
				// 光圈的圆角跟着这一行自己的圆角走（navTabRow 是 9px，导航栏是 12px）。
				// 原来按 rowH/2=18 画成胶囊，四角比行底色的方角大出一圈，光晕
				// 在角上飘着，不像长在这一行上。
				selRad := float32(9)
				if rail {
					selRad = 12
				}
				// 导览（P3）：侧栏每一项都是一块焦点位置，确认键就是切页。
				a.focusStop("nav:"+strconv.Itoa(int(tab.kind)), "nav", row, selRad, func() {
					a.switchTab(tab.kind)
				}, nil)
				// 侧栏光：只亮“当前这一页”那一格（不跟鼠标走，鼠标停在别的行上
				// 光圈不会跳过去；悬停反馈交给行自己的底色与位移）。
				if selected {
					a.focusSel("nav:"+strconv.Itoa(int(tab.kind)), row, selRad)
				}
				if tab.kind == routeLive && selected && !rail {
					// Selecting 直播 unfolds its channel categories underneath.
					a.sidebarLiveGroups(c, rowH)
				}
				if tab.kind == routeWeb && selected && !rail {
					// Selecting 网站 unfolds the sites saved as links.
					a.sidebarWebSites(c, rowH)
				}
			}
		}
		// 侧栏永远放进滚动容器：没有私有库时它是空的，但网站/直播展开后
		// 条目一多就必须能滚（也才能按住拖动），否则内容直接冲出窗口底部。
		navScroll := ui.Scroll(c.Key("sidebar-navigation")).Grow(1).FillWidth().MinHeight(0).Gap(gap).
			Padding(0, scrollGutter, 0, 0).
			TrackScroll(&a.sidebarScroll).
			ScrollbarStyle(appScrollbar)
		navScroll.Children(func() {
			drawTabs()
			a.sidebarMediaServers(c, rail, rowH)
		})
		if rail {
			btnH := float32(38)
			if shortWin {
				btnH = 32
			}
			if railNavButton(c, routeSettings, "设置", current == routeSettings, false, btnH).Clicked() {
				a.switchTab(routeSettings)
			}
			if railIconButton(c, navIconFile, "打开文件", "打开本地视频 ("+openFileShortcutHint()+")", btnH).Clicked() {
				a.openLocalFileDialog()
			}
			if updateRailButton(c, a.availableUpdate, btnH).Clicked() {
				updater.CheckForUpdates()
			}
			return
		}
		settingsBtn := sidebarUtilityTabRow(c, routeSettings, "设置", current == routeSettings)
		if current == routeSettings {
			a.focusSel("nav:settings", settingsBtn, 8)
		}
		if shortWin && a.hasPrivateLibrary() {
			if settingsBtn.Height(32).Clicked() {
				a.switchTab(routeSettings)
			}
			buttonW := (sideW - 2*padX - 2*gap) / 3
			ui.Row(c).FillWidth().Gap(gap).Children(func() {
				if railIconButton(c, navIconFile, "打开文件", "打开本地视频 ("+openFileShortcutHint()+")", 32).Width(buttonW).Clicked() {
					a.openLocalFileDialog()
				}
				if railIconButton(c, navIconShare, "互传", "手机 ⇄ 电脑 传文件", 32).Width(buttonW).Clicked() {
					a.switchTab(routeShare)
				}
				if updateRailButton(c, a.availableUpdate, 32).Width(buttonW).Clicked() {
					updater.CheckForUpdates()
				}
			})
			return
		}
		openFileBtn := sidebarActionButton(c, navIconFile, "打开文件", "打开本地视频 ("+openFileShortcutHint()+")")
		updBtn := updateButton(c, a.availableUpdate)
		if shortWin {
			// 窄窗里只留三项：设置、打开文件、版本更新。
			settingsBtn.Height(28)
			openFileBtn.Height(28)
			updBtn.Height(28)
		}
		if settingsBtn.Clicked() {
			a.switchTab(routeSettings)
		}
		if openFileBtn.Clicked() {
			a.openLocalFileDialog()
		}
		if updBtn.Clicked() {
			updater.CheckForUpdates()
		}
	})
}
func (a *app) sidebarMediaServers(c *ui.Context, rail bool, rowH float32) {
	// 一个私有库都没有时不画分组标题：留一个光秃秃的"私人媒体库"标题在
	// 侧栏里，看着像加载失败。添加入口在底部「片源管理」。
	if !a.hasPrivateLibrary() {
		return
	}
	p := paletteFor(c)
	if rail {
		ui.Row(c.Key("sidebar-media-divider")).FillWidth().Padding(4, 0, 4, 0).Center().PassThrough().Children(func() {
			ui.Box(c).Size(24, 1).Radius(1).Background(p.divider).PassThrough()
		})
		for _, srv := range a.media.servers {
			name := srv.displayName()
			selected := a.route() == routeMedia && a.media.activeID == srv.ID
			btn := railMediaButton(c, "sidebar-media-"+srv.ID, name, name, selected, rowH)
			if selected {
				a.focusSel("nav:media:"+srv.ID, btn, 12)
			}
			if btn.Clicked() {
				a.switchTab(routeMedia)
				a.openMediaServer(srv.ID)
			}
		}
		servers := a.smbServers()
		for _, srv := range servers {
			name := smbLabel(servers, srv)
			selected := a.route() == routeSMB && a.smb.activeID == srv.ID
			btn := railMediaButton(c, "sidebar-smb-"+srv.ID, name, srv.Address+" / "+srv.Share, selected, rowH)
			if selected {
				a.focusSel("nav:smb:"+srv.ID, btn, 12)
			}
			if btn.Clicked() {
				a.switchTab(routeSMB)
				a.openSMB(srv.ID)
			}
		}
		return
	}
	const inset, font float32 = 12, 13.5
	ui.Text(c, "私人媒体库").Padding(5, inset, 2, inset).FontSize(11.5).
		TextColor(p.textMuted).SingleLine()
	for _, srv := range a.media.servers {
		name := srv.displayName()
		selected := a.route() == routeMedia && a.media.activeID == srv.ID
		btn := ui.ButtonBase(c.Key("sidebar-media-"+srv.ID)).FillWidth().Height(rowH).Padding(0, inset).Gap(10).
			Radius(9).Justify(ui.Start).AlignItems(ui.Center).Cursor(ui.CursorPointer).
			Label(name).Tooltip(name).Role(ui.RoleTab).AccessSelected(selected)
		bg, border, fg := ui.Transparent, ui.Transparent, p.textMuted
		if selected {
			bg, border, fg = p.surfaceSelected, p.border, p.text
		} else if btn.Hovered() {
			bg, fg = p.surfaceHover, p.text
		}
		fg = animateButtonChrome(btn, "row", bg, border, fg)
		applyPressPose(btn).Children(func() {
			if selected {
				ui.Box(c).Absolute().Left(0).Top(9).Bottom(9).Width(3).Radius(2).Background(p.accent).PassThrough()
			}
			if !rail {
				ui.Icon(c, navIconSources).Size(18, 18).TextColor(fg).Shrink(0).PassThrough()
			}
			text := ui.Text(c, name).FontSize(font).SingleLine().TextColor(fg).Grow(1).MinWidth(0).PassThrough()
			if selected {
				text.Bold()
			}
		})
		if selected {
			a.focusSel("nav:media:"+srv.ID, btn, 9)
		}
		if btn.Clicked() {
			a.switchTab(routeMedia)
			a.openMediaServer(srv.ID)
		}
	}
	servers := a.smbServers()
	for _, srv := range servers {
		name := smbLabel(servers, srv)
		selected := a.route() == routeSMB && a.smb.activeID == srv.ID
		btn := ui.ButtonBase(c.Key("sidebar-smb-"+srv.ID)).FillWidth().Height(rowH).Padding(0, inset).Gap(10).
			Radius(9).Justify(ui.Start).AlignItems(ui.Center).Cursor(ui.CursorPointer).
			Label(name).Tooltip(srv.Address + " / " + srv.Share).Role(ui.RoleTab).AccessSelected(selected)
		bg, border, fg := ui.Transparent, ui.Transparent, p.textMuted
		if selected {
			bg, border, fg = p.surfaceSelected, p.border, p.text
		} else if btn.Hovered() {
			bg, fg = p.surfaceHover, p.text
		}
		fg = animateButtonChrome(btn, "row", bg, border, fg)
		applyPressPose(btn).Children(func() {
			if selected {
				ui.Box(c).Absolute().Left(0).Top(9).Bottom(9).Width(3).Radius(2).Background(p.accent).PassThrough()
			}
			if !rail {
				ui.Icon(c, navIconSources).Size(18, 18).TextColor(fg).Shrink(0).PassThrough()
			}
			text := ui.Text(c, name).FontSize(font).SingleLine().TextColor(fg).Grow(1).MinWidth(0).PassThrough()
			if selected {
				text.Bold()
			}
		})
		if selected {
			a.focusSel("nav:smb:"+srv.ID, btn, 9)
		}
		if btn.Clicked() {
			a.switchTab(routeSMB)
			a.openSMB(srv.ID)
		}
	}
}
func (a *app) hasPrivateLibrary() bool {
	return len(a.media.servers) > 0 || len(a.smbServers()) > 0
}
func sidebarUtilityTabRow(c *ui.Context, kind routeKind, label string, selected bool) ui.Element {
	p := paletteFor(c)
	row := ui.Row(c.Key(label)).FillWidth().Height(34).Padding(0, 12).Gap(10).Radius(8).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(label)
	targetBg := ui.Transparent
	targetBorder := ui.Transparent
	targetFg := p.textMuted
	if selected {
		targetBg = p.surfaceSelected
		targetBorder = p.border
		targetFg = p.text
	} else if row.Hovered() {
		targetBg = accentAlpha(0.10)
		targetFg = p.text
	}
	fg := animateButtonChrome(row, "side-util", targetBg, targetBorder, targetFg)
	hover := harmonyHover(row)
	applyPressPose(row)
	row.Children(func() {
		if selected {
			ui.Box(c.Key("sidebar-ind-util")).Absolute().Left(0).Top(8).Bottom(8).Width(3).Radius(2).
				Background(p.accent).Transition(transMatchIndicator(sidebarIndicatorMatch{rail: false}, true)).PassThrough()
		}
		shift := harmonyShift(hover)
		icon := ui.Icon(c, tabIcon(kind)).Size(18, 18).TextColor(fg).PassThrough()
		if shift > 0.01 {
			icon.Translate(shift, 0)
		}
		text := ui.Text(c, label).FontSize(13).SingleLine().TextColor(fg).Grow(1)
		if selected {
			text.Bold()
		}
		if shift > 0.01 {
			text.Translate(shift, 0)
		}
	})
	return row
}
func sidebarActionButton(c *ui.Context, icon *ui.SVG, label, tooltip string) ui.Element {
	p := paletteFor(c)
	btn := ui.ButtonBase(c.Key("side-act-"+label)).FillWidth().Height(34).Padding(0, 12).Gap(10).Radius(8).
		Justify(ui.Start).AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(label).Tooltip(tooltip)
	bg := ui.Transparent
	fg := p.textMuted
	if btn.Hovered() {
		bg = p.surfaceHover
		fg = p.text
	}
	btn.Background(btn.AnimateColor("side-act-bg", bg, animColor))
	animFg := btn.AnimateColor("side-act-fg", fg, animColor)
	hover := harmonyHover(btn)
	applyPressPose(btn)
	btn.Children(func() {
		shift := harmonyShift(hover)
		ic := ui.Icon(c, icon).Size(18, 18).TextColor(animFg).PassThrough()
		txt := ui.Text(c, label).FontSize(13).TextColor(animFg).SingleLine().PassThrough()
		if shift > 0.01 {
			ic.Translate(shift, 0)
			txt.Translate(shift, 0)
		}
	})
	return btn
}
func navTabRow(c *ui.Context, kind routeKind, label string, selected, hasBadge bool) ui.Element {
	p := paletteFor(c)
	row := ui.Row(c.Key(label)).FillWidth().Height(36).Padding(0, 12).Gap(10).Radius(9).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(label)
	if hasBadge {
		row.Tooltip("追剧有新集更新")
	}
	targetBg := ui.Transparent
	targetBorder := ui.Transparent
	targetFg := p.textMuted
	if selected {
		targetBg = p.surfaceSelected
		targetBorder = p.border
		targetFg = p.text
	} else if row.Hovered() {
		// 悬停只把品牌色极淡地浸一层：侧栏紧贴窗口左边缘，原来的白色底和
		// 贴边光条快速进出时，看起来像窗口边框在主题色和白色之间跳。
		targetBg = accentAlpha(0.10)
		targetFg = p.text
	}
	fg := animateButtonChrome(row, "row", targetBg, targetBorder, targetFg)
	hover := harmonyHover(row)
	applyPressPose(row)
	row.Children(func() {
		if selected {
			ui.Box(c.Key("sidebar-ind-" + label)).Absolute().Left(0).Top(9).Bottom(9).Width(3).Radius(2).
				Background(p.accent).Transition(transMatchIndicator(sidebarIndicatorMatch{rail: false}, true)).PassThrough()
		}
		shift := harmonyShift(hover)
		icon := ui.Icon(c, tabIcon(kind)).Size(18, 18).TextColor(fg).PassThrough()
		if shift > 0.01 {
			icon.Translate(shift, 0)
		}
		text := ui.Text(c, label).FontSize(13.5).SingleLine().TextColor(fg).Grow(1)
		if selected {
			text.Bold()
		}
		if shift > 0.01 {
			text.Translate(shift, 0)
		}
		if hasBadge {
			ui.Box(c.Key("nav-follow-badge")).Size(7, 7).Radius(4).Background(p.accent).
				Label("追剧有新集").Transition(transMicroBadge).PassThrough()
		}
	})
	return row
}
func railNavButton(c *ui.Context, kind routeKind, label string, selected, hasBadge bool, height float32) ui.Element {
	p := paletteFor(c)
	tip := label
	if hasBadge {
		tip = label + "（有新集）"
	}
	row := ui.Row(c.Key("rail-" + label)).FillWidth().Height(height).Radius(12).
		Center().Cursor(ui.CursorPointer).Label(label).Tooltip(tip)
	targetBg := ui.Transparent
	targetBorder := ui.Transparent
	targetFg := p.textMuted
	if selected {
		targetBg = p.surfaceSelected
		targetBorder = p.border
		targetFg = p.text
	} else if row.Hovered() {
		targetBg = accentAlpha(0.10)
		targetFg = p.text
	}
	fg := animateButtonChrome(row, "rail", targetBg, targetBorder, targetFg)
	applyPressPose(row)
	row.Children(func() {
		if selected {
			ui.Box(c.Key("rail-ind-" + label)).Absolute().Left(0).Top(8).Bottom(8).Width(3).Radius(2).
				Background(p.accent).Transition(transMatchIndicator(sidebarIndicatorMatch{rail: true}, true)).PassThrough()
		}
		ui.Icon(c, tabIcon(kind)).Size(21, 21).TextColor(fg).PassThrough()
		if hasBadge {
			ui.Box(c.Key("rail-follow-badge")).Size(7, 7).Radius(4).Absolute().Right(10).Top(8).
				Background(p.accent).Label("追剧有新集").Transition(transMicroBadge).PassThrough()
		}
	})
	return row
}
func railIconButton(c *ui.Context, icon *ui.SVG, label, tooltip string, height float32) ui.Element {
	p := paletteFor(c)
	if tooltip == "" {
		tooltip = label
	}
	btn := ui.ButtonBase(c.Key("rail-action-" + label)).FillWidth().Height(height).Radius(9).
		Center().Cursor(ui.CursorPointer).Label(label).Tooltip(tooltip).TextColor(p.textMuted)
	bg := ui.Transparent
	fg := p.textMuted
	if btn.Hovered() {
		bg = p.surfaceHover
		fg = p.text
	}
	btn.Background(btn.AnimateColor("rail-btn-bg", bg, animColor))
	animFg := btn.AnimateColor("rail-btn-fg", fg, animColor)
	applyPressPose(btn)
	btn.Children(func() {
		ui.Icon(c, icon).Size(21, 21).TextColor(animFg).PassThrough()
	})
	return btn
}

type toolbarMetrics struct {
	height       float32
	navWidth     float32
	contentWidth float32
	searchTop    float32
	searchLeft   float32
	searchWidth  float32
	// 网站页第二只框：地址栏紧挨着搜索栏右边，后面才轮到那排图标。
	addrLeft  float32
	addrWidth float32
	// icons 是「那排动作图标这次画不画」：窄到地址栏连域名都看不全时，图标
	// 让位给地址栏。
	icons bool
	// twoRows 表示顶栏被拆成两行：第一行页面名加站内搜索，第二行地址栏加那排
	// 图标。窗口一窄，两个框加一排图标挤在一行里必然叠在一起。
	twoRows bool
	// 拆两行时那排图标自己算好落点，宽窄两套规格（尺寸、间距、行号）差得
	// 太多，不能在 webBarActions 里再猜一遍。
	actionsLeft float32
	actionsTop  float32
}

// showsLibrarySearch 决定顶栏那个搜索框在哪些页面出现。它是全局唯一的搜索
// 入口：首页搜片库、直播搜频道、网站当地址栏，页面内容里不再各摆一个。
//
// 现在它每页都在。以前只给五个根页面，结果进了详情、片源管理、下载这些页面
// 顶栏就空一块，想换个片名还得先退回首页——这正是"搜索栏不该是一个固定的
// 框"要解决的问题：框一直在，只是按页面换用途、换宽度、换前后挂件。
func (a *app) showsLibrarySearch() bool {
	return true
}

// 那排图标靠窗口右边摆：webBarActionsEdge 是图标右端距内容区右沿的距离（原来
// 留 166，宽窗口下空出一大片，收到 120 让它们更靠窗口按钮那边）。
//
// 图标本身 32 宽，两个挨着的图标之间只留 webBarActionsGap：6 的时候四个一组
// 还显得散，收到 2 更像一个整体，省下的宽度自动归地址栏。
const (
	webBarActionsGap   = 1
	webBarActionsWidth = 32*4 + webBarActionsGap*3
	webBarActionsEdge  = 120
	webBarActionsRight = 8
)

// 窄窗口（顶栏拆两行）里那排图标换成不铺底的小号：底框一撤，符号自己就把
// 距离撑开了，四个挨着排、间距 0 也不糊，还给地址栏多让出十几个像素。
const (
	webBarActionsNarrowSide = 30
	webBarActionsNarrowGap  = 0
)

// webBarActionsRowEdge 是拆成两行时图标右端距内容区右沿的距离：第二行在窗口
// 按钮下面，不用再让 120，收成 48 只为了不贴着窗口边缘。
const webBarActionsRowEdge = 48

// webBarActionsSpan 是那排图标整簇的宽度，两种规格分开算，谁也别猜谁。
func webBarActionsSpan(narrow bool) float32 {
	if narrow {
		return webBarActionsNarrowSide*4 + webBarActionsNarrowGap*3
	}
	return webBarActionsWidth
}

// webBarActions 是那排图标连同右侧内边距的总宽，留给旧算式扣减用。
const webBarActions = webBarActionsWidth + 8

// webAddressMinWidth 是地址栏「还认得出域名」的宽度下限。窄窗口算到这里就
// 别再挤了：要么把图标让出去（见 toolbarLayout），要么整条顶栏拆两行。
const webAddressMinWidth = 300

// 站内搜索框：地址栏右边、动作图标左边。默认宽度够放「在央视网里搜索」，
// 点进去往左长，词越长长得越多，盖在地址栏上是浮层，不挤别人。
const (
	webSiteSearchWidth      = 212
	webSiteSearchWidthFocus = 330
	webSiteSearchWidthFull  = 430
	webSiteSearchGap        = 8
)

// webBarTitleWidth 是网站页顶栏左边留给标题的那一段：跟首页、直播页的
// 「首页」「直播」落在同一处、同一字号（20），地址栏从它右边起，不是从
// 窗口最左边起——否则页面名一没，顶栏左边就空出一大块。104 刚好放下两个字，
// 再宽就是白留的空。
const webBarTitleWidth = 104

// webAddressWidth 是给地址栏预留的起步宽度：搜索栏按它算完自己的宽度，剩下
// 的地方归地址栏（宽窗口下地址栏还会接着往右长，见 toolbarLayout）。420 是
// 「一个完整网址加前后几个圆钮都放得下」的宽度，搜索栏因此比早先窄一截。
const webAddressWidth = 420

// webBarWindowButtons 是顶栏右侧必须让给窗口按钮（最小化/最大化/关闭）的那一段。
// 动作图标那一排自己带着这段余量，图标让位给地址栏时得把这笔账补上。
const webBarWindowButtons = 166

// toolbarSearchMinLeft 是搜索框在顶栏上的固定起跑线（首页、直播这些页）：
// 页面名长短不一，按标题实测宽度紧贴着放，换一页搜索框就左右跳一下。
const toolbarSearchMinLeft = 120

// webSiteSearchFits 判断一条顶栏放不放得下「站内搜索 + 地址栏」两个框：地址栏
// 至少要 webAddressMinWidth 才看得见域名，右侧还得让开窗口按钮。放不下时不再
// 砍掉站内搜索、让地址栏独占整行，而是只显示一个框、右边给一枚切换钮（见
// toolbar）：窄窗口里搜片和改地址都是常事，得能来回切。
func webSiteSearchFits(contentWidth float32) bool {
	return contentWidth-webBarTitleWidth-webSiteSearchWidth-webSiteSearchGap-webAddressMinWidth-webBarWindowButtons >= 0
}

// searchCollapsed：搜索框一直留在顶栏上，不再收成一枚图标按钮。
func (a *app) searchCollapsed() bool {
	return false
}

// searchWidthFor 按页面定搜索框的宽度：首页扫片库要宽，直播搜频道名短，// 历史追剧更短，网站页这条就是地址栏，宽度全给内容让路。
func (a *app) searchWidthFor(contentWidth float32) float32 {
	switch a.route() {
	case routeWeb:
		// 网站页一行里并排三样：左边搜索栏、右边地址栏、再右边那排图标。地址栏
		// 定宽（webAddressWidth），图标定宽，窗口按钮那一段先扣掉，剩下全归搜索栏。
		avail := contentWidth - 166 - webBarTitleWidth - webAddressWidth - 2*webSiteSearchGap - webBarActions
		return max(220, avail)
	case routeLive:
		return max(220, min(float32(440), contentWidth-2*192))
	case routeHistory, routeFavorites:
		return max(220, min(float32(420), contentWidth-2*192))
	}
	return max(220, min(float32(560), contentWidth-2*192))
}

// toolbarNavWidth 量出顶栏左边「页面名 +（直播页的）节目单时间」真正要占的
// 宽度，搜索框紧挨着它右边起——按字数估会多留一大块空白。
func (a *app) toolbarNavWidth(c *ui.Context) float32 {
	w := float32(0)
	if title := a.pageTitle(); title != "" {
		tw, _ := c.MeasureText(0, ui.Span{Text: title, Size: 20, Weight: 700})
		w = tw + 6
	}
	if chip := a.epgChipWidth(c); chip > 0 {
		if w > 0 {
			w += 10
		}
		w += chip
	}
	return w
}

// epgChipWidth 是「央视/卫视节目单 时:分」那一列文字的宽度：时间长短固定，
// 用一条样例量一次就够，不必等它真的填上时间。
func (a *app) epgChipWidth(c *ui.Context) float32 {
	if a.route() != routeLive {
		return 0
	}
	if a.live.cctvEPGAt.IsZero() && a.live.webEPGAt.IsZero() {
		return 0
	}
	sample := "央视节目单 00:00"
	now := a.liveNow()
	for _, at := range []time.Time{a.live.cctvEPGAt, a.live.webEPGAt} {
		if at.IsZero() {
			continue
		}
		if local := at.Local(); local.YearDay() != now.Local().YearDay() || local.Year() != now.Local().Year() {
			// 跨天时会多带一个「01-02」，样例跟着变长。
			sample = "央视节目单 00-00 00:00"
		}
	}
	w, _ := c.MeasureText(0, ui.Span{Text: sample, Size: 11})
	return w + 2
}

func (a *app) toolbarLayout(c *ui.Context) toolbarMetrics {
	width, _ := c.Size()
	sideW, _ := a.sidebarLayout(width)
	// Match shell's outer padding, sidebar, gap and content padding.
	contentWidth := max(0, width-20-sideW-10-16)
	// Equal space on either side keeps search centered as back appears.
	searchWidth := a.searchWidthFor(contentWidth)
	compact := searchWidth < 280
	if a.route() == routeWeb {
		// 网站页的「挤」只和两个框放不放得下有关：放得下就一直是一行（哪怕搜索
		// 框本身不宽），放不下才退成「一个框 + 切换钮」，不用换行那套。
		compact = !webSiteSearchFits(contentWidth)
	}
	searchLeft := (contentWidth - searchWidth) / 2
	if a.route() == routeWeb && !compact {
		// 地址栏靠在标题右边，右边整排让给网页动作图标。
		searchLeft = webBarTitleWidth
	}
	m := toolbarMetrics{
		height:       44,
		navWidth:     contentWidth,
		contentWidth: contentWidth,
		searchTop:    2,
		searchLeft:   searchLeft,
		searchWidth:  searchWidth,
		icons:        true,
	}
	if a.showsLibrarySearch() {
		if a.route() == routeWeb {
			if compact {
				// 一行塞不下两个框：拆成两行，两个框都在，谁也不用被切换钮顶掉。
				// 第一行「页面名 + 站内搜索」，第二行「地址栏 + 那排图标」——地址
				// 才是窄窗口里最常改的东西，得占醒目的一整条。
				//
				// 两行的右边距不一样：窗口按钮只压在顶栏最上面那 40 高的右边，所以
				// 第一行要让开 webBarWindowButtons，第二行在它下面，可以用满整条。
				m.twoRows = true
				m.height = 92
				m.searchTop = 50
				m.searchLeft = webBarTitleWidth
				m.searchWidth = max(0, contentWidth-webBarTitleWidth-webBarWindowButtons-webSiteSearchGap)
				m.navWidth = max(0, m.searchLeft-12)
				if m.searchWidth < 200 {
					// 连搜索框都不到 200：先舍页面名，把整条第一行给搜索。
					m.searchLeft, m.searchWidth = 0, max(0, contentWidth-webBarWindowButtons-webSiteSearchGap)
					m.navWidth = 0
				}
				// 第二行：图标靠右摆（给窗口按钮那列留一点空），剩下全归地址栏。
				m.addrLeft = 0
				rowEdge := float32(webBarActionsRowEdge)
				if contentWidth < 560 {
					// 窗口已经窄到极限（应用最小宽 640）：这点留白也不要了，图标
					// 贴到右沿，多出来的宽度全给地址栏。
					rowEdge = 8
				}
				addrWidth := contentWidth - rowEdge - webBarActionsSpan(true) - webSiteSearchGap
				m.actionsLeft = contentWidth - rowEdge - webBarActionsSpan(true)
				m.actionsTop = m.searchTop + (40-webBarActionsNarrowSide)/2
				if addrWidth < 240 {
					// 地址栏连域名都看不全：这排图标不画，整条给地址栏——改网址比
					// 按这几个键更要紧。
					m.icons = false
					m.addrWidth = contentWidth
				} else {
					m.icons = true
					m.addrWidth = addrWidth
				}
			} else {
				// 网站页在宽窗口：页面名在左，地址栏从它右边起（见下面的 addrWidth）。
				m.navWidth = m.searchLeft - 12
			}
		} else {
			// 非网站页：搜索框跟页面名同一行，标题区按实际文字量宽，
			// 剩下的宽度全给搜索框（最多 480，再宽就是一片空白）。
			navW := a.toolbarNavWidth(c)
			// 详情、播放这些页面顶上只有一枚圆返回、没有页面名，那一枚也得算进
			// 左边要占的地方，否则搜索框会压到返回键上。
			if navW == 0 && a.canGoBack() {
				navW = 34 + 10
			}
			reserve := float32(8)
			if contentWidth < 980 {
				reserve = 132
			}
			inline := contentWidth - navW - 12 - reserve
			if navW > 0 && inline < 240 {
				m.height, m.searchTop, m.searchLeft, m.searchWidth = 92, 52, 0, contentWidth
				m.navWidth = max(0, contentWidth-120)
			} else {
				// 有页面名、或者只有一枚圆返回键，都从同一条固定左边线起：页面名
				// 长短不一，紧贴着它放，换一页搜索框就在顶栏上左右跳一下。
				left := navW + 12
				if navW > 0 {
					left = max(toolbarSearchMinLeft, left)
				}
				width := max(240, min(float32(480), contentWidth-left-8-reserve))
				// 宽窗口把搜索框摆在内容区正中（窗口一拉宽就跟着走），页面名和
				// 节目单时间仍留在左边。窄到中线会压上标题时退回贴标题那套，
				// 顶栏永远只有一行。
				if centered := (contentWidth - width) / 2; centered > left {
					left = centered
				}
				m.navWidth = left
				m.searchLeft = left
				m.searchWidth = width
			}
		}
	} else {
		return m
	}
	if a.route() == routeWeb && !compact && a.webBarOwnsToolbar(m) {
		// 搜索栏在左、地址栏在右。地址栏一路长到那排图标跟前：图标组靠窗口右边
		// 定宽摆着，中间的空全归地址栏，网址能露更多，顶栏也不再有断口。
		m.addrLeft = m.searchLeft + m.searchWidth + webSiteSearchGap
		iconLeft := m.contentWidth - webBarActionsEdge - webBarActionsWidth
		addrWidth := iconLeft - webBarActionsGap - m.addrLeft
		if addrWidth < webAddressMinWidth {
			// 剩这点连域名都看不全：那排图标让出去，地址栏自己用满右边（窗口
			// 按钮那一段仍要让开）。
			m.icons = false
			addrWidth = m.contentWidth - webBarWindowButtons - webBarActionsRight - m.addrLeft
		}
		m.addrWidth = addrWidth
	}
	if a.searchCollapsed() {
		m.searchWidth = 40
		m.searchLeft = contentWidth - 40 - 150
		m.searchTop = 2
		m.navWidth = max(0, m.searchLeft-12)
	}
	return m
}
func (a *app) toolbar(c *ui.Context, m toolbarMetrics) {
	ui.Box(c).Key("toolbar").FillWidth().Height(m.height).Children(func() {
		bar := ui.Row(c).FillWidth().Height(44).AlignItems(ui.Center)
		if dragStripHeight(c) > 0 {
			// 双击标题带最大化/还原由 mygo 自己处理（DragWindow 的默认手势），
			// 这里不要再接 DoubleClicked：那会把元素标成可点击，拖动区就失效了。
			bar.DragWindow().Label("拖动窗口（顶栏）")
		}
		bar.Children(func() {
			if a.webBarOwnsToolbar(m) {
				// 网站页：左边照旧留「网站」两个字，位置、字号跟首页的「首页」、
				// 直播页的「直播」一模一样（同一行、同样的 20 号）。返回键不再重
				// 复画一枚——地址栏里已经有一个后退。
				if title := a.pageTitle(); title != "" {
					// PassThrough：标题是死字，压在拖动条上会把鼠标吃掉——点在
					// 字上拖不动窗口，点在字缝里才拖得动，手一歪就以为坏了。
					ui.Text(c, title).FontSize(20).Bold().SingleLine().Width(m.navWidth).MinWidth(0).
						PassThrough().ContentTransition(ctReplace)
				}
				return
			}
			ui.Row(c).Width(m.navWidth).MinWidth(0).Gap(10).AlignItems(ui.Center).Children(func() {
				if a.canGoBack() {
					p := paletteFor(c)
					// 返回键改成无边框的圆钮：平时只是枚淡图标，指上去才浮出
					// 浅底。顶栏就剩「圆返回 + 标题 + 圆搜索」，不再是一排方框。
					backBtn := ui.Button(c.Key("toolbar-back"), "").Size(34, 34).Radius(17).Padding(0).Center().
						Label("返回").Tooltip("返回上一页 (Esc)").Transition(transBackButton).Cursor(ui.CursorPointer)
					bg, fg := ui.Transparent, p.textMuted
					if backBtn.Hovered() {
						bg, fg = p.surfaceHover, p.text
					}
					backBtn.Background(backBtn.AnimateColor("back-bg", bg, animColor))
					backBtn.DrawOver(iconPaintAuto(iconBack, backBtn.AnimateColor("back-fg", fg, animColor)))
					if backBtn.Clicked() {
						a.goBack()
					}
				}
				if title := a.pageTitle(); title != "" {
					size := float32(20)
					if width, _ := c.Size(); width < 820 {
						// 手机和平板竖屏：标题让一格给顶栏，别和搜索框抢地方。
						size = 17
					}
					ui.Text(c, title).FontSize(size).Bold().SingleLine().Grow(1).MinWidth(0).
						PassThrough().ContentTransition(ctReplace)
				}
				// 节目单时间是缓存的，跟标题排在同一行、紧挨著搜索框，一眼看得
				// 见这张表是什么时候取的；搜索框右边留给窗口按钮，不抢。
				a.epgUpdatedChip(c, "live-epg-at")
			})
		})
		if a.showsLibrarySearch() {
			if a.webBarOwnsToolbar(m) && (m.addrWidth > 0 || m.twoRows) {
				a.webBarActions(c, m)
			}
			if a.route() == routeWeb && !webSiteSearchFits(m.contentWidth) {
				// 窄窗口拆两行以后两个框都在：第一行页面名 + 站内搜索，第二行地址
				// 栏（右边紧挨那排不铺底的图标）。没有切换钮——不用在「搜片」和
				// 「改网址」之间做选择，两条都在眼前。
				slot := a.librarySearch(c)
				slot.Absolute().Top(2).Left(m.searchLeft).Width(m.searchWidth)
				if m.addrWidth > 0 {
					addr := a.webAddressBar(c)
					addr.Absolute().Top(m.searchTop).Left(m.addrLeft).Width(m.addrWidth)
				}
				return
			}
			// Keep the same parent at both sizes so editing and the popup
			// survive resizing. Input sits above the draggable toolbar.
			slot := a.librarySearch(c)
			slot.Absolute().Top(m.searchTop).Left(m.searchLeft).Width(m.searchWidth)
			// 网站页第二只框：地址栏。它不跟搜索栏联动、也不随窗口伸缩，宽度是
			// 定值，右边紧贴着那排图标；搜索栏照常占剩下的地方。
			if m.addrWidth > 0 {
				addr := a.webAddressBar(c)
				addr.Absolute().Top(m.searchTop).Left(m.addrLeft).Width(m.addrWidth)
			}
		}
	})
}

// webBarOwnsToolbar：网站页在宽窗口下把整条顶栏交给地址栏和右边那排图标，// 标题与页面里的工具行都让位；窄窗口拆成两行，仍归它自己画。
func (a *app) webBarOwnsToolbar(m toolbarMetrics) bool {
	return a.route() == routeWeb && (m.height <= 44 || m.twoRows)
}

// webBarActions 是网站页顶栏右侧那四个图标：刷新（载入中变停止）、适应宽度、// DNS、收藏。文字说明全在悬停提示里，开关开了图标就亮。
func (a *app) webBarActions(c *ui.Context, m toolbarMetrics) {
	// 那排图标贴着内容区右边摆，不跟着地址栏走：地址栏长得再宽，图标的落点
	// 也不动，宽窄窗口下位置都是同一个。窄到地址栏都放不下时整排让位。
	if !m.icons {
		return
	}
	// 窄窗口（拆两行）里换成不铺底的小号图标，四个零间距挨着，落在第二行
	// 地址栏右边；宽窗口还是原来那套 32 带悬停底的圆钮。
	narrow := m.twoRows
	side, iconSide, gap := float32(32), float32(22), float32(webBarActionsGap)
	top := float32(11)
	left := m.contentWidth - webBarActionsEdge - webBarActionsSpan(narrow)
	if narrow {
		side, iconSide, gap = webBarActionsNarrowSide, 20, webBarActionsNarrowGap
		left, top = m.actionsLeft, m.actionsTop
	}
	loading := a.web.view != nil && !a.web.view.IsDestroyed() && !a.web.finished && a.web.view.Page().IsLoading()
	ui.Row(c.Key("web-bar-actions")).Absolute().Left(left).Top(top).Gap(gap).Children(func() {
		if loading {
			webIconButton(c, "stop", iconWebStop, "停止", "停止载入这一页", false, narrow, side, iconSide, func() {
				a.web.view.Page().Stop()
			})
		} else {
			webIconButton(c, "reload", iconWebReload, "刷新", "重新载入这一页", false, narrow, side, iconSide, func() {
				if a.web.view != nil && !a.web.view.IsDestroyed() {
					a.web.view.Page().Reload()
				}
			})
		}
		fitTip := "把整页缩到窗口宽度，站点太宽时不用横着滚；字会小一号"
		if a.web.fitToWidth {
			fitTip = "按 100% 显示：字最大最清楚，站点太宽时需要横向滚动"
		}
		webIconButton(c, "fit", iconWebFit, "适应宽度", fitTip, a.web.fitToWidth, narrow, side, iconSide, func() {
			a.web.fitToWidth = !a.web.fitToWidth
			a.web.fitViewWidth = 0
		})
		dnsTip := "这个站解析慢时点一下，换一组更快的 DNS"
		if a.web.dnsApplied {
			dnsTip = "已切到阿里/腾讯 DNS，点一下恢复系统自动获取"
		}
		if a.web.dnsPending != "" {
			dnsTip = "正在确认这个站的解析"
		}
		webIconButton(c, "dns", iconWebDNS, "DNS", dnsTip, a.web.dnsApplied, narrow, side, iconSide, func() {
			if a.web.dnsPending != "" {
				return
			}
			a.requestDNS(!a.web.dnsApplied)
		})
		saved := a.webPageSaved()
		starIcon, starTip := iconWebStar, "收藏这个网站"
		if saved {
			starIcon, starTip = iconWebStarOn, "取消收藏"
		}
		webIconButton(c, "star", starIcon, "收藏", starTip, saved, narrow, side, iconSide, func() {
			if a.webPageSaved() {
				a.removeWebSiteByURL(a.webSiteURL())
			} else {
				a.addWebSite()
			}
		})
	})
}

// webSiteSearchBoxWidth 按两个 0..1 的进度算宽度：kFocus 是点没点进去，
// kLong 是词的长短（12 个字算满）。两段叠加，所以点进去先长一截，码字再长。
func webSiteSearchBoxWidth(kFocus, kLong float32) float32 {
	return webSiteSearchWidth +
		(webSiteSearchWidthFocus-webSiteSearchWidth)*kFocus +
		(webSiteSearchWidthFull-webSiteSearchWidthFocus)*kLong
}

// webSearchHost 是「顶栏那个框该搜哪个站」：当前页是真站点就用它；停在搜索
// 引擎页或者空白页时，退回最近待过的那个站。网页可以乱跳，这个框认的始终是
// 用户点进来的那个网站。
func (a *app) webSearchHost() string {
	page := a.web.url
	if page == "" {
		page = a.web.input
	}
	if host := webHost(page); host != "" {
		if !webIsSearchEngine(page) {
			return host
		}
		// 停在搜索页：先看这条搜索是不是旧版拼出来的「site:某个站」，
		// 认得出就还它那个站，不认得出就往回找最近待过的站。
		if host := siteSearchFromEngineQuery(page); host != "" {
			return host
		}
	}
	return a.web.siteView
}

// webOnSite 判断当前这页是不是这个站的（自己的子域也算）。
func (a *app) webOnSite(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	cur := webHost(a.web.url)
	if host == "" || cur == "" {
		return false
	}
	return cur == host || strings.HasSuffix(cur, "."+host) || strings.HasSuffix(host, "."+cur)
}

// webSiteHome 是站点首页地址：只给了主机名就补 https://，结尾补斜杠。
func webSiteHome(host string) string {
	host = strings.TrimSpace(host)
	if host == "" {
		return ""
	}
	if !strings.Contains(host, "://") {
		host = "https://" + host
	}
	return strings.TrimRight(host, "/") + "/"
}

// webSiteSearchGo 把「在本站搜索」里的词交给眼前这个网站自己：表里有的站直接
// 拼它的搜索页；其余的把词填进页面自己的搜索框。**不再拼必应的 site: 查询**——
// 那是把用户送去搜索引擎，不是在站里搜。
func (a *app) webSiteSearchGo() {
	a.webSiteSearchQuery(strings.TrimSpace(a.web.siteQuery), "")
}

// webSiteSearchQuery 是站内搜索的实际执行体。zhOriginal 非空表示这个英文词
// 是从中文片名翻过来的，提示里要把原话一起说出来，免得用户以为搜错了。
func (a *app) webSiteSearchQuery(q, zhOriginal string) {
	if q == "" {
		a.setWebNotice("先输入要在站内搜的词")
		return
	}
	// 词留在框里：搜完还看得见自己搜的是什么，页面上翻到哪儿都能对照，
	// 想换个词直接在原词上改，不用重打。清空按框尾那个 ×。
	// 焦点多半还留在框里，先把它记成“这趟搜完了”，宽度收回去，别挡地址栏。
	a.web.siteSettled = true
	// 跨站搜索结果面板是给片名用的，站内搜索一开就别挡着网页了。
	a.web.searchOpen = false
	a.web.searchKw = ""

	host := a.webSearchHost()
	if host == "" {
		a.setWebNotice("先在左边选一个网站，再搜")
		return
	}
	// 只认英文名的站（JtgFlix）拿到中文片名时先翻成英文：直接拿中文去搜，
	// 结果页必然是空的，白跑一趟。译文有缓存，翻过一次就不再联网。
	if zhOriginal == "" && siteEngineWantsEnglish(host) && hasHanzi(q) {
		if en, ok := zhEnCached(q); ok {
			a.webSiteSearchQuery(en, q)
			return
		}
		if a.web.zhEnWait == q {
			a.setWebNotice("正在把「" + q + "」翻成英文，稍等一下")
			return
		}
		a.startZhEnTranslate(q, host)
		a.setWebNotice("JtgFlix 只认英文名，正在把「" + q + "」翻成英文")
		return
	}
	name := siteSearchLabel(host)
	a.web.siteRetried = false
	// 1. 表里有的站：搜索页是固定路由，直接过去最稳。
	if target, label := siteSearchURLForHost(host, q); target != "" {
		a.openWebURL(target)
		if zhOriginal != "" {
			a.setWebNotice("「" + zhOriginal + "」在 " + label + " 里按英文名搜「" + q + "」")
		} else {
			a.setWebNotice("在 " + label + " 里搜「" + q + "」")
		}
		return
	}
	// 2. 就在这个站的页面上：把词填进它自己的搜索框，按它自己的方式提交。
	// 页面还没刷完时别硬跑脚本——脚本会排队等页面，等到超时也交不上去；
	// 先记下来，等它加载完由 runPendingSiteSearch 接着搜。
	if a.webOnSite(host) {
		if a.webLoading() {
			a.web.sitePending, a.web.sitePendingHost, a.web.sitePendingAt = q, host, time.Now()
			a.setWebNotice("页面还在加载，刷完就在 " + name + " 里搜「" + q + "」")
			return
		}
		if a.webSiteSearchInPage(host, q) {
			a.setWebNotice("在 " + name + " 里搜「" + q + "」")
			return
		}
	}
	// 3. 不在站上（停在搜索页、空白页）：先回站首页，加载完接着搜。
	a.web.sitePending, a.web.sitePendingHost, a.web.sitePendingAt = q, host, time.Now()
	a.web.siteRetried = true
	a.openWebURL(webSiteHome(host))
	a.setWebNotice("回到 " + name + "，在站里搜「" + q + "」")
}

// webLoading 说网页是不是还在加载：加载中脚本会一直排队，不该在这时候跑。
func (a *app) webLoading() bool {
	view := a.web.view
	if view == nil || view.IsDestroyed() {
		return false
	}
	return !a.web.finished || view.Page().IsLoading()
}

// webSiteSearchInPage 在页面里跑站内搜索脚本。返回 false 表示没有可用的视图
// （还没打开或已经销毁），调用方得走跳转那条路。
func (a *app) webSiteSearchInPage(host, q string) bool {
	view := a.web.view
	if view == nil || view.IsDestroyed() {
		return false
	}
	page := a.web.url
	go func() {
		// 页面还在跳的时候脚本会报 ErrNavigated：停一下再试，别把这一趟白扔掉。
		var res any
		var err error
		for attempt := 0; attempt < 3; attempt++ {
			if attempt > 0 {
				time.Sleep(500 * time.Millisecond)
				if view.IsDestroyed() || a.web.url != page {
					return
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			res, err = view.Page().EvalContext(ctx, webSiteSearchScript(q))
			cancel()
			if err == nil {
				break
			}
		}
		if err != nil {
			logWebPlay("站内搜索：%s 脚本没跑成 err=%v", shortURL(page), err)
			a.setWebNotice("页面还在加载，等它刷完再按一次回车")
			if a.window != nil {
				a.window.Invalidate()
			}
			return
		}
		switch strings.TrimSpace(fmt.Sprint(res)) {
		case "form", "input", "filled":
			logWebPlay("站内搜索：%s 已交给站点自己的搜索框（%s）", shortURL(page), res)
		case "none":
			a.webSiteSearchHomeFallback(host, q, page)
		}
	}()
	return true
}

// webSiteSearchHomeFallback 这页没有搜索框（详情页、播放页、验证页）：先回首页
// 再试一次——大多数站的搜索框只在首页。已经回过了就明说没找到，不来回跳。
func (a *app) webSiteSearchHomeFallback(host, q, from string) {
	if host == "" || a.web.url != from {
		// 页面自己已经跳走了，这趟不用管。
		return
	}
	notice := func(text string) {
		a.setWebNotice(text)
		if a.window != nil {
			a.window.Invalidate()
		}
	}
	name := siteSearchLabel(host)
	if a.web.siteRetried {
		notice(name + " 的页面上没找到搜索框，可以手动点它的搜索")
		return
	}
	home := webSiteHome(host)
	if home == "" || from == home {
		notice(name + " 的页面上没找到搜索框，可以手动点它的搜索")
		return
	}
	a.web.siteRetried = true
	a.web.sitePending, a.web.sitePendingHost, a.web.sitePendingAt = q, host, time.Now()
	notice("这一页没有搜索框，回 " + name + " 首页再搜")
	_ = a.web.view.Page().LoadURL(home)
}

// runPendingSiteSearch 页面加载完之后接着搜：回首页补搜的那一趟靠它。
func (a *app) runPendingSiteSearch() {
	q := strings.TrimSpace(a.web.sitePending)
	if q == "" {
		return
	}
	host := a.web.sitePendingHost
	a.web.sitePending, a.web.sitePendingHost = "", ""
	if time.Since(a.web.sitePendingAt) > time.Minute {
		return
	}
	if host == "" || !a.webOnSite(host) {
		return
	}
	a.webSiteSearchInPage(host, q)
}

func openFileShortcutHint() string {
	if runtime.GOOS == "darwin" {
		return "⌘O"
	}
	return "Ctrl+O"
}

// epgUpdatedChip 在顶栏标题行画节目单时间（窄窗口那档用），只有直播页有。
// 央视和卫视不是一个节拍：央视每 20 分钟取一次，卫视每 2 小时一次。合成
// 一个时间去显示，等于把新取的那一方一起标旧，所以两行各说各的，字号不变。
// 以前这里只写「央视 22:27 / 卫视 22:27」，两个时间戳悬在那儿没人知道是
// 什么东西，所以两行都带上「节目单」三个字；刷新节奏放在 tooltip 里，
// 常驻文字只保留「谁 + 什么时候」。
func (a *app) epgUpdatedChip(c *ui.Context, key string) {
	if a.route() != routeLive {
		return
	}
	cctv, web := a.live.cctvEPGAt, a.live.webEPGAt
	if cctv.IsZero() && web.IsZero() {
		return
	}
	p := paletteFor(c)
	now := a.liveNow()
	ui.Column(c.Key(key)).Gap(1).Shrink(0).AlignItems(ui.End).
		Tooltip("节目单更新时间：央视每 20 分钟刷新，卫视每 2 小时刷新。搜索框里输节目名可以直接找正在播的台").
		Children(func() {
			line := func(label string, at time.Time) {
				if at.IsZero() {
					return
				}
				at = at.Local()
				stamp := at.Format("15:04")
				if at.YearDay() != now.Local().YearDay() || at.Year() != now.Local().Year() {
					// 跨天了还挂着昨天的节目单：只写 15:04 会被当成今天的。
					stamp = at.Format("01-02") + " " + stamp
				}
				ui.Text(c, label+"节目单 "+stamp).
					FontSize(11).FontFeatures("tnum").TextColor(p.textFaint).SingleLine()
			}
			line("央视", cctv)
			line("卫视", web)
		})
}

// searchSlot is the one search box the toolbar shows, and what it searches:// 首页查片库，直播查频道，网站当地址栏用。每个页面只有这一个搜索框，内容区// 不再各摆一个——省一行，也免得分不清哪个才管用。
type searchSlot struct {
	value       *string
	placeholder string
	label       string
	submitText  string
	submit      func()
}

func (a *app) searchSlot() searchSlot {
	switch a.route() {
	case routeLive:
		return searchSlot{
			value:       &a.live.query,
			placeholder: "搜索频道或节目",
			label:       "频道",
			submitText:  "过滤",
			submit:      func() {},
		}
	case routeHistory:
		// 历史页这条栏搜的是自己的播放记录，边打边过滤，不提交去别处。
		return searchSlot{
			value:       &a.history.query,
			placeholder: "搜索历史记录",
			label:       "片名",
			submitText:  "搜索",
			submit:      func() {},
		}
	case routeWeb:
		// 网站页这条搜索栏默认搜的是「这个网站内部」：词交给站点自己的搜索框，
		// 不经过任何搜索引擎。站名用短名（中文域名按 Unicode 显示）；网页要是
		// 停在搜索页或空白页，也仍然指着用户点进来的那个站。
		site := siteSearchLabel(a.webSearchHost())
		// 收藏夹里存的站名比域名好认：「只在 6v电影 搜」比「只在 6v520.tv 搜」像人话。
		if s, ok := a.webSiteByHost(a.webSearchHost()); ok && strings.TrimSpace(s.Name) != "" {
			site = s.Name
		}
		if site == "" {
			site = "本站"
		}
		// 唯一会变成「搜所有网站」的入口是侧栏那个「网站」菜单：点它说明用户想
		// 跨站找片，点开某一家则说明想在这家站内找（见 openWebSite）。
		if a.web.searchAll {
			return searchSlot{
				value:       &a.web.siteQuery,
				placeholder: "搜全部 " + strconv.Itoa(len(a.web.sites)) + " 个网站",
				label:       "片名",
				submitText:  "搜索",
				submit:      func() { a.startSiteSearchFlow(site) },
			}
		}
		return searchSlot{
			value:       &a.web.siteQuery,
			placeholder: "在 " + site + " 里搜",
			label:       "片名",
			submitText:  "搜索",
			submit:      func() { a.webSiteSearchGo() },
		}
	}
	return searchSlot{
		value:       &a.browser.query,
		placeholder: "搜索整个片库",
		label:       "片名",
		submitText:  "搜索",
		submit:      func() { a.searchLibrary() },
	}
}
func (a *app) librarySearch(c *ui.Context) ui.Element {
	p := paletteFor(c)
	slot := a.searchSlot()
	// 网站页的地址栏已经从这条里拆出去（webAddressBar），这里只管搜索栏：
	// 它跟首页、直播页是同一只框、同一套外观，只是提交的地方换成站内搜索。
	webBar := false
	view := ui.Box(c).Key("library-search").Height(40)
	if webBar {
		// 地址栏的底和阴影画在这层，不画在输入框上：网址一长，mygo 的输入框会把
		// 文本一路画到右边那枚「打开」底下（右 padding 只管光标和滚动，不管绘制），
		// 所以文字要单独裁一刀，裁掉的这层不能顺带把底色也裁没。
		//
		// 底色直接用主题的面板色 p.surface，不再自己调一个比顶栏亮一档的蓝：用户要的是
		// 软件自己的底色，不是另加一块色块。聚焦只换那圈 1px 描边，不换底。
		ring := p.borderControl
		if a.searchFocused {
			ring = p.accentBorder
		}
		view.Radius(20).
			Background(view.AnimateColor("search-fill", p.surfaceCardHover, animColor)).
			Border(1, view.AnimateColor("search-ring", ring, animColor)).
			Shadow(0, 5, 16, 0, ui.RGBA(0, 0, 0, 0.24))
	}
	view.Children(func() {
		rightPad := float32(84)
		if webBar {
			rightPad = 84
		}
		{
			suggests := a.searchSuggestions()
			switch a.route() {
			case routeLive, routeWeb:
				// 这里输的是频道名或网址，片库的补全只会碍事。
				suggests = nil
			}
			buildField := func(padR, padL float32) ui.Element {
				f := ui.Autocomplete(c, slot.value, suggests).Label(slot.label).Placeholder(slot.placeholder).
					Fill().Padding(0, padR, 0, padL).FontSize(14).Radius(20).
					FocusBind(&a.searchFocused, true).Bind(&a.searchFocus)
				// mygo 的输入框自带 1px 边框，聚焦时 styleFn（inputBorder）会把边框色
				// 改成主题 Accent——删掉我们自己的 Border 也去不掉，只能把宽度压成 0。
				f.BorderWidth(0, 0, 0, 0)
				return f
			}
			var field ui.Element
			if webBar {
				// 网址文字只活在后退键和「×清空」中间这一段，越界的一律裁掉。
				// 右边收到 82：清空键是 Right(40) 的 28 宽，左沿在 68，留 14 的呼吸，
				// 免得网址末尾紧贴着那个 ×。
				area := ui.Box(c).Key("library-search-area").
					Absolute().Top(0).Bottom(0).Left(46).Right(90).Clip()
				area.Children(func() {
					field = buildField(0, 0)
					// 输入框自己带一层灰底（#27272A），底色现在是外层 view 画的那块深蓝，
					// 不挖空就会在地址栏中间露出一条水泥色。
					field.Background(ui.Transparent)
				})
			} else {
				field = buildField(rightPad, 46)
				// 整条搜索框不画边，聚焦也不画——焦点靠整块淡淡染一层主色来表示，
				// 用户说的"框框"就是那圈 1px 描边。左边那枚放大镜是唯一的搜索符号。
				if a.searchFocused {
					field.Background(field.AnimateColor("search-fill", accentAlpha(0.09), animColor))
				} else if p.reduceTransparency || p.flatMat {
					field.Background(p.surface)
				} else {
					field.Material(p.searchMat).Shadow(0, 6, 18, 0, ui.RGBA(0, 0, 0, 0.24))
				}
			}
			if field.Changed() {
				a.focusSearchGrid = false
				if a.route() == routeLive {
					// 同一个输入框现在也管频道过滤，词一变就得重排列表。
					a.live.channelList = ui.ListState{}
				}
			}
			if field.Submitted() {
				slot.submit()
			}
			// 提交不再是一个独立的文字按钮：普通页把它收成框内左边那枚放大镜，
			// 有内容时亮成主色、空着时是淡的，提示挂在 tooltip 上。整条搜索框只
			// 有这一枚放大镜，右边只留语音和清空。
			ready := strings.TrimSpace(*slot.value) != ""
			if webBar {
				// 「打开」不再写字：文字按钮的宽度一变，字就跟着左右飘。换成一个
				// 28×28 的方按钮、离右边和下边各 6、图标居中，框宽怎么变它只跟着
				// 右边缘走，边距始终一样。
				open := ui.ButtonBase(c.Key("library-search-submit")).Label("打开").
					Tooltip("打开这个地址").
					Absolute().Right(6).Top(4).Size(32, 32).Radius(16).Padding(0).Center().
					Cursor(ui.CursorPointer).Transition(transMicroBadge)
				// 不铺底：地址栏里这一排（后退、打开、清空）只画符号，指上去才浮
				// 一层极淡的白，跟顶栏右边那四枚透明圆钮是同一个材质。
				oBg, oFg := ui.Transparent, p.textFaint
				if ready {
					oFg = p.text
				}
				if open.Hovered() {
					oBg, oFg = p.surfaceSubtle, p.text
				}
				open.Background(open.AnimateColor("open-bg", oBg, animColor))
				open.DrawOver(iconPaintAuto(iconWebGo, open.AnimateColor("open-fg", oFg, animColor)))
				applyPressPose(open)
				if open.Clicked() {
					slot.submit()
				}
			} else {
				submit := ui.ButtonBase(c.Key("library-search-submit")).Label("提交").
					Tooltip("搜索（也可以直接按回车）").
					Absolute().Left(6).Top(4).Size(32, 32).Radius(16).Padding(0).Center().
					Cursor(ui.CursorPointer)
				// 框里这两枚图标不铺任何底、也不描边：之前有内容时给放大镜铺一块
				// 主色圆底，玻璃主题下就成了框里套了个圆，看着像第二个输入框。
				// 有内容只把符号点亮成主色，指上去再整枚提亮。
				fg := p.textMuted
				if ready {
					fg = p.accent
				}
				if submit.Hovered() {
					fg = p.text
				}
				submit.Background(ui.Transparent)
				submit.DrawOver(iconPaintAuto(librarySearchIcon, submit.AnimateColor("search-go-fg", fg, animColor)))
				applyPressPose(submit)
				if submit.Clicked() {
					slot.submit()
				}
			}
			if webBar {
				// 地址栏左边那个后退键，省得再开一行工具条。28 的正圆、离左边和
				// 下面各 6，跟右边的「打开」「×」同一个规格。
				back := ui.ButtonBase(c.Key("search-back")).Label("后退").Tooltip("回到上一页").
					Absolute().Left(6).Top(4).Size(32, 32).Radius(16).Padding(0).Center().
					Cursor(ui.CursorPointer)
				// 跟「打开」「清空」一样：平时只是一枚淡符号，指上去才浮一层浅底。
				backBg, backFg := ui.Transparent, p.textMuted
				if back.Hovered() {
					backBg, backFg = p.surfaceSubtle, p.text
				}
				back.Background(backBg)
				back.DrawOver(iconPaintAuto(iconWebBack, backFg))
				if back.Clicked() && a.web.view != nil && !a.web.view.IsDestroyed() {
					a.web.view.Page().GoBack()
				}
			} else {
				// 语音不做自己的识别，直接调系统听写（Win+H）：说完的字落进当前
				// 输入框，语言跟着系统设置走。安卓、电视盒子端以后各接各的语音入口。
				// 语音键和右边那个清空键长得一样：28 的圆、淡底、无描边，图标居中。
				// 原来用 glassButton 带一圈边框，跟透明底的清空键并排时高矮轻重不齐。
				voice := ui.ButtonBase(c.Key("search-voice")).Label("语音输入").
					Tooltip("语音输入：调起系统听写（Win+H），说完直接填进这里").
					Absolute().Right(6).Top(4).Size(32, 32).Radius(16).Padding(0).Center().
					Cursor(ui.CursorPointer).Transition(transMicroBadge)
				// 语音键和清空键长得一样：只画符号、不铺底、不描边，指上去才浮
				// 一层极淡的白。搜索框里再套两个圆形色块，玻璃主题下像多了两个
				// 小按钮，反而不像一条输入框。
				vBg, vFg := ui.Transparent, p.textMuted
				if voice.Hovered() {
					vBg, vFg = p.surfaceSubtle, p.text
				}
				voice.Background(voice.AnimateColor("voice-bg", vBg, animColor))
				voice.DrawOver(iconPaintAuto(iconMic, voice.AnimateColor("voice-fg", vFg, animColor)))
				if voice.Clicked() {
					a.searchFocus.Focus()
					windowsDictation()
				}
			}
			if *slot.value != "" {
				// 地址栏里三个键一律 28 的圆、离上下和各自那侧的边 6、彼此也隔 6：
				// 从右往左是「打开」、清空、文字，谁都不挤谁。
				clearRight := float32(44)
				if webBar {
					clearRight = 44
				}
				// 清空键不用文字「×」——文字在按钮里基线偏上，看着不居中；
				// 换成 SVG 图标，跟语音键同一个 28 的圆，肩并肩齐平。
				clearBtn := ui.ButtonBase(c.Key("clear-search")).Label("清空搜索").Tooltip("清空").
					Absolute().Right(clearRight).Top(4).Size(32, 32).Radius(16).Padding(0).Center().
					Transition(transMicroBadge)
				// 同样不铺底：平时透明，指上去才浮一层浅白。
				cBg, cFg := ui.Transparent, p.textMuted
				if clearBtn.Hovered() {
					cBg, cFg = p.surfaceSubtle, p.text
				}
				clearBtn.Background(clearBtn.AnimateColor("clr-bg", cBg, animColor))
				clearBtn.DrawOver(iconPaintAuto(iconWebCloseWide, clearBtn.AnimateColor("clr-fg", cFg, animColor)))
				applyPressPose(clearBtn)
				if clearBtn.Clicked() {
					*slot.value = ""
					a.focusSearchGrid = false
					a.searchFocused = true
				}
			}
		}
	})
	return view
}

// webAddressBar 是网站页右边那只地址栏：后退、网址、清空、打开。它跟搜索栏
// 并排（搜索栏在左），不参与搜索栏那套联动宽度——宽度是定值 webAddressWidth，
// 右边紧接那排网页动作图标。底、描边、阴影画在外层 Box 上，网址文字单独裁一
// 刀：mygo 的输入框不按 padding 裁绘制，网址一长会糊到右边「打开」底下。
// webAddressSlide 算地址栏里那串网址要往左推多少：鼠标停在这条地址栏上、又没
// 在编辑时，把超出输入区的那一截推出去，让域名后面的路径也看得到。宽度用输入
// 框同一套字号量（14），不靠字符数估。
//
// 输入区是 Left 46 / Right 90 中间那一段（后退一枚、清空加打开两枚），
// 推出去的距离最多等于这段的宽度——再多也是白推，尾部已经在最右边了。
func (a *app) webAddressSlide(c *ui.Context, bar ui.Element) (slide, textWidth float32) {
	url := strings.TrimSpace(a.web.input)
	if url == "" || a.addrFocused || !bar.Hovered() {
		return 0, 0
	}
	width := bar.Bounds().W
	avail := width - 46 - 90
	if avail <= 0 {
		return 0, 0
	}
	tw, _ := c.MeasureText(0, ui.Span{Text: url, Size: 14})
	if tw <= avail {
		return 0, 0
	}
	// 多推一点：量出来的宽度和真正画出来的字宽会差小半个字符，正好卡在边上
	// 的话最后两位会被切掉。
	return min(tw-avail+28, avail), tw
}

func (a *app) webAddressBar(c *ui.Context) ui.Element {
	p := paletteFor(c)
	view := ui.Box(c).Key("web-address").Height(40)
	ring := p.borderControl
	if a.addrFocused {
		ring = p.accentBorder
	}
	view.Radius(20).
		Background(view.AnimateColor("addr-fill", p.surfaceCardHover, animColor)).
		Border(1, view.AnimateColor("addr-ring", ring, animColor)).
		Shadow(0, 5, 16, 0, ui.RGBA(0, 0, 0, 0.24))
	view.Children(func() {
		var field ui.Element
		// 网址比输入区宽、鼠标又停在这条地址栏上时，整串往左推，把后面的路径
		// 露出来；一移开就滑回去。正在编辑时不推——那时光标自己会跟着走。
		slide, textW := a.webAddressSlide(c, view)
		area := ui.Box(c).Key("web-address-area").
			Absolute().Top(0).Bottom(0).Left(46).Right(90).Clip()
		area.Children(func() {
			field = ui.Autocomplete(c, &a.web.input, nil).Label("网址或片名").
				Placeholder("输入网址，或直接输入片名").
				Fill().Padding(0, 0, 0, 0).FontSize(14).Radius(20).
				FocusBind(&a.addrFocused, true).Bind(&a.addrFocus)
			field.BorderWidth(0, 0, 0, 0)
			// 输入框自带一层灰底，底色归外层 Box，这里挖空。
			field.Background(ui.Transparent)
			if slide > 0 {
				// 输入框自己会把超宽的那截裁掉，光平移它只能推出左边、推不出
				// 尾巴。这一帧先把它的字藏掉，下面另画一行整串网址，裁切交给
				// area，整体左移多少由 slide 算好。
				field.TextColor(ui.Transparent)
				field.Opacity(0)
				ui.Text(c, strings.TrimSpace(a.web.input)).FontSize(14).TextColor(p.text).
					SingleLine().MinWidth(0).Width(textW*1.2+16).PassThrough().Absolute().Top(10).Left(0).
					AnimatePose(ui.Pose{X: -slide}, animLift)
			}
		})
		if field.Submitted() {
			a.webGo()
		}
		ready := strings.TrimSpace(a.web.input) != ""
		{
			// 「打开」跟后退、清空一个规格：28 的圆不铺底，只画符号。
			open := ui.ButtonBase(c.Key("address-go")).Label("打开").Tooltip("打开这个地址").
				Absolute().Right(6).Top(4).Size(32, 32).Radius(16).Padding(0).Center().
				Cursor(ui.CursorPointer).Transition(transMicroBadge)
			oBg, oFg := ui.Transparent, p.textFaint
			if ready {
				oFg = p.text
			}
			if open.Hovered() {
				oBg, oFg = p.surfaceSubtle, p.text
			}
			open.Background(open.AnimateColor("addr-go-bg", oBg, animColor))
			open.DrawOver(iconPaintAuto(iconWebGo, open.AnimateColor("addr-go-fg", oFg, animColor)))
			applyPressPose(open)
			if open.Clicked() {
				a.webGo()
			}
		}
		{
			back := ui.ButtonBase(c.Key("address-back")).Label("后退").Tooltip("回到上一页").
				Absolute().Left(6).Top(4).Size(32, 32).Radius(16).Padding(0).Center().
				Cursor(ui.CursorPointer)
			backBg, backFg := ui.Transparent, p.textMuted
			if back.Hovered() {
				backBg, backFg = p.surfaceSubtle, p.text
			}
			back.Background(backBg)
			back.DrawOver(iconPaintAuto(iconWebBack, backFg))
			if back.Clicked() && a.web.view != nil && !a.web.view.IsDestroyed() {
				a.web.view.Page().GoBack()
			}
		}
		if a.web.input != "" {
			clearBtn := ui.ButtonBase(c.Key("address-clear")).Label("清空地址").Tooltip("清空").
				Absolute().Right(44).Top(4).Size(32, 32).Radius(16).Padding(0).Center().
				Transition(transMicroBadge)
			cBg, cFg := ui.Transparent, p.textMuted
			if clearBtn.Hovered() {
				cBg, cFg = p.surfaceSubtle, p.text
			}
			clearBtn.Background(clearBtn.AnimateColor("addr-clr-bg", cBg, animColor))
			clearBtn.DrawOver(iconPaintAuto(iconWebCloseWide, clearBtn.AnimateColor("addr-clr-fg", cFg, animColor)))
			applyPressPose(clearBtn)
			if clearBtn.Clicked() {
				a.web.input = ""
				a.addrFocused = true
			}
		}
	})
	return view
}
func (a *app) statusView(c *ui.Context) {
	busy := a.busy()
	a.syncToastState(c, busy)
	if a.status == "" && !busy {
		return
	}
	p := paletteFor(c)
	toast := ui.Row(c.Key("status-toast")).Absolute().Right(16).Bottom(16).MaxWidth(640).Padding(9, 14).Gap(10).
		Radius(16).AlignItems(ui.Center).Transition(transToast)
	applyPane(toast, p, p.dialogMat)
	toast.Children(func() {
		if a.status != "" {
			ui.Text(c, a.status).Selectable().Grow(1).ContentTransition(ctReplace)
		}
		if !busy && a.toast.undoFn != nil {
			undoLabel := a.toast.undoLabel
			if undoLabel == "" {
				undoLabel = "撤销"
			}
			if primaryButton(c, undoLabel).Padding(5, 12).Clicked() {
				fn := a.toast.undoFn
				a.clearStatus()
				fn()
			}
		}
		if !busy && a.toast.altFn != nil {
			altLabel := a.toast.altLabel
			if altLabel == "" {
				altLabel = "下载"
			}
			if flatButton(c, altLabel).Label(altLabel).Clicked() {
				fn := a.toast.altFn
				a.clearStatus()
				fn()
			}
		}
		if busy {
			if flatButton(c, "取消").Label("取消加载").Clicked() {
				a.cancelJobs()
			}
		} else if a.toast.ttl == 0 && a.status != "" {
			if flatButton(c, "关闭").Label("关闭提示").Clicked() {
				a.clearStatus()
			}
		}
	})
}
func (a *app) openLinkDialog() {
	a.linkErr = ""
	a.linkOpen = true
	if strings.TrimSpace(a.rawURL) != "" {
		a.startLinkPreview(false)
	} else if a.linkPreview.State != linkPreviewLoading {
		a.linkPreview = linkPreviewState{}
	}
}

// submitLinkDialog handles Enter / the primary button: when a magnet or
// .torrent preview is ready it starts streaming the chosen file directly.
func (a *app) submitLinkDialog() {
	if a.linkPreview.isBT() {
		switch a.linkPreview.State {
		case linkPreviewReady, linkPreviewError:
			a.linkPreviewPlay()
		case linkPreviewLoading:
			a.setNotice("资源正在解析，请稍候")
		default:
			a.play()
		}
		return
	}
	a.play()
}

// linkDialog plays one address the user pastes, without a library.
func (a *app) linkDialog(c *ui.Context) {
	p := paletteFor(c)
	_, winH := c.Size()
	keyedDialog(c, "dlg-link", &a.linkOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(520).MaxWidth(520).MaxHeight(max(float32(260), winH-32)).Padding(24).Gap(12).Radius(26).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)
		ui.Text(c, "打开链接").FontSize(dialogTitleFontSize).Bold()
		hint := "粘贴视频直链（mp4 / m3u8）、magnet 磁力链接、.torrent 种子链接，或夸克、UC、阿里云盘、百度网盘、115 网盘、PikPak 分享链接。磁力/种子会先解析出文件列表，可以勾选下载或边下边播；所有下载都由幕光匣自行下载。"
		if mpvBackendSupported() || a.openMPV != nil {
			hint = "粘贴视频直链（mp4 / m3u8 / rtsp / rtmp）、magnet 磁力链接、.torrent 种子链接，或夸克、UC、阿里云盘、百度网盘、115 网盘、PikPak 分享链接。磁力/种子会先解析出文件列表，可以勾选下载或边下边播；所有下载都由幕光匣自行下载。"
		}
		ui.Scroll(c).FillWidth().MaxHeight(max(float32(120), winH-176)).Gap(12).ScrollbarStyle(appScrollbar).Children(func() {
			dialogLead(c, hint)
			urlInput := ui.TextInput(c, &a.rawURL).Label("地址").Placeholder("https://example.com/video.mp4、.torrent 种子链接、网盘分享链接或磁力链接").FillWidth().Height(44).AutoFocus()
			changed, submitted := urlInput.Changed(), urlInput.Submitted()
			if changed {
				a.onLinkInputChanged()
			}
			if submitted {
				a.submitLinkDialog()
			}
			if kindHint := recognizedLinkHint(a.rawURL); kindHint != "" {
				ui.Text(c.Key("link-kind"), kindHint).FontSize(13).TextColor(p.accent).Transition(transInlineBanner)
			}
			a.linkPreviewCard(c, p)
			ui.Collapsible(c.Key("link-advanced"), "高级选项（防盗链请求头，通常留空）", &a.linkAdvanced, func() {
				ui.Column(c).FillWidth().Padding(6, 0, 2, 0).Gap(10).Children(func() {
					ui.TextInput(c, &a.referer).Label("Referer").Placeholder("来源页地址（防盗链时填写）").FillWidth()
					ui.TextInput(c, &a.ua).Label("User-Agent").Placeholder("浏览器标识（通常留空）").FillWidth()
				})
			})
			if a.linkErr != "" {
				ui.Text(c.Key("link-err"), a.linkErr).FontSize(13).TextColor(p.warning).Transition(transInlineBanner)
			}
		})
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			preview := &a.linkPreview
			if preview.isBT() && preview.State != linkPreviewIdle {
				if glassButton(c, "取消").Clicked() {
					a.cancelLinkPreview()
					a.linkOpen = false
					a.linkErr = ""
				}
				switch preview.State {
				case linkPreviewReady:
					picked := preview.selectedCount()
					dl := glassButton(c, fmt.Sprintf("下载所选（%d）", picked)).Tooltip("只下载勾选的文件，保存到 " + downloadRoot)
					if picked == 0 {
						dl = dl.Disabled(true)
					}
					if dl.Clicked() {
						a.linkPreviewDownloadSelected()
					}
					if glassButton(c, "全部下载").Tooltip("下载种子里全部文件").Clicked() {
						a.linkPreviewDownloadAll()
					}
					ui.Box(c).Grow(1).PassThrough()
					play := primaryButton(c, "边下边播").Tooltip("从选中的视频开始边下边播，同一种子里的其他视频自动加入播单")
					if preview.videoCount() == 0 {
						play = play.Disabled(true).Tooltip("这个资源里没有可播放的视频文件，请使用「下载所选」")
					}
					if play.Clicked() {
						a.linkPreviewPlay()
					}
				case linkPreviewLoading:
					if glassButton(c, "直接下载全部").Tooltip("不等待解析，直接把整条资源加入下载页").Clicked() {
						a.linkPreviewDownloadAll()
					}
					ui.Box(c).Grow(1).PassThrough()
					primaryButton(c, "解析中…").Disabled(true)
				case linkPreviewError:
					if glassButton(c, "直接下载全部").Tooltip("不等待解析，直接把整条资源加入下载页").Clicked() {
						a.linkPreviewDownloadAll()
					}
					ui.Box(c).Grow(1).PassThrough()
					if primaryButton(c, "直接边下边播").Clicked() {
						a.linkPreviewPlay()
					}
				}
				return
			}
			if glassButton(c, "取消").Clicked() {
				a.cancelLinkPreview()
				a.linkOpen = false
				a.linkErr = ""
			}
			if glassButton(c, "下载").Tooltip("把这条链接加入下载页，由幕光匣自行下载").Clicked() {
				raw := a.rawURL
				a.cancelJob(jobLinkPreview)
				a.linkOpen = false
				a.linkErr = ""
				a.submitDownload(raw, "", false)
				a.openDownloadPage()
			}
			ui.Box(c).Grow(1).PassThrough()
			if primaryButton(c, "播放").Clicked() {
				a.submitLinkDialog()
			}
		})
	})
}
