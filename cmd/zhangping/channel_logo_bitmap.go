package main

import (
	"image"
	_ "image/gif"
	_ "image/png"
	"os"
	"path/filepath"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// 台标图预置在数据目录的 tv 子目录里（构建时随 resources 一起发），
// 文件名见 channel_logos_table.go。这里按需解码并缓存成位图，
// 读不到就交给网络图源，再不行回退文字缩写。
var (
	channelLogoBitmapMu sync.Mutex
	channelLogoBitmaps  = map[string]*ui.Bitmap{}
)

func channelLogoFilePath(file string) string {
	if file == "" {
		return ""
	}
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "tv", file+".png")
}

func (a *app) channelLogoBitmap(file string) *ui.Bitmap {
	path := channelLogoFilePath(file)
	if path == "" {
		return nil
	}
	channelLogoBitmapMu.Lock()
	defer channelLogoBitmapMu.Unlock()
	if bmp, ok := channelLogoBitmaps[path]; ok {
		return bmp
	}
	f, err := os.Open(path)
	if err != nil {
		channelLogoBitmaps[path] = nil
		return nil
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		channelLogoBitmaps[path] = nil
		return nil
	}
	bmp := ui.NewBitmap(img)
	channelLogoBitmaps[path] = bmp
	return bmp
}
