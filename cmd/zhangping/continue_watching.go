package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

const continueWatchingLimit = 6

// Keep the history's newest-first order while hiding dismissed and finished items.
// The full history remains available even when a shortcut is dismissed.
func continueWatchingEntries(history []historyEntry) []historyEntry {
	entries := make([]historyEntry, 0, continueWatchingLimit)
	for _, e := range history {
		if e.HomeHidden || e.finished() || e.dedupKey() == "" {
			continue
		}
		entries = append(entries, e)
		if len(entries) == continueWatchingLimit {
			break
		}
	}
	return entries
}

// continueWatching is continueWatchingEntries over the entries that belong
// to currently saved accounts: another account's media titles, posters,
// and progress are not shown.
func (a *app) continueWatching() []historyEntry {
	visible := make([]historyEntry, 0, len(a.history.entries))
	for _, e := range a.history.entries {
		if !a.mediaEntryCurrent(e) {
			continue
		}
		if e.isNAS() && !a.historyAvailable(e) {
			continue
		}
		visible = append(visible, e)
	}
	return continueWatchingEntries(visible)
}

func (a *app) setContinueWatchingHidden(key string, hidden bool) {
	if key == "" {
		return
	}
	for i := range a.history.entries {
		entry := &a.history.entries[i]
		if entry.dedupKey() == key && entry.HomeHidden != hidden {
			entry.HomeHidden = hidden
			a.history.dirty = true
			a.flushHistory()
			return
		}
	}
}

// Starting this title again restores its home shortcut. Periodic history
// recording alone does not undo a dismissal.
func (a *app) revealContinueWatching(name string) {
	a.revealContinueWatchingKey(titleKey(name))
}

func (a *app) revealContinueWatchingKey(key string) {
	a.setContinueWatchingHidden(key, false)
}

func (a *app) openHistoryDetail(e historyEntry) {
	if e.isLocal() || e.isMedia() || e.isNAS() {
		return
	}
	if e.Kind == historyKindWeb && e.ConfigURL != "" {
		// 网站条目：回到当时的详情页，页面加载后自动续上原线路和进度。
		a.webResume = &webResumeState{
			page:    e.ConfigURL,
			name:    e.Name,
			line:    e.Line,
			episode: e.Episode,
			stream:  e.Stream,
			at:      time.Duration(e.Position * float64(time.Second)),
		}
		a.switchTab(routeWeb)
		a.openWebURL(e.ConfigURL)
		return
	}
	a.openFavorite(favoriteEntry{
		Name:      e.Name,
		Pic:       e.Pic,
		ConfigURL: e.ConfigURL,
		EntryKey:  e.EntryKey,
		SiteKey:   e.SiteKey,
		VideoID:   e.VideoID,
	})
}

func continueWatchingSubline(e historyEntry, fav favoriteEntry, followed bool) string {
	var parts []string
	if e.Duration > 0 && e.Position < e.Duration {
		rem := time.Duration((e.Duration - e.Position) * float64(time.Second))
		if mins := int(rem.Minutes()); mins >= 1 {
			parts = append(parts, fmt.Sprintf("剩余 %d 分钟", mins))
		} else {
			parts = append(parts, "即将看完")
		}
	}
	if followed && fav.LatestEpisode != "" && fav.EpisodeCount > 0 {
		parts = append(parts, "更新至 "+fav.LatestEpisode)
	}
	return strings.Join(parts, " · ")
}

// applyHomeResumePage lands the typed page number on the entry list: a
// non-number leaves the current entry alone, out-of-range numbers clamp to
// the ends, so a typo never moves the carousel somewhere it cannot go.
func (a *app) applyHomeResumePage(total int) {
	a.homeResumeEdit = false
	a.homeResumeFocus = false
	n, err := strconv.Atoi(strings.TrimSpace(a.homeResumeDraft))
	if err != nil || total <= 0 {
		return
	}
	if n < 1 {
		n = 1
	}
	if n > total {
		n = total
	}
	if n-1 == a.homeResumeIdx {
		return
	}
	a.homeResumeDir = 1
	if n-1 < a.homeResumeIdx {
		a.homeResumeDir = -1
	}
	a.homeResumeIdx = n - 1
}

func (a *app) homeContinueWatchingSection(c *ui.Context, entries []historyEntry) {
	if len(entries) == 0 {
		return
	}
	if a.homeResumeIdx < 0 || a.homeResumeIdx >= len(entries) {
		a.homeResumeIdx = 0
	}
	p := paletteFor(c)

	ui.Column(c).Key("home-cw-section").FillWidth().Gap(8).Children(func() {
		ui.Row(c).FillWidth().Height(28).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "继续观看").FontSize(15).Bold().TextColor(p.text).SingleLine().Shrink(0)
			if len(entries) > 1 {
				switcher := ui.Row(c).Key("cw-switcher").Height(24).Padding(0, 4).Gap(2).Radius(12).
					Background(p.surface).Border(1, p.border).AlignItems(ui.Center).Shrink(0)
				switcher.Children(func() {
					prevBtn := ui.ButtonBase(c.Key("cw-prev")).Size(20, 20).Radius(10).Center().
						Cursor(ui.CursorPointer).Label("上一部继续观看").Tooltip("上一部")
					prevBg, prevFg := ui.Transparent, p.textMuted
					if prevBtn.Hovered() {
						prevBg, prevFg = p.surfaceHover, p.text
					}
					prevBtn.Background(prevBtn.AnimateColor("cw-prev-bg", prevBg, animColor))
					animPrevFg := prevBtn.AnimateColor("cw-prev-fg", prevFg, animColor)
					applyPressPose(prevBtn)
					prevBtn.DrawOver(iconPaintAuto(iconBack, animPrevFg))
					if prevBtn.Clicked() {
						a.homeResumeDir = -1
						a.homeResumeIdx = (a.homeResumeIdx - 1 + len(entries)) % len(entries)
					}

					if a.homeResumeEdit {
						// 页码可编辑：点成输入框，回车或失焦落到 1..总数。draft 留空，
						// 占位符顶着当前页，敲一个数字就是整页而不是接在旧值后面。
						input := ui.TextInput(c.Key("cw-page-input"), &a.homeResumeDraft).
							Width(26).Height(22).FontSize(11.5).TextAlign(ui.Center).
							Padding(0, 0).Background(ui.Transparent).BorderWidth(0, 0, 0, 0).
							Placeholder(fmt.Sprintf("%d", a.homeResumeIdx+1)).PlaceholderColor(p.textMuted).
							AutoFocus()
						if input.Focused() {
							a.homeResumeFocus = true
						}
						if input.Submitted() || (a.homeResumeFocus && !input.Focused()) {
							a.applyHomeResumePage(len(entries))
						}
						ui.Text(c, fmt.Sprintf("/%d", len(entries))).
							FontSize(11.5).TextColor(p.textMuted).FontFeatures("tnum").
							Padding(0, 3).SingleLine()
					} else {
						pageBtn := ui.Box(c.Key("cw-page-num")).Size(36, 22).Radius(6).Center().
							Cursor(ui.CursorText).Label("跳到某一部").
							HitTest(func(x, y float32, r ui.Rect) bool { return true }).
							ObserveInput(func(ev ui.InputEvent) {
								if ev.Kind == ui.InputPointerDown {
									a.homeResumeEdit = true
									a.homeResumeFocus = false
									a.homeResumeDraft = ""
								}
							})
						pageBg, pageFg := ui.Transparent, p.textMuted
						if pageBtn.Hovered() {
							pageBg, pageFg = p.surfaceHover, p.text
						}
						pageBtn.Background(pageBtn.AnimateColor("cw-page-bg", pageBg, animColor))
						animPageFg := pageBtn.AnimateColor("cw-page-fg", pageFg, animColor)
						pageBtn.Children(func() {
							ui.Text(c, fmt.Sprintf("%d/%d", a.homeResumeIdx+1, len(entries))).
								FontSize(11.5).TextColor(animPageFg).FontFeatures("tnum").
								SingleLine().PassThrough()
						})
					}

					nextBtn := ui.ButtonBase(c.Key("cw-next")).Size(20, 20).Radius(10).Center().
						Cursor(ui.CursorPointer).Label("下一部继续观看").Tooltip("下一部")
					nextBg, nextFg := ui.Transparent, p.textMuted
					if nextBtn.Hovered() {
						nextBg, nextFg = p.surfaceHover, p.text
					}
					nextBtn.Background(nextBtn.AnimateColor("cw-next-bg", nextBg, animColor))
					animNextFg := nextBtn.AnimateColor("cw-next-fg", nextFg, animColor)
					applyPressPose(nextBtn)
					nextBtn.DrawOver(iconPaintAuto(iconChevronRight, animNextFg))
					if nextBtn.Clicked() {
						a.homeResumeDir = 1
						a.homeResumeIdx = (a.homeResumeIdx + 1) % len(entries)
					}
				})
				if a.homeResumeEdit {
					// 输入时的范围提示：跟着当前条目数走，不写死。
					ui.Text(c, fmt.Sprintf("可输入 1-%d", len(entries))).
						FontSize(10.5).TextColor(p.textMuted).FontFeatures("tnum").SingleLine().Shrink(0)
				}
			}
			ui.Spacer(c)
			histLink := ui.ButtonBase(c.Key("cw-history-link")).Padding(3, 6).Radius(6).
				Cursor(ui.CursorPointer).Label("播放历史").Shrink(0)
			histFg := p.textMuted
			if histLink.Hovered() {
				histFg = p.text
			}
			animHistFg := histLink.AnimateColor("cw-hist-fg", histFg, animColor)
			applyPressPose(histLink)
			histLink.Children(func() {
				ui.Text(c, "播放历史 ›").FontSize(12).TextColor(animHistFg).SingleLine().PassThrough()
			})
			if histLink.Clicked() {
				a.switchTab(routeHistory)
			}
		})
		// 卡片数量跟着内容区宽度走：窗口拉宽就多显示几部，窗口变窄就收回两
		// 部/一部。每张卡保底 330px，算不出来时至少给一张。
		winW, _ := c.Size()
		sideW, _ := activeSidebarWidth(winW)
		contentW := winW - sideW - 48
		// 宽屏时首页是「继续观看 + 追剧」左右分栏，继续观看只占 61%；
		// 不按分栏宽度算就会在这个窄列里塞两张卡。
		if len(a.favorites.entries) > 0 && winW >= 860 {
			contentW *= 0.61
		}
		if contentW < 330 {
			contentW = 330
		}
		const cwCardGap, cwCardMinWidth = float32(12), float32(330)
		count := int((contentW + cwCardGap) / (cwCardMinWidth + cwCardGap))
		if count < 1 {
			count = 1
		}
		if count > 3 {
			count = 3
		}
		if contentW < 1500 && count > 2 {
			// 普通宽度两张刚好；只有超宽屏（内容区 ≥1500）才加到三张，
			// 否则每张被挤窄，片名和进度会被截断。
			count = 2
		}
		if count > len(entries) {
			count = len(entries)
		}
		visible := make([]historyEntry, 0, count)
		for i := 0; i < count; i++ {
			entry := entries[(a.homeResumeIdx+i)%len(entries)]
			dup := false
			for _, shown := range visible {
				if shown.dedupKey() == entry.dedupKey() {
					dup = true
					break
				}
			}
			if !dup {
				visible = append(visible, entry)
			}
		}
		cwTrans := transContinueCard(a.homeResumeDir)
		// 这一框是 Clip 的：卡片悬停会放大 1.02、上浮 2.6px，四周不留余量时
		// 紧贴裁切边的卡片左边/上沿会被切掉。留出 6px 的放大余量；只有一张
		// 卡片占满整行时（wide）放大外扩的是整行宽度，见 homeContinueCard。
		cardHost := ui.Box(c.Key("home-cw-card-host")).FillWidth().Padding(6).Clip()
		if cwTrans.Exit != nil {
			cardHost.ChildExit(*cwTrans.Exit)
		}
		cardHost.Children(func() {
			ui.Row(c.Key("home-cw-cards")).FillWidth().Gap(12).AlignItems(ui.Start).
				Transition(cwTrans).Children(func() {
				for _, entry := range visible {
					a.homeContinueCard(c, p, entry, len(visible) == 1, len(entries), entries)
				}
			})
		})
	})
}

// homeContinueCard renders one continue-watching card. wide is true when the
// card is alone in the row; total is the number of resume entries, used to clamp
// the index after hiding one.
func (a *app) homeContinueCard(c *ui.Context, p appPalette, e historyEntry, wide bool, total int, others []historyEntry) {
	available, checking := a.resumeAvailability(e)
	fav, followed := a.findFavorite(e.Name)
	posterSrc := a.historyPoster(c, e)

	card := ui.Box(c).Key("continue-" + e.dedupKey()).Grow(1).MinWidth(0).MinHeight(180).Clip()
	// 独占整行（wide）时卡片宽度就是整行宽，1.02 的悬停放大会向两侧各溢出
	// 十来个像素，6px 的余量兜不住，所以这一档改用不放大的行级表面。
	styleCard := applyInteractiveSurface
	if wide {
		styleCard = applyInteractiveRow
	}
	styleCard(card, p, 13, card.Hovered()).Children(func() {
		if !p.reduceTransparency {
			ambient := ui.Box(c.Key("cw-ambient-" + e.dedupKey())).Absolute().Fill().ZIndex(-1).PassThrough()
			ambient.Children(func() {
				applyAmbientPoster(c, ambient, posterSrc, 0.16, 26, ui.LinearGradient{
					Angle: 90,
					Stops: []ui.GradientStop{
						{Color: ui.RGBA(0, 0, 0, 0.85), At: 0},
						{Color: ui.RGBA(0, 0, 0, 0.35), At: 0.45},
						{Color: ui.Transparent, At: 0.85},
					},
				})
			})
		}
		posterW, posterH := float32(84), float32(126)
		pad := float32(12)
		if wide {
			posterW, posterH = 108, 162
			pad = 14
		}
		ui.Row(c).FillWidth().Padding(pad).Gap(14).AlignItems(ui.Center).Children(func() {
			poster := ui.Box(c).Size(posterW, posterH).Shrink(0).Radius(9).Clip().
				Background(p.cardPlaceholder).Border(1, p.border).
				Cursor(ui.CursorPointer).Label("继续观看 " + e.Name).Disabled(!available)
			poster.Children(func() {
				applyPosterImage(c, poster, posterSrc)
			})
			if poster.Clicked() {
				a.resume(e)
			}

			ui.Column(c).Grow(1).MinWidth(0).Gap(5).Padding(0, 24, 0, 0).Children(func() {
				titleSize := float32(16)
				if wide {
					titleSize = 18
				}
				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(c, e.Name).FontSize(titleSize).Bold().TextColor(p.text).SingleLine()
					if followed && a.followingHasNew(fav) {
						ui.Text(c, "已追 · 有新集").Shrink(0).Padding(2, 8).Radius(6).
							FontSize(10.5).Bold().Background(p.accentSoft).Border(1, p.accentBorder).
							TextColor(p.accentLightText).SingleLine()
					}
				})

				progressMeta := e.progress()
				if available {
					origin := e.Origin
					if e.isMedia() {
						srv, _ := a.mediaServerForHistory(e)
						origin = srv.displayName()
					}
					if origin != "" {
						progressMeta += " · " + origin
					}
				}
				ui.Text(c, progressMeta).FontSize(12).TextColor(p.textMuted).SingleLine()

				if e.Duration > 0 {
					progress := max(0, min(e.Position/e.Duration, 1))
					ui.Progress(c, progress).Height(3.5).FillWidth().Label("观看进度 " + e.Name)
				}

				if checking {
					ui.Text(c, "正在检查文件…").FontSize(12).TextColor(p.textFaint).SingleLine()
				} else if !available {
					missingLabel := "片源已移除"
					if e.isLocal() {
						missingLabel = "文件已移除"
					} else if e.isMedia() {
						missingLabel = "服务器已移除"
						if srv, ok := a.mediaServerByHistoryKey(e.SiteKey); ok && e.MediaUser != srv.UserID {
							missingLabel = "其他账号的记录"
						}
					}
					ui.Text(c, missingLabel).FontSize(12).TextColor(p.warning).SingleLine()
				} else if sub := continueWatchingSubline(e, fav, followed); sub != "" {
					ui.Text(c, sub).FontSize(11.5).TextColor(p.textFaint).SingleLine()
				}

				ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Padding(2, 0, 0, 0).Children(func() {
					ctaText := "继续播放"
					if ep := strings.TrimSpace(e.Episode); ep != "" && len([]rune(ep)) <= 8 {
						ctaText = "继续播放 · " + ep
					}
					resumeBtn := ui.ButtonBase(c.Key("cw-resume-"+e.dedupKey())).Height(32).Padding(0, 14).Gap(6).Radius(8).
						AlignItems(ui.Center).Cursor(ui.CursorPointer).Label("续播 " + e.Name).Disabled(!available)
					bg := ui.RGBA(255, 255, 255, 0.14)
					border := ui.RGBA(255, 255, 255, 0.20)
					fg := p.text
					if p.reduceTransparency {
						bg = p.controlHover
						border = p.borderControl
					}
					if resumeBtn.Hovered() && available {
						bg = p.accent
						border = p.accent
						fg = p.accentText
					}
					animFg := animateButtonChrome(resumeBtn, "cw-res", bg, border, fg)
					applyPressPose(resumeBtn)
					resumeBtn.Children(func() {
						ui.Icon(c, iconPlay).Size(10, 10).TextColor(animFg).PassThrough()
						ui.Text(c, ctaText).FontSize(12.5).Bold().TextColor(animFg).SingleLine().PassThrough()
					})
					if resumeBtn.Clicked() {
						a.resume(e)
					}

					if available && e.isLocal() && posterSrc == nil {
						hint := "搜索并选择视频封面"
						if !a.localPosterOnlineAvailable() {
							hint = "填写 TMDB Token 后可搜索封面"
						}
						match := ghostButton(c.Key("cw-match-"+e.dedupKey()), "匹配封面").Height(32).Padding(0, 10).FontSize(12.5).
							Label("匹配封面 " + e.Name).Tooltip(hint)
						if match.Clicked() {
							if !a.localPosterOnlineAvailable() {
								a.openLocalPosterSettingsFor(e.VideoID)
							} else {
								a.openLocalPosterDialog(e)
							}
						}
					}

					if !e.isLocal() && !e.isMedia() && a.library.root != nil {
						if ghostButton(c.Key("cw-detail-"+e.dedupKey()), "详情").Height(32).Padding(0, 12).FontSize(12.5).
							Label("继续观看详情 " + e.Name).Clicked() {
							a.openHistoryDetail(e)
						}
					}
				})

				if wide && len(others) > 1 {
					ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "其他在看：").FontSize(11.5).TextColor(p.textFaint).SingleLine().Shrink(0)
						shown := 0
						for idx, other := range others {
							if other.dedupKey() == e.dedupKey() {
								continue
							}
							if shown > 0 {
								ui.Text(c, "·").FontSize(11.5).TextColor(p.textFaint).Shrink(0)
							}
							snippet := other.Name
							if ep := strings.TrimSpace(other.Episode); ep != "" && len([]rune(ep)) <= 6 {
								snippet += " " + ep
							} else if other.Duration > 0 {
								pct := int(max(0, min(other.Position/other.Duration, 1)) * 100)
								snippet += fmt.Sprintf(" %d%%", pct)
							}
							pick := ui.ButtonBase(c.Key("cw-pick-"+other.dedupKey())).Padding(2, 4).Radius(5).
								Cursor(ui.CursorPointer).Label("切换继续观看 " + other.Name)
							pickBg, pickFg := ui.Transparent, p.textMuted
							if pick.Hovered() {
								pickBg, pickFg = p.surfaceSubtle, p.text
							}
							pick.Background(pick.AnimateColor("cw-pick-bg", pickBg, animColor))
							animPickFg := pick.AnimateColor("cw-pick-fg", pickFg, animColor)
							applyPressPose(pick)
							pick.Children(func() {
								ui.Text(c, snippet).FontSize(11.5).TextColor(animPickFg).SingleLine().PassThrough()
							})
							if pick.Clicked() {
								if idx > a.homeResumeIdx {
									a.homeResumeDir = 1
								} else {
									a.homeResumeDir = -1
								}
								a.homeResumeIdx = idx
							}
							shown++
							if shown == 2 {
								break
							}
						}
					})
				}
			})
		})

		dismissBtn := ui.ButtonBase(c.Key("dismiss-"+e.dedupKey())).
			Absolute().Top(8).Right(8).ZIndex(1).Size(22, 22).Radius(11).Center().
			Cursor(ui.CursorPointer).
			Label("从继续观看移除 " + e.Name).Tooltip("从继续观看隐藏")
		dismissBg := ui.Transparent
		dismissFg := p.textMuted
		if dismissBtn.Hovered() {
			dismissBg = p.surfaceHover
			dismissFg = p.text
		}
		dismissBtn.Background(dismissBtn.AnimateColor("dismiss-bg", dismissBg, animColor))
		applyPressPose(dismissBtn)
		dismissBtn.DrawOver(iconPaintAuto(iconClose, dismissBtn.AnimateColor("dismiss-fg", dismissFg, animColor)))
		if dismissBtn.Clicked() {
			key := e.dedupKey()
			name := e.Name
			a.homeResumeDir = 0
			a.setContinueWatchingHidden(key, true)
			if a.homeResumeIdx >= total-1 && a.homeResumeIdx > 0 {
				a.homeResumeIdx--
			}
			a.setUndoNotice("已隐藏「"+name+"」", "撤销", func() {
				a.setContinueWatchingHidden(key, false)
			})
		}
	})
}
