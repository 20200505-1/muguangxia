package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"

	"zhangping/internal/pan"
)

// A web link is downloaded by 幕光匣 itself into <downloadRoot>\<title>\<file>,
// so a show's episodes end up in one folder named after it. A magnet link is
// handed to 文析助手 instead: it asks for its own save location.
var downloadRoot = `D:\Resource`

const (
	downloadParallel = 2
	downloadTaskCap  = 50
)

const (
	downloadQueued   = "queued"
	downloadRunning  = "running"
	downloadPaused   = "paused"
	downloadDone     = "done"
	downloadFailed   = "failed"
	downloadCanceled = "canceled"
)

type downloadTask struct {
	ID      string    `json:"id"`
	URL     string    `json:"url"`
	Title   string    `json:"title"`
	Name    string    `json:"name"`
	Dir     string    `json:"dir"`
	Total   int64     `json:"total"`
	Done    int64     `json:"done"`
	State   string    `json:"state"`
	Kind    string    `json:"kind,omitempty"`
	Err     string    `json:"err,omitempty"`
	Created time.Time `json:"created"`

	cancel context.CancelFunc
}

type downloadState struct {
	input  string
	title  string
	tasks  []*downloadTask
	path   string
	prefs  string
	notice string
	err    string
	// series decides the folder rule: a series gets D:\Resource\<剧名>\, a
	// movie goes straight into D:\Resource\.
	series bool
	// root 是下载页上那个可编辑的下载位置，改完点「应用」才生效。
	root string
	// asterOpen 是「未安装文析助手」的说明弹窗；asterLink 记住刚才粘贴的链接，
	// 安装完点「再次交给文析助手」时原样带过去，不用重新粘贴。
	asterOpen bool
	asterLink string
	asterMsg  string

	mu  sync.Mutex
	sem chan struct{}
}

// downloadPrefs remembers the movie/series choice between runs.
type downloadPrefs struct {
	Series *bool `json:"series"`
	// Dir 是用户自己挑的下载根目录；空表示用默认的 D:\Resource。
	Dir *string `json:"dir,omitempty"`
}

var downloadHTTPClient = &http.Client{}

// 文析助手是第三方开源网盘/磁力下载工具；这里只打开它的官方安装包下载链接，
// 不在安装包里捆绑分发。安装完成后由用户回到幕光匣再次点击即可。
const asterLinkSetupURL = "https://github.com/z7786/wenxi/releases/download/v2.6.0%2B260/asterlink-2.6.0%2B260-windows-x64-setup.exe"

// errAsterLinkNotInstalled 用来区分「电脑没装文析助手」和其它启动失败，
// 前者弹安装说明弹窗，后者只显示错误信息。
var errAsterLinkNotInstalled = errors.New("未检测到文析助手")

func isMagnetLink(link string) bool {
	return strings.HasPrefix(strings.ToLower(link), "magnet:?")
}

// isCloudShareLink 判断一条链接是不是幕光匣下载页处理不了的网盘分享链接。
// 先复用网盘播放那套解析规则，再补上幕光匣不直接解析、但文析助手支持的常见网盘域名。
func isCloudShareLink(raw string) bool {
	link := cleanUserURL(raw)
	if link == "" {
		return false
	}
	if _, ok := pan.ParseShareURL(link); ok {
		return true
	}
	if strings.Contains(link, "提取码") || strings.Contains(link, "访问码") || strings.Contains(link, "提取密码") {
		return true
	}
	u, err := url.Parse(link)
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if strings.Contains(host, "lanzou") {
		return true
	}
	for _, domain := range []string{
		"pan.baidu.com", "yun.baidu.com",
		"pan.quark.cn", "drive.uc.cn",
		"alipan.com", "aliyundrive.com",
		"cloud.189.cn", "pan.xunlei.com",
		"115.com", "115cdn.com", "anxia.com",
		"123pan.com", "123pan.cn", "123684.com", "123865.com", "123912.com",
		"pikpak.com", "mypikpak.com",
		"weiyun.com", "jianguoyun.com",
		"yun.139.com", "caiyun.139.com", "pan.wo.cn",
		"ctfile.com",
	} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

// downloadNeedsAsterLink：磁力链接和网盘分享链接幕光匣下载不了，交给文析助手；
// 普通 http/https 文件直链仍然由幕光匣自己下载。
func downloadNeedsAsterLink(link string) bool {
	return isMagnetLink(link) || isCloudShareLink(link)
}

// downloadTarget trims a pasted address and accepts only a web link or a
// magnet URI, so a stray path or script URL never starts a download.
func downloadTarget(raw string) (string, error) {
	link := cleanUserURL(raw)
	if link == "" {
		return "", errors.New("请先粘贴下载地址、磁力链接或网盘分享链接")
	}
	if isMagnetLink(link) {
		return link, nil
	}
	// 网盘分享文本后面常带「提取码: abcd」或空格，先把整段交给文析助手；
	// 它能自己识别链接和提取码。
	if isCloudShareLink(link) {
		return link, nil
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("只支持 http/https 直链、magnet 磁力链接或网盘分享链接")
	}
	return link, nil
}

// downloadFileName takes the last path segment, falling back to a plain name.
func downloadFileName(link string) string {
	u, err := url.Parse(link)
	if err == nil {
		if name := sanitizeDownloadName(path.Base(u.Path)); name != "" && name != "." {
			return name
		}
	}
	return "download.bin"
}

// downloadFolderName keeps a title usable as a single folder name: invalid
// characters are dropped, stray dots and spaces trimmed, length bounded.
func downloadFolderName(title string) string {
	name := sanitizeDownloadName(title)
	name = strings.Trim(name, " .")
	if runes := []rune(name); len(runes) > 60 {
		name = strings.Trim(string(runes[:60]), " .")
	}
	return name
}

func downloadTitlePlaceholder(series bool) string {
	if series {
		return "留空则取文件名，保存到 " + downloadRoot + `\<剧名>\`
	}
	return "电影不需要剧名，直接保存到 " + downloadRoot + `\`
}

func sanitizeDownloadName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch r {
		case '<', '>', ':', '"', '/', '\\', '|', '?', '*':
			continue
		}
		if r < 0x20 {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// uniqueDownloadPath avoids replacing a file that is already there.
func uniqueDownloadPath(dir, name string) string {
	candidate := filepath.Join(dir, name)
	if _, err := os.Stat(candidate); os.IsNotExist(err) {
		return candidate
	}
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 1; i < 1000; i++ {
		candidate = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", base, i, ext))
		if _, err := os.Stat(candidate); os.IsNotExist(err) {
			return candidate
		}
	}
	return filepath.Join(dir, name)
}

func (a *app) restoreDownloads() {
	if !a.persist {
		return
	}
	sourcePath, err := savedSourcePath()
	if err != nil {
		return
	}
	dir := filepath.Dir(sourcePath)
	a.download.path = filepath.Join(dir, "downloads.json")
	a.download.prefs = filepath.Join(dir, "download-prefs.json")
	// A series is the common case; the switch remembers anything else.
	a.download.series = true
	a.download.root = downloadRoot
	if prefs, err := readJSONFile[downloadPrefs](a.download.prefs, "读取下载偏好"); err == nil {
		if prefs.Series != nil {
			a.download.series = *prefs.Series
		}
		// 用户改过下载位置就照他的来；目录建不出来时留在默认目录，不把任务指到空处。
		if prefs.Dir != nil && strings.TrimSpace(*prefs.Dir) != "" {
			dir := strings.TrimSpace(*prefs.Dir)
			if err := os.MkdirAll(dir, 0o755); err == nil {
				downloadRoot = dir
				a.download.root = dir
			}
		}
	}
	tasks, err := readJSONFile[[]*downloadTask](a.download.path, "读取下载任务")
	if err != nil {
		return
	}
	for _, task := range tasks {
		// A download cannot survive the process; it waits for 继续.
		if task.State == downloadRunning || task.State == downloadQueued {
			task.State = downloadPaused
		}
	}
	a.download.tasks = tasks
}

// saveDownloadPrefs remembers the movie/series choice and the download folder.
func (a *app) saveDownloadPrefs() {
	if !a.persist || a.download.prefs == "" {
		return
	}
	series := a.download.series
	dir := downloadRoot
	_ = writeJSONFile(a.download.prefs, downloadPrefs{Series: &series, Dir: &dir})
}

// applyDownloadRoot 把下载页上填的目录变成真的下载位置：建得出来才算数，
// 建不出来就报错并保留原目录，免得任务全落到不存在的路径上。
func (a *app) applyDownloadRoot(dir string) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		a.download.err = "下载位置不能为空"
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		a.download.err = "下载位置用不了：" + err.Error()
		return
	}
	downloadRoot = dir
	a.download.root = dir
	a.download.err = ""
	a.download.notice = "下载位置已改为 " + dir
	a.saveDownloadPrefs()
}

// saveDownloads writes the task list; the caller holds a.download.mu.
func (a *app) saveDownloads() {
	if !a.persist || a.download.path == "" {
		return
	}
	_ = writeJSONFile(a.download.path, a.download.tasks)
}

func (a *app) downloadSemaphore() chan struct{} {
	a.download.mu.Lock()
	defer a.download.mu.Unlock()
	if a.download.sem == nil {
		a.download.sem = make(chan struct{}, downloadParallel)
	}
	return a.download.sem
}

// submitDownload starts a web download; magnet and cloud-share links, which
// 幕光匣 cannot fetch itself, are handed to 文析助手.
func (a *app) submitDownload(raw, title string, series bool) {
	link, err := downloadTarget(raw)
	if err != nil {
		a.download.err, a.download.notice = err.Error(), ""
		return
	}
	if downloadNeedsAsterLink(link) {
		a.openAsterLinkWith(link)
		return
	}
	a.startDownload(link, title, series)
}

// handoffToAsterLink 是「交给文析助手」按钮：带着输入框里已经粘贴好的链接
// 打开文析助手；直链幕光匣自己能下，不往那边送。
func (a *app) handoffToAsterLink(raw string) {
	link, err := downloadTarget(raw)
	if err != nil {
		a.download.err, a.download.notice = err.Error(), ""
		return
	}
	if !downloadNeedsAsterLink(link) {
		a.download.err, a.download.notice = "", "这个链接幕光匣可以直接下载，请点「开始下载」"
		return
	}
	a.openAsterLinkWith(link)
}

// openAsterLinkWith 把链接交给文析助手；没装时弹说明弹窗而不是只留一行红字。
func (a *app) openAsterLinkWith(link string) {
	if a.openDownload == nil {
		a.download.err, a.download.notice = "当前版本不支持调用文析助手", ""
		return
	}
	if err := a.openDownload(link); err != nil {
		if errors.Is(err, errAsterLinkNotInstalled) {
			a.download.asterOpen = true
			a.download.asterLink = link
			a.download.asterMsg = ""
			a.download.err, a.download.notice = "", ""
			return
		}
		a.download.err, a.download.notice = err.Error(), ""
		return
	}
	a.download.asterOpen = false
	a.download.asterLink = ""
	a.download.asterMsg = ""
	a.download.err = ""
	a.download.notice = "已带着链接打开文析助手：保存位置请在它的窗口里选择"
}

// retryAsterLinkHandoff 是安装弹窗里的「再次交给文析助手」：装好后直接重试。
func (a *app) retryAsterLinkHandoff() {
	link := a.download.asterLink
	if link == "" {
		a.download.asterOpen = false
		return
	}
	if a.openDownload == nil {
		a.download.asterOpen = false
		a.download.err = "当前版本不支持调用文析助手"
		return
	}
	if err := a.openDownload(link); err != nil {
		if errors.Is(err, errAsterLinkNotInstalled) {
			a.download.asterMsg = "还没有检测到文析助手，请先完成安装后再试。"
			return
		}
		a.download.asterOpen = false
		a.download.asterMsg = ""
		a.download.err, a.download.notice = err.Error(), ""
		return
	}
	a.download.asterOpen = false
	a.download.asterLink = ""
	a.download.asterMsg = ""
	a.download.err = ""
	a.download.notice = "已带着链接打开文析助手：保存位置请在它的窗口里选择"
}

// startDownload puts a series under <downloadRoot>\<剧名>\ and a movie directly
// in <downloadRoot>\.
func (a *app) startDownload(link, title string, series bool) {
	name := downloadFileName(link)
	folder := downloadFolderName(title)
	if folder == "" {
		folder = downloadFolderName(strings.TrimSuffix(name, filepath.Ext(name)))
	}
	if folder == "" {
		folder = "未命名"
	}
	dir := downloadRoot
	if series {
		dir = filepath.Join(downloadRoot, folder)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		a.download.err, a.download.notice = "创建下载目录失败："+err.Error(), ""
		return
	}
	final := uniqueDownloadPath(dir, name)
	task := &downloadTask{
		ID:      fmt.Sprintf("%d", time.Now().UnixNano()),
		URL:     link,
		Title:   folder,
		Name:    filepath.Base(final),
		Dir:     dir,
		State:   downloadQueued,
		Created: time.Now(),
	}
	a.download.mu.Lock()
	a.download.tasks = append([]*downloadTask{task}, a.download.tasks...)
	if len(a.download.tasks) > downloadTaskCap {
		a.download.tasks = a.download.tasks[:downloadTaskCap]
	}
	a.download.input, a.download.notice, a.download.err = "", "", ""
	a.saveDownloads()
	a.download.mu.Unlock()
	go a.runDownload(task)
}

func (a *app) runDownload(task *downloadTask) {
	sem := a.downloadSemaphore()
	sem <- struct{}{}
	defer func() { <-sem }()

	ctx, cancel := context.WithCancel(context.Background())
	a.download.mu.Lock()
	if task.State == downloadCanceled || task.State == downloadPaused {
		a.download.mu.Unlock()
		cancel()
		return
	}
	task.State = downloadRunning
	task.cancel = cancel
	a.download.mu.Unlock()
	defer cancel()

	err := a.fetchDownload(ctx, task)
	a.download.mu.Lock()
	task.cancel = nil
	switch {
	case err == nil:
		task.State, task.Err = downloadDone, ""
		task.Total = task.Done
	case errors.Is(err, context.Canceled):
		if task.State != downloadCanceled {
			task.State = downloadPaused
		}
	case task.State == downloadCanceled:
		// stays canceled
	default:
		task.State, task.Err = downloadFailed, err.Error()
	}
	canceled := task.State == downloadCanceled
	a.saveDownloads()
	a.download.mu.Unlock()
	if canceled {
		_ = os.Remove(downloadPartPath(task))
	}
}

func downloadPartPath(task *downloadTask) string {
	return filepath.Join(task.Dir, task.Name+".part")
}

func downloadFinalPath(task *downloadTask) string {
	return filepath.Join(task.Dir, task.Name)
}

// fetchDownload sends an HLS playlist through the segment downloader and
// everything else through the plain file downloader.
func (a *app) fetchDownload(ctx context.Context, task *downloadTask) error {
	if err := os.MkdirAll(task.Dir, 0o755); err != nil {
		return err
	}
	if isHLSURL(task.URL) {
		return a.fetchHLS(ctx, task)
	}
	return a.fetchDirect(ctx, task)
}

func (a *app) fetchDirect(ctx context.Context, task *downloadTask) error {
	part := downloadPartPath(task)
	offset := int64(0)
	if info, err := os.Stat(part); err == nil {
		offset = info.Size()
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lastErr = a.downloadOnce(ctx, task, part, offset)
		if lastErr == nil || errors.Is(lastErr, context.Canceled) || ctx.Err() != nil {
			break
		}
		if info, err := os.Stat(part); err == nil {
			offset = info.Size()
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return os.Rename(part, downloadFinalPath(task))
}

func (a *app) downloadOnce(ctx context.Context, task *downloadTask, part string, offset int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, task.URL, nil)
	if err != nil {
		return err
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := downloadHTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusPartialContent:
	default:
		return fmt.Errorf("下载失败：HTTP %d", resp.StatusCode)
	}

	flags := os.O_WRONLY | os.O_CREATE
	if offset > 0 && resp.StatusCode == http.StatusPartialContent {
		flags |= os.O_APPEND
	} else {
		offset = 0
		flags |= os.O_TRUNC
	}
	file, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return err
	}
	defer file.Close()

	total := resp.ContentLength
	if total > 0 {
		total += offset
	}
	a.updateTask(task, func() { task.Total = total; task.Done = offset })

	buf := make([]byte, 64*1024)
	last := time.Now()
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, writeErr := file.Write(buf[:n]); writeErr != nil {
				return writeErr
			}
			offset += int64(n)
			if time.Since(last) > 150*time.Millisecond {
				a.updateTask(task, func() { task.Done = offset })
				last = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	done := offset
	a.updateTask(task, func() { task.Done = done })
	return file.Close()
}

func (a *app) updateTask(task *downloadTask, update func()) {
	a.download.mu.Lock()
	defer a.download.mu.Unlock()
	update()
}

func (a *app) pauseDownload(task *downloadTask) {
	a.download.mu.Lock()
	if task.State == downloadRunning || task.State == downloadQueued {
		task.State = downloadPaused
		if task.cancel != nil {
			task.cancel()
		}
	}
	a.saveDownloads()
	a.download.mu.Unlock()
}

func (a *app) resumeDownload(task *downloadTask) {
	a.download.mu.Lock()
	switch task.State {
	case downloadPaused, downloadFailed:
		task.State = downloadQueued
		task.Err = ""
	default:
		a.download.mu.Unlock()
		return
	}
	a.saveDownloads()
	a.download.mu.Unlock()
	go a.runDownload(task)
}

func (a *app) cancelDownload(task *downloadTask) {
	a.download.mu.Lock()
	task.State = downloadCanceled
	if task.cancel != nil {
		task.cancel()
	}
	a.saveDownloads()
	a.download.mu.Unlock()
}

func (a *app) removeDownload(task *downloadTask) {
	a.download.mu.Lock()
	tasks := a.download.tasks[:0]
	for _, item := range a.download.tasks {
		if item != task {
			tasks = append(tasks, item)
		}
	}
	a.download.tasks = tasks
	a.saveDownloads()
	a.download.mu.Unlock()
}

func (a *app) pauseDownloads() {
	a.download.mu.Lock()
	for _, task := range a.download.tasks {
		if task.State == downloadRunning || task.State == downloadQueued {
			task.State = downloadPaused
			if task.cancel != nil {
				task.cancel()
			}
		}
	}
	a.saveDownloads()
	a.download.mu.Unlock()
}

func downloadStateLabel(state string) string {
	switch state {
	case downloadQueued:
		return "等待中"
	case downloadRunning:
		return "下载中"
	case downloadPaused:
		return "已暂停"
	case downloadDone:
		return "已完成"
	case downloadFailed:
		return "失败"
	case downloadCanceled:
		return "已取消"
	}
	return state
}

func (a *app) downloadView(c *ui.Context) {
	p := paletteFor(c)
	a.download.mu.Lock()
	tasks := append([]*downloadTask(nil), a.download.tasks...)
	downloading := false
	for _, task := range tasks {
		if task.State == downloadRunning || task.State == downloadQueued {
			downloading = true
		}
	}
	notice, failure := a.download.notice, a.download.err
	a.download.mu.Unlock()

	ui.Scroll(c).Key("download-scroll").Label("下载").Fill().Gap(14).
		ScrollbarStyle(appScrollbar).Children(func() {
		ui.Column(c).FillWidth().Padding(0, scrollGutter, 0, 0).Gap(14).Children(func() {
			card := ui.Column(c).FillWidth().MaxWidth(860).Padding(20).Gap(12).Radius(16)
			applyPane(card, p, p.surfaceMat)
			card.Children(func() {
				ui.Text(c, "下载地址 / 磁力链接 / 网盘分享链接").FontSize(13).TextColor(p.textMuted)
				ui.TextInput(c, &a.download.input).Label("下载地址").
					Placeholder("https://…、magnet:?xt=… 或网盘分享链接").FillWidth().AutoFocus().Submitted()
				ui.TextInput(c, &a.download.title).Label("剧名").
					Placeholder(downloadTitlePlaceholder(a.download.series)).FillWidth()
				ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "类型").FontSize(13).TextColor(p.textMuted)
					kind := 0
					if a.download.series {
						kind = 1
					}
					if ui.Segmented(c, &kind, "电影", "剧集").Changed() {
						a.download.series = kind == 1
						a.saveDownloadPrefs()
					}
				})
				ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
					if primaryButton(c, "开始下载").Clicked() {
						a.download.mu.Lock()
						link, name, series := a.download.input, a.download.title, a.download.series
						a.download.mu.Unlock()
						a.submitDownload(link, name, series)
					}
					if glassButton(c, "交给文析助手").Clicked() {
						a.download.mu.Lock()
						link := a.download.input
						a.download.mu.Unlock()
						a.handoffToAsterLink(link)
					}
					if glassButton(c, "打开 "+downloadRoot).Clicked() {
						c.OpenURL("file:///" + strings.ReplaceAll(downloadRoot, `\`, "/"))
					}
				})
				ui.Row(c).FillWidth().Gap(10).AlignItems(ui.End).Children(func() {
					ui.TextInput(c, &a.download.root).Label("下载位置").
						Placeholder(`D:\Resource`).FillWidth()
					if glassButton(c, "应用").Clicked() {
						a.applyDownloadRoot(a.download.root)
					}
				})
				if failure != "" {
					ui.Text(c, failure).FontSize(12.5).TextColor(p.warning).SingleLine()
				} else if notice != "" {
					ui.Text(c, notice).FontSize(12.5).TextColor(p.textMuted).SingleLine()
				}
				ui.Row(c).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "剧集保存到 "+downloadRoot+`\<剧名>\，电影直接放 `+downloadRoot+`\；直链和 .m3u8 可暂停、继续。磁力链接和网盘分享链接幕光匣下载不了，交给文析助手打开，保存位置在它的窗口里选择。`).
						FontSize(12).TextColor(p.textFaint).Grow(1)
					// 按钮文字就是显示文字，别指望 Label()——那是无障碍标签。
					// 不足 1 MB 不报数字，省得出现"58 KB"这种让人以为按钮坏了的数。
					cacheLabel := "清理缓存"
					if used := a.cacheBytes(); used >= 1<<20 {
						cacheLabel = "清理缓存 " + humanSize(used)
					}
					if glassButton(c, cacheLabel).
						Tooltip("清掉边下边播留下的分片和过期日志，登录状态和观看记录不动").
						Clicked() {
						if freed := a.clearCachesNow(); freed > 0 {
							a.status = "已释放 " + humanSize(freed)
						} else {
							a.status = "缓存已经是干净的"
						}
					}
				})
			})

			if len(tasks) == 0 {
				ui.Column(c).FillWidth().Padding(18).Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(c, "还没有下载任务").FontSize(14).TextColor(p.textMuted)
					ui.Text(c, "在上面粘贴链接、填好剧名即可开始").FontSize(12).TextColor(p.textFaint)
				})
				return
			}
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				ui.Text(c, "任务列表").FontSize(15).Bold().Grow(1)
				if glassButton(c, "清除已完成").Clicked() {
					a.download.mu.Lock()
					kept := a.download.tasks[:0]
					for _, task := range a.download.tasks {
						if task.State != downloadDone {
							kept = append(kept, task)
						}
					}
					a.download.tasks = kept
					a.saveDownloads()
					a.download.mu.Unlock()
				}
			})
			for _, item := range tasks {
				task := item
				a.downloadRow(c, p, task)
			}
		})
	})
	if downloading {
		c.After(250 * time.Millisecond)
	}
}

// asterLinkInstallDialog 说明为什么需要文析助手，并提供它的官方安装包链接；
// 链接和「再次交给文析助手」都放在同一个弹窗里，装完不用重新粘贴。
func (a *app) asterLinkInstallDialog(c *ui.Context) {
	if !a.download.asterOpen {
		return
	}
	p := paletteFor(c)
	_, winH := c.Size()
	keyedDialog(c, "dlg-asterlink-install", &a.download.asterOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(540).MaxWidth(540).MaxHeight(max(float32(300), winH-32)).Padding(26).Gap(14).Radius(26).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)
		ui.Text(c, "需要安装文析助手").FontSize(dialogTitleFontSize).Bold()
		dialogLead(c, "磁力链接和网盘分享链接不能由幕光匣直接下载，需要交给文析助手处理。")
		dialogLead(c, "当前没有检测到文析助手。请先点击「下载文析助手」下载并安装 Windows x64 安装包；安装完成后回到这里，再点「再次交给文析助手」，就会带着刚才粘贴的链接打开它。")
		if link := a.download.asterLink; link != "" {
			ui.Text(c, "已保留链接："+link).FontSize(12).TextColor(p.textFaint).SingleLine().Tooltip(link)
		}
		if a.download.asterMsg != "" {
			ui.Text(c, a.download.asterMsg).FontSize(12.5).TextColor(p.warning).SingleLine()
		}
		ui.Text(c, "文析助手是第三方开源软件（GitHub：z7786/wenxi），这里只提供它的官方安装包下载链接。").
			FontSize(11.5).TextColor(p.textFaint)
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			if glassButton(c, "取消").Clicked() {
				a.download.asterOpen = false
				a.download.asterMsg = ""
			}
			ui.Box(c).Grow(1).PassThrough()
			if glassButton(c, "下载文析助手").Tooltip("下载文析助手 Windows x64 安装包，下载后运行安装").Clicked() {
				c.OpenURL(asterLinkSetupURL)
			}
			if primaryButton(c, "再次交给文析助手").Clicked() {
				a.retryAsterLinkHandoff()
			}
		})
	})
}

func (a *app) downloadRow(c *ui.Context, p appPalette, task *downloadTask) {
	a.download.mu.Lock()
	state, name, dir, kind := task.State, task.Name, task.Dir, task.Kind
	done, total, failure := task.Done, task.Total, task.Err
	a.download.mu.Unlock()

	row := ui.Column(c).FillWidth().Padding(12, 14).Gap(8).Radius(12)
	applyInteractiveRow(row, p, 12, row.Hovered())
	row.Children(func() {
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, name).FontSize(13.5).Bold().SingleLine()
				text := dir
				if failure != "" {
					text = failure
				}
				ui.Text(c, text).FontSize(11).TextColor(p.textFaint).SingleLine()
			})
			ui.Text(c, downloadStateLabel(state)).FontSize(12).TextColor(p.textMuted)
			switch state {
			case downloadRunning, downloadQueued:
				if glassButton(c, "暂停").Clicked() {
					a.pauseDownload(task)
				}
				if glassButton(c, "取消").Clicked() {
					a.cancelDownload(task)
				}
			case downloadPaused, downloadFailed:
				if glassButton(c, "继续").Clicked() {
					a.resumeDownload(task)
				}
				if glassButton(c, "取消").Clicked() {
					a.cancelDownload(task)
				}
			case downloadDone:
				if glassButton(c, "打开目录").Clicked() {
					c.OpenURL("file:///" + strings.ReplaceAll(dir, `\`, "/"))
				}
				// 删的是已经下到硬盘上的成片，误点一次代价不小：按两下才算数。
				if a.armedDangerButtonCompact(c, "del:"+dir, "删除", "再点一次删除") {
					a.removeDownload(task)
				}
			case downloadCanceled:
				if a.armedDangerButtonCompact(c, "del:"+dir, "删除", "再点一次删除") {
					a.removeDownload(task)
				}
			}
		})
		frac := 0.0
		if total > 0 {
			frac = float64(done) / float64(total)
			if frac > 1 {
				frac = 1
			}
		}
		progress := ui.Progress(c, frac).FillWidth()
		switch {
		case kind == "hls" && total > 0:
			progress.Label(fmt.Sprintf("%d / %d 段", done, total))
		case total > 0:
			progress.Label(downloadSizeLabel(done, total))
		}
	})
}

func downloadSizeLabel(done, total int64) string {
	return fmt.Sprintf("%s / %s", humanBytes(done), humanBytes(total))
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
