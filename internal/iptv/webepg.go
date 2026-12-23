package iptv

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The CCTV endpoint only covers CCTV channels, so satellite and provincial
// channels fall through to the public guide below. Its JSON API is metered per
// day, while the per-channel HTML page is not, and the page also carries cleaner
// titles, so the page is what this reads.
const (
	webEPGMaxBytes    = 640 << 10
	webEPGWorkers     = 6
	webEPGTimeout     = 12 * time.Second
	webEPGMaxChannels = 60
	webEPGPlaceholder = "暂未提供节目预告"
)

// webEPGEndpoint is a variable so tests can point it at a local server.
var webEPGEndpoint = "http://epg.51zmt.top:8000/channel/"

var (
	webEPGItemStart = regexp.MustCompile(`<div class="epg-item[^"]*"[^>]*>`)
	webEPGTimeRange = regexp.MustCompile(`<div class="time-range">\s*(\d{1,2}:\d{2})\s*-\s*(\d{1,2}:\d{2})`)
	webEPGTitleTag  = regexp.MustCompile(`<div class="program-title">\s*([^<]+)`)
	// The feed appends a marker such as " --免费使用" on metered responses.
	webEPGTitleTail = regexp.MustCompile(`\s*-{2}.*$`)
)

// WebEPGChannelName normalises a channel name into the path segment used by the
// public guide: it drops a trailing "高清"/"HD" marker and applies the few names
// that differ from the playlist's wording.
func WebEPGChannelName(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		return ""
	}
	for _, tail := range []string{"高清", "超清", "HD", "hd"} {
		if strings.HasSuffix(name, tail) && len(name) > len(tail) {
			name = strings.TrimSpace(strings.TrimSuffix(name, tail))
		}
	}
	if alias, ok := webEPGAliases[name]; ok {
		return alias
	}
	// The guide spells CCTV channels without the dash or the descriptive suffix:
	// "CCTV-14 少儿" is listed as "CCTV14".
	if id := CCTVEPGChannelID(name); strings.HasPrefix(id, "cctv") {
		if num := strings.TrimPrefix(id, "cctv"); num != "" && strings.IndexFunc(num, func(r rune) bool { return r < '0' || r > '9' }) < 0 {
			return "CCTV" + num
		}
	}
	return name
}

// webEPGAliases maps playlist wording onto the guide's channel name. Only the
// names verified to differ are listed; everything else matches as-is.
var webEPGAliases = map[string]string{
	"福建东南卫视": "东南卫视",
	"东南卫视高清": "东南卫视",
}

// FetchWebEPG downloads the daily schedule of every recognisable channel in
// channels. Channels the guide does not know are skipped; an error is returned
// only when nothing at all could be read.
func FetchWebEPG(ctx context.Context, client *http.Client, channels []Channel, day time.Time) (*EPG, error) {
	if client == nil {
		client = defaultEPGClient()
	}
	names := make([]string, 0, len(channels))
	aliasOf := map[string][]string{}
	seen := map[string]bool{}
	for _, ch := range channels {
		name := WebEPGChannelName(ch.Name)
		if name == "" {
			name = WebEPGChannelName(ch.TVGName)
		}
		if name == "" {
			continue
		}
		if !seen[name] {
			seen[name] = true
			names = append(names, name)
		}
		for _, raw := range []string{ch.Name, ch.TVGName} {
			if raw = strings.TrimSpace(raw); raw != "" {
				aliasOf[name] = append(aliasOf[name], raw)
			}
		}
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("没有可匹配的卫视频道")
	}
	if len(names) > webEPGMaxChannels {
		names = names[:webEPGMaxChannels]
	}

	type fetched struct {
		name string
		body []byte
	}
	jobs := make(chan string)
	results := make(chan fetched, len(names))
	var wg sync.WaitGroup
	for i := 0; i < webEPGWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for name := range jobs {
				body, err := fetchWebEPGPage(ctx, client, name)
				if err != nil {
					results <- fetched{name: name}
					continue
				}
				results <- fetched{name: name, body: body}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, name := range names {
			select {
			case jobs <- name:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		close(results)
	}()

	guide := NewEPG()
	loaded := 0
	for r := range results {
		progs := parseWebEPGPage(r.body, day)
		if len(progs) == 0 {
			continue
		}
		guide.AddChannel(r.name, aliasOf[r.name], progs)
		loaded++
	}
	if loaded == 0 {
		return nil, fmt.Errorf("卫视节目单暂无可解析内容")
	}
	return guide, nil
}

func fetchWebEPGPage(ctx context.Context, client *http.Client, name string) ([]byte, error) {
	reqCtx, cancel := context.WithTimeout(ctx, webEPGTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, webEPGEndpoint+url.PathEscape(name)+"/", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Zhangping/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("节目单页面返回 %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, webEPGMaxBytes))
}

// parseWebEPGPage reads the day's schedule out of one channel page. Each entry
// is a "epg-item" block holding a time range and a title.
func parseWebEPGPage(body []byte, day time.Time) []Program {
	text := string(body)
	marks := webEPGItemStart.FindAllStringIndex(text, -1)
	if len(marks) == 0 {
		return nil
	}
	base := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, day.Location())
	progs := make([]Program, 0, len(marks))
	for i, mark := range marks {
		end := len(text)
		if i+1 < len(marks) {
			end = marks[i+1][0]
		}
		block := text[mark[0]:end]
		span := webEPGTimeRange.FindStringSubmatch(block)
		if span == nil {
			continue
		}
		title := webEPGTitleTag.FindStringSubmatch(block)
		if title == nil {
			continue
		}
		name := unescapeWebEPG(strings.TrimSpace(title[1]))
		name = strings.TrimSpace(webEPGTitleTail.ReplaceAllString(name, ""))
		if name == "" || strings.Contains(name, webEPGPlaceholder) {
			continue
		}
		start, ok := webEPGClock(base, span[1])
		if !ok {
			continue
		}
		stop, ok := webEPGClock(base, span[2])
		if !ok {
			continue
		}
		if !stop.After(start) {
			// Ranges such as 23:30–00:10 cross midnight.
			stop = stop.Add(24 * time.Hour)
		}
		progs = append(progs, Program{Title: name, Start: start, End: stop})
	}
	return progs
}

// unescapeWebEPG decodes HTML entities until they stop changing. The page
// double-escapes some titles ("一起&amp;apos;趣&amp;apos;奥运观察"), so a single
// pass is not enough.
func unescapeWebEPG(s string) string {
	for i := 0; i < 3; i++ {
		next := html.UnescapeString(s)
		if next == s {
			break
		}
		s = next
	}
	return s
}

func webEPGClock(base time.Time, hhmm string) (time.Time, bool) {
	hhmm = strings.TrimSpace(hhmm)
	var h, m int
	if _, err := fmt.Sscanf(hhmm, "%d:%d", &h, &m); err != nil {
		return time.Time{}, false
	}
	if h < 0 || h > 24 || m < 0 || m > 59 {
		return time.Time{}, false
	}
	return base.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute), true
}