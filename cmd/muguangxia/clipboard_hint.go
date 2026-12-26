package main

import (
	"net/url"
	"path"
	"strings"

	"github.com/egoist/mygo"
	"zhangping/internal/pan"
)

// 剪贴板里的东西五花八门，但不是每种都能放。这里只认四类真正能用的：
// 磁力（能下载）、网盘分享（能打开播放）、直播/视频直链（能直接播）、
// 普通网页（只能提示，不给动作）。识别在复制的一瞬间完成，用一条
// 带动作按钮的提示条反馈，不自动播放、不自动下载——剪贴板是常驻的，
// 自动动手比不动手更烦人。

type clipboardKind string

const (
	clipMagnet  clipboardKind = "magnet"
	clipTorrent clipboardKind = "torrent"
	clipEd2k    clipboardKind = "ed2k"
	clipPan     clipboardKind = "pan"
	clipStream  clipboardKind = "stream"
	clipVideo   clipboardKind = "video"
	clipPage    clipboardKind = "page"
)

type clipboardHint struct {
	Kind clipboardKind
	Raw  string
	// Title 是磁力任务名，取自 dn 参数；其他类型为空。
	Title string
	// Note 是给用户看的一行字，形如「剪贴板：磁力链接 · 庆余年.mkv」。
	Note string
}

var clipboardStreamExts = map[string]bool{
	".m3u8": true, ".m3u": true, ".flv": true, ".ts": true, ".rtmp": true,
}

var clipboardVideoExts = map[string]bool{
	".mp4": true, ".mkv": true, ".mov": true, ".avi": true, ".webm": true,
	".rmvb": true, ".wmv": true, ".m4v": true,
}

// clipboardHintFor 判断一段剪贴板文本能不能被幕光匣直接用上。
func clipboardHintFor(raw string) (clipboardHint, bool) {
	text := strings.TrimSpace(raw)
	if text == "" || len(text) > 2048 || strings.Count(text, "\n") > 4 {
		return clipboardHint{}, false
	}
	lower := strings.ToLower(text)
	switch {
	case strings.HasPrefix(lower, "magnet:?"):
		title := magnetDisplayName(text)
		note := "剪贴板：磁力链接"
		if title != "" {
			note += " · " + clipTitle(title)
		}
		return clipboardHint{Kind: clipMagnet, Raw: text, Title: title, Note: note}, true
	case isTorrentURL(text):
		title := torrentDisplayName(text)
		note := "剪贴板：种子链接"
		if title != "" {
			note += " · " + clipTitle(title)
		}
		return clipboardHint{Kind: clipTorrent, Raw: text, Title: title, Note: note}, true
	case strings.HasPrefix(lower, "ed2k://"):
		return clipboardHint{Kind: clipEd2k, Raw: text, Note: "剪贴板：电驴链接 · 暂不支持直接下载"}, true
	}
	if ref, ok := pan.ParseShareURL(text); ok {
		note := "剪贴板：网盘分享 · 可打开播放或下载"
		if ref.Provider == pan.ProviderPikPak {
			note = "剪贴板：PikPak 分享 · 可在线播放或下载"
		}
		return clipboardHint{Kind: clipPan, Raw: text, Note: note}, true
	}
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return clipboardHint{}, false
	}
	u, err := url.Parse(text)
	if err != nil || u.Host == "" || len(text) > 1024 {
		return clipboardHint{}, false
	}
	switch ext := strings.ToLower(path.Ext(u.Path)); {
	case clipboardStreamExts[ext]:
		return clipboardHint{Kind: clipStream, Raw: text, Note: "剪贴板：直播/流地址 · 可直接播放"}, true
	case clipboardVideoExts[ext]:
		return clipboardHint{Kind: clipVideo, Raw: text, Note: "剪贴板：视频直链 · 可直接播放"}, true
	}
	return clipboardHint{Kind: clipPage, Raw: text, Note: "剪贴板：网页链接 · 可在「网站」页打开"}, true
}

// magnetDisplayName 取 magnet 的 dn 参数做任务名。
func magnetDisplayName(raw string) string {
	_, query, ok := strings.Cut(raw, "?")
	if !ok {
		return ""
	}
	for _, part := range strings.Split(query, "&") {
		if name, found := strings.CutPrefix(part, "dn="); found {
			if decoded, err := url.QueryUnescape(name); err == nil {
				return decoded
			}
			return name
		}
	}
	return ""
}

// clipTitle 把片名裁短，提示条只有一行。
func clipTitle(title string) string {
	runes := []rune(title)
	if len(runes) <= 24 {
		return title
	}
	return string(runes[:24]) + "…"
}

// startClipboardWatch 监听系统剪贴板。mygo 的 OnChanged 在主线程回调，
// 每次复制只读一次文本，读不出内容或和上次一样就什么都不做。
func (a *app) startClipboardWatch() {
	if !mygo.App.IsReady() {
		return
	}
	mygo.Clipboard.OnChanged(a.onClipboardChanged)
}

func (a *app) onClipboardChanged() {
	if a.closed {
		return
	}
	raw := strings.TrimSpace(mygo.Clipboard.ReadText())
	if raw == "" || raw == a.clipboardSeen || len(raw) > 2048 {
		return
	}
	a.clipboardSeen = raw
	hint, ok := clipboardHintFor(raw)
	if !ok {
		return
	}
	if a.windowReady && a.dispatch != nil {
		a.dispatch(func() {
			if !a.closed {
				a.showClipboardHint(hint)
			}
		})
		return
	}
	a.showClipboardHint(hint)
}

// showClipboardHint 用一条带按钮的提示条回馈，用户点了才真的动手。
func (a *app) showClipboardHint(hint clipboardHint) {
	playDirect := func(raw string) {
		a.rawURL = raw
		a.linkErr = ""
		a.linkOpen = false
		a.play()
	}
	downloadFromClip := func(raw, title string) {
		a.submitDownload(raw, title, false)
		if a.busy() {
			return
		}
		a.download.mu.Lock()
		errMsg, notice := a.download.err, a.download.notice
		a.download.mu.Unlock()
		if errMsg != "" {
			a.setNotice(errMsg)
		} else if notice != "" {
			a.setNotice(notice)
		}
	}
	switch hint.Kind {
	case clipMagnet, clipTorrent:
		raw, title := hint.Raw, hint.Title
		a.setDualActionNotice(hint.Note,
			"边下边播", func() { playDirect(raw) },
			"下载", func() { downloadFromClip(raw, title) })
	case clipEd2k:
		a.setNotice(hint.Note)
	case clipPan:
		raw := hint.Raw
		a.setDualActionNotice(hint.Note,
			"在线播放", func() { playDirect(raw) },
			"下载", func() { downloadFromClip(raw, "") })
	case clipStream, clipVideo:
		raw := hint.Raw
		a.setUndoNotice(hint.Note, "打开", func() {
			a.rawURL = raw
			a.linkErr = ""
			a.linkOpen = true
		})
	default:
		a.setNotice(hint.Note)
	}
}
