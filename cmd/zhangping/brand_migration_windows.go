//go:build windows

package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

const (
	brandFolderName = "幕光匣"
	brandExeName    = "幕光匣.exe"
	legacyExeName   = "Zhangping.exe"
)

// legacyBrandDirs 是改名前的用户数据 / WebView2 目录名，越新的排越前。
var legacyBrandDirs = []string{"掌屏", "Zhangping", "zhangping", "幕汐", "小幕", "xiaomu"}

// migrateLegacyExecutable 在旧版 Zhangping.exe 第一次以新版二进制启动时，
// 把正在运行的程序复制成 幕光匣.exe，刷新桌面快捷方式，再由一个隐藏脚本
// 等本进程退出后删掉旧文件名并拉起新文件名。更新后自动覆盖到新名字靠它完成。
func migrateLegacyExecutable() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	exe = filepath.Clean(exe)
	if !strings.EqualFold(filepath.Base(exe), legacyExeName) {
		return
	}
	dir := filepath.Dir(exe)
	target := filepath.Join(dir, brandExeName)
	if err := copyRunningExe(exe, target); err != nil {
		return
	}
	ensureDesktopShortcut(target, dir)
	if err := relaunchAfterRemovingOld(exe, target, os.Getpid(), os.Args[1:]); err != nil {
		return
	}
	os.Exit(0)
}

// copyRunningExe 把当前 exe 复制到 target；先写临时文件再改名，避免复制一半。
func copyRunningExe(src, target string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := target + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(target)
		if err2 := os.Rename(tmp, target); err2 != nil {
			_ = os.Remove(tmp)
			return err2
		}
	}
	return nil
}

// relaunchAfterRemovingOld 写一个临时批处理：等 pid 退出，删掉旧 exe，再
// 用新 exe 重新启动（保留命令行参数），最后删掉脚本自己。
func relaunchAfterRemovingOld(oldExe, newExe string, pid int, args []string) error {
	var b strings.Builder
	b.WriteString("@echo off\r\n")
	// 新版程序名和用户目录可能含中文，批处理按 UTF-8 执行才不会乱码。
	b.WriteString("chcp 65001 >nul\r\n")
	b.WriteString("setlocal\r\n")
	b.WriteString(":wait\r\n")
	fmt.Fprintf(&b, "tasklist /FI \"PID eq %d\" 2>nul | find \"%d\" >nul\r\n", pid, pid)
	b.WriteString("if not errorlevel 1 (\r\n  ping -n 1 127.0.0.1 >nul\r\n  goto wait\r\n)\r\n")
	fmt.Fprintf(&b, "del /F /Q \"%s\" >nul 2>nul\r\n", oldExe)
	line := fmt.Sprintf("start \"\" \"%s\"", newExe)
	for _, arg := range args {
		line += " " + batchQuote(arg)
	}
	b.WriteString(line + "\r\n")
	b.WriteString("del \"%~f0\" >nul 2>nul\r\n")

	script := filepath.Join(os.TempDir(), "muguangxia-relaunch-"+strconv.Itoa(pid)+".cmd")
	if err := os.WriteFile(script, []byte(b.String()), 0o644); err != nil {
		return err
	}
	cmd := exec.Command("cmd.exe", "/C", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	if err := cmd.Start(); err != nil {
		_ = os.Remove(script)
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

func batchQuote(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

// migrateBrandData 负责数据目录和 WebView2 登录数据的改名迁移；已经用上
// 新目录、或便携版会由 bootstrapInstall 接到 resources 时自动跳过。
func migrateBrandData() {
	exe, err := os.Executable()
	if err == nil {
		exe = filepath.Clean(exe)
		dir := filepath.Dir(exe)
		// 已经是新版文件名启动时，同目录若残留旧版 Zhangping.exe，说明是
		// 手动复制新版过来的；顺手清掉旧文件，免得桌面上还留个旧入口。
		if strings.EqualFold(filepath.Base(exe), brandExeName) {
			_ = os.Remove(filepath.Join(dir, legacyExeName))
		}
	}
	migrateWebViewProfile()
	appData := os.Getenv("APPDATA")
	if appData == "" {
		return
	}
	if err == nil {
		res := filepath.Join(filepath.Dir(exe), "resources")
		if isPortableResources(res) {
			// 便携版的用户数据在程序目录的 resources 里，由 bootstrapInstall
			// 把新名字的数据目录联接到它，不需要搬旧目录。
			return
		}
	}
	migrateUserDataDirAt(appData)
}

// migrateUserDataDirAt 把旧的 %APPDATA%\zhangping、掌屏、小幕 等数据目录搬到
// %APPDATA%\幕光匣；返回是否发生了迁移。
func migrateUserDataDirAt(appData string) bool {
	newDir := filepath.Join(appData, brandFolderName)
	if dirHasBrandData(newDir) {
		return false
	}
	var legacy string
	for _, name := range legacyBrandDirs {
		if p := filepath.Join(appData, name); dirHasBrandData(p) {
			legacy = p
			break
		}
	}
	if legacy == "" {
		return false
	}
	if !clearEmptyOrLink(newDir) {
		return false
	}
	if err := os.Rename(legacy, newDir); err != nil {
		if err := os.MkdirAll(newDir, 0o755); err != nil {
			return false
		}
		if err := copyTree(legacy, newDir); err != nil {
			_ = os.RemoveAll(newDir)
			return false
		}
	}
	rewriteSourcePaths(newDir)
	return true
}

// migrateWebViewProfile 把旧产品名下的 WebView2 登录态（Cookies、Local
// Storage 等）迁移到 %LOCALAPPDATA%\幕光匣\WebView2，网站登录不用重登。
func migrateWebViewProfile() string {
	local := os.Getenv("LOCALAPPDATA")
	if local == "" {
		return ""
	}
	return migrateWebViewProfileAt(local)
}

func migrateWebViewProfileAt(localAppData string) string {
	newWV := filepath.Join(localAppData, brandFolderName, "WebView2")
	if dirHasEntries(newWV) {
		return ""
	}
	for _, name := range legacyBrandDirs {
		oldWV := filepath.Join(localAppData, name, "WebView2")
		if !dirHasEntries(oldWV) {
			continue
		}
		if !clearEmptyOrLink(newWV) {
			return ""
		}
		if err := os.MkdirAll(filepath.Dir(newWV), 0o755); err != nil {
			return ""
		}
		if err := os.Rename(oldWV, newWV); err != nil {
			if err := copyTree(oldWV, newWV); err != nil {
				_ = os.RemoveAll(newWV)
				return ""
			}
		}
		return newWV
	}
	return ""
}

func dirHasBrandData(dir string) bool {
	for _, name := range []string{"source.json", "channels.m3u", "preferences.json", "web-sites.json"} {
		if fi, err := os.Stat(filepath.Join(dir, name)); err == nil && !fi.IsDir() {
			return true
		}
	}
	return false
}

func dirHasEntries(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

// clearEmptyOrLink 在 newDir 不存在、是空目录或是链接时清掉它，返回是否可以
// 把旧目录搬过来；非空实体目录返回 false，避免覆盖用户已有的新数据。
func clearEmptyOrLink(path string) bool {
	fi, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return true
	}
	if err != nil {
		return false
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		if err := os.Remove(path); err != nil {
			_ = exec.Command("cmd", "/c", "rmdir", path).Run()
		}
		_, err = os.Lstat(path)
		return os.IsNotExist(err)
	}
	if fi.IsDir() {
		entries, err := os.ReadDir(path)
		if err == nil && len(entries) == 0 {
			return os.Remove(path) == nil
		}
	}
	return false
}