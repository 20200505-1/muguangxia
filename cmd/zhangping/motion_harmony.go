package main

import (
	"github.com/egoist/mygo/ui"
)

// 鸿蒙式的悬停语言：整行抬起一点点、左侧滑出一条会发光的光条、底色被强调色轻轻
// 浸一层、文字与图标向右让几像素、行内的小按钮从半透明浮到实心。全部是绘制阶段
// 的姿态与颜色，不触发重排，所以列表再长也不会因为鼠标划过掉帧。

// harmonyHover 把“鼠标在这行上”变成 0..1 的弹簧进度，供光条、位移、透明度共用。
// 同一元素每帧只算一次，键名固定，不会在长列表里拼字符串。
func harmonyHover(el ui.Element) float32 {
	target := float32(0)
	if el.Hovered() {
		target = 1
	}
	return el.AnimateTo("hx", target, animHover)
}

// harmonyWash 在整块区域上浸一层极淡的强调色，鼠标进出时缓入缓出。
// 用在本来就带底色的卡片上：底色只亮一点点，视线却立刻知道现在指着哪一条。
func harmonyWash(c *ui.Context, key string, p appPalette, el ui.Element, radius float32) {
	h := harmonyHover(el)
	if h <= 0.01 {
		return
	}
	ui.Box(c.Key(key)).Absolute().Left(0).Right(0).Top(0).Bottom(0).Radius(radius).
		Background(p.accent).Opacity(0.07 * h).PassThrough()
}

// harmonyShift 是悬停时文字/图标向右让出的距离（像素）。
func harmonyShift(hover float32) float32 {
	return 3 * hover
}

// harmonyRowButtonOpacity 让小按钮平时半隐、鼠标进到这一行再浮出来：
// 列表一眼看过去只有标题和地址，动作按钮在你需要的时候才出现。
// 底值给到 0.5：玻璃主题下这些行的底是浅色半透明面，0.3 的四号灰在
// 上面基本看不见符号，读起来像缺了两个按钮。
func harmonyRowButtonOpacity(hover float32) float32 {
	return 0.50 + 0.50*hover
}
