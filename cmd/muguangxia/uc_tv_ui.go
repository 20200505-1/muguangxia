package main

import (
	"context"
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"
	"zhangping/internal/pan"
)

func (a *app) openUCTVAuthorization() {
	if !a.panUI.creds.Has(pan.ProviderUC) {
		a.setNotice("请先登录 UC 网盘，再扫码授权 TV 播放")
		return
	}
	a.panUI.ucTVOpen = true
	a.startUCTVQR(a.panUI.ucTVGen + 1)
}

func (a *app) closeUCTVAuthorization() {
	a.panUI.ucTVGen++
	if a.panUI.ucTVCancel != nil {
		a.panUI.ucTVCancel()
		a.panUI.ucTVCancel = nil
	}
	a.panUI.ucTVOpen = false
	a.panUI.ucTVBusy = false
	a.panUI.ucTVErr = ""
	a.panUI.ucTVQR = nil
	a.panUI.ucTVDevice = ""
	a.panUI.ucTVQueryToken = ""
	a.panUI.ucTVExpiresAt = time.Time{}
}

func (a *app) startUCTVQR(gen int) {
	if a.panUI.ucTVCancel != nil {
		a.panUI.ucTVCancel()
		a.panUI.ucTVCancel = nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	a.panUI.ucTVGen = gen
	a.panUI.ucTVCancel = cancel
	a.panUI.ucTVBusy = true
	a.panUI.ucTVErr = ""
	a.panUI.ucTVQR = nil
	a.panUI.ucTVDevice = ""
	a.panUI.ucTVQueryToken = ""
	a.panUI.ucTVExpiresAt = time.Time{}
	go a.watchUCTVQR(ctx, gen, a.panUI.creds)
}

func (a *app) postPanUI(fn func()) {
	if a.dispatch != nil {
		a.dispatch(fn)
		return
	}
	fn()
}

func (a *app) watchUCTVQR(ctx context.Context, gen int, creds pan.Credentials) {
	qr, err := pan.BeginUCTVAuthorization(ctx, creds)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		a.postPanUI(func() {
			if a.panUI.ucTVGen != gen {
				return
			}
			a.panUI.ucTVBusy = false
			a.panUI.ucTVErr = "获取二维码失败：" + err.Error()
		})
		return
	}
	a.postPanUI(func() {
		if a.panUI.ucTVGen != gen {
			return
		}
		src, decodeErr := ui.DecodeBitmap(qr.Image)
		if decodeErr != nil {
			a.panUI.ucTVBusy = false
			a.panUI.ucTVErr = "二维码图片解析失败，请重新获取"
			return
		}
		a.panUI.ucTVQR = src
		a.panUI.ucTVDevice = qr.DeviceID
		a.panUI.ucTVQueryToken = qr.QueryToken
		a.panUI.ucTVExpiresAt = qr.ExpiresAt
		a.panUI.ucTVErr = ""
	})

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		if time.Now().After(qr.ExpiresAt) {
			a.postPanUI(func() {
				if a.panUI.ucTVGen != gen {
					return
				}
				a.panUI.ucTVBusy = false
				a.panUI.ucTVErr = "二维码已超时，请重新获取二维码"
			})
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		updated, done, err := pan.PollUCTVAuthorization(ctx, creds, qr.DeviceID, qr.QueryToken)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.postPanUI(func() {
				if a.panUI.ucTVGen != gen {
					return
				}
				a.panUI.ucTVBusy = false
				a.panUI.ucTVErr = err.Error()
			})
			return
		}
		if !done {
			continue
		}
		a.postPanUI(func() {
			if a.panUI.ucTVGen != gen {
				return
			}
			a.panUI.creds.UCTVDeviceID = updated.UCTVDeviceID
			a.panUI.creds.UCTVAccessToken = updated.UCTVAccessToken
			a.panUI.creds.UCTVRefreshToken = updated.UCTVRefreshToken
			a.panUI.creds.UCTVExpiresAt = updated.UCTVExpiresAt
			if err := a.persistPanCredentials(); err != nil {
				a.panUI.ucTVBusy = false
				a.panUI.ucTVErr = "保存 UC TV 授权失败：" + err.Error()
				return
			}
			a.closeUCTVAuthorization()
			a.setNotice("UC TV 已授权，播放 UC 视频将自动选择最高可用画质")
		})
		return
	}
}

func (a *app) ucTVDialog(c *ui.Context) {
	if !a.panUI.ucTVOpen && a.panUI.ucTVCancel != nil {
		a.closeUCTVAuthorization()
	}
	keyedDialog(c, "dlg-uc-tv", &a.panUI.ucTVOpen, func(backdrop, panel ui.Element) {
		pal := paletteFor(c)
		backdrop.Background(pal.dialogScrim).Transition(transDialogScrim)
		panel.Width(440).MaxWidth(440).Padding(26).Gap(14).Radius(26).TextColor(pal.text)
		applyPane(panel, pal, pal.dialogMat)
		applyDialogPanelPose(c, panel)
		ui.Text(c, "UC TV 播放授权").FontSize(dialogTitleFontSize).Bold()
		dialogLead(c, "使用 UC 网盘 App 扫描二维码并确认授权。授权后播放 UC 网盘视频会通过 TV 通道自动选择最高可用画质（最高 4K），原画流由签名地址自行鉴权，不会把网页 Cookie 发给 CDN。")
		ui.Row(c).FillWidth().Justify(ui.Center).Children(func() {
			qrCard := ui.Row(c).Key("uc-tv-qr").Size(236, 236).Radius(18).AlignItems(ui.Center).Justify(ui.Center)
			applyInnerSurface(qrCard, pal, 18).Children(func() {
				switch {
				case a.panUI.ucTVQR != nil:
					ui.Image(c, a.panUI.ucTVQR).Size(212, 212).Fit(ui.Contain).Background(ui.RGBA(255, 255, 255, 1)).Radius(10).Padding(4)
				case a.panUI.ucTVBusy:
					ui.Text(c, "正在获取二维码…").FontSize(13).TextColor(pal.textMuted)
				default:
					ui.Text(c, "二维码暂不可用").FontSize(13).TextColor(pal.textMuted)
				}
			})
		})
		if a.panUI.ucTVErr != "" {
			ui.Text(c, a.panUI.ucTVErr).FontSize(12.5).LineHeight(1.5).TextColor(pal.warning)
		} else if a.panUI.ucTVQR != nil {
			remaining := int(time.Until(a.panUI.ucTVExpiresAt).Seconds())
			if remaining < 0 {
				remaining = 0
			}
			ui.Text(c, fmt.Sprintf("等待扫码确认 · 二维码约 %d 秒后过期", remaining)).FontSize(12.5).TextColor(pal.textMuted)
		}
		ui.Text(c, "提示：UC 网页登录与 TV 播放授权是两套独立权限，扫码只授予本机播放，不会修改你的网盘文件；授权令牌仅保存在本机，不上传服务器。").FontSize(11.5).LineHeight(1.5).TextColor(pal.textFaint)
		ui.Row(c).FillWidth().Gap(8).Justify(ui.End).Children(func() {
			if glassButton(c, "重新获取二维码").Clicked() {
				a.startUCTVQR(a.panUI.ucTVGen + 1)
			}
			if primaryButton(c, "关闭").Clicked() {
				a.closeUCTVAuthorization()
			}
		})
	})
}
