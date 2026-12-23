package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// 一个站常挂好几个域名：主域名被墙、被运营商拦，或者这一会儿只是抽风，
// 换个备胎域名就通了。站点表里用 mirrors 记着这些备胎：打开时主域名先试
// 一下，通就用它（尊重用户标成「推荐」的那条）；不通就并发试所有备胎，
// 挑最快的那个顶上，用户感觉不到域名换过——地址栏里显示的就是真在用的那个。

const (
	siteMirrorProbeTimeout = 3 * time.Second
	siteMirrorTTL          = 3 * time.Minute
)

type siteMirrorEntry struct {
	url string
	at  time.Time
}

var (
	siteMirrorMu    sync.Mutex
	siteMirrorCache = map[string]siteMirrorEntry{}
)

// siteOpenURL 返回这一趟该用哪个域名打开这个站。没有备胎域名时原样返回。
func siteOpenURL(site webSite) string {
	primary := strings.TrimSpace(site.URL)
	if primary == "" || len(site.Mirrors) == 0 {
		return site.URL
	}
	siteMirrorMu.Lock()
	if e, ok := siteMirrorCache[primary]; ok && time.Since(e.at) < siteMirrorTTL {
		siteMirrorMu.Unlock()
		return e.url
	}
	siteMirrorMu.Unlock()

	pick := primary
	// 主域名先单独试：它通的时候不额外花时间，也不会平白换到慢的备胎上。
	if !siteReachable(primary) {
		if alt := fastestSiteMirror(site.Mirrors); alt != "" {
			pick = alt
		}
	}

	siteMirrorMu.Lock()
	siteMirrorCache[primary] = siteMirrorEntry{url: pick, at: time.Now()}
	siteMirrorMu.Unlock()
	return pick
}

// fastestSiteMirror 并发试所有备胎，取最快能通的那条；全不通返回空。
func fastestSiteMirror(mirrors []string) string {
	type hit struct {
		url  string
		cost time.Duration
	}
	ch := make(chan hit, len(mirrors))
	var wg sync.WaitGroup
	seen := map[string]bool{}
	for _, m := range mirrors {
		u := strings.TrimSpace(m)
		if u == "" || seen[u] {
			continue
		}
		seen[u] = true
		wg.Add(1)
		go func(u string) {
			defer wg.Done()
			start := time.Now()
			if siteReachable(u) {
				ch <- hit{url: u, cost: time.Since(start)}
			}
		}(u)
	}
	wg.Wait()
	close(ch)

	best, bestCost := "", time.Duration(0)
	for h := range ch {
		if best == "" || h.cost < bestCost {
			best, bestCost = h.url, h.cost
		}
	}
	return best
}

// siteReachable 只问一句「这个域名现在活着吗」：拿到响应头就算活着，3xx/4xx
// 也算（跳转和「要登录」都是活的），只有 5xx 和网络错误算挂。读一点点正文，
// 免得只看握手、实际正文被重置的情况被当成通。
func siteReachable(raw string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), siteMirrorProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", webUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,*/*")
	req.Header.Set("Range", "bytes=0-2047")
	resp, err := probeClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
	return true
}
