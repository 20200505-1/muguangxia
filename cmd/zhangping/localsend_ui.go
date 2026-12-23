package main

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

// 互传页上的「附近的设备」：和极光妙传 / LocalSend 同一套协议，两边在同一个
// Wi-Fi 下就能互相看见、互相发。协议实现见 localsend.go。

// startLocalSend 开机把节点挂起来；开不起来只在卡片上说明原因，不影响别的。
// 上次关掉了「自动发现」就先不监听，省得白占着 53317。
func (a *app) startLocalSend() {
	a.ls.hooks = localSendHooks{
		Share:   &a.share,
		Request: a.lsRequestArrived,
		Done:    a.lsRequestGone,
	}
	a.lsOn = !a.preferences.LocalSendOff
	if !a.lsOn {
		return
	}
	if err := a.ls.start(a.userDataDir()); err != nil {
		a.ls.setError("附近设备起不来：" + err.Error())
	}
}

// setLocalSend 是「自动发现」那颗开关：关掉就连监听一起停，不留后台扫描。
func (a *app) setLocalSend() {
	on := a.lsOn
	a.preferences.LocalSendOff = !on
	if !on {
		a.lsScanning = false
		a.ls.stop()
		a.setNotice("附近的设备已关闭，不再搜索也不再占端口")
		_ = a.savePreferences()
		return
	}
	if err := a.ls.start(a.userDataDir()); err != nil {
		a.ls.setError("附近设备起不来：" + err.Error())
		a.setNotice("附近的设备没起来：" + err.Error())
		_ = a.savePreferences()
		return
	}
	a.lsScannedAt = time.Now()
	a.startNearbyScan()
	_ = a.savePreferences()
}

// dispatchUI 把后台协程里的界面改动送回 UI 线程；测试里 dispatch 是 nil，直接跑。
func (a *app) dispatchUI(fn func()) {
	dispatch := a.dispatch
	if dispatch == nil {
		fn()
		return
	}
	dispatch(fn)
}

// lsRequestArrived 是对方点了发送、等我们点头的那一刻。
func (a *app) lsRequestArrived(view lsPendingView) {
	a.dispatchUI(func() {
		if a.closed {
			return
		}
		a.lsReq = view
		a.setNotice(fmt.Sprintf("「%s」想发 %s 过来", view.Alias, lsFileSummary(view.Files, view.Total)))
		// 窗口不在前台时闪一下任务栏按钮，提醒有人正等着点「接受」。
		if a.windowReady && a.window != nil && !a.window.IsFocused() {
			a.window.FlashFrame(true)
		}
	})
}

// lsRequestGone 在这次请求被接受/拒绝/超时之后收起卡片；只收它自己那次，
// 免得同一台设备重试时旧请求的收尾把新请求的弹窗一起关掉。
func (a *app) lsRequestGone(id string) {
	a.dispatchUI(func() {
		if a.closed {
			return
		}
		if a.lsReq.ID == id {
			a.lsReq = lsPendingView{}
			if a.windowReady && a.window != nil {
				a.window.FlashFrame(false)
			}
		}
	})
}

// lsAnswer 是卡片上那两个按钮：接受才继续收。
func (a *app) lsAnswer(accept bool) {
	if !a.ls.Answer(accept) {
		a.lsReq = lsPendingView{}
		return
	}
	if accept {
		a.setNotice("已同意，正在接收")
	} else {
		a.setNotice("已拒绝这次传输")
	}
}

// lsSendTo 挑文件发给一台设备：挑完就丢到后台传，进度走互传那张卡。
func (a *app) lsSendTo(peer lsPeer) {
	a.pickFilesAsync("选择要发给「"+peer.Alias+"」的文件", func(paths []string, err error) {
		if err != nil {
			a.status = "选择文件失败：" + err.Error()
			return
		}
		if len(paths) == 0 {
			return
		}
		go func() {
			sendErr := a.ls.Send(peer, paths)
			a.dispatchUI(func() {
				if a.closed {
					return
				}
				if sendErr != nil {
					a.setNotice("发不到「" + peer.Alias + "」：" + sendErr.Error())
					return
				}
				a.setNotice(fmt.Sprintf("已发给「%s」：%d 个文件", peer.Alias, len(paths)))
			})
		}()
	})
}

// lsConnectDirect 走「直连」：不问组播，直接按填的地址要一张名片。
// 家里路由器挡组播、手机在别的网段、或者 53317 的组播收不到时，这条路都能通。
func (a *app) lsConnectDirect() {
	if a.lsDirectBusy {
		return
	}
	addr := strings.TrimSpace(a.lsDirect)
	if addr == "" {
		a.setNotice("先填手机的地址，比如 192.168.3.39")
		return
	}
	host, port := lsParseAddr(addr)
	a.lsDirectBusy = true
	go func() {
		peer, err := a.ls.probePeer(host, port)
		a.dispatchUI(func() {
			a.lsDirectBusy = false
			if a.closed {
				return
			}
			if err != nil {
				a.setNotice("连不上 " + addr + "：" + err.Error())
				return
			}
			a.lsDirect = ""
			a.setNotice("已连上「" + peer.Alias + "」，点右边发送文件")
		})
	}()
}

// lsParseAddr 认「192.168.3.39」「192.168.3.39:53317」「https://…:53317/」这几种写法。
func lsParseAddr(raw string) (string, int) {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimPrefix(raw, "https://")
	raw = strings.TrimPrefix(raw, "http://")
	raw = strings.TrimSuffix(raw, "/")
	if host, portStr, err := net.SplitHostPort(raw); err == nil {
		if port, err := strconv.Atoi(portStr); err == nil && port > 0 {
			return host, port
		}
		return host, lsPort
	}
	return raw, lsPort
}

// localSelectToggle 是「自动发现」那颗开关：正在传的时候先问一句，别一刀切断。
func (a *app) localSelectToggle() {
	if a.lsOn {
		a.lsConfirmOff = false
		a.setLocalSend()
		return
	}
	if _, busy := a.share.transferSnapshot(); busy || a.lsReq.ID != "" {
		a.lsOn = true
		a.lsConfirmOff = true
		a.setNotice("有文件正在传，关掉会中断")
		return
	}
	a.setLocalSend()
}

// startNearbyScan 是点「重新搜索」之后那一下：立刻给回话，别让人以为按钮坏了。
func (a *app) startNearbyScan() {
	if a.lsScanning {
		return
	}
	a.lsScanning = true
	a.lsScanUntil = time.Now().Add(1500 * time.Millisecond)
	a.lsScannedAt = time.Now()
	a.ls.scanAsync()
	if !a.ls.runningNow() {
		a.lsScanning = false
		if reason := a.ls.failure(); reason != "" {
			a.setNotice(reason)
		} else {
			a.setNotice("附近设备没启动起来")
		}
		return
	}
	a.setNotice("正在搜索附近的设备…")
}

// lsRestart 在端口被别人占了之类的失败之后，让用户手动再试一次。
func (a *app) lsRestart() {
	a.ls.stop()
	if err := a.ls.start(a.userDataDir()); err != nil {
		a.setNotice("互传还是起不来：" + err.Error())
		return
	}
	a.setNotice("互传已重新启动")
}

// localSendRequestCard 是有人要发东西过来时挡在最上面的那张卡。
func (a *app) localSendRequestCard(c *ui.Context, p appPalette) bool {
	view := a.lsReq
	if view.ID == "" {
		return false
	}
	card := ui.Column(c).FillWidth().MaxWidth(860).Padding(20).Gap(10).Radius(16)
	applyPane(card, p, p.surfaceMat)
	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, "有人要发文件过来").FontSize(15).Bold().Grow(1)
			ui.Text(c, lsFileSummary(view.Files, view.Total)).FontSize(12.5).TextColor(p.accent).Bold()
		})
		ui.Text(c, "「"+view.Alias+"」 · "+lsDeviceLabel(view.Alias, view.Model, view.Kind, view.IP)).
			FontSize(12.5).TextColor(p.textMuted).SingleLine()
		ui.Text(c, "同意之后文件会存进软件目录的「互传文件」文件夹，出现在下面「手机传过来的」里。").
			FontSize(12).TextColor(p.textFaint)
		ui.Row(c).FillWidth().Gap(10).Children(func() {
			if primaryButton(c, "接受").Clicked() {
				a.lsAnswer(true)
			}
			if glassButton(c, "拒绝").Clicked() {
				a.lsAnswer(false)
			}
		})
	})
	return true
}

// localSendRequestDialog 是挡在任何页面和播放页最上面的接收确认弹窗：别的
// 设备往幕光匣发文件时，不管当前停在首页、直播还是网站页都马上弹出来问一句，
// 不再只在互传页里等（停在别的页面时用户根本看不到，发送方还会收到「正在
// 处理另一个传输请求」）。互传页里本来就有那张页内卡，同一个请求不重复弹。
func (a *app) localSendRequestDialog(c *ui.Context) {
	view := a.lsReq
	if view.ID == "" {
		return
	}
	if a.player == nil && a.route() == routeShare {
		return
	}
	p := paletteFor(c)
	_, winH := c.Size()
	open := true
	panel := ui.DialogBase(c.Key("dlg-ls-request"), &open, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(460).MaxWidth(460).MaxHeight(max(float32(260), winH-32)).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)
		panel.Padding(dialogPad).Gap(12).Radius(dialogRadius)
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, "有人要发文件过来").FontSize(dialogTitleFontSize).Bold().Grow(1)
			ui.Text(c, lsFileSummary(view.Files, view.Total)).FontSize(13).TextColor(p.accent).Bold()
		})
		dialogLead(c, "「"+view.Alias+"」 · "+lsDeviceLabel(view.Alias, view.Model, view.Kind, view.IP))
		dialogLead(c, "同意之后文件会存进软件目录的「互传文件」文件夹，出现在互传页「手机传过来的」里。")
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			if glassButton(c, "打开接收文件夹").Clicked() {
				openShareIncomingDir(c)
			}
			ui.Box(c).Grow(1).PassThrough()
			if glassButton(c, "拒绝").Clicked() {
				a.lsAnswer(false)
			}
			if primaryButton(c, "接受").Clicked() {
				a.lsAnswer(true)
			}
		})
	})
	// 点遮罩或按 Esc 也算拒绝：别让发送方干等，也别让弹窗假装没被点过。
	if panel.Dismissed() {
		a.lsAnswer(false)
	}
}

func (a *app) localSendDeviceRow(c *ui.Context, p appPalette, peer lsPeer) {
	row := ui.Column(c).FillWidth().Padding(12, 14).Gap(6).Radius(12)
	applyInteractiveRow(row, p, 12, row.Hovered())
	row.Children(func() {
		ui.Row(c).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, peer.Alias).FontSize(13.5).Bold().SingleLine()
				label := lsDeviceLabel(peer.Alias, peer.Model, peer.Kind, peer.IP)
				if peer.Pinned {
					label = "直连 · " + label
				}
				ui.Text(c, label).FontSize(11).TextColor(p.textFaint).SingleLine()
			})
			if primaryButton(c, "发送文件").Clicked() {
				a.lsSendTo(peer)
			}
		})
	})
}
