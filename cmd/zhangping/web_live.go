package main

import (
	"context"
	"strings"
	"time"
)

// 央视网这类站点的直播是加密流（地址里带 cdrm，页面用 wasm/EME 解密）。
// 把这种地址直接丢给 mpv，解出来就是满屏彩块，所以宁可留在网页里播。
func isDRMStream(stream string) bool {
	s := strings.ToLower(strings.TrimSpace(stream))
	if s == "" {
		return false
	}
	for _, mark := range []string{"cdrm", "/drm/", "drmldcctv", "widevine", "playready"} {
		if strings.Contains(s, mark) {
			return true
		}
	}
	return false
}

// isLiveHLS 判断一个 m3u8 是不是直播：直播清单没有 ENDLIST，并且窗口会滑动。
// 拿不到清单时按点播处理（不影响原有行为）。
func isLiveHLS(stream string) bool {
	s := strings.ToLower(strings.TrimSpace(stream))
	if !strings.Contains(s, ".m3u8") {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
	defer cancel()
	text, err := webSiteGetText(ctx, stream, "")
	if err != nil {
		return false
	}
	up := strings.ToUpper(text)
	if !strings.Contains(up, "#EXTM3U") {
		return false
	}
	return !strings.Contains(up, "#EXT-X-ENDLIST")
}
