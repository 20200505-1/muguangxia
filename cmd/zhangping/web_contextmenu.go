package main

import "github.com/egoist/mygo"

// webContextMenuText 是内嵌网页右键菜单的中文文案。
//
// WebView2 自带菜单的文案跟随 Runtime 的界面语言，本机装的是英文版，
// 于是地址栏、正文里右键出来的是 Undo / Cut / Copy 这一套。MyGo 会在
// 菜单弹出前把各项交给 OnContextMenu 监听器，这里按项 ID 换成中文。
// ID 由 MyGo 归一（ContextMenu* 常量），没归一的沿用 WebView2 的名字。
var webContextMenuText = map[string]string{
	mygo.ContextMenuBack:                 "后退",
	mygo.ContextMenuForward:              "前进",
	mygo.ContextMenuReload:               "重新加载",
	mygo.ContextMenuStop:                 "停止",
	mygo.ContextMenuInspect:              "检查元素",
	mygo.ContextMenuUndo:                 "撤销",
	mygo.ContextMenuRedo:                 "重做",
	mygo.ContextMenuCut:                  "剪切",
	mygo.ContextMenuCopy:                 "复制",
	mygo.ContextMenuPaste:                "粘贴",
	mygo.ContextMenuPasteAndMatchStyle:   "粘贴并匹配样式",
	mygo.ContextMenuDelete:               "删除",
	mygo.ContextMenuSelectAll:            "全选",
	mygo.ContextMenuOpenLink:             "打开链接",
	mygo.ContextMenuOpenLinkInNewWindow:  "在新窗口中打开链接",
	mygo.ContextMenuDownloadLink:         "下载链接目标",
	mygo.ContextMenuCopyLink:             "复制链接地址",
	mygo.ContextMenuOpenImageInNewWindow: "在新窗口中打开图片",
	mygo.ContextMenuDownloadImage:        "图片另存为",
	mygo.ContextMenuCopyImage:            "复制图片",
	mygo.ContextMenuCopyImageURL:         "复制图片地址",
	mygo.ContextMenuOpenFrameInNewWindow: "在新窗口中打开框架",
	mygo.ContextMenuOpenMediaInNewWindow: "在新窗口中打开媒体",
	mygo.ContextMenuDownloadMedia:        "媒体另存为",
	mygo.ContextMenuCopyMediaURL:         "复制媒体地址",
	mygo.ContextMenuMediaControls:        "显示控件",
	mygo.ContextMenuMediaLoop:            "循环播放",
	mygo.ContextMenuMediaFullScreen:      "全屏",
	mygo.ContextMenuPictureInPicture:     "画中画",
	mygo.ContextMenuLookUp:               "查询",
	mygo.ContextMenuSearchWeb:            "在网上搜索",
	mygo.ContextMenuShare:                "共享",
	mygo.ContextMenuEmoji:                "表情符号",
	mygo.ContextMenuPrint:                "打印",
	// 下面这些 WebView2 有自己的名字，MyGo 没有归一的常量。
	"saveAs":       "另存为",
	"createQrCode": "生成二维码",
	"webSelectAll": "全选",
	"spellCheck":   "拼写检查",
	"askNewBing":   "询问 Bing",
	"translate":    "翻译",
	"copyText":     "复制",
	"openInNewTab": "在新标签页中打开",
}

// localizeWebContextMenu 在网页右键菜单弹出前把它换成中文。
func localizeWebContextMenu(e *mygo.ContextMenuEvent) {
	if e == nil || e.Menu == nil {
		return
	}
	localizeMenuItems(e.Menu.Items())
}

func localizeMenuItems(items []*mygo.MenuItem) {
	for _, it := range items {
		if it == nil {
			continue
		}
		if len(it.Submenu) > 0 {
			localizeMenuItems(it.Submenu)
		}
		if it.ID == "" {
			continue
		}
		if zh, ok := webContextMenuText[it.ID]; ok {
			it.Label = zh
		}
	}
}
