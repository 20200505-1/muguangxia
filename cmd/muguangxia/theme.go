package main

import (
	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/ui"
)

// appPalette holds Zhangping's cinema dark colors and materials, honoring desktop
// accessibility preferences (ReduceTransparency, HighContrast).
type appPalette struct {
	reduceTransparency bool
	highContrast       bool
	// glassEdge 打开「顶部亮、底部收」的渐变描边，也就是玻璃拟态的高光边。
	glassEdge bool

	backdrop      ui.LinearGradient
	sidebarBg     ui.Color
	sidebarBorder ui.Color
	surface       ui.Color
	// surfaceFlat 是「光感弱/关、不用材质」时面板的替代填充：半透明深色，
	// 底下的渐变还透得出来一点，不至于变成一块死板色块。
	surfaceFlat ui.Color
	// flatMat 为真时，所有走材质的面板改画 surfaceFlat + 描边。由光感档位
	// 决定，不看主题：玻璃主题在弱档也要退回贴面。
	flatMat          bool
	surfaceCardHover ui.Color
	surfaceInner     ui.Color
	controlBg        ui.Color
	controlHover     ui.Color
	surfaceSubtle    ui.Color
	surfaceHover     ui.Color
	surfaceSelected  ui.Color
	cardPlaceholder  ui.Color
	border           ui.Color
	borderControl    ui.Color
	divider          ui.Color

	text      ui.Color
	textMuted ui.Color
	textFaint ui.Color

	accent          ui.Color
	accentHover     ui.Color
	accentText      ui.Color
	accentSoft      ui.Color
	accentBorder    ui.Color
	accentLightText ui.Color
	gold            ui.Color
	goldSoft        ui.Color
	goldBorder      ui.Color
	danger          ui.Color
	dangerSoft      ui.Color
	dangerBorder    ui.Color
	dangerText      ui.Color
	dangerLightText ui.Color
	success         ui.Color
	successText     ui.Color
	// successSoft / successBorder 是「这一段现在是开着的」那种绿底小面板：
	// 互传页里 FTP / WebDAV 打开后就换成它，跟周围的灰卡一眼分得开。
	successSoft      ui.Color
	successBorder    ui.Color
	warning          ui.Color
	chipSelectedBg   ui.Color
	chipSelectedText ui.Color
	dialogScrim      ui.Color

	surfaceMat      glass.Glass
	surfaceHoverMat glass.Glass
	searchMat       glass.Glass
	paneMat         glass.Glass
	controlMat      glass.Glass
	primaryMat      glass.Glass
	dialogMat       glass.Glass
}

var (
	brandAccentDark = ui.RGBA(255, 90, 64, 0.94)

	darkBackdrop = ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
		{Color: ui.Hex("#0b1530"), At: 0},
		{Color: ui.Hex("#1e2846"), At: 0.42},
		{Color: ui.Hex("#4d3047"), At: 0.76},
		{Color: ui.Hex("#1b1422"), At: 1},
	}}

	// glassBackdrop 是玻璃拟态主题的底色。影院那套是深到近乎纯黑的蓝紫，
	// 玻璃压在上面透不出什么；玻璃拟态要的是"有色玻璃压在有色的光上"，
	// 所以这里把饱和度提上来：靛紫 → 洋红 → 冷青，四段都留够亮度差。
	glassBackdrop = ui.LinearGradient{Angle: 160, Stops: []ui.GradientStop{
		{Color: ui.Hex("#07061a"), At: 0},
		{Color: ui.Hex("#120c2a"), At: 0.33},
		{Color: ui.Hex("#22102f"), At: 0.62},
		{Color: ui.Hex("#071528"), At: 1},
	}}

	// lxBackdrop 是「深空蓝」主题的底色，直接取 LxMine 的舞台三色
	// （--stage-a #1e3a5f 深海军蓝、--stage-b #38bdf8 天蓝、--stage-c #172033 夜蓝）：
	// 中间压在深海军蓝上，上沿留一点点夜蓝，光斑（lxBackdropGlows）再往上叠天蓝的
	// 大团柔光。这套底子是有颜色的，卡片压在上面透得出来，不会糊成一片纯黑。
	lxBackdrop = ui.LinearGradient{Angle: 165, Stops: []ui.GradientStop{
		{Color: ui.Hex("#0d1428"), At: 0},
		{Color: ui.Hex("#131b2e"), At: 0.22},
		{Color: ui.Hex("#1a3050"), At: 0.58},
		{Color: ui.Hex("#12203a"), At: 0.82},
		{Color: ui.Hex("#0f1728"), At: 1},
	}}

	// appScrollbar is Zhangping's slim translucent scrollbar paired with scrollGutter
	// right padding so thumbs never cover cards, buttons, or right-aligned metadata.
	// 侧栏这种窄栏里轨道会直接压在「25 / 11 / 5」这些计数上，看着像一块挡住的
	// 灰板，所以轨道调得更淡更窄，内容再加 scrollGutter 的右侧留白。
	appScrollbar = ui.ScrollbarStyle{
		TrackWidth: 8,
		ThumbWidth: 4,
		Radius:     2,
		MinLength:  28,
		Track:      ui.RGBA(255, 255, 255, 0.04),
		Thumb:      ui.RGBA(255, 255, 255, 0.22),
		Hover:      ui.RGBA(255, 255, 255, 0.42),
		Active:     ui.RGBA(255, 255, 255, 0.62),
	}
)

const scrollGutter float32 = 14

const (
	dialogTitleFontSize = 24
	listSummaryFontSize = 12.5
)

// Interface enlargement, applied once at startup through ui.SetTextScale and
// ui.SetIconScale: every FontSize and icon Size written in the app is scaled by
// these, so the whole UI grows together instead of a few labels at a time.
const (
	uiTextScale = 1.15
	uiIconScale = 1.2
)

// uiUIFont is the interface font: Segoe UI for Latin, Microsoft YaHei for Han.
// Naming the Han family here keeps text off the system's language-based
// fallback, whose pick is thinner than the system UI font at small sizes.
// 中文点名「微软雅黑」而不是「微软雅黑 UI」：UI 版为界面留白调窄了字面、
// 笔画也细一档，13 号上看着发虚；常规版笔画更饱满，白字压深底时更实。
const uiUIFont = "Segoe UI, Microsoft YaHei"

// themeAccent 返回当前主题的强调色，专门给 ui.Theme 用：进度条、开关、段控
// 这些原生组件取的是 Theme.Accent，不走 appPalette。原来这里恒定是珊瑚橙，
// 换成深空蓝之后播放器进度条还是橙的，跟整套对立，所以按主题给。
func themeAccent() ui.Color {
	if currentUITheme == themeLx {
		return ui.RGBA(100, 210, 255, 0.95)
	}
	return brandAccentDark
}

// appDarkTheme returns Zhangping's always-dark cinema theme accented with warm
// coral while preserving desktop accessibility preferences (HighContrast, TextScale).
func appDarkTheme(c *ui.Context) *ui.Theme {
	th := ui.DarkTheme()
	th.Inverse = ui.RGB(24, 28, 40)
	th.InverseText = ui.Hex("#f4f6fb")
	// 拉丁走 Segoe UI，汉字直接落到系统界面字体"微软雅黑 UI"，而不是让
	// DirectWrite 按语言自己挑——系统那套回退在渲染器里往往会落到雅黑常规
	// 甚至宋体，笔画细、字面窄，同样字号看着就比资源管理器之类的应用糊。
	th.Font = uiUIFont
	if c != nil {
		th = th.WithPreferences(c.Preferences())
	}
	th = th.WithAccent(themeAccent())
	// 窗口一失焦，mygo 会把「选中态」的颜色换成 InactiveAccent；这个值留空时它
	// 自动造一个灰色。开关、勾选框、段控、选中的行全都跟着变灰——用户看到的就是
	// 「明明是打开状态，却是灰的」。这一栏软件自己说，永远用强调色，别褪。
	th.InactiveAccent = th.Accent
	// 「深空蓝」里输入框、下拉、开关这些原生控件取的是 Theme.Surface / Theme.Border，
	// 也就是 mygo 默认的 #27272a 中性灰 + #3f3f46 灰描边：压在蓝底卡面上就是一块
	// 突兀的灰板（截图里那个"手机 IP"输入框）。这里换成同一族深蓝，焦点描边本来
	// 就走 Accent（天蓝），整套控件才和卡片是一家人。
	if currentUITheme == themeLx {
		// 输入框不再用比卡面深一大截的 #16233c：那会在蓝卡上切出一块近黑
		// 的窟窿。这里取同族深蓝，只比卡面深一档，靠描边和文字对比分出层次。
		th.Surface = ui.Hex("#1e3a5c")
		th.SurfaceHover = ui.Hex("#25476b")
		th.SurfacePressed = ui.Hex("#2d537c")
		th.Border = ui.RGBA(255, 255, 255, 0.14)
		th.Text = ui.Hex("#f2f5fb")
		th.TextMuted = ui.Hex("#9db0c9")
		th.Selection = ui.RGBA(100, 210, 255, 0.30)
		th.Scrollbar = ui.RGBA(255, 255, 255, 0.22)
		th.Radius = 10
	}
	// WithAccent 会顺手把焦点环染成主色（a.Mix(white,0.2).Alpha(0.6)）：输入框
	// 一拿到焦点就浮出一圈 1px 亮橙描边——用户反复说的「框框」就是它，删
	// Element.Border 删不掉，Element.FocusRing(false) 也管不到组件内部的输入
	// 节点。只能从主题这一层把焦点环压空，焦点反馈交给各控件自己的染色。
	th.Focus = ui.Transparent
	return th
}

// uiThemeID 是界面配色的编号。三套：深空蓝（默认）、影院深色和
// 玻璃拟态（渐变底 + 半透明白玻璃 + 亮描边）。
type uiThemeID int

const (
	themeCinema uiThemeID = iota
	themeGlass
	// themeLx 是照 LxMine 底层配色做的一套：深蓝渐变 + 天蓝光斑 + 半透蓝卡面。
	themeLx
)

// currentUITheme 是当前生效的主题。paletteFor 每帧都会读它，所以切换后
// 下一帧就换过来，不用重建窗口。单窗口应用，包级变量够用。
// 默认用「深空蓝」，老配置没有 theme 字段时也落到这一套。
var currentUITheme = themeLx

func themeFromName(name string) uiThemeID {
	switch name {
	case "cinema":
		return themeCinema
	case "glass":
		return themeGlass
	}
	return themeLx
}

func (t uiThemeID) name() string {
	switch t {
	case themeGlass:
		return "glass"
	case themeLx:
		return "lx"
	}
	return "cinema"
}

func (t uiThemeID) label() string {
	switch t {
	case themeGlass:
		return "玻璃拟态"
	case themeLx:
		return "深空蓝"
	}
	return "影院深色"
}

func (t uiThemeID) blurb() string {
	switch t {
	case themeGlass:
		return "彩色渐变底 + 半透明磨砂玻璃 + 亮白高光描边，界面像压在一层光上。"
	case themeLx:
		return "深蓝渐变底 + 天蓝光斑 + 半透蓝卡面，天蓝点缀，留白干净。"
	}
	return "一直以来的深色影院配色：近黑的蓝紫底，珊瑚橙点缀。"
}

// currentAccent 是当前主题强调色的缓存：paletteFor 每帧算完调色板就写一次，
// 给那些拿不到 *ui.Context、又必须画强调色的地方（直播卡片的选中底、播放器
// 进度条与置顶按钮、弹幕搜索框、分享卡片的进度点）直接取值。主题一换，
// 下一帧所有把手就一起变，不会留下别的主题的橙色残留。
var currentAccent = ui.RGBA(100, 210, 255, 0.95)

// accentAlpha 返回当前强调色的半透明版本。
func accentAlpha(a float32) ui.Color { return currentAccent.Alpha(a) }

// accentSolid 返回当前强调色（不透明）。
func accentSolid() ui.Color { return currentAccent }

// syncAccentTokens 把强调色同步给播放器/弹幕那套包级色板。这些名字是历史
// 遗留（Coral 是影院主题的珊瑚橙），语义上就是「播放器的强调色」。
func syncAccentTokens(p appPalette) {
	currentAccent = p.accent
	playerCoral = p.accent
	playerCoralSoft = p.accent.Alpha(0.18)
	playerCoralBorder = p.accent.Alpha(0.55)
	playerEpisodeActive = p.accent
	playerEpisodeActiveBorder = p.accentLightText
}

func paletteFor(c *ui.Context) appPalette {
	prefs := c.Preferences()
	switch currentUITheme {
	case themeGlass:
		p := glassPalette(prefs)
		syncAccentTokens(p)
		return p
	case themeLx:
		p := lxPalette(prefs)
		syncAccentTokens(p)
		return p
	}
	p := appPalette{
		reduceTransparency: prefs.ReduceTransparency,
		highContrast:       prefs.HighContrast,
		backdrop:           darkBackdrop,
		sidebarBg:          ui.Transparent,
		sidebarBorder:      ui.RGBA(255, 255, 255, 0.08),
		surface:            ui.RGBA(10, 13, 24, 0.44),
		surfaceCardHover:   ui.RGBA(18, 22, 38, 0.56),
		surfaceInner:       ui.RGBA(255, 255, 255, 0.055),
		controlBg:          ui.RGBA(255, 255, 255, 0.085),
		controlHover:       ui.RGBA(255, 255, 255, 0.15),
		surfaceSubtle:      ui.RGBA(255, 255, 255, 0.05),
		surfaceHover:       ui.RGBA(255, 255, 255, 0.10),
		surfaceSelected:    ui.RGBA(255, 255, 255, 0.13),
		cardPlaceholder:    ui.RGBA(14, 17, 30, 0.56),
		border:             ui.RGBA(255, 255, 255, 0.09),
		borderControl:      ui.RGBA(255, 255, 255, 0.13),
		divider:            ui.RGBA(255, 255, 255, 0.08),
		text:               ui.Hex("#f4f6fb"),
		textMuted:          ui.RGBA(210, 216, 232, 0.82),
		textFaint:          ui.RGBA(186, 193, 213, 0.74),
		accent:             brandAccentDark,
		accentHover:        ui.RGB(255, 106, 80),
		accentText:         ui.RGB(255, 255, 255),
		accentSoft:         ui.RGBA(255, 90, 64, 0.18),
		accentBorder:       ui.RGBA(255, 90, 64, 0.55),
		accentLightText:    ui.RGB(255, 174, 154),
		gold:               ui.RGB(252, 206, 98),
		goldSoft:           ui.RGBA(252, 206, 98, 0.14),
		goldBorder:         ui.RGBA(252, 206, 98, 0.42),
		danger:             ui.RGBA(232, 69, 69, 0.92),
		dangerSoft:         ui.RGBA(239, 68, 68, 0.15),
		dangerBorder:       ui.RGBA(248, 113, 113, 0.45),
		dangerText:         ui.RGB(255, 255, 255),
		dangerLightText:    ui.RGB(254, 202, 202),
		success:            ui.Hex("#3fb96a"),
		successText:        ui.RGB(114, 218, 148),
		successSoft:        ui.RGBA(63, 185, 106, 0.16),
		successBorder:      ui.RGBA(63, 185, 106, 0.46),
		warning:            ui.RGB(245, 180, 102),
		chipSelectedBg:     ui.RGBA(255, 90, 64, 0.18),
		chipSelectedText:   ui.RGB(255, 174, 154),
		dialogScrim:        ui.RGBA(4, 7, 16, 0.68),
		surfaceMat:         glass.Glass{Style: glass.Clear, Tint: ui.RGBA(10, 14, 26, 0.56)},
		surfaceHoverMat:    glass.Glass{Style: glass.Clear, Tint: ui.RGBA(20, 26, 44, 0.62)},
		searchMat:          glass.Glass{Style: glass.Clear, Tint: ui.RGBA(9, 14, 28, 0.62)},
		paneMat:            glass.Glass{Style: glass.Clear, Tint: ui.RGBA(13, 17, 28, 0.84)},
		controlMat:         glass.Glass{Style: glass.Clear, Interactive: true},
		primaryMat:         glass.Glass{Tint: ui.RGBA(255, 90, 64, 0.92), Interactive: true},
		dialogMat:          glass.Glass{Style: glass.Clear, Tint: ui.RGBA(13, 17, 28, 0.88)},
	}
	p.surfaceFlat = flatFill(false)
	p.flatMat = !currentLightLevel.usesMaterial()
	if prefs.ReduceTransparency {
		p.sidebarBg = ui.Hex("#131620")
		p.sidebarBorder = ui.RGBA(255, 255, 255, 0.12)
		p.surface = ui.Hex("#141722")
		p.surfaceCardHover = ui.Hex("#1c202e")
		p.surfaceInner = ui.Hex("#1c202e")
		p.controlBg = ui.Hex("#222635")
		p.controlHover = ui.Hex("#2c3144")
		p.surfaceSubtle = ui.Hex("#1c202e")
		p.surfaceHover = ui.Hex("#282d3f")
		p.surfaceSelected = ui.Hex("#31374d")
		p.cardPlaceholder = ui.Hex("#1a1d28")
		p.dialogScrim = ui.RGBA(2, 6, 16, 0.80)
	}
	if prefs.HighContrast {
		p.sidebarBorder = ui.RGBA(255, 255, 255, 0.28)
		p.border = ui.RGBA(255, 255, 255, 0.28)
		p.borderControl = ui.RGBA(255, 255, 255, 0.34)
		p.divider = ui.RGBA(255, 255, 255, 0.20)
		p.textMuted = ui.RGBA(245, 245, 247, 0.90)
		p.textFaint = ui.RGBA(224, 228, 240, 0.76)
	}
	syncAccentTokens(p)
	return p
}

// glassPalette 是玻璃拟态主题的调色板。跟影院深色最大的区别是：
// 一切"面"都是白色半透明玻璃（不再往深色压），层次靠亮白描边、更深的
// 投影和背后那道彩色渐变透出来，也就是常说的 glassmorphism。
func glassPalette(prefs ui.Preferences) appPalette {
	p := appPalette{
		reduceTransparency: prefs.ReduceTransparency,
		highContrast:       prefs.HighContrast,
		glassEdge:          true,
		backdrop:           glassBackdrop,
		sidebarBg:          ui.Transparent,
		sidebarBorder:      ui.RGBA(255, 255, 255, 0.16),
		surface:            ui.RGBA(255, 255, 255, 0.08),
		surfaceCardHover:   ui.RGBA(255, 255, 255, 0.13),
		surfaceInner:       ui.RGBA(255, 255, 255, 0.11),
		controlBg:          ui.RGBA(255, 255, 255, 0.13),
		controlHover:       ui.RGBA(255, 255, 255, 0.22),
		surfaceSubtle:      ui.RGBA(255, 255, 255, 0.10),
		surfaceHover:       ui.RGBA(255, 255, 255, 0.14),
		surfaceSelected:    ui.RGBA(255, 255, 255, 0.20),
		cardPlaceholder:    ui.RGBA(255, 255, 255, 0.06),
		border:             ui.RGBA(255, 255, 255, 0.30),
		borderControl:      ui.RGBA(255, 255, 255, 0.34),
		divider:            ui.RGBA(255, 255, 255, 0.14),
		text:               ui.RGB(255, 255, 255),
		textMuted:          ui.RGBA(236, 240, 255, 0.90),
		textFaint:          ui.RGBA(220, 226, 248, 0.78),
		accent:             brandAccentDark,
		accentHover:        ui.RGB(255, 106, 80),
		accentText:         ui.RGB(255, 255, 255),
		accentSoft:         ui.RGBA(255, 90, 64, 0.22),
		accentBorder:       ui.RGBA(255, 90, 64, 0.58),
		accentLightText:    ui.RGB(255, 182, 164),
		gold:               ui.RGB(252, 206, 98),
		goldSoft:           ui.RGBA(252, 206, 98, 0.18),
		goldBorder:         ui.RGBA(252, 206, 98, 0.46),
		danger:             ui.RGBA(232, 69, 69, 0.92),
		dangerSoft:         ui.RGBA(239, 68, 68, 0.18),
		dangerBorder:       ui.RGBA(248, 113, 113, 0.48),
		dangerText:         ui.RGB(255, 255, 255),
		dangerLightText:    ui.RGB(254, 202, 202),
		success:            ui.Hex("#3fb96a"),
		successText:        ui.RGB(126, 226, 160),
		successSoft:        ui.RGBA(63, 185, 106, 0.20),
		successBorder:      ui.RGBA(90, 214, 132, 0.52),
		warning:            ui.RGB(248, 188, 116),
		chipSelectedBg:     ui.RGBA(255, 90, 64, 0.22),
		chipSelectedText:   ui.RGB(255, 186, 168),
		dialogScrim:        ui.RGBA(5, 6, 18, 0.58),
		// 磨砂那几块用 Regular（会真的把底下糊掉一层），Tint 给白，玻璃才亮得起来；
		// Clarity 调低一点，大卡片上不至于糊成一块白板，底下渐变的颜色还看得见。
		surfaceMat:      glass.Glass{Style: glass.Regular, Tint: ui.RGBA(255, 255, 255, 0.10), Clarity: 0.55},
		surfaceHoverMat: glass.Glass{Style: glass.Regular, Tint: ui.RGBA(255, 255, 255, 0.15), Clarity: 0.62},
		searchMat:       glass.Glass{Style: glass.Regular, Tint: ui.RGBA(255, 255, 255, 0.12), Clarity: 0.40},
		paneMat:         glass.Glass{Style: glass.Regular, Tint: ui.RGBA(46, 36, 82, 0.52), Clarity: 0.28},
		controlMat:      glass.Glass{Style: glass.Clear, Interactive: true},
		primaryMat:      glass.Glass{Tint: ui.RGBA(255, 90, 64, 0.92), Interactive: true},
		dialogMat:       glass.Glass{Style: glass.Regular, Tint: ui.RGBA(40, 32, 72, 0.62), Clarity: 0.24},
	}
	p.surfaceFlat = flatFill(true)
	p.flatMat = !currentLightLevel.usesMaterial()
	if prefs.ReduceTransparency {
		p.sidebarBg = ui.Hex("#1d1740")
		p.sidebarBorder = ui.RGBA(255, 255, 255, 0.18)
		p.surface = ui.Hex("#2a2350")
		p.surfaceCardHover = ui.Hex("#352c62")
		p.surfaceInner = ui.Hex("#332b5e")
		p.controlBg = ui.Hex("#3a3170")
		p.controlHover = ui.Hex("#473c85")
		p.surfaceSubtle = ui.Hex("#332b5e")
		p.surfaceHover = ui.Hex("#3d3472")
		p.surfaceSelected = ui.Hex("#4a3f88")
		p.cardPlaceholder = ui.Hex("#2a2350")
		p.dialogScrim = ui.RGBA(3, 4, 14, 0.78)
	}
	if prefs.HighContrast {
		p.sidebarBorder = ui.RGBA(255, 255, 255, 0.34)
		p.border = ui.RGBA(255, 255, 255, 0.34)
		p.borderControl = ui.RGBA(255, 255, 255, 0.42)
		p.divider = ui.RGBA(255, 255, 255, 0.24)
		p.textMuted = ui.RGBA(248, 249, 255, 0.92)
		p.textFaint = ui.RGBA(228, 233, 250, 0.80)
	}
	return p
}

// lxPalette 是照 LxMine 底层配色整合的一套「深空蓝」：
//   - 底：LxMine 舞台三色压深的深蓝渐变（lxBackdrop）+ 天蓝光斑（lxBackdropGlows），
//     上沿亮、右下收深，底色是看得见的一层颜色；
//   - 面：比底色亮一层的半透蓝磨砂（30,48,78 / .55），压在彩色底上会浮起来，
//     层次靠 1px rgba(255,255,255,.13) 的细线和半透，不靠投影和发光；
//   - 字：#f5f4f2 主、#9b9c9f 次（--muted）；
//   - 强调：#64d2ff 天蓝，亮底上压深字 #081018（--on-accent）；
//   - 原生控件（输入框/开关/段控）的 Surface、Border、TextMuted 也换成同一族深蓝，
//     不然 mygo 默认的 #27272a 中性灰会像一块灰板贴在蓝卡片上。
//
// 之所以不再走深蓝紫 + 珊瑚橙，是因为这套底子色相统一、只有一个强调色，海报和封面
// 压上去不会被底色抢色，按钮、进度条、选中态看上去是同一个系统。
func lxPalette(prefs ui.Preferences) appPalette {
	p := appPalette{
		reduceTransparency: prefs.ReduceTransparency,
		highContrast:       prefs.HighContrast,
		backdrop:           lxBackdrop,
		sidebarBg:          ui.Transparent,
		sidebarBorder:      ui.RGBA(255, 255, 255, 0.10),
		// 面比底色亮一层（浅蓝磨砂），压在彩色底上会"浮"起来，而不是陷进底里；
		// 纯白半透会把蓝色洗掉，所以面本身带蓝（30,48,78），只留半透让底色透一点。
		surface:          ui.RGBA(30, 48, 78, 0.55),
		surfaceCardHover: ui.RGBA(38, 60, 96, 0.62),
		surfaceInner:     ui.RGBA(38, 60, 96, 0.52),
		controlBg:        ui.RGBA(255, 255, 255, 0.10),
		controlHover:     ui.RGBA(255, 255, 255, 0.17),
		surfaceSubtle:    ui.RGBA(26, 42, 70, 0.45),
		surfaceHover:     ui.RGBA(38, 60, 96, 0.60),
		surfaceSelected:  ui.RGBA(255, 255, 255, 0.16),
		cardPlaceholder:  ui.RGBA(26, 42, 70, 0.50),
		border:           ui.RGBA(255, 255, 255, 0.13),
		borderControl:    ui.RGBA(255, 255, 255, 0.16),
		divider:          ui.RGBA(255, 255, 255, 0.075),
		text:             ui.Hex("#f5f4f2"),
		textMuted:        ui.Hex("#9b9c9f"),
		textFaint:        ui.RGBA(255, 255, 255, 0.52),
		accent:           ui.RGBA(100, 210, 255, 0.95),
		accentHover:      ui.Hex("#8bdcff"),
		accentText:       ui.Hex("#081018"),
		accentSoft:       ui.RGBA(100, 210, 255, 0.16),
		accentBorder:     ui.RGBA(100, 210, 255, 0.55),
		accentLightText:  ui.Hex("#a9e6ff"),
		gold:             ui.RGB(252, 206, 98),
		goldSoft:         ui.RGBA(252, 206, 98, 0.14),
		goldBorder:       ui.RGBA(252, 206, 98, 0.42),
		danger:           ui.RGBA(255, 95, 87, 0.92),
		dangerSoft:       ui.RGBA(255, 95, 87, 0.15),
		dangerBorder:     ui.RGBA(255, 122, 112, 0.45),
		dangerText:       ui.RGB(255, 255, 255),
		dangerLightText:  ui.RGB(255, 200, 196),
		success:          ui.Hex("#3fb96a"),
		successText:      ui.RGB(126, 226, 160),
		successSoft:      ui.RGBA(63, 185, 106, 0.16),
		successBorder:    ui.RGBA(63, 185, 106, 0.46),
		warning:          ui.RGB(245, 180, 102),
		chipSelectedBg:   ui.RGBA(100, 210, 255, 0.17),
		chipSelectedText: ui.Hex("#a9e6ff"),
		dialogScrim:      ui.RGBA(5, 6, 8, 0.72),
		// 材质换成深蓝磨砂：LxMine 的 dock 是 blur(16px) + 一点白，这里把 Tint 压到
		// #0e1830 一档，磨砂后面透出来的才是那层彩色底，而不是一片中性灰。
		surfaceMat:      glass.Glass{Style: glass.Regular, Tint: ui.RGBA(22, 34, 60, 0.55), Clarity: 0.64},
		surfaceHoverMat: glass.Glass{Style: glass.Regular, Tint: ui.RGBA(30, 46, 78, 0.62), Clarity: 0.68},
		searchMat:       glass.Glass{Style: glass.Regular, Tint: ui.RGBA(18, 28, 50, 0.58), Clarity: 0.46},
		paneMat:         glass.Glass{Style: glass.Regular, Tint: ui.RGBA(22, 34, 58, 0.86), Clarity: 0.32},
		controlMat:      glass.Glass{Style: glass.Clear, Interactive: true},
		primaryMat:      glass.Glass{Tint: ui.RGBA(100, 210, 255, 0.92), Interactive: true},
		dialogMat:       glass.Glass{Style: glass.Regular, Tint: ui.RGBA(22, 34, 58, 0.88), Clarity: 0.28},
	}
	// 弱档/关档的浮层要压得住底下的海报：深蓝半透面（0.92），底色渐变还能
	// 透出一点，和另两套主题的 flatFill 同一套口径。
	p.surfaceFlat = ui.RGBA(23, 35, 60, 0.92)
	p.flatMat = !currentLightLevel.usesMaterial()
	if prefs.ReduceTransparency {
		p.sidebarBg = ui.Hex("#131c30")
		p.sidebarBorder = ui.RGBA(255, 255, 255, 0.12)
		p.surface = ui.Hex("#1b2b48")
		p.surfaceCardHover = ui.Hex("#22355a")
		p.surfaceInner = ui.Hex("#213355")
		p.controlBg = ui.Hex("#223049")
		p.controlHover = ui.Hex("#2a3a55")
		p.surfaceSubtle = ui.Hex("#182640")
		p.surfaceHover = ui.Hex("#22355a")
		p.surfaceSelected = ui.Hex("#2d4266")
		p.cardPlaceholder = ui.Hex("#16223c")
		p.dialogScrim = ui.RGBA(3, 6, 14, 0.82)
	}
	if prefs.HighContrast {
		p.sidebarBorder = ui.RGBA(255, 255, 255, 0.28)
		p.border = ui.RGBA(255, 255, 255, 0.28)
		p.borderControl = ui.RGBA(255, 255, 255, 0.34)
		p.divider = ui.RGBA(255, 255, 255, 0.20)
		p.textMuted = ui.RGBA(245, 244, 242, 0.90)
		p.textFaint = ui.RGBA(230, 230, 232, 0.76)
	}
	return p
}

// applySurface styles a major card container with the player's dark-tinted
func applySurface(el ui.Element, p appPalette, radius float32) ui.Element {
	if p.reduceTransparency {
		return el.Radius(radius).Background(p.surface).Border(1, p.border).
			Shadow(0, 8, 22, 0, ui.RGBA(0, 0, 0, 0.30))
	}
	if p.glassEdge {
		// 卡片这类小面积表面不走 Material：玻璃材质是各自采样身后的背景，
		// 一屏几十张卡各自采到的东西不同，底色就一块深一块浅，看着像没套
		// 主题。改成固定半透明面 + 高光边，同屏所有卡片是同一个颜色。
		return el.Radius(radius).Background(p.surface).
			Border(1, ui.Transparent).BorderLinearGradient(glassEdgeGradient(false)).
			Shadow(0, 6, 20, 0, ui.RGBA(0, 0, 0, 0.16))
	}
	if p.flatMat {
		// 光感弱/关：不碰材质。材质要逐像素采样身后的背景再模糊，是这一屏
		// 最贵的一项。卡片本来就是固定半透明面，这里接手的是影院主题那种
		// 真在走 Material 的情况。半透面 + 顶部一条柔和亮边，不用模糊也有
		// 层次，不至于退化成死板色块。
		return el.Radius(radius).Background(p.surface).Border(1, ui.Transparent).
			BorderLinearGradient(flatEdgeGradient(false)).
			Shadow(0, 8, 22, 0, ui.RGBA(0, 0, 0, 0.28))
	}
	return el.Radius(radius).Material(p.surfaceMat).Border(1, p.border).
		Shadow(0, 8, 22, 0, ui.RGBA(0, 0, 0, 0.28))
}

// flatEdgeGradient 是弱/关档（不跑磨砂）卡片的描边：比 glassEdgeGradient 收
// 敛得多，只在顶部留一条很淡的受光边，暗色主题下不会亮得突兀，又比一圈 flat
// 描边多一层「面」的厚度。
func flatEdgeGradient(hover bool) ui.LinearGradient {
	top, mid := float32(0.20), float32(0.05)
	if hover {
		top, mid = 0.32, 0.09
	}
	return ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
		{Color: ui.RGBA(255, 255, 255, top), At: 0},
		{Color: ui.RGBA(255, 255, 255, mid), At: 0.38},
		{Color: ui.RGBA(255, 255, 255, 0.03), At: 1},
	}}
}

// glassEdgeGradient 是玻璃拟态那块玻璃的边：顶上一条亮白（受光的一侧），
// 往下迅速减弱到近乎透明，最底下再回一点点，像玻璃的釉口。
func glassEdgeGradient(hover bool) ui.LinearGradient {
	top, mid := float32(0.54), float32(0.10)
	if hover {
		top, mid = 0.72, 0.18
	}
	return ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
		{Color: ui.RGBA(255, 255, 255, top), At: 0},
		{Color: ui.RGBA(255, 255, 255, mid), At: 0.34},
		{Color: ui.RGBA(255, 255, 255, mid*0.6), At: 0.72},
		{Color: ui.RGBA(255, 255, 255, 0.20), At: 1},
	}}
}

