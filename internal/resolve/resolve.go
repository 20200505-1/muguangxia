// Package resolve turns a site player result into a media URL. Web pages are
// inspected before AVPlayer is opened, with WebView sniffing for dynamic pages.
package resolve

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"
	"zhangping/internal/catalog"
	"zhangping/internal/config"
	"zhangping/internal/httpx"
	"zhangping/internal/urljoin"
)

const UserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Safari/605.1.15"
const pageLimit = 2 << 20

// Timing budget for one resolve. A player page that needs JavaScript never
// yields a media URL over plain HTTP, so both strategies run side by side and
// the first usable address wins: the page walk over HTTP, and the WebView
// sniffer after a short head start.
const (
	// inspectBudget caps the plain-HTTP walk so a slow or scripted page cannot
	// hold the player back waiting for a request timeout.
	inspectBudget = 3500 * time.Millisecond
	// sniffHeadStart lets a plain HTML page finish before a WebView is opened.
	sniffHeadStart = 700 * time.Millisecond
	// inspectParallel is how many candidate pages are probed at once.
	inspectParallel = 3
	// inspectDepth bounds iframe chains.
	inspectDepth = 4
	// inspectCandidates bounds how many links from one page are followed.
	inspectCandidates = 12
)

type Sniffer func(context.Context, catalog.Playback) (catalog.Playback, error)

type Resolver struct {
	Client  *http.Client
	Parsers []config.Parser
	Sniff   Sniffer
	// Cache keeps resolved addresses so re-opening an episode, retrying a
	// failed line or switching back and forth skips the whole resolution.
	Cache *Cache
}

// Direct reports media extensions in the path, never in a page's query.
func Direct(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(path.Ext(u.Path)) {
	case ".m3u8", ".mp4", ".m4v", ".mov", ".mp3", ".m4a", ".aac", ".flv", ".ts":
		return true
	}
	return false
}

func (r Resolver) Resolve(ctx context.Context, play catalog.Playback) (catalog.Playback, error) {
	if err := ctx.Err(); err != nil {
		return catalog.Playback{}, err
	}
	if r.Cache != nil {
		if hit, ok := r.Cache.Get(play); ok {
			return hit, nil
		}
	}
	out, err := r.resolve(ctx, play)
	if err != nil {
		return catalog.Playback{}, err
	}
	if r.Cache != nil && out.URL != "" {
		r.Cache.Put(play, out)
	}
	return out, nil
}

func (r Resolver) resolve(ctx context.Context, play catalog.Playback) (result catalog.Playback, err error) {
	// Page parsers and native sniffers can replace the media result entirely.
	// Keep the site's comment track unless the resolved result supplies one.
	defer func() {
		if err == nil && result.Danmaku == "" {
			result.Danmaku = play.Danmaku
		}
	}()
	if play.PlayURL != "" {
		play.URL = play.PlayURL + play.URL
		play.PlayURL = ""
	} else if Direct(play.URL) && !play.JX {
		play.Parse = false
		return play, nil
	}
	client := r.Client
	if client == nil {
		jar, _ := cookiejar.New(nil)
		client = httpx.NewClientWithJar(12*time.Second, jar)
	}
	play.Headers = maps.Clone(play.Headers)
	if play.Headers == nil {
		play.Headers = map[string]string{}
	}
	if header(play.Headers, "User-Agent") == "" {
		play.Headers["User-Agent"] = UserAgent
	}

	raceCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	type outcome struct {
		play catalog.Playback
		err  error
	}
	pageCh := make(chan outcome, 1)
	go func() {
		out, err := r.pageWalk(raceCtx, client, play)
		pageCh <- outcome{out, err}
	}()

	var sniffCh chan outcome
	if r.Sniff != nil {
		sniffCh = make(chan outcome, 1)
		go func() {
			select {
			case <-time.After(sniffHeadStart):
			case <-raceCtx.Done():
				sniffCh <- outcome{err: raceCtx.Err()}
				return
			}
			out, err := r.Sniff(raceCtx, play)
			sniffCh <- outcome{out, err}
		}()
	}

	var pageErr, sniffErr error
	for pageCh != nil || sniffCh != nil {
		select {
		case res := <-pageCh:
			pageCh = nil
			if res.err == nil {
				cancel()
				return res.play, nil
			}
			pageErr = res.err
		case res := <-sniffCh:
			sniffCh = nil
			if res.err == nil {
				cancel()
				return res.play, nil
			}
			sniffErr = res.err
		}
	}
	if err := ctx.Err(); err != nil {
		return catalog.Playback{}, err
	}
	if sniffErr != nil {
		return catalog.Playback{}, fmt.Errorf("网页取流失败：%w", sniffErr)
	}
	if pageErr != nil {
		return catalog.Playback{}, pageErr
	}
	return catalog.Playback{}, fmt.Errorf("页面尚未给出媒体地址，需要执行网页播放器")
}

// pageWalk tries the plain-HTTP page inspection, then the parsers configured
// for this site. It reports on pageCh as soon as anything works.
func (r Resolver) pageWalk(ctx context.Context, client *http.Client, play catalog.Playback) (catalog.Playback, error) {
	walkCtx, cancel := context.WithTimeout(ctx, inspectBudget)
	defer cancel()
	out, err := inspect(walkCtx, client, play, newSeen(), 0)
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return catalog.Playback{}, ctx.Err()
	}
	if errors.Is(err, context.DeadlineExceeded) {
		err = fmt.Errorf("页面解析超时")
	}

	// Only parsers supplied by this configuration are used. No resolver service
	// or source address is built into the app.
	var parserErrors int
	for _, parser := range r.Parsers {
		if parser.Type != 0 && parser.Type != 1 {
			continue
		}
		if parserErrors >= 3 || ctx.Err() != nil {
			break
		}
		parseCtx, cancelParse := context.WithTimeout(ctx, 7*time.Second)
		result, parseErr := r.parse(parseCtx, client, parser, play)
		cancelParse()
		if parseErr == nil {
			return result, nil
		}
		parserErrors++
	}
	return catalog.Playback{}, err
}

// seen tracks visited pages. Candidate pages are probed in parallel, so the
// set is shared and guarded.
type seen struct {
	mu sync.Mutex
	m  map[string]bool
}

func newSeen() *seen { return &seen{m: map[string]bool{}} }

func (s *seen) add(u string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m[u] {
		return false
	}
	s.m[u] = true
	return true
}

func (s *seen) has(u string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[u]
}

func inspect(ctx context.Context, client *http.Client, play catalog.Playback, visited *seen, depth int) (catalog.Playback, error) {
	if depth > inspectDepth || !visited.add(play.URL) {
		return catalog.Playback{}, fmt.Errorf("播放页循环跳转")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, play.URL, nil)
	if err != nil || req.URL.Host == "" || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
		return catalog.Playback{}, fmt.Errorf("播放地址不是 http/https")
	}
	for k, v := range play.Headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return catalog.Playback{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return catalog.Playback{}, fmt.Errorf("播放站点返回 HTTP %d", resp.StatusCode)
	}
	ct, _, _ := strings.Cut(strings.ToLower(resp.Header.Get("Content-Type")), ";")
	ct = strings.TrimSpace(ct)
	isMedia := strings.HasPrefix(ct, "video/") || strings.HasPrefix(ct, "audio/") || strings.Contains(ct, "mpegurl")
	var prefix []byte
	// Media endpoints can flush headers long before a live stream yields data.
	// Leave reading the stream to the player when the server identifies it.
	if !isMedia {
		buf := make([]byte, 512)
		n, err := io.ReadFull(resp.Body, buf)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return catalog.Playback{}, err
		}
		prefix = buf[:n]
		text := strings.TrimSpace(string(prefix))
		isHTML := strings.HasPrefix(text, "<") || strings.Contains(ct, "text/html")
		// Extensionless live endpoints may serve binary streams as octet-stream.
		flv := len(prefix) >= 9 && string(prefix[:4]) == "FLV\x01"
		const packet = 188
		ts := len(prefix) > 2*packet && prefix[0] == 0x47 && prefix[packet] == 0x47 && prefix[2*packet] == 0x47
		isMedia = !isHTML && (flv || ts || strings.HasPrefix(text, "#EXTM3U") || (len(prefix) > 8 && string(prefix[4:8]) == "ftyp"))
	}
	if isMedia {
		play.URL = resp.Request.URL.String()
		play.Parse, play.JX = false, false
		if client.Jar != nil {
			cookies := client.Jar.Cookies(resp.Request.URL)
			if len(cookies) > 0 {
				var parts []string
				for _, c := range cookies {
					parts = append(parts, c.Name+"="+c.Value)
				}
				play.Headers["Cookie"] = strings.Join(parts, "; ")
			}
		}
		return play, nil
	}
	remCL := int64(-1)
	if resp.ContentLength >= int64(len(prefix)) {
		remCL = resp.ContentLength - int64(len(prefix))
	}
	rest, exceeded, err := httpx.ReadLimit(resp.Body, remCL, pageLimit)
	if err != nil {
		return catalog.Playback{}, err
	}
	if exceeded {
		return catalog.Playback{}, fmt.Errorf("播放页面超过大小限制")
	}
	body := string(prefix) + string(rest)
	base := resp.Request.URL.String()
	candidates := Candidates(base, body)
	if len(candidates) > inspectCandidates {
		candidates = candidates[:inspectCandidates]
	}
	var queued int
	for _, c := range candidates {
		if !visited.has(c) {
			queued++
		}
	}
	if queued == 0 {
		return catalog.Playback{}, fmt.Errorf("页面尚未给出媒体地址，需要执行网页播放器")
	}

	// Follow every candidate at once: one of them is usually the real player
	// and several are dead ends, so walking them in order only costs time.
	probeCtx, cancelProbe := context.WithCancel(ctx)
	defer cancelProbe()
	type probe struct {
		play catalog.Playback
		err  error
	}
	results := make(chan probe, queued)
	sem := make(chan struct{}, inspectParallel)
	var wg sync.WaitGroup
	for _, c := range candidates {
		if visited.has(c) {
			continue
		}
		next := play
		next.URL = c
		next.Headers = maps.Clone(play.Headers)
		next.Headers["Referer"] = base
		wg.Add(1)
		go func(n catalog.Playback) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-probeCtx.Done():
				return
			}
			defer func() { <-sem }()
			out, err := inspect(probeCtx, client, n, visited, depth+1)
			select {
			case results <- probe{out, err}:
			case <-probeCtx.Done():
			}
		}(next)
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	var last error
	for p := range results {
		if p.err == nil {
			cancelProbe()
			return p.play, nil
		}
		last = p.err
		if ctx.Err() != nil {
			return catalog.Playback{}, ctx.Err()
		}
	}
	if last != nil {
		return catalog.Playback{}, last
	}
	return catalog.Playback{}, fmt.Errorf("页面尚未给出媒体地址，需要执行网页播放器")
}

var quoted = regexp.MustCompile("[\"']([^\"'<>\\r\\n]+)[\"']")
var playerObject = regexp.MustCompile("(?s)(?:var|let|const)\\s+player_[a-zA-Z0-9_]+\\s*=\\s*(\\{[^\\n]*?\\})\\s*(?:;|<)")

// Candidates extracts ordinary HTML5 players, MacCMS player objects, embedded
// media literals and iframe players without evaluating untrusted JavaScript.
func Candidates(base, body string) []string {
	var out, frames []string
	seenURL := map[string]bool{}
	add := func(raw string) {
		raw = html.UnescapeString(strings.ReplaceAll(strings.TrimSpace(raw), "\\/", "/"))
		if raw == "" {
			return
		}
		raw = urljoin.Join(base, raw)
		u, e := url.Parse(raw)
		if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || seenURL[raw] {
			return
		}
		seenURL[raw] = true
		out = append(out, raw)
	}
	doc, e := goquery.NewDocumentFromReader(strings.NewReader(body))
	if e == nil {
		doc.Find("video[src], source[src], audio[src]").Each(func(_ int, s *goquery.Selection) { v, _ := s.Attr("src"); add(v) })
	}
	for _, m := range playerObject.FindAllStringSubmatch(body, -1) {
		var p struct {
			URL     string
			Encrypt catalog.ID
		}
		if json.Unmarshal([]byte(m[1]), &p) != nil {
			continue
		}
		raw := p.URL
		if p.Encrypt == "2" {
			if b, e := base64.StdEncoding.DecodeString(raw); e == nil {
				raw = string(b)
			}
		}
		if p.Encrypt == "1" || p.Encrypt == "2" {
			if v, e := url.PathUnescape(raw); e == nil {
				raw = v
			}
		}
		add(raw)
	}
	normalized := strings.ReplaceAll(body, "\\/", "/")
	for _, m := range quoted.FindAllStringSubmatch(normalized, -1) {
		if Direct(m[1]) {
			add(m[1])
		}
	}
	if e == nil {
		doc.Find("iframe[src]").Each(func(_ int, s *goquery.Selection) { v, _ := s.Attr("src"); frames = append(frames, v) })
	}
	for _, f := range frames {
		add(f)
	}
	return out
}

func header(h map[string]string, k string) string {
	for n, v := range h {
		if strings.EqualFold(n, k) {
			return v
		}
	}
	return ""
}
