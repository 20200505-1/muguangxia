package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/egoist/mygo/ui"

	"zhangping/internal/pan"
)

// A web link is downloaded by 幕光匣 itself into <downloadRoot>\<title>\<file>,
// so a show's episodes end up in one folder named after it. Magnets are
// downloaded by the built-in BT engine; cloud-drive shares are resolved and
// downloaded natively after the user picks files from the share.
var downloadRoot = `D:\Resource`

const (
	downloadParallel = 2
	downloadTaskCap  = 50

	magnetInfoTimeout = 90 * time.Second
)

const (
	downloadQueued   = "queued"
	downloadRunning  = "running"
	downloadPaused   = "paused"
	downloadDone     = "done"
	downloadFailed   = "failed"
	downloadCanceled = "canceled"
)

const (
	downloadKindDirect  = "direct"
	downloadKindHLS     = "hls"
	downloadKindCloud   = "cloud"
	downloadKindMagnet  = "magnet"
	downloadKindTorrent = "torrent"
)

type downloadTask struct {
	ID       string `json:"id"`
	URL      string `json:"url"`
	Title    string `json:"title"`
	Name     string `json:"name"`
	Dir      string `json:"dir"`
	Total    int64  `json:"total"`
	Done     int64  `json:"done"`
	State    string `json:"state"`
	Kind     string `json:"kind,omitempty"`
	Err      string `json:"err,omitempty"`
	InfoHash string `json:"infoHash,omitempty"`
	// BTFiles 是用户在资源解析里勾选的文件索引；空表示下载全部文件。
	BTFiles []int         `json:"btFiles,omitempty"`
	Cloud   *pan.FileItem `json:"cloud,omitempty"`
	// OpenDir is where "打开目录" should jump after completion; for magnet
	// tasks it points at the finished folder when it differs from Dir.
	OpenDir string    `json:"openDir,omitempty"`
	Created time.Time `json:"created"`

	// Speed 和 ETA 是运行期统计（字节/秒、剩余秒数），不写入 downloads.json。
	Speed int64 `json:"-"`
	ETA   int64 `json:"-"`

	cancel context.CancelFunc
}

type downloadPanPick struct {
	Open    bool
	Loading bool
	Ref     pan.ShareRef
	Files   []pan.FileItem
	Folder  string
	Series  bool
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
	// panPick is the file chooser for cloud-drive shares with multiple videos.
	panPick downloadPanPick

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

func isMagnetLink(link string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(link)), "magnet:?")
}

func isBTDownloadKind(kind string) bool {
	return kind == downloadKindMagnet || kind == downloadKindTorrent
}

// isCloudShareLink 判断一条链接是不是网盘分享链接（包含幕光匣已原生支持
// 的夸克/UC/阿里/百度/115，以及仅能识别、暂不支持直接解析的其他网盘域名）。
func isCloudShareLink(raw string) bool {
	link := cleanUserURL(raw)
	if link == "" {
		return false
	}
	if _, ok := pan.ParseShareURL(link); ok {
		return true
	}
	if strings.Contains(link, "提取码") || strings.Contains(link, "访问码") || strings.Contains(link, "提取密码") {
		if _, _, ok := extractCloudShare(link); ok {
			return true
		}
	}
	u, err := url.Parse(link)
	if err != nil || u.Host == "" {
		return false
	}
	return isCloudShareHost(u.Hostname())
}

// downloadTarget trims a pasted address and accepts only a web link, a magnet,
// an ed2k URI or cloud-share text, so a stray path or script URL never starts a
// download.
func downloadTarget(raw string) (string, error) {
	link := cleanUserURL(raw)
	if link == "" {
		return "", errors.New("请先粘贴下载地址、磁力链接或网盘分享链接")
	}
	if magnet := extractMagnet(link); magnet != "" {
		return magnet, nil
	}
	if isMagnetLink(link) {
		return link, nil
	}
	if ed2k := extractEd2k(link); ed2k != "" {
		return ed2k, nil
	}
	// 网盘分享文本后面常带「提取码: abcd」或空格，保留整段供解析使用。
	if isCloudShareLink(link) {
		return link, nil
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", errors.New("只支持 http/https 直链、magnet 磁力链接、ed2k 链接或网盘分享链接")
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

// sanitizeDownloadRelDir turns a provider's relative folder path into a safe
// local subdirectory, dropping traversal segments so remote share filenames can
// never escape the chosen download root.
func sanitizeDownloadRelDir(rel string) string {
	if strings.TrimSpace(rel) == "" {
		return ""
	}
	parts := strings.FieldsFunc(rel, func(r rune) bool { return r == '/' || r == '\\' })
	clean := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.Trim(strings.TrimSpace(sanitizeDownloadName(part)), " .")
		if part == "" || part == "." || part == ".." {
			continue
		}
		clean = append(clean, part)
	}
	return filepath.Join(clean...)
}

// uniqueDownloadPath avoids replacing a file or folder already there.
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

var seriesEpisodeTail = regexp.MustCompile(`(?i)(?:[\s._-]*(?:S\d{1,2})?E[Pp]?\d{1,3}|[\s._-]*第\s*\d{1,3}\s*[集话期]|[\s._-]+\d{1,3})$`)

// seriesFolderFromFilename derives a stable folder name from the first video
// of a multi-file share, stripping common episode suffixes.
func seriesFolderFromFilename(name string) string {
	base := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
	trimmed := strings.TrimSpace(seriesEpisodeTail.ReplaceAllString(base, ""))
	if trimmed == "" {
		trimmed = base
	}
	return downloadFolderName(trimmed)
}

func panPickFolder(title string, files []pan.FileItem) string {
	if folder := downloadFolderName(title); folder != "" {
		return folder
	}
	if len(files) > 0 {
		if folder := seriesFolderFromFilename(files[0].Name); folder != "" {
			return folder
		}
	}
	return "未命名"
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

// submitDownload 是下载页「开始下载」的入口：直链/HLS 直接下载，磁力由内置
// BT 引擎下载，网盘分享先解析文件列表再在软件内下载或在线播放。
func (a *app) submitDownload(raw, title string, series bool) {
	link, err := downloadTarget(raw)
	if err != nil {
		a.download.err, a.download.notice = err.Error(), ""
		return
	}
	switch {
	case isMagnetLink(link):
		a.startMagnetDownload(link, title, series)
	case isTorrentURL(link):
		a.startTorrentDownload(link, title, series)
	case strings.HasPrefix(strings.ToLower(link), "ed2k://"):
		a.download.err, a.download.notice = "暂不支持直接下载 eD2k 电驴链接，请改用磁力链接、.torrent 种子链接、网盘分享或 http/https 直链", ""
	case isCloudShareLink(link):
		a.beginPanShareDownload(link, title, series)
	default:
		a.startDownload(link, title, series)
	}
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
	a.appendDownloadTask(task, "")
}

// startMagnetDownload creates a native BT download task. The torrent client
// writes into a hidden temp folder inside Dir; completed files are moved into
// <Dir>\<种子名>\ (or directly into Dir for single-file movies) when finished.
func (a *app) startMagnetDownload(magnet, title string, series bool) {
	a.startMagnetDownloadSelected(magnet, title, series, nil, 0)
}

// startMagnetDownloadSelected is startMagnetDownload with a subset of file
// indexes (from the resource preview) and an optional known total size.
func (a *app) startMagnetDownloadSelected(magnet, title string, series bool, files []int, knownTotal int64) {
	folder := downloadFolderName(title)
	dir := downloadRoot
	if series && folder != "" {
		dir = filepath.Join(downloadRoot, folder)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		a.download.err, a.download.notice = "创建下载目录失败："+err.Error(), ""
		return
	}
	display := magnetDisplayName(magnet)
	if display == "" {
		display = folder
	}
	if display == "" {
		display = magnetShortName(magnet)
	}
	name := sanitizeDownloadName(display)
	if name == "" {
		name = magnetShortName(magnet)
	}
	task := &downloadTask{
		ID:      fmt.Sprintf("%d", time.Now().UnixNano()),
		URL:     magnet,
		Title:   folder,
		Name:    name,
		Dir:     dir,
		Total:   knownTotal,
		State:   downloadQueued,
		Kind:    downloadKindMagnet,
		BTFiles: normalizeBTFileIndexes(files),
		Created: time.Now(),
	}
	a.appendDownloadTask(task, "")
}

// startTorrentDownload creates a BT download task from a .torrent URL. The
// torrent file is fetched again on every run, so paused tasks resume with a
// fresh copy if the link expires.
func (a *app) startTorrentDownload(rawURL, title string, series bool) {
	a.startTorrentDownloadSelected(rawURL, title, series, nil, 0)
}

// startTorrentDownloadSelected is startTorrentDownload for the checked files
// chosen in the resource preview.
func (a *app) startTorrentDownloadSelected(rawURL, title string, series bool, files []int, knownTotal int64) {
	folder := downloadFolderName(title)
	if folder == "" {
		folder = downloadFolderName(torrentDisplayName(rawURL))
	}
	dir := downloadRoot
	if series && folder != "" {
		dir = filepath.Join(downloadRoot, folder)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		a.download.err, a.download.notice = "创建下载目录失败："+err.Error(), ""
		return
	}
	name := folder
	if name == "" {
		name = "种子资源"
	}
	task := &downloadTask{
		ID:      fmt.Sprintf("%d", time.Now().UnixNano()),
		URL:     rawURL,
		Title:   folder,
		Name:    name,
		Dir:     dir,
		Total:   knownTotal,
		State:   downloadQueued,
		Kind:    downloadKindTorrent,
		BTFiles: normalizeBTFileIndexes(files),
		Created: time.Now(),
	}
	a.appendDownloadTask(task, "已加入下载："+name)
}

// normalizeBTFileIndexes sorts and deduplicates the picked file indexes so
// progress reporting and task persistence stay stable.
func normalizeBTFileIndexes(files []int) []int {
	if len(files) == 0 {
		return nil
	}
	seen := make(map[int]bool, len(files))
	out := make([]int, 0, len(files))
	for _, idx := range files {
		if idx < 0 || seen[idx] {
			continue
		}
		seen[idx] = true
		out = append(out, idx)
	}
	if len(out) == 0 {
		return nil
	}
	sort.Ints(out)
	return out
}

// startCloudDownload creates a native cloud-drive download task from one file
// of a parsed share. The resolved download URL and authorization headers are
// fetched freshly on every run, so paused tasks can resume with a new ticket.
func (a *app) startCloudDownload(ref pan.ShareRef, item pan.FileItem, title string, series bool) {
	if item.Provider == "" {
		item.Provider = ref.Provider
	}
	if item.ShareID == "" {
		item.ShareID = ref.ShareID
	}
	if item.Passcode == "" {
		item.Passcode = ref.Passcode
	}
	if !item.Provider.Supported() {
		a.download.err, a.download.notice = fmt.Sprintf("暂不支持直接下载%s文件", item.Provider.Label()), ""
		return
	}
	folder := downloadFolderName(title)
	if series && folder == "" {
		folder = seriesFolderFromFilename(item.Name)
	}
	if folder == "" {
		folder = "未命名"
	}
	dir := downloadRoot
	if series {
		dir = filepath.Join(downloadRoot, folder)
	}
	if rel := sanitizeDownloadRelDir(item.RelDir); rel != "" {
		dir = filepath.Join(dir, rel)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		a.download.err, a.download.notice = "创建下载目录失败："+err.Error(), ""
		return
	}
	name := sanitizeDownloadName(filepath.Base(item.Name))
	if name == "" || name == "." {
		name = "video"
	}
	final := uniqueDownloadPath(dir, name)
	cloud := item
	task := &downloadTask{
		ID:      fmt.Sprintf("%d", time.Now().UnixNano()),
		URL:     pan.EncodeEpisodeID(item),
		Title:   folder,
		Name:    filepath.Base(final),
		Dir:     dir,
		Total:   item.Size,
		State:   downloadQueued,
		Kind:    downloadKindCloud,
		Cloud:   &cloud,
		Created: time.Now(),
	}
	a.appendDownloadTask(task, "已加入下载："+filepath.Base(final))
}

func (a *app) appendDownloadTask(task *downloadTask, notice string) {
	a.download.mu.Lock()
	a.download.tasks = append([]*downloadTask{task}, a.download.tasks...)
	if len(a.download.tasks) > downloadTaskCap {
		a.download.tasks = a.download.tasks[:downloadTaskCap]
	}
	a.download.input, a.download.notice, a.download.err = "", notice, ""
	a.saveDownloads()
	a.download.mu.Unlock()
	go a.runDownload(task)
}

// beginPanShareDownload parses a cloud-drive share, logs in when needed and
// expands its video files. A single file starts downloading immediately; a
// multi-file share opens the in-app file chooser.
func (a *app) beginPanShareDownload(raw, title string, series bool) {
	ref, err := cloudShareRef(raw)
	if err != nil {
		a.download.err, a.download.notice = err.Error(), ""
		return
	}
	if ref.Provider != pan.ProviderPikPak && !a.panUI.creds.Has(ref.Provider) {
		a.download.err, a.download.notice = "", "请先登录"+ref.Provider.Label()+"账号"
		a.promptPanLogin(ref.Provider, "下载"+ref.Provider.Label()+"分享文件需要先登录账号", func() {
			a.beginPanShareDownloadRef(ref, title, series)
		})
		return
	}
	a.beginPanShareDownloadRef(ref, title, series)
}

func (a *app) beginPanShareDownloadRef(ref pan.ShareRef, title string, series bool) {
	a.download.err, a.download.notice = "", "正在解析"+ref.Provider.Label()+"分享…"
	a.run(jobPanDownload, "解析网盘分享文件", func(ctx context.Context) (jobResult, error) {
		files, err := pan.ExpandShare(ctx, ref)
		if err != nil {
			return jobResult{}, err
		}
		if len(files) == 0 {
			return jobResult{}, fmt.Errorf("%s分享里没有找到视频文件", ref.Provider.Label())
		}
		return jobResult{apply: func() {
			a.applyPanPickResult(ref, files, title, series)
		}}, nil
	}, func(err error) {
		if provider, needAuth := pan.AuthRequiredProvider(err); needAuth {
			a.download.notice, a.download.err = "", ""
			a.promptPanLogin(provider, err.Error(), func() {
				a.beginPanShareDownloadRef(ref, title, series)
			})
			return
		}
		a.download.notice = ""
		a.download.err = jobError("解析网盘分享", err)
	})
}

func (a *app) applyPanPickResult(ref pan.ShareRef, files []pan.FileItem, title string, series bool) {
	folder := panPickFolder(title, files)
	if len(files) == 1 {
		a.download.notice = ""
		a.startCloudDownload(ref, files[0], folder, series)
		return
	}
	a.download.err, a.download.notice = "", ""
	a.download.panPick = downloadPanPick{
		Open:   true,
		Ref:    ref,
		Files:  files,
		Folder: folder,
		Series: series,
	}
}

// fetchDownload sends an HLS playlist through the segment downloader, cloud
// files through a freshly resolved original URL, magnets through the BT engine,
// and everything else through the plain file downloader.
func (a *app) fetchDownload(ctx context.Context, task *downloadTask) error {
	if err := os.MkdirAll(task.Dir, 0o755); err != nil {
		return err
	}
	switch task.Kind {
	case downloadKindMagnet:
		return a.fetchMagnet(ctx, task)
	case downloadKindTorrent:
		return a.fetchTorrent(ctx, task)
	case downloadKindCloud:
		if task.Cloud == nil {
			return errors.New("网盘下载任务缺少文件信息，请删除后重新添加")
		}
		spec, err := pan.ResolveDownload(ctx, *task.Cloud)
		if err != nil {
			return err
		}
		if spec.Cleanup != nil {
			defer func() {
				cleanupCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				_ = spec.Cleanup(cleanupCtx)
			}()
		}
		if spec.URL == "" {
			return errors.New("网盘未返回可用下载地址，请稍后重试")
		}
		return a.fetchDirectHeaders(ctx, task, spec.URL, spec.Headers)
	default:
		if isHLSURL(task.URL) {
			return a.fetchHLS(ctx, task)
		}
		if task.Kind == "" {
			a.updateTask(task, func() { task.Kind = downloadKindDirect })
		}
		return a.fetchDirectHeaders(ctx, task, task.URL, nil)
	}
}

func (a *app) fetchDirect(ctx context.Context, task *downloadTask) error {
	return a.fetchDirectHeaders(ctx, task, task.URL, nil)
}

type downloadHTTPError struct {
	StatusCode int
	RetryAfter time.Duration
}

func (e *downloadHTTPError) Error() string {
	switch e.StatusCode {
	case http.StatusTooManyRequests:
		return "服务器请求过于频繁（HTTP 429），请稍后重试"
	case http.StatusForbidden:
		return "服务器拒绝访问（HTTP 403），链接可能已过期或请求受限"
	default:
		return fmt.Sprintf("下载失败：HTTP %d", e.StatusCode)
	}
}

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if secs, err := strconv.Atoi(value); err == nil {
		if secs > 0 {
			return time.Duration(secs) * time.Second
		}
		return 0
	}
	if t, err := http.ParseTime(value); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// retryableDownloadError allows retries only for temporary server/network
// failures. 401/403/404/410 and local file errors must not be hammered:
// repeatedly retrying a rejected cloud-drive URL is what triggers risk control.
func retryableDownloadError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var he *downloadHTTPError
	if errors.As(err, &he) {
		switch he.StatusCode {
		case http.StatusRequestTimeout, http.StatusTooEarly, http.StatusTooManyRequests,
			http.StatusInternalServerError, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		default:
			return false
		}
	}
	var pe *os.PathError
	return !errors.As(err, &pe)
}

func downloadRetryDelay(attempt int, err error) time.Duration {
	delay := 2 * time.Second
	switch attempt {
	case 0:
		delay = 2 * time.Second
	case 1:
		delay = 5 * time.Second
	default:
		delay = 10 * time.Second
	}
	var he *downloadHTTPError
	if errors.As(err, &he) && he.RetryAfter > delay {
		delay = he.RetryAfter
	}
	if delay > 2*time.Minute {
		delay = 2 * time.Minute
	}
	return delay
}

func (a *app) fetchDirectHeaders(ctx context.Context, task *downloadTask, rawURL string, headers map[string]string) error {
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
		lastErr = a.downloadOnce(ctx, task, rawURL, headers, part, offset)
		if lastErr == nil || ctx.Err() != nil {
			break
		}
		if info, err := os.Stat(part); err == nil {
			offset = info.Size()
		}
		if !retryableDownloadError(lastErr) {
			break
		}
		if attempt < 2 {
			timer := time.NewTimer(downloadRetryDelay(attempt, lastErr))
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	if lastErr != nil {
		return lastErr
	}
	return os.Rename(part, downloadFinalPath(task))
}

func (a *app) downloadOnce(ctx context.Context, task *downloadTask, rawURL string, headers map[string]string, part string, offset int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return err
	}
	for k, v := range headers {
		if strings.TrimSpace(k) != "" && v != "" {
			req.Header.Set(k, v)
		}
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
		return &downloadHTTPError{
			StatusCode: resp.StatusCode,
			RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
		}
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
	a.updateTask(task, func() {
		task.Total = total
		task.Done = offset
		task.Speed = 0
		task.ETA = 0
	})

	buf := make([]byte, 64*1024)
	now := time.Now()
	last := now
	sampleAt, sampleBytes := now, offset
	var speed int64
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, writeErr := file.Write(buf[:n]); writeErr != nil {
				return writeErr
			}
			offset += int64(n)
			if time.Since(last) > 150*time.Millisecond {
				now = time.Now()
				speed = smoothDownloadSpeed(speed, offset-sampleBytes, now.Sub(sampleAt))
				eta := downloadETA(offset, total, speed)
				a.updateTask(task, func() {
					task.Done = offset
					task.Speed = speed
					task.ETA = eta
				})
				sampleAt, sampleBytes, last = now, offset, now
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
	a.updateTask(task, func() {
		task.Done = done
		task.Speed = 0
		task.ETA = 0
	})
	return file.Close()
}

// smoothDownloadSpeed 用上一次速度对新采样做简单指数平滑，避免 150ms/400ms
// 窗口内的抖动让界面数字来回跳。
func smoothDownloadSpeed(prev, deltaBytes int64, elapsed time.Duration) int64 {
	if deltaBytes <= 0 || elapsed <= 0 {
		return 0
	}
	raw := int64(float64(deltaBytes) / elapsed.Seconds())
	if raw <= 0 {
		return 0
	}
	if prev <= 0 {
		return raw
	}
	return (prev + raw*2) / 3
}

// downloadETA 根据当前速度估算剩余秒数；总大小未知或速度为零时返回 0。
func downloadETA(done, total, speed int64) int64 {
	if speed <= 0 || total <= 0 || done >= total {
		return 0
	}
	remaining := total - done
	eta := (remaining + speed - 1) / speed
	if eta < 1 {
		eta = 1
	}
	return eta
}

func formatDownloadETA(seconds int64) string {
	if seconds <= 0 {
		return ""
	}
	if seconds < 60 {
		return fmt.Sprintf("%d 秒", seconds)
	}
	if seconds < 3600 {
		return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
	}
	return fmt.Sprintf("%d:%02d:%02d", seconds/3600, (seconds%3600)/60, seconds%60)
}

// downloadSpeedSummary 生成任务行上的实时速度 / 剩余时间摘要；没有可显示
// 数据时返回空串，避免在刚排队或连接种子时闪烁无意义的占位。
func downloadSpeedSummary(speed, eta int64) string {
	parts := make([]string, 0, 2)
	if speed > 0 {
		parts = append(parts, humanBytes(speed)+"/s")
	}
	if eta > 0 {
		parts = append(parts, "剩余 "+formatDownloadETA(eta))
	}
	return strings.Join(parts, " · ")
}

func magnetTempDir(task *downloadTask) string {
	return filepath.Join(task.Dir, ".muguangxia-magnet-"+task.ID)
}

func magnetMetaPath(task *downloadTask) string {
	return filepath.Join(task.Dir, "."+task.ID+".mgtorrent")
}

// fetchMagnet downloads every file of a torrent with the built-in BT engine.
// Pausing cancels ctx: the client closes, partial data stays in magnetTempDir
// and the saved .torrent lets 继续 resume without waiting for DHT again.
func (a *app) fetchMagnet(ctx context.Context, task *downloadTask) error {
	tempDir := magnetTempDir(task)
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		return fmt.Errorf("创建磁力临时目录失败：%w", err)
	}
	cfg := torrent.NewDefaultClientConfig()
	cfg.DataDir = tempDir
	cfg.Seed = false
	cfg.ListenPort = 0
	cfg.NoDefaultPortForwarding = true
	cfg.DisableIPv6 = true
	client, err := torrent.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("BT 引擎启动失败：%w", err)
	}
	closed := false
	closeClient := func() {
		if !closed {
			closed = true
			client.Close()
		}
	}
	defer closeClient()

	metaPath := magnetMetaPath(task)
	var t *torrent.Torrent
	if mi, err := metainfo.LoadFromFile(metaPath); err == nil {
		t, err = client.AddTorrent(mi)
		if err != nil {
			return fmt.Errorf("读取磁力任务缓存失败：%w", err)
		}
	} else {
		t, err = client.AddMagnet(withPublicTrackers(task.URL))
		if err != nil {
			return errors.New("这个磁力链接无法解析：" + err.Error())
		}
	}
	if t.Info() == nil {
		timer := time.NewTimer(magnetInfoTimeout)
		select {
		case <-t.GotInfo():
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
			t.Drop()
			return ctx.Err()
		case <-timer.C:
			t.Drop()
			return errors.New("90 秒内没有连上做种节点，这个资源可能没人做种，换一条磁力试试")
		}
	}
	torrentName := sanitizeDownloadName(t.Name())
	if torrentName == "" {
		torrentName = task.Name
	}
	if torrentName == "" {
		torrentName = "磁力资源"
	}
	return a.runTorrentDownload(ctx, task, t, closeClient, tempDir, metaPath, torrentName)
}

// fetchTorrent downloads every file of a .torrent URL with the built-in BT
// engine. The parsed .torrent is cached like a magnet's metainfo so 继续 works
// even if the original download link later expires.
func (a *app) fetchTorrent(ctx context.Context, task *downloadTask) error {
	tempDir := magnetTempDir(task)
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		return fmt.Errorf("创建种子临时目录失败：%w", err)
	}
	cfg := torrent.NewDefaultClientConfig()
	cfg.DataDir = tempDir
	cfg.Seed = false
	cfg.ListenPort = 0
	cfg.NoDefaultPortForwarding = true
	cfg.DisableIPv6 = true
	client, err := torrent.NewClient(cfg)
	if err != nil {
		return fmt.Errorf("BT 引擎启动失败：%w", err)
	}
	closed := false
	closeClient := func() {
		if !closed {
			closed = true
			client.Close()
		}
	}
	defer closeClient()

	metaPath := magnetMetaPath(task)
	var t *torrent.Torrent
	if mi, err := metainfo.LoadFromFile(metaPath); err == nil {
		t, err = client.AddTorrent(mi)
		if err != nil {
			return fmt.Errorf("读取种子任务缓存失败：%w", err)
		}
	} else {
		mi, err := fetchTorrentMeta(ctx, task.URL)
		if err != nil {
			return err
		}
		t, err = client.AddTorrent(mi)
		if err != nil {
			return errors.New("这个种子文件无法加载：" + err.Error())
		}
	}
	if t.Info() == nil {
		timer := time.NewTimer(magnetInfoTimeout)
		select {
		case <-t.GotInfo():
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
			t.Drop()
			return ctx.Err()
		case <-timer.C:
			t.Drop()
			return errors.New("种子文件缺少可用的文件信息，换一个 .torrent 链接试试")
		}
	}
	torrentName := sanitizeDownloadName(t.Name())
	if torrentName == "" {
		torrentName = task.Name
	}
	if torrentName == "" {
		torrentName = "种子资源"
	}
	return a.runTorrentDownload(ctx, task, t, closeClient, tempDir, metaPath, torrentName)
}

// torrentSelection resolves the files to download: a validated subset from
// the resource preview, or every file when the task has no subset.
func torrentSelection(t *torrent.Torrent, want []int) ([]int, int64) {
	files := t.Files()
	if len(want) > 0 {
		seen := make(map[int]bool, len(want))
		idxs := make([]int, 0, len(want))
		for _, i := range want {
			if i < 0 || i >= len(files) || seen[i] {
				continue
			}
			seen[i] = true
			idxs = append(idxs, i)
		}
		if len(idxs) > 0 {
			sort.Ints(idxs)
			var total int64
			for _, i := range idxs {
				if f := files[i]; f.Length() > 0 {
					total += f.Length()
				}
			}
			return idxs, total
		}
	}
	idxs := make([]int, len(files))
	for i := range files {
		idxs[i] = i
	}
	return idxs, t.Length()
}

func torrentCompletedBytes(t *torrent.Torrent, indexes []int) int64 {
	files := t.Files()
	var done int64
	for _, i := range indexes {
		if i >= 0 && i < len(files) {
			done += files[i].BytesCompleted()
		}
	}
	return done
}

// runTorrentDownload 是磁力与种子下载共用的后半段：保存 metainfo 供续传、
// 下载全部或用户勾选的文件、汇报进度，完成后关闭客户端并整理文件。
func (a *app) runTorrentDownload(ctx context.Context, task *downloadTask, t *torrent.Torrent, closeClient func(), tempDir, metaPath, torrentName string) error {
	// 没有 tracker 的种子补上公共 tracker；有 tracker 的原样留着。
	mi := t.Metainfo()
	if len(mi.UpvertedAnnounceList()) == 0 {
		t.AddTrackers([][]string{btTrackers})
	}
	// Save metainfo so resume doesn't need to hit DHT again.
	var metaBuf bytes.Buffer
	if err := mi.Write(&metaBuf); err == nil {
		_ = os.WriteFile(metaPath, metaBuf.Bytes(), 0o644)
	}
	selected, total := torrentSelection(t, task.BTFiles)
	hash := t.InfoHash().HexString()
	a.updateTask(task, func() {
		task.Name = torrentName
		task.Total = total
		task.InfoHash = hash
		task.Done = minInt64(torrentCompletedBytes(t, selected), total)
		task.Speed = 0
		task.ETA = 0
	})

	if len(task.BTFiles) == 0 {
		t.DownloadAll()
	} else {
		files := t.Files()
		for _, idx := range selected {
			if idx >= 0 && idx < len(files) {
				files[idx].Download()
			}
		}
	}
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	lastSample := time.Now()
	lastDone := minInt64(torrentCompletedBytes(t, selected), total)
	var speed int64
	for {
		done := torrentCompletedBytes(t, selected)
		done = minInt64(done, total)
		now := time.Now()
		speed = smoothDownloadSpeed(speed, done-lastDone, now.Sub(lastSample))
		eta := downloadETA(done, total, speed)
		lastSample, lastDone = now, done
		a.updateTask(task, func() {
			task.Done = done
			task.Total = total
			task.Speed = speed
			task.ETA = eta
		})
		if total >= 0 && done >= total {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	// 只下载部分文件时，BT 引擎仍会为没勾选的文件生成占位文件；整理前先清掉，
	// 免得下载目录里出现一堆 0 字节的空文件。
	var droppedPaths []string
	if len(selected) < len(t.Files()) {
		kept := make(map[int]bool, len(selected))
		for _, idx := range selected {
			kept[idx] = true
		}
		for i, f := range t.Files() {
			if !kept[i] {
				droppedPaths = append(droppedPaths, filepath.Join(tempDir, filepath.FromSlash(f.Path())))
			}
		}
	}
	// Close storage handles before moving files (Windows cannot rename open files).
	closeClient()
	pruneTorrentUnselectedFiles(tempDir, droppedPaths)
	if err := a.finishMagnetDownload(task, tempDir, torrentName); err != nil {
		return err
	}
	return nil
}

// pruneTorrentUnselectedFiles removes placeholder files created for torrent
// entries the user did not pick, plus any directories left empty afterwards.
func pruneTorrentUnselectedFiles(tempDir string, paths []string) {
	cleanTemp := filepath.Clean(tempDir)
	dirs := make(map[string]bool)
	for _, p := range paths {
		clean := filepath.Clean(p)
		rel, err := filepath.Rel(cleanTemp, clean)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		_ = os.Remove(clean)
		dirs[filepath.Dir(clean)] = true
	}
	for dir := range dirs {
		for cur := dir; cur != cleanTemp; cur = filepath.Dir(cur) {
			rel, err := filepath.Rel(cleanTemp, cur)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				break
			}
			if err := os.Remove(cur); err != nil {
				break
			}
			if parent := filepath.Dir(cur); parent == cur {
				break
			}
		}
	}
}

func minInt64(a, b int64) int64 {
	if b > 0 && a > b {
		return b
	}
	return a
}

// finishMagnetDownload moves the completed torrent content from the hidden
// temp folder into the user's download folder.
func (a *app) finishMagnetDownload(task *downloadTask, tempDir, torrentName string) error {
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		return fmt.Errorf("读取磁力下载结果失败：%w", err)
	}
	var source string
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		source = filepath.Join(tempDir, name)
		if strings.EqualFold(sanitizeDownloadName(name), torrentName) {
			break
		}
	}
	if source == "" {
		return errors.New("种子下载完成但没有找到文件")
	}
	info, err := os.Stat(source)
	if err != nil {
		return fmt.Errorf("读取磁力下载结果失败：%w", err)
	}
	dstBase := task.Dir
	openDir := dstBase
	if info.IsDir() {
		if strings.EqualFold(filepath.Base(dstBase), torrentName) {
			if err := mergeDirInto(source, dstBase); err != nil {
				return err
			}
			openDir = dstBase
		} else {
			dst := uniqueDownloadPath(dstBase, torrentName)
			if err := os.Rename(source, dst); err != nil {
				return fmt.Errorf("整理磁力下载文件失败：%w", err)
			}
			openDir = dst
		}
	} else {
		dst := uniqueDownloadPath(dstBase, filepath.Base(source))
		if err := os.Rename(source, dst); err != nil {
			return fmt.Errorf("整理磁力下载文件失败：%w", err)
		}
		openDir = dstBase
		a.updateTask(task, func() { task.Name = filepath.Base(dst) })
	}
	_ = os.RemoveAll(tempDir)
	_ = os.Remove(magnetMetaPath(task))
	a.updateTask(task, func() {
		task.OpenDir = openDir
		task.Done = task.Total
	})
	return nil
}

func mergeDirInto(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		target := uniqueDownloadPath(dst, entry.Name())
		if err := os.Rename(filepath.Join(src, entry.Name()), target); err != nil {
			return fmt.Errorf("整理磁力下载文件失败：%w", err)
		}
	}
	_ = os.RemoveAll(src)
	return nil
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
	task.Speed, task.ETA = 0, 0
	a.download.mu.Unlock()
	defer cancel()

	err := a.fetchDownload(ctx, task)
	a.download.mu.Lock()
	task.cancel = nil
	task.Speed, task.ETA = 0, 0
	switch {
	case err == nil:
		task.State, task.Err = downloadDone, ""
		if !isBTDownloadKind(task.Kind) {
			task.Total = task.Done
		}
	case errors.Is(err, context.Canceled):
		if task.State != downloadCanceled {
			task.State = downloadPaused
		}
	case task.State == downloadCanceled:
		// stays canceled
	case task.State == downloadPaused:
		// paused by the user; an underlying request error should not flip it to failed
	default:
		task.State, task.Err = downloadFailed, err.Error()
	}
	canceled := task.State == downloadCanceled
	a.saveDownloads()
	a.download.mu.Unlock()
	if canceled {
		a.cleanupCanceledDownload(task)
	}
}

func (a *app) cleanupCanceledDownload(task *downloadTask) {
	if isBTDownloadKind(task.Kind) {
		_ = os.RemoveAll(magnetTempDir(task))
		_ = os.Remove(magnetMetaPath(task))
		return
	}
	_ = os.Remove(downloadPartPath(task))
}

func downloadPartPath(task *downloadTask) string {
	return filepath.Join(task.Dir, task.Name+".part")
}

func downloadFinalPath(task *downloadTask) string {
	return filepath.Join(task.Dir, task.Name)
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
		task.Speed, task.ETA = 0, 0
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
		task.Speed, task.ETA = 0, 0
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
	task.Speed, task.ETA = 0, 0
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
			task.Speed, task.ETA = 0, 0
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

func downloadRowStateLabel(state, kind string, total int64) string {
	if state == downloadRunning && isBTDownloadKind(kind) && total == 0 {
		return "正在连接种子"
	}
	return downloadStateLabel(state)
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
			winW, _ := c.Size()
			stacked := winW > 0 && winW < 1080
			layout := ui.Row(c).FillWidth().Gap(14).AlignItems(ui.Start)
			if stacked {
				layout = layout.Wrap()
			}
			layout.Children(func() {
				leftCol := ui.Column(c).Gap(14)
				if stacked {
					leftCol = leftCol.Grow(1).MinWidth(460)
				} else {
					leftCol = leftCol.Grow(1).MinWidth(380)
				}
				leftCol.Children(func() {
					card := ui.Column(c).FillWidth().Padding(20).Gap(12).Radius(16)
					applyPane(card, p, p.surfaceMat)
					card.Children(func() {
						ui.Text(c, "下载地址 / 磁力链接 / 种子链接 / 网盘分享链接").FontSize(13).TextColor(p.textMuted)
						ui.TextInput(c, &a.download.input).Label("下载地址").
							Placeholder("https://…、.torrent 种子链接、magnet:?xt=… 或夸克/UC/阿里/百度/115/PikPak 分享链接").FillWidth().AutoFocus().Submitted()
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
							// 磁力 / 种子链接可以跳过“先加任务再等”，直接进内置 BT
							// 引擎边下边播；下载页自己的入口失败时只在页面提示，不乱弹窗。
							link := cleanUserURL(strings.TrimSpace(a.download.input))
							if isMagnetLink(link) || isTorrentURL(link) {
								if glassButton(c, "边下边播").Tooltip("不新建下载任务，直接用内置 BT 引擎边下边播").Clicked() {
									kind := downloadKindTorrent
									if isMagnetLink(link) {
										kind = downloadKindMagnet
									}
									a.playBTDownloadStream(kind, link, -1, strings.TrimSpace(a.download.title))
								}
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
							ui.Text(c, "剧集保存到 "+downloadRoot+`\<剧名>\，电影直接放 `+downloadRoot+`\；直链和 .m3u8 可暂停、继续。磁力链接由幕光匣内置 BT 引擎下载整部资源；夸克、UC、阿里云盘、百度网盘、115 网盘、PikPak 分享可解析后选择文件下载或在线播放。`).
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
						ui.Text(c, "识别到磁力链接、.torrent 种子链接或 PikPak 分享时会提示「边下边播 / 下载」；BT 边下边播开始后会在播放器里显示实时速度与画质建议。").
							FontSize(12).TextColor(p.textFaint)
					})

					pikCard := ui.Column(c).FillWidth().MaxWidth(860).Padding(18).Gap(10).Radius(16)
					applyPane(pikCard, p, p.surfaceMat)
					pikCard.Children(func() {
						ui.Row(c).FillWidth().Wrap().Gap(10).AlignItems(ui.Center).Justify(ui.SpaceBetween).Children(func() {
							ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
								ui.Text(c, "PikPak 分享助手").FontSize(14).Bold()
								ui.Text(c, "内置").FontSize(11).TextColor(p.accentText).Padding(3, 7).Radius(8).Background(p.accentSoft)
							})
							ui.Text(c, a.pikPakLoginSummary()).FontSize(11.5).TextColor(p.textMuted)
						})
						ui.Text(c, "粘贴 PikPak 分享链接即可扫描目录：匿名也能取视频直链；登录后可取 100 MB 以内非媒体文件。支持在线播放、交给幕光匣下载、复制直链、导出 URL / aria2 列表和推送 aria2。").FontSize(12).TextColor(p.textMuted)
						ui.Row(c).FillWidth().Wrap().Gap(10).AlignItems(ui.Center).Children(func() {
							if primaryButton(c, "打开 PikPak 分享助手").Clicked() {
								a.openPikPakAssistant("")
							}
							if a.panUI.creds.Has(pan.ProviderPikPak) {
								if glassButton(c, "退出 PikPak").Clicked() {
									a.logoutPanProvider(pan.ProviderPikPak)
								}
							} else if glassButton(c, "登录 PikPak").Clicked() {
								a.beginPanWebLogin(pan.ProviderPikPak, nil)
							}
						})
					})
				})
				a.downloadPanLoginPanel(c, p, stacked)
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

// panPickDialog lists the video files inside a multi-file cloud share so the
// user can download individual files, download all of them, or play one now.
func (a *app) panPickDialog(c *ui.Context) {
	if !a.download.panPick.Open {
		return
	}
	p := paletteFor(c)
	_, winH := c.Size()
	pick := &a.download.panPick
	keyedDialog(c, "dlg-pan-pick", &pick.Open, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(640).MaxWidth(640).MaxHeight(max(float32(320), winH-60)).Padding(24).Gap(12).Radius(26).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)
		ui.Text(c, pick.Ref.Provider.Label()+"分享文件（"+fmt.Sprintf("%d", len(pick.Files))+" 个视频）").FontSize(dialogTitleFontSize).Bold()
		target := "将保存到 " + downloadRoot + `\`
		if pick.Series {
			target = "剧集将保存到 " + filepath.Join(downloadRoot, pick.Folder) + `\`
		}
		dialogLead(c, "幕光匣直接解析并下载原文件，也可以在线播放。 "+target)
		ui.Scroll(c).FillWidth().MaxHeight(max(float32(140), winH-300)).Gap(8).ScrollbarStyle(appScrollbar).Children(func() {
			for idx := range pick.Files {
				file := pick.Files[idx]
				row := ui.Row(c).Key("pan-pick-"+string(file.Provider)+"-"+file.FileID+"-"+fmt.Sprintf("%d", idx)).FillWidth().Padding(10, 10).Gap(10).AlignItems(ui.Center).Radius(10)
				applyInnerSurface(row, p, 10)
				row.Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(c, file.Name).FontSize(13).Bold().SingleLine().Tooltip(file.Name)
						meta := file.Provider.Label()
						if file.Size > 0 {
							meta += " · " + humanBytes(file.Size)
						}
						ui.Text(c, meta).FontSize(11).TextColor(p.textFaint).SingleLine()
					})
					if glassButton(c, "在线播放").Clicked() {
						f := file
						pick.Open = false
						a.openPanShareFile(pick.Ref, &f)
					}
					if primaryButton(c, "下载").Padding(4, 10).FontSize(12).Clicked() {
						f := file
						pick.Open = false
						a.startCloudDownload(pick.Ref, f, pick.Folder, pick.Series)
					}
				})
			}
		})
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			if glassButton(c, "取消").Clicked() {
				pick.Open = false
			}
			ui.Box(c).Grow(1).PassThrough()
			if glassButton(c, "打开详情页").Tooltip("打开分享详情页，选择线路后在线播放").Clicked() {
				ref := pick.Ref
				pick.Open = false
				a.openPanShare(ref)
			}
			if primaryButton(c, "全部下载").Clicked() {
				ref, files, folder, series := pick.Ref, append([]pan.FileItem(nil), pick.Files...), pick.Folder, pick.Series
				pick.Open = false
				added := 0
				for _, f := range files {
					a.startCloudDownload(ref, f, folder, series)
					a.download.mu.Lock()
					if a.download.err == "" {
						added++
					}
					a.download.mu.Unlock()
				}
				a.download.mu.Lock()
				if added > 0 {
					a.download.err = ""
					a.download.notice = fmt.Sprintf("已加入 %d 个下载任务", added)
				}
				a.download.mu.Unlock()
			}
		})
	})
}

func (a *app) downloadRow(c *ui.Context, p appPalette, task *downloadTask) {
	a.download.mu.Lock()
	state, name, dir, kind, openDir, title, raw := task.State, task.Name, task.Dir, task.Kind, task.OpenDir, task.Title, task.URL
	done, total, failure, speed, eta := task.Done, task.Total, task.Err, task.Speed, task.ETA
	btFiles := append([]int(nil), task.BTFiles...)
	a.download.mu.Unlock()

	btStreamable := canStreamDownloadBT(kind, state)
	completedPlayable := canPlayCompletedDownload(state, kind, name, openDir)
	rowClickable := btStreamable || completedPlayable
	row := ui.Column(c).FillWidth().Padding(12, 14).Gap(8).Radius(12)
	if rowClickable {
		row.Cursor(ui.CursorPointer).Tooltip(func() string {
			if btStreamable {
				return "点击卡片直接边下边播，下载任务会继续"
			}
			return "点击卡片播放已下载好的视频"
		}())
	}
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
			ui.Column(c).AlignItems(ui.End).Gap(2).Shrink(0).Children(func() {
				ui.Text(c, downloadRowStateLabel(state, kind, total)).FontSize(12).TextColor(p.textMuted).SingleLine()
				if state == downloadRunning {
					if summary := downloadSpeedSummary(speed, eta); summary != "" {
						ui.Text(c, summary).FontSize(11).TextColor(p.accentText).SingleLine()
					}
				}
			})
			switch state {
			case downloadRunning, downloadQueued:
				if btStreamable {
					if glassButton(c, "边下边播").Tooltip("点击卡片或按钮，直接用内置 BT 引擎播放，下载任务继续").Clicked() {
						a.playDownloadTask(kind, state, title, name, dir, openDir, btFiles, raw)
					}
				}
				if glassButton(c, "暂停").Clicked() {
					a.pauseDownload(task)
				}
				if glassButton(c, "取消").Clicked() {
					a.cancelDownload(task)
				}
			case downloadPaused, downloadFailed:
				if btStreamable {
					if glassButton(c, "边下边播").Tooltip("点击卡片或按钮，直接用内置 BT 引擎播放").Clicked() {
						a.playDownloadTask(kind, state, title, name, dir, openDir, btFiles, raw)
					}
				}
				if glassButton(c, "继续").Clicked() {
					a.resumeDownload(task)
				}
				if glassButton(c, "取消").Clicked() {
					a.cancelDownload(task)
				}
			case downloadDone:
				if completedPlayable {
					if glassButton(c, "播放").Tooltip("播放已下载完成的视频").Clicked() {
						a.playDownloadTask(kind, state, title, name, dir, openDir, btFiles, raw)
					}
				}
				if glassButton(c, "打开目录").Clicked() {
					target := openDir
					if target == "" {
						target = dir
					}
					c.OpenURL("file:///" + strings.ReplaceAll(target, `\`, "/"))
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
		case kind == downloadKindHLS && total > 0:
			progress.Label(fmt.Sprintf("%d / %d 段", done, total))
		case total > 0:
			progress.Label(downloadSizeLabel(done, total))
		case isBTDownloadKind(kind) && state == downloadRunning:
			progress.Label("正在获取种子信息并连接做种节点…")
		}
	})
	if rowClickable && row.Clicked() {
		a.playDownloadTask(kind, state, title, name, dir, openDir, btFiles, raw)
	}
}

// canStreamDownloadBT 判断这个任务能不能从卡片直接切到内置 BT 引擎边下边播。
// 已取消的任务不再给入口；已完成的任务走本地文件播放。
func canStreamDownloadBT(kind, state string) bool {
	if !isBTDownloadKind(kind) {
		return false
	}
	switch state {
	case downloadQueued, downloadRunning, downloadPaused, downloadFailed:
		return true
	}
	return false
}

// canPlayCompletedDownload 判断已完成的任务卡片上是否显示「播放」按钮。
// BT 任务完成后目录结构可能是多层，点击时再去目录里找最大的视频文件。
func canPlayCompletedDownload(state, kind, name, openDir string) bool {
	if state != downloadDone {
		return false
	}
	if isBTDownloadKind(kind) {
		return true
	}
	return isBTPlayableName(name) || (openDir != "" && isBTPlayableName(openDir))
}

// playDownloadTask 是下载任务卡片的统一播放入口：BT 任务直接交给内置 BT
// 播放引擎边下边播（独立缓存，不影响下载页的进度继续走）；已完成的任务
// 优先播放已经落到本地的视频文件。
func (a *app) playDownloadTask(kind, state, title, name, dir, openDir string, btFiles []int, raw string) {
	if state == downloadDone {
		path := localDownloadVideoPath(dir, openDir, name)
		if path == "" {
			a.setNotice("这个任务的下载目录里没有找到可播放的视频文件")
			return
		}
		a.openLocalFile(path)
		return
	}
	if !canStreamDownloadBT(kind, state) {
		return
	}
	index := -1
	// 资源预览里只勾了一个文件时沿用这个选择；勾了多个或没勾就由 BT
	// 引擎挑最大的视频，并把其余视频挂成播单。
	if len(btFiles) == 1 {
		index = btFiles[0]
	}
	display := strings.TrimSpace(title)
	if display == "" {
		display = strings.TrimSpace(name)
	}
	a.playBTDownloadStream(kind, raw, index, display)
}

// localDownloadVideoPath 在下载任务落盘位置里找出可播放的视频：
// 直链 / 云盘 / 单文件种子看最终文件，BT 目录则找里面最大的视频文件。
func localDownloadVideoPath(dir, openDir, name string) string {
	isVideoFile := func(path string) bool {
		if path == "" || !isBTPlayableName(path) {
			return false
		}
		info, err := os.Stat(path)
		return err == nil && !info.IsDir()
	}
	for _, base := range []string{openDir, dir} {
		if base == "" || name == "" {
			continue
		}
		if candidate := filepath.Join(base, name); isVideoFile(candidate) {
			return candidate
		}
	}
	if openDir != "" && (openDir != dir || (name != "" && strings.EqualFold(filepath.Base(openDir), name))) {
		if path := largestVideoInDir(openDir); path != "" {
			return path
		}
	}
	if dir != "" && name != "" {
		if path := largestVideoInDir(filepath.Join(dir, name)); path != "" {
			return path
		}
	}
	return ""
}

// largestVideoInDir 返回目录（或单个文件）里最大的视频文件，跳过隐藏目录。
func largestVideoInDir(root string) string {
	if root == "" {
		return ""
	}
	info, err := os.Stat(root)
	if err != nil {
		return ""
	}
	if !info.IsDir() {
		if isBTPlayableName(root) {
			return root
		}
		return ""
	}
	var best string
	var bestSize int64 = -1
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		if !isBTPlayableName(d.Name()) {
			return nil
		}
		if info, err := d.Info(); err == nil && info.Size() > bestSize {
			best, bestSize = path, info.Size()
		}
		return nil
	})
	return best
}

// playBTDownloadStream 解析下载页里的磁力 / 种子并交给内置 BT 引擎边下边播。
// 失败只在当前页面状态条提示，不会把链接弹窗盖到下载页上。
func (a *app) playBTDownloadStream(kind, raw string, index int, displayName string) {
	raw = cleanUserURL(strings.TrimSpace(raw))
	if raw == "" {
		a.setNotice("这条任务没有可用的磁力链接或种子地址")
		return
	}
	if a.bt == nil {
		a.bt = &btStreamer{}
	}
	label := "解析种子资源"
	display := strings.TrimSpace(displayName)
	if kind == downloadKindMagnet {
		label = "解析磁力资源"
		if display == "" {
			display = magnetDisplayName(raw)
		}
	} else if display == "" {
		display = torrentDisplayName(raw)
	}
	if display == "" {
		display = "边下边播"
	}
	a.run(jobMagnetPlay, label, func(ctx context.Context) (jobResult, error) {
		var (
			res btOpenResult
			err error
		)
		if kind == downloadKindMagnet {
			res, err = a.bt.openAt(ctx, raw, index)
		} else {
			res, err = a.bt.openTorrentAt(ctx, raw, index)
		}
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			a.linkOpen, a.linkErr = false, ""
			if !a.startBTPlayback(res, raw, "边下边播", display) {
				a.setNotice("边下边播失败：播放器没有打开这个视频")
			}
		}}, nil
	}, func(err error) {
		a.setNotice(jobError("边下边播", err))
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
