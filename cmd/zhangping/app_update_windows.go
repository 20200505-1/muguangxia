//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// startApplyScript 在隐藏窗口里启动覆盖脚本，脚本会自己等本进程退出、
// 复制新文件；restart 为 true 时再重启软件，false 时只覆盖，下次启动生效。
func startApplyScript(script string, restart bool) error {
	args := []string{"/C", script}
	if restart {
		args = append(args, "restart")
	}
	cmd := exec.Command("cmd.exe", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
