package main

import (
	"github.com/skip2/go-qrcode"

	"github.com/egoist/mygo/ui"
)

// remoteQRBitmap 把手机遥控地址编成二维码图片：深色界面里给它留白边，
// 手机相机扫得动。生成失败就返回错误，卡片上退回「复制地址」那条路。
func remoteQRBitmap(addr string) (ui.ImageSource, error) {
	code, err := qrcode.New(addr, qrcode.Medium)
	if err != nil {
		return nil, err
	}
	code.DisableBorder = false
	png, err := code.PNG(360)
	if err != nil {
		return nil, err
	}
	return ui.DecodeBitmap(png)
}