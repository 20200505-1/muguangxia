package main

import (
	"github.com/egoist/mygo/ui"
)

// lightLevel 是「沉浸光感」的强度档：强、均衡、弱、关。
//
// 它只管花多少算力在光上，不管配色——配色是主题（影院深色 / 玻璃拟态）。
// 这样两套主题都能各自调光感：影院组在弱档本来就是平面，玻璃组在弱档要
// 从「逐像素模糊的磨砂」退回「半透明纯色 + 亮边」。
//
// 档位的现实来源是设备：桌面独显随便开，2016 年的安卓盒子（Mali-450、
// A53、1~2GB 内存）连全屏一次高斯模糊都要 4~8ms，只能给弱档。计划文档
// 里那套四档就是这么来的，代码里先把它变成一个能读能写的开关，后面
// 点光源、粒子、焦点光都挂在它上面。
type lightLevel int

const (
	// lightStrong 是「强」：全部光效，磨砂用真实材质，背景三团光斑。
	lightStrong lightLevel = iota
	// lightBalanced 是「均衡」：默认档，材质保留但收敛，光斑两层。
	lightBalanced
	// lightWeak 是「弱」：不用逐像素模糊的材质，改半透明纯色贴面；光斑
	// 只留一层，且不漂移。
	lightWeak
	// lightOff 是「关」：不画光斑、不用材质，面板一律纯色贴面。
	lightOff
)

// currentLightLevel 是当前生效的档位。和 currentUITheme 一样是包级变量：
// 单窗口应用，切档后下一帧就换过来，不用重建窗口。
var currentLightLevel = lightBalanced

func lightFromName(name string) lightLevel {
	switch name {
	case "strong":
		return lightStrong
	case "weak":
		return lightWeak
	case "off":
		return lightOff
	}
	return lightBalanced
}

func (l lightLevel) name() string {
	switch l {
	case lightStrong:
		return "strong"
	case lightWeak:
		return "weak"
	case lightOff:
		return "off"
	}
	return "balanced"
}

func (l lightLevel) blurb() string {
	switch l {
	case lightStrong:
		return "磨砂模糊 + 背景光斑全开，光感最足。高性能机器用这档。"
	case lightWeak:
		return "不跑磨砂模糊，浮层改半透明贴面，只留最亮的两团光。核显、老机器用这档。"
	case lightOff:
		return "不画背景光斑、不跑模糊；底色渐变和半透明面板仍在，不会变成一块块死色。最省。"
	}
	return "保留磨砂模糊，背景光斑略收一层，观感与性能兼顾。默认。"
}

// glassLayers 是背景光斑画几层。0 表示这档不画。
//
// 一共三团光斑，强档全开，均衡档收掉最淡的一团（默认档也要照顾帧率），
// 弱档只留最亮的一团——一团整屏径向渐变就是一次全屏填充，弱档以下
// 不再叠层；关档一层不画。
func (l lightLevel) glassLayers() int {
	switch l {
	case lightStrong:
		return 3
	case lightWeak:
		return 1
	case lightOff:
		return 0
	}
	return 2
}

// lxLayers 是「深空蓝」底色上四团光斑画几层：强档四团，均衡三团，
// 弱档两团，关档不画。主光（左上那团天蓝）永远排第一，收层时先保它。
func (l lightLevel) lxLayers() int {
	switch l {
	case lightStrong:
		return 4
	case lightWeak:
		return 2
	case lightOff:
		return 0
	}
	return 3
}

// usesMaterial 表示这一档还买不买得起 glass 材质。材质要对身后整块背景
// 逐像素采样再模糊，是全部光效里最贵的一项；弱档以下一律不用。
func (l lightLevel) usesMaterial() bool {
	return l == lightStrong || l == lightBalanced
}

// lightIndexOf 把档位换成段控的下标。
func lightIndexOf(l lightLevel) int {
	switch l {
	case lightStrong:
		return 0
	case lightWeak:
		return 2
	case lightOff:
		return 3
	}
	return 1
}

// lightAt 把段控的下标换回档位。
func lightAt(i int) lightLevel {
	switch i {
	case 0:
		return lightStrong
	case 2:
		return lightWeak
	case 3:
		return lightOff
	}
	return lightBalanced
}

// flatFill 是「不用材质」时浮层的替代填充：带底色的高不透明度半透面。
//
// 早先这里给的是完全不透明的实色块，结果是弱/关两档一开，浮层就变成一块块
// 死板色砖，和「开」完全是两个软件。现在改成 0.90~0.92 的深色半透面：底色
// 渐变还能透出一点，浮层不显得死；同时深色够浓，底下的海报标题不会透上来
// 和面板文字打架。分层依旧靠描边和投影。
func flatFill(glassTheme bool) ui.Color {
	if glassTheme {
		return ui.RGBA(27, 21, 56, 0.92)
	}
	return ui.RGBA(13, 17, 32, 0.92)
}
