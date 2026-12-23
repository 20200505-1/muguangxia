//go:build windows

package main

import (
	"syscall"
	"time"
)

var procGetDoubleClickTime = syscall.NewLazyDLL("user32.dll").NewProc("GetDoubleClickTime")

// systemDoubleClickWindow 读系统「双击速度」设置（控制面板里能调，默认 500ms）。
// 拿不到就退回 500ms——比读一个离谱的值安全。
func systemDoubleClickWindow() time.Duration {
	if err := procGetDoubleClickTime.Find(); err != nil {
		return defaultDoubleClickWindow
	}
	ms, _, _ := procGetDoubleClickTime.Call()
	// 0 表示没拿到；大于 2 秒基本是异常值，宁可不用。
	if ms == 0 || ms > 2000 {
		return defaultDoubleClickWindow
	}
	return time.Duration(ms) * time.Millisecond
}