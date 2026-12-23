package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 下载盘的体检：没下完的 .part 停了多久、盘上还剩多少。
// 定时清理不碰正在下的东西，只看「停了很久」的那批——磁力边下边播的缓存
// 动辄几十 GB，放一个月没人管就是把硬盘当仓库。
const (
	staleDownloadAge = 7 * 24 * time.Hour
	lowDiskBytes     = 5 << 30
)

type downloadHygiene struct {
	StaleFiles int
	StaleBytes int64
	FreeBytes  int64
	FreeOK     bool
}

// scanDownloadHygiene 在 root 里找超过 staleDownloadAge 没动过的下载残片。
// 走文件系统，只在启动时调用一次，别挂在每帧的界面上。
func scanDownloadHygiene(root string, now time.Time, freeBytes int64, freeOK bool) downloadHygiene {
	h := downloadHygiene{FreeBytes: freeBytes, FreeOK: freeOK}
	if root == "" {
		return h
	}
	cutoff := now.Add(-staleDownloadAge)
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			// 未完成的 HLS 分片目录也是缓存，但里面的文件单独计数会更乱，
			// 交给目录自身的修改时间判断。
			name := d.Name()
			if strings.HasSuffix(name, ".parts") {
				if info, err := d.Info(); err == nil && info.ModTime().Before(cutoff) {
					h.StaleFiles++
					h.StaleBytes += dirSize(path)
					return fs.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".part") {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			return nil
		}
		h.StaleFiles++
		h.StaleBytes += info.Size()
		return nil
	})
	return h
}

// cleanStaleDownloads 删掉超过一周没动过的残片，返回删掉的文件数和字节数。
func cleanStaleDownloads(root string, now time.Time) (int, int64) {
	if root == "" {
		return 0, 0
	}
	cutoff := now.Add(-staleDownloadAge)
	var files int
	var bytes int64
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if strings.HasSuffix(d.Name(), ".parts") {
				info, err := d.Info()
				if err == nil && info.ModTime().Before(cutoff) {
					size := dirSize(path)
					if os.RemoveAll(path) == nil {
						files++
						bytes += size
					}
					return fs.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(d.Name()), ".part") {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.ModTime().Before(cutoff) {
			return nil
		}
		size := info.Size()
		if os.Remove(path) == nil {
			files++
			bytes += size
		}
		return nil
	})
	return files, bytes
}

// downloadHygieneHint 在启动时给一条提示：盘快满了，或者有一堆停了很久的残片。
// 两种情况都只提示、不自动动手，清理动作要用户点。
func (a *app) downloadHygieneHint() {
	free, ok := diskFreeBytes(downloadRoot)
	h := scanDownloadHygiene(downloadRoot, time.Now(), free, ok)
	switch {
	case h.FreeOK && h.FreeBytes < lowDiskBytes:
		a.setUndoNotice(fmt.Sprintf("下载盘只剩 %s 了，清一下缓存腾地方", humanBytes(h.FreeBytes)), "清理缓存", func() {
			freed := a.clearCachesNow()
			a.setNotice("已释放 " + humanBytes(freed))
		})
	case h.StaleFiles > 0:
		a.setUndoNotice(fmt.Sprintf("有 %d 个没下完的缓存停了超过一周，占 %s", h.StaleFiles, humanBytes(h.StaleBytes)), "清理", func() {
			files, bytes := cleanStaleDownloads(downloadRoot, time.Now())
			if files == 0 {
				a.setNotice("没有可清理的残片")
				return
			}
			a.setNotice(fmt.Sprintf("清掉了 %d 个残片，释放 %s", files, humanBytes(bytes)))
		})
	}
}