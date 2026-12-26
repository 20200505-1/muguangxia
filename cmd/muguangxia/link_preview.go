package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

// 夸克式「资源解析」卡片：粘贴磁力 / .torrent / 视频直链后先解析出文件列表，
// 让用户勾选要下载的文件、选定要边下边播的视频，再开始传输或播放。
// 全程由幕光匣内置引擎完成，不经过任何外部软件。

const (
	linkPreviewKindMagnet  = "magnet"
	linkPreviewKindTorrent = "torrent"
	linkPreviewKindDirect  = "direct"

	linkPreviewIdle    = ""
	linkPreviewLoading = "loading"
	linkPreviewReady   = "ready"
	linkPreviewError   = "error"
)

type linkPreviewState struct {
	URL       string
	Kind      string
	State     string
	Err       string
	Hash      string
	Title     string
	Total     int64
	Files     []btFileEntry
	Selected  map[int]bool
	PlayIdx   int
	DirectTag string
	// DirectName / DirectSize 是视频直链探测到的文件名和大小（不一定拿得到）。
	DirectName string
	DirectSize int64
	fileList   *ui.ListState
}

// directMediaExt 返回链接路径里的媒体后缀（不含点），认不出就是空。
func directMediaExt(raw string) string {
	u, err := url.Parse(cleanUserURL(raw))
	if err != nil {
		return ""
	}
	p := strings.ToLower(u.Path)
	for _, ext := range []string{"m3u8", "mp4", "mkv", "webm", "mov", "flv", "ts", "m4v", "avi"} {
		if strings.HasSuffix(p, "."+ext) {
			return ext
		}
	}
	return ""
}

// directMediaTag 给视频直链一个可读的类型名。
func directMediaTag(raw string) string {
	switch directMediaExt(raw) {
	case "":
		return ""
	case "m3u8":
		return "HLS 流媒体"
	default:
		return "视频直链"
	}
}

// linkPreviewKindOf 判断这条输入该进哪种解析流程：BT 资源、视频直链，还是交给
// 原来的网盘/网页流程（不在这里解析）。
func linkPreviewKindOf(raw string) string {
	link := cleanUserURL(raw)
	if link == "" {
		return ""
	}
	lower := strings.ToLower(link)
	switch {
	case extractMagnet(link) != "" || strings.HasPrefix(lower, "magnet:?"):
		return linkPreviewKindMagnet
	case isTorrentURL(link):
		return linkPreviewKindTorrent
	}
	if isCloudShareLink(link) {
		return ""
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	if directMediaExt(link) != "" {
		return linkPreviewKindDirect
	}
	return ""
}

func (p *linkPreviewState) isBT() bool {
	return p.Kind == linkPreviewKindMagnet || p.Kind == linkPreviewKindTorrent
}

func (p *linkPreviewState) chooseDefaults() {
	p.Selected = make(map[int]bool)
	p.PlayIdx = -1
	selectedVideos := 0
	for _, f := range p.Files {
		if f.Video || f.Sub {
			p.Selected[f.Index] = true
			if f.Video {
				selectedVideos++
			}
		}
	}
	if selectedVideos == 0 {
		// 没有视频（例如只含音频/文档的种子）时默认全选非字幕文件，避免还要手动点。
		p.Selected = make(map[int]bool)
		for _, f := range p.Files {
			if !f.Sub {
				p.Selected[f.Index] = true
			}
		}
	}
	if _, ok := p.playTarget(); !ok && selectedVideos == 0 {
		// 没有视频，播放按钮在 UI 上会禁用，这里留 -1。
		p.PlayIdx = -1
	}
}

func (p *linkPreviewState) selectOnlyVideos() {
	p.Selected = make(map[int]bool)
	for _, f := range p.Files {
		if f.Video {
			p.Selected[f.Index] = true
		}
	}
}

func (p *linkPreviewState) selectAllFiles() {
	p.Selected = make(map[int]bool)
	for _, f := range p.Files {
		p.Selected[f.Index] = true
	}
}

func (p *linkPreviewState) selectedIndexes() []int {
	if len(p.Selected) == 0 {
		return nil
	}
	out := make([]int, 0, len(p.Selected))
	for _, f := range p.Files {
		if p.Selected[f.Index] {
			out = append(out, f.Index)
		}
	}
	sort.Ints(out)
	return out
}

func (p *linkPreviewState) selectedCount() int {
	n := 0
	for _, f := range p.Files {
		if p.Selected[f.Index] {
			n++
		}
	}
	return n
}

func (p *linkPreviewState) selectedSize() int64 {
	var total int64
	for _, f := range p.Files {
		if p.Selected[f.Index] && f.Size > 0 {
			total += f.Size
		}
	}
	return total
}

func (p *linkPreviewState) videoCount() int {
	n := 0
	for _, f := range p.Files {
		if f.Video {
			n++
		}
	}
	return n
}

// playTarget returns the video chosen for streaming; when none was chosen it
// falls back to the largest video file.
func (p *linkPreviewState) playTarget() (btFileEntry, bool) {
	for _, f := range p.Files {
		if f.Index == p.PlayIdx && f.Video {
			return f, true
		}
	}
	best, bestSize := -1, int64(-1)
	for i, f := range p.Files {
		if f.Video && f.Size > bestSize {
			best, bestSize = i, f.Size
		}
	}
	if best < 0 {
		return btFileEntry{}, false
	}
	return p.Files[best], true
}

func (p *linkPreviewState) toggleSelected(index int) {
	if p.Selected == nil {
		p.Selected = make(map[int]bool)
	}
	if p.Selected[index] {
		delete(p.Selected, index)
	} else {
		p.Selected[index] = true
	}
}

func (p *linkPreviewState) fileByIndex(index int) (btFileEntry, bool) {
	for _, f := range p.Files {
		if f.Index == index {
			return f, true
		}
	}
	return btFileEntry{}, false
}

func linkPreviewSizeLabel(n int64) string {
	if n <= 0 {
		return "大小未知"
	}
	return humanBytes(n)
}

func linkPreviewErrorText(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "解析超时：可能暂时没有可用的做种节点，可以重试或直接下载全部"
	case errors.Is(err, context.Canceled):
		return "已取消解析"
	}
	if err == nil {
		return "解析失败"
	}
	return err.Error()
}

