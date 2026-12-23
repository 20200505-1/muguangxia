package main

import (
	"math"
	"time"

	"github.com/egoist/mygo/ui"
)

// 沉浸光感：跟手追光 + 按压点光源。
//
// 追光取自 LxMine 的 .light::after —— 指针进入控件时，在控件背面铺一层
// 以指针为圆心的白色径向柔光（CSS 里是 radial-gradient(95px circle …,
// rgba(255,255,255,.15), transparent 78%)），悬停淡入 0.35、按下推到 1.0，
// 离开缓慢退掉；边框那圈"掠光"（.glass-surface::after 的 1px 渐变描边）用
// 控件自己的圆角裁切，视觉上就是边缘被指针照亮一点。
//
// 只画给指针真正所在的那一个控件（PointerPosition 的 inside），其余控件
// alpha 为 0 时直接返回，不产生任何绘制与渐变分配。
//
// 点光源（P1）是按下那一刻从触点扩散出去的一圈光，按下才生、抬指不掐断，
// 自己 600ms 衰减完；档位越低画的层数越少，弱档只剩一层压暗、关档什么都不画。
const (
	glowReach = 96                     // 柔光半径，DIP
	glowHover = 0.40                   // 悬停强度
	glowPeak  = 1.00                   // 按下强度
	glowRamp  = 130 * time.Millisecond // 淡入淡出时长（离开时也用它，够快不拖沓）

	pressRippleLife = 600 * time.Millisecond // 点光源从触点到消失的时长
	pressRippleMax  = 88                     // 扩散半径上限，DIP
)

// pressRippleFrames 是一次性播放的扩散序列。
//
// 用它而不是 Animate：Animate 是「朝目标值追」的弹簧，目标一改就往回走，
// 轻点一下松手会让光倒着缩回去；Keyframes 播完就停在末值，只有正在播的
// 那 600ms 才要帧，静止时零开销。末值回到 0 是为了下一次按下能从 0 重新
// 起（Keyframes 换 Run 时从「当前值」接着播），中间那 16ms 的回程由
// drop 判定掐掉，看不见。
var pressRippleFrames = []ui.Keyframe{
	{At: 0, Value: 0},
	{At: pressRippleLife, Value: 1},
	{At: pressRippleLife + 16*time.Millisecond, Value: 0},
}

// glowIntensity 是追光当前该有的强度：按下最亮，悬停次之，其余熄灭。
func glowIntensity(el ui.Element) float32 {
	switch {
	case el.Pressed():
		return glowPeak
	case el.Hovered():
		return glowHover
	}
	return 0
}

// pointerGlow 在元素背面加一层跟手柔光，radius 取元素自身的圆角，
// 免得柔光从圆角外面溢出去；再叠一层按压点光源。
//
// 档位在这里分流：关档什么都不画，弱档只留「按下压暗一档」，强/均衡
// 才有追光与扩散的光圈（强档多一圈外环）。
func pointerGlow(el ui.Element, radius float32) ui.Element {
	switch currentLightLevel {
	case lightOff:
		return el
	case lightWeak:
		return pressVeil(el, radius)
	}
	return pressRipple(hoverGlow(el, radius), radius, currentLightLevel == lightStrong)
}

// hoverGlow 是跟手柔光本体：指针在哪，光心就在哪，按下时最亮。
func hoverGlow(el ui.Element, radius float32) ui.Element {
	alpha := el.Animate("glow-alpha", glowIntensity(el), glowRamp)
	if alpha <= 0.004 {
		return el
	}
	px, py, inside := el.PointerPosition()
	if !inside {
		return el
	}
	return el.Draw(func(pt *ui.Painter, r ui.Rect) {
		if r.W < 2 || r.H < 2 {
			return
		}
		pt.FillRadialGradient(r, ui.RadialGradient{
			Center: ui.Point{X: clampUnit(px / r.W), Y: clampUnit(py / r.H)},
			Radius: glowReach,
			Stops: []ui.GradientStop{
				{Color: ui.RGBA(255, 255, 255, 0.20*alpha), At: 0},
				{Color: ui.RGBA(255, 255, 255, 0.085*alpha), At: 0.42},
				{Color: ui.RGBA(255, 255, 255, 0), At: 0.86},
			},
		}, radius)
	})
}

// pressRippleState 记着这一圈光的编号与按下点。
//
// gen 只在「刚按下」时加一，Keyframes 的 Run 一换就从 0 重播；按下点固定在
// 触点，不跟手 —— 点光源的语义是「这一下按在哪儿」，按住拖动时让光圈跟着
// 跑反而像笔刷。
type pressRippleState struct {
	gen   uint64
	held  bool
	valid bool
	x, y  float32
	last  float32
}

// pressRipple 画出按下时从触点扩散的光晕。
//
// 不是描一道硬边圆环：控件有大有小（32 高的胶囊、几百宽的列表行），硬圆环
// 在小控件上还没走出去就被裁掉，在大控件上又太薄。这里让径向渐变本身的
// 半径随时间长大、浓度随时间掉——同一份代码在小控件上是"一下子亮起来再
// 退掉"，在大控件上是一圈光推出去，边缘始终是软的。
//
// 每档都是"内芯 + 外晕"两层：内芯贴着触点最亮，外晕铺开慢慢退；强档再多一层
// 更远更淡、晚 70ms 起跑的光。光画在元素自己的绘制层里，内容（文字、图标）
// 后画，永远压在光上面。
func pressRipple(el ui.Element, radius float32, twin bool) ui.Element {
	st := ui.Local(el, "press-ripple", func() pressRippleState { return pressRippleState{} })
	if st == nil {
		return el
	}
	if el.Pressed() {
		if !st.held {
			st.held = true
			st.gen++
			st.last = 0
			if px, py, inside := el.PointerPosition(); inside {
				st.x, st.y, st.valid = px, py, true
			} else {
				st.valid = false
			}
		}
	} else {
		st.held = false
	}
	if st.gen == 0 {
		return el
	}

	p := el.Keyframes("press-ripple", pressRippleFrames, ui.KeyframeOptions{Run: st.gen})
	drop := p <= 0.001 || p >= 0.999 || p < st.last
	st.last = p
	if drop {
		return el
	}
	var out float32
	if twin {
		q := el.Keyframes("press-ripple-outer", pressRippleFrames, ui.KeyframeOptions{
			Run:   st.gen,
			Delay: 70 * time.Millisecond,
		})
		out = q
	}

	return el.Draw(func(pt *ui.Painter, r ui.Rect) {
		if r.W < 4 || r.H < 4 {
			return
		}
		cx, cy := r.W/2, r.H/2
		if st.valid {
			cx, cy = st.x, st.y
		}
		// 扩散半径按控件最大边算：横长的列表行也能把光铺满一条。
		reach := min(max(max(r.W, r.H)*0.62, 26), pressRippleMax)
		center := ui.Point{X: clampUnit(cx / r.W), Y: clampUnit(cy / r.H)}
		glow := func(k, peak, span float32) {
			if k <= 0 || k >= 0.999 {
				return
			}
			e := ui.EaseOut(k)
			f := float32(math.Pow(float64(1-k), 1.35))
			a := peak * f
			if a <= 0.004 {
				return
			}
			pt.FillRadialGradient(r, ui.RadialGradient{
				Center: center,
				Radius: 6 + reach*span*e,
				Stops: []ui.GradientStop{
					{Color: ui.RGBA(255, 255, 255, a), At: 0},
					{Color: ui.RGBA(255, 255, 255, a*0.45), At: 0.46},
					{Color: ui.RGBA(255, 255, 255, a*0.12), At: 0.78},
					{Color: ui.RGBA(255, 255, 255, 0), At: 1},
				},
			}, radius)
		}
		glow(p, 0.55, 0.34) // 内芯：贴着触点，最亮
		glow(p, 0.22, 0.95) // 外晕：铺开，慢慢退
		if twin {
			glow(out, 0.18, 1.7) // 强档多一层更远更淡的光
		}
	})
}

// pressLight 是「按下」这一下的光反馈，按档位选实现：关档没有，弱档只压暗
// 一档，强/均衡才有扩散的光晕（强档多一层外晕）。
func pressLight(el ui.Element, radius float32) ui.Element {
	switch currentLightLevel {
	case lightOff:
		return el
	case lightWeak:
		return pressVeil(el, radius)
	}
	return pressRipple(el, radius, currentLightLevel == lightStrong)
}

// pressVeil 是弱档的按下反馈：不画渐变、不画圈，只在控件上压一层会退掉的
// 暗色 —— 一次圆角矩形填充，老 GPU 上几乎白送。
func pressVeil(el ui.Element, radius float32) ui.Element {
	st := ui.Local(el, "press-veil", func() pressRippleState { return pressRippleState{} })
	if st == nil {
		return el
	}
	if el.Pressed() {
		if !st.held {
			st.held = true
			st.gen++
			st.last = 0
		}
	} else {
		st.held = false
	}
	if st.gen == 0 {
		return el
	}
	p := el.Keyframes("press-veil", pressRippleFrames, ui.KeyframeOptions{Run: st.gen})
	drop := p <= 0.001 || p >= 0.999 || p < st.last
	st.last = p
	if drop {
		return el
	}
	fade := (1 - p) * (1 - p)
	return el.Draw(func(pt *ui.Painter, r ui.Rect) {
		if r.W < 4 || r.H < 4 {
			return
		}
		pt.Fill(r, ui.RGBA(0, 0, 0, 0.16*fade), radius)
	})
}

func clampUnit(v float32) float32 { return min(max(v, 0), 1) }
