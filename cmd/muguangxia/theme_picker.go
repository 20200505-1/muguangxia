package main

import (
	"github.com/egoist/mygo/ui"
)

// glassBackdropBlobs 在渐变底上再点几团彩色光斑。单纯一条线性渐变太"平"，
// 玻璃压上去看不出厚薄；几团半径很大的径向光让磨砂有东西可透、也让卡片边
// 界自然浮出来。
//
// 它挂在 shell 背景元素的 Draw 回调上：Draw 在元素自身背景之后、children
// 之前跑，光斑就稳稳落在所有内容下面。别改回绝对定位的 Box——Absolute 元素
// 在 mygo 里统一画在普通流元素之上，整页海报和文字会被糊上一层渐变。
func glassBackdropBlobs(p *ui.Painter, r ui.Rect) {
	w, h := r.W, r.H
	if w <= 0 || h <= 0 {
		return
	}
	radius := max(w, h) * 1.5
	type blob struct {
		cx, cy float32
		color  ui.Color
	}
	blobs := []blob{
		{0.18, 0.14, ui.RGBA(104, 78, 232, 0.36)},
		{0.82, 0.10, ui.RGBA(255, 92, 138, 0.24)},
		{0.70, 0.92, ui.RGBA(56, 186, 210, 0.20)},
	}
	// 光斑按光感档位取前 n 层：每团都是整屏大小的径向渐变 + 半透明填充，
	// 数一遍就是好几遍填充率。弱档只留最亮的一团，关档一层都不画。
	if n := currentLightLevel.glassLayers(); n < len(blobs) {
		blobs = blobs[:n]
	}
	for _, b := range blobs {
		c0 := b.color
		c1 := b.color.Alpha(0.40)
		p.FillRadialGradient(r, ui.RadialGradient{
			Center: ui.Point{X: b.cx, Y: b.cy},
			Radius: radius,
			Stops: []ui.GradientStop{
				{Color: c0, At: 0},
				{Color: c0, At: 0.22},
				{Color: c1, At: 0.52},
				{Color: ui.Transparent, At: 1},
			},
		}, 0)
	}
}

// lxBackdropGlows 是「深空蓝」底色上的那层彩色光斑：LxMine 的舞台色
// --stage-b #38bdf8（天蓝）打两团、--stage-a #1e3a5f（海军蓝）铺右下，
// 再压一团 --stage-c #172033 收边。整屏大小的径向渐变，一层一层叠在
// lxBackdrop 的线性渐变之上，底色才有"会呼吸的蓝"而不是一块死灰。
// 和玻璃拟态的光斑共用光感档位：弱档留两团、关档一层不画。
func lxBackdropGlows(p *ui.Painter, r ui.Rect) {
	w, h := r.W, r.H
	if w <= 0 || h <= 0 {
		return
	}
	radius := max(w, h) * 1.2
	type blob struct {
		cx, cy float32
		color  ui.Color
	}
	blobs := []blob{
		{0.14, 0.08, ui.RGBA(56, 189, 248, 0.22)},  // 天蓝：左上主光
		{0.86, 0.02, ui.RGBA(125, 211, 252, 0.12)}, // 浅天蓝：右上补光
		{0.80, 0.94, ui.RGBA(30, 58, 95, 0.30)},    // 海军蓝：右下压底
		{0.04, 0.86, ui.RGBA(23, 32, 51, 0.26)},    // 夜蓝：左下收边
	}
	if n := currentLightLevel.lxLayers(); n < len(blobs) {
		blobs = blobs[:n]
	}
	for _, b := range blobs {
		c0 := b.color
		c1 := b.color.Alpha(0.42)
		p.FillRadialGradient(r, ui.RadialGradient{
			Center: ui.Point{X: b.cx, Y: b.cy},
			Radius: radius,
			Stops: []ui.GradientStop{
				{Color: c0, At: 0},
				{Color: c0, At: 0.22},
				{Color: c1, At: 0.54},
				{Color: ui.Transparent, At: 1},
			},
		}, 0)
	}
}

// themeDialog 是侧栏「外观」打开的对话框：列出可用主题，点一下立刻换一套配色，
// 同时写进 preferences.json，下次启动沿用。
func (a *app) themeDialog(c *ui.Context) {
	if !a.themeOpen {
		return
	}
	p := paletteFor(c)
	_, winH := c.Size()
	keyedDialog(c, "dlg-theme", &a.themeOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(p.dialogScrim).Transition(transDialogScrim)
		panel.Width(560).MaxWidth(560).MaxHeight(max(float32(300), winH-32)).Padding(24).Gap(14).Radius(26).TextColor(p.text)
		applyPane(panel, p, p.dialogMat)
		applyDialogPanelPose(c, panel)
		ui.Text(c, "外观").FontSize(dialogTitleFontSize).Bold()
		dialogLead(c, "挑一套界面配色，点了就换，不用重启。")
		ui.Column(c).FillWidth().Gap(10).Children(func() {
			a.themeChoiceCard(c, themeLx)
			a.themeChoiceCard(c, themeCinema)
			a.themeChoiceCard(c, themeGlass)
		})
		a.lightSlider(c, p)
		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
			if glassButton(c, "关闭").Clicked() {
				a.themeOpen = false
			}
		})
	})
}

// lightSlider 是「沉浸光感」四档：强、均衡、弱、关。
//
// 它不是纯审美的开关，是给不同算力的机器留的活路：玻璃主题的每块面板都
// 要采样身后的背景再模糊，一屏下来是最贵的一项；老安卓盒子上这一项就能
// 把帧率吃掉一半。弱档直接改画半透明贴面，观感七成，成本几乎为零。
func (a *app) lightSlider(c *ui.Context, p appPalette) {
	idx := lightIndexOf(currentLightLevel)
	ui.Column(c).FillWidth().Gap(6).Children(func() {
		ui.Text(c, "沉浸光感").FontSize(13).Bold()
		seg := ui.Segmented(c, &idx, "强", "均衡", "弱", "关").FillEqually().Label("沉浸光感档位")
		// 原生段控的轨道带一层不透明底，压在这个玻璃面板上显得发脏，
		// 换成和面板同族的半透明白。
		seg.Background(ui.RGBA(255, 255, 255, 0.07)).Border(1, p.borderControl)
		if seg.Changed() {
			next := lightAt(idx)
			if next != currentLightLevel {
				currentLightLevel = next
				a.preferences.Light = next.name()
				a.savePreferences()
			}
		}
		ui.Text(c, currentLightLevel.blurb()).FontSize(12).TextColor(p.textMuted)
	})
}

// themeChoiceCard 是一张主题卡片：左边一枚配色示意，中间标题与说明，
// 右边选中时亮起的勾；整张卡可点。
func (a *app) themeChoiceCard(c *ui.Context, id uiThemeID) {
	p := paletteFor(c)
	active := currentUITheme == id
	card := ui.Row(c).FillWidth().Height(78).Padding(14).Gap(14).Radius(18).
		AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(id.label()).
		Tooltip(id.blurb())
	applyInteractiveRow(card, p, 18, card.Hovered() && !active)
	if active {
		card.Border(1, p.accentBorder)
	}
	card.Children(func() {
		// 配色示意：一小块渐变，玻璃主题再叠一层白玻璃，一眼认出是哪套。
		// 示意块用一套自己画的鲜亮渐变，不跟随当前主题：它要说明的不是
		// "现在长什么样"，而是"这套配色本身什么味道"。
		swatch := ui.Box(c).Width(88).Height(50).Radius(12).Clip()
		switch id {
		case themeGlass:
			swatch.LinearGradient(ui.LinearGradient{Angle: 158, Stops: []ui.GradientStop{
				{Color: ui.Hex("#3a2a86"), At: 0},
				{Color: ui.Hex("#8f2f78"), At: 0.48},
				{Color: ui.Hex("#1f6f9e"), At: 1},
			}})
		case themeLx:
			// 小图只有 88×50，直接用真底色会糊成一条深蓝，这里给一版提亮的
			// 同色系渐变 + 一团天蓝高光，一眼能认出"深蓝底 + 天蓝光"。
			swatch.LinearGradient(ui.LinearGradient{Angle: 152, Stops: []ui.GradientStop{
				{Color: ui.Hex("#1f4470"), At: 0},
				{Color: ui.Hex("#2f78b5"), At: 0.5},
				{Color: ui.Hex("#1e3a5c"), At: 1},
			}})
		default:
			swatch.LinearGradient(darkBackdrop)
		}
		swatch.Children(func() {
			if id == themeLx {
				// 高光画在 swatch 的子元素上，才会跟着父级圆角一起裁剪；
				// 直接挂在 swatch.Draw 上会画到圆角外面，把缩略图裁成方块。
				ui.Box(c).Absolute().Fill().PassThrough().Draw(func(p *ui.Painter, r ui.Rect) {
					c0 := ui.RGBA(56, 189, 248, 0.55)
					p.FillRadialGradient(r, ui.RadialGradient{
						Center: ui.Point{X: 0.2, Y: 0.12},
						Radius: max(r.W, r.H) * 0.9,
						Stops: []ui.GradientStop{
							{Color: c0, At: 0},
							{Color: ui.RGBA(56, 189, 248, 0.20), At: 0.6},
							{Color: ui.Transparent, At: 1},
						},
					}, 0)
				})
			}
			chip := ui.Box(c).Absolute().Left(8).Top(8).Width(72).Height(26).Radius(10)
			switch id {
			case themeGlass:
				// 小尺寸上 glass.Material 会被材质压暗，看不出"玻璃片"，这里
				// 直接画半透明白面 + 亮边，效果和真卡片一致。
				chip.Background(ui.RGBA(255, 255, 255, 0.26)).
					Border(1, ui.RGBA(255, 255, 255, 0.62))
			case themeLx:
				// 深空蓝的脸：比底色亮一层的半透蓝面，跟另两套一样是「一整块
				// 半透面板 + 一圈亮边」的单层结构，不再单独往里塞小胶囊，
				// 三张卡片的示意方框才有同一套比例。
				chip.Background(ui.RGBA(56, 104, 158, 0.52)).
					Border(1, ui.RGBA(255, 255, 255, 0.34))
			default:
				chip.Background(ui.RGBA(10, 13, 24, 0.60)).Border(1, ui.RGBA(255, 255, 255, 0.12))
			}
		})
		ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
			ui.Text(c, id.label()).FontSize(14).Bold().SingleLine()
			ui.Text(c, id.blurb()).FontSize(12).TextColor(p.textMuted).SingleLine()
		})
		if active {
			ui.Text(c, "✓").FontSize(16).Bold().TextColor(p.accentLightText).PassThrough()
		}
	})
	if card.Clicked() && !active {
		currentUITheme = id
		a.preferences.Theme = id.name()
		a.savePreferences()
	}
}