// cancelLinkPreview aborts an in-flight preview parse and clears the card.
func (a *app) cancelLinkPreview() {
	a.cancelJob(jobLinkPreview)
	a.linkPreview = linkPreviewState{}
}

// startLinkPreview kicks off parsing for the current link input. force=true
// retries after an error; otherwise an unchanged ready/loading link is kept.
func (a *app) startLinkPreview(force bool) {
	raw := cleanUserURL(a.rawURL)
	kind := linkPreviewKindOf(raw)
	if kind == "" {
		if a.linkPreview.State == linkPreviewLoading {
			a.cancelJob(jobLinkPreview)
		}
		a.linkPreview = linkPreviewState{}
		return
	}
	if !force && a.linkPreview.URL == raw && a.linkPreview.Kind == kind &&
		(a.linkPreview.State == linkPreviewLoading || a.linkPreview.State == linkPreviewReady) {
		return
	}
	if a.bt == nil {
		a.bt = &btStreamer{}
	}
	state := linkPreviewState{
		URL:      raw,
		Kind:     kind,
		State:    linkPreviewLoading,
		PlayIdx:  -1,
		fileList: &ui.ListState{},
	}
	a.linkPreview = state
	if kind == linkPreviewKindDirect {
		state.DirectTag = directMediaTag(raw)
		state.DirectName = downloadLinkDisplayName(raw)
		a.linkPreview = state
		referer, ua := a.referer, a.ua
		a.run(jobLinkPreview, "探测视频链接", func(ctx context.Context) (jobResult, error) {
			info := probeDirectMedia(ctx, raw, referer, ua)
			return jobResult{apply: func() {
				if !a.linkOpen || a.linkPreview.URL != raw || a.linkPreview.Kind != linkPreviewKindDirect {
					return
				}
				a.linkPreview.DirectTag = info.Tag
				a.linkPreview.DirectName = info.Name
				a.linkPreview.DirectSize = info.Size
				a.linkPreview.State = linkPreviewReady
				a.linkPreview.Err = ""
			}}, nil
		}, func(err error) {
			if !a.linkOpen || a.linkPreview.URL != raw {
				return
			}
			a.linkPreview.State = linkPreviewError
			a.linkPreview.Err = linkPreviewErrorText(err)
		})
		return
	}
	a.run(jobLinkPreview, "解析资源", func(ctx context.Context) (jobResult, error) {
		res, err := a.bt.inspect(ctx, raw)
		if err != nil {
			return jobResult{}, err
		}
		return jobResult{apply: func() {
			if !a.linkOpen || a.linkPreview.URL != raw {
				return
			}
			p := &a.linkPreview
			p.State = linkPreviewReady
			p.Err = ""
			p.Hash = res.Hash
			p.Title = res.Title
			p.Total = res.Total
			p.Files = res.Files
			p.chooseDefaults()
			if target, ok := p.playTarget(); ok {
				p.PlayIdx = target.Index
			}
			p.fileList = &ui.ListState{}
		}}, nil
	}, func(err error) {
		if !a.linkOpen || a.linkPreview.URL != raw {
			return
		}
		a.linkPreview.State = linkPreviewError
		a.linkPreview.Err = linkPreviewErrorText(err)
	})
}