// applyInteractiveSurface styles a hoverable card container (favorites, history,
// live channels) using the same dark-tinted glass without clobbering Material
// with a flat Background call, smoothly tinting border & background in Oklab.
// 悬停时整张卡抬起来一点、按下时压回去（绘制阶段姿态，不影响网格排版）。
// 只适合宽度可控、四周留了放大余量的小卡片；整行贴着滚动裁切边的列表行用
// applyInteractiveRow，否则 1.02 的放大在千像素宽的行上会向两侧溢出十几像素。
func applyInteractiveSurface(el ui.Element, p appPalette, radius float32, hovered bool) ui.Element {
	return applySurfaceStyle(el, p, radius, hovered, true)
}

// applyInteractiveRow 是给整行列表项（下载、互传、分享、网盘、SMB、主题卡等）
// 用的交互表面：这些行几乎占满滚动容器的可用宽度，左右都贴着裁切边，悬停时
// 再放大 2%、上浮 2.6px 会被 Scroll 的裁切边切掉左侧圆角和上沿。行级表面
// 悬停只换底色、描边与投影，按下时轻微内缩（向内收不会被裁），不再外扩。
func applyInteractiveRow(el ui.Element, p appPalette, radius float32, hovered bool) ui.Element {
	return applySurfaceStyle(el, p, radius, hovered, false)
}

func applySurfaceStyle(el ui.Element, p appPalette, radius float32, hovered bool, lift bool) ui.Element {
	borderTarget := p.border
	if hovered {
		borderTarget = p.borderControl
	}
	border := el.AnimateColor("surf-bd", borderTarget, animColor)
	pose := ui.Pose{Scale: 1}
	switch {
	case el.Pressed():
		if lift {
			pose = ui.Pose{Scale: 0.972}
		} else {
			pose = ui.Pose{Scale: 0.985}
		}
	case hovered && lift:
		pose = ui.Pose{Scale: 1.02, Y: -2.6}
	}
	el.AnimatePose(pose, animLift)
	mat := p.surfaceMat
	shadow := ui.RGBA(0, 0, 0, 0.28)
	if hovered {
		mat = p.surfaceHoverMat
		shadow = ui.RGBA(0, 0, 0, 0.46)
	}
	var out ui.Element
	if p.reduceTransparency {
		bgTarget := p.surface
		cardShadow := ui.RGBA(0, 0, 0, 0.30)
		if hovered {
			bgTarget = p.surfaceCardHover
			cardShadow = ui.RGBA(0, 0, 0, 0.46)
		}
		out = el.Radius(radius).Background(el.AnimateColor("surf-bg", bgTarget, animColor)).Border(1, border).
			Shadow(0, 10, 28, 0, cardShadow)
	} else if p.glassEdge {
		bg := p.surface
		// 阴影调得很轻：卡片之间只隔 10 DIP，原来 0.34 的投影正好压在
		// 那条缝上，把背景紫压成一条近黑的横带，看着像卡片里多出一块。
		cardShadow := ui.RGBA(0, 0, 0, 0.16)
		if hovered {
			bg = p.surfaceCardHover
			cardShadow = ui.RGBA(0, 0, 0, 0.30)
		}
		out = el.Radius(radius).Background(bg).
			Border(1, ui.Transparent).BorderLinearGradient(glassEdgeGradient(hovered)).
			Shadow(0, 6, 20, 0, cardShadow)
	} else if p.flatMat {
		bg := p.surface
		cardShadow := ui.RGBA(0, 0, 0, 0.16)
		if hovered {
			bg = p.surfaceCardHover
			cardShadow = ui.RGBA(0, 0, 0, 0.30)
		}
		out = el.Radius(radius).Background(el.AnimateColor("surf-bg", bg, animColor)).
			Border(1, ui.Transparent).BorderLinearGradient(flatEdgeGradient(hovered)).
			Shadow(0, 6, 20, 0, cardShadow)
	} else {
		out = el.Radius(radius).Material(mat).Border(1, border).Shadow(0, 10, 28, 0, shadow)
	}
	return pressLight(out, radius)
}

// applyInnerSurface styles a nested tile or sub-card inside a primary surface card.
func applyInnerSurface(el ui.Element, p appPalette, radius float32) ui.Element {
	return el.Radius(radius).Background(p.surfaceInner).Border(1, p.border)
}

// applyPane styles an elevated floating pane (welcome card, dialogs, toasts)
// with the player panel's deeper dark-tinted glass, border, and shadow.
func applyPane(el ui.Element, p appPalette, mat glass.Glass) ui.Element {
	if p.reduceTransparency {
		return el.Background(ui.Hex("#151824")).Border(1, p.borderControl).
			Shadow(0, 14, 36, 0, ui.RGBA(0, 0, 0, 0.48))
	}
	if p.flatMat {
		// 浮层是整屏最大的一块材质，弱档以下换成半透明面 + 顶部亮边。
		return el.Background(p.surfaceFlat).Border(1, ui.Transparent).
			BorderLinearGradient(flatEdgeGradient(true)).
			Shadow(0, 14, 36, 0, ui.RGBA(0, 0, 0, 0.48))
	}
	if p.glassEdge {
		return el.Material(mat).Border(1, ui.Transparent).BorderLinearGradient(glassEdgeGradient(true)).
			Shadow(0, 18, 44, 0, ui.RGBA(0, 0, 0, 0.52))
	}
	return el.Material(mat).Border(1, p.borderControl).Shadow(0, 14, 36, 0, ui.RGBA(0, 0, 0, 0.48))
}

// Navigation icons for compact icon-rail sidebar (<820px width).
var (
	navIconHome            = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M4 10.5L12 4l8 6.5V19a1.5 1.5 0 0 1-1.5 1.5h-4.5v-5.5h-4v5.5H5.5A1.5 1.5 0 0 1 4 19z" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linejoin="round"/></svg>`))
	navIconLive            = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="3" y="6" width="18" height="12" rx="2.5" fill="none" stroke="currentColor" stroke-width="1.9"/><path d="M9.5 10l5 2-5 2z" fill="currentColor"/><path d="M8 21h8" stroke="currentColor" stroke-width="1.9" stroke-linecap="round"/></svg>`))
	navIconHistory         = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12" cy="12" r="8.5" fill="none" stroke="currentColor" stroke-width="1.9"/><path d="M12 7.5v5l3.2 2" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"/></svg>`))
	navIconFavorites       = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M6.5 4.5h11A1.5 1.5 0 0 1 19 6v14l-7-4.5L5 20V6a1.5 1.5 0 0 1 1.5-1.5z" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linejoin="round"/></svg>`))
	navIconFavoritesFilled = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M6.5 4.5h11A1.5 1.5 0 0 1 19 6v14l-7-4.5L5 20V6a1.5 1.5 0 0 1 1.5-1.5z" fill="currentColor" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round"/></svg>`))
	navIconSources         = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><ellipse cx="12" cy="6.5" rx="7.5" ry="3" fill="none" stroke="currentColor" stroke-width="1.9"/><path d="M4.5 6.5v5.5c0 1.65 3.36 3 7.5 3s7.5-1.35 7.5-3V6.5" fill="none" stroke="currentColor" stroke-width="1.9"/><path d="M4.5 12v5.5c0 1.65 3.36 3 7.5 3s7.5-1.35 7.5-3V12" fill="none" stroke="currentColor" stroke-width="1.9"/></svg>`))
	navIconFile            = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M3.5 7.5A1.5 1.5 0 0 1 5 6h4.2l1.8 2H19a1.5 1.5 0 0 1 1.5 1.5v8A1.5 1.5 0 0 1 19 19H5a1.5 1.5 0 0 1-1.5-1.5z" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linejoin="round"/></svg>`))
	navIconLink            = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M10 14a4 4 0 0 1 0-5.66l2.34-2.34a4 4 0 1 1 5.66 5.66l-1.5 1.5" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round"/><path d="M14 10a4 4 0 0 1 0 5.66l-2.34 2.34a4 4 0 1 1-5.66-5.66l1.5-1.5" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round"/></svg>`))
	navIconUpdate          = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M12 4v11m0 0l-4-4m4 4l4-4M5 19h14" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"/></svg>`))
	navIconDownload        = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M12 4.5v9.5m0 0l-3.6-3.6M12 14l3.6-3.6M5.5 18.5h13" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"/></svg>`))
	navIconWeb             = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12" cy="12" r="8.5" fill="none" stroke="currentColor" stroke-width="1.8"/><path d="M3.5 12h17M12 3.5c2.4 2.4 3.6 5.3 3.6 8.5s-1.2 6.1-3.6 8.5c-2.4-2.4-3.6-5.3-3.6-8.5S9.6 5.9 12 3.5z" fill="none" stroke="currentColor" stroke-width="1.8"/></svg>`))
	// 互传原来是房子（跟首页共用 default），改成对开双箭头，和幕光匣「电脑 ⇄ 手机」的意思对上。
	navIconShare = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M16 3l4 4-4 4M20 7H4" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"/><path d="M8 21l-4-4 4-4M4 17h16" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"/></svg>`))
	navIconTheme = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><circle cx="12" cy="12" r="8.5" fill="none" stroke="currentColor" stroke-width="1.9"/><path d="M12 3.5a8.5 8.5 0 0 1 0 17z" fill="currentColor"/></svg>`))
	// 设置那枚齿轮：外圈一圈齿 + 中间一个孔，缩到 18px 也还认得出。
	navIconSettings        = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><path d="M12 3.6l1.6 2.2 2.6-.7.7 2.6 2.2 1.6-1.2 2.4 1.2 2.4-2.2 1.6-.7 2.6-2.6-.7L12 20.4l-1.6-2.2-2.6.7-.7-2.6L4.9 14.7l1.2-2.4-1.2-2.4 2.2-1.6.7-2.6 2.6.7z" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linejoin="round"/><circle cx="12" cy="12" r="3.1" fill="none" stroke="currentColor" stroke-width="1.6"/></svg>`))
	navIconSidebarCollapse = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="3.5" y="4.5" width="17" height="15" rx="2.5" fill="none" stroke="currentColor" stroke-width="1.8"/><path d="M9.5 4.5v15" stroke="currentColor" stroke-width="1.8"/><path d="M15.5 9.5L13 12l2.5 2.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg>`))
	navIconSidebarExpand   = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24"><rect x="3.5" y="4.5" width="17" height="15" rx="2.5" fill="none" stroke="currentColor" stroke-width="1.8"/><path d="M9.5 4.5v15" stroke="currentColor" stroke-width="1.8"/><path d="M13 9.5L15.5 12 13 14.5" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/></svg>`))
)

func tabIcon(kind routeKind) *ui.SVG {
	switch kind {
	case routeLive:
		return navIconLive
	case routeHistory:
		return navIconHistory
	case routeFavorites:
		return navIconFavorites
	case routeSources:
		return navIconSources
	case routeWeb:
		// 「网站」原来漏了这一档，落进 default 跟「首页」共用同一枚房子，
		// 侧栏里两行长得一模一样。它自己那枚地球一直在，只是没人用。
		return navIconWeb
	case routeShare:
		return navIconShare
	case routeSettings:
		return navIconSettings
	default:
		return navIconHome
	}
}
