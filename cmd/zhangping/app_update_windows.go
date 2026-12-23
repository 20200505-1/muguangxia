//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// startApplyScript 在隐藏窗口里启动覆盖脚本，脚本会自己等本进程退出、
// 复制新文件、再重启软件，所以这里只管把它拉起来。
func startApplyScript(script string) error {
	cmd := exec.Command("cmd.exe", "/C", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
