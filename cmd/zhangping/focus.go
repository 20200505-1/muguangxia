package main

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
)

// 沉浸光感 P3 第一步：键盘导览（TV 前置）与焦点光。
//
// 桌面这一层没有"指针"，遥控器只有四个方向和确认。所以焦点必须自己有一套：
// 谁可以被选中、往哪个方向走、走到哪、按确认干什么。这里不碰 mygo 自带的
// Tab 焦点（那是给无障碍和对话框用的），而是另起一条"导览"通道——方向键第一
// 下把导览打开，之后方向键只在导览内移动，Esc / 点一下鼠标就退出。
//
// 焦点光是画在覆盖层里的一圈：描边 + 外发光，强/均衡档再加一颗沿轮廓走的
// 光点。不用给每个控件改样式，所以任何能报出自己矩形的元素都能被点亮。
const (
	focusRingFrame    = 60                      // 光点移动时最多要 60fps
	focusSteadyFrame  = 30                      // 侧栏常亮光点：常驻动画，30fps 够顺，少烧一半重绘
	focusFlowPeriod   = 2400 * time.Millisecond // 光点绕轮廓一圈
	focusSteadyPeriod = 3200 * time.Millisecond // 侧栏选中格的常亮光点绕一圈（比导览焦点慢一点，不抢眼）
	focusGlidePeriod  = 220 * time.Millisecond  // 换页时选中光圈从旧格滑到新格
)

// focusStop 是一个可以停焦点的位置。rect 是上一帧的窗口矩形，act 是确认键。
type focusStop struct {
	id     string
	zone   string // "nav" 侧栏 / "main" 内容区
	rect   ui.Rect
	radius float32
	act    func()
}

type focusLayer struct {
	active bool
	id     string
	cur    []focusStop
	prev   []focusStop
	moved  time.Time
	// reveal 是"刚落到的这一块还没被滚进视口"的记号：登记到它时顺手把
	// 所在列表滚过去，然后清掉。用 id 而不是闭包，是因为滚动要调用列表
	// 状态，而状态只有构建到那一格时才知道自己排在第几行。
	reveal string
	// 侧栏光：导览没开时，侧栏里"当前这一页"那一格常亮同一圈焦点光，光点
	// 一直绕行，只认选中的页，不跟鼠标跑（鼠标停到别的行上光圈就跳过去，看
	// 着像在乱跳，选中态自己也说不清在哪）。selCur 在构建时登记，selPrev 是
	// 上一帧的矩形；steadyKey 记着现在亮的是哪一格，steadyAnchor 是它亮起来
	// 的时刻。换页时 glideFrom / glideStart 让光圈从旧格平滑滑到新格。
	selCur       []focusStop
	selPrev      []focusStop
	steadyKey    string
	steadyAnchor time.Time
	glideFrom    focusStop
	glideStart   time.Time
	// steadyPausedAt 记着窗口失焦（不在前台）的那一刻：失焦期间常亮光点不走、
	// 不请帧，窗口回到前台时把这段暂停补进 steadyAnchor，光点从停下的地方
	// 接着绕，不跳相位。看别的窗口时幕光匣就完全不跑这 30fps 的重绘。
	steadyPausedAt time.Time
	// noSteadyFlow 关掉侧栏常亮光点的绕行动画：只给骨架/待机测试用，让它们
	// 还能单独断言页面内容加载完后不再请求帧（常驻光效是产品要的，不算泄漏）。
	noSteadyFlow bool
}

// focusSel 登记侧栏里当前选中的那一格，供常亮选中光用；不参与导览的
// 方向键落点。用 LayoutBounds 而不是 Bounds：指针停在这一行上时行会有
// 1.04 倍的悬停放大，用 Bounds 的话光圈会跟着那张放大缩一下，看着一顿一顿的。
func (a *app) focusSel(id string, el ui.Element, radius float32) {
	r := el.LayoutBounds()
	if r.W < 6 || r.H < 6 {
		return
	}
	a.focus.selCur = append(a.focus.selCur, focusStop{id: id, zone: "nav", rect: r, radius: radius})
}

// focusStop 在构建元素时登记一个焦点位置。act 为 nil 表示这一块只能看不能确认，
// reveal 为 nil 表示它不需要滚动跟随（比如侧栏，一屏就放得下）。
//
// 导览没打开时也照常登记：一是打开导览马上就有位置可去，二是矩形本来来自上一帧，
// 少登记一帧反而会错位。
func (a *app) focusStop(id, zone string, el ui.Element, radius float32, act, reveal func()) {
	r := el.Bounds()
	if r.W < 6 || r.H < 6 {
		return
	}
	if a.focus.reveal == id {
		a.focus.reveal = ""
		if reveal != nil {
			reveal()
		}
	}
	a.focus.cur = append(a.focus.cur, focusStop{id: id, zone: zone, rect: r, radius: radius, act: act})
}

// focusBeginFrame / focusEndFrame 把"这一帧登记了什么"整理成下一帧可用的列表。
func (a *app) focusBeginFrame() {
	a.focus.cur = a.focus.cur[:0]
	a.focus.selCur = a.focus.selCur[:0]
}

func (a *app) focusEndFrame(player bool, now time.Time, windowActive bool) {
	// 播放页不用导览：进去就自动退出，免得焦点圈挂在播放器上。
	if a.focus.active && (player || len(a.focus.cur) == 0) {
		a.focusExit()
	}
	// 窗口失焦：常亮光点停在这一刻，不再请下一帧；回到前台时把这整段暂停
	// 补进起点，光点从原来的相位接着走（不跳、也不因为回来而突然快进）。
	if !windowActive {
		if a.focus.steadyPausedAt.IsZero() {
			a.focus.steadyPausedAt = now
		}
	} else if !a.focus.steadyPausedAt.IsZero() {
		paused := now.Sub(a.focus.steadyPausedAt)
		a.focus.steadyPausedAt = time.Time{}
		if !a.focus.steadyAnchor.IsZero() {
			a.focus.steadyAnchor = a.focus.steadyAnchor.Add(paused)
		}
		if !a.focus.moved.IsZero() {
			a.focus.moved = a.focus.moved.Add(paused)
		}
		if !a.focus.glideStart.IsZero() {
			a.focus.glideStart = a.focus.glideStart.Add(paused)
		}
	}
	a.focus.prev = append(a.focus.prev[:0], a.focus.cur...)

	// 换登记之前先按下旧登记算一下此刻光圈在哪：换页时就从这一刻的位置出发
	// 滑向新选中的那一格，而不是瞬移过去。
	var from focusStop
	hadFrom := false
	if len(a.focus.selPrev) > 0 {
		from, _ = a.focus.glideBox(now, a.focus.selPrev[0])
		hadFrom = true
	}
	a.focus.selPrev = append(a.focus.selPrev[:0], a.focus.selCur...)
	steady := ""
	if len(a.focus.selPrev) > 0 {
		steady = "sel:" + a.focus.selPrev[0].id
	}
	if steady != a.focus.steadyKey {
		a.focus.glideFrom, a.focus.glideStart = focusStop{}, time.Time{}
		if steady != "" && hadFrom && !a.focus.noSteadyFlow {
			a.focus.glideFrom, a.focus.glideStart = from, now
		}
		// 第一次亮起来或者整格消失：光点从头绕。两格之间切换则接着原来的
		// 相位继续走，只有位置在滑，光点不用从头起步。
		if a.focus.steadyKey == "" || steady == "" {
			a.focus.steadyAnchor = now
		}
		a.focus.steadyKey = steady
	}
	// 落点这一帧没登记到（id 已经不在页面上）就把记号丢掉，免得几帧之后
	// 某一格复用了同名 id 时莫名其妙地滚一下。
	a.focus.reveal = ""
	// 焦点所在的位置这一帧没登记（换页、列表变了）就把焦点挪到同区第一个。
	if a.focus.active && a.focus.find(a.focus.id) == nil {
		if next := a.focus.firstInZone(a.focus.zone()); next != nil {
			a.focus.id = next.id
			a.focus.moved = now
			a.focus.reveal = next.id
		} else {
			a.focusExit()
		}
	}
}

func (a *app) focusExit() {
	a.focus.active = false
	a.focus.id = ""
}

func (a *focusLayer) find(id string) *focusStop {
	for i := range a.cur {
		if a.cur[i].id == id {
			return &a.cur[i]
		}
	}
	return nil
}

func (a *focusLayer) findPrev(id string) *focusStop {
	for i := range a.prev {
		if a.prev[i].id == id {
			return &a.prev[i]
		}
	}
	return nil
}

// zone 返回当前焦点所在的区；没有焦点时默认从侧栏开始（和指针用户的视线一致）。
func (a *focusLayer) zone() string {
	if s := a.find(a.id); s != nil {
		return s.zone
	}
	return "nav"
}

func (a *focusLayer) firstInZone(zone string) *focusStop {
	for i := range a.cur {
		if a.cur[i].zone == zone {
			return &a.cur[i]
		}
	}
	for i := range a.cur {
		return &a.cur[i]
	}
	return nil
}

// handleFocusNav 吃掉导览相关的按键；返回 true 表示这一次按键已经被导览用掉。
func (a *app) handleFocusNav(c *ui.Context) bool {
	if c.FocusTakesText() {
		return false
	}
	dir, ok := focusDirection(c)
	if !ok {
		if a.focus.active && c.Shortcut(0, ui.KeyEscape) && !c.ShortcutRepeated() {
			a.focusExit()
			return true
		}
		if a.focus.active && (c.Shortcut(0, ui.KeyEnter) || c.Shortcut(0, ui.KeySpace)) && !c.ShortcutRepeated() {
			if s := a.focus.findPrev(a.focus.id); s != nil && s.act != nil {
				s.act()
				return true
			}
			return true
		}
		return false
	}
	if !a.focus.active {
		// 第一下方向键只是把导览打开，不顺便挪一格——否则用户看不到自己按了什么。
		a.focus.active = true
		if s := a.focus.firstInZone("nav"); s != nil {
			a.focus.id = s.id
			a.focus.moved = c.Now()
		}
		return true
	}
	from := a.focus.findPrev(a.focus.id)
	if from == nil {
		if s := a.focus.firstInZone("nav"); s != nil {
			a.focus.id = s.id
			a.focus.moved = c.Now()
		}
		return true
	}
	next := nearestFocusStop(a.focus.prev, from, dir)
	if next != nil {
		a.focus.id = next.id
		a.focus.moved = c.Now()
		// 落点可能已经在视口外（长列表、海报墙）：让它在构建到自己那一格时
		// 把所列表滚过去，否则遥控器按着按着焦点就跑出屏幕了。
		a.focus.reveal = next.id
	}
	return true
}

// focusDir 是导览自己的方向，别和 mygo 的 ui.Direction（书写方向）搞混。
type focusDir uint8

const (
	focusUp focusDir = iota
	focusDown
	focusLeft
	focusRight
)

func focusDirection(c *ui.Context) (focusDir, bool) {
	switch {
	case c.Shortcut(0, ui.KeyUp):
		return focusUp, true
	case c.Shortcut(0, ui.KeyDown):
		return focusDown, true
	case c.Shortcut(0, ui.KeyLeft):
		return focusLeft, true
	case c.Shortcut(0, ui.KeyRight):
		return focusRight, true
	}
	return 0, false
}

// nearestFocusStop 在方向上找最近的一块：主要看主轴距离，垂直偏移按两倍计入，
// 这样同一行里左右移动不会斜着跳到下一行去。
func nearestFocusStop(stops []focusStop, from *focusStop, dir focusDir) *focusStop {
	fx, fy := from.rect.X+from.rect.W/2, from.rect.Y+from.rect.H/2
	best := -1
	bestScore := math.MaxFloat32
	for i := range stops {
		if stops[i].id == from.id {
			continue
		}
		cx := stops[i].rect.X + stops[i].rect.W/2
		cy := stops[i].rect.Y + stops[i].rect.H/2
		var primary, secondary float64
		switch dir {
		case focusUp:
			if cy >= fy-2 {
				continue
			}
			primary, secondary = float64(fy-cy), math.Abs(float64(cx-fx))
		case focusDown:
			if cy <= fy+2 {
				continue
			}
			primary, secondary = float64(cy-fy), math.Abs(float64(cx-fx))
		case focusLeft:
			if cx >= fx-2 {
				continue
			}
			primary, secondary = float64(fx-cx), math.Abs(float64(cy-fy))
		default:
			if cx <= fx+2 {
				continue
			}
			primary, secondary = float64(cx-fx), math.Abs(float64(cy-fy))
		}
		score := primary + 2*secondary
		// 同区优先：跨区（侧栏 ↔ 内容）要明显更近才跳，否则方向键会在
		// 两个区之间来回跳，用户根本不知道下一格会落在哪。
		if stops[i].zone != from.zone {
			score *= 1.35
		}
		if score < bestScore {
			best, bestScore = i, score
		}
	}
	if best < 0 {
		return nil
	}
	return &stops[best]
}

// focusRingLayer 画焦点的描边与外发光，下面那一层是窗口内容。
//
// 导览开着时画在焦点那一格上，光点按导览的速度绕行。导览没开时改亮侧栏
// 光：当前这一页那一格常亮同一圈光，光点自己沿轮廓绕行（鼠标在不在上面
// 都在动）；指针停在侧栏哪一格上，光圈先跟到那一格转，移开再回到选中格
// 接着绕。
func (a *app) focusRingLayer(c *ui.Context) {
	if a.player != nil {
		return
	}
	var ring focusStop
	var anchor time.Time
	period := focusFlowPeriod
	steady := false
	if a.focus.active {
		s := a.focus.find(a.focus.id)
		if s == nil {
			return
		}
		ring, anchor = *s, a.focus.moved
	} else if len(a.focus.selPrev) > 0 {
		ring, anchor = a.focus.selPrev[0], a.focus.steadyAnchor
		period = focusSteadyPeriod
		steady = true
	} else {
		return
	}
	p := paletteFor(c)
	lit := currentLightLevel
	still := c.Preferences().ReduceMotion
	flow := a.focus.active || !a.focus.noSteadyFlow
	// 窗口在前台才让常亮光点动起来：切到别的窗口后停在这一刻、不请帧，
	// 幕光匣就不再白烧 30fps 的重绘；读 WindowActive 也让窗口切回来时自己重建
	// 一帧接着动。注意这里必须在构建期读（注册依赖），不能只在绘制回调里读。
	windowActive := c.WindowActive()
	ui.Box(c.Key("focus-ring-layer")).Absolute().Fill().PassThrough().
		Draw(func(pt *ui.Painter, r ui.Rect) {
			paused := steady && !a.focus.steadyPausedAt.IsZero()
			gliding := false
			if steady && !still && !paused {
				// 换页后这小段时间里光圈在从旧格滑向新格：滑行跟着屏幕刷新率
				// 走（别在 30fps 上跳格），任何光档都要请帧，不然弱档下光圈会
				// 停在旧格上不动。
				ring, gliding = a.focus.glideBox(pt.Now(), ring)
				if gliding && windowActive {
					pt.AnimationFrame()
				}
			}
			box := ui.Rect{
				X: ring.rect.X - r.X,
				Y: ring.rect.Y - r.Y,
				W: ring.rect.W,
				H: ring.rect.H,
			}
			rad := ring.radius
			dot := func() {
				if !still && lit != lightWeak && lit != lightOff {
					if flow {
						if paused {
							// 失焦时停在最初停下的相位，别的重绘带出来的帧也画在
							// 同一处，不动。
							focusFlowDotAt(pt, box, rad, p.accent, a.focus.steadyPausedAt, anchor, period)
							return
						}
						focusFlowDot(pt, box, rad, p.accent, anchor, period)
						if !windowActive {
							return
						}
						if a.focus.active {
							pt.AnimationFrameRate(focusRingFrame)
						} else if !gliding {
							pt.AnimationFrameRate(focusSteadyFrame)
						}
					} else {
						// 测试关掉常驻动画时：光点停在起点（左上角）。
						focusDotAt(pt, box, rad, p.accent, 0)
					}
				}
			}
			switch lit {
			case lightStrong:
				// 外发光走真正的高斯晕（Shadow 只落在框外，框里不会被染脏）：
				// 一层宽而淡的气晕，再叠一层贴着边框的聚光；然后才压描边。
				// 以前用几道放大的同心描边模拟发光，圈与圈之间露出底色，看着
				// 像画了几道环，不像光。
				pt.Shadow(box, rad, 0, 0, 20, 1, p.accent.Alpha(0.34))
				pt.Shadow(box, rad, 0, 0, 8, 0, p.accent.Alpha(0.42))
				pt.Stroke(box, p.accent.Alpha(0.30), rad, 3.2)
				pt.Stroke(box, focusRimColor(p.accent), rad, 1.5)
				dot()
			case lightBalanced:
				pt.Shadow(box, rad, 0, 0, 15, 0.5, p.accent.Alpha(0.34))
				pt.Shadow(box, rad, 0, 0, 6, 0, p.accent.Alpha(0.42))
				pt.Stroke(box, p.accent.Alpha(0.26), rad, 2.6)
				pt.Stroke(box, focusRimColor(p.accent), rad, 1.4)
				dot()
			case lightWeak:
				// 弱档只有一圈实线，不发光、不流动。
				pt.Stroke(box, p.accent.Alpha(0.92), rad, 1.6)
			default:
				// 关档：焦点仍然必须看得见，只是不用光——一圈中性描边。
				pt.Stroke(box, p.text.Alpha(0.68), rad, 1.6)
			}
		})
}

// glideBox 返回常亮光圈在 now 这一刻该画的位置：换页后的 focusGlidePeriod 里
// 从 glideFrom 缓出滑到 dst，滑完就停在 dst。返回的 bool 表示还在滑。
func (f *focusLayer) glideBox(now time.Time, dst focusStop) (focusStop, bool) {
	if f.glideFrom.id == "" || f.glideStart.IsZero() || f.glideFrom.id == dst.id {
		return dst, false
	}
	t := float32(now.Sub(f.glideStart)) / float32(focusGlidePeriod)
	if t >= 1 {
		return dst, false
	}
	if t < 0 {
		t = 0
	}
	e := 1 - (1-t)*(1-t)*(1-t) // ease-out cubic：起步快、落位轻
	lerp := func(a, b float32) float32 { return a + (b-a)*e }
	dst.rect = ui.Rect{
		X: lerp(f.glideFrom.rect.X, dst.rect.X),
		Y: lerp(f.glideFrom.rect.Y, dst.rect.Y),
		W: lerp(f.glideFrom.rect.W, dst.rect.W),
		H: lerp(f.glideFrom.rect.H, dst.rect.H),
	}
	dst.radius = lerp(f.glideFrom.radius, dst.radius)
	return dst, true
}

// focusFlowDot 在轮廓上画一颗绕行的光点：位置只由"焦点停下多久"决定，不累积
// 状态，所以焦点一换就从头开始绕，方向键连按也不会跑偏。
func focusFlowDot(pt *ui.Painter, box ui.Rect, rad float32, accent ui.Color, moved time.Time, period time.Duration) {
	focusFlowDotAt(pt, box, rad, accent, pt.Now(), moved, period)
}

// focusFlowDotAt 是 focusFlowDot 用指定时刻的版本：窗口失焦时停在停下的那一
// 刻，不跟着墙钟走。
func focusFlowDotAt(pt *ui.Painter, box ui.Rect, rad float32, accent ui.Color, now time.Time, moved time.Time, period time.Duration) {
	elapsed := now.Sub(moved)
	if elapsed < 0 || period <= 0 {
		return
	}
	focusDotAt(pt, box, rad, accent, float32(elapsed%period)/float32(period))
}

// focusRimColor 是光圈亮芯的颜色：品牌强调色往白里提亮一点，像玻璃边上一道
// 被光打亮的高光线，比直接用强调色更"发光"。
func focusRimColor(accent ui.Color) ui.Color {
	return accent.Mix(ui.RGBA(255, 255, 255, 1), 0.42).Alpha(0.96)
}

// focusDotAt 把光点画在轮廓 0..1 的 phase 处（0＝左上角起点）：白色亮芯裹着
// 青色光晕，身后拖一段越来越淡、越来越细的尾迹，像一颗沿边框绕行的小流星。
func focusDotAt(pt *ui.Painter, box ui.Rect, rad float32, accent ui.Color, phase float32) {
	const (
		tailSegs = 20   // 尾迹分段
		tailLen  = 54.0 // 尾迹弧长（DIP）
	)
	if per := roundedRectPerimeter(box, rad); per > 1 {
		for i := tailSegs; i >= 1; i-- {
			t := float32(i) / tailSegs // 0..1，越大越靠尾尖
			at := wrapPhase(phase - t*tailLen/per)
			x, y := roundedRectPoint(box, rad, at)
			r := 2.6*(1-t) + 0.55
			pt.Fill(ui.Rect{X: x - r, Y: y - r, W: 2 * r, H: 2 * r}, accent.Alpha(0.62*(1-t)*(1-t)), r)
		}
	}
	x, y := roundedRectPoint(box, rad, wrapPhase(phase))
	// 光晕：青色从光点向外化开，没有硬边。
	pt.FillRadialGradient(ui.Rect{X: x - 16, Y: y - 16, W: 32, H: 32}, ui.RadialGradient{
		Center: ui.Point{X: 0.5, Y: 0.5},
		Radius: 16,
		Stops: []ui.GradientStop{
			{At: 0, Color: accent.Alpha(0.95)},
			{At: 0.36, Color: accent.Alpha(0.38)},
			{At: 1, Color: ui.Transparent},
		},
	}, 16)
	// 亮芯：白里带一点青。
	core := ui.Rect{X: x - 3.5, Y: y - 3.5, W: 7, H: 7}
	pt.Fill(core, ui.RGBA(255, 255, 255, 0.97), 3.5)
}

func wrapPhase(p float32) float32 {
	p -= float32(math.Floor(float64(p)))
	return p
}

// roundedRectPerimeter 是圆角矩形轮廓的周长。
func roundedRectPerimeter(r ui.Rect, rad float32) float32 {
	rad = min(rad, min(r.W, r.H)/2)
	straightW := max(r.W-2*rad, 0)
	straightH := max(r.H-2*rad, 0)
	arc := float32(math.Pi) * rad / 2
	return 2*straightW + 2*straightH + 4*arc
}

// roundedRectPoint 取圆角矩形轮廓上 0..1 处的位置，p=0 从左上角起步顺时针走。
func roundedRectPoint(r ui.Rect, rad float32, p float32) (float32, float32) {
	rad = min(rad, min(r.W, r.H)/2)
	straightW := max(r.W-2*rad, 0)
	straightH := max(r.H-2*rad, 0)
	arc := float32(math.Pi) * rad / 2
	total := 2*straightW + 2*straightH + 4*arc
	if total <= 0 {
		return r.X + r.W/2, r.Y + r.H/2
	}
	d := p * total
	// 上边 → 右上角 → 右边 → 右下角 → 下边 → 左下角 → 左边 → 左上角
	if d < straightW {
		return r.X + rad + d, r.Y
	}
	d -= straightW
	if d < arc {
		return arcPoint(r.X+r.W-rad, r.Y+rad, rad, -math.Pi/2, d/arc)
	}
	d -= arc
	if d < straightH {
		return r.X + r.W, r.Y + rad + d
	}
	d -= straightH
	if d < arc {
		return arcPoint(r.X+r.W-rad, r.Y+r.H-rad, rad, 0, d/arc)
	}
	d -= arc
	if d < straightW {
		return r.X + r.W - rad - d, r.Y + r.H
	}
	d -= straightW
	if d < arc {
		return arcPoint(r.X+rad, r.Y+r.H-rad, rad, math.Pi/2, d/arc)
	}
	d -= arc
	if d < straightH {
		return r.X, r.Y + r.H - rad - d
	}
	d -= straightH
	return arcPoint(r.X+rad, r.Y+rad, rad, math.Pi, min(d/arc, 0.9999))
}

func arcPoint(cx, cy, rad float32, start float64, t float32) (float32, float32) {
	a := start + float64(t)*math.Pi/2
	return cx + rad*float32(math.Cos(a)), cy + rad*float32(math.Sin(a))
}
