package main

import (
	"github.com/egoist/mygo/ui"
)

// 网站页那几个按钮改成图标：一行放得下，字也不必挤成「线…」。图标本身是
// SVG，跟着字体缩放一起走，安卓平板和电视盒子那两档也能直接放大用。

var (
	iconWebBack   = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M17.1 4.8L6.9 12l10.2 7.2" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round"/></svg>`))
	iconWebStop   = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M5.2 5.2l13.6 13.6M18.8 5.2L5.2 18.8" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round"/></svg>`))
	iconWebReload = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M19.6 12a7.6 7.6 0 1 1-2.8-5.9" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round"/><path d="M19.9 3.9v5.1h-5.1" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round"/></svg>`))
	iconWebGo     = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M4.4 12h15.2M12.2 4.9L19.4 12l-7.2 7.1" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round" stroke-linejoin="round"/></svg>`))
	iconWebFit    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M4.5 12h15M8 8.2L4.2 12 8 15.8M16 8.2L19.8 12 16 15.8" fill="none" stroke="currentColor" stroke-width="2.05" stroke-linecap="round" stroke-linejoin="round"/></svg>`))
	iconWebDNS    = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M13.2 4.8L7.6 13.2h4l-.8 7 5.6-8.8h-4l.8-6.6z" fill="none" stroke="currentColor" stroke-width="1.95" stroke-linejoin="round"/></svg>`))
	iconWebStar   = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M12 4.3l2.4 4.9 5.4.8-3.9 3.8.9 5.4-4.8-2.5-4.8 2.5.9-5.4-3.9-3.8 5.4-.8z" fill="none" stroke="currentColor" stroke-width="1.95" stroke-linejoin="round"/></svg>`))
	iconWebStarOn = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M12 4.3l2.4 4.9 5.4.8-3.9 3.8.9 5.4-4.8-2.5-4.8 2.5.9-5.4-3.9-3.8 5.4-.8z" fill="currentColor" stroke="currentColor" stroke-width="1.95" stroke-linejoin="round"/></svg>`))
	iconWebUser   = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12" cy="8.4" r="3.2" fill="none" stroke="currentColor" stroke-width="1.95"/><path d="M5.6 19.4c1.3-3.2 3.6-4.7 6.4-4.7s5.1 1.5 6.4 4.7" fill="none" stroke="currentColor" stroke-width="1.95" stroke-linecap="round"/></svg>`))
	// iconWebCloseWide 是给圆钮用的「×」：公共的 iconClose 只画在 viewBox
	// 正中一小块，塞进 28px 的圆里显得又小又空；这个铺到 4.8..19.2，
	// 同样的外框看着才和旁边的箭头一般大。
	iconWebCloseWide = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M4.8 4.8l14.4 14.4M19.2 4.8L4.8 19.2" fill="none" stroke="currentColor" stroke-width="2.1" stroke-linecap="round"/></svg>`))
)

// iconGlyph 给出按钮边长对应的符号边长。全软件只认这一条规定：符号的墨水
// 大小只跟按钮多大有关，跟写在哪个页面无关——28 的圆钮一律 16、边上留 6，
// 34 的 18、留 8，20 的 12、留 4。四边留白永远是整数，缩放到别的档位也一样。
func iconGlyph(side float32) float32 {
	switch {
	case side >= 40:
		return 26
	case side >= 36:
		return 24
	case side >= 32:
		return 22
	case side >= 27:
		return 20
	case side >= 22:
		return 16
	case side >= 18:
		return 13
	}
	return 10
}

// iconPaintAuto 是图标按钮唯一的画法：符号边长由按钮自己决定（iconGlyph），
// 调用处只报图标和颜色。全软件的图标按钮一律走这个，省得每处各写一个数字，
// 写着写着就 13、14、15、16 全冒出来了。留白按按钮的 border box 现算、
// 不经过中间盒子，否则符号会被内缩一两个像素、看着发歪。
func iconPaintAuto(ico *ui.SVG, color ui.Color) func(p *ui.Painter, r ui.Rect) {
	return func(p *ui.Painter, r ui.Rect) {
		if ico == nil || r.W <= 0 || r.H <= 0 {
			return
		}
		s := iconGlyph(min(r.W, r.H))
		p.Icon(ico, ui.Rect{
			X: r.X + (r.W-s)/2,
			Y: r.Y + (r.H-s)/2,
			W: s,
			H: s,
		}, color)
	}
}

// uiHitSide 给出按钮的点击边长。鼠标端可以紧一点；到了窄窗口（平板竖屏、
// 手机、电视盒子的遥控焦点）就得给手指和方向键留够地方，否则点不中。
// 宽屏这一档跟地址栏里那几枚（后退、打开、清空、语音）取同一个 32，整条顶栏
// 的圆钮直径、图标 22、边缘留白 5 就完全是一套了。
func webHitSide(pageW float32) (side, iconSide float32) {
	switch {
	case pageW < 760:
		return 38, 19
	case pageW < 1080:
		return 33, 17
	}
	return 32, 22
}

// webIconButton 画一个只有图标的按钮，说明全靠悬停提示。active 用来表示
// 开关已生效（收藏、适应宽度、DNS 已优化），亮起来就够，不换文字。
//
// bare 是窄窗口顶栏那一档：不铺底框，指上去只把符号提亮。底下没有圆底，
// 四个图标就可以零间距排成一串，一簇只吃 120 宽，给地址栏让地方。
func webIconButton(c *ui.Context, key string, icon *ui.SVG, label, tip string, active, bare bool, side, iconSide float32, onClick func()) bool {
	p := paletteFor(c)
	btn := ui.ButtonBase(c.Key("web-"+key)).Size(side, side).Radius(side / 2).Padding(0).Center().
		Cursor(ui.CursorPointer).Label(label).Tooltip(tip)
	// 打开态只把符号点亮，不铺底色：顶栏这一排是"透明的圆钮"，加一层浅底
	// 就在深色顶栏上突兀出一块圆饼，跟旁边几枚不是一个材质。
	bg, fg := ui.Transparent, p.textMuted
	if active {
		fg = p.accentText
	}
	if btn.Hovered() {
		if !bare {
			bg = p.controlHover
		}
		if !active {
			fg = p.text
		}
	}
	btn.Background(btn.AnimateColor("bg", bg, animColor))
	applyPressPose(btn).DrawOver(iconPaintAuto(icon, btn.AnimateColor("fg", fg, animColor)))
	if btn.Clicked() && onClick != nil {
		onClick()
		return true
	}
	return false
}
