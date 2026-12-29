package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/egoist/mygo"
)

// 本地替换程序：用户从 GitHub / 群文件下载了新版 幕光匣.exe 后，旧版还在托盘
// 运行时直接往安装目录复制会被 Windows 以「文件正在使用」拦住。这里提供一条
// 软件内的安全通道：选中新版 exe → 复制到临时目录 → 启动覆盖脚本 → 当前进程
// 正常退出 → 脚本等进程退出后覆盖 幕光匣.exe 并重启。用户数据不在覆盖范围内。

// pickReplacementExecutable 选择新版 exe；测试里可替换成固定路径。
var pickReplacementExecutable = func(parent *mygo.Window) (string, error) {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: parent,
		Title:  "选择新版幕光匣程序",
		Filters: []mygo.FileFilter{{
			Name:       "幕光匣主程序 (*.exe)",
			Extensions: []string{"exe"},
		}},
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	return paths[0], nil
}

// chooseReplacementProgram 是设置页「选择新版程序」按钮的入口：异步弹系统文件
// 选择框，选完后回到 UI 线程应用替换，避免阻塞界面。
func (a *app) chooseReplacementProgram() {
	if a.closed || a.fileDialogOpen || a.update.busy || a.update.applying {
		return
	}
	a.fileDialogOpen = true
	win := a.window
	dispatch := a.dispatch
	run := func() {
		path, err := pickReplacementExecutable(win)
		apply := func() {
			a.fileDialogOpen = false
			if a.closed {
				return
			}
			if err != nil {
				a.update.err = "选择新版程序失败：" + err.Error()
				a.update.status = ""
				return
			}
			if strings.TrimSpace(path) == "" {
				return
			}
			if err := a.applyLocalUpdateFile(path); err != nil {
				a.update.err = err.Error()
				a.update.status = ""
			}
		}
		if dispatch == nil {
			apply()
		} else {
			dispatch(apply)
		}
	}
	if dispatch == nil {
		run()
	} else {
		go run()
	}
}

// applyLocalUpdateFile 校验并启动本地替换脚本，随后退出当前进程让脚本覆盖并
// 重启。任何失败都返回给设置页显示，不会让用户停留在无提示的退出状态。
func (a *app) applyLocalUpdateFile(path string) error {
	if a.update.applying {
		return errors.New("正在替换程序，请稍候")
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("定位当前程序失败：%w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		exe = resolved
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return fmt.Errorf("定位当前程序失败：%w", err)
	}
	version, err := validateReplacementProgram(path)
	if err != nil {
		return err
	}
	script, tmpDir, err := prepareLocalUpdateScript(path, exe, os.Getpid())
	if err != nil {
		return err
	}
	if err := startApplyScript(script, true); err != nil {
		_ = os.RemoveAll(tmpDir)
		return fmt.Errorf("启动替换程序失败：%w", err)
	}
	a.update.applying = true
	a.update.err = ""
	if version != "" && version != "未知版本" {
		a.update.status = "正在退出、替换为 " + version + " 并重启…"
	} else {
		a.update.status = "正在退出、替换程序并重启…"
	}
	// 这次关窗不是收进托盘，而是让覆盖脚本拿到 exe 的写权限。
	a.quitting = true
	if a.window != nil {
		a.window.Close()
	} else {
		mygo.App.Quit()
	}
	return nil
}

// prepareLocalUpdateScript 校验用户选中的文件、复制到独立临时目录，并生成
// 等待当前进程（pid）退出再覆盖「幕光匣.exe」并重启的批处理脚本。返回脚本
// 路径、临时目录（失败/启动脚本失败时调用方负责清理）。不执行覆盖。
func prepareLocalUpdateScript(srcExe, currentExe string, pid int) (script string, tmpDir string, err error) {
	srcExe = strings.TrimSpace(srcExe)
	if srcExe == "" {
		return "", "", errors.New("没有选择新版程序文件")
	}
	if !strings.EqualFold(filepath.Ext(srcExe), ".exe") {
		return "", "", errors.New("请选择幕光匣主程序 幕光匣.exe（不是安装包或压缩包）")
	}
	srcInfo, err := os.Stat(srcExe)
	if err != nil {
		return "", "", fmt.Errorf("读取所选文件失败：%w", err)
	}
	if srcInfo.IsDir() {
		return "", "", errors.New("请选择幕光匣主程序 幕光匣.exe，而不是文件夹")
	}
	if curInfo, err := os.Stat(currentExe); err == nil && os.SameFile(srcInfo, curInfo) {
		return "", "", errors.New("所选文件就是当前正在运行的程序，请选择刚下载的新版 幕光匣.exe")
	}
	if sameLocalPath(srcExe, currentExe) {
		return "", "", errors.New("所选文件就是当前正在运行的程序，请选择刚下载的新版 幕光匣.exe")
	}
	if srcInfo.Size() < 1<<20 {
		return "", "", errors.New("所选文件太小，不是有效的幕光匣主程序")
	}
	f, err := os.Open(srcExe)
	if err != nil {
		return "", "", fmt.Errorf("读取所选文件失败：%w", err)
	}
	header := make([]byte, 2)
	_, readErr := io.ReadFull(f, header)
	_ = f.Close()
	if readErr != nil || string(header) != "MZ" {
		return "", "", errors.New("所选文件不是有效的 Windows 程序（.exe）")
	}

	tmpDir = filepath.Join(os.TempDir(), fmt.Sprintf("muguangxia-local-update-%d", pid))
	_ = os.RemoveAll(tmpDir)
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return "", "", fmt.Errorf("创建临时更新目录失败：%w", err)
	}
	dst := filepath.Join(tmpDir, "幕光匣.exe")
	if err := copyLocalUpdateFile(srcExe, dst); err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", "", fmt.Errorf("暂存新版程序失败：%w", err)
	}
	script, err = writeApplyScript(tmpDir, pid, currentExe, []string{"幕光匣.exe"})
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", "", fmt.Errorf("生成替换脚本失败：%w", err)
	}
	return script, tmpDir, nil
}

func copyLocalUpdateFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// sameLocalPath 比较两个 exe 路径是否指向同一个文件；Windows 下大小写不敏感。
func sameLocalPath(a, b string) bool {
	aa, err := filepath.Abs(a)
	if err != nil {
		aa = filepath.Clean(a)
	}
	bb, err := filepath.Abs(b)
	if err != nil {
		bb = filepath.Clean(b)
	}
	if ra, err := filepath.EvalSymlinks(aa); err == nil && ra != "" {
		aa = ra
	}
	if rb, err := filepath.EvalSymlinks(bb); err == nil && rb != "" {
		bb = rb
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
	}
	return filepath.Clean(aa) == filepath.Clean(bb)
}
