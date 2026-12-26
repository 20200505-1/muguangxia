package main

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"zhangping/internal/pan"
)

func pikPakSmallButton(c *ui.Context, label string) ui.Element {
	btn := glassButton(c, label)
	btn.Padding(5, 10).FontSize(12)
	return btn
}

// pikPakDialog is the native in-app equivalent of the PikPak share helper:
// browse/scan a share, resolve direct links, play, download, export URL or
// aria2 lists, and push into the user's aria2 RPC endpoint.
func (a *app) pikPakDialog(c *ui.Context) {
	if !a.pikPak.open {
		return
	}
	p := paletteFor(c)
	_, winH := c.Size()
	if winH <= 0 {
		winH = 780
	}
	dialogH := max(float32(430), min(float32(840), winH-44))
	keyedDialog(c, "dlg-pikpak", &a.pikPak.open, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(820).MaxWidth(820).MaxHeight(dialogH).
			Padding(22).Gap(10).Radius(26).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)

		// Header
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "PikPak 分享助手").FontSize(dialogTitleFontSize).Bold()
			ui.Text(c, "原生内置").FontSize(10.5).TextColor(p.accentText).Padding(2, 7).Radius(7).Background(p.accentSoft)
			ui.Box(c).Grow(1).PassThrough()
			ui.Text(c, "不调用浏览器脚本或外部下载助手").FontSize(11).TextColor(p.textFaint).SingleLine()
		})

		scrollH := max(float32(180), dialogH-136)
		ui.Scroll(c).Key("pikpak-scroll").FillWidth().MaxHeight(scrollH).Gap(12).
			ScrollbarStyle(appScrollbar).Children(func() {
			a.pikPakInputSection(c, p)
			if a.pikPak.session != nil {
				a.pikPakSessionSection(c, p)
			}
			a.pikPakAria2Section(c, p)
		})

		// Footer
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "登录凭证与令牌只保存在本机，不上传幕光匣或第三方；直链由 PikPak 官方接口临时签发，请遵守平台条款与所在地法律。").
				FontSize(11).TextColor(p.textFaint).Grow(1)
			if glassButton(c, "关闭").Clicked() {
				a.closePikPakAssistant()
			}
		})
	})
}

func (a *app) pikPakInputSection(c *ui.Context, p appPalette) {
	jobBusy := a.running(jobPikPak)
	card := ui.Column(c).FillWidth().Padding(12).Gap(8).Radius(14)
	applyInnerSurface(card, p, 12)
	card.Children(func() {
		ui.Text(c, "分享链接").FontSize(12).TextColor(p.textMuted)
		input := ui.TextInput(c, &a.pikPak.input).
			Placeholder("https://mypikpak.com/s/…（可附提取码，如「提取码: abcd」或 ?pwd=abcd）").
			FillWidth().Height(42).AutoFocus()
		if input.Submitted() {
			a.pikPakOpenShare()
		}
		ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
			parseBtn := primaryButton(c, "解析分享")
			if jobBusy {
				parseBtn = parseBtn.Disabled(true).Tooltip("正在读取或扫描 PikPak 分享")
			}
			if parseBtn.Clicked() {
				a.pikPakOpenShare()
			}
			if a.panUI.creds.Has(pan.ProviderPikPak) {
				if glassButton(c, "退出 PikPak 登录").Clicked() {
					a.logoutPanProvider(pan.ProviderPikPak)
				}
			} else if glassButton(c, "登录 PikPak（可选）").Clicked() {
				a.pikPakLogin()
			}
			ui.Text(c, a.pikPakLoginSummary()).FontSize(11.5).TextColor(p.textMuted).SingleLine()
		})
		if a.pikPak.err != "" {
			ui.Text(c, a.pikPak.err).FontSize(11.5).TextColor(p.warning).Wrap()
		} else if a.pikPak.status != "" {
			ui.Text(c, a.pikPak.status).FontSize(11.5).TextColor(p.textMuted).Wrap()
		}
	})
}

