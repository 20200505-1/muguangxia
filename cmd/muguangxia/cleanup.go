package main

// 退出清理：把能再生的东西丢掉，用户自己的数据一律不碰。
//
// 会清：磁力边下边播的缓存目录（bt-cache，动辄几十 GB 的 .part）、
// WebView2 的页面缓存、日志里过期的文件。
// 不会清：web-sites.json、channels.m3u、source*.json、history.json、
// favorites.json、preferences.json、live_state.json、window-state.json、
// WebView2 里的 Cookies 与登录数据、下载目录。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

// webViewCacheDirs 是 WebView2 用户目录下可以随时删掉的缓存子目录名。
// 名字按 Windows 上的实际布局写：缓存都在 <EBWebView>\<Profile>\ 里，
// 少数（GPU 着色器、子资源过滤规则）直接挂在 <EBWebView>\ 下。
var webViewCacheDirs = []string{
	"Cache",
	"Code Cache",
	"GPUCache",
	"DawnCache",
	"DawnGraphiteCache",
	"DawnWebGPUCache",
	"GPUPersistentCache",
	"ShaderCache",
	"GrShaderCache",
	"Subresource Filter",
	"component_crx_cache",
}

// logKeepAge 之后才删日志，留着排查最近的问题。
const logKeepAge = 7 * 24 * time.Hour

// cleanupOnExit 在窗口关掉之后跑：等它做完再退出，异步的话进程先没了，
// 清理等于没做。给个上限，删不完也不至于卡住关机。
func (a *app) cleanupOnExit() {
	dir := a.userDataDir()
	if dir == "" {
		return
	}
	done := make(chan struct{})
	go func() {
		cleanupRegenerable(dir)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}

// cleanupAtStartup 在 WebView2 打开之前再清一次：上次是强杀或崩溃退出时，
// 退出清理没跑成，缓存还躺在那儿，开机顺手收掉。
func cleanupAtStartup(dir string) {
	if dir == "" {
		return
	}
	cleanupRegenerable(dir)
}

// userDataDir 取用户数据目录：偏好文件就放在它下面，比问框架要可靠——
// 窗口还没建或者已经在拆的时候，框架那套路径并不一定给得出来。
func (a *app) userDataDir() string {
	if a.preferencesPath != "" {
		return filepath.Dir(a.preferencesPath)
	}
	if dir, err := mygo.App.Path(mygo.PathUserData); err == nil {
		return dir
	}
	return ""
}

func cleanupRegenerable(dir string) {
	for _, root := range regenerableRoots(dir) {
		btDir := filepath.Join(root, btCacheDirName)
		if entries, err := os.ReadDir(btDir); err == nil {
			cleanBTCache(btDir)
			if left, _ := os.ReadDir(btDir); len(entries) > 0 && len(left) == 0 {
				logWebPlay("退出清理：bt-cache 清掉 %d 项", len(entries))
			}
		}
		pruneLogs(filepath.Join(root, "logs"))
	}
	cleanWebViewCache()
}

// regenerableRoots 列出可能放缓存的数据目录：框架报的那个、中文名与英文名
// 两种 %APPDATA% 目录、安装目录下的 resources。它们在 junction 之后可能是
// 同一个地方，按真实路径去重，免得同一份文件被数两遍。
func regenerableRoots(dir string) []string {
	seen := map[string]bool{}
	var roots []string
	add := func(p string) {
		if p == "" {
			return
		}
		p = realPath(p)
		if seen[p] {
			return
		}
		seen[p] = true
		roots = append(roots, p)
	}
	add(dir)
	if base := os.Getenv("APPDATA"); base != "" {
		add(filepath.Join(base, "掌屏"))
		add(filepath.Join(base, "小幕"))
		add(filepath.Join(base, "zhangping"))
		add(filepath.Join(base, "幕汐"))
		add(filepath.Join(base, mygo.App.Name()))
	}
	if exe, err := os.Executable(); err == nil {
		add(filepath.Join(filepath.Dir(exe), "resources"))
	}
	return roots
}

// webViewRoots 同理：WebView2 的用户目录名字跟产品名走，历史上有
// xiaomu / 小幕 / Zhangping / 掌屏 / 幕汐 / 幕光匣 几种，干脆列出
// %LOCALAPPDATA% 下名字带这些的目录逐个试——别人的 WebView2 目录一概不碰。
func webViewRoots() []string {
	base := os.Getenv("LOCALAPPDATA")
	if base == "" {
		return nil
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	var roots []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := strings.ToLower(e.Name())
		legacy := strings.Contains(name, "zhangping") || strings.Contains(name, "xiaomu")
		cur := e.Name()
		if !legacy && !strings.Contains(cur, "掌屏") && !strings.Contains(cur, "小幕") &&
			!strings.Contains(cur, "幕光匣") && !strings.Contains(cur, "幕汐") {
			continue
		}
		p := filepath.Join(base, e.Name(), "WebView2", "EBWebView")
		if _, err := os.Stat(p); err == nil {
			roots = append(roots, p)
		}
	}
	return roots
}

// realPath 顺着 junction / symlink 走到底，返回真实目录。
func realPath(dir string) string {
	for i := 0; i < 4; i++ {
		link, err := os.Readlink(dir)
		if err != nil || link == "" {
			break
		}
		if !filepath.IsAbs(link) {
			link = filepath.Join(filepath.Dir(dir), link)
		}
		dir = link
	}
	return dir
}

// cleanBTCache 清掉 bt-cache 里的文件和子目录，目录本身留着。
// 这些是边下边播留下的分片，下次播放会重新下，不留着占地方。
func cleanBTCache(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
}

// cleanWebViewCache 删 WebView2 的缓存子目录。Cookies、Login Data、
// Local Storage 这些登录态不在此列，不会被带走。
func cleanWebViewCache() {
	for _, root := range webViewRoots() {
		cleanWebViewRoot(root)
	}
}

func cleanWebViewRoot(root string) {
	// 缓存目录不一定在第一层：新版是 EBWebView\Default\Cache，老版直接
	// 挂在 EBWebView 下。按名字在任意层级找，找到就整块删。
	want := make(map[string]bool, len(webViewCacheDirs))
	for _, n := range webViewCacheDirs {
		want[n] = true
	}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d == nil || !d.IsDir() || p == root {
			return nil
		}
		if want[d.Name()] {
			_ = os.RemoveAll(p)
			return filepath.SkipDir
		}
		return nil
	})
}

// pruneLogs 删掉太久没动过的日志文件，目录和最近的日志留着。
func pruneLogs(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cut := time.Now().Add(-logKeepAge)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cut) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// cacheBytes 是「清理缓存」按钮上那个数字：边下边播的分片、网页缓存、
// 日志加起来。走磁盘遍历，按 5 秒节流，别让界面每帧都去扫一遍。
func (a *app) cacheBytes() int64 {
	now := time.Now()
	if !a.cacheCheckedAt.IsZero() && now.Sub(a.cacheCheckedAt) < 5*time.Second {
		return a.cacheShown
	}
	a.cacheCheckedAt = now
	a.cacheShown = a.scanCacheBytes()
	return a.cacheShown
}

func (a *app) scanCacheBytes() int64 {
	var total int64
	for _, root := range regenerableRoots(a.userDataDir()) {
		total += dirSize(filepath.Join(root, btCacheDirName)) + dirSize(filepath.Join(root, "logs"))
	}
	return total + webViewCacheBytes()
}

func webViewCacheBytes() int64 {
	want := make(map[string]bool, len(webViewCacheDirs))
	for _, n := range webViewCacheDirs {
		want[n] = true
	}
	var total int64
	for _, root := range webViewRoots() {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err != nil || d == nil || !d.IsDir() || p == root {
				return nil
			}
			if want[d.Name()] {
				total += dirSize(p)
				return filepath.SkipDir
			}
			return nil
		})
	}
	return total
}

// clearCachesNow 立刻清一次能清的部分，返回释放了多少。网页缓存目录正被
// 自己的浏览器进程占着，运行时基本删不动，那部分留给退出清理，所以按
// 清理前后的差值报数，不吹牛。
func (a *app) clearCachesNow() int64 {
	before := a.scanCacheBytes()
	for _, root := range regenerableRoots(a.userDataDir()) {
		cleanBTCache(filepath.Join(root, btCacheDirName))
		pruneLogs(filepath.Join(root, "logs"))
	}
	cleanWebViewCache()
	a.cacheCheckedAt = time.Time{}
	a.cacheShown = 0
	after := a.scanCacheBytes()
	a.cacheCheckedAt, a.cacheShown = time.Now(), after
	if freed := before - after; freed > 0 {
		return freed
	}
	return 0
}

func dirSize(path string) int64 {
	var total int64
	_ = filepath.WalkDir(path, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

// humanSize 把字节数写成 320 MB 这种，给按钮和提示用。
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	value := float64(n)
	i := -1
	for value >= unit && i < len(units)-1 {
		value /= unit
		i++
	}
	if value < 10 {
		return fmt.Sprintf("%.1f %s", value, units[i])
	}
	return fmt.Sprintf("%.0f %s", value, units[i])
}