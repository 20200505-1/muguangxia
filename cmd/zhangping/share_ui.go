package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// shareGroupAutoOpenItems 是设备分组默认摊开的上限：超过就先折起来。
const shareGroupAutoOpenItems = 3

// 互传页：电脑这一头。左边不用管，手机在同一 Wi-Fi 下打开遥控页，
// 页面上就有「传文件」——手机传上来的落进收件目录，这里列出来的东西
// 手机上点一下就能下载。

// shareChanged 是清单变化后的回调：手机传上来一个文件，得在电脑上吭一声，
// 否则用户只能自己盯着列表。
func (a *app) shareChanged(change string, item shareItem) {
	msg := ""
	switch change {
	case "add:" + shareIn:
		msg = "手机传上来一个文件：" + item.Name
	case "remove:" + shareIn:
		msg = "已删除收件：" + item.Name
	}
	if msg == "" {
		return
	}
	dispatch := a.dispatch
	show := func() {
		if a.closed {
			return
		}
		a.setNotice(msg)
	}
	if dispatch == nil {
		show()
		return
	}
	dispatch(show)
}

// pickFilesAsync 是「挑几个文件」的通用动作：挑完回到 UI 线程再交出去。
// 发给手机、发给附近的设备都走它，标题各自不同。
func (a *app) pickFilesAsync(title string, done func(paths []string, err error)) {
	if a.closed || a.fileDialogOpen {
		return
	}
	pick := a.pickShareFiles
	if pick == nil {
		if a.window == nil {
			return
		}
		win := a.window
		pick = func() ([]string, error) {
			return mygo.Dialog.Open(mygo.OpenDialogOptions{
				Parent:   win,
				Title:    title,
				Multiple: true,
			})
		}
	}
	a.fileDialogOpen = true
	dispatch := a.dispatch
	run := func() {
		paths, err := pick()
		apply := func() {
			a.fileDialogOpen = false
			if a.closed {
				return
			}
			done(paths, err)
		}
		if dispatch == nil {
			apply()
		} else {
			dispatch(apply)
		}
	}
	if dispatch == nil {
		run()
	} else {
		go run()
	}
}

// pickShareFilesDialog 挑要发给手机的文件，可以多选、不限类型。
func (a *app) pickShareFilesDialog() {
	a.pickFilesAsync("选择要发给手机的文件（按住 Ctrl / Shift 可以多选）", func(paths []string, err error) {
		if err != nil {
			a.status = "选择文件失败：" + err.Error()
			return
		}
		a.addShareFiles(paths)
	})
}

// addShareFiles 把一批路径挂进「发给手机」。选择框和拖窗口都走这里，
// 这样一次拖一堆文件进来跟一次挑一堆文件是同一件事。
func (a *app) addShareFiles(paths []string) {
	added, skipped := 0, 0
	for _, path := range paths {
		// 拖进来的是文件夹就把里面一层文件都收下：手机端是逐个下载的，
		// 没必要求用户先自己挑一遍。
		if info, err := os.Stat(path); err == nil && info.IsDir() {
			entries, err := os.ReadDir(path)
			if err != nil {
				skipped++
				continue
			}
			for _, entry := range entries {
				if entry.IsDir() {
					continue
				}
				if a.addShareFile(filepath.Join(path, entry.Name())) {
					added++
				} else {
					skipped++
				}
			}
			continue
		}
		if a.addShareFile(path) {
			added++
		} else {
			skipped++
		}
	}
	switch {
	case added > 0 && skipped > 0:
		a.setNotice(fmt.Sprintf("加了 %d 个文件，%d 个没加（已在清单里或读不到）", added, skipped))
	case added > 0:
		a.setNotice(fmt.Sprintf("加了 %d 个文件，手机上「传文件」里就能下", added))
	case skipped > 0:
		a.setNotice("这些文件都已经在清单里了")
	}
}

func (a *app) addShareFile(path string) bool {
	if _, ok := a.share.hasPath(path, shareOut); ok {
		return false
	}
	if _, err := a.share.addOutgoing(path, ""); err != nil {
		return false
	}
	return true
}

// shareView 是互传页：先在后台把搜索状态收个尾，再画卡片。
// shareTwoColumnWidth 是互传页分两列的窗口宽度门槛。
// 再窄一点，两列各自不到 500，扫码段和文件行都会开始折行，不如单列。
const shareTwoColumnWidth float32 = 1180

func (a *app) shareView(c *ui.Context) {
	if a.lsScanning && time.Now().After(a.lsScanUntil) {
		a.lsScanning = false
		if peers := a.ls.peersNow(); len(peers) == 0 {
			a.setNotice("没搜到设备：手机和电脑要在同一个 Wi-Fi，手机上打开 LocalSend；也可以直接用下面的扫码链接")
		} else {
			a.setNotice(fmt.Sprintf("搜到 %d 台设备", len(peers)))
		}
	}
	outgoing := a.share.listByDir(shareOut)
	incoming := a.share.listByDir(shareIn)
	folder := shareIncomingDir()
	transfer, transferring := a.share.transferSnapshot()

	// 互传页开着就隔几秒再扫一遍附近，手机刚打开 App 也能自己冒出来。
	if a.lsOn && a.ls.runningNow() && time.Since(a.lsScannedAt) > 5*time.Second {
		a.lsScannedAt = time.Now()
		a.ls.scanAsync()
		c.After(1500 * time.Millisecond)
	}

	winW, _ := c.Size()
	p := paletteFor(c)
	// 窗口拉宽以后单列会挤在左边、右边空一大条，所以宽了就把「文件」挪到右列：
	// 左边是「手机怎么连上来」，右边是「传什么」，两边各占一半。
	twoCol := winW >= shareTwoColumnWidth

	ui.Scroll(c).Key("share-scroll").Label("局域网互传").Fill().Gap(14).
		ScrollbarStyle(appScrollbar).Children(func() {
		ui.Column(c).FillWidth().Padding(0, 6, 0, 0).Gap(14).Children(func() {
			if twoCol {
				ui.Row(c).FillWidth().Gap(14).AlignItems(ui.Start).Children(func() {
					ui.Column(c).Grow(1).MinWidth(0).Gap(14).Children(func() {
						a.localSendRequestCard(c, p)
						if transferring {
							a.shareTransferCard(c, p, transfer)
						}
						a.shareConnectCard(c, p)
					})
					ui.Column(c).Grow(1).MinWidth(0).Gap(14).Children(func() {
						a.shareFilesCard(c, p, outgoing, incoming, folder)
					})
				})
				return
			}
			a.localSendRequestCard(c, p)
			if transferring {
				a.shareTransferCard(c, p, transfer)
			}
			a.shareConnectCard(c, p)
			a.shareFilesCard(c, p, outgoing, incoming, folder)
		})
	})
	if transferring {
		// 传输中每 150ms 重画一次，进度和速度才是活的。
		c.After(150 * time.Millisecond)
	}
}

// shareTransferCard 是「正在传」那条：谁在传、传到哪、多快、还要多久。
func (a *app) shareTransferCard(c *ui.Context, p appPalette, transfer shareTransfer) {
	card := ui.Column(c).FillWidth().Padding(18).Gap(10).Radius(16)
	applyPane(card, p, p.surfaceMat)
	card.Children(func() {
		title := "手机正在传上来"
		switch transfer.Kind {
		case "down":
			title = "手机正在下载"
		case "ls-send":
			title = "正在发给「" + transfer.Peer + "」"
		case "ls-recv":
			title = "「" + transfer.Peer + "」正在传过来"
		}
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, title).FontSize(14).Bold().Grow(1)
			ui.Text(c, shareSpeedLabel(transfer.Speed)).FontSize(13).TextColor(p.accent).Bold()
		})
		ui.Text(c, transfer.Name).FontSize(12.5).TextColor(p.textMuted).SingleLine()
		ui.Progress(c, shareFraction(transfer)).FillWidth().Height(6).Radius(3).
			Background(p.divider).TextColor(p.accent).Label("传输进度")
		ui.Text(c, shareTransferLabel(transfer)).FontSize(11.5).TextColor(p.textFaint).SingleLine()
	})
}

// shareConnectCard 把「怎么跟手机连上」三种方式收在一张卡里：
// 附近的设备（装 App 的直连）、不装 App 的 FTP/WebDAV、扫码进遥控页。
func (a *app) shareConnectCard(c *ui.Context, p appPalette) {
	peers := a.ls.peersNow()
	card := ui.Column(c).FillWidth().Padding(20).Gap(10).Radius(16)
	applyPane(card, p, p.surfaceMat)
	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				near, pinned := 0, 0
				for _, peer := range peers {
					if peer.Pinned {
						pinned++
					} else {
						near++
					}
				}
				title := "手机连电脑"
				switch {
				case !a.lsOn:
				case a.lsScanning:
					title += " · 搜索中…"
				default:
					if near > 0 {
						title += fmt.Sprintf(" · 附近 %d 台", near)
					}
					if pinned > 0 {
						title += fmt.Sprintf(" · 直连 %d 台", pinned)
					}
				}
				ui.Text(c, title).FontSize(15).Bold()
				ui.Text(c, "同一个 Wi-Fi 下，下面三条路任挑一条。").
					FontSize(12).TextColor(p.textFaint)
			})
			if a.lsOn {
				label := "重新搜索"
				if a.lsScanning {
					label = "搜索中…"
				}
				if glassButton(c, label).Clicked() && !a.lsScanning {
					a.startNearbyScan()
				}
			}
		})

		// ① 扫码进遥控页：手机什么都不用装，最稳的一条，所以放最上面。
		a.remoteShareSection(c, p)

		ui.Divider(c).FillWidth()

		// ② 附近的设备：平时扫，不需要的时候一键关掉，省得一直占着端口和组播。
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, "附近的设备").FontSize(12.5).Bold().TextColor(p.textMuted).Grow(1)
			directLabel := "直连设置"
			if a.shareDirectOpen {
				directLabel = "收起直连"
			}
			if glassButton(c, directLabel).Clicked() {
				a.shareDirectOpen = !a.shareDirectOpen
			}
			ui.Text(c, "自动发现").FontSize(11.5).TextColor(p.textFaint)
			if ui.Switch(c, &a.lsOn).Label("自动发现附近的设备").Changed() {
				a.localSelectToggle()
			}
		})
		// 直连就展开在同一张卡里，不再把人送去设置页找输入框。
		if a.shareDirectOpen {
			a.shareDirectRows(c, p)
		}
		if a.lsConfirmOff {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
				ui.Text(c, "正在传文件，这时候关掉会中断。").
					FontSize(11.5).TextColor(p.warning).Grow(1)
				if glassButton(c, "取消").Clicked() {
					a.lsConfirmOff = false
				}
				if primaryButton(c, "仍要关闭").Clicked() {
					a.lsConfirmOff = false
					a.lsOn = false
					a.setLocalSend()
				}
			})
		} else if !a.lsOn {
			ui.Text(c, "关了：不找设备、不占 53317 端口，手机那边也看不到这台电脑。要用再打开。").
				FontSize(11.5).TextColor(p.textFaint)
		} else if len(peers) == 0 {
			ui.Column(c).FillWidth().Gap(2).Children(func() {
				ui.Text(c, "还没扫到：手机要在同一个 Wi-Fi（别用 4G/5G），路由器开「AP 隔离」也搜不到。").
					FontSize(11.5).TextColor(p.textFaint)
				ui.Text(c, "搜不到就直接用上面的扫码页，那条不依赖发现协议。").
					FontSize(11.5).TextColor(p.textFaint)
			})
		} else {
			for _, peer := range peers {
				a.localSendDeviceRow(c, p, peer)
			}
		}
		// 服务在跑但组播收不到，或者根本没起来：把原因摆出来，别让人对着空列表猜。
		if a.lsOn {
			if reason := a.ls.failure(); reason != "" {
				ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(10).Children(func() {
					ui.Text(c, reason).FontSize(11.5).TextColor(p.warning).Grow(1)
					if glassButton(c, "重试").Clicked() {
						a.lsRestart()
					}
				})
			}
		}

		ui.Divider(c).FillWidth()

		// ③ 不装 App 的 FTP / WebDAV
		a.lanShareSection(c, p)
	})
}

// shareDirectRows 是「直连」那一段：填对方 IP 直接连、不问组播，下面是连过的
// 设备。原来放在设置页里，现在收回互传页，用户在哪传文件就在哪配。
func (a *app) shareDirectRows(c *ui.Context, p appPalette) {
	ui.Text(c, "填对方的 IP 直接连，不问组播：LocalSend 首页能看到本机 IP，端口默认 53317。").
		FontSize(11.5).TextColor(p.textFaint)
	ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(10).Children(func() {
		ui.TextInput(c, &a.lsDirect).Label("直连地址").
			Placeholder("手机 IP，如 192.168.3.39").
			FillWidth().MaxWidth(320).Height(36).Submitted()
		label := "连接"
		if a.lsDirectBusy {
			label = "连接中…"
		}
		if primaryButton(c, label).Clicked() {
			a.lsConnectDirect()
		} else if a.lsDirectBusy {
			c.After(200 * time.Millisecond)
		}
	})
	pinned := a.pinnedPeers()
	if len(pinned) == 0 {
		ui.Text(c, "还没连过直连设备。").FontSize(11.5).TextColor(p.textFaint)
		return
	}
	for _, peer := range pinned {
		a.localSendDeviceRow(c, p, peer)
	}
}

// remoteShareSection 是「扫码进遥控页」那一段：二维码、地址、复制。搜不到
// 附近设备时就是靠这条链接把文件传过去，所以开关也放在这一段里，不用再
// 跑去别的页找。
func (a *app) remoteShareSection(c *ui.Context, p appPalette) {
	// 先把网卡重扫一遍：手机换了 Wi-Fi、电脑插了网线，二维码上那串地址
	// 得当场跟上，不然扫出来的是一个已经不在的地址。上次那台手机所在的
	// 网段优先——手机大概率还在那个网里；人手工挑过地址就不抢了。
	prefer := ipPrefix24(a.preferences.RemoteClient)
	if a.remoteManualHost != "" {
		prefer = ""
	}
	a.remote.refreshHosts(prefer)
	addr := a.remote.address()
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
		ui.Text(c, "扫码进遥控页").FontSize(12.5).Bold().TextColor(p.textMuted).Grow(1)
		ui.Text(c, "手机遥控").FontSize(11.5).TextColor(p.textFaint)
		if ui.Switch(c, &a.remoteEnabled).Label("互传页的手机遥控开关").Changed() {
			a.setRemoteEnabled()
		}
	})
	ui.Text(c, "手机不用装 App，扫一下就能传文件。").
		FontSize(11.5).TextColor(p.textFaint)

	switch {
	case !a.remoteEnabled:
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, "手机遥控关着：打开右边那颗开关，手机上就能扫码进来。").
				FontSize(11.5).TextColor(p.warning).Grow(1)
			if glassButton(c, "现在打开").Clicked() {
				a.remoteEnabled = true
				a.setRemoteEnabled()
			}
		})
		return
	case addr == "":
		// 开着却给不出地址：把真实原因摆出来，别让人以为是自己没开。
		reason := a.remote.failure()
		if reason == "" {
			reason = "遥控服务还没起来，端口可能被别的软件占着。"
		}
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, "遥控页没开起来："+reason).FontSize(11.5).TextColor(p.warning).Grow(1)
			if glassButton(c, "重试").Clicked() {
				if err := a.startRemoteListening(); err != nil {
					a.setNotice("遥控服务没起来：" + err.Error())
				} else {
					a.setNotice("遥控页已开起来，可以扫码了")
				}
			}
		})
		return
	}

	ui.Row(c).FillWidth().Wrap().Gap(12).AlignItems(ui.Center).Children(func() {
		if qr := a.remoteQRImage(addr); qr != nil {
			ui.Box(c).Padding(4).Background(ui.RGBA(255, 255, 255, 1)).Radius(8).Children(func() {
				ui.Image(c, qr).Size(76, 76)
			})
		}
		ui.Column(c).Grow(1).MinWidth(150).Gap(3).Children(func() {
			ui.Text(c, "手机扫码，或把地址打到浏览器里。").
				FontSize(11).TextColor(p.textFaint)
			ui.Text(c, addr).FontSize(11.5).TextColor(p.textMuted).SingleLine().Selectable()
			// 扫了没反应时，先看这里有没有设备：有就说明网络通了，
			// 一台都没有就是手机根本没到这台电脑（不同 Wi-Fi / AP 隔离 / 防火墙）。
			a.remoteDeviceChips(c, p)
			ui.Row(c).Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
				if glassButton(c, "复制地址").Clicked() {
					mygo.Clipboard.WriteText(addr)
					a.setNotice("地址已复制")
				}
				trouble := "连不上？"
				if a.remoteShowHelp {
					trouble = "收起"
				}
				if glassButton(c, trouble).Clicked() {
					a.remoteShowHelp = !a.remoteShowHelp
				}
				if hosts := a.remote.hostsNow(); len(hosts) > 1 {
					label := "换个地址"
					if a.remoteShowHosts {
						label = "收起地址"
					}
					if glassButton(c, label).Clicked() {
						a.remoteShowHosts = !a.remoteShowHosts
					}
				}
			})
		})
	})
	if a.remoteShowHosts {
		ui.Row(c).FillWidth().Wrap().Gap(6).AlignItems(ui.Center).Children(func() {
			for _, host := range a.remote.hostsNow() {
				label := fmt.Sprintf("%s · %s", host.IP, remoteHostKindLabel(host.Kind))
				if host.IP == a.remote.currentHost() {
					if primaryButton(c, label).Clicked() {
						a.remotePickHost(host.IP)
					}
				} else if glassButton(c, label).Clicked() {
					a.remotePickHost(host.IP)
				}
			}
		})
	}
	if a.remoteShowHelp {
		a.remoteHelpNotes(c, p)
	}
}

// remoteHelpNotes 是「扫了打不开」时的排查清单。这里能给的都写清楚：
// 这台电脑在哪个网段、手机该连哪个网、门口被谁挡着，省得来回猜。
func (a *app) remoteHelpNotes(c *ui.Context, p appPalette) {
	hosts := a.remote.hostsNow()
	nets := make([]string, 0, len(hosts))
	for _, host := range hosts {
		nets = append(nets, fmt.Sprintf("%s（%s）", host.IP, remoteHostKindLabel(host.Kind)))
	}
	lines := []string{
		"手机要连同一个 Wi-Fi：这台电脑现在在 " + strings.Join(nets, "、") + "。手机用 4G/5G 或者连了别的 Wi-Fi 都进不来。",
		"路由器开了「AP 隔离」也进不来：同一 Wi-Fi 下设备互相看不见，扫码只会转圈。",
		"电脑上开着别的安全软件/防火墙时，允许幕光匣走专用网络和公用网络。",
		"上面几行都对还是不行，点「换个地址」挑另一个网段试试——多网卡（网线 + Wi-Fi）时手机常常只在一个网里。",
	}
	// 只用一层淡底，不再套一层描边——卡片里再描边就是框里套框。
	ui.Column(c).FillWidth().Padding(10, 12).Gap(4).Radius(10).
		Background(p.surfaceSubtle).Children(func() {
		for _, line := range lines {
			ui.Text(c, "· "+line).FontSize(11).TextColor(p.textMuted)
		}
	})
}

// openShareIncomingDir 在资源管理器里打开收件文件夹「互传文件」。
// 还没收到过东西时目录可能还没建，先建出来再开，不然会报找不到。
func openShareIncomingDir(c *ui.Context) {
	dir := shareIncomingDir()
	_ = os.MkdirAll(dir, 0o755)
	c.OpenURL("file:///" + strings.ReplaceAll(dir, `\`, "/"))
}

// shareFilesCard 把「发给手机」和「手机传过来的」合在一张卡里，中间一条线分开。
func (a *app) shareFilesCard(c *ui.Context, p appPalette, outgoing, incoming []shareItem, folder string) {
	card := ui.Column(c).FillWidth().Padding(20).Gap(10).Radius(16)
	applyPane(card, p, p.surfaceMat)
	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "文件").FontSize(15).Bold()
				ui.Text(c, "往手机发、从手机收，都在这张卡里。").
					FontSize(12).TextColor(p.textFaint)
			})
			if primaryButton(c, "添加文件").Clicked() {
				a.pickShareFilesDialog()
			}
		})

		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Text(c, "发给手机").FontSize(12.5).Bold().TextColor(p.textMuted).Grow(1)
			if len(outgoing) > 0 {
				ui.Text(c, fmt.Sprintf("%d 个", len(outgoing))).FontSize(11.5).TextColor(p.textFaint)
			}
		})
		if len(outgoing) == 0 {
			ui.Text(c, "还没加文件：点右上「添加文件」可以一次挑多个（按住 Ctrl / Shift），也可以把一堆文件或整个文件夹直接拖进这个窗口。").
				FontSize(11.5).TextColor(p.textFaint)
		}
		for _, item := range outgoing {
			a.shareOutRow(c, p, item)
		}

		ui.Divider(c).FillWidth()

		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "手机传过来的").FontSize(12.5).Bold().TextColor(p.textMuted)
				ui.Text(c, folder).FontSize(11).TextColor(p.textFaint).SingleLine()
			})
			if glassButton(c, "打开接收文件夹").Clicked() {
				openShareIncomingDir(c)
			}
		})
		if len(incoming) == 0 {
			ui.Text(c, "手机还没传东西过来：用 FTP / WebDAV 接进来，或者手机扫上面的码、在遥控页最下面「传文件」都行。").
				FontSize(11.5).TextColor(p.textFaint)
		}
		// 一台手机一次传十张截图是常事，按设备分成可折叠的组，
		// 不然页面上全是一模一样的行，找不到别的东西。
		for _, group := range groupShareByDevice(incoming) {
			a.shareDeviceGroupSection(c, p, group)
		}
	})
}

// remoteDeviceChips 是地址下面那排「哪几台设备连进来了」。一台手机一个牌子，
// 按这块地方实际有多宽摆一到三列，连着超过五分钟的标「在线」。
func (a *app) remoteDeviceChips(c *ui.Context, p appPalette) {
	clients := a.remote.clientsNow()
	if len(clients) == 0 {
		ui.Text(c, "还没有手机连进来过").FontSize(11).TextColor(p.warning)
		return
	}
	width := a.shareContentWidth(c) - 92 - 10 // 减掉二维码那一列，再留一点余量
	cols := shareChipColumns(width)
	gap := float32(8)
	colW := (width - gap*float32(cols-1)) / float32(cols)
	switch {
	case colW > 240:
		colW = 240
	case colW < 110:
		colW = 110
	}
	now := time.Now()
	// 用 Wrap 而不是自己算行：宽度估歪了也就是少摆一个，不会顶出卡片外面。
	ui.Row(c).FillWidth().Wrap().Gap(gap).AlignItems(ui.Start).Children(func() {
		for _, client := range clients {
			chip := ui.Column(c).Width(colW).Padding(7, 9).Gap(1).Radius(8)
			chip.Background(p.surfaceInner)
			chip.Children(func() {
				ui.Text(c, client.Label).FontSize(11.5).Bold().TextColor(p.text).SingleLine()
				online := now.Sub(client.At) < 5*time.Minute
				// 在线亮绿点、离线灰点：名字下面那行原来只写「在线」两个字，
				// 要多看两个字才知道，点上去一眼就分得清。
				dotColor := p.textFaint
				meta := client.IP + " · " + client.At.Format("15:04")
				if online {
					dotColor = p.success
					meta = client.IP + " · 在线"
				}
				ui.Row(c).Gap(4).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Size(6, 6).Radius(3).Background(dotColor).PassThrough()
					ui.Text(c, meta).FontSize(10.5).TextColor(p.textFaint).SingleLine()
				})
			})
		}
	})
}

// shareChipColumns 按可用宽度决定摆一列、两列还是三列。
func shareChipColumns(width float32) int {
	switch {
	case width >= 560:
		return 3
	case width >= 340:
		return 2
	default:
		return 1
	}
}

// shareContentWidth 估一下互传页里一张卡能有多宽：两列时是半屏，单列时接近整屏。
// 这些数字是照 64 宽的图标侧栏量出来的，只用来决定摆几个牌子，估大了 Wrap 会自己折行。
func (a *app) shareContentWidth(c *ui.Context) float32 {
	winW, _ := c.Size()
	if winW >= shareTwoColumnWidth {
		return (winW-122)/2 - 40
	}
	return winW - 151
}

// shareDeviceGroup 是「手机传过来的」按来源设备归好的一摞。
type shareDeviceGroup struct {
	Key    string // 设备+IP，原样当分组键
	Items  []shareItem
	Newest time.Time
}

func groupShareByDevice(items []shareItem) []shareDeviceGroup {
	var groups []shareDeviceGroup
	index := make(map[string]int, 4)
	for _, item := range items {
		key := strings.TrimSpace(item.From)
		if key == "" {
			key = "没留型号的设备"
		}
		at, ok := index[key]
		if !ok {
			at = len(groups)
			index[key] = at
			groups = append(groups, shareDeviceGroup{Key: key})
		}
		groups[at].Items = append(groups[at].Items, item)
		if item.At.After(groups[at].Newest) {
			groups[at].Newest = item.At
		}
	}
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].Newest.After(groups[j].Newest) })
	return groups
}

// shareDeviceExpanded 决定一组是展开还是收着：用户点过就听用户的，
// 没点过时文件不多就摊开，一大摞先折起来。
func (a *app) shareDeviceExpanded(group shareDeviceGroup) bool {
	if open, ok := a.shareGroupOpen[group.Key]; ok {
		return open
	}
	return len(group.Items) <= shareGroupAutoOpenItems
}

func (a *app) toggleShareDevice(group shareDeviceGroup) {
	if a.shareGroupOpen == nil {
		a.shareGroupOpen = make(map[string]bool, 4)
	}
	a.shareGroupOpen[group.Key] = !a.shareDeviceExpanded(group)
}

func (a *app) shareDeviceGroupSection(c *ui.Context, p appPalette, group shareDeviceGroup) {
	open := a.shareDeviceExpanded(group)
	name, addr := splitDeviceFrom(group.Key)
	header := ui.Row(c).FillWidth().Padding(10, 12).Gap(10).Radius(10).AlignItems(ui.Center)
	header.Background(p.surfaceSubtle)
	header.Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(c, name).FontSize(12.5).Bold().TextColor(p.text).SingleLine()
				ui.Text(c, fmt.Sprintf("%d 个文件", len(group.Items))).FontSize(11).TextColor(p.textFaint)
			})
			if open {
				if addr != "" {
					ui.Text(c, addr).FontSize(11).TextColor(p.textFaint).SingleLine()
				}
			} else {
				ui.Text(c, "最新："+group.Items[0].Name+" · "+shareWhen(group.Items[0].At)).
					FontSize(11).TextColor(p.textFaint).SingleLine()
			}
		})
		label := "展开"
		if open {
			label = "收起"
		}
		if glassButton(c, label).Clicked() {
			a.toggleShareDevice(group)
		}
	})
	if !open {
		return
	}
	for _, item := range group.Items {
		a.shareInRow(c, p, item, true)
	}
}

// splitDeviceFrom 把「华为 ELS-AN00 · 192.168.3.4」拆成名字和地址两截。
func splitDeviceFrom(from string) (name, addr string) {
	if i := strings.LastIndex(from, " · "); i > 0 {
		return from[:i], from[i+len(" · "):]
	}
	return from, ""
}

// shareNoteField 是每行下面那格标注：改完回车就存，手机上跟着文件名显示。
// 输入框默认跟主题最底层的 surface 一个色，落在这一行的浅色玻璃卡上像贴了块黑胶布，
// 所以换成卡里那层内衬色、边框跟着卡片走。
func (a *app) shareNoteField(c *ui.Context, p appPalette, item shareItem) {
	note := item.Note
	input := ui.TextInput(c.Key("share-note-"+item.ID), &note).Label("标注").
		Placeholder("给这个文件加个标注，手机上能看到").FillWidth().Height(34).FontSize(12.5).
		TextColor(p.text).PlaceholderColor(p.textFaint).
		Background(p.surfaceInner).Border(1, p.border)
	if input.Submitted() || input.Changed() {
		if strings.TrimSpace(note) != item.Note {
			a.share.setNote(item.ID, note)
		}
	}
}

func (a *app) shareOutRow(c *ui.Context, p appPalette, item shareItem) {
	row := ui.Column(c).FillWidth().Padding(12, 14).Gap(8).Radius(12)
	applyInteractiveRow(row, p, 12, row.Hovered())
	row.Children(func() {
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, item.Name).FontSize(13.5).Bold().SingleLine()
				ui.Text(c, item.sizeLabel()+" · 加入于 "+shareWhen(item.At)).
					FontSize(11).TextColor(p.textFaint).SingleLine()
			})
			if glassButton(c, "所在文件夹").Clicked() {
				c.OpenURL("file:///" + strings.ReplaceAll(shareParentDir(item.Path), `\`, "/"))
			}
			if glassButton(c, "移除").Clicked() {
				if _, err := a.share.remove(item.ID); err != nil {
					a.status = "移除失败：" + err.Error()
				} else {
					a.setNotice("已从清单移除，文件还在原处")
				}
			}
		})
		a.shareNoteField(c, p, item)
	})
}

func (a *app) shareInRow(c *ui.Context, p appPalette, item shareItem, inGroup bool) {
	row := ui.Column(c).FillWidth().Padding(12, 14).Gap(8).Radius(12)
	applyInteractiveRow(row, p, 12, row.Hovered())
	row.Children(func() {
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, item.Name).FontSize(13.5).Bold().SingleLine()
				meta := item.sizeLabel() + " · " + shareWhen(item.At)
				// 分组标题已经写了是哪台设备，行里就不用再重复一遍。
				if item.From != "" && !inGroup {
					meta += " · 来自 " + item.From
				}
				ui.Text(c, meta).FontSize(11).TextColor(p.textFaint).SingleLine()
			})
			if glassButton(c, "打开").Clicked() {
				c.OpenURL("file:///" + strings.ReplaceAll(item.Path, `\`, "/"))
			}
			// 收件目录里的东西删了就是真没了：按两下才算数。
			if a.armedDangerButtonCompact(c, "share:"+item.ID, "删除", "再点一次删除") {
				if _, err := a.share.remove(item.ID); err != nil {
					a.status = "删除失败：" + err.Error()
				}
			}
		})
		a.shareNoteField(c, p, item)
	})
}

func shareParentDir(path string) string {
	if i := strings.LastIndexAny(path, `\/`); i > 0 {
		return path[:i]
	}
	return path
}

// shareFraction 只在知道总大小时才有进度，上传拿不到长度就画个 0 的空条。
func shareFraction(transfer shareTransfer) float64 {
	if transfer.Total <= 0 {
		return 0
	}
	frac := float64(transfer.Done) / float64(transfer.Total)
	if frac > 1 {
		return 1
	}
	return frac
}

// shareTransferLabel 写「已传 120 MB / 1.2 GB · 剩 8 秒」，总大小未知时省掉后半截。
func shareTransferLabel(transfer shareTransfer) string {
	done := humanBytes(transfer.Done)
	if transfer.Total <= 0 {
		return done + " · 总大小未知"
	}
	text := done + " / " + humanBytes(transfer.Total)
	if remain := shareRemaining(transfer); remain > 0 {
		text += " · 剩 " + shareDurationLabel(remain)
	}
	return text
}

// shareRemaining 返回还要多久；速度没起来或已经传完就返回 0。
func shareRemaining(transfer shareTransfer) time.Duration {
	if transfer.Speed <= 0 || transfer.Total <= 0 || transfer.Done >= transfer.Total {
		return 0
	}
	seconds := float64(transfer.Total-transfer.Done) / transfer.Speed
	if seconds < 1 {
		seconds = 1
	}
	return time.Duration(seconds * float64(time.Second))
}

func shareDurationLabel(d time.Duration) string {
	secs := int(d.Seconds())
	if secs < 60 {
		return fmt.Sprintf("%d 秒", secs)
	}
	return fmt.Sprintf("%d 分 %02d 秒", secs/60, secs%60)
}

// shareSpeedLabel 把字节/秒说成 26.4 MB/s，还没测出来时给个占位。
func shareSpeedLabel(speed float64) string {
	if speed <= 0 {
		return "计算速度中…"
	}
	return humanBytes(int64(speed)) + "/s"
}
