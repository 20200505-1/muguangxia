package main

import (
	_ "embed"
	"runtime"

	"github.com/egoist/mygo"
)

// 幕光匣的窗口图标（256×256 RGBA PNG）。
//
// exe 里由 `mygo build` 内嵌的图标资源是 PNG 压缩格式，Windows 的
// LoadIcon 只认未压缩的 DIB 图标，读不出来就会退回系统默认图标，
// 表现为标题栏和任务栏上都是一个空白页。这里把图标一起编进程序，
// 启动时交给框架创建 HICON 并设置给窗口，任务栏和标题栏就正常了。
//
//go:embed icon.png
var appIconPNG []byte

// applyWindowIcon 把内嵌图标设置为窗口与任务栏图标；其它平台由
// 应用包自身的图标负责，不需要这一步。
func applyWindowIcon() {
	if runtime.GOOS != "windows" || len(appIconPNG) == 0 {
		return
	}
	_ = mygo.App.Dock.SetIcon(appIconPNG)
}