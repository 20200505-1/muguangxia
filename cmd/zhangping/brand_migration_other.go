//go:build !windows

package main

// 品牌迁移（Zhangping.exe -> 幕光匣.exe、%APPDATA%\zhangping -> %APPDATA%\幕光匣）
// 目前只针对 Windows 发布目录实现；其他系统保持原样。
func migrateLegacyExecutable() {}

func migrateBrandData() {}