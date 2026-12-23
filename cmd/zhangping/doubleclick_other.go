//go:build !windows

package main

import "time"

// systemDoubleClickWindow 在非 Windows 平台上没有系统级「双击速度」可读，
// 用默认值。真接入别的平台时再换成各自的设置项。
func systemDoubleClickWindow() time.Duration { return defaultDoubleClickWindow }