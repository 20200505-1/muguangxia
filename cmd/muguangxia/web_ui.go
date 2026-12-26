package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// The 网站 page is a small browser: an address bar, the sites saved as links,
// and an isolated web view that renders the page so its own search box works.
// The view is untrusted: it gets no Go methods, only the site itself.

// webSiteUndoWindow 是删掉一个网站后「撤销」还留多久。普通提示 3.5 秒、
// 普通撤销 5 秒；删网站手滑概率高，给足 30 秒。
const webSiteUndoWindow = 30 * time.Second

type webSite struct {
	// ID 是这一条的身份证：删除、改名、撤销都按它找，不按网址找。
	// 按网址找的话，两条同域名的站（镜像站、http/https 两份）会互相顶掉，
	// 删掉一条还会把邻居的数据挤错位。
	ID   int64  `json:"id,omitempty"`
	Name string `json:"name"`
	URL  string `json:"url"`
	// Mirrors 是同一个站的备用域名：主域名打不开时按最快的那个顶上
	// （见 web_mirror.go）。列表里只占一张卡片，用户不用为镜像站点多存几条。
	Mirrors []string `json:"mirrors,omitempty"`
	// Custom marks a name the user typed, which the page title never overrides.
	Custom bool `json:"custom,omitempty"`
}

// The 网站 page always asks for the desktop template: the site's mobile
// template scales with the viewport, so a big window would only magnify it
// instead of showing more.

type webState struct {
	input        string
	url          string
	last         string
	user         string
	pass         string
	notice       string
	noticeAt     time.Time
	accountsOpen bool
	// needLogin 表示这个站真的挡了登录框（页面里出现了密码输入框）而本地没有
	// 存过账号：只有这种站才把账号密码那行露出来，其它站整行隐藏。
	needLogin   bool
	probeAt     time.Time
	hoverURL    string
	hoverText   string
	hoverAt     time.Time
	finished    bool
	dnsApplied  bool
	dnsDeclined bool
	dnsPending  string
	dnsCheckAt  time.Time
	tried       bool
	retried     bool
	failed      string
	startedAt   time.Time
	titleAt     time.Time
	readyAt     time.Time
	titleFor    string
	sites       []webSite
	path        string
	dnsPath     string
	statusCh    chan pageStatus
	// fitViewWidth 是上次做自动缩放评估时的视口设备宽度：只有它变了才重新
	// 量，见 applyFitZoom。fitToWidth 是「适应宽度」按钮的状态：让窄窗口里
	// 的固定宽度站点整页装下，代价是字会小一号，所以默认关。
	fitViewWidth float64
	fitToWidth   bool
	view         *mygo.WebView
	creds        *webCredStore
	routes       *routeStore
	route        webRouteInfo
	routeCh      chan webRouteInfo
	routeMu      sync.Mutex
	analyzing    map[string]bool
	// searchKw is the title the address bar searched across sources; the
	// results panel stays open until the user clears it.
	searchKw   string
	searchAt   time.Time
	searchOpen bool
	// siteQuery 是顶栏那个「在本站搜索」框里的字：回车后按当前站点自己的
	// 搜索地址跳过去，跳完就清空，别留在框里。
	siteQuery string
	// siteSettled 表示这一回已经搜过了：焦点还赖在框里，但别再撑着展开的宽度
	// 挡住刚跳过去的地址栏，等用户再点一下或再敲字才重新展开。
	siteSettled bool
	// searchAll 决定顶栏那个框搜哪儿：false 只在眼前这个站里搜（点开某个网站
	// 就是这个口径），true 才把词同时发给收藏夹里所有网站。只有从侧栏「网站」
	// 菜单进来时才切到 true——用户点菜单是想跨站找片，点某个站是想在站内找。
	searchAll bool
	// agg 是「全网搜」那一页的状态：一次关键词，同时问遍收藏的站点，按响应
	// 速度排开。非 nil 时网站页画的是这张结果表，网页先摘下来（见 webPage）。
	agg *siteAggregate
	// siteView 是最近待过的「真站点」主机名。网页要是停在搜索引擎页（旧版站内
	// 搜索会把词拼成必应的 site: 查询）或者空白页，顶栏那个框就靠它认回该搜的
	// 是哪个站——框里写的、回车搜的，都得是用户点进来的那个站。
	siteView string
	// sitePending 是等首页加载完再交给站点自己搜索框的词：当前这页没有搜索框
	// （在详情页、榜单页上）时先回站首页，加载完由 OnDidFinishLoad 接着搜。
	sitePending     string
	sitePendingHost string
	sitePendingAt   time.Time
	// zhEnCh 收「中文片名翻成英文」的结果，zhEnWait 记着是哪一趟在等它：
	// 英文站只认英文名，翻完得把词接回原来的搜索（见 web_translate.go）。
	zhEnCh   chan zhEnJob
	zhEnWait string
	zhEnHost string
	zhEnAt   time.Time
	// siteRetried 表示这一趟已经回首页补搜过一次：再找不到就明说没找到，
	// 不能在首页和当前页之间来回跳。
	siteRetried bool
	// loginReturn 记住“登录前正在看的那一页”：站点把登录框放在 /user/login，
	// 登录成功后会自己跳首页，用户本来要看的详情页就丢了。这里在跳回时补上。
	loginReturn string
	loginAt     time.Time
	// pendingSubmit 表示用户点了「填入」：登录页可能是从“请先登录”墙点进去的，
	// 要跨一次页面跳转才能填上，所以这个意愿得留着，等真正到了登录页再提交。
	pendingSubmit bool
	// autoSubmitAt/autoSubmitN 管住“进了登录页就自动提交”：填完就交，交完跳回
	// 原来那一页，全自动。密码错了站点会把登录页再刷一遍，所以同一轮最多交两次、
	// 两次之间隔开 45 秒，别把自己锁进死循环。
	autoSubmitAt time.Time
	autoSubmitN  int
	// session keeps cookies and site storage on disk, so a site that
	// remembers a login keeps it across runs.
	session *mygo.Session
	err     string
}

// webLast remembers the page the 网站 tab should reopen.
type webLast struct {
	URL string `json:"url"`
}

// webDNSPrefs remembers whether the user let the app change the system DNS.
type webDNSPrefs struct {
	Applied  bool `json:"applied"`
	Declined bool `json:"declined"`
}

// normalizeWebURL accepts what a person pastes: a bare host gets https://,
// and only http(s) is allowed into the view.
func normalizeWebURL(raw string) (string, error) {
	s := cleanUserURL(raw)
	if s == "" {
		return "", errors.New("请先输入网址")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("只支持 http/https 网址")
	}
	return u.String(), nil
}

func (a *app) restoreWebSites() {
	if !a.persist {
		return
	}
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	a.web.path = filepath.Join(filepath.Dir(sourcePath), "web-sites.json")
	sites, err := readJSONFile[[]webSite](a.web.path, "读取网站列表")
	if err != nil {
		return
	}
	a.web.sites = sites
	a.ensureWebSiteIDs()
	a.web.creds = newWebCredStore(filepath.Join(filepath.Dir(sourcePath), "web-creds.json"))
	a.web.creds.load()
	// 直读链路（取流、测速、接口解析）遇到登录墙时，用这里存的账号密码自己登一次。
	creds := a.web.creds
	webCredLookup = func(host string) (string, string, bool) {
		if host == "" {
			return "", "", false
		}
		if u, p, ok := creds.get(host); ok {
			return u, p, true
		}
		if key := webCredKey(host); key != "" && key != host {
			return creds.get(key)
		}
		return "", "", false
	}
	a.web.routes = newRouteStore(routeStorePath())
	a.web.routes.load()
	a.web.routeCh = make(chan webRouteInfo, 4)
	a.web.dnsPath = filepath.Join(filepath.Dir(sourcePath), "web-dns.json")
	if prefs, err := readJSONFile[webDNSPrefs](a.web.dnsPath, "读取 DNS 偏好"); err == nil {
		a.web.dnsApplied, a.web.dnsDeclined = prefs.Applied, prefs.Declined
	}
	if dnsLooksApplied() {
		a.web.dnsApplied, a.web.dnsDeclined = true, false
	}
	if last, err := readJSONFile[webLast](filepath.Join(filepath.Dir(sourcePath), "web-last.json"), "读取上次网站"); err == nil {
		a.web.last = last.URL
		// 旧版站内搜索会把词拼成「必应 + site:站」，留下一条必应页当作上次的网站。
		// 读进来就换成那个站的首页：重启不应该把人送回搜索引擎。
		if webIsSearchEngine(a.web.last) {
			if host := siteSearchFromEngineQuery(a.web.last); host != "" {
				a.web.last = webSiteHome(host)
			}
		}
		if host := webHost(a.web.last); host != "" && !webIsSearchEngine(a.web.last) {
			a.web.siteView = host
		}
	}
}

func (a *app) saveWebSites() {
	if !a.persist || a.web.path == "" {
		return
	}
	_ = writeJSONFile(a.web.path, a.web.sites)
}

func (a *app) saveDNSPrefs() {
	if !a.persist || a.web.dnsPath == "" {
		return
	}
	_ = writeJSONFile(a.web.dnsPath, webDNSPrefs{Applied: a.web.dnsApplied, Declined: a.web.dnsDeclined})
}

// setWebNotice shows a status line that fades after a few seconds.
func (a *app) setWebNotice(text string) {
	a.web.notice = text
	a.web.noticeAt = time.Now()
}

// requestDNS changes the system DNS: directly when the app is elevated,
// otherwise through an elevated copy of itself (Windows' UAC prompt).
func (a *app) requestDNS(enable bool) {
	if !a.persist {
		a.web.err = "当前模式不修改系统 DNS"
		return
	}
	if isElevated() {
		var err error
		if enable {
			err = applySystemDNS()
		} else {
			err = resetSystemDNS()
		}
		if err != nil {
			a.web.err = "设置 DNS 失败：" + err.Error()
			return
		}
		a.web.err = ""
		a.web.dnsApplied, a.web.dnsDeclined = enable, false
		a.saveDNSPrefs()
		if enable {
			a.setWebNotice("已把 DNS 切换为阿里 223.5.5.5 / 腾讯 119.29.29.29")
		} else {
			a.setWebNotice("已恢复为自动获取 DNS")
		}
		return
	}
	resultPath := filepath.Join(filepath.Dir(a.web.dnsPath), "dns-result.json")
	_ = os.Remove(resultPath)
	args := []string{"--result", resultPath}
	if enable {
		args = append([]string{"--apply-dns"}, args...)
	} else {
		args = append([]string{"--reset-dns"}, args...)
	}
	if err := relaunchElevated(args...); err != nil {
		a.web.err = "无法获取管理员权限：" + err.Error()
		return
	}
	a.web.err = ""
	a.setWebNotice("已请求管理员权限：请在 Windows 的确认框里点「是」（这就是系统 UAC，无法绕过）")
	if enable {
		a.web.dnsPending = "apply"
	} else {
		a.web.dnsPending = "reset"
	}
}

// checkDNSResult reads the elevated helper's report a moment after it ran.
func (a *app) checkDNSResult() {
	if a.web.dnsPending == "" || !a.persist {
		return
	}
	if time.Since(a.web.dnsCheckAt) < 800*time.Millisecond {
		return
	}
	a.web.dnsCheckAt = time.Now()
	resultPath := filepath.Join(filepath.Dir(a.web.dnsPath), "dns-result.json")
	result, err := readJSONFile[dnsResult](resultPath, "读取 DNS 结果")
	if err != nil {
		return
	}
	_ = os.Remove(resultPath)
	pending := a.web.dnsPending
	a.web.dnsPending = ""
	if !result.OK {
		a.web.err = "设置 DNS 失败：" + result.Err
		return
	}
	a.web.err = ""
	if pending == "apply" {
		a.web.dnsApplied, a.web.dnsDeclined = true, false
		a.setWebNotice("已把 DNS 切换为阿里 223.5.5.5 / 腾讯 119.29.29.29")
	} else {
		a.web.dnsApplied = false
		a.setWebNotice("已恢复为自动获取 DNS")
	}
	a.saveDNSPrefs()
}

// addWebSite keeps the page on show as a link in the list.
func (a *app) addWebSite() {
	raw := a.web.url
	if raw == "" {
		raw = a.web.input
	}
	target, err := normalizeWebURL(raw)
	if err != nil {
		a.web.err = err.Error()
		return
	}
	parsed, parseErr := url.Parse(target)
	if parseErr != nil {
		a.web.err = "网址无效"
		return
	}
	a.web.err = ""
	for _, site := range a.web.sites {
		if site.URL == target {
			return
		}
	}
	a.web.sites = append([]webSite{{ID: a.nextWebSiteID(), Name: a.siteName(parsed.Host), URL: target}}, a.web.sites...)
	a.saveWebSites()
}

// pageTitle reads the loaded page's <title> for the site list, falling back to
// the host when the page has none.
func (a *app) siteName(fallback string) string {
	if a.web.view != nil && !a.web.view.IsDestroyed() {
		if value, err := a.web.view.Page().Eval("document.title"); err == nil {
			if raw, ok := value.(string); ok {
				if title := sanitizeSiteTitle(raw); title != "" {
					return title
				}
			}
		}
	}
	return fallback
}

// sanitizeSiteTitle keeps a page title usable in the 184px sidebar.
func sanitizeSiteTitle(raw string) string {
	title := strings.Join(strings.Fields(raw), " ")
	if runes := []rune(title); len(runes) > 40 {
		title = strings.TrimSpace(string(runes[:40]))
	}
	return title
}

// nextWebSiteID 发一个新身份证：比现有最大的那个再大一号，
// 存成 JSON 里的 id 字段，重启之后还能对得上。
func (a *app) nextWebSiteID() int64 {
	var max int64
	for _, site := range a.web.sites {
		if site.ID > max {
			max = site.ID
		}
	}
	if max < 0 {
		max = 0
	}
	return max + 1
}

// ensureWebSiteIDs 给老文件里没有身份证明的条目补一个，补完写回磁盘。
// 只在升级那一次动，之后每条都有自己固定的 id。
func (a *app) ensureWebSiteIDs() {
	changed := false
	seen := make(map[int64]bool, len(a.web.sites))
	var max int64
	for _, site := range a.web.sites {
		if site.ID > max {
			max = site.ID
		}
	}
	for i := range a.web.sites {
		if a.web.sites[i].ID > 0 && !seen[a.web.sites[i].ID] {
			seen[a.web.sites[i].ID] = true
			continue
		}
		max++
		a.web.sites[i].ID = max
		seen[max] = true
		changed = true
	}
	if changed {
		a.saveWebSites()
	}
}

// webSiteByID 按身份证找这一条；找不到返回 false。
func (a *app) webSiteByID(id int64) (webSite, bool) {
	for _, site := range a.web.sites {
		if site.ID == id {
			return site, true
		}
	}
	return webSite{}, false
}

func (a *app) removeWebSite(id int64) {
	index := -1
	for i, site := range a.web.sites {
		if site.ID == id {
			index = i
			break
		}
	}
	if index < 0 {
		return
	}
	removed := a.web.sites[index]
	// 一定要新建切片再删：在 a.web.sites 自己身上就地过滤，等于一边遍历一边
	// 改底下的数组，后面几条会被前一条盖掉——「删一个，旁边的站名和网址全
	// 错位」就是这么来的。
	next := make([]webSite, 0, len(a.web.sites)-1)
	next = append(next, a.web.sites[:index]...)
	next = append(next, a.web.sites[index+1:]...)
	a.web.sites = next
	a.sidebarOrder = sidebarOrderState{}
	a.saveWebSites()
	// 误删是最容易发生也最伤人的一步：留撤销，而且比普通提示留得久——
	// 侧栏这一行就 40 像素高，手一滑点到叉就没了，5 秒根本不够去点「撤销」。
	a.setUndoNotice("已删除网站「"+removed.Name+"」", "撤销", func() {
		a.restoreWebSite(removed, index)
	})
	a.toast.ttl = webSiteUndoWindow
}

// restoreWebSite 把删掉的那条按原来的位置插回去：位置、id、备注都照旧。
func (a *app) restoreWebSite(site webSite, index int) {
	if _, ok := a.webSiteByID(site.ID); ok {
		return
	}
	if index < 0 || index > len(a.web.sites) {
		index = len(a.web.sites)
	}
	next := make([]webSite, 0, len(a.web.sites)+1)
	next = append(next, a.web.sites[:index]...)
	next = append(next, site)
	next = append(next, a.web.sites[index:]...)
	a.web.sites = next
	a.sidebarOrder = sidebarOrderState{}
	a.saveWebSites()
	a.setWebNotice("已恢复「" + site.Name + "」")
}

// removeWebSiteByURL 是给星标按钮用的：按网址找到那一条再按 id 删。
func (a *app) removeWebSiteByURL(target string) {
	if target == "" {
		return
	}
	for _, site := range a.web.sites {
		if site.URL == target {
			a.removeWebSite(site.ID)
			return
		}
	}
}

// openWebSite 打开侧栏里点的这一条：不管当前这页是不是同一个地址，都让它
// 重新拉一遍内容——点一下就该看到这个站，而不是「点了没反应」。
func (a *app) openWebSite(site webSite) {
	if a.route() != routeWeb {
		a.switchTab(routeWeb)
	}
	// 换站了：搜索框里那个词属于上一个站，留着会让人以为已经在这个站搜过。
	// 站内搜索自己跳搜索页走的是 openWebURL，不经过这里，词照旧留着。
	a.web.siteQuery = ""
	// 点开的是某一家：顶栏那个框从此只搜这家。全网搜要靠侧栏「网站」菜单切回来。
	a.web.searchAll = false
	// 有多域名备份的站先探一下哪个活着：主域名通就用主域名，不通换最快的备胎。
	target, err := normalizeWebURL(siteOpenURL(site))
	if err != nil {
		a.web.err = err.Error()
		return
	}
	if a.web.view != nil && !a.web.view.IsDestroyed() && a.web.url == target {
		a.reloadWebPage()
		return
	}
	a.openWebURL(target)
}

// reloadWebPage 原地重拉当前页：保留 cookie、登录态和滚动位置，只是内容重来。
func (a *app) reloadWebPage() {
	if a.web.view == nil || a.web.view.IsDestroyed() {
		return
	}
	a.web.finished, a.web.failed = false, ""
	a.web.startedAt = time.Now()
	a.web.view.Page().Reload()
	a.setWebNotice("正在重新加载这个网站")
}

// openWebURL loads a site in the embedded view, creating it once.
func (a *app) openWebURL(raw string) {
	target, err := normalizeWebURL(raw)
	if err != nil {
		a.web.err = err.Error()
		return
	}
	if a.window == nil || !a.windowReady {
		a.web.err = "当前窗口不支持内嵌网页"
		return
	}
	a.web.err = ""
	a.web.tried = true
	if a.web.view == nil || a.web.view.IsDestroyed() {
		if a.web.session == nil {
			a.web.session = mygo.NewSession("zhangping-web")
		}
		// 把内嵌浏览器的会话 cookie 借给 Go 直读：站点的人机验证通行证、登录态
		// 都在这个会话里，不借过去取流和测速就永远只能拿到验证页。
		sess := a.web.session
		webCookieHeader = func(host string) string {
			host = strings.ToLower(strings.TrimSpace(host))
			if host == "" {
				return ""
			}
			// cookie 可能挂在 www.xxx.com、也可能挂在 .xxx.com 或裸主域上，
			// 逐个域名问一遍；再不行就把会话里的 cookie 全拿出来按后缀筛。
			keys := []string{host}
			if base := webCredKey(host); base != "" && base != host {
				keys = append(keys, base)
			}
			var all []mygo.Cookie
			for _, k := range keys {
				if list, err := sess.Cookies.List(mygo.CookieFilter{Domain: k}); err == nil && len(list) > 0 {
					all = append(all, list...)
				}
			}
			if len(all) == 0 {
				if list, err := sess.Cookies.List(mygo.CookieFilter{}); err == nil {
					all = list
				}
			}
			if len(all) == 0 {
				return ""
			}
			header := formatCookiesForHost(all, host)
			if header == "" {
				// 少数情况下框架给的 Domain 是空的，按域名过滤会把整条都筛掉，
				// 那就退回不过滤：这一步只发给同一个站点，越界风险很小。
				header = formatCookiesLoose(all)
			}
			names := make([]string, 0, len(all))
			for _, c := range all {
				names = append(names, fmt.Sprintf("%s(%d)=%s", c.Name, len(c.Value), webCookiePeek(c.Value)))
			}
			logWebPlay("借用浏览器 cookie：%s 条=%d 头长=%d [%s]", host, len(all), len(header), strings.Join(names, " | "))
			return header
		}
		// 第三方站点页面要能把线路和磁力交回幕光匣（window.mygo.call），
		// 而框架有两道门：Untrusted 页面完全禁止调 Go 方法，可信页面还要
		// 用 TrustedOrigins 声明哪些来源算可信（默认只放行 file:// 和内置
		// 前端协议）。站点的域名会变，这里直接放行所有 http/https 来源，
		// 幕光匣对外只绑定了 webBridge 三个入口（播放线路、交给系统 BT、内置
		// BT 播放），页面拿到的能力就这些。
		options := mygo.PageOptions{
			Untrusted:            false,
			TrustedOrigins:       []string{"*"},
			BackgroundThrottling: mygo.ThrottlingOff,
			Session:              a.web.session,
		}
		options = webAdPageOptions(options)
		view, err := a.window.NewWebView(mygo.WebViewOptions{
			URL:  target,
			Page: options,
		})
		if err != nil {
			a.web.err = "打开网页失败：" + err.Error()
			return
		}
		view.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
			u, err := url.Parse(e.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
				e.PreventDefault()
			}
		})
		// 站点里的链接大多是 target="_blank" 或 window.open()，WebView2 会为它
		// 请求一个新窗口；内嵌视图是 Untrusted 又没有新窗口处理器，框架直接
		// 拒绝，表现出来就是“点了没反应”。这里把新窗口的地址改在当前视图内打开。
		view.Page().SetWindowOpenHandler(func(req mygo.WindowOpenRequest) *mygo.WindowOptions {
			if u, err := url.Parse(req.URL); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
				_ = view.Page().LoadURL(req.URL)
			}
			return nil
		})
		// 右键菜单由 WebView2 提供，文案是 Runtime 的界面语言（英文），
		// 这里在弹出前换成中文。
		view.Page().OnContextMenu(localizeWebContextMenu)
		view.Page().OnDidNavigate(func(raw string) {
			prev := a.web.url
			a.web.url, a.web.input = raw, raw
			// 只有真站点的页算「当前在看哪个网站」：搜索引擎页、空白页都不算，
			// 否则顶栏会跟着变成「在 cn.bing.com 搜索」。
			a.rememberWebSite(raw)
			// 换页就重新判断这个站要不要登录：上一页的结论不能留给下一页。
			a.web.needLogin = false
			if webIsLoginURL(raw) {
				// 进了登录页：把登录前那一页记下来，登录成功好跳回去。
				if a.web.loginReturn == "" && prev != "" && !webIsLoginURL(prev) {
					a.web.loginReturn = prev
				}
				// 地址都叫 login/signin 了，账号入口直接露出来，不用等探测。
				a.web.needLogin = true
				return
			}
			// 刚提交过登录，现在离开登录页了：自动跳回原来那一页。
			// 只认三分钟内的登录，避免用户过一会儿自己点导航还被拽回去。
			if a.web.loginReturn != "" && raw != a.web.loginReturn &&
				!a.web.loginAt.IsZero() && time.Since(a.web.loginAt) < 3*time.Minute {
				target := a.web.loginReturn
				a.web.loginReturn = ""
				a.web.pendingSubmit = false
				_ = view.Page().LoadURL(target)
			}
			// 已经不在登录页了，提交的意愿用不上了。
			a.web.pendingSubmit = false
			a.web.autoSubmitN = 0
		})
		view.Page().OnDidFinishLoad(func() {
			a.web.finished = true
			a.web.failed = ""
			// 换了页要重新量一次宽度：上一页的视口记录不作数了。
			a.web.fitViewWidth = 0
			a.autoFillCredential()
			// 站点自己的毛玻璃（backdrop-filter）在 WebView2 里每帧重算，
			// 压在别的窗口上时吸顶条会闪，先关掉。
			a.injectWebNoBlur(view)
			// 站点详情页里的播放线路与磁力由注入的面板解析出来。
			a.injectWebSpider(view)
			// 页面里的 <video> 一开播就把画面接管到幕光匣的播放器。
			a.injectTakeOver(view)
			// 上一趟站内搜索等的是这一页：现在把词交给它自己的搜索框。
			a.runPendingSiteSearch()
		})
		view.Page().OnDidFailLoad(func(err *mygo.LoadError) {
			// A failed redirect leaves the page usable (sites often bounce
			// http→https); only report failures that leave nothing.
			if err.Code == 9 {
				return
			}
			a.web.failed = fmt.Sprintf("%s（%d）", err.Description, err.Code)
		})
		a.web.view = view
		a.startPageWatcher(view)
	} else if err := a.web.view.Page().LoadURL(target); err != nil {
		a.web.err = "打开网页失败：" + err.Error()
		return
	}
	a.web.startedAt = time.Now()
	a.web.failed = ""
	a.web.retried = false
	a.web.finished = false
	// 从正常页面点进登录页时，把“刚才那一页”先记下来：a.web.url 在导航完成
	// 前就已经被改成目标地址了，只靠 OnDidNavigate 里的前后对比是比不出来的，
	// 登录成功后就跳不回去。
	if webIsLoginURL(target) && a.web.url != "" && !webIsLoginURL(a.web.url) {
		a.web.loginReturn = a.web.url
	}
	a.web.url, a.web.input = target, target
	a.rememberWebSite(target)
	// 搜索引擎页不当「上次看的网站」记：重启后应该回到站里，而不是回到必应。
	if !webIsSearchEngine(target) {
		a.web.last = target
	}
	a.web.notice = ""
	if host := webHost(target); host != "" {
		a.analyzeWebRoute(host)
		if cached, ok := a.web.routes.get(host); ok {
			a.web.route = cached
		}
	}
	if a.web.creds != nil {
		if user, _, ok := a.lookupWebCred(webHost(target)); ok {
			a.web.user = user
		}
	}
	a.saveWebLast()
}

// webEpisodeHint 占住上一集/下一集按钮的位置，用一句灰字说明已经到边了，
// 而不是摆一个点不动的按钮让人反复试。
func webEpisodeHint(c *ui.Context, text string) {
	ui.Text(c, text).FontSize(11).SingleLine().Padding(0, 3).
		TextColor(ui.RGBA(237, 238, 241, 0.52))
}

// webEpisodeKey 只留地址里能区分集数的那一段（去掉查询串和尾部斜杠）。
func webEpisodeKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		raw = raw[:i]
	}
	return strings.TrimRight(raw, "/")
}

// currentWebEpisodeIndex 返回这一集在页面清单里的位置，认不出来就是 -1。
func (a *app) currentWebEpisodeIndex() int {
	if len(a.playingWebEps) == 0 {
		return -1
	}
	if page := webEpisodeKey(a.playingWebPage); page != "" {
		for i, ep := range a.playingWebEps {
			if webEpisodeKey(ep.URL) == page {
				return i
			}
		}
	}
	if a.playingWebEp > 0 {
		for i, ep := range a.playingWebEps {
			if ep.Num == a.playingWebEp {
				return i
			}
		}
	}
	return -1
}

// playWebEpisode 切到站点清单里的某一集：让内嵌浏览器去开那一集的播放页，
// 页面自己起播后接管脚本会把画面再交回播放器，网页那层不会露出来。
func (a *app) playWebEpisode(i int) {
	if i < 0 || i >= len(a.playingWebEps) {
		return
	}
	ep := a.playingWebEps[i]
	if strings.TrimSpace(ep.URL) == "" {
		return
	}
	// BT 边下边播的播单条目指向本地流：直接在幕光匣内切流，不经过内嵌浏览器。
	if a.playingWebBT && isLocalStreamURL(ep.URL) {
		a.playBTWebEpisode(i)
		return
	}
	if a.player != nil {
		a.player.Pause()
	}
	// 从选集面板里点过来的：新流起来后别把面板收掉，接着挑下一集。
	a.panelReopenAfterSwitch = a.panelOpen
	if ep.Name != "" {
		a.setNotice("正在打开 " + ep.Name + "…")
	} else if ep.Num > 0 {
		a.setNotice(fmt.Sprintf("正在打开第 %d 集…", ep.Num))
	} else {
		a.setNotice("正在打开下一集…")
	}
	logWebPlay("切换网页集：第 %d 集 %s", ep.Num, shortURL(ep.URL))
	a.openWebURL(ep.URL)
	if a.window != nil {
		a.window.Invalidate()
	}
}

// playBTWebEpisode 切到同一个种子里的另一个视频文件，保留原磁力/种子地址、
// 哈希和整份播单，切过去后继续按真实文件索引汇报边下边播速度。
func (a *app) playBTWebEpisode(i int) {
	if i < 0 || i >= len(a.playingWebEps) {
		return
	}
	ep := a.playingWebEps[i]
	if a.player != nil {
		a.player.Pause()
	}
	a.panelReopenAfterSwitch = a.panelOpen
	name, line := a.playingName, a.playingWebLine
	stream, hash := a.playingWebStream, a.playingWebHash
	eps := append([]webEpisode(nil), a.playingWebEps...)
	if ep.Name != "" {
		a.setNotice("正在切换：" + ep.Name)
	} else {
		a.setNotice(fmt.Sprintf("正在切换第 %d 个视频…", ep.Num))
	}
	logWebPlay("切换 BT 播单：第 %d 个 %s", ep.Num, shortURL(ep.URL))
	if !a.playWebStream(ep.URL, webPlayRequest{Title: name, Line: line, Episode: ep.Name, URL: ep.URL, Eps: eps, Ep: ep.Num}) {
		return
	}
	a.playingWebStream, a.playingWebHash, a.playingWebBT = stream, hash, true
	a.playingWebBTIndex = streamFileIndex(ep.URL)
	a.startBTSpeedReport(hash, a.playingWebBTIndex, line, name)
	if a.window != nil {
		a.window.Invalidate()
	}
}

// streamFileIndex 从本地 BT 流地址（.../stream/<hash>?i=<idx>）里取回文件索引。
func streamFileIndex(raw string) int {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return -1
	}
	idx, err := strconv.Atoi(u.Query().Get("i"))
	if err != nil {
		return -1
	}
	return idx
}

// webRowButton is the small glyph button used by the sidebar site rows.
func webRowButton(c *ui.Context, glyph, tooltip string) ui.Element {
	p := paletteFor(c)
	btn := ui.ButtonBase(c).Width(20).Height(20).Radius(6).Center().
		Cursor(ui.CursorPointer).Label(tooltip).Tooltip(tooltip)
	bg := ui.Transparent
	// 行内两枚小钮用主文本色：行卡片在玻璃主题下是浅色半透明面，
	// 次一级的灰在这上面会"融"进去，看不清。
	fg := p.text
	if btn.Hovered() {
		bg = p.surfaceHover
		fg = p.text
	}
	btn.Background(btn.AnimateColor("web-row-bg", bg, animColor))
	anim := btn.AnimateColor("web-row-fg", fg, animColor)
	applyPressPose(btn)
	btn.Children(func() {
		ui.Text(c, glyph).FontSize(13).TextColor(anim).PassThrough()
	})
	return btn
}

// sidebarDragState 记住网站侧栏上一次“按住拖动”的手势：拖动时列表跟手滚，
// 松手按最后的速度再滑一点，并且把拖完那一下的点击吞掉，免得手一松就打开网站。
type sidebarDragState struct {
	active     bool
	moved      bool
	sum        float32 // 本次按下累计纵向位移，用来绕过 slop
	startY     float32
	lastY      float32
	velocity   float32 // DIP/秒，向下为正
	lastAt     time.Time
	suppressTo time.Time
}

// sidebarDragSlop 是判定成拖动的最小位移：比它小还是点击。
const sidebarDragSlop = 4

// sidebarRowPitch 是一行占的纵向高度：行高 40 加列间距 2。
const sidebarRowPitch = 42

// orderDebug 打开侧栏排序的临时日志，用 XM_ORDER_DEBUG=1 启动时生效。
var orderDebug = os.Getenv("XM_ORDER_DEBUG") != ""

// sidebarOrderState 记录“按住某一行上下拖动、把它挪到新位置”的过程。
// 拖动时被拖的那行跟着手走，中间的行整体让位，松手落位并写回配置。
type sidebarOrderState struct {
	active   bool
	from     int
	to       int
	startY   float32
	hasStart bool
	offset   float32
	moved    bool
}

// trackSidebarReorder 让按住条目上下拖动改变它的顺序：位置取自指针本身，
// 不依赖框架把这一行认成“正在拖的那个”（行里还有子元素会先接住按下）。
// 松手时通过 commit 把 from 挪到 to。
//
// 量位移必须拿一个“不会跟着动”的参照物（track，一般是外层那一列）：被拖
// 的那行自己正被 translate 推着走，用它的 local y 去算会自己抵掉一半，拖
// 两格只挪一格。
func (a *app) trackSidebarReorder(track, row ui.Element, d *sidebarOrderState, index, count int, commit func(from, to int)) {
	button, held := row.PressedButton()
	held = held && button == 0
	if held {
		_, py, _ := track.PointerPosition()
		if !d.active {
			d.active, d.from, d.to, d.moved = true, index, index, false
			d.startY, d.offset, d.hasStart = py, 0, true
		}
		if d.hasStart {
			d.offset = py - d.startY
			if absFloat(d.offset) > sidebarDragSlop {
				d.moved = true
			}
			target := d.from + int(math.Round(float64(d.offset/sidebarRowPitch)))
			if target < 0 {
				target = 0
			}
			if target > count-1 {
				target = count - 1
			}
			d.to = target
		}
		row.Cursor(ui.CursorGrabbing)
		if orderDebug {
			logWebPlay("侧栏排序调试：i=%d y=%.1f start=%.1f off=%.1f to=%d", index, py, d.startY, d.offset, d.to)
		}
		return
	}
	if !d.active || d.from != index {
		return
	}
	from, to, moved := d.from, d.to, d.moved
	*d = sidebarOrderState{}
	if moved {
		// 拖完那一下别顺带触发点击。
		a.sidebarDrag.suppressTo = time.Now().Add(300 * time.Millisecond)
		commit(from, to)
	}
}

// rowShift 返回某一行在拖动过程中应该偏移多少：被拖的那行跟手，
// 被越过的行整格让位。
func (a *app) rowShift(d *sidebarOrderState, index int) float32 {
	if d == nil || !d.active || !d.moved {
		return 0
	}
	switch {
	case index == d.from:
		return d.offset
	case d.from < index && index <= d.to:
		return -sidebarRowPitch
	case d.to <= index && index < d.from:
		return sidebarRowPitch
	}
	return 0
}

// commitSidebarOrder 把被拖的网站插到目标位置，写回 web-sites.json。
func (a *app) commitSidebarOrder(from, to int) {
	sites := a.web.sites
	if from < 0 || from >= len(sites) || to < 0 || to >= len(sites) || from == to {
		return
	}
	next := make([]webSite, 0, len(sites))
	item := sites[from]
	for i, s := range sites {
		if i == from {
			continue
		}
		if len(next) == to {
			next = append(next, item)
		}
		next = append(next, s)
	}
	if len(next) < len(sites) {
		next = append(next, item)
	}
	a.web.sites = next
	a.saveWebSites()
}

// sidebarDragSwallowed 报告这次点击是不是刚拖完留下的那一下。
func (a *app) sidebarDragSwallowed() bool {
	return !a.sidebarDrag.suppressTo.IsZero() && time.Now().Before(a.sidebarDrag.suppressTo)
}

// trackSidebarDrag 把“按住上下移动”换成滚动：跟手、松手带惯性，光标换成抓取
// 手势，拖起来像直接抓着这张清单。挂在侧栏滚动容器上，用框架自带的
// Pressed/Dragged/DragEnded，拖动时框架自己会吞掉那一下点击。
func (a *app) trackSidebarDrag(box ui.Element, scroll *ui.ScrollState) {
	d := &a.sidebarDrag
	if scroll == nil {
		return
	}
	_, _, over := box.PointerPosition()
	draggable := scroll.MaxY > 1
	// Pressed() 要求指针仍在元素矩形内，四十像素高的行一拖就走出去，
	// 所以用 PressedButton()——按下去之后手指走到哪里都还算按着它。
	button, held := box.PressedButton()
	held = held && button == 0
	if draggable && (over || d.active) {
		if d.active {
			box.Cursor(ui.CursorGrabbing)
		} else {
			box.Cursor(ui.CursorGrab)
		}
	}

	if held && draggable {
		if !d.active {
			// 这一帧才知道手按住的是这张清单，下一帧起开始跟手。
			d.active, d.moved, d.sum, d.velocity = true, false, 0, 0
			return
		}
		if _, dy, ok := box.Dragged(); ok && dy != 0 {
			d.sum += dy
			if absFloat(d.sum) > sidebarDragSlop {
				d.moved = true
			}
			scroll.Y = clampSidebarScroll(scroll.Y-dy, scroll.MaxY)
			if vx, vy := box.DragVelocity(); vy != 0 || vx != 0 {
				d.velocity = vy
			}
		}
		return
	}

	if _, vy, ok := box.DragEnded(); ok && d.active {
		swallowed := d.moved
		d.active, d.moved, d.sum = false, false, 0
		if swallowed {
			d.suppressTo = time.Now().Add(260 * time.Millisecond)
			if v := vy; v == 0 {
				v = d.velocity
			} else {
				d.velocity = v
			}
			if d.velocity != 0 {
				scroll.ScrollTo(0, clampSidebarScroll(scroll.Y-d.velocity*0.18, scroll.MaxY), ui.Smooth)
			}
		}
	}
	d.velocity = 0
}

func clampSidebarScroll(v, max float32) float32 {
	if v < 0 || math.IsNaN(float64(v)) {
		return 0
	}
	if max > 0 && v > max {
		return max
	}
	return v
}

func absFloat(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

// sidebarWebSites unfolds the 网站 entry: the saved sites as links, like the
// live tab's channel groups.
// webSiteCurrent 说这个站是不是眼前正在浏览的那个：主域名或任一备用域名对上
// 都算。网页停在搜索引擎页、空白页时，webSearchHost 会退回最近待过的那个站，
// 所以这里拿它比，而不是直接比地址栏——不然一跳到搜索页高亮就灭了。
func (a *app) webSiteCurrent(site webSite) bool {
	cur := strings.ToLower(strings.TrimSpace(a.webSearchHost()))
	if cur == "" {
		return false
	}
	cands := make([]string, 0, len(site.Mirrors)+1)
	cands = append(cands, site.URL)
	cands = append(cands, site.Mirrors...)
	for _, c := range cands {
		c = strings.ToLower(strings.TrimSpace(c))
		if h := webHost(c); h != "" {
			c = h
		} else if i := strings.IndexAny(c, "/?#"); i >= 0 {
			c = c[:i]
		}
		if c == "" {
			continue
		}
		if cur == c || strings.HasSuffix(cur, "."+c) || strings.HasSuffix(c, "."+cur) {
			return true
		}
	}
	return false
}

func (a *app) sidebarWebSites(c *ui.Context, rowH float32) {
	p := paletteFor(c)
	rowH = 42
	column := ui.Column(c.Key("sidebar-web-sites")).FillWidth().Padding(0, 0, 2, 16).Gap(2).
		Transition(transInlineReveal)
	column.Children(func() {
		if len(a.web.sites) == 0 {
			ui.Text(c, "还没有收藏的网站").FontSize(11.5).TextColor(p.textFaint).Padding(2, 10)
		}
		for index, item := range a.web.sites {
			site := item
			removed := false
			line, lineColor := site.URL, p.textMuted
			if a.web.hoverURL == site.URL && time.Since(a.web.hoverAt) < 1500*time.Millisecond {
				line = a.web.hoverText
				lineColor = p.text
				if line == "删除网站" {
					lineColor = p.warning
				}
			}
			hint := "点一下打开这个网站，双击复制它的网址"
			if len(site.Mirrors) > 0 {
				// 带备胎域名的站（同一套站挂了多个域名）说清楚：卡片只有一张，
				// 主域名打不开时程序会自己换一个，用户不用手动点备胎。
				hint += fmt.Sprintf("；另有 %d 个备用域名，主域名打不开会自动换", len(site.Mirrors))
			}
			row := ui.Row(c).FillWidth().Height(rowH).Padding(0, 6).Gap(6).Radius(10).
				AlignItems(ui.Center).Cursor(ui.CursorPointer).
				Label("打开 " + site.Name).Tooltip(hint)
			dragging := a.sidebarOrder.active && a.sidebarOrder.moved && a.sidebarOrder.from == index
			applyInteractiveSurface(row, p, 10, row.Hovered() && !dragging)
			// 正在浏览的这个站：跟侧栏选中的菜单项用同一套语言——主色淡淡染一层底、
			// 一圈主色描边、左边一条 3px 主色竖条、标题加粗。侧栏底色本来就深，
			// 用 surfaceSelected 那档灰底几乎看不出来，这里直接上主色，扫一眼就知道
			// 网页停在哪一家。
			current := a.webSiteCurrent(site)
			if current {
				row.Border(1, p.accentBorder)
			}
			if dragging {
				// 抬起：压过邻居、加一层更沉的影子，看得出是“拿在手里”。
				row.ZIndex(20).Shadow(0, 16, 34, 0, ui.RGBA(0, 0, 0, 0.55))
			}
			hover := harmonyHover(row)
			if a.sidebarOrder.active && a.sidebarOrder.moved {
				// 拖动时不做悬停位移与按钮浮出：整张清单跟着手走，不会一格一格抖。
				hover = 0
			}
			row.Translate(0, a.rowShift(&a.sidebarOrder, index))
			row.Children(func() {
				if current {
					// 铺在行自己身上的一层主色：applyInteractiveSurface 在玻璃主题下
					// 画的是材质，改 Background 盖不住它，所以另铺一层薄底，一定看得见。
					ui.Box(c.Key("web-site-current-"+strconv.FormatInt(site.ID, 10))).
						Absolute().Top(0).Left(0).Right(0).Bottom(0).Radius(10).
						Background(accentAlpha(0.26)).PassThrough()
				}
				harmonyWash(c, "web-site-wash-"+strconv.FormatInt(site.ID, 10), p, row, 10)
				if current {
					ui.Box(c.Key("web-site-ind-"+strconv.FormatInt(site.ID, 10))).
						Width(3).Height(20).Radius(2).Shrink(0).
						Background(p.accent).PassThrough()
				}
				shift := harmonyShift(hover)
				ui.Column(c).Grow(1).MinWidth(0).Gap(0).Children(func() {
					title := ui.Text(c, site.Name).FontSize(12.5).Bold().SingleLine()
					if current {
						title.TextColor(p.text)
					}
					// 网址这一行平时截断成一行，鼠标停在这张卡片上才向左慢慢流，
					// 把后半截露出来：侧栏就这么宽，长网址（带 /voddetail/… 的那种）
					// 靠省略号是看不全的。
					sub := ui.Box(c).Grow(1).MinWidth(0)
					if shift > 0.01 {
						title.Translate(shift, 0)
						sub.Translate(shift, 0)
					}
					sub.Children(func() {
						a.hoverMarqueeText(c, marqueeTextOptions{
							key:      "web-site-url-" + strconv.FormatInt(site.ID, 10),
							text:     line,
							fontSize: 11,
							color:    lineColor,
							hovered:  row.Hovered() && !dragging,
							grow:     true,
						})
					})
				})
				// 两枚行内小钮自己一组、只隔 2：跟着行 gap(6) 会显得散。
				ui.Row(c).Gap(2).AlignItems(ui.Center).Children(func() {
					edit := webRowButton(c, "✎", "修改备注").Opacity(harmonyRowButtonOpacity(hover))
					if edit.Hovered() {
						a.web.hoverURL, a.web.hoverText, a.web.hoverAt = site.URL, "修改备注", time.Now()
					}
					if edit.Clicked() {
						removed = true
						a.webRenameOpen = true
						a.webRenameID = site.ID
						a.webRenameURL = site.URL
						a.webRenameName = site.Name
					}
					del := webRowButton(c, "×", "删除网站").Opacity(harmonyRowButtonOpacity(hover))
					if del.Hovered() {
						a.web.hoverURL, a.web.hoverText, a.web.hoverAt = site.URL, "删除网站", time.Now()
					}
					if del.Clicked() {
						removed = true
						a.removeWebSite(site.ID)
					}
				})
			})
			// 双击复制网址：侧栏里的网址是截断的，想拿走去别处用，双击比
			// 先打开页面再复制地址栏快。
			doubleClicked := !removed && row.DoubleClicked()
			if doubleClicked {
				// 第二下到了：取消刚才被压住的那次单击，只复制不打开。
				a.webSiteDoubleClicked(site, c)
			}
			if !removed && !doubleClicked && row.Clicked() && !a.sidebarDragSwallowed() {
				// 压 220ms 再打开：这段窗口里来了第二下就是双击，只复制网址。
				a.queueWebSiteOpen(site)
			}
			a.trackSidebarReorder(column, row, &a.sidebarOrder, index, len(a.web.sites), a.commitSidebarOrder)
		}
		addRow := ui.Row(c).FillWidth().Height(32).Padding(0, 6).Gap(6).Radius(10).
			AlignItems(ui.Center).Cursor(ui.CursorPointer).Label("添加网站").Tooltip("添加网站到列表")
		applyInteractiveSurface(addRow, p, 10, addRow.Hovered())
		addHover := harmonyHover(addRow)
		applyPressPose(addRow)
		addRow.Children(func() {
			harmonyWash(c, "web-site-wash-add", p, addRow, 10)
			txt := ui.Text(c, "＋ 添加网站").FontSize(12).TextColor(p.textMuted).Grow(1)
			if s := harmonyShift(addHover); s > 0.01 {
				txt.Translate(s, 0)
			}
		})
		if addRow.Clicked() && !a.sidebarDragSwallowed() {
			a.webAddOpen = true
			a.webAddURL = ""
			a.webAddErr = ""
		}
	})
}

// webSiteURL is the address the star button acts on.
func (a *app) webSiteURL() string {
	if a.web.url != "" {
		return a.web.url
	}
	if target, err := normalizeWebURL(a.web.input); err == nil {
		return target
	}
	return ""
}

// webPageSaved reports whether the page on show is already in the list, so the
// star shows filled and a second click removes it.
func (a *app) webPageSaved() bool {
	target := a.webSiteURL()
	if target == "" {
		return false
	}
	for _, site := range a.web.sites {
		if site.URL == target {
			return true
		}
	}
	return false
}

// addWebSiteFromDialog saves the address typed in the 添加网站 dialog and opens
// it; the page watcher replaces the host name with the site's real title.
func (a *app) addWebSiteFromDialog() {
	target, err := normalizeWebURL(a.webAddURL)
	if err != nil {
		a.webAddErr = err.Error()
		return
	}
	a.webAddErr = ""
	for _, site := range a.web.sites {
		if site.URL == target {
			a.webAddOpen = false
			a.switchTab(routeWeb)
			a.openWebURL(target)
			return
		}
	}
	a.web.sites = append([]webSite{{ID: a.nextWebSiteID(), Name: webHost(target), URL: target}}, a.web.sites...)
	a.saveWebSites()
	a.webAddOpen = false
	a.webAddURL = ""
	a.switchTab(routeWeb)
	a.openWebURL(target)
}

// saveWebRename stores a manual remark for a saved site; the page title never
// overwrites it.
func (a *app) saveWebRename() {
	name := sanitizeSiteTitle(a.webRenameName)
	if name == "" {
		a.web.err = "备注不能为空"
		return
	}
	for i := range a.web.sites {
		if a.web.sites[i].ID == a.webRenameID {
			a.web.sites[i].Name = name
			a.web.sites[i].Custom = true
			a.saveWebSites()
			break
		}
	}
	a.webRenameOpen = false
	a.web.err = ""
}

// webRenameDialog edits the remark shown for a saved site.
func (a *app) webRenameDialog(c *ui.Context) {
	p := paletteFor(c)
	_, winH := c.Size()
	keyedDialog(c, "dlg-web-rename", &a.webRenameOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(430).MaxWidth(430).MaxHeight(max(float32(210), winH-32)).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)
		ui.Text(c, "修改备注").FontSize(dialogTitleFontSize).Bold()
		ui.Text(c, a.webRenameURL).FontSize(12.5).TextColor(p.textFaint).SingleLine()
		ui.TextInput(c, &a.webRenameName).Label("名称").FillWidth().Height(44).AutoFocus().Submitted()
		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
			if glassButton(c, "取消").Clicked() {
				a.webRenameOpen = false
			}
			if primaryButton(c, "保存").Clicked() {
				a.saveWebRename()
			}
		})
	})
}

// webAddDialog asks for the address of a site to keep in the 网站 list.
func (a *app) webAddDialog(c *ui.Context) {
	p := paletteFor(c)
	_, winH := c.Size()
	keyedDialog(c, "dlg-web-add", &a.webAddOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(460).MaxWidth(460).MaxHeight(max(float32(240), winH-32)).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)
		ui.Text(c, "添加网站").FontSize(dialogTitleFontSize).Bold()
		dialogLead(c, "粘贴网址即可，名称会自动取网站标题，之后可以在侧边栏点 ✎ 修改。")
		ui.TextInput(c, &a.webAddURL).Label("网址").Placeholder("https://example.com").FillWidth().Height(44).AutoFocus().Submitted()
		if a.webAddErr != "" {
			ui.Text(c, a.webAddErr).FontSize(12.5).TextColor(p.warning)
		}
		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
			if glassButton(c, "取消").Clicked() {
				a.webAddOpen = false
				a.webAddErr = ""
			}
			if primaryButton(c, "添加并打开").Clicked() {
				a.addWebSiteFromDialog()
			}
		})
	})
}

// saveWebLast remembers the current page and the fit-to-window choice.
func (a *app) saveWebLast() {
	if !a.persist {
		return
	}
	// 搜索引擎页不存档：存进去，下次启动就把人送到必应去了，而不是回到站里。
	target := a.web.url
	if webIsSearchEngine(target) {
		if a.web.siteView == "" {
			return
		}
		target = webSiteHome(a.web.siteView)
	}
	if path, err := savedSourcePath(); err == nil {
		_ = writeJSONFile(filepath.Join(filepath.Dir(path), "web-last.json"), webLast{URL: target})
	}
}

// analyzeWebRoute measures a site's DNS and address candidates in the
// background, keeping the fastest and remembering the result.
func (a *app) analyzeWebRoute(host string) {
	if host == "" || a.web.routes == nil {
		return
	}
	if cached, ok := a.web.routes.get(host); ok && time.Since(cached.Updated) < 10*time.Minute {
		a.web.route = cached
		return
	}
	a.web.routeMu.Lock()
	if a.web.analyzing == nil {
		a.web.analyzing = map[string]bool{}
	}
	if a.web.analyzing[host] {
		a.web.routeMu.Unlock()
		return
	}
	a.web.analyzing[host] = true
	a.web.routeMu.Unlock()
	go func() {
		defer func() {
			a.web.routeMu.Lock()
			delete(a.web.analyzing, host)
			a.web.routeMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		info, err := analyzeRoute(ctx, host)
		if err != nil {
			return
		}

		a.web.routes.put(info)
		a.web.routes.save()
		if a.web.routeCh != nil {
			select {
			case a.web.routeCh <- info:
			default:
			}
		}
	}()
}

// drainRouteResults applies finished analyses on the UI thread; a site with a
// much lighter mobile template switches to it once.
func (a *app) drainRouteResults() {
	if a.web.routeCh == nil {
		return
	}
	for {
		select {
		case info := <-a.web.routeCh:
			if info.Host != webHost(a.web.url) {
				continue
			}
			a.web.route = info

		default:
			return
		}
	}
}

// pageStatus is what the background watcher learns from the page without
// blocking the UI thread.
type pageStatus struct {
	Title        string
	Ready        bool
	ViewWidth    float64
	ContentWidth float64
}

// startPageWatcher polls the page on a goroutine: reading document.title and
// readyState on the UI thread can block while a heavy page runs its scripts,
// which made the window ignore resizes until the page settled.
func (a *app) startPageWatcher(view *mygo.WebView) {
	if a.web.statusCh == nil {
		a.web.statusCh = make(chan pageStatus, 8)
	}
	channel := a.web.statusCh
	go func() {
		ticker := time.NewTicker(800 * time.Millisecond)
		defer ticker.Stop()
		for range ticker.C {
			if view == nil || view.IsDestroyed() {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			titleValue, titleErr := view.Page().EvalContext(ctx, "document.title")
			readyValue, readyErr := view.Page().EvalContext(ctx, "document.readyState")
			metricsValue, metricsErr := view.Page().EvalContext(ctx, "(function(){var d=document.documentElement||{},b=document.body||{};return JSON.stringify([window.innerWidth||0,Math.max(d.scrollWidth||0,b.scrollWidth||0)]);})()")
			cancel()
			status := pageStatus{}
			if titleErr == nil {
				if title, ok := titleValue.(string); ok {
					status.Title = title
				}
			}
			if readyErr == nil {
				if state, ok := readyValue.(string); ok && (state == "interactive" || state == "complete") {
					status.Ready = true
				}
			}
			if metricsErr == nil {
				if raw, ok := metricsValue.(string); ok {
					var metrics []float64
					if json.Unmarshal([]byte(raw), &metrics) == nil && len(metrics) == 2 {
						status.ViewWidth, status.ContentWidth = metrics[0], metrics[1]
					}
				}
			}
			select {
			case channel <- status:
			default:
			}
		}
	}()
}

// drainPageStatus applies the watcher's latest result on the UI thread.
func (a *app) drainPageStatus() {
	// 中文片名的英文译文回来了就接着搜：翻完在 UI 线程上跳页，和手动搜一样。
	a.drainZhEn()
	if a.web.statusCh == nil {
		return
	}
	host := webHost(a.web.url)
	for {
		select {
		case status := <-a.web.statusCh:
			if status.Ready {
				a.web.finished = true
			}
			a.applyFitZoom(status)
			title := sanitizeSiteTitle(status.Title)
			if title == "" || host == "" {
				continue
			}
			// 搜索结果页的标题（「情书 搜索结果 | 某某站」）不能拿来给网站改名：
			// 站内搜索一搜一次，侧栏那个站名就被换成关键词，越搜越乱。
			if webLooksLikeSearchPage(a.web.url) {
				continue
			}
			changed := false
			for i := range a.web.sites {
				site := &a.web.sites[i]
				if site.Custom || site.Name == title {
					continue
				}
				if webHost(site.URL) != host {
					continue
				}
				// 只有名字还停在域名上的那一条才让页面标题来补名。站名一旦
				// 是正经名字就不再跟着页面标题走：镜像站的标题常常写着别家
				// 的名字，放任改来改去，就成了「网址和站名对不上」。
				bare := webHost(site.URL)
				if site.Name != bare && site.Name != strings.TrimPrefix(bare, "www.") {
					continue
				}
				site.Name = title
				changed = true
			}
			if changed {
				a.saveWebSites()
			}
		default:
			return
		}
	}
}

// applyFitZoom shrinks a page wider than the window so it fits, and returns to
// 1:1 once it fits. 是否启用由「适应宽度」那个按钮决定：默认不启用，字清楚
// 比藏掉一条横向滚动条重要。
//
// innerWidth 和 scrollWidth 都是 CSS 像素，两者会一起随 zoom 变，所以比例
// 必须先把 innerWidth 乘回当前 zoom 换成设备像素再比：否则固定宽度的老站
// 会死循环——缩小→页面说“我装得下了”→放大→又装不下，画面就一直放大缩小
// 来回跳。
func (a *app) applyFitZoom(status pageStatus) {
	if a.web.view == nil || a.web.view.IsDestroyed() {
		return
	}
	page := a.web.view.Page()
	if !a.web.fitToWidth {
		if zoom := page.ZoomFactor(); zoom > 0 && math.Abs(zoom-1) > 0.005 {
			page.SetZoomFactor(1)
		}
		return
	}
	if status.ViewWidth <= 0 || status.ContentWidth <= 0 {
		return
	}
	zoom := page.ZoomFactor()
	if zoom <= 0 {
		zoom = 1
	}
	// 窗口的设备像素宽度不随 zoom 变，用它跟内容宽度比才是稳定的。
	deviceWidth := status.ViewWidth * zoom
	// 视口宽度没变就不要再评估。页面自己的滚动条一出现一消失，innerWidth
	// 就会抖二三十像素；跟着它反复调 zoom，整页就一缩一放，看着像画面自己
	// 在动。只有用户真的改了窗口大小（或者换了页，见 OnDidFinishLoad），
	// 才重新量一次。
	if a.web.fitViewWidth > 0 && math.Abs(deviceWidth-a.web.fitViewWidth) < 24 {
		return
	}
	a.web.fitViewWidth = deviceWidth

	contentWidth := status.ContentWidth * zoom
	want := zoom
	switch {
	case contentWidth > deviceWidth*1.04:
		want = deviceWidth / contentWidth * zoom
		if want < 0.5 {
			want = 0.5
		}
		if want > 1 {
			want = 1
		}
	case zoom < 0.995 && contentWidth <= deviceWidth*0.94:
		// 缩过、现在明显装得下了（窗口拉宽或者换了页），恢复到 1:1。
		want = 1
	default:
		return
	}
	if math.Abs(want-zoom) > 0.02 {
		page.SetZoomFactor(want)
	}
}

func (a *app) webView(c *ui.Context) {
	if a.web.notice != "" && time.Since(a.web.noticeAt) > 6*time.Second {
		a.web.notice = ""
	}
	a.checkDNSResult()
	a.drainRouteResults()
	a.drainPageStatus()
	// Reopening the tab returns to the last site; the first visit creates the
	// view, later ones keep it.
	if a.web.view == nil && !a.web.tried && a.web.last != "" {
		a.openLastWebPage()
	}
	p := paletteFor(c)
	pageW, _ := c.Size()
	loading := a.web.view != nil && !a.web.view.IsDestroyed() && !a.web.finished && a.web.view.Page().IsLoading()
	ui.Column(c).Fill().Gap(10).Grow(1).Children(func() {
		btnSide, iconSide := webHitSide(pageW)
		// 宽窗口下后退、刷新、适应宽度、DNS、收藏都搬进顶栏了（webBarActions），
		// 这里只剩状态文字，而且只在真有事要说时才占那一行；窄窗口顶栏放不下，
		// 才在网页上方补一行图标。
		narrowBar := pageW < 664
		// 网站页窄窗口下那排图标已经搬进顶栏第一行（见 toolbarMetrics.twoRows），
		// 这里再画一遍就会和顶栏挤在同一块地方——两排图标、两套方框，正是之前
		// 截图里那团重合的来处。所以网站页不再补这一行，只留状态字。
		showIcons := narrowBar && a.route() != routeWeb
		waited := time.Since(a.web.startedAt)
		// A stalled connection can leave WebView2 loading forever; one fresh
		// navigation usually gets through.
		if loading && waited > 25*time.Second && !a.web.retried {
			a.web.retried = true
			a.web.view.Page().Stop()
			_ = a.web.view.Page().LoadURL(a.web.input)
			a.web.startedAt = time.Now()
			waited = 0
		}
		// 线路与首字耗时：只在很宽的窗口露出来，IP 始终留在悬停说明里。
		routeShown := pageW >= 1400 && a.web.route.Host != "" && a.web.route.Host == webHost(a.web.url)
		if narrowBar || a.web.failed != "" || a.web.err != "" || loading || a.web.notice != "" || routeShown {
			// PassThrough：这一行是只读的状态字，横着占满整宽却只有几个字。
			// 不让它吃鼠标，空白处才能落到顶栏那条拖动带上，网页上方随时能拖窗口。
			ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).PassThrough().Children(func() {
				if a.web.dnsPending != "" && pageW >= 900 {
					ui.Text(c, "DNS 确认中…").FontSize(11.5).TextColor(p.textMuted).SingleLine()
				}
				if routeShown {
					ui.Text(c, fmt.Sprintf("线路 %dms", a.web.route.TTFBms)).
						FontSize(10.5).TextColor(p.textFaint).SingleLine().
						Tooltip("解析到 " + a.web.route.IP + "，首字 " + fmt.Sprintf("%d", a.web.route.TTFBms) + " 毫秒")
				}
				// 状态只有一格：失败、出错、加载中、提示，谁急谁占。全网搜占着屏幕时，
				// 底下那页的加载进度跟用户没关系，让位给搜索进度。
				switch {
				case a.web.agg != nil:
					label := "全网搜「" + a.web.agg.kw + "」"
					if a.web.agg.running {
						label = "正在问各站「" + a.web.agg.kw + "」…"
					}
					ui.Text(c, label).FontSize(11.5).TextColor(p.textFaint).SingleLine().MaxWidth(320)
				case a.web.failed != "":
					ui.Text(c, "加载失败："+a.web.failed).FontSize(11.5).TextColor(p.warning).
						SingleLine().MaxWidth(300).MinWidth(0).
						Tooltip("点刷新图标再试一次")
				case a.web.err != "":
					ui.Text(c, a.web.err).FontSize(11.5).TextColor(p.warning).SingleLine().MaxWidth(300)
				case loading:
					label := "加载中…"
					if a.web.retried {
						label = "超时重试…"
					} else if waited > 3*time.Second {
						label = fmt.Sprintf("加载中 %d 秒", int(waited.Seconds()))
					}
					ui.Text(c, label).FontSize(11.5).TextColor(p.textMuted).SingleLine()
					c.After(500 * time.Millisecond)
				case a.web.notice != "":
					ui.Text(c, a.web.notice).FontSize(11.5).TextColor(p.textFaint).SingleLine().MaxWidth(320)
				}
				if !showIcons {
					return
				}
				ui.Spacer(c)
				// 图标按钮，说明都在悬停提示里；窄窗口会把点击区放大，给手指和遥控
				// 器的方向键留地方。
				webIconButton(c, "back", iconWebBack, "后退", "回到上一页", false, false, btnSide, iconSide, func() {
					if a.web.view != nil && !a.web.view.IsDestroyed() {
						a.web.view.Page().GoBack()
					}
				})
				if loading {
					webIconButton(c, "stop", iconWebStop, "停止", "停止载入这一页", false, false, btnSide, iconSide, func() {
						a.web.view.Page().Stop()
					})
				} else {
					webIconButton(c, "reload", iconWebReload, "刷新", "重新载入这一页", false, false, btnSide, iconSide, func() {
						if a.web.view != nil && !a.web.view.IsDestroyed() {
							a.web.view.Page().Reload()
						}
					})
				}
				webIconButton(c, "go", iconWebGo, "打开", "打开顶栏里的网址", false, false, btnSide, iconSide, func() {
					a.webGo()
				})
				// 缩放开关：默认原大小（字清楚），装不下时点一下让整页缩进窗口。
				fitTip := "把整页缩到窗口宽度，站点太宽时不用横着滚；字会小一号"
				if a.web.fitToWidth {
					fitTip = "按 100% 显示：字最大最清楚，站点太宽时需要横向滚动"
				}
				webIconButton(c, "fit", iconWebFit, "适应宽度", fitTip, a.web.fitToWidth, false, btnSide, iconSide, func() {
					a.web.fitToWidth = !a.web.fitToWidth
					a.web.fitViewWidth = 0
				})
				// DNS：没优化过是暗的，优化过就亮着；点一下在两者之间切。
				switch {
				case a.web.dnsPending != "":
					ui.Text(c, "DNS…").FontSize(10.5).TextColor(p.textFaint).SingleLine()
				case a.web.dnsApplied:
					webIconButton(c, "dns", iconWebDNS, "DNS 已优化", "已切到阿里/腾讯 DNS，点一下恢复系统自动获取", true, false, btnSide, iconSide, func() {
						a.requestDNS(false)
					})
				case !a.web.dnsDeclined:
					webIconButton(c, "dns", iconWebDNS, "加速 DNS", "这个站解析慢时点一下，换一组更快的 DNS", false, false, btnSide, iconSide, func() {
						a.requestDNS(true)
					})
				}
				// 账号入口只在这个站要登录（或者已经在填）时出现，不抢注意力。
				if a.webNeedCreds() {
					webIconButton(c, "user", iconWebUser, "账号", "这个站要登录：填写一次，之后打开自动填入", a.web.accountsOpen, false, btnSide, iconSide, func() {
						a.web.accountsOpen = !a.web.accountsOpen
					})
				}
				saved := a.webPageSaved()
				starIcon, starTip := iconWebStar, "收藏这个网站"
				if saved {
					starIcon, starTip = iconWebStarOn, "取消收藏"
				}
				webIconButton(c, "star", starIcon, "收藏", starTip, saved, false, btnSide, iconSide, func() {
					if a.webPageSaved() {
						a.removeWebSiteByURL(a.webSiteURL())
					} else {
						a.addWebSite()
					}
				})
			})
		}
		if a.webNeedCreds() && a.web.accountsOpen {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.TextInput(c, &a.web.user).Placeholder("账号").Width(200)
				ui.TextInput(c, &a.web.pass).Placeholder("密码").Password().Width(200)
				if primaryButton(c, "保存并登录").Clicked() {
					a.saveWebCredential()
				}
				if glassButton(c, "填入").Clicked() {
					a.fillWebCredential()
				}
			})
			ui.Text(c, "账号密码用 Windows 加密只存本机，打开该网站时自动填入；登录状态由网站自己的「记住我」保持。").
				FontSize(11).TextColor(p.textFaint).SingleLine()
			// 每个站点一条记录，按域名分开存：这里把存过的站点列出来，
			// 换站时点「填入」会先打开那个站，再由自动填充接上。
			if saved := a.webCredsList(); len(saved) > 0 {
				ui.Text(c, "已保存账号的站点（每个站独立，打开即自动填入）").
					FontSize(11).TextColor(p.textFaint).SingleLine()
				cur := webCredKey(a.web.url)
				for _, item := range saved {
					host, user := item.Host, item.User
					ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(c, host+" · "+user).FontSize(11.5).TextColor(p.textMuted).Grow(1).SingleLine()
						if glassButton(c, "填入").Clicked() {
							if host == cur {
								a.fillWebCredential()
							} else {
								a.openWebURL("https://" + host + "/")
							}
						}
						if glassButton(c, "删除").Clicked() {
							if a.web.creds != nil {
								a.web.creds.remove(host)
							}
							a.setWebNotice("已删除 " + host + " 的账号密码")
						}
					})
				}
			}
		}
		if a.web.searchKw != "" {
			a.webSearchPanel(c)
		}
		// 全网搜开着的时候，网页先摘下来（原生子窗口永远最上层，不摘会盖住
		// 结果表），整块内容区让给那张按响应速度排的站点表。
		if a.web.agg != nil {
			a.webAggregatePanel(c, pageW)
			return
		}
		ui.Row(c).Grow(1).FillWidth().MinHeight(0).Gap(12).Children(func() {
			// 播放器界面会盖住整个窗口，但内嵌网页是原生子窗口、永远画在最上层，
			// 不把它从 UI 树里摘掉就会压住播放画面（在网站页点播放像是没反应）。
			if a.player != nil {
				return
			}
			if a.web.view == nil || a.web.view.IsDestroyed() {
				emptyStateWithAction(c, "在顶栏输入网址后按回车", "顶部那个搜索框在网站页就是地址栏，网页会在软件里载入，站内搜索和播放都可以直接操作；收藏后出现在左侧「网站」下面。", "打开示例", func() {
					a.web.input = "https://example.com"
				})
				return
			}
			ui.WebView(c, a.web.view).Grow(1).MinWidth(0).Radius(12).Border(1, p.border)
		})
	})
}

func (a *app) closeWebView() {
	if a.web.view != nil && !a.web.view.IsDestroyed() {
		a.web.view.Destroy()
	}
	a.web.view = nil
}

// webHost reduces a URL to the host used as the credential key.
func webHost(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Host)
}

// webTwoLevelSuffix 是“二级后缀”：com.cn 这类后缀本身要占两段，主域名得再往前
// 取一段。清单不全，够覆盖常见的影视站。
var webTwoLevelSuffix = map[string]bool{
	"com.cn": true, "net.cn": true, "org.cn": true, "gov.cn": true, "edu.cn": true,
	"com.hk": true, "com.tw": true, "com.mo": true, "co.jp": true, "co.uk": true,
	"com.au": true, "com.sg": true, "com.my": true, "com.br": true, "co.kr": true,
	"com.ru": true, "com.tr": true, "co.in": true, "com.vn": true, "com.ph": true,
}

// webCredKey 把主机名收敛成“可注册主域名”，账号密码按它存。
// 这样 www.xxx.com / m.xxx.com / a.b.xxx.com 共用一条记录，不用每个子域存一遍。
func webCredKey(raw string) string {
	// 这里常常被直接喂整条地址（https://www.x.com/user/login），不先剥出域名
	// 的话，端口那刀会砍在 "https:" 上，最后得到 "https" 这种垃圾 key，
	// 存的时候能用、找的时候就永远对不上——“填了账号密码却没生效”的根源。
	raw = strings.TrimSpace(raw)
	if i := strings.Index(raw, "://"); i >= 0 {
		raw = raw[i+3:]
	}
	if i := strings.IndexAny(raw, "/?#"); i >= 0 {
		raw = raw[:i]
	}
	if i := strings.Index(raw, "@"); i >= 0 {
		raw = raw[i+1:]
	}
	host := strings.ToLower(strings.TrimSpace(raw))
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return ""
	}
	// 去掉端口，IPv6 的方括号里不处理
	if i := strings.LastIndex(host, ":"); i > 0 && !strings.Contains(host, "]") {
		host = host[:i]
	}
	parts := strings.Split(host, ".")
	if len(parts) <= 2 {
		return host
	}
	tail := strings.Join(parts[len(parts)-2:], ".")
	if webTwoLevelSuffix[tail] {
		if len(parts) >= 3 {
			return strings.Join(parts[len(parts)-3:], ".")
		}
		return host
	}
	return tail
}

// webIsLoginURL 判断一页是不是登录页（站点五花八门，常见的几种都认）。
func webIsLoginURL(raw string) bool {
	low := strings.ToLower(raw)
	for _, mark := range []string{"/user/login", "/login", "/signin", "/sign-in", "/member/login", "/passport/login"} {
		if strings.Contains(low, mark) {
			return true
		}
	}
	// 登录页也可能挂在参数上，例如 ?act=login
	return strings.Contains(low, "act=login") || strings.Contains(low, "action=login")
}

// webIsLogoutURL 认退出登录的地址。站点退出后会把地址甩到 /user/login，登录成功
// 又按登录前页跳回 /user/logout——自动提交在这两个地址之间来回，一会儿登一会儿
// 退。遇到退出页就不自动提交，等用户自己走到真正要看的那一页。
func webIsLogoutURL(raw string) bool {
	low := strings.ToLower(raw)
	return strings.Contains(low, "logout") || strings.Contains(low, "signout") || strings.Contains(low, "sign-out")
}

func (a *app) saveWebCredential() {
	if !a.persist {
		a.web.err = "当前模式不保存账号密码"
		return
	}
	raw := a.web.url
	if raw == "" {
		raw = a.web.input
	}
	host := webCredKey(raw)
	if host == "" {
		a.web.err = "先打开要记住的网站"
		return
	}
	user := strings.TrimSpace(a.web.user)
	if user == "" || a.web.pass == "" {
		a.web.err = "请先填写账号和密码"
		return
	}
	if a.web.creds == nil {
		a.web.err = "账号保存位置不可用"
		return
	}
	if err := a.web.creds.set(host, user, a.web.pass); err != nil {
		a.web.err = "保存失败：" + err.Error()
		return
	}
	a.web.err = ""
	a.setWebNotice("已记住 " + host + " 的账号密码（Windows 加密保存）")
	a.web.pass = ""
	// 存完就收起这一行：账号已经记住，下次打开这个站自动填，不用一直占着位置。
	a.web.accountsOpen = false
	a.web.needLogin = false
	// 存完立刻往页面上填一次，不然用户会以为“存了但没到网站上”。
	a.autoFillCredential()
	// 填不到（页面还没渲染出登录框）的，下一次加载还会用存好的账号重试。
	if a.window != nil {
		a.window.Invalidate()
	}
}

// webCredsList 列出已保存的站点账号，没存过就返回空。
func (a *app) webCredsList() []webCredential {
	if a.web.creds == nil {
		return nil
	}
	return a.web.creds.list()
}

// lookupWebCred 按站点取保存的账号密码。键是主域名，所以 www./m./任意子域
// 都命中同一条记录。
func (a *app) lookupWebCred(host string) (string, string, bool) {
	if a.web.creds == nil {
		return "", "", false
	}
	key := webCredKey(host)
	if key == "" {
		return "", "", false
	}
	return a.web.creds.get(key)
}

func (a *app) fillWebCredential() {
	host := webCredKey(a.web.url)
	if host == "" {
		a.web.err = "先打开一个网站"
		return
	}
	if a.web.view == nil || a.web.view.IsDestroyed() {
		a.web.err = "网页还没打开"
		return
	}
	user, pass, ok := "", "", false
	if a.web.creds != nil {
		user, pass, ok = a.lookupWebCred(host)
	}
	if !ok {
		a.web.err = "这个网站还没有保存账号密码"
		return
	}
	view, script := a.web.view, webFillScript(user, pass, true)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = view.Page().EvalContext(ctx, script)
	}()
	a.web.err = ""
	a.web.loginAt = time.Now()
	a.web.pendingSubmit = true
	a.setWebNotice("已填入账号密码并提交登录，登录完成后会自动回到刚才那一页")
}

// autoFillCredential fills a saved login after a page loads; it never submits.
// The script runs off the UI thread so a busy page cannot freeze the window.
func (a *app) autoFillCredential() {
	if a.web.creds == nil || a.web.view == nil || a.web.view.IsDestroyed() {
		return
	}
	host := webCredKey(a.web.url)
	if host == "" {
		return
	}
	user, pass, ok := a.lookupWebCred(host)
	if !ok {
		// 没存过账号：先看一眼这页到底有没有登录框。没有就不打扰，有才把地址栏
		// 右边的账号入口露出来（只在这个站上出现）。
		a.probeWebLogin(host)
		return
	}
	a.web.user = user
	// 有存好的账号密码就填完直接把登录交上去，不用再点「填入」，也不看当前
	// 网址长什么样——不少站把登录框塞在 /user/logout、/nologin 这类地址里，
	// 靠 URL 判断“这是不是登录页”必然漏。交给页面脚本自己认：只有一个密码框、
	// 提交按钮写着“登录”，才按。连着交不动就退回只填不交，别把账号锁死。
	submit := a.web.pendingSubmit
	if !submit && a.web.autoSubmitN < 3 && !webIsLogoutURL(a.web.url) && !webIsLogoutURL(a.web.loginReturn) {
		submit = true
	}
	if submit {
		a.web.autoSubmitAt = time.Now()
		a.web.autoSubmitN++
	}
	// 记一笔时间：登录成功后要跳回被登录页顶掉的那一页（登录页本身不算）。
	a.web.loginAt = time.Now()
	view, script := a.web.view, webFillScript(user, pass, submit)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		res, err := view.Page().EvalContext(ctx, script)
		logWebPlay("自动填充：%s submit=%v 返回=%v err=%v", shortURL(a.web.url), submit, res, err)
	}()
}

// webFillScript fills the login form and (when autoSubmit is set) presses the
// site's own login button.
//
// 很多站（含星际穿越这类 Vue 站）的登录框是脚本渲染出来的：页面 load 完那一刻
// DOM 里还没有 input[type=password]，只填一次必然落空，用户看到的就是“填了账号
// 密码但根本没到网站上”。所以这里不填一次就走人，而是挂一个监听：密码框一出现
// 就填，最长盯 30 秒；已经填过的不重复填，也不覆盖手输的内容。
func webFillScript(user, pass string, autoSubmit bool) string {
	userJSON, _ := json.Marshal(user)
	passJSON, _ := json.Marshal(pass)
	submit := "false"
	if autoSubmit {
		submit = "true"
	}
	return `(function(u,p,autoSubmit){
  var KEY='__xmLoginFill';
  if(window[KEY]==='done') return 'done';
  window[KEY]='watching';
  function set(el,v){
    var d=Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value');
    if(d&&d.set){ d.set.call(el,v); } else { el.value=v; }
    el.dispatchEvent(new Event('input',{bubbles:true}));
    el.dispatchEvent(new Event('change',{bubbles:true}));
  }
  function docs(){
    var out=[document];
    var fr=document.querySelectorAll('iframe');
    for(var i=0;i<fr.length;i++){
      try{ if(fr[i].contentDocument) out.push(fr[i].contentDocument); }catch(e){}
    }
    return out;
  }
  function findPw(){
    var ds=docs();
    for(var i=0;i<ds.length;i++){
      var el=ds[i].querySelector('input[type=password]');
      if(el) return {el:el,doc:ds[i]};
    }
    return null;
  }
  function fill(){
    var hit=findPw();
    if(!hit) return false;
    var pw=hit.el, doc=hit.doc;
    var form=pw.form||doc;
    var list=[].slice.call(form.querySelectorAll('input'));
    var nameEl=null;
    for(var i=0;i<list.length;i++){
      var it=list[i], nm=(it.name||'').toLowerCase(), t=(it.type||'').toLowerCase();
      if(it===pw) continue;
      if(nm==='username'||nm==='email'||nm==='account'||nm==='user'||t==='email'){ nameEl=it; break; }
    }
    if(!nameEl){
      var idx=list.indexOf(pw);
      for(var j=idx-1;j>=0;j--){
        var tt=(list[j].type||'text').toLowerCase();
        if(tt==='text'||tt==='email'||tt==='tel'||tt==='number'){ nameEl=list[j]; break; }
      }
    }
    if(nameEl&&!nameEl.value) set(nameEl,u);
    if(!pw.value) set(pw,p);
    window[KEY]='done';
    if(autoSubmit){
      setTimeout(function(){
        var btn=(pw.form&&pw.form.querySelector('button[type=submit],input[type=submit]'))||doc.querySelector('button[type=submit],#button');
        // 只在“确实是一张登录表单”时自己按下去：整页只有一个密码框，提交按钮
        // 上写着登录，或者就是个小表单。改密码、注册这种多字段页面不乱交。
        var label=btn?String(btn.textContent||btn.value||''):'';
        var looksLogin=doc.querySelectorAll('input[type=password]').length===1&&
          (/登录|登入|login|sign\s?in/i.test(label)||(pw.form&&pw.form.querySelectorAll('input').length<=4));
        if(!looksLogin) return;
        if(btn){ btn.click(); return; }
        if(pw.form){ if(pw.form.requestSubmit){ pw.form.requestSubmit(); } else { pw.form.submit(); } }
      },450);
    }
    return true;
  }
  if(fill()) return 'filled';
  // 有些站先把人挡在“登录后访问受限内容”那一屏，登录框要点一下才进得去。
  // 盯了几秒还没出现密码框，就替用户点一次“立即登录/登录”，进到真正的登录页，
  // 那边页面 load 完会重新跑一遍这个脚本，把账号密码补上。
  var went=false;
  function goLogin(){
    if(went) return;
    var ds=docs();
    for(var i=0;i<ds.length;i++){
      var els=ds[i].querySelectorAll('a,button,[role=button]');
      for(var j=0;j<els.length;j++){
        var t=(els[j].textContent||'').replace(/\s+/g,'');
        if(t.length>6) continue;
        if(/^(立即登录|马上登录|去登录|登录|登入|Login|Log in|Sign in)$/i.test(t)){
          went=true;
          try{ els[j].click(); }catch(e){}
          return;
        }
      }
    }
  }
  var n=0;
  var iv=setInterval(function(){
    n++;
    if(fill()){ clearInterval(iv); return; }
    if(n===9) goLogin();
    if(n>100) clearInterval(iv);
  },300);
  var mo=null;
  try{
    mo=new MutationObserver(function(){ if(fill()){ mo.disconnect(); clearInterval(iv); } });
    mo.observe(document.documentElement,{childList:true,subtree:true});
  }catch(e){}
  setTimeout(function(){ clearInterval(iv); if(mo) mo.disconnect(); },40000);
  return 'watching';
})(` + string(userJSON) + `,` + string(passJSON) + `,` + submit + `)`
}

// openLastWebPage opens the remembered site the first time the 网站 tab shows.
// The web view is created here, at the window's current size: a view made
// before the layout exists keeps its first size and later stretches with the
// window instead of reflowing.
func (a *app) openLastWebPage() {
	if !a.persist || !a.windowReady || a.web.view != nil || a.web.last == "" {
		return
	}
	last := a.web.last
	if webIsSearchEngine(last) {
		// 上次停在旧版站内搜索留下的必应页：改成回那个站的首页，别再开必应。
		if host := siteSearchFromEngineQuery(last); host != "" {
			last = webSiteHome(host)
			a.web.last = last
			a.saveWebLast()
		}
	}
	a.openWebURL(last)
}

// rememberWebSite 记下「用户现在在看哪个站」：搜索引擎页和空白页不算站。
// 顶栏那个站内搜索框靠它认人，重启后恢复的那一页也靠它兜底。
func (a *app) rememberWebSite(target string) {
	if webIsSearchEngine(target) {
		if a.web.siteView == "" {
			if host := siteSearchFromEngineQuery(target); host != "" {
				a.web.siteView = host
			}
		}
		return
	}
	if host := webHost(target); host != "" {
		a.web.siteView = host
	}
}

// webGo 处理地址栏回车：看得出是网址就打开，否则当成片名，在所有片源站里
// 同时搜一遍。
//
// 站点自己的站内搜索（/vs/…）对没有浏览器指纹的请求一律回“系统安全验证”，
// 从程序里直接抓只能拿到验证页；片源库那层接口本来就是取播放地址要用的，
// 稳、快，还带简介和集数，所以跨站搜索走它。
func (a *app) webGo() {
	raw := strings.TrimSpace(a.web.input)
	if raw == "" {
		a.web.err = "请输入网址或片名"
		return
	}
	if looksLikeSiteAddress(raw) {
		a.web.err = ""
		a.openWebURL(raw)
		return
	}
	a.startWebSearch(raw)
}

var reSiteAddress = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9\-]*(\.[a-zA-Z0-9\-]+)+(:\d+)?(/\S*)?$`)

func looksLikeSiteAddress(raw string) bool {
	if strings.Contains(raw, "://") {
		return true
	}
	if strings.ContainsAny(raw, " \t") {
		return false
	}
	return reSiteAddress.MatchString(raw)
}

// startWebSearch runs the same multi-site scan the search page uses, but the
// results are shown under the address bar so the user never leaves the site.
func (a *app) startWebSearch(kw string) {
	if a.library.root == nil {
		a.web.err = "还没有可搜索的片源，先在「片源管理」里添加站点"
		return
	}
	a.web.err = ""
	a.web.searchKw = kw
	a.web.searchOpen = true
	a.web.searchAt = time.Now()
	a.browser.query = kw
	a.startScan(&a.library.search, kw, false)
	a.setWebNotice("正在所有片源站同时搜索「" + kw + "」")
}

// webSearchPanel lists one row per title: poster-less by design, because the
// point is a fast skim of name, year, brief and how many sites carry it.
func (a *app) webSearchPanel(c *ui.Context) {
	p := paletteFor(c)
	s := &a.library.search
	ui.Column(c.Key("web-search-panel")).FillWidth().Gap(6).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			title := "跨站搜索「" + a.web.searchKw + "」"
			switch {
			case s.running && len(s.groups) == 0:
				title += " · 搜索中…"
			case s.running:
				title += fmt.Sprintf(" · 已找到 %d 部，仍在搜…", len(s.groups))
			default:
				title += fmt.Sprintf(" · %d 部", len(s.groups))
			}
			ui.Text(c, title).FontSize(13).Bold().SingleLine().Grow(1)
			if glassButton(c, "关闭结果").Clicked() {
				a.web.searchKw = ""
				a.web.searchOpen = false
			}
		})
		if len(s.groups) == 0 {
			hint := "正在向各片源站发请求…"
			if !s.running {
				hint = "没有找到匹配的影片，换个关键词或缩短片名再试。"
			}
			ui.Text(c, hint).FontSize(12).TextColor(p.textMuted)
			return
		}
		ui.Scroll(c.Key("web-search-list")).FillWidth().MaxHeight(304).Gap(4).ScrollbarStyle(appScrollbar).Children(func() {
			for i := range s.groups {
				if i >= 40 {
					break
				}
				a.webSearchRow(c, p, s.groups[i])
			}
			ui.Text(c, "七五网这类站点的站内搜索要过人机验证，这里由片源库跨站检索；站内翻页、看评论仍可直接在网页里操作。").
				FontSize(11).TextColor(p.textFaint).PassThrough()
		})
	})
}

// webAggregatePanel 是「全网搜」那一页：一个关键词，收藏的每个站点一张卡片，
// 按真实响应速度排——快的在上面。卡片上写着这家搜到多少、画质到哪一档、几条
// 线路、前几条片名；点开就落到它的结果页。被站方验证码/密码挡住、没有固定
// 搜索路由的也各占一张，说明为什么慢、或者要点进去自己搜。
//
// 布局按窗口宽度分列：宽 3 列、中等 2 列、很窄 1 列——卡片本身有最小可用宽度，
// 硬塞成四列就只剩站名了。
func (a *app) webAggregatePanel(c *ui.Context, width float32) {
	p := paletteFor(c)
	agg := a.web.agg
	agg.mu.Lock()
	running := agg.running
	total := agg.total
	hits := append([]siteSearchHit(nil), agg.hits...)
	agg.mu.Unlock()
	// 结果是一边问一边到的，这里按当时拿到的这一批重排一次：先到的站先露头，
	// 后来的插到它该在的位置上。
	sortSiteSearchHits(hits)

	okCount := 0
	directCount := 0
	for _, h := range hits {
		switch h.State {
		case "ok", "spa":
			okCount++
		case "direct":
			directCount++
		}
	}
	cols := 2
	switch {
	case width >= 1180:
		cols = 3
	case width < 720:
		cols = 1
	}
	ui.Column(c.Key("web-agg-panel")).FillWidth().Grow(1).Gap(8).Children(func() {
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			title := "全网搜「" + agg.kw + "」"
			switch {
			case running && len(hits) == 0:
				title += " · 正在问各站…"
			case running:
				title += fmt.Sprintf(" · 已回 %d/%d 家，%d 家有结果", len(hits), total, okCount)
			default:
				title += fmt.Sprintf(" · %d 家有结果", okCount)
				if directCount > 0 {
					title += fmt.Sprintf("，%d 家进站搜", directCount)
				}
			}
			ui.Text(c, title).FontSize(13).Bold().SingleLine().Grow(1)
			if glassButton(c, localOnlyLabel(agg.localLabel)).Clicked() {
				a.web.agg = nil
				a.webSiteSearchGo()
			}
			if glassButton(c, "关闭").Clicked() {
				a.web.agg = nil
			}
		})
		if len(hits) == 0 {
			ui.Text(c, "正在同时联系收藏夹里的站点，拿它们自己的搜索页试一遍…").FontSize(12).TextColor(p.textMuted)
			c.After(400 * time.Millisecond)
			return
		}
		ui.Scroll(c.Key("web-agg-list")).FillWidth().Grow(1).Gap(4).ScrollbarStyle(appScrollbar).Children(func() {
			ui.Grid(c.Key("web-agg-grid")).FillWidth().Columns(cols).Gap(10).Children(func() {
				for i := range hits {
					a.webAggregateCard(c, p, agg, hits[i])
				}
			})
			if running {
				ui.Text(c, fmt.Sprintf("还在问剩下的 %d 家…", total-len(hits))).FontSize(11).TextColor(p.textMuted).PassThrough()
				c.After(400 * time.Millisecond)
			}
			ui.Text(c, "绿点＝这边已经确认有货且不慢；黄点＝能进但慢，或者结果要进网页才看得到；红点＝被验证码/密码挡住、连不上、或确实没搜到。耗时是这一家搜索页从发请求到拿到首屏的真实时间。").
				FontSize(11).TextColor(p.textFaint).PassThrough()
		})
	})
}

// webAggregateCard 一张站点卡：谁、多快、几档货、能点几条、前几部片子。
func (a *app) webAggregateCard(c *ui.Context, p appPalette, agg *siteAggregate, hit siteSearchHit) {
	dot, dotWhy := aggDot(p, hit)

	card := ui.Column(c).FillWidth().Padding(10, 12).Gap(6).Radius(12).
		AlignItems(ui.Start).Cursor(ui.CursorPointer).
		Border(1, p.border).Label(hit.Name + "，" + dotWhy)
	applyInteractiveRow(card, p, 12, card.Hovered())
	card.Children(func() {
		// 上半截会长会缩，下半截（域名＋按钮）钉在卡片底部——同一行的几张卡
		// 于是高度一致、按钮排成一条线，不会因为谁少了两行字就参差。
		ui.Column(c).FillWidth().Grow(1).Gap(6).Children(func() {
			ui.Row(c).FillWidth().Gap(7).AlignItems(ui.Center).Children(func() {
				ui.Box(c).Width(8).Height(8).Radius(4).Background(dot).Shrink(0)
				ui.Text(c, hit.Name).FontSize(13).Bold().SingleLine().Grow(1).Tooltip(hit.Name + " · " + dotWhy)
				ui.Text(c, aggLatency(hit)).FontSize(11).TextColor(p.textFaint).SingleLine().Shrink(0)
			})

			// 第二行：这家到底有没有货、能不能直接进。
			line := aggStateLine(hit)
			ui.Text(c, line).FontSize(11.5).TextColor(p.textMuted).SingleLine().MaxWidth(280)

			// 第三行：画质 / 线路 / 集数——只有真数出来才写，数不出来不编。
			meta := aggMetaLine(hit)
			if meta != "" {
				ui.Text(c, meta).FontSize(11.5).TextColor(p.textFaint).SingleLine().MaxWidth(280)
			}

			// 前几部片子：点哪个都是打开这家的结果页，省一次点击。
			if len(hit.Items) > 0 {
				shown := len(hit.Items)
				if shown > 2 {
					shown = 2
				}
				for i := 0; i < shown; i++ {
					item := hit.Items[i]
					label := "· " + item.Title
					if item.Quality != "" {
						label += " " + item.Quality
					}
					ui.Text(c, label).FontSize(11.5).TextColor(p.textMuted).SingleLine().MaxWidth(300).
						Tooltip(item.Title)
				}
			}
		})

		ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			if hit.Host != "" {
				ui.Text(c, hit.Host).FontSize(10.5).TextColor(p.textFaint).SingleLine().MaxWidth(140).Grow(1)
			}
			if glassButton(c, aggActionLabel(hit)).Clicked() {
				a.webAggregateGo(agg, hit)
			}
		})
	})
	if card.Clicked() {
		a.webAggregateGo(agg, hit)
	}
}

// aggDot 是卡片左上那个推荐色点：绿＝确认有货且不慢，黄＝能进但慢或要进网页看，
// 红＝过不去。
func aggDot(p appPalette, hit siteSearchHit) (ui.Color, string) {
	switch hit.State {
	case "ok":
		if hit.Ms > 0 && hit.Ms <= 1500 {
			return p.success, "这边已经数出结果，响应也快"
		}
		return p.warning, "有结果，但这家响应偏慢"
	case "spa":
		if hit.Ms > 0 && hit.Ms <= 1500 {
			return p.success, "搜索结果由页面脚本现拉，响应快，点开即见"
		}
		return p.warning, "结果要进网页才看得到，这家响应偏慢"
	case "direct":
		return p.warning, "站里没有固定搜索地址，点开用它的搜索框搜"
	case "blocked":
		return p.danger, "被站方的密码或验证码挡住"
	case "empty":
		return p.danger, "这次确实没搜到"
	default:
		return p.danger, "这次没通，点开仍可一试"
	}
}

// aggLatency 把耗时写成人话；没测得（站内搜那档）就不写数字。
func aggLatency(hit siteSearchHit) string {
	if hit.Ms <= 0 {
		return ""
	}
	if hit.Ms >= 1000 {
		return fmt.Sprintf("%.1fs", float64(hit.Ms)/1000)
	}
	return fmt.Sprintf("%dms", hit.Ms)
}

func aggStateLine(hit siteSearchHit) string {
	switch hit.State {
	case "ok":
		if hit.Links > 0 && hit.Total > 0 && hit.Links != hit.Total {
			return fmt.Sprintf("%d 条结果 · 这页能点 %d 条", hit.Total, hit.Links)
		}
		if hit.Total > 0 {
			return fmt.Sprintf("%d 条结果", hit.Total)
		}
		return "有结果"
	case "spa":
		return "结果在网页里，点开即见"
	case "direct":
		return "进站用它的搜索框搜"
	case "blocked":
		return "要验证码/密码，进站手动过"
	case "empty":
		return "这次没搜到"
	default:
		if hit.Note != "" {
			return hit.Note + "，仍可点开试试"
		}
		return "这次没通"
	}
}

// aggMetaLine 拼「画质 · N 条线路 · M 集」，只有数出来的项才出现。
func aggMetaLine(hit siteSearchHit) string {
	var parts []string
	if hit.Quality != "" {
		parts = append(parts, "画质 "+hit.Quality)
	}
	if hit.Sources > 0 {
		parts = append(parts, fmt.Sprintf("%d 条线路", hit.Sources))
	}
	if hit.Episodes > 0 {
		parts = append(parts, fmt.Sprintf("%d 集", hit.Episodes))
	}
	return strings.Join(parts, " · ")
}

func aggActionLabel(hit siteSearchHit) string {
	if hit.URL == "" {
		return "进站搜"
	}
	return "打开结果"
}

// webAggregateGo 把一行落到网页上：有搜索地址的直接跳结果页；没有的先打开
// 站点，再把词交给它自己的搜索框（沿用站内搜索那套）。
func (a *app) webAggregateGo(agg *siteAggregate, hit siteSearchHit) {
	if hit.URL != "" {
		a.web.agg = nil
		a.openWebURL(hit.URL)
		return
	}
	site, ok := a.webSiteByHost(hit.Host)
	a.web.agg = nil
	if !ok {
		return
	}
	host := webHost(site.URL)
	same := a.webSearchHost() == host
	a.openWebSite(site)
	a.web.siteQuery = agg.kw
	if same {
		// 人就在这个站上，页面里的搜索框是现成的，直接搜。
		a.webSiteSearchGo()
		return
	}
	// 刚切过来：开页和补搜各填一次词，站点的搜索框会变成「八仙八仙」。
	// 所以这趟不立即搜，挂给加载完成后的补搜，只填一次。
	a.web.sitePending, a.web.sitePendingHost, a.web.sitePendingAt = agg.kw, host, time.Now()
}

func (a *app) webSiteByHost(host string) (webSite, bool) {
	host = strings.ToLower(strings.TrimSpace(host))
	for _, s := range a.web.sites {
		if webHost(s.URL) == host {
			return s, true
		}
	}
	return webSite{}, false
}

// localOnlyLabel 给「不问全网、只在当前站搜」那个回落按钮起名。站名可能很长
// （「星际穿越（网站演示）」），截一下，别把标题挤没。
func localOnlyLabel(site string) string {
	site = strings.TrimSpace(site)
	if site == "" {
		return "只在本站搜"
	}
	if r := []rune(site); len(r) > 9 {
		site = string(r[:9]) + "…"
	}
	return "只在 " + site + " 搜"
}

func (a *app) webSearchRow(c *ui.Context, p appPalette, group titleGroup) {
	if len(group.items) == 0 {
		return
	}
	first := group.items[0].Video
	var meta []string
	for _, part := range []string{first.Year, first.Type, first.Remarks} {
		if t := strings.TrimSpace(part); t != "" {
			meta = append(meta, t)
		}
	}
	full := strings.Join(strings.Fields(stripHTML(first.Content)), " ")
	brief := full
	if runes := []rune(brief); len(runes) > 110 {
		brief = strings.TrimSpace(string(runes[:110])) + "…"
	}
	row := ui.Row(c).FillWidth().Padding(6, 10).Gap(10).Radius(10).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label("打开 " + group.name)
	applyInteractiveRow(row, p, 10, row.Hovered())
	row.Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, group.name).FontSize(13).Bold().SingleLine()
				if len(meta) > 0 {
					ui.Text(c, strings.Join(meta, " · ")).FontSize(11).TextColor(p.textFaint).SingleLine()
				}
				ui.Text(c, fmt.Sprintf("%d 个站有源", len(group.items))).FontSize(11).TextColor(p.textMuted).SingleLine()
			})
			if brief != "" {
				text := ui.Text(c, brief).FontSize(11.5).TextColor(p.textMuted).SingleLine()
				if full != brief {
					text.Tooltip(full)
				}
			}
		})
		if glassButton(c, "播放").Clicked() {
			a.openTitle(group.name, first.Pic, group.items)
		}
	})
	if row.Clicked() {
		a.openTitle(group.name, first.Pic, group.items)
	}
}

// webCookiePeek 只截取 cookie 值前 8 位，用于日志排障，不打印完整凭证。
func webCookiePeek(v string) string {
	if len(v) <= 8 {
		return v
	}
	return v[:8] + "…"
}