// onLinkInputChanged reacts to edits/pastes in the link input.
func (a *app) onLinkInputChanged() {
	a.linkErr = ""
	a.startLinkPreview(false)
}

// linkPreviewDownloadSelected queues only the checked files of the parsed BT
// resource and jumps to the download page so progress is visible immediately.
func (a *app) linkPreviewDownloadSelected() {
	p := &a.linkPreview
	if p.State != linkPreviewReady || !p.isBT() {
		return
	}
	selected := p.selectedIndexes()
	if len(selected) == 0 {
		a.setNotice("请先勾选要下载的文件")
		return
	}
	raw, title, kind, total := p.URL, p.Title, p.Kind, p.selectedSize()
	a.cancelJob(jobLinkPreview)
	a.linkOpen, a.linkErr = false, ""
	if kind == linkPreviewKindMagnet {
		a.startMagnetDownloadSelected(raw, title, false, selected, total)
	} else {
		a.startTorrentDownloadSelected(raw, title, false, selected, total)
	}
	a.switchTab(routeDownload)
}

// linkPreviewDownloadAll is the fallback "直接下载全部" path; it works even
// while parsing or after a parse error.
func (a *app) linkPreviewDownloadAll() {
	raw := cleanUserURL(a.rawURL)
	a.cancelJob(jobLinkPreview)
	a.linkOpen, a.linkErr = false, ""
	a.submitDownload(raw, a.linkPreview.Title, false)
	a.switchTab(routeDownload)
}

// linkPreviewPlay starts streaming the chosen video file, or falls back to the
// ordinary link play path for direct links and parse failures.
func (a *app) linkPreviewPlay() {
	p := &a.linkPreview
	raw := cleanUserURL(a.rawURL)
	if p.Kind == linkPreviewKindMagnet || p.Kind == linkPreviewKindTorrent {
		if p.State == linkPreviewReady {
			target, ok := p.playTarget()
			if !ok {
				a.setNotice("这个资源里没有可播放的视频文件，请使用「下载所选」")
				return
			}
			kind, idx := p.Kind, target.Index
			a.cancelJob(jobLinkPreview)
			a.linkOpen, a.linkErr = false, ""
			if kind == linkPreviewKindMagnet {
				a.playMagnetLinkAt(raw, idx)
			} else {
				a.playTorrentLinkAt(raw, idx)
			}
			return
		}
		if p.State == linkPreviewLoading {
			return
		}
	}
	a.play()
}

// directMediaProbe is the best-effort metadata shown for a pasted video URL.
type directMediaProbe struct {
	Tag  string
	Name string
	Size int64
}

func downloadLinkDisplayName(raw string) string {
	if name := downloadFileName(raw); name != "" && name != "." && name != "/" {
		return name
	}
	if u, err := url.Parse(cleanUserURL(raw)); err == nil {
		if base := path.Base(u.Path); base != "" && base != "." && base != "/" {
			return base
		}
	}
	return "在线视频"
}