func (a *app) pikPakSessionSection(c *ui.Context, p appPalette) {
	session := a.pikPak.session
	if session == nil {
		return
	}
	jobBusy := a.running(jobPikPak)
	loggedIn := session.LoggedIn()
	card := ui.Column(c).FillWidth().Padding(12).Gap(9).Radius(14)
	applyInnerSurface(card, p, 12)
	card.Children(func() {
		ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, firstNonEmpty(a.pikPak.title, "PikPak 分享")).FontSize(13.5).Bold().SingleLine().Grow(1)
			mode := "匿名模式"
			if loggedIn {
				mode = "已登录"
			}
			ui.Text(c, mode).FontSize(10.5).TextColor(p.accentText).Padding(2, 7).Radius(7).Background(p.accentSoft)
			ui.Text(c, pikPakModeLabel(loggedIn)).FontSize(11).TextColor(p.textFaint).SingleLine()
		})

		if a.pikPak.recursiveView {
			files, videos := pikPakCountEntries(a.pikPak.results)
			ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "递归扫描结果").FontSize(12).Bold().TextColor(p.accentText)
				ui.Text(c, fmt.Sprintf("全部文件夹 · %d 个文件（%d 个视频）", files, videos)).
					FontSize(11.5).TextColor(p.textMuted).Grow(1)
				backBtn := glassButton(c, "回到当前目录")
				if jobBusy {
					backBtn = backBtn.Disabled(true)
				}
				if backBtn.Clicked() {
					a.pikPakListAt(a.pikPakCurrentParentID(), a.pikPak.crumbs)
				}
			})
		} else {
			ui.Row(c).FillWidth().Wrap().Gap(6).AlignItems(ui.Center).Children(func() {
				if len(a.pikPak.crumbs) > 1 {
					up := glassButton(c, "上一级")
					if jobBusy {
						up = up.Disabled(true)
					}
					if up.Clicked() {
						a.pikPakGoCrumb(len(a.pikPak.crumbs) - 2)
					}
				}
				for i, cr := range a.pikPak.crumbs {
					name := cr.Name
					if runes := []rune(name); len(runes) > 14 {
						name = string(runes[:14]) + "…"
					}
					if i == len(a.pikPak.crumbs)-1 {
						ui.Text(c, name).FontSize(12).Bold().SingleLine()
					} else if glassButton(c, name).Clicked() {
						a.pikPakGoCrumb(i)
					}
				}
				ui.Box(c).Grow(1).PassThrough()
				reload := glassButton(c, "刷新目录")
				if jobBusy {
					reload = reload.Disabled(true)
				}
				if reload.Clicked() {
					a.pikPakListAt(a.pikPakCurrentParentID(), a.pikPak.crumbs)
				}
				scan := glassButton(c, "递归扫描全部")
				if jobBusy {
					scan = scan.Disabled(true)
				}
				if scan.Clicked() {
					a.pikPakScanAll()
				}
			})
		}

		// Filter toolbar
		ui.Row(c).FillWidth().Wrap().Gap(10).AlignItems(ui.Center).Children(func() {
			filterInput := ui.TextInput(c, &a.pikPak.filter).
				Placeholder("扩展名筛选，如 mp4,mkv").Width(190).Height(36)
			if filterInput.Changed() {
				a.pikPak.displayLimit = pikPakPageSize
				a.savePikPakPrefs()
			}
			if ui.Switch(c, &a.pikPak.onlyVideo).Label("仅视频").Changed() {
				a.pikPak.displayLimit = pikPakPageSize
				a.savePikPakPrefs()
			}
			if ui.Switch(c, &a.pikPak.preferTranscoding).Label("优先转码").Changed() {
				a.savePikPakPrefs()
			}
			ui.Text(c, "非媒体需登录且小于 100 MB").FontSize(11).TextColor(p.textFaint)
		})

		// Batch actions
		files := a.pikPakFilteredFiles()
		actionable, skipped := a.pikPakActionableFiles()
		actionBusy := a.running(jobPikPakAction) || a.running(jobPikPakAria2) || jobBusy
		countLabel := fmt.Sprintf("共 %d 个文件，可处理 %d 个", len(files), len(actionable))
		if skipped > 0 {
			countLabel += fmt.Sprintf("，受限 %d 个", skipped)
		}
		ui.Text(c, countLabel).FontSize(11.5).TextColor(p.textMuted)
		tooMany := len(files) > pikPakBatchLinkCap
		tip := "按当前筛选与「优先转码」解析直链；非媒体文件需登录 PikPak 且小于 100 MB"
		if tooMany {
			tip = fmt.Sprintf("当前列表超过 %d 个文件，请先用扩展名筛选缩小范围", pikPakBatchLinkCap)
		}
		canBatch := len(actionable) > 0 && !tooMany && !actionBusy
		ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
			dl := primaryButton(c, "下载全部")
			if len(actionable) == 0 || jobBusy {
				dl = dl.Disabled(true).Tooltip(tip)
			}
			if dl.Clicked() {
				a.pikPakDownloadAll()
			}
			batchBTN := func(label, mode string) {
				btn := glassButton(c, label)
				if !canBatch {
					btn = btn.Disabled(true).Tooltip(tip)
				}
				if btn.Clicked() {
					a.pikPakBatchLinks(mode)
				}
			}
			batchBTN("复制全部直链", "copy")
			batchBTN("导出 URL", "url")
			batchBTN("导出 aria2", "aria2")
			push := glassButton(c, "推送 aria2")
			if !canBatch || a.pikPak.aria2Pushing {
				push = push.Disabled(true).Tooltip(tip)
			}
			if push.Clicked() {
				a.pikPak.showAria2 = true
				a.pikPakPushAria2()
			}
		})
		// File/folder list
		visible := a.pikPakVisibleEntries()
		if len(visible) == 0 {
			empty := "当前目录为空"
			switch {
			case len(a.pikPakFilteredFiles()) == 0 && (strings.TrimSpace(a.pikPak.filter) != "" || a.pikPak.onlyVideo):
				empty = "没有符合当前筛选条件的文件；可以清空扩展名筛选或关闭「仅视频」"
			case a.pikPak.recursiveView:
				empty = "递归扫描没有发现文件"
			}
			ui.Text(c, empty).FontSize(12).TextColor(p.textFaint).Padding(8, 4)
			return
		}
		limit := a.pikPak.displayLimit
		if limit <= 0 {
			limit = pikPakPageSize
		}
		shown := visible
		if len(shown) > limit {
			shown = shown[:limit]
		}
		for idx, e := range shown {
			a.pikPakEntryRow(c, p, idx, e, loggedIn, actionBusy)
		}
		if len(visible) > len(shown) {
			more := fmt.Sprintf("再显示 %d 个（已显示 %d / 共 %d）",
				min(pikPakPageMore, len(visible)-len(shown)), len(shown), len(visible))
			if glassButton(c, more).Clicked() {
				a.pikPak.displayLimit += pikPakPageMore
			}
		}
	})
}

func (a *app) pikPakEntryRow(c *ui.Context, p appPalette, idx int, e pan.PikPakEntry, loggedIn, actionBusy bool) {
	row := ui.Row(c).Key(fmt.Sprintf("pikpak-row-%d-%s", idx, e.FileID)).
		FillWidth().Padding(9, 10).Gap(8).AlignItems(ui.Center).Radius(10)
	applyInnerSurface(row, p, 10)
	row.Children(func() {
		kind := pikPakEntryKindLabel(e)
		kindColor := p.textMuted
		switch {
		case e.IsFolder:
			kindColor = p.accentText
		case e.IsVideo:
			kindColor = p.success
		}
		ui.Text(c, kind).FontSize(10.5).Bold().TextColor(kindColor).Width(28).SingleLine()

		reason := ""
		if !e.IsFolder {
			reason = pikPakEntryBlockReason(e, loggedIn)
		}
		meta := pikPakEntrySummary(e)
		metaColor := p.textFaint
		if short := pikPakShortBlockLabel(e, loggedIn); short != "" {
			meta += " · " + short
			metaColor = p.warning
		}
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, e.Name).FontSize(12.5).Bold().SingleLine().Tooltip(firstNonEmpty(e.RelPath, e.Name))
			ui.Text(c, meta).FontSize(10.5).TextColor(metaColor).SingleLine()
		})

		if e.IsFolder {
			enter := pikPakSmallButton(c, "进入")
			if actionBusy {
				enter = enter.Disabled(true)
			}
			if enter.Clicked() {
				a.pikPakEnterFolder(e)
			}
			return
		}
		if a.pikPak.busyID == e.FileID {
			ui.Text(c, "解析中…").FontSize(11).TextColor(p.textMuted)
			return
		}
		if actionBusy {
			ui.Text(c, "处理中…").FontSize(11).TextColor(p.textFaint)
			return
		}
		if e.IsVideo {
			if pikPakSmallButton(c, "播放").Tooltip("用幕光匣内置播放器在线播放").Clicked() {
				a.pikPakPlayEntry(e)
			}
		}
		if reason == "" {
			if pikPakSmallButton(c, "直链").Tooltip("复制当前偏好的临时直链（随「优先转码」变化）").Clicked() {
				a.pikPakCopyLink(e)
			}
			if pikPakSmallButton(c, "下载").Tooltip("交给幕光匣下载，按分享目录结构保存").Clicked() {
				a.pikPakDownloadEntry(e)
			}
		} else {
			pikPakSmallButton(c, "直链").Disabled(true).Tooltip(reason)
			pikPakSmallButton(c, "下载").Disabled(true).Tooltip(reason)
		}
	})
}

