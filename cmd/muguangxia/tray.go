package main

import (
	_ "embed"
	"path/filepath"
	"runtime"

	"github.com/egoist/mygo"
)

// 托盘图标用 32×32 的 PNG，任务栏通知区缩到 16/20 像素时也保持清楚；
// 与窗口图标 icon.png 同源，只做了一份小尺寸，不在启动时缩放 256px 大图。
//
//go:embed tray.png
var trayIconPNG []byte

// trayStartNotificationID 是「启动后直接收进托盘」给用户的那条提示。
// 点它和点托盘图标一样把主界面叫回来。
const trayStartNotificationID = "tray:started"

// shouldHideMainWindowOnClose 决定点关闭时是藏进托盘还是真正退出。
// macOS 保持原来的「关窗不退出」；Windows/Linux 只有用户没关掉
// 「关闭窗口时最小化到托盘」且托盘图标确实创建成功时才藏，否则关掉托盘
// 图标又拦住窗口会让用户再也打不开软件。
func shouldHideMainWindowOnClose(goos string, quitting, closeToTray, trayReady bool) bool {
	if quitting {
		return false
	}
	if goos == "darwin" {
		return true
	}
	return closeToTray && trayReady
}

func (a *app) shouldHideMainWindowOnClose() bool {
	return shouldHideMainWindowOnClose(runtime.GOOS, a.quitting, !a.preferences.CloseToTrayOff, a.tray != nil)
}

// startupStartMinimized 在建窗口之前读一次 preferences.json 里的
// 「启动时最小化到托盘」。只有这一项必须赶在 NewWindow 前知道，其余偏好
// 仍等首帧出来后再灌，避免为了一个开关把整个启动流程拉长。
func startupStartMinimized() bool {
	sourcePath, err := savedSourcePath()
	if err != nil {
		return false
	}
	prefs, err := readPlayerPreferences(filepath.Join(filepath.Dir(sourcePath), "preferences.json"))
	if err != nil {
		return false
	}
	return prefs.StartMinimized
}

// setAutoStart 写系统登录启动项；测试里可以换成替身，真进程在 main()
// 里接到 mygo.App.SetOpenAtLogin。
func (a *app) setAutoStart(enabled bool) error {
	if a.setOpenAtLogin == nil {
		return nil
	}
	return a.setOpenAtLogin(enabled)
}

// syncAutoStartEntry 在偏好加载后把开机自启的启动项重写成当前 exe 路径。
// 版本更新曾把程序名从 Zhangping.exe 改成 幕光匣.exe，用户又可能挪过
// 便携文件夹；不重写的话注册表里还指着旧路径，下次登录就起不来了。
func (a *app) syncAutoStartEntry() {
	if !a.persist || !a.preferences.AutoStart {
		return
	}
	_ = a.setAutoStart(true)
}

// createTray 在应用就绪后往通知区放一枚托盘图标。单击把主界面叫回来，
// 右键弹菜单（检查更新 / 重启 / 退出）；菜单每次右键时现搭，窗口显示
// 状态变了文字也跟着变。
func (a *app) createTray() {
	tray, err := mygo.NewTray(mygo.TrayOptions{
		ID:      "muguangxia.tray",
		Icon:    trayIconPNG,
		ToolTip: "幕光匣",
	})
	if err != nil {
		a.trayErr = err.Error()
		return
	}
	a.tray = tray
	tray.OnClick(func() { a.showMainWindow() })
	tray.OnRightClick(func() {
		// MyGo 的约定：没有常驻菜单时，在 OnRightClick 里临时 SetMenu、
		// 弹出，返回前清掉，单击才会继续走 OnClick。
		tray.SetMenu(a.trayMenu())
		tray.PopUpMenu()
		tray.SetMenu(nil)
	})
}

func (a *app) trayMenu() *mygo.Menu {
	label := "显示主界面"
	if a.window != nil && a.windowReady && a.window.IsVisible() && !a.window.IsMinimized() {
		label = "隐藏到托盘"
	}
	return mygo.NewMenu([]*mygo.MenuItem{
		{Label: label, Click: func(*mygo.MenuItem, *mygo.Window) { a.toggleMainWindow() }},
		mygo.Separator(),
		{Label: "检查更新", Click: func(*mygo.MenuItem, *mygo.Window) { a.trayCheckUpdates() }},
		{Label: "重启应用", Click: func(*mygo.MenuItem, *mygo.Window) { a.restartApp() }},
		mygo.Separator(),
		{Label: "退出幕光匣", Click: func(*mygo.MenuItem, *mygo.Window) { mygo.App.Quit() }},
	})
}

func (a *app) toggleMainWindow() {
	if a.window == nil || !a.windowReady {
		return
	}
	if a.window.IsVisible() && !a.window.IsMinimized() {
		a.hideMainWindow()
		return
	}
	a.showMainWindow()
}

// hideMainWindow 把主窗口收进托盘：和 macOS 关窗一致，先暂停播放并记进度，
// 互传、下载、手机遥控这些后台服务不动。
func (a *app) hideMainWindow() {
	if w := a.window; w != nil && a.windowReady {
		w.Update(func() {
			if a.closed {
				return
			}
			a.pauseForWindowHide()
			w.Hide()
		})
	}
}

// trayCheckUpdates 把主界面叫到前台并停在设置页的检查更新卡片上，再开始检查，
// 用户在后台点托盘的「检查更新」也看得到进度和结果。
func (a *app) trayCheckUpdates() {
	a.showMainWindow()
	a.deferUntilReady(func() {
		a.switchTab(routeSettings)
		a.startUpdateCheck()
	})
}

// restartApp 对应托盘菜单的重启：有已经下好校验完的更新就顺手装上再重启，
// 否则只重开当前程序。两者都走正常退出清理，不会丢观看进度和窗口位置。
func (a *app) restartApp() {
	if a.update.ready && a.update.script != "" && !a.update.applying {
		a.applyUpdateAndRestart()
		return
	}
	mygo.App.Relaunch()
}