// probeDirectMedia inspects a video URL with HEAD (falling back to a one-byte
// GET when HEAD is blocked) to show its type and size. HLS playlists are not
// probed because their playlist size says nothing about the video.
func probeDirectMedia(ctx context.Context, raw, referer, ua string) directMediaProbe {
	tag := directMediaTag(raw)
	info := directMediaProbe{Tag: tag, Name: downloadLinkDisplayName(raw)}
	if tag == "HLS 流媒体" {
		return info
	}
	if tag == "" {
		tag = "网络资源"
		info.Tag = tag
	}
	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if ua == "" {
		ua = webUserAgent
	}
	do := func(method string, headers map[string]string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(probeCtx, method, raw, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept", "*/*")
		if referer != "" {
			req.Header.Set("Referer", referer)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		return downloadHTTPClient.Do(req)
	}
	resp, err := do(http.MethodHead, nil)
	headErr := err
	if err == nil {
		defer resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 400 {
			applyProbeHeaders(&info, resp, true)
			return info
		}
		headErr = fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// HEAD 被拒绝或 405 时，用 Range: bytes=0-0 再问一次，不下载正文。
	resp, err = do(http.MethodGet, map[string]string{"Range": "bytes=0-0"})
	if err != nil {
		if headErr != nil && !strings.HasPrefix(headErr.Error(), "HTTP ") {
			return info
		}
		return info
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64))
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		applyProbeHeaders(&info, resp, resp.StatusCode == http.StatusPartialContent)
		return info
	}
	// 两种探测都拿到明确的 HTTP 错误（404/403 等），保留后缀推断的类型和名字给用户看。
	return info
}

func applyProbeHeaders(info *directMediaProbe, resp *http.Response, ranged bool) {
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	switch {
	case strings.Contains(ct, "mpegurl"):
		info.Tag = "HLS 流媒体"
	case strings.HasPrefix(ct, "text/html"):
		info.Tag = "网页链接（可能不是视频直链）"
	case strings.HasPrefix(ct, "video/"):
		info.Tag = "视频直链"
	}
	total := int64(-1)
	if resp.ContentLength > 0 && !ranged {
		total = resp.ContentLength
	}
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		if _, t, ok := parseContentRange(cr); ok && t > 0 {
			total = t
		}
	}
	if total > 0 {
		info.Size = total
	}
	if info.Name == "" || info.Name == "在线视频" {
		if cd := resp.Header.Get("Content-Disposition"); cd != "" {
			if name := filenameFromDisposition(cd); name != "" {
				info.Name = name
			}
		}
	}
}

// filenameFromDisposition extracts a filename from Content-Disposition.
func filenameFromDisposition(cd string) string {
	for _, part := range strings.Split(cd, ";") {
		part = strings.TrimSpace(part)
		lower := strings.ToLower(part)
		if !strings.HasPrefix(lower, "filename") {
			continue
		}
		if i := strings.Index(part, "="); i >= 0 {
			name := strings.Trim(strings.TrimSpace(part[i+1:]), `"`)
			if name != "" {
				return sanitizeDownloadName(name)
			}
		}
	}
	return ""
}

// linkPreviewCard renders the inline parse result inside the link dialog.
func (a *app) linkPreviewCard(c *ui.Context, p appPalette) {
	s := &a.linkPreview
	if s.Kind == "" || s.State == "" {
		return
	}
	if s.Kind == linkPreviewKindDirect {
		a.directLinkPreviewCard(c, p)
		return
	}
	switch s.State {
	case linkPreviewLoading:
		card := ui.Column(c.Key("link-preview-loading")).FillWidth().Padding(12, 14).Gap(8).Radius(14)
		applyInnerSurface(card, p, 14)
		card.Children(func() {
			ui.Row(c).FillWidth().Gap(9).AlignItems(ui.Center).Children(func() {
				loadingIndicator(c, 15, p.accent)
				title := "种子资源"
				if s.Kind == linkPreviewKindMagnet {
					title = "磁力资源"
				}
				ui.Text(c, "正在解析"+title+"…").FontSize(13.5).Bold().TextColor(p.text).Grow(1).SingleLine()
			})
			ui.Text(c, "正在读取文件列表与大小，通常几秒内完成；解析完成后可选择要下载的文件和要播放的视频。").FontSize(12).TextColor(p.textMuted).LineHeight(1.5)
		})
	case linkPreviewError:
		card := ui.Column(c.Key("link-preview-error")).FillWidth().Padding(12, 14).Gap(8).Radius(14)
		applyInnerSurface(card, p, 14)
		card.Children(func() {
			ui.Text(c, "资源解析未完成").FontSize(13.5).Bold().TextColor(p.warning).SingleLine()
			ui.Text(c, s.Err).FontSize(12.5).TextColor(p.textMuted).LineHeight(1.5)
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				if glassButton(c, "重试解析").Padding(5, 11).FontSize(12).Clicked() {
					a.startLinkPreview(true)
				}
				ui.Text(c, "也可以直接下载全部文件，或仍尝试边下边播。").FontSize(11.5).TextColor(p.textFaint).Grow(1)
			})
		})
	case linkPreviewReady:
		a.btPreviewCard(c, p)
	}
}

func (a *app) btPreviewCard(c *ui.Context, p appPalette) {
	s := &a.linkPreview
	card := ui.Column(c.Key("link-preview-card")).FillWidth().Padding(12, 14).Gap(9).Radius(14)
	applyInnerSurface(card, p, 14)
	card.Children(func() {
		kindLabel := "种子资源"
		if s.Kind == linkPreviewKindMagnet {
			kindLabel = "磁力资源"
		}
		title := s.Title
		if title == "" {
			title = kindLabel
		}
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			badge := ui.Row(c).Padding(2, 8).Radius(7).Background(p.accentSoft).AlignItems(ui.Center).Shrink(0)
			badge.Children(func() { ui.Text(c, kindLabel).FontSize(11).Bold().TextColor(p.accentLightText).SingleLine() })
			ui.Text(c, title).FontSize(13.5).Bold().TextColor(p.text).Grow(1).MinWidth(0).SingleLine().Tooltip(title)
		})
		meta := fmt.Sprintf("共 %d 个文件 · 总大小 %s · 视频 %d 个", len(s.Files), linkPreviewSizeLabel(s.Total), s.videoCount())
		ui.Text(c, meta).FontSize(12).TextColor(p.textMuted).SingleLine()
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			countText := fmt.Sprintf("已选 %d 个 · %s", s.selectedCount(), linkPreviewSizeLabel(s.selectedSize()))
			ui.Text(c, countText).FontSize(12).TextColor(p.accent).Grow(1).SingleLine().ContentTransition(ctNumeric)
			if glassButton(c, "仅选视频").Padding(3, 9).FontSize(11.5).Disabled(s.videoCount() == 0).Clicked() {
				s.selectOnlyVideos()
			}
			if glassButton(c, "全选").Padding(3, 9).FontSize(11.5).Clicked() {
				s.selectAllFiles()
			}
		})
		if len(s.Files) == 0 {
			ui.Text(c, "这个资源里没有文件").FontSize(12.5).TextColor(p.textMuted)
			return
		}
		if s.fileList == nil {
			s.fileList = &ui.ListState{}
		}
		rowH := float32(40)
		listH := rowH*float32(len(s.Files)) + float32(4)*float32(len(s.Files)-1)
		if listH > 196 {
			listH = 196
		}
		if listH < rowH {
			listH = rowH
		}
		ui.Box(c.Key("link-preview-files-host")).FillWidth().Height(listH).Children(func() {
			ui.List(c.Key("link-preview-files"), s.fileList, len(s.Files), func(i int) {
				f := s.Files[i]
				selected := s.Selected[f.Index]
				isPlay := f.Video && s.PlayIdx == f.Index
				row := ui.Row(c).FillWidth().Height(rowH).Padding(5, 8).Gap(8).Radius(9).AlignItems(ui.Center)
				bg := p.surfaceSubtle
				bd := ui.Transparent
				if isPlay {
					bg = p.accentSoft
					bd = p.accentBorder
				}
				row.Background(row.AnimateColor("link-row-bg", bg, animColor)).Border(1, row.AnimateColor("link-row-bd", bd, animColor))
				row.Children(func() {
					// 勾选框：只控制「下载所选」；视频行右侧的按钮负责选播放目标。
					cb := ui.ButtonBase(c.Key(fmt.Sprintf("link-pick-%d", f.Index))).Size(18, 18).Radius(5).Center().
						Cursor(ui.CursorPointer).Label("选择 " + f.Name).Tooltip("勾选后计入「下载所选」")
					boxBg := ui.Transparent
					boxBd := p.borderControl
					if selected {
						boxBg = p.accent
						boxBd = p.accent
					}
					cb.Background(cb.AnimateColor("link-pick-bg", boxBg, animColor)).Border(1.5, cb.AnimateColor("link-pick-bd", boxBd, animColor))
					applyPressPose(cb)
					if cb.Hovered() && !selected {
						cb.Border(1.5, p.accent)
					}
					if cb.Clicked() {
						s.toggleSelected(f.Index)
					}
					cb.Children(func() {
						if selected {
							ui.Text(c, "✓").FontSize(12).Bold().TextColor(p.accentLightText).PassThrough()
						}
					})
					ui.Text(c, f.Name).FontSize(12.5).TextColor(p.text).Grow(1).MinWidth(0).SingleLine().Tooltip(f.Name)
					tag := ""
					if f.Video {
						tag = "视频"
					} else if f.Sub {
						tag = "字幕"
					}
					if tag != "" {
						tagEl := ui.Row(c).Padding(1, 6).Radius(5).Background(p.accentSoft).AlignItems(ui.Center).Shrink(0)
						if f.Sub {
							tagEl = ui.Row(c).Padding(1, 6).Radius(5).Background(p.surfaceSubtle).AlignItems(ui.Center).Shrink(0)
						}
						tagEl.Children(func() { ui.Text(c, tag).FontSize(10.5).TextColor(p.accentLightText).SingleLine() })
					}
					ui.Text(c, linkPreviewSizeLabel(f.Size)).FontSize(11.5).TextColor(p.textFaint).Shrink(0).SingleLine().FontFeatures("tnum")
					if f.Video {
						playText := "选为播放"
						if isPlay {
							playText = "将播放"
						}
						pbtn := glassButton(c, playText).Padding(3, 8).FontSize(11)
						if isPlay {
							pbtn = pbtn.Background(p.accent).Border(1, p.accent)
						}
						if pbtn.Label("设为播放 " + f.Name).Tooltip("边下边播时从这个视频开始").Clicked() {
							s.PlayIdx = f.Index
						}
					}
				})
			}).FillWidth().FillHeight().Gap(4).ScrollbarStyle(appScrollbar).KeepScrollbars(true).Label("资源文件列表")
		})
		target := "下载将保存到 " + downloadRoot
		if s.selectedCount() == 0 {
			target += "；请勾选要下载的文件"
		}
		ui.Text(c, target+"。边下边播只缓存正在播的视频，同一种子里的其他视频会自动加入播单。").FontSize(11.5).TextColor(p.textFaint).LineHeight(1.45)
	})
}

func (a *app) directLinkPreviewCard(c *ui.Context, p appPalette) {
	s := &a.linkPreview
	card := ui.Column(c.Key("link-preview-direct")).FillWidth().Padding(12, 14).Gap(7).Radius(14)
	applyInnerSurface(card, p, 14)
	card.Children(func() {
		if s.State == linkPreviewLoading {
			ui.Row(c).FillWidth().Gap(9).AlignItems(ui.Center).Children(func() {
				loadingIndicator(c, 15, p.accent)
				ui.Text(c, "正在探测视频链接…").FontSize(13.5).Bold().TextColor(p.text).Grow(1).SingleLine()
			})
			return
		}
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			tag := s.DirectTag
			if tag == "" {
				tag = "视频直链"
			}
			badge := ui.Row(c).Padding(2, 8).Radius(7).Background(p.accentSoft).AlignItems(ui.Center).Shrink(0)
			badge.Children(func() { ui.Text(c, tag).FontSize(11).Bold().TextColor(p.accentLightText).SingleLine() })
			name := s.DirectName
			if name == "" {
				name = downloadLinkDisplayName(s.URL)
			}
			ui.Text(c, name).FontSize(13.5).Bold().TextColor(p.text).Grow(1).MinWidth(0).SingleLine().Tooltip(name)
		})
		if s.State == linkPreviewError {
			ui.Text(c, s.Err+"；仍可尝试播放或下载。").FontSize(12).TextColor(p.warning).LineHeight(1.45)
			return
		}
		size := "大小未知"
		if s.DirectSize > 0 {
			size = humanBytes(s.DirectSize)
		}
		ui.Text(c, "文件大小："+size+" · 可直接播放，也可以交给下载页保存到 "+downloadRoot+"。").FontSize(12).TextColor(p.textMuted).LineHeight(1.45)
	})
}
