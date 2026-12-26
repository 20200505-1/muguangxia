package main

import (
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// 互传页上的「局域网共享」：不装任何 App，手机文件管理器直接连上来。
// 服务本身在 lanshare.go / lanshare_ftp.go。

// startLanShare 开机按上次的选择把共享挂起来；没开就什么都不做。
func (a *app) startLanShare() {
	a.lanShareOn = a.preferences.LanShareOn
	a.lanShareWrite = a.preferences.LanShareWrite
	if !a.lanShareOn {
		return
	}
	if err := a.lan.start(shareIncomingDir(), a.lanShareWrite, &a.share); err != nil {
		a.status = "局域网共享没起来：" + err.Error()
	}
}

// lanShareIP 挑一个手机连得上的地址：优先用遥控页里选过的那块网卡。
func (a *app) lanShareIP() string {
	hosts := lanHosts()
	if len(hosts) == 0 {
		return ""
	}
	if want := a.preferences.RemoteHost; want != "" {
		for _, host := range hosts {
			if host.IP == want {
				return host.IP
			}
		}
	}
	return hosts[0].IP
}

// setLanShare 是卡片上那颗总开关：开就起 FTP + WebDAV，关就彻底停掉端口。
func (a *app) setLanShare() {
	on := a.lanShareOn
	a.preferences.LanShareOn = on
	a.preferences.LanShareWrite = a.lanShareWrite
	if !on {
		a.lan.stop()
		a.setNotice("局域网共享已关闭，手机连不上了")
		_ = a.savePreferences()
		return
	}
	if err := a.lan.start(shareIncomingDir(), a.lanShareWrite, &a.share); err != nil {
		a.setNotice("局域网共享没起来：" + err.Error())
	} else {
		status := a.lan.status()
		if addr := lanShareURL(a.lanShareIP(), status.FTPPort, false); addr != "" {
			a.setNotice("局域网共享已开启：" + addr)
		} else {
			a.setNotice("局域网共享已开启，但这台电脑没有局域网地址")
		}
	}
	_ = a.savePreferences()
}

// setLanShareWrite 切「手机能不能传上来」：读的时候只让看不让改。
func (a *app) setLanShareWrite() {
	write := a.lanShareWrite
	a.preferences.LanShareWrite = write
	a.lan.setWritable(write)
	if write {
		a.setNotice("手机可以传文件上来了")
	} else {
		a.setNotice("共享改成只读：手机只能看、只能下载")
	}
	_ = a.savePreferences()
}

// lanShareSection 是「手机连电脑」卡里的第二段：不装 App 的 FTP / WebDAV。
// 打开之后整块换成绿色底，一眼能看出「当前开着」；地址平时收起来，要用再展开。
func (a *app) lanShareSection(c *ui.Context, p appPalette) {
	status := a.lan.status()
	box := ui.Column(c).FillWidth().Padding(12).Gap(8).Radius(12)
	if status.Running {
		box.Background(p.successSoft).Border(1, p.successBorder)
	} else {
		box.Background(p.surfaceSubtle).Border(1, p.border)
	}
	box.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(c, "不装 App：FTP / WebDAV").FontSize(12.5).Bold().TextColor(p.textMuted)
					if status.Running {
						ui.Text(c, "开着").FontSize(11).Bold().TextColor(p.successText)
					}
				})
				ui.Text(c, "手机文件管理器加个服务器就行，苹果安卓都认。").
					FontSize(11.5).TextColor(p.textFaint)
			})
			if status.Running {
				label := "展开地址"
				if a.lanShareOpen {
					label = "收起"
				}
				if glassButton(c, label).Clicked() {
					a.lanShareOpen = !a.lanShareOpen
				}
			}
			if !status.Running {
				if primaryButton(c, "打开共享").Clicked() {
					a.lanShareOn = true
					a.setLanShare()
					a.lanShareOpen = true
				}
			} else if glassButton(c, "关闭").Clicked() {
				a.lanShareOn = false
				a.lanShareOpen = false
				a.setLanShare()
			}
		})

		if !status.Running {
			if status.Err != "" {
				ui.Text(c, status.Err).FontSize(11.5).TextColor(p.warning)
			}
			return
		}
		if !a.lanShareOpen {
			return
		}

		ip := a.lanShareIP()
		if ip == "" {
			ui.Text(c, "这台电脑现在没有局域网地址，手机连不上：先连上 Wi-Fi 或网线。").
				FontSize(11.5).TextColor(p.warning)
			return
		}
		a.lanShareAddrRow(c, p, "FTP", lanShareURL(ip, status.FTPPort, false))
		a.lanShareAddrRow(c, p, "WebDAV", lanShareURL(ip, status.HTTPPort, true))
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Text(c, "允许传上来").FontSize(11.5).TextColor(p.textMuted)
			ui.Switch(c, &a.lanShareWrite).Label("允许手机传上来").Changed()
			if a.lanShareWrite != status.Writable {
				a.setLanShareWrite()
			}
			ui.Text(c, a.lanShareHint(ip)).FontSize(11).TextColor(p.textFaint).Grow(1).SingleLine()
			if glassButton(c, "打开目录").Clicked() {
				c.OpenURL("file:///" + strings.ReplaceAll(status.Root, `\`, "/"))
			}
		})
	})
}

// lanShareAddrRow 是一行「类型 + 地址 + 复制」。
func (a *app) lanShareAddrRow(c *ui.Context, p appPalette, kind, addr string) {
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
		ui.Text(c, kind).FontSize(11.5).TextColor(p.textMuted).Width(58)
		ui.Text(c, addr).FontSize(12.5).TextColor(p.text).Grow(1).SingleLine()
		if glassButton(c, "复制").Clicked() {
			mygo.Clipboard.WriteText(addr)
			a.setNotice(kind + " 地址已复制")
		}
	})
}

// lanShareHint 是地址下面那行小字：怎么填、换网段试哪个。一行能扫完就够了。
func (a *app) lanShareHint(ip string) string {
	hint := "手机上在文件管理器里添加上面的地址，账号密码随便填。"
	if hosts := lanHosts(); len(hosts) > 1 {
		others := make([]string, 0, len(hosts)-1)
		for _, host := range hosts {
			if host.IP != ip {
				others = append(others, host.IP)
			}
		}
		if len(others) > 0 {
			hint += " 手机在别的网段就换成 " + strings.Join(others, "、") + "。"
		}
	}
	return hint
}
