package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

// 窗口位置和大小自己存一份。mygo 的 StateKey 会在创建窗口时把位置写回选项，
// 但它写的是打包进 resources 的那份状态（每次重新构建又被覆盖成老位置），
// 实测关窗也不稳定落盘，所以这里退出时把当前矩形写进用户数据目录的
// window.json，下次启动直接当窗口选项用：位置回到上次那个地方，大小也照旧。
const windowRectFile = "window.json"

// windowRectSaveDelay 是移动/缩放停下来多久后落盘。拖动过程中窗口每秒能报
// 几十次位置，攒一下再写，磁盘不当碎纸机。
const windowRectSaveDelay = 900 * time.Millisecond

// savedWindowRect 是 window.json 的内容。Maximized 记的是上次退出时是否
// 最大化，恢复时先按普通矩形摆好再最大化。
type savedWindowRect struct {
	X         int  `json:"x"`
	Y         int  `json:"y"`
	Width     int  `json:"width"`
	Height    int  `json:"height"`
	Maximized bool `json:"maximized,omitempty"`
}

func (r savedWindowRect) usable() bool {
	return r.Width >= 640 && r.Height >= 420
}

func (a *app) windowRectPath() (string, error) {
	dir := a.userDataDir()
	if dir == "" {
		return "", errors.New("no user data dir")
	}
	return filepath.Join(dir, windowRectFile), nil
}

// readSavedWindowRect 读窗口矩形，窗口小到不可能或文件损坏都当成没有。
func readSavedWindowRect(path string) (savedWindowRect, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return savedWindowRect{}, false
		}
		return savedWindowRect{}, false
	}
	var saved savedWindowRect
	if err := json.Unmarshal(data, &saved); err != nil || !saved.usable() {
		return savedWindowRect{}, false
	}
	return saved, true
}

func writeSavedWindowRect(path string, saved savedWindowRect) error {
	if !saved.usable() {
		return errors.New("window rect too small")
	}
	data, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// restoreWindowRect 给出上次退出的矩形，并夹进它所在的显示器工作区：
// 换过分辨率、拔掉副屏之后，窗口不会跑到看不见的地方。
func (a *app) restoreWindowRect() (mygo.Rectangle, bool, bool) {
	path, err := a.windowRectPath()
	if err != nil {
		return mygo.Rectangle{}, false, false
	}
	saved, ok := readSavedWindowRect(path)
	if !ok {
		return mygo.Rectangle{}, false, false
	}
	bounds := mygo.Rectangle{X: saved.X, Y: saved.Y, Width: saved.Width, Height: saved.Height}
	work := mygo.Screen.DisplayMatching(bounds).WorkArea
	return windowBoundsInWorkArea(bounds, work), saved.Maximized, true
}

// currentWindowRect 取窗口现在的矩形。最大化/最小化时窗口边界不是用户挑的
// 那块地方，所以只翻标记、保留上一次的普通矩形。
func (a *app) currentWindowRect() (savedWindowRect, bool) {
	if a.window == nil || !a.windowReady {
		return savedWindowRect{}, false
	}
	path, err := a.windowRectPath()
	var prev savedWindowRect
	if err == nil {
		prev, _ = readSavedWindowRect(path)
	}
	if a.window.IsMinimized() {
		return savedWindowRect{}, false
	}
	if a.window.IsMaximized() {
		prev.Maximized = true
		return prev, prev.usable()
	}
	bounds := a.window.Bounds()
	next := savedWindowRect{X: bounds.X, Y: bounds.Y, Width: bounds.Width, Height: bounds.Height}
	if !next.usable() {
		return savedWindowRect{}, false
	}
	return next, true
}

// noteWindowRect 在移动/缩放后调用：攒 windowRectSaveDelay 再写盘，
// 期间又动过就重新计时，只有最后一次停住的位置会被记下。
func (a *app) noteWindowRect() {
	rect, ok := a.currentWindowRect()
	if !ok {
		return
	}
	a.rectSave.mu.Lock()
	a.rectSave.next = rect
	a.rectSave.has = true
	a.rectSave.seq++
	seq := a.rectSave.seq
	if a.rectSave.timer != nil {
		a.rectSave.timer.Stop()
	}
	a.rectSave.timer = time.AfterFunc(windowRectSaveDelay, func() { a.flushWindowRect(seq) })
	a.rectSave.mu.Unlock()
}

func (a *app) flushWindowRect(seq int) {
	a.rectSave.mu.Lock()
	if !a.rectSave.has || a.rectSave.seq != seq {
		a.rectSave.mu.Unlock()
		return
	}
	rect := a.rectSave.next
	a.rectSave.has = false
	a.rectSave.mu.Unlock()

	path, err := a.windowRectPath()
	if err != nil {
		return
	}
	_ = writeSavedWindowRect(path, rect)
}

// saveWindowRect 立即落盘，退出时用：拖完窗口马上关程序也不会丢位置。
func (a *app) saveWindowRect() {
	a.rectSave.mu.Lock()
	if a.rectSave.timer != nil {
		a.rectSave.timer.Stop()
	}
	a.rectSave.has = false
	a.rectSave.seq++
	a.rectSave.mu.Unlock()

	rect, ok := a.currentWindowRect()
	if !ok {
		return
	}
	path, err := a.windowRectPath()
	if err != nil {
		return
	}
	_ = writeSavedWindowRect(path, rect)
}

// windowRectSaver 是移动/缩放的攒批状态，主线程只改字段，写盘在定时器里做。
type windowRectSaver struct {
	mu    sync.Mutex
	next  savedWindowRect
	has   bool
	seq   int
	timer *time.Timer
}