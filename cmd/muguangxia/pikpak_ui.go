package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"zhangping/internal/pan"
)

const (
	pikPakPageSize     = 80
	pikPakPageMore     = 160
	pikPakBatchLinkCap = 300
	pikPakAriaTaskCap  = 60
)

type pikPakCrumb struct {
	ID   string
	Name string
}

type pikPakAriaConfig struct {
	URL    string
	Secret string
	Proxy  string
	Dir    string
}

type pikPakPrefs struct {
	PreferTranscoding bool   `json:"prefer_transcoding"`
	OnlyVideo         bool   `json:"only_video"`
	Filter            string `json:"filter"`
	Aria2URL          string `json:"aria2_url"`
	Aria2Secret       string `json:"aria2_secret,omitempty"`
	Aria2Proxy        string `json:"aria2_proxy,omitempty"`
	Aria2Dir          string `json:"aria2_dir,omitempty"`
}

type pikPakAriaTask struct {
	GID    string `json:"gid"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Total  int64  `json:"total,omitempty"`
	Done   int64  `json:"done,omitempty"`
	Speed  int64  `json:"speed,omitempty"`
	Err    string `json:"err,omitempty"`
}

type pikPakUIState struct {
	open bool

	input             string
	filter            string
	onlyVideo         bool
	preferTranscoding bool
	prefsLoaded       bool

	session       *pan.PikPakSession
	ref           pan.ShareRef
	title         string
	loggedIn      bool
	profile       string
	crumbs        []pikPakCrumb
	entries       []pan.PikPakEntry
	results       []pan.PikPakEntry
	recursiveView bool
	displayLimit  int
	busyID        string
	status        string
	err           string

	showAria2       bool
	aria2URL        string
	aria2Secret     string
	aria2Proxy      string
	aria2Dir        string
	aria2Pushing    bool
	aria2Notice     string
	aria2Err        string
	aria2Polling    bool
	aria2PollGen    int
	aria2PollCancel context.CancelFunc
	aria2Mu         sync.Mutex
	aria2Tasks      []pikPakAriaTask

	// Test hooks and export feedback.
	lastDirectLink    string
	lastExportName    string
	lastExportContent string
}

// firstNonEmpty returns the first non-blank string in values.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// pikPakLoginSummary is shown on the download page card and inside the
// assistant dialog. It reflects only local credential presence, never token text.
func (a *app) pikPakLoginSummary() string {
	if a.panUI.creds.Has(pan.ProviderPikPak) {
		return "已登录 PikPak · 可下 100 MB 内非媒体文件"
	}
	return "匿名模式 · 视频/音频/图片直链可用"
}

func pikPakModeLabel(loggedIn bool) string {
	if loggedIn {
		return "已登录 · 非媒体文件支持小于 100 MB"
	}
	return "匿名模式 · 媒体文件直链可直接获取"
}

func (a *app) pikPakPrefsPath() string {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil || strings.TrimSpace(dir) == "" {
		return ""
	}
	return filepath.Join(dir, "pikpak_assistant.json")
}

func defaultPikPakPrefs() pikPakPrefs {
	return pikPakPrefs{Aria2URL: "http://127.0.0.1:6800/jsonrpc"}
}

func (a *app) loadPikPakPrefs() {
	if a.pikPak.prefsLoaded {
		return
	}
	a.pikPak.prefsLoaded = true
	prefs := defaultPikPakPrefs()
	if path := a.pikPakPrefsPath(); path != "" {
		if raw, err := os.ReadFile(path); err == nil && len(raw) > 0 {
			var loaded pikPakPrefs
			if json.Unmarshal(raw, &loaded) == nil {
				prefs = loaded
				if strings.TrimSpace(prefs.Aria2URL) == "" {
					prefs.Aria2URL = defaultPikPakPrefs().Aria2URL
				}
			}
		}
	}
	a.pikPak.preferTranscoding = prefs.PreferTranscoding
	a.pikPak.onlyVideo = prefs.OnlyVideo
	a.pikPak.filter = prefs.Filter
	a.pikPak.aria2URL = prefs.Aria2URL
	a.pikPak.aria2Secret = prefs.Aria2Secret
	a.pikPak.aria2Proxy = prefs.Aria2Proxy
	a.pikPak.aria2Dir = prefs.Aria2Dir
	if a.pikPak.displayLimit <= 0 {
		a.pikPak.displayLimit = pikPakPageSize
	}
}

func (a *app) savePikPakPrefs() {
	if !a.persist {
		return
	}
	path := a.pikPakPrefsPath()
	if path == "" {
		return
	}
	prefs := pikPakPrefs{
		PreferTranscoding: a.pikPak.preferTranscoding,
		OnlyVideo:         a.pikPak.onlyVideo,
		Filter:            strings.TrimSpace(a.pikPak.filter),
		Aria2URL:          strings.TrimSpace(a.pikPak.aria2URL),
		Aria2Secret:       strings.TrimSpace(a.pikPak.aria2Secret),
		Aria2Proxy:        strings.TrimSpace(a.pikPak.aria2Proxy),
		Aria2Dir:          strings.TrimSpace(a.pikPak.aria2Dir),
	}
	raw, err := json.MarshalIndent(prefs, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	// RPC secrets stay local with owner-only permissions.
	_ = os.WriteFile(path, raw, 0o600)
}

func (a *app) openPikPakAssistant(prefill string) {
	a.loadPikPakPrefs()
	a.pikPak.open = true
	a.pikPak.err = ""
	a.pikPak.status = ""
	if strings.TrimSpace(prefill) != "" {
		a.pikPak.input = strings.TrimSpace(prefill)
		a.pikPakOpenShare()
	}
}

func (a *app) closePikPakAssistant() {
	a.pikPak.open = false
	// aria2 task polling is lightweight and stays alive while downloads are
	// active, so reopening the assistant shows up-to-date progress.
	a.savePikPakPrefs()
}

func (a *app) pikPakLogin() {
	a.pikPak.err = ""
	a.pikPak.status = "登录成功后会自动刷新当前分享…"
	a.beginPanWebLogin(pan.ProviderPikPak, func() {
		if strings.TrimSpace(a.pikPak.input) != "" {
			a.pikPakOpenShare()
		}
	})
}

func (a *app) pikPakOpenShare() {
	raw := strings.TrimSpace(a.pikPak.input)
	if raw == "" {
		a.pikPak.err = "请先粘贴 PikPak 分享链接（也可以连同提取码一起粘贴）"
		return
	}
	ref, err := cloudShareRef(raw)
	if err != nil {
		a.pikPak.err = err.Error()
		return
	}
	if ref.Provider != pan.ProviderPikPak {
		a.pikPak.err = "当前解析的是" + ref.Provider.Label() + "链接；这里用于解析 PikPak 分享链接"
		return
	}
	a.pikPak.err = ""
	a.pikPak.status = "正在连接 PikPak 分享…"
	a.run(jobPikPak, "读取 PikPak 分享", func(ctx context.Context) (jobResult, error) {
		cctx, cancel := context.WithTimeout(ctx, 75*time.Second)
		defer cancel()
		session, err := pan.OpenPikPakShare(cctx, ref)
		if err != nil {
			return jobResult{}, err
		}
		entries, err := session.ListFolder(cctx, "")
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if a.closed {
				return
			}
			a.pikPak.session = session
			a.pikPak.ref = ref
			a.pikPak.title = session.Title()
			a.pikPak.loggedIn = session.LoggedIn()
			a.pikPak.profile = session.ProfileName()
			a.pikPak.crumbs = []pikPakCrumb{{ID: "", Name: "根目录"}}
			a.pikPak.entries = entries
			a.pikPak.results = nil
			a.pikPak.recursiveView = false
			a.pikPak.displayLimit = pikPakPageSize
			a.pikPak.status = fmt.Sprintf("已读取 %d 个条目 · %s", len(entries), pikPakModeLabel(session.LoggedIn()))
			a.pikPak.err = ""
		}}, nil
	}, func(err error) {
		a.pikPak.status = ""
		a.pikPak.err = err.Error()
	})
}

func (a *app) pikPakListAt(parentID string, crumbs []pikPakCrumb) {
	session := a.pikPak.session
	if session == nil {
		a.pikPak.err = "请先解析 PikPak 分享链接"
		return
	}
	if a.running(jobPikPak) {
		return
	}
	a.pikPak.err = ""
	a.pikPak.status = "正在读取目录…"
	nextCrumbs := append([]pikPakCrumb(nil), crumbs...)
	a.run(jobPikPak, "读取 PikPak 目录", func(ctx context.Context) (jobResult, error) {
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		entries, err := session.ListFolder(cctx, parentID)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if a.closed || a.pikPak.session != session {
				return
			}
			if relDir := pikPakCrumbRelDir(nextCrumbs); relDir != "" {
				for i := range entries {
					if entries[i].RelDir == "" && !entries[i].IsFolder {
						entries[i].RelDir = relDir
					}
				}
			}
			a.pikPak.crumbs = nextCrumbs
			a.pikPak.entries = entries
			a.pikPak.results = nil
			a.pikPak.recursiveView = false
			a.pikPak.displayLimit = pikPakPageSize
			a.pikPak.status = fmt.Sprintf("当前目录：%d 个条目", len(entries))
			a.pikPak.err = ""
		}}, nil
	}, func(err error) {
		a.pikPak.status = ""
		a.pikPak.err = err.Error()
	})
}

func (a *app) pikPakEnterFolder(entry pan.PikPakEntry) {
	if !entry.IsFolder {
		return
	}
	if a.pikPak.session == nil {
		return
	}
	base := a.pikPak.crumbs
	if len(base) == 0 {
		base = []pikPakCrumb{{ID: "", Name: "根目录"}}
	}
	next := append(append([]pikPakCrumb(nil), base...), pikPakCrumb{ID: entry.FileID, Name: entry.Name})
	a.pikPakListAt(entry.FileID, next)
}

func (a *app) pikPakGoCrumb(idx int) {
	if a.pikPak.session == nil {
		return
	}
	if len(a.pikPak.crumbs) == 0 {
		a.pikPak.crumbs = []pikPakCrumb{{ID: "", Name: "根目录"}}
	}
	if idx < 0 || idx >= len(a.pikPak.crumbs) {
		return
	}
	crumbs := append([]pikPakCrumb(nil), a.pikPak.crumbs[:idx+1]...)
	a.pikPakListAt(crumbs[len(crumbs)-1].ID, crumbs)
}

func (a *app) pikPakScanAll() {
	session := a.pikPak.session
	if session == nil {
		a.pikPak.err = "请先解析 PikPak 分享链接"
		return
	}
	if a.running(jobPikPak) {
		return
	}
	a.pikPak.err = ""
	a.pikPak.status = "正在递归扫描全部分享（后续可随时筛选扩展名）…"
	dispatch := a.dispatch
	a.run(jobPikPak, "扫描 PikPak 全部分享", func(ctx context.Context) (jobResult, error) {
		cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		lastReport := time.Time{}
		entries, err := session.Scan(cctx, true, func(dirs, pending, files int) {
			now := time.Now()
			if now.Sub(lastReport) < 350*time.Millisecond {
				return
			}
			lastReport = now
			msg := fmt.Sprintf("正在扫描：已完成 %d 个文件夹，待读取 %d 个，发现 %d 个文件", dirs, pending, files)
			if dispatch != nil {
				dispatch(func() {
					if a.closed || !a.pikPak.open {
						return
					}
					a.pikPak.status = msg
				})
			}
		})
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if a.closed || a.pikPak.session != session {
				return
			}
			a.pikPak.results = entries
			a.pikPak.recursiveView = true
			a.pikPak.displayLimit = pikPakPageSize
			files, videos := pikPakCountEntries(entries)
			a.pikPak.status = fmt.Sprintf("递归扫描完成：%d 个文件（%d 个视频）", files, videos)
			a.pikPak.err = ""
		}}, nil
	}, func(err error) {
		a.pikPak.status = ""
		a.pikPak.err = err.Error()
	})
}

func pikPakCountEntries(entries []pan.PikPakEntry) (files, videos int) {
	for _, e := range entries {
		if e.IsFolder {
			continue
		}
		files++
		if e.IsVideo {
			videos++
		}
	}
	return
}

// parsePikPakExtFilter parses "mp4, mkv .avi；zip" into a lowercase extension set.
func parsePikPakExtFilter(raw string) map[string]bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	out := map[string]bool{}
	for _, token := range strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', '，', ';', '；', ' ', '\t', '\n', '|':
			return true
		}
		return false
	}) {
		token = strings.ToLower(strings.TrimSpace(token))
		token = strings.TrimLeft(token, ".*")
		if token == "" {
			continue
		}
		out[token] = true
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func pikPakEntryExt(e pan.PikPakEntry) string {
	ext := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(e.Extension), "."))
	if ext != "" {
		return ext
	}
	name := strings.TrimSpace(e.Name)
	if i := strings.LastIndex(name, "."); i >= 0 && i < len(name)-1 {
		return strings.ToLower(name[i+1:])
	}
	return ""
}

func (a *app) pikPakFilterSource() []pan.PikPakEntry {
	if a.pikPak.recursiveView {
		return a.pikPak.results
	}
	return a.pikPak.entries
}

// pikPakFilteredFiles returns non-folder entries matching the extension filter
// and optional "video only" switch. Blocked entries are kept for display;
// batch/link operations use pikPakActionable to skip them cleanly.
func (a *app) pikPakFilteredFiles() []pan.PikPakEntry {
	source := a.pikPakFilterSource()
	exts := parsePikPakExtFilter(a.pikPak.filter)
	out := make([]pan.PikPakEntry, 0, len(source))
	for _, e := range source {
		if e.IsFolder {
			continue
		}
		if a.pikPak.onlyVideo && !e.IsVideo {
			continue
		}
		if len(exts) > 0 && !exts[pikPakEntryExt(e)] {
			continue
		}
		out = append(out, e)
	}
	return out
}

// pikPakVisibleEntries is the display list: folders remain in normal folder
// browsing unless a filter is active or results are from a recursive scan.
func (a *app) pikPakVisibleEntries() []pan.PikPakEntry {
	source := a.pikPakFilterSource()
	exts := parsePikPakExtFilter(a.pikPak.filter)
	showFolders := !a.pikPak.recursiveView && len(exts) == 0 && !a.pikPak.onlyVideo
	out := make([]pan.PikPakEntry, 0, len(source))
	for _, e := range source {
		if e.IsFolder {
			if showFolders {
				out = append(out, e)
			}
			continue
		}
		if a.pikPak.onlyVideo && !e.IsVideo {
			continue
		}
		if len(exts) > 0 && !exts[pikPakEntryExt(e)] {
			continue
		}
		out = append(out, e)
	}
	return out
}

func pikPakEntryKindLabel(e pan.PikPakEntry) string {
	if e.IsFolder {
		return "目录"
	}
	if e.IsVideo {
		return "视频"
	}
	if e.IsMedia {
		return "媒体"
	}
	return "文件"
}

func pikPakShortBlockLabel(e pan.PikPakEntry, loggedIn bool) string {
	if e.IsFolder {
		return ""
	}
	if !e.IsMedia && (e.Restricted || e.Size >= 100*1024*1024) {
		return "非媒体 ≥ 100 MB 不支持"
	}
	if !e.IsMedia && !loggedIn {
		return "非媒体需登录 PikPak"
	}
	return ""
}

func pikPakEntryBlockReason(e pan.PikPakEntry, loggedIn bool) string {
	if e.IsFolder {
		return "文件夹不能直接获取直链"
	}
	if !e.IsMedia && (e.Restricted || e.Size >= 100*1024*1024) {
		return "非媒体文件仅支持小于 100 MB（当前 " + humanBytes(e.Size) + "）"
	}
	if !e.IsMedia && !loggedIn {
		return "非媒体文件需要先登录 PikPak；匿名模式只能获取视频、音频和图片直链"
	}
	return ""
}

func (a *app) pikPakActionableFiles() (ok []pan.PikPakEntry, skipped int) {
	files := a.pikPakFilteredFiles()
	loggedIn := a.pikPak.session != nil && a.pikPak.session.LoggedIn()
	for _, e := range files {
		if pikPakEntryBlockReason(e, loggedIn) != "" {
			skipped++
			continue
		}
		ok = append(ok, e)
	}
	return ok, skipped
}

// pikPakCrumbRelDir converts a breadcrumb trail under the share root into the
// relative folder path used to preserve directory structure on download.
func pikPakCrumbRelDir(crumbs []pikPakCrumb) string {
	if len(crumbs) <= 1 {
		return ""
	}
	parts := make([]string, 0, len(crumbs)-1)
	for i, cr := range crumbs {
		if i == 0 && cr.ID == "" {
			continue
		}
		if name := strings.TrimSpace(cr.Name); name != "" {
			parts = append(parts, name)
		}
	}
	return strings.Join(parts, "/")
}

func (a *app) pikPakCurrentParentID() string {
	if len(a.pikPak.crumbs) > 0 {
		return a.pikPak.crumbs[len(a.pikPak.crumbs)-1].ID
	}
	return ""
}

func formatPikPakExpire(ts int64) string {
	if ts <= 0 {
		return "有效期以接口返回为准"
	}
	t := time.Unix(ts, 0)
	now := time.Now()
	if !t.After(now) {
		return "已过期，请重新获取"
	}
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return "有效期至今天 " + t.Format("15:04")
	}
	return "有效期至 " + t.Format("01-02 15:04")
}

func pikPakEntrySummary(e pan.PikPakEntry) string {
	if e.IsFolder {
		return "文件夹"
	}
	parts := []string{}
	if e.Size > 0 {
		parts = append(parts, humanBytes(e.Size))
	} else {
		parts = append(parts, "大小未知")
	}
	if ext := pikPakEntryExt(e); ext != "" {
		parts = append(parts, strings.ToUpper(ext))
	}
	if rel := strings.Trim(e.RelDir, "/"); rel != "" {
		parts = append(parts, "/"+rel)
	}
	return strings.Join(parts, " · ")
}

func pikPakStatusLabel(status string) string {
	switch status {
	case "active":
		return "下载中"
	case "waiting":
		return "等待中"
	case "paused":
		return "已暂停"
	case "complete":
		return "已完成"
	case "error":
		return "失败"
	case "removed":
		return "已移除"
	default:
		return firstNonEmpty(status, "等待中")
	}
}

func pikPakAriaProgressText(t pikPakAriaTask) string {
	status := pikPakStatusLabel(t.Status)
	if t.Status == "complete" {
		return status
	}
	if t.Status == "error" {
		if msg := strings.TrimSpace(t.Err); msg != "" {
			return status + "：" + msg
		}
		return status
	}
	if t.Total > 0 {
		text := fmt.Sprintf("%s · %s / %s", status, humanBytes(t.Done), humanBytes(t.Total))
		if t.Speed > 0 {
			text += " · " + humanBytes(t.Speed) + "/s"
		}
		return text
	}
	if t.Status == "active" {
		return status
	}
	return status
}

func (a *app) pikPakSaveTextFile(defaultName, content string) (string, error) {
	if pick := a.pikPakSaveFile; pick != nil {
		return pick(defaultName, content)
	}
	if !a.windowReady || a.window == nil {
		return "", errors.New("当前环境无法打开保存对话框")
	}
	path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
		Parent:            a.window,
		Title:             "导出 PikPak 直链列表",
		DefaultPath:       defaultName,
		CreateDirectories: true,
		Filters:           []mygo.FileFilter{{Name: "文本文件", Extensions: []string{"txt"}}},
	})
	if err != nil {
		return "", err
	}
	path = strings.TrimSpace(path)
	if path == "" {
		return "", nil
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func pikPakDefaultExportName(title, kind string) string {
	base := sanitizeDownloadName(strings.TrimSpace(title))
	base = strings.Trim(base, " ._-")
	if runes := []rune(base); len(runes) > 36 {
		base = string(runes[:36])
	}
	if base == "" {
		base = "pikpak"
	}
	return fmt.Sprintf("pikpak-%s-%s.txt", base, kind)
}

func uniquePikPakOutName(name string, used map[string]int) string {
	base := strings.TrimSpace(strings.ReplaceAll(name, `\`, "/"))
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	base = sanitizeDownloadName(base)
	base = strings.Trim(base, " .")
	if base == "" {
		base = "pikpak-file"
	}
	key := strings.ToLower(base)
	used[key]++
	if used[key] == 1 {
		return base
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	return fmt.Sprintf("%s (%d)%s", stem, used[key], ext)
}

func pikPakAriaListContent(title string, items []pikPakResolvedItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 幕光匣 PikPak 导出（%s）\n# 用法：aria2c -i 本文件；直链由 PikPak 临时签发，过期后请重新导出。\n", strings.TrimSpace(title))
	headers := pan.PikPakCDNHeaders()
	used := map[string]int{}
	for _, it := range items {
		out := uniquePikPakOutName(it.Entry.Name, used)
		b.WriteString(it.Link.URL)
		b.WriteString("\n")
		b.WriteString("  out=" + out + "\n")
		b.WriteString("  header=User-Agent: " + headers["User-Agent"] + "\n")
		b.WriteString("  header=Referer: " + headers["Referer"] + "\n")
		b.WriteString("  continue=true\n")
		b.WriteString("  max-connection-per-server=16\n")
		b.WriteString("  split=16\n")
		b.WriteString("  min-split-size=1M\n")
	}
	return b.String()
}

type pikPakResolvedItem struct {
	Entry pan.PikPakEntry
	Link  pan.PikPakLink
}

// pikPakCopyLink resolves one entry's direct link and places it on clipboard.
func (a *app) pikPakCopyLink(entry pan.PikPakEntry) {
	session := a.pikPak.session
	if session == nil {
		return
	}
	if reason := pikPakEntryBlockReason(entry, session.LoggedIn()); reason != "" {
		a.pikPak.err = reason
		return
	}
	if a.running(jobPikPakAction) {
		return
	}
	prefer := a.pikPak.preferTranscoding
	a.pikPak.err = ""
	a.pikPak.busyID = entry.FileID
	a.pikPak.status = "正在获取「" + entry.Name + "」的直链…"
	a.run(jobPikPakAction, "获取 PikPak 直链", func(ctx context.Context) (jobResult, error) {
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		link, err := session.ResolveDirectLink(cctx, entry, prefer)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			a.pikPak.busyID = ""
			a.pikPak.lastDirectLink = link.URL
			mygo.Clipboard.WriteText(link.URL)
			a.pikPak.status = fmt.Sprintf("已复制直链（%s，%s）", link.Label, formatPikPakExpire(link.ExpireAt))
			a.pikPak.err = ""
		}}, nil
	}, func(err error) {
		a.pikPak.busyID = ""
		a.pikPak.status = ""
		a.pikPak.err = err.Error()
	})
}

// pikPakPlayEntry resolves the preferred link and hands it to 幕光匣's own
// player, mirroring "在线播放" in the browser helper without opening a browser.
func (a *app) pikPakPlayEntry(entry pan.PikPakEntry) {
	session := a.pikPak.session
	if session == nil {
		return
	}
	if !entry.IsVideo {
		a.pikPak.err = "只有视频文件可以在线播放；音频、图片和其他文件可下载或复制直链"
		return
	}
	if a.running(jobPikPakAction) {
		return
	}
	prefer := a.pikPak.preferTranscoding
	a.pikPak.err = ""
	a.pikPak.busyID = entry.FileID
	a.pikPak.status = "正在解析「" + entry.Name + "」的播放地址…"
	a.run(jobPikPakAction, "解析 PikPak 播放地址", func(ctx context.Context) (jobResult, error) {
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		link, err := session.ResolveDirectLink(cctx, entry, prefer)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			a.pikPak.busyID = ""
			headers := pan.PikPakCDNHeaders()
			a.closePikPakAssistant()
			if !a.playDirectURL(link.URL, headers) {
				msg := firstNonEmpty(a.status, "播放器无法打开这个地址")
				a.clearStatus()
				a.pikPak.open = true
				a.pikPak.err = "在线播放失败：" + msg
				return
			}
			a.status = "正在播放 PikPak：" + entry.Name + "（" + link.Label + "）"
		}}, nil
	}, func(err error) {
		a.pikPak.busyID = ""
		a.pikPak.status = ""
		a.pikPak.err = err.Error()
	})
}

// pikPakDownloadEntry adds one entry to the built-in download manager. Folder
// paths are preserved under <downloadRoot>/<share title>/<relative dir>.
func (a *app) pikPakDownloadEntry(entry pan.PikPakEntry) {
	session := a.pikPak.session
	if session == nil {
		return
	}
	if reason := pikPakEntryBlockReason(entry, session.LoggedIn()); reason != "" {
		a.pikPak.err = reason
		return
	}
	ref := a.pikPak.ref
	a.startCloudDownload(ref, pan.PikPakFileItem(ref, entry), a.pikPak.title, true)
	a.download.mu.Lock()
	errMsg := a.download.err
	a.download.mu.Unlock()
	if errMsg != "" {
		a.pikPak.err = errMsg
		return
	}
	a.pikPak.err = ""
	a.pikPak.status = "已加入幕光匣下载：" + entry.Name + "（到下载页查看进度）"
}

func (a *app) pikPakDownloadAll() {
	session := a.pikPak.session
	if session == nil {
		return
	}
	files, _ := a.pikPakActionableFiles()
	if len(files) == 0 {
		a.pikPak.err = "当前列表没有可直接下载的文件；非媒体文件需要登录 PikPak 且小于 100 MB"
		return
	}
	ref := a.pikPak.ref
	added := 0
	var firstErr string
	for _, e := range files {
		a.startCloudDownload(ref, pan.PikPakFileItem(ref, e), a.pikPak.title, true)
		a.download.mu.Lock()
		if a.download.err != "" {
			if firstErr == "" {
				firstErr = a.download.err
			}
		} else {
			added++
		}
		a.download.mu.Unlock()
	}
	a.pikPak.status = fmt.Sprintf("已加入 %d 个下载任务到下载页（保存在 %s）", added, downloadRoot)
	if added == 0 && firstErr != "" {
		a.pikPak.err = firstErr
	} else {
		a.pikPak.err = ""
	}
}

// pikPakBatchLinks resolves direct links for all actionable filtered files and
// either copies them, exports a plain URL list, or exports an aria2 input file.
// mode is "copy", "url" or "aria2".
func (a *app) pikPakBatchLinks(mode string) {
	session := a.pikPak.session
	if session == nil {
		return
	}
	files, skipped := a.pikPakActionableFiles()
	if len(files) == 0 {
		a.pikPak.err = "当前筛选条件下没有可获取直链的文件；非媒体文件需要登录 PikPak 且小于 100 MB"
		return
	}
	if len(files) > pikPakBatchLinkCap {
		a.pikPak.err = fmt.Sprintf("当前筛选出 %d 个文件，一次最多处理 %d 个；请用扩展名筛选缩小范围", len(files), pikPakBatchLinkCap)
		return
	}
	if len(a.pikPakFilteredFiles()) > pikPakBatchLinkCap {
		a.pikPak.err = fmt.Sprintf("当前列表超过 %d 个文件，请先用扩展名筛选缩小范围", pikPakBatchLinkCap)
		return
	}
	if a.running(jobPikPakAction) || a.running(jobPikPakAria2) {
		return
	}
	label := map[string]string{"copy": "复制 PikPak 直链", "url": "导出 PikPak URL 列表", "aria2": "导出 PikPak aria2 列表"}[mode]
	if label == "" {
		return
	}
	prefer := a.pikPak.preferTranscoding
	title := a.pikPak.title
	dispatch := a.dispatch
	a.pikPak.err = ""
	a.pikPak.status = fmt.Sprintf("正在获取直链（0 / %d）…", len(files))
	a.run(jobPikPakAction, label, func(ctx context.Context) (jobResult, error) {
		cctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
		defer cancel()
		resolved := make([]pikPakResolvedItem, 0, len(files))
		failures := 0
		firstFailure := ""
		lastReport := time.Time{}
		for i, e := range files {
			if err := cctx.Err(); err != nil {
				return jobResult{}, err
			}
			if time.Since(lastReport) >= 350*time.Millisecond && dispatch != nil {
				lastReport = time.Now()
				msg := fmt.Sprintf("正在获取直链（%d / %d）：%s", i, len(files), e.Name)
				dispatch(func() {
					if !a.closed && a.pikPak.open {
						a.pikPak.status = msg
					}
				})
			}
			oneCtx, oneCancel := context.WithTimeout(cctx, 60*time.Second)
			link, err := session.ResolveDirectLink(oneCtx, e, prefer)
			oneCancel()
			if err != nil {
				failures++
				if firstFailure == "" {
					firstFailure = e.Name + "：" + err.Error()
				}
				continue
			}
			resolved = append(resolved, pikPakResolvedItem{Entry: e, Link: link})
			if err := sleepCtx(cctx, 180*time.Millisecond); err != nil {
				return jobResult{}, err
			}
		}
		if len(resolved) == 0 {
			return jobResult{}, fmt.Errorf("没有取到可用直链：%s", firstNonEmpty(firstFailure, "请稍后重试"))
		}
		var content, defaultName string
		switch mode {
		case "copy":
			lines := make([]string, 0, len(resolved))
			for _, it := range resolved {
				lines = append(lines, it.Link.URL)
			}
			content = strings.Join(lines, "\n") + "\n"
		case "url":
			lines := make([]string, 0, len(resolved))
			for _, it := range resolved {
				lines = append(lines, it.Link.URL)
			}
			content = strings.Join(lines, "\n") + "\n"
			defaultName = pikPakDefaultExportName(title, "urls")
		case "aria2":
			content = pikPakAriaListContent(title, resolved)
			defaultName = pikPakDefaultExportName(title, "aria2")
		}
		return jobResult{apply: func() {
			summary := fmt.Sprintf("%d 个文件", len(resolved))
			if failures > 0 {
				summary += fmt.Sprintf("，%d 个获取失败", failures)
			}
			if skipped > 0 {
				summary += fmt.Sprintf("，跳过 %d 个受限文件", skipped)
			}
			switch mode {
			case "copy":
				mygo.Clipboard.WriteText(content)
				a.pikPak.lastExportName = ""
				a.pikPak.lastExportContent = content
				a.pikPak.status = "已复制 " + summary + " 的直链到剪贴板"
				a.pikPak.err = ""
			case "url", "aria2":
				path, err := a.pikPakSaveTextFile(defaultName, content)
				if err != nil {
					a.pikPak.status = ""
					a.pikPak.err = "导出失败：" + err.Error()
					return
				}
				if path == "" {
					a.pikPak.status = "已取消导出"
					return
				}
				a.pikPak.lastExportName = path
				a.pikPak.lastExportContent = content
				a.pikPak.status = "已导出 " + summary + " 到 " + path
				a.pikPak.err = ""
			}
		}}, nil
	}, func(err error) {
		a.pikPak.status = ""
		a.pikPak.err = err.Error()
	})
}

// sleepCtx waits for d or returns early when ctx is canceled.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (a *app) pikPakAria2ConfigSnapshot() pikPakAriaConfig {
	return pikPakAriaConfig{
		URL:    strings.TrimSpace(a.pikPak.aria2URL),
		Secret: strings.TrimSpace(a.pikPak.aria2Secret),
		Proxy:  strings.TrimSpace(a.pikPak.aria2Proxy),
		Dir:    strings.TrimSpace(a.pikPak.aria2Dir),
	}
}
