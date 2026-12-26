package main

import "github.com/egoist/mygo"

// 窗口默认尺寸按屏幕工作区算，而不是写死 1120×760：13 寸笔记本 1366×768
// 上 1120×760 几乎顶满任务栏，4K 屏上又小得像便签。这里取工作区的
// 78%×82%，再夹在 [1024,1760]×[640,1040] 之间，保证两种屏幕都留出
// 边缘，观感一致。用户拖过窗口之后由 window-state.json 接管，这里只在
// 第一次打开（或状态文件丢了）时生效。
func defaultWindowSize() (int, int) {
	work := mygo.Screen.PrimaryDisplay().WorkArea
	if work.Width <= 0 || work.Height <= 0 {
		return 1120, 760
	}
	return windowSizeFromWorkArea(work.Width, work.Height)
}

// windowSizeFromWorkArea 把工作区换算成窗口尺寸，抽出来便于测试。
func windowSizeFromWorkArea(workW, workH int) (int, int) {
	if workW <= 0 || workH <= 0 {
		return 1120, 760
	}
	w := clampWindowSide(int(float64(workW)*0.78), 1024, 1760)
	h := clampWindowSide(int(float64(workH)*0.82), 640, 1040)
	return w, h
}

func clampWindowSide(v, low, high int) int {
	if v < low {
		return low
	}
	if v > high {
		return high
	}
	return v
}