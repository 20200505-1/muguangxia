package main

// 播放前连通性探测：把「这条线路到底能不能播」提前问出来。
//
// 解析成功只说明站点给了个地址，地址背后可能早就 403/404 了——那要等播放器起播
// 失败才发现，用户看到的是一块黑屏，长的时候十几秒。这里在交给播放器之前先发一个
// 带 Range 的小 GET：几 KB 内读到 #EXTM3U 或视频字节就算通；403/404/5xx 或返回
// 网页就算断，直接当成这条线路失败，让换线 / 换源继续走。

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"zhangping/internal/catalog"
	"zhangping/internal/httpx"
)

const (
	// probeStreamTimeout 是单条线路的探测上限。取 4 秒：慢站也能给个答案，
	// 又不会让人等得像卡住了。
	probeStreamTimeout = 4 * time.Second
	probeStreamLimit   = 8 << 10
	probeStreamUA      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36"
)

// playProbe 在播放前确认地址可达。测试里换成空实现，免得每条用例都去打真网。
var playProbe = probePlaybackStream

// probePlaybackStream 返回 nil 表示这条地址能打开，或者它根本不是可以直接探测的
// 地址（解析器 / 云盘 / 本地文件），那种情况不该拦。
func probePlaybackStream(ctx context.Context, play catalog.Playback) error {
	// 需要外部解析器（网页 / 解析接口）的，地址本身不是媒体，探测没有意义。
	if play.Parse || play.JX {
		return nil
	}
	target, headers := play.URL, play.Headers
	if target == "" && len(play.Streams) > 0 {
		target = play.Streams[0].URL
		if len(headers) == 0 {
			headers = play.Streams[0].Headers
		}
	}
	if target == "" {
		return nil
	}
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		// 本地文件、magnet、盘内直链之类不归这里管。
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, probeStreamTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", probeStreamUA)
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", probeStreamLimit-1))
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := httpx.NewClient(probeStreamTimeout).Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		return fmt.Errorf("线路连不上：%v", probeReason(err))
	}
	defer httpx.DrainAndClose(resp.Body)
	switch {
	case resp.StatusCode == http.StatusForbidden:
		return errors.New("线路返回 403，片源不再放行")
	case resp.StatusCode == http.StatusNotFound:
		return errors.New("线路返回 404，片源已下架")
	case resp.StatusCode == http.StatusUnauthorized:
		return errors.New("线路要登录才能播")
	case resp.StatusCode >= 400:
		return fmt.Errorf("线路返回 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, probeStreamLimit))
	if err != nil && len(body) == 0 {
		if errors.Is(ctx.Err(), context.Canceled) {
			return ctx.Err()
		}
		return fmt.Errorf("线路读到一半断了：%v", probeReason(err))
	}
	head := strings.TrimSpace(string(body))
	if strings.HasPrefix(head, "<") || strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
		return errors.New("线路返回的是网页而不是视频流")
	}
	return nil
}

// probeReason 把 URL 和证书细节从错误里摘掉，只留能给人看的一句。
func probeReason(err error) string {
	text := err.Error()
	if i := strings.Index(text, "dial tcp"); i >= 0 {
		return "连不上这个域名（DNS 或网络）"
	}
	if strings.Contains(text, "x509") || strings.Contains(text, "certificate") {
		return "证书校验失败"
	}
	if strings.Contains(text, "timeout") || strings.Contains(text, "deadline") {
		return "超时"
	}
	if i := strings.Index(text, ": "); i >= 0 && i+2 < len(text) {
		return text[i+2:]
	}
	return text
}
