package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"zhangping/internal/pan"
)

// 下载页右侧的网盘登录面板，以及「手动提交」弹窗。
//
// 登录方式对齐常用下载助手的习惯：优先官方网页登录，也允许把浏览器里已经
// 登录的 Cookie / refresh_token / 登录令牌 JSON 粘贴进来，在本机校验通过后
// 保存。任何凭证都只写入本机 pan_credentials.json，不上传、不经过外部程序。

// downloadPanLoginPanel 是下载页右侧的网盘登录卡：把当前原生支持的网盘
// 全部列出来，每个网盘都能直接「网页登录」或「手动提交」本机校验。
func (a *app) downloadPanLoginPanel(c *ui.Context, p appPalette, stacked bool) {
	card := ui.Column(c).Key("download-pan-login")
	if stacked {
		card = card.Grow(1).MinWidth(330).MaxWidth(430)
	} else {
		card = card.Width(332).Shrink(0)
	}
	card = card.Padding(16, 18).Gap(10).Radius(16)
	applyPane(card, p, p.surfaceMat)
	creds := a.panUI.creds
	card.Children(func() {
		ui.Row(c).FillWidth().Wrap().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "网盘登录").FontSize(14).Bold()
			ui.Text(c, "仅本机保存").FontSize(11).TextColor(p.accentText).Padding(3, 7).Radius(8).Background(p.accentSoft)
		})
		ui.Text(c, "登录后可解析对应网盘分享、原画播放与下载；支持官方网页登录，也可手动提交 Cookie / Token。").FontSize(12).TextColor(p.textMuted)
		ui.Column(c).FillWidth().Gap(7).Children(func() {
			for _, provider := range panAccountProviders {
				signedIn := creds.Has(provider)
				row := ui.Row(c).Key("pan-login-row-"+string(provider)).FillWidth().Padding(8, 9).Gap(8).AlignItems(ui.Center)
				applyInnerSurface(row, p, 10).Children(func() {
					dotColor := p.textFaint
					statusColor := p.textFaint
					if signedIn {
						dotColor = p.success
						statusColor = p.textMuted
					}
					ui.Box(c).Size(7, 7).Radius(4).Background(dotColor).Shrink(0).PassThrough()
					ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
						ui.Text(c, provider.Label()).FontSize(12.5).Bold().SingleLine()
						status := "未登录"
						if signedIn {
							if masked := strings.TrimSpace(creds.Masked(provider)); masked != "" {
								status = masked
							} else {
								status = "已登录"
							}
						}
						ui.Text(c, status).FontSize(11).TextColor(statusColor).SingleLine().ContentTransition(ctReplace)
					})
					if signedIn {
						relogin := glassButton(c, "重登").Padding(3, 8).FontSize(11)
						relogin.Tooltip("打开" + provider.Label() + "官方网页重新登录")
						if relogin.Clicked() {
							a.beginPanWebLogin(provider, nil)
						}
						if a.armedDangerButtonCompact(c, "pan-download-logout-"+string(provider), "退出", "确认？") {
							a.logoutPanProvider(provider)
						}
						return
					}
					webLogin := glassButton(c, "网页登录").Padding(3, 8).FontSize(11)
					webLogin.Tooltip("打开" + provider.Label() + "官方网页登录")
					if webLogin.Clicked() {
						a.beginPanWebLogin(provider, nil)
					}
					manual := glassButton(c, "手动提交").Padding(3, 8).FontSize(11)
					manual.Tooltip("粘贴 Cookie / Token，在本机校验并保存")
					if manual.Clicked() {
						a.openPanManualLogin(provider)
					}
				})
			}
		})
		ui.Text(c, "凭证只保存在本机用户目录，不会上传到幕光匣或任何第三方服务器。").FontSize(11).TextColor(p.textFaint).Wrap()
	})
}

func panManualInputLabel(provider pan.Provider) string {
	switch provider {
	case pan.ProviderQuark, pan.ProviderUC, pan.ProviderBaidu, pan.Provider115:
		return "Cookie"
	case pan.ProviderAli:
		return "refresh_token 或 token JSON"
	case pan.ProviderPikPak:
		return "登录令牌 JSON"
	default:
		return "登录信息"
	}
}

func panManualPlaceholder(provider pan.Provider) string {
	switch provider {
	case pan.ProviderQuark:
		return "__pus=...; __puus=..."
	case pan.ProviderUC:
		return "__pus=...; uc_session=... 或 kps=..."
	case pan.ProviderBaidu:
		return "BDUSS=...; STOKEN=..."
	case pan.Provider115:
		return "UID=...; CID=...; SEID=..."
	case pan.ProviderAli:
		return "粘贴 refresh_token，或 localStorage 里的 token JSON"
	case pan.ProviderPikPak:
		return `{"access_token":"...","refresh_token":"...","sub":"..."}`
	default:
		return ""
	}
}

func panManualHint(provider pan.Provider) string {
	switch provider {
	case pan.ProviderQuark:
		return "在浏览器登录 pan.quark.cn 后，从开发者工具复制完整 Cookie，必须同时包含非空的 __pus 和 __puus。"
	case pan.ProviderUC:
		return "登录 drive.uc.cn 后复制完整 Cookie，需包含 __pus、uc_session 或 kps 中的至少一项。"
	case pan.ProviderBaidu:
		return "登录 pan.baidu.com 后复制完整 Cookie，必须同时包含 BDUSS 和 STOKEN；只复制百度首页的 STOKEN 可能无法通过校验。"
	case pan.Provider115:
		return "登录 115.com 后复制完整 Cookie，必须同时包含 UID、CID 和 SEID。"
	case pan.ProviderAli:
		return "可粘贴阿里云盘 refresh_token，或浏览器 localStorage 中 token 字段的 JSON（含 refresh_token，可选 access_token、default_drive_id）。"
	case pan.ProviderPikPak:
		return "粘贴 PikPak 登录令牌 JSON（含 access_token、refresh_token，可选 sub、client_id、expires_at）。令牌只在本机校验与保存。"
	default:
		return ""
	}
}

func (a *app) openPanManualLogin(provider pan.Provider) {
	if !provider.Supported() {
		a.setNotice(provider.Label() + "暂不支持原生登录")
		return
	}
	a.panUI.manualOpen = true
	a.panUI.manualProvider = provider
	a.panUI.manualInput = ""
	a.panUI.manualErr = ""
	a.panUI.manualBusy = false
}

func (a *app) closePanManualLogin() {
	a.panUI.manualOpen = false
	a.panUI.manualErr = ""
	a.panUI.manualBusy = false
	a.panUI.manualInput = ""
}

func (a *app) submitPanManualLogin() {
	if a.panUI.manualBusy {
		return
	}
	provider := a.panUI.manualProvider
	creds, err := parseManualPanCredentials(provider, a.panUI.manualInput)
	if err != nil {
		a.panUI.manualErr = err.Error()
		return
	}
	a.panUI.manualErr = ""
	a.panUI.manualBusy = true
	label := "验证" + provider.Label() + "登录信息"
	a.run(jobPan, label, func(ctx context.Context) (jobResult, error) {
		status, updated, err := pan.CheckCredentials(ctx, provider, creds)
		if err != nil {
			return jobResult{}, err
		}
		if !status.Valid {
			msg := strings.TrimSpace(status.Summary)
			if msg == "" {
				msg = "登录信息无效"
			}
			return jobResult{}, errors.New(msg)
		}
		return jobResult{apply: func() {
			if a.panUI.manualProvider != provider {
				return
			}
			a.closePanManualLogin()
			a.applyAuthorizedCredentials(provider, updated)
		}}, nil
	}, func(err error) {
		if a.panUI.manualProvider == provider {
			a.panUI.manualBusy = false
			msg := err.Error()
			if errors.Is(err, context.DeadlineExceeded) {
				msg = "请求超时，请检查网络后重试"
			} else if errors.Is(err, context.Canceled) {
				msg = "验证已取消"
			}
			a.panUI.manualErr = "验证失败：" + msg
		}
	})
}

func (a *app) panManualDialog(c *ui.Context) {
	if !a.panUI.manualOpen {
		return
	}
	pal := paletteFor(c)
	provider := a.panUI.manualProvider
	keyedDialog(c, "dlg-pan-manual", &a.panUI.manualOpen, func(backdrop, panel ui.Element) {
		backdrop.Background(pal.dialogScrim).Transition(transDialogScrim)
		panel.Width(560).MaxWidth(560).Padding(24).Gap(14).Radius(26).TextColor(pal.text)
		applyPane(panel, pal, pal.dialogMat)
		applyDialogPanelPose(c, panel)
		ui.Text(c, "手动登录"+provider.Label()).FontSize(dialogTitleFontSize).Bold()
		dialogLead(c, "粘贴浏览器或官方客户端里的登录信息。幕光匣只在本机校验并保存，不会上传到幕光匣或任何第三方服务器。")
		ui.Column(c).FillWidth().Gap(6).Children(func() {
			ui.Text(c, panManualInputLabel(provider)).FontSize(12.5).Bold()
			input := ui.TextInput(c.Key("pan-manual-input"), &a.panUI.manualInput).
				Placeholder(panManualPlaceholder(provider)).
				FillWidth().
				Height(44).
				MaxLength(32768).
				Password().
				AutoFocus()
			if input.Submitted() {
				a.submitPanManualLogin()
			}
			ui.Text(c, panManualHint(provider)).FontSize(11.5).TextColor(pal.textFaint).Wrap()
		})
		if a.panUI.manualErr != "" {
			ui.Text(c, a.panUI.manualErr).FontSize(12.5).TextColor(pal.warning).Wrap()
		}
		ui.Row(c).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			if glassButton(c, "取消").Clicked() {
				a.closePanManualLogin()
			}
			ui.Box(c).Grow(1).PassThrough()
			if glassButton(c, "改用网页登录").Clicked() {
				a.closePanManualLogin()
				a.beginPanWebLogin(provider, nil)
			}
			label := "验证并保存"
			if a.panUI.manualBusy {
				label = "验证中…"
			}
			btn := primaryButton(c, label)
			if a.panUI.manualBusy {
				btn = btn.Disabled(true)
			}
			if btn.Clicked() {
				a.submitPanManualLogin()
			}
		})
	})
}

func parseManualPanCredentials(provider pan.Provider, raw string) (pan.Credentials, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return pan.Credentials{}, fmt.Errorf("请先粘贴%s登录信息", provider.Label())
	}
	switch provider {
	case pan.ProviderQuark:
		cookie := normalizeManualCookie(raw)
		if !cookieHasNonEmpty(cookie, "__pus") || !cookieHasNonEmpty(cookie, "__puus") {
			return pan.Credentials{}, errors.New("夸克 Cookie 需同时包含非空的 __pus 和 __puus")
		}
		return pan.Credentials{QuarkCookie: cookie}, nil
	case pan.ProviderUC:
		cookie := normalizeManualCookie(raw)
		if !cookieHasNonEmpty(cookie, "__pus") && !cookieHasNonEmpty(cookie, "uc_session") && !cookieHasNonEmpty(cookie, "kps") {
			return pan.Credentials{}, errors.New("UC Cookie 需包含 __pus、uc_session 或 kps 中的至少一项")
		}
		return pan.Credentials{UCCookie: cookie}, nil
	case pan.ProviderBaidu:
		cookie := normalizeManualCookie(raw)
		if !cookieHasNonEmpty(cookie, "BDUSS") || !cookieHasNonEmpty(cookie, "STOKEN") {
			return pan.Credentials{}, errors.New("百度 Cookie 需同时包含 BDUSS 和 STOKEN（请从 pan.baidu.com 复制）")
		}
		return pan.Credentials{BaiduCookie: cookie}, nil
	case pan.Provider115:
		cookie := normalizeManualCookie(raw)
		for _, name := range []string{"UID", "CID", "SEID"} {
			if !cookieHasNonEmpty(cookie, name) {
				return pan.Credentials{}, fmt.Errorf("115 Cookie 需同时包含 UID、CID 和 SEID（缺少 %s）", name)
			}
		}
		return pan.Credentials{P115Cookie: cookie}, nil
	case pan.ProviderAli:
		if strings.HasPrefix(raw, "{") {
			refresh, access, driveID, ok := parseAlipanLocalStorageToken(raw)
			if !ok {
				return pan.Credentials{}, errors.New("阿里云盘 token JSON 缺少有效的 refresh_token")
			}
			return pan.Credentials{AliToken: refresh, AliAccessToken: access, AliDriveID: driveID}, nil
		}
		token := strings.Trim(strings.TrimSpace(raw), `"'`)
		if len(token) < 16 || strings.ContainsAny(token, " \t\r\n") {
			return pan.Credentials{}, errors.New("请粘贴阿里云盘 refresh_token，或 localStorage 里的 token JSON")
		}
		return pan.Credentials{AliToken: token}, nil
	case pan.ProviderPikPak:
		return parseManualPikPakCredentials(raw)
	default:
		return pan.Credentials{}, fmt.Errorf("暂不支持手动登录%s", provider.Label())
	}
}

func parseManualPikPakCredentials(raw string) (pan.Credentials, error) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "[") {
		creds, ok := parsePikPakLocalStorageCredentials(raw, time.Now())
		if !ok {
			return pan.Credentials{}, errors.New("未在 PikPak 登录数据里找到有效的 access_token 或 refresh_token")
		}
		return creds, nil
	}
	if !strings.HasPrefix(raw, "{") {
		return pan.Credentials{}, errors.New("请粘贴 PikPak 登录令牌 JSON（包含 access_token、refresh_token）")
	}
	var doc struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		Sub          string `json:"sub"`
		UserID       string `json:"user_id"`
		ClientID     string `json:"client_id"`
		ExpiresAt    any    `json:"expires_at"`
		ExpiresIn    any    `json:"expires_in"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return pan.Credentials{}, errors.New("PikPak 登录令牌 JSON 格式不正确")
	}
	access := strings.TrimSpace(doc.AccessToken)
	refresh := strings.TrimSpace(doc.RefreshToken)
	if access == "" && refresh == "" {
		return pan.Credentials{}, errors.New("PikPak 登录令牌 JSON 需包含 access_token 或 refresh_token")
	}
	userID := strings.TrimSpace(doc.Sub)
	if userID == "" {
		userID = strings.TrimSpace(doc.UserID)
	}
	clientID := strings.TrimSpace(doc.ClientID)
	if clientID == "" {
		clientID = "YUMx5nI8ZU8Ap8pm"
	}
	expiresAt := pikpakExpiryMillis(doc.ExpiresAt)
	if expiresAt == 0 {
		if seconds := pikpakExpiryMillis(doc.ExpiresIn); seconds > 0 {
			// expires_in 是相对秒数，pikpakExpiryMillis 会把小数当毫秒，这里单独换算。
			if f, ok := doc.ExpiresIn.(float64); ok && f > 0 {
				expiresAt = time.Now().Add(time.Duration(f) * time.Second).UnixMilli()
			}
		}
	}
	return pan.Credentials{
		PikPakAccess:    access,
		PikPakRefresh:   refresh,
		PikPakUserID:    userID,
		PikPakClientID:  clientID,
		PikPakExpiresAt: expiresAt,
	}, nil
}

func normalizeManualCookie(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(s), "cookie:") {
		s = strings.TrimSpace(s[len("cookie:"):])
	}
	s = strings.Trim(s, `"'`)
	lines := strings.FieldsFunc(s, func(r rune) bool { return r == '\r' || r == '\n' })
	for i := range lines {
		line := strings.TrimSpace(lines[i])
		if line != "" && !strings.HasSuffix(line, ";") {
			line += ";"
		}
		lines[i] = line
	}
	return strings.TrimSpace(strings.Join(lines, " "))
}

func cookieHasNonEmpty(cookie, name string) bool {
	for _, part := range strings.Split(cookie, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), name) {
			continue
		}
		if strings.Trim(strings.TrimSpace(value), `"'`) != "" {
			return true
		}
	}
	return false
}
