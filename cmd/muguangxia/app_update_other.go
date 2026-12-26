//go:build !windows

package main

import "errors"

// 自动覆盖重启目前只做了 Windows 的批处理脚本；其他系统请到项目 Release 页手动下载。
func startApplyScript(string, bool) error {
	return errors.New("当前系统不支持自动覆盖更新，请到 " + githubReleasePage() + "/releases 下载新版本")
}
