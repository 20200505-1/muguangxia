package main

import (
	"strings"

	"github.com/egoist/mygo/ui"
)

// appVersion 是幕光匣自己的版本号。跟上游 Xiaomu/小幕 的版本线无关：本项目是
// 基于 MIT 许可的上游代码二次开发的自用版本，版本号从 0.1.x 重新起算。
const appVersion = "0.1.10"

// githubRepo 是本项目发布「关于 / 检查更新」所指向的 GitHub 仓库（owner/repo）。
// 换仓库只改这一处；Release 里放 update.json + 可执行文件即可被检查更新识别。
const githubRepo = "20200505-1/muguangxia"

// giteeRepo 是同步发布仓库；国内下载更新包优先走 Gitee，GitHub 作为备用源。
const giteeRepo = "MrZhaoik/muguangxia"

// officialSiteURL 是幕光匣官网（GitHub Pages），软件内「打开官网」按钮指向这里。
const officialSiteURL = "https://20200505-1.github.io/muguangxia/"

// giteeReleasePage 是 Gitee 的 Release 列表页。
func giteeReleasePage() string {
	return "https://gitee.com/" + giteeRepo + "/releases"
}

// githubReleasePage 是「关于」里显示的项目主页。
func githubReleasePage() string {
	return "https://github.com/" + githubRepo
}

// githubDownloadPage 是分享卡片二维码默认指向的软件下载页（最新 Release）。
func githubDownloadPage() string {
	return "https://github.com/" + githubRepo + "/releases/latest"
}

// languageMix 是仓库源码按字节统计的语言成分，写死在界面里省得运行时去扫目录。
// 统计口径：GitHub 的语言条（源码文件字节占比，不含文档、图片与二进制）。
const languageMix = "Go 约 99% · JavaScript 约 0.6% · Shell / PowerShell / NSIS 约 0.3%"

// aboutLicenseLine 是许可一行字。
const aboutLicenseLine = "MIT License（Copyright (c) 2026 arixbit；Copyright (c) 2026 Muguangxia contributors）"

// panPrivacyNotice 是网盘授权与播放相关的隐私和数据安全声明，在网盘授权区、
// 设置「关于」卡片与官网统一展示。措辞需保持事实准确：账号凭证和令牌仅存本机，
// 媒体请求只直连对应网盘官方接口；阿里云盘开放授权由 OpenList 仅中转一次性授权码。
const panPrivacyNotice = "隐私与数据安全：网盘登录凭证、TV 授权、开放平台令牌与播放授权仅保存在本机用户目录，不上传幕光匣服务器，不向第三方共享或出售；播放时仅直连对应网盘官方接口（阿里云盘开放授权由 OpenList 仅中转一次性授权码，不接触账号密码），日志不记录密钥，临时转存目录可一键清理。"

type aboutCredit struct {
	name string
	role string
}

// aboutCredits 是「关于」里列出的引用来源：只列真正用到的开源方案，
// 每一项都能在 THIRD_PARTY_NOTICES.txt 里找到完整许可正文。
var aboutCredits = []aboutCredit{
	{"arixbit/xiaomu-desktop", "上游原项目（MIT）：应用结构、片源与播放管理的整体方案；本软件在其基础上改名、精简并按自用需要改造"},
	{"egoist/mygo", "桌面应用框架与界面组件（MIT）：窗口、自绘 UI、菜单与平台能力"},
	{"arixbit/mygo-player", "播放后端封装（MIT）：以零 cgo 方式驱动 libmpv"},
	{"libmpv / mpv / FFmpeg", "播放内核（LGPL-2.1-or-later，随包动态链接 mpv-2.dll，可自行替换）"},
	{"LocalSend 协议", "局域网互传按其公开的 HTTP 协议自行实现（未复制其代码；应用本身 MIT）"},
	{"Go 依赖库", "go-smb2、goquery、anacrolix/torrent、quickjs、go-qrcode 等，许可见 THIRD_PARTY_NOTICES.txt"},
}

// aboutAdvantages 是「关于」里写的几条特点。
var aboutAdvantages = []string{
	"原生单窗口界面，不是套壳网页：启动快、常驻内存小，弱机器也能跑",
	"沉浸光感四档可调，关掉模糊与光斑也不影响可用性，只是更省",
	"mpv 硬解播放，自动下一集、跳过片头片尾、弹幕、外挂字幕与画中画",
	"直播线路按清晰度与延迟排序，失效自动换线；影视多源聚合搜索",
	"手机扫码遥控、局域网互传文件，接收文件默认落在软件目录下的「互传文件」",
	"自动检查并下载更新，退出时自动覆盖旧版本，程序和用户数据目录随新名称自动迁移",
	"干净合规：软件本体不内置任何直播源、影视源与网址，全部由使用者自行配置",
}

// settingsAboutCard 是设置页的「关于」卡片。
func (a *app) settingsAboutCard(c *ui.Context, p appPalette) {
	settingsCard(c, p, "关于", "幕光匣 "+appVersion+" · 主要供自己和身边的朋友自用。", func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "幕光匣官网").FontSize(13.5).Bold()
				ui.Text(c, officialSiteURL).FontSize(11.5).TextColor(p.textFaint).SingleLine()
			})
			if glassButton(c, "打开官网").Clicked() {
				c.OpenURL(officialSiteURL)
			}
		})
		ui.Divider(c).FillWidth()
		ui.Column(c).FillWidth().Gap(6).Children(func() {
			ui.Text(c, "引用方案与来源").FontSize(13).Bold()
			for _, cr := range aboutCredits {
				row := ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Start).Children(func() {
					ui.Box(c).Size(4, 4).Radius(2).Background(p.accent).Margin(5, 0, 0, 0).PassThrough()
					ui.Text(c, cr.name+"  —  "+cr.role).FontSize(12).TextColor(p.textMuted).Wrap()
				})
				_ = row
			}
		})
		ui.Divider(c).FillWidth()
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			ui.Text(c, "语言成分").FontSize(13).Bold()
			ui.Text(c, languageMix).FontSize(12).TextColor(p.textMuted)
			ui.Text(c, "许可："+aboutLicenseLine).FontSize(12).TextColor(p.textMuted).Wrap()
			ui.Text(c, "完整第三方组件与许可正文见安装目录下的 THIRD_PARTY_NOTICES.txt，项目主页 "+githubReleasePage()).
				FontSize(12).TextColor(p.textFaint).Wrap()
		})
		ui.Divider(c).FillWidth()
		ui.Column(c).FillWidth().Gap(4).Children(func() {
			ui.Text(c, "隐私与数据安全").FontSize(13).Bold()
			ui.Text(c, panPrivacyNotice).FontSize(12).TextColor(p.textMuted).Wrap()
		})
		ui.Divider(c).FillWidth()
		ui.Column(c).FillWidth().Gap(5).Children(func() {
			ui.Text(c, "优势").FontSize(13).Bold()
			for _, adv := range aboutAdvantages {
				ui.Row(c).FillWidth().Gap(6).AlignItems(ui.Start).Children(func() {
					ui.Box(c).Size(4, 4).Radius(2).Background(p.accent).Margin(5, 0, 0, 0).PassThrough()
					ui.Text(c, adv).FontSize(12).TextColor(p.textMuted).Wrap()
				})
			}
		})
	})
}

// aboutText 给测试用：关于卡片应出现的几段关键文字拼成一串。
func aboutText() string {
	parts := []string{appVersion, githubRepo, officialSiteURL, languageMix, aboutLicenseLine, panPrivacyNotice}
	for _, cr := range aboutCredits {
		parts = append(parts, cr.name)
	}
	for _, adv := range aboutAdvantages {
		parts = append(parts, adv)
	}
	return strings.Join(parts, "\n")
}
