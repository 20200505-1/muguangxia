//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// ensureDesktopShortcut 在桌面创建（或刷新）「幕光匣.lnk」，并清掉旧品牌留下
// 的快捷方式。返回生成的快捷方式路径；任何一步失败都带错误信息返回，设置页
// 的「创建 / 修复图标」按钮据此告诉用户是否真的成功。
func ensureDesktopShortcut(exe, appDir string) (string, error) {
	exe = filepath.Clean(exe)
	appDir = filepath.Clean(appDir)
	quote := func(s string) string { return strings.ReplaceAll(s, "'", "''") }
	script := `$ErrorActionPreference='Stop';` +
		`[Console]::OutputEncoding=[System.Text.Encoding]::UTF8;` +
		`$d=(Get-ItemProperty 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders').Desktop;` +
		`$d=[Environment]::ExpandEnvironmentVariables($d);` +
		`if(-not (Test-Path -LiteralPath $d)){ New-Item -ItemType Directory -Path $d -Force | Out-Null };` +
		`$lnk=Join-Path $d '幕光匣.lnk';` +
		`$ws=New-Object -ComObject WScript.Shell;` +
		`$l=$ws.CreateShortcut($lnk);` +
		`$l.TargetPath='` + quote(exe) + `';` +
		`$l.WorkingDirectory='` + quote(appDir) + `';` +
		`$l.IconLocation='` + quote(exe) + `,0';` +
		`$l.Description='幕光匣';` +
		`$l.Save();` +
		`foreach($n in @('掌屏.lnk','幕汐.lnk')){ $old=Join-Path $d $n; if(Test-Path -LiteralPath $old){Remove-Item -LiteralPath $old -Force} };` +
		`if(-not (Test-Path -LiteralPath $lnk)){ throw '桌面快捷方式未创建' };` +
		`try { Start-Process -FilePath ie4uinit.exe -ArgumentList '-show' -WindowStyle Hidden -ErrorAction SilentlyContinue } catch {};` +
		`Write-Output $lnk`
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text == "" {
			text = err.Error()
		}
		return "", fmt.Errorf("创建桌面图标失败：%s", text)
	}
	// PowerShell 可能同时输出一些无关警告；真正的路径在最后一行。
	lines := strings.Split(text, "\n")
	lnk := strings.TrimSpace(lines[len(lines)-1])
	if lnk == "" {
		return "", fmt.Errorf("桌面图标已创建，但没有返回快捷方式路径")
	}
	return lnk, nil
}

// repairCurrentDesktopShortcut 按当前正在运行的程序重建桌面图标，指向 exe
// 所在目录；用于设置页的手动修复入口。
func repairCurrentDesktopShortcut() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("定位当前程序失败：%w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return "", fmt.Errorf("定位当前程序失败：%w", err)
	}
	return ensureDesktopShortcut(exe, filepath.Dir(exe))
}
