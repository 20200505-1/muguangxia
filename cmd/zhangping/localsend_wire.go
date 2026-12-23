package main

import (
	"fmt"
	"strings"
)

// LocalSend v2 线上协议：极光妙传、LocalSend 官方客户端、安卓/鸿蒙上的
// 各种「附近互传」都是这套 JSON。这里只放结构体和几个小工具，收发逻辑
// 在 localsend.go。字段名照抄协议，别改成驼峰以外的东西。

const (
	lsVersion = "2.1"
	// lsPort 是协议默认端口：HTTPS 走它，组播发现也发到它。
	lsPort = 53317
	// lsGroup 是发现用的组播地址。
	lsGroup = "224.0.0.167"
	// lsDeviceModel 报给别人的型号，界面上别人看到的就是这一串。
	lsDeviceModel = "Zhangping Desktop"
)

// lsDeviceInfo 是互相认识用的名片，register / info 两个接口都用它。
type lsDeviceInfo struct {
	Alias       string `json:"alias"`
	Version     string `json:"version"`
	DeviceModel string `json:"deviceModel,omitempty"`
	DeviceType  string `json:"deviceType,omitempty"` // mobile / desktop / web / headless / server
	Fingerprint string `json:"fingerprint"`
	Port        int    `json:"port"`
	Protocol    string `json:"protocol"` // https
	Download    bool   `json:"download,omitempty"`
	Announce    bool   `json:"announce,omitempty"`
}

// lsFile 是准备上传时先报给对方的文件清单，带 id 好配对令牌。
type lsFile struct {
	ID       string `json:"id"`
	FileName string `json:"fileName"`
	Size     int64  `json:"size"`
	FileType string `json:"fileType,omitempty"`
	Sha256   string `json:"sha256,omitempty"`
}

// lsPrepareRequest 是「我要发这几个文件给你」，对方点头才回令牌。
type lsPrepareRequest struct {
	Info  lsDeviceInfo      `json:"info"`
	Files map[string]lsFile `json:"files"`
}

// lsPrepareResponse 是对方点头后的会话：sessionId 加每个文件的令牌。
type lsPrepareResponse struct {
	SessionID string            `json:"sessionId"`
	Files     map[string]string `json:"files"`
}

// lsDeviceKindLabel 把协议里的设备类型说成人话。
func lsDeviceKindLabel(kind string) string {
	switch strings.ToLower(kind) {
	case "mobile":
		return "手机"
	case "desktop":
		return "电脑"
	case "web":
		return "网页"
	case "headless":
		return "无界面"
	case "server":
		return "服务器"
	default:
		return "设备"
	}
}

// lsDeviceIsHarmony 猜一下是不是鸿蒙设备：鸿蒙上的 LocalSend 之类会把
// 型号报成 HUAWEI Mate 60、HONOR xxx，或者直接带 HarmonyOS。
func lsDeviceIsHarmony(model string) bool {
	m := strings.ToLower(model)
	for _, hint := range []string{"harmony", "鸿蒙", "huawei", "honor", "hisilicon", "kirin"} {
		if strings.Contains(m, hint) {
			return true
		}
	}
	return false
}

// lsDeviceLabel 是界面上那一行小字：「鸿蒙手机 · HUAWEI Mate 60 · 192.168.3.7」。
func lsDeviceLabel(alias, model, kind, ip string) string {
	head := lsDeviceKindLabel(kind)
	if lsDeviceIsHarmony(model) {
		head = "鸿蒙" + head
	}
	parts := []string{head}
	if model != "" && !strings.EqualFold(model, alias) {
		parts = append(parts, model)
	}
	if ip != "" {
		parts = append(parts, ip)
	}
	return strings.Join(parts, " · ")
}

// lsFileSummary 把「3 个文件 · 1.2 GB」拼成一句话，卡片上用。
func lsFileSummary(count int, total int64) string {
	if count <= 0 {
		return "没有文件"
	}
	if total <= 0 {
		return fmt.Sprintf("%d 个文件", count)
	}
	return fmt.Sprintf("%d 个文件 · %s", count, humanBytes(total))
}
