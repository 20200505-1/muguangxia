package main

import (
	"github.com/egoist/mygo/ui"
)

// 无边框窗口后，DWM 画的那三个按钮没有了，这里自绘最小化 / 最大化 / 关闭，
// 悬浮与按下都跟 LxMine 一个脾气：底色淡入、图标提亮、按下轻微缩一下，不换色。
// 关闭按钮是唯一给红色的一个，和 Windows 的习惯一致。

var (
	iconWindowMinimize = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M6.5 12.5h11" fill="none" stroke="currentColor" stroke-width="2.05" stroke-linecap="round"/></svg>`))
	iconWindowMaximize = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="6.8" y="6.8" width="10.4" height="10.4" rx="1.6" fill="none" stroke="currentColor" stroke-width="1.95"/></svg>`))
	iconWindowRestore  = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="5.6" y="8.6" width="9.2" height="9.2" rx="1.4" fill="none" stroke="currentColor" stroke-width="1.85"/><path d="M8.8 8.6V7.2a1.4 1.4 0 0 1 1.4-1.4h7a1.4 1.4 0 0 1 1.4 1.4v7a1.4 1.4 0 0 1-1.4 1.4h-1.4" fill="none" stroke="currentColor" stroke-width="1.85"/></svg>`))
	iconWindowClose    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M6.5 6.5l11 11M17.5 6.5l-11 11" fill="none" stroke="currentColor" stroke-width="2.05" stroke-linecap="round"/></svg>`))
)

// windowChrome is the row of window buttons in the top-right corner of the
// window, above every page but the full screen player.
func (a *app) windowChrome(c *ui.Context) {
	if a.fullScreen || !a.windowReady || a.window == nil {
		return
	}
	ui.Overlay(c, func() {
		ui.Row(c.Key("window-chrome")).Absolute().Right(10).Top(9).Gap(6).Children(func() {
			a.windowChromeButton(c, "min", iconWindowMinimize, "最小化", func() {
				a.window.Minimize()
			})
			if a.window.IsMaximized() {
				a.windowChromeButton(c, "restore", iconWindowRestore, "向下还原", func() {
					a.window.Unmaximize()
				})
			} else {
				a.windowChromeButton(c, "max", iconWindowMaximize, "最大化", func() {
					a.window.Maximize()
				})
			}
			a.windowChromeButton(c, "close", iconWindowClose, "关闭", func() {
				a.window.Close()
			})
		})
	})
}

// winChromeSide 是窗口按钮的边长。原来是 40×32 的横条，符号到左右边缘
// 差 11、到上下边缘差 7，圆角框里看着就是歪的；改成正方形，四边留白
// 一致，和顶栏那几枚图标按钮用同一个 iconSlot 摆正。
const winChromeSide float32 = 32

func (a *app) windowChromeButton(c *ui.Context, key string, icon *ui.SVG, label string, action func()) {
	p := paletteFor(c)
	btn := ui.ButtonBase(c.Key("window-chrome-"+key)).Size(winChromeSide, winChromeSide).Radius(8).Padding(0).Center().
		Cursor(ui.CursorPointer).Label(label).Tooltip(label)
	hoverBG, hoverFG := ui.RGBA(255, 255, 255, 0.12), p.text
	if key == "close" {
		hoverBG, hoverFG = ui.RGBA(196, 43, 28, 0.95), ui.RGBA(255, 255, 255, 1)
	}
	bg, fg := ui.Transparent, p.textMuted
	if btn.Hovered() {
		bg, fg = hoverBG, hoverFG
	}
	btn.Background(btn.AnimateColor("bg", bg, animColor))
	// 按下时整块轻微缩一下，和侧栏、卡片一个手感。
	applyPressPose(btn).DrawOver(iconPaintAuto(icon, btn.AnimateColor("fg", fg, animColor)))
	if btn.Clicked() {
		action()
	}
}

