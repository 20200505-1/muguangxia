package main

import (
	"strings"

	"github.com/egoist/mygo/ui"
)

// 设置页：把原来散在侧栏底部和外头的几件事收在一页里——片源、下载、打开链接、
// 外观，外加互传的「直连」通道。侧栏因此只剩「设置」和「打开文件」。

// settingsCard 是设置页上一张卡：标题 + 说明 + 内容，内容一次性画完。
func settingsCard(c *ui.Context, p appPalette, title, hint string, body func()) {
	card := ui.Column(c).FillWidth().MaxWidth(1000).Padding(20).Gap(10).Radius(16)
	applyPane(card, p, p.surfaceMat)
	card.Children(func() {
		ui.Text(c, title).FontSize(15).Bold()
		if hint != "" {
			ui.Text(c, hint).FontSize(12).TextColor(p.textFaint)
		}
		if body != nil {
			body()
		}
	})
}

// settingsActionRow 是一行「事情 + 说明 + 按钮」。
func settingsActionRow(c *ui.Context, p appPalette, title, hint, action string) bool {
	clicked := false
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, title).FontSize(13.5).Bold()
			ui.Text(c, hint).FontSize(11.5).TextColor(p.textFaint).SingleLine()
		})
		if glassButton(c, action).Clicked() {
			clicked = true
		}
	})
	return clicked
}

func (a *app) settingsView(c *ui.Context) {
	p := paletteFor(c)
	ui.Scroll(c).Key("settings-scroll").Label("设置").Fill().Gap(14).
		ScrollbarStyle(appScrollbar).Children(func() {
		// 内容列也带 Key：mygo 对「有 Exit 转场而又每帧重建」的元素会换节点，
		// 不带 Key 时离场那一帧会拿到已经还给池子的旧子节点，退场动画里空指针崩。
		ui.Column(c).Key("settings-body").FillWidth().AlignItems(ui.Center).
			Padding(0, scrollGutter, 0, 0).Gap(14).Children(func() {
			settingsCard(c, p, "片源与内容", "片源管理、下载任务和临时打开链接，都从这儿进；本地视频请点侧栏底部的「打开文件」。", func() {
				if settingsActionRow(c, p, "片源管理", "影视点播、直播源、媒体库的增删与测速", "管理片源") {
					a.switchTab(routeSources)
				}
				ui.Divider(c).FillWidth()
				if settingsActionRow(c, p, "下载", "直链、磁力与网盘分享均由幕光匣内置引擎直接下载或在线播放", "打开下载") {
					a.openDownloadPage()
				}
				ui.Divider(c).FillWidth()
				if settingsActionRow(c, p, "打开链接", "粘贴视频直链或网盘分享链接", "粘贴链接") {
					a.openLinkDialog()
				}
			})

			settingsCard(c, p, "播放净化", "播放 HLS（M3U8）时自动清理清单里的插播广告片段，保留正片内容；检测不可靠时自动按原清单播放。", func() {
				purify := !a.preferences.M3U8PurifyOff
				ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(c, "M3U8 净化").FontSize(13.5).Bold()
						ui.Text(c, "清理 CUE-OUT/CUE-IN 广告段、广告标记和明显异常的插播切片；只改清单，不重编码画面，最多删除 35% 且失败自动回退。网页源里整屏静止的贴片广告仍由播放器静帧检测处理。").FontSize(11.5).TextColor(p.textFaint).Wrap()
					})
					if ui.Switch(c, &purify).Label("M3U8 净化").Changed() {
						a.preferences.M3U8PurifyOff = !purify
						if a.proxy != nil {
							a.proxy.SetM3U8Purify(purify)
						}
						if err := a.savePreferences(); err != nil {
							a.preferences.M3U8PurifyOff = purify
							if a.proxy != nil {
								a.proxy.SetM3U8Purify(!purify)
							}
							a.trayPrefErr = "保存播放净化设置失败：" + err.Error()
						} else {
							a.trayPrefErr = ""
						}
					}
				})
			})

			settingsCard(c, p, "外观", "挑一套配色和光感档位，点了立刻生效。", func() {
				a.themeChoiceCard(c, themeLx)
				a.themeChoiceCard(c, themeCinema)
				a.themeChoiceCard(c, themeGlass)
				a.lightSlider(c, p)
			})

			a.settingsTrayCard(c, p)
			a.settingsDesktopIconCard(c, p)

			settingsCard(c, p, "网络工具", "查看当前网络质量：延迟、抖动、下载和上传速度，结果只保存在本机。", func() {
				if settingsActionRow(c, p, "网络测速", "参考全球网测流程：延迟/抖动 → 多线程下载 → 多线程上传，带实时曲线与测速记录", "打开测速") {
					a.openNetSpeed()
				}
			})

			settingsCard(c, p, "本机", "文件落点。", func() {
				if settingsActionRow(c, p, "下载目录", downloadRoot, "打开目录") {
					if dir := strings.TrimSpace(downloadRoot); dir != "" {
						c.OpenURL("file:///" + strings.ReplaceAll(dir, `\`, "/"))
					}
				}
				ui.Divider(c).FillWidth()
				// 互传收到的文件落在软件目录的「互传文件」里，和下载目录分开，这里也留个入口。
				if settingsActionRow(c, p, "接收文件夹", shareIncomingDir(), "打开接收文件夹") {
					openShareIncomingDir(c)
				}
			})

			a.settingsUpdateCard(c, p)
			a.settingsAboutCard(c, p)
			a.settingsShareCardLink(c, p)
		})
	})
}

// settingsTrayCard 是参考 MoeKoe Music 补上的桌面驻留选项：关窗进托盘、
// 开机自启、启动时直接最小化。互传、下载和手机遥控都靠后台常驻，收进
// 托盘不会把它们停掉；正在播放的视频会像 macOS 关窗一样先暂停、记进度。
func (a *app) settingsTrayCard(c *ui.Context, p appPalette) {
	settingsCard(c, p, "启动与托盘", "关窗后继续留在托盘里跑，互传、下载和手机遥控不中断；从托盘菜单选「退出幕光匣」才真正退出。", func() {
		closeToTray := !a.preferences.CloseToTrayOff
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "关闭窗口时最小化到托盘").FontSize(13.5).Bold()
				ui.Text(c, "点窗口关闭按钮或按 Alt+F4 只收进托盘；正在播放的视频会暂停并保存进度。关闭后仍可从托盘图标、托盘菜单或再次双击桌面图标恢复主界面。").FontSize(11.5).TextColor(p.textFaint).Wrap()
			})
			if ui.Switch(c, &closeToTray).Label("关闭窗口时最小化到托盘").Changed() {
				a.preferences.CloseToTrayOff = !closeToTray
				if err := a.savePreferences(); err != nil {
					a.preferences.CloseToTrayOff = closeToTray
					a.trayPrefErr = "保存托盘设置失败：" + err.Error()
				} else {
					a.trayPrefErr = ""
				}
			}
		})
		ui.Divider(c).FillWidth()

		autoStart := a.preferences.AutoStart
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "开机自动启动").FontSize(13.5).Bold()
				ui.Text(c, "登录系统后自动启动幕光匣，启动项写在当前用户的登录启动项里，可在任务管理器的「启动」页随时关掉。").FontSize(11.5).TextColor(p.textFaint).Wrap()
			})
			if ui.Switch(c, &autoStart).Label("开机自动启动").Changed() {
				if err := a.setAutoStart(autoStart); err != nil {
					a.trayPrefErr = "设置开机自启失败：" + err.Error()
				} else {
					a.preferences.AutoStart = autoStart
					a.trayPrefErr = ""
					if err := a.savePreferences(); err != nil {
						a.trayPrefErr = "保存开机自启设置失败：" + err.Error()
					}
				}
			}
		})
		ui.Divider(c).FillWidth()

		startMin := a.preferences.StartMinimized
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "启动时最小化到托盘").FontSize(13.5).Bold()
				ui.Text(c, "手动打开或开机启动时直接把主界面留在托盘里，不弹窗口；手动打开时会提示「幕光匣已在后台运行」，点提示或托盘图标即可打开。").FontSize(11.5).TextColor(p.textFaint).Wrap()
			})
			if ui.Switch(c, &startMin).Label("启动时最小化到托盘").Changed() {
				a.preferences.StartMinimized = startMin
				if err := a.savePreferences(); err != nil {
					a.preferences.StartMinimized = !startMin
					a.trayPrefErr = "保存启动设置失败：" + err.Error()
				} else {
					a.trayPrefErr = ""
				}
			}
		})

		if a.trayErr != "" {
			ui.Text(c, "当前系统托盘不可用（"+a.trayErr+"），关闭窗口仍会直接退出。").FontSize(11.5).TextColor(p.textFaint).Wrap()
		}
		if a.trayPrefErr != "" {
			ui.Text(c, a.trayPrefErr).FontSize(11.5).TextColor(p.textFaint).Wrap()
		}
		ui.Text(c, "提示：程序在后台运行时 Windows 会锁住 幕光匣.exe，直接在资源管理器里复制同名文件会提示被占用。手动覆盖前请先从托盘退出幕光匣；也可以到下方「检查更新 → 选择新版程序」让幕光匣自动退出、覆盖并重启。").FontSize(11.5).TextColor(p.textFaint).Wrap()
	})
}

// settingsDesktopIconCard 提供手动创建/修复桌面图标。桌面图标可能因为
// 移动过安装目录、旧品牌升级或系统图标缓存而丢失/变白/指向旧程序，重新
// 生成 幕光匣.lnk 即可修复。
func (a *app) settingsDesktopIconCard(c *ui.Context, p appPalette) {
	settingsCard(c, p, "桌面图标", "在桌面创建「幕光匣」快捷方式；如果桌面图标丢失、仍指向旧位置或图标显示异常，点一下就会按当前运行的程序重建并刷新。", func() {
		if settingsActionRow(c, p, "桌面快捷方式", "创建或修复桌面「幕光匣」图标，指向当前运行的程序", "创建 / 修复图标") {
			a.createOrRepairDesktopIcon()
		}
		if a.desktopIconMsg != "" {
			ui.Text(c, a.desktopIconMsg).FontSize(11.5).TextColor(p.textFaint).Wrap()
		}
	})
}

// repairDesktopShortcutFunc 由测试替换，避免单测真的改用户桌面。
var repairDesktopShortcutFunc = repairCurrentDesktopShortcut

func (a *app) createOrRepairDesktopIcon() {
	if a.desktopIconBusy {
		return
	}
	a.desktopIconBusy = true
	a.desktopIconMsg = "正在创建 / 修复桌面图标…"
	repair := repairDesktopShortcutFunc
	finish := func(lnk string, err error) {
		a.desktopIconBusy = false
		if err != nil {
			a.desktopIconMsg = err.Error()
			return
		}
		if strings.TrimSpace(lnk) != "" {
			a.desktopIconMsg = "已创建 / 修复桌面图标：" + lnk
			return
		}
		a.desktopIconMsg = "已创建 / 修复桌面图标「幕光匣」，指向当前程序。"
	}
	if a.dispatch == nil {
		lnk, err := repair()
		finish(lnk, err)
		return
	}
	go func() {
		lnk, err := repair()
		a.dispatch(func() { finish(lnk, err) })
	}()
}

// settingsShareCardLink 是分享卡片二维码的落点：网盘分享来的片子自动用那条分享
// 链接、磁力任务来的用磁力，剩下这类普通源扫这里填的下载页；留空则用幕光匣自己的下载页。
func (a *app) settingsShareCardLink(c *ui.Context, p appPalette) {
	settingsCard(c, p, "分享卡片 · 二维码", "详情页/播放器点「分享」生成的卡片，二维码扫出来是下载页；网盘转存来的片子会自动换成那条分享链接，磁力任务来的换成磁力。", func() {
		before := a.preferences.SharePage
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.TextInput(c, &a.preferences.SharePage).Label("下载页链接").
				Placeholder("https://… 留空默认扫幕光匣 GitHub 下载页").
				FillWidth().Height(38).Submitted()
		})
		if strings.TrimSpace(a.preferences.SharePage) != before {
			if err := a.savePreferences(); err != nil {
				ui.Text(c, "保存失败："+err.Error()).FontSize(11.5).TextColor(p.textFaint)
			}
		}
		ui.Text(c, "只认 http/https 地址；留空时默认指向幕光匣自己的 GitHub 下载页，填了之后所有非网盘、非磁力的片子都扫它。").
			FontSize(11.5).TextColor(p.textFaint)
	})
}

// pinnedPeers 只挑手动连上的那几台。
func (a *app) pinnedPeers() []lsPeer {
	out := make([]lsPeer, 0, 4)
	for _, peer := range a.ls.peersNow() {
		if peer.Pinned {
			out = append(out, peer)
		}
	}
	return out
}