func (a *app) pikPakAria2Section(c *ui.Context, p appPalette) {
	tasks, polling := a.pikPakAria2Snapshot()
	card := ui.Column(c).FillWidth().Padding(12).Gap(8).Radius(14)
	applyInnerSurface(card, p, 12)
	card.Children(func() {
		ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
			toggle := glassButton(c, fmt.Sprintf("aria2 推送与任务（%d）", len(tasks)))
			if toggle.Clicked() {
				a.pikPak.showAria2 = !a.pikPak.showAria2
				a.savePikPakPrefs()
			}
			if polling {
				ui.Text(c, "自动刷新中").FontSize(11).TextColor(p.textMuted)
			}
			ui.Box(c).Grow(1).PassThrough()
			if len(tasks) > 0 {
				if glassButton(c, "刷新状态").Clicked() {
					a.refreshPikPakAria2()
				}
			}
		})
		if !a.pikPak.showAria2 {
			if a.pikPak.aria2Err != "" {
				ui.Text(c, a.pikPak.aria2Err).FontSize(11.5).TextColor(p.warning).Wrap()
			} else if a.pikPak.aria2Notice != "" {
				ui.Text(c, a.pikPak.aria2Notice).FontSize(11.5).TextColor(p.textMuted).Wrap()
			}
			return
		}

		ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.End).Children(func() {
			ui.TextInput(c, &a.pikPak.aria2URL).Label("aria2 RPC 地址").
				Placeholder("http://127.0.0.1:6800/jsonrpc").Grow(1).MinWidth(260).Height(38)
			ui.TextInput(c, &a.pikPak.aria2Secret).Label("RPC 密钥（可选）").
				Placeholder("aria2 --rpc-secret").Password().Width(200).Height(38)
		})
		ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.End).Children(func() {
			ui.TextInput(c, &a.pikPak.aria2Proxy).Label("代理（可选）").
				Placeholder("http://127.0.0.1:7890").Grow(1).MinWidth(220).Height(38)
			ui.TextInput(c, &a.pikPak.aria2Dir).Label("保存目录（可选）").
				Placeholder("留空使用 aria2 默认目录").Grow(1).MinWidth(220).Height(38)
		})
		ui.Text(c, "推送到本机或自建的 aria2 JSON-RPC；直链由 PikPak 临时签发，过期后重新推送即可。代理与保存目录只保存在本机。").
			FontSize(11).TextColor(p.textFaint)
		if a.pikPak.aria2Err != "" {
			ui.Text(c, a.pikPak.aria2Err).FontSize(11.5).TextColor(p.warning).Wrap()
		} else if a.pikPak.aria2Notice != "" {
			ui.Text(c, a.pikPak.aria2Notice).FontSize(11.5).TextColor(p.textMuted).Wrap()
		}

		if len(tasks) > 0 {
			ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(c, "aria2 任务").FontSize(12).Bold().Grow(1)
				if glassButton(c, "清空已结束").Clicked() {
					a.clearPikPakAria2Done()
				}
			})
			maxRows := min(len(tasks), 12)
			for i := 0; i < maxRows; i++ {
				t := tasks[i]
				row := ui.Row(c).Key("pikpak-aria-row-"+t.GID).FillWidth().Padding(7, 9).Gap(8).AlignItems(ui.Center).Radius(8)
				applyInnerSurface(row, p, 8)
				row.Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
						ui.Text(c, t.Name).FontSize(12).Bold().SingleLine().Tooltip(t.Name)
						ui.Text(c, pikPakAriaProgressText(t)).FontSize(10.5).TextColor(p.textFaint).SingleLine()
					})
					ui.Text(c, pikPakStatusLabel(t.Status)).FontSize(11).TextColor(p.textMuted).SingleLine()
				})
			}
			if len(tasks) > maxRows {
				ui.Text(c, fmt.Sprintf("还有 %d 个任务未在列表中展开；任务状态仍在后台更新。", len(tasks)-maxRows)).
					FontSize(11).TextColor(p.textFaint)
			}
		}
	})
}
