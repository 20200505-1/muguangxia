package iptv

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// The 直播大全 page on tv.cctv.com renders its 节目单 with the JSON endpoint
// below, one request per channel per day.
const (
	cctvEPGServiceID = "tvcctv"
	maxCCTVEPGBytes  = 1 << 20
)

// cctvEPGEndpoint is a variable so tests can point it at a local server.
var cctvEPGEndpoint = "https://api.cntv.cn/epg/getEpgInfoByChannelNew"

// cctvEPGIDOverrides fixes the ids whose plain "cctv<N>" form resolves to a
// different channel: "cctv9" still answers as the old CCTV-News id with an empty
// schedule, while the documentary channel lives under "cctvjilu".
var cctvEPGIDOverrides = map[string]string{
	"cctv9": "cctvjilu",
}

// CCTVEPGChannelID maps a channel name or tvg-name onto the channel id used by
// the CCTV guide ("CCTV-1 综合" -> "cctv1", "CCTV-5+ 体育赛事" -> "cctv5plus",
// "CCTV-4K 超高清" -> "cctv4k"). It returns "" for anything that is not a CCTV
// main channel, which keeps satellite, local and CGTN channels untouched.
func CCTVEPGChannelID(raw string) string {
	low := strings.ToLower(strings.TrimSpace(raw))
	idx := strings.Index(low, "cctv-")
	if idx < 0 {
		return ""
	}
	rest := low[idx+len("cctv-"):]
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i == 0 {
		return ""
	}
	num := rest[:i]
	suffix := ""
	if i < len(rest) {
		switch rest[i] {
		case '+':
			suffix = "plus"
		case 'k':
			// 4K / 8K carry the resolution as part of the id: cctv4k, cctv8k.
			j := i + 1
			for j < len(rest) && rest[j] >= '0' && rest[j] <= '9' {
				j++
			}
			suffix = rest[i:j]
		}
	}
	return cctvEPGID("cctv" + num + suffix)
}

func cctvEPGID(id string) string {
	if override, ok := cctvEPGIDOverrides[id]; ok {
		return override
	}
	return id
}

type cctvEPGChannel struct {
	ChannelName string          `json:"channelName"`
	List        []cctvEPGRecord `json:"list"`
}

type cctvEPGRecord struct {
	Title     string `json:"title"`
	StartTime int64  `json:"startTime"`
	EndTime   int64  `json:"endTime"`
}

type cctvEPGDoc struct {
	Data map[string]cctvEPGChannel `json:"data"`
}

// FetchCCTVEPG downloads the official CCTV program guide for every channel in
// channels that maps onto a cctv id, for the local day of day. Channels without
// a schedule (CGTN, satellite, local) are skipped; an error is returned only
// when nothing at all could be read.
func FetchCCTVEPG(ctx context.Context, client *http.Client, channels []Channel, day time.Time) (*EPG, error) {
	if client == nil {
		client = defaultEPGClient()
	}
	var ids []string
	seen := map[string]bool{}
	aliasOf := map[string][]string{}
	for _, ch := range channels {
		id := CCTVEPGChannelID(ch.TVGName)
		if id == "" {
			id = CCTVEPGChannelID(ch.Name)
		}
		if id == "" {
			continue
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
		for _, name := range []string{ch.TVGName, ch.Name} {
			if name = strings.TrimSpace(name); name != "" {
				aliasOf[id] = append(aliasOf[id], name)
			}
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("没有可匹配的央视频道")
	}

	guide := NewEPG()
	date := day.Local().Format("20060102")
	loaded := 0
	var firstErr error
	for _, id := range ids {
		doc, err := fetchCCTVEPGDay(ctx, client, id, date)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		rec, ok := doc.Data[id]
		if !ok {
			continue
		}
		progs := make([]Program, 0, len(rec.List))
		for _, item := range rec.List {
			title := strings.TrimSpace(html.UnescapeString(item.Title))
			if title == "" || item.StartTime <= 0 || item.EndTime <= item.StartTime {
				continue
			}
			progs = append(progs, Program{
				Title: title,
				Start: time.Unix(item.StartTime, 0),
				End:   time.Unix(item.EndTime, 0),
			})
		}
		if len(progs) == 0 {
			continue
		}
		aliases := append([]string{}, aliasOf[id]...)
		if name := strings.TrimSpace(rec.ChannelName); name != "" {
			aliases = append(aliases, name)
		}
		guide.AddChannel(id, aliases, progs)
		loaded++
	}
	if loaded == 0 {
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, fmt.Errorf("央视节目单暂无可解析内容")
	}
	return guide, nil
}

func fetchCCTVEPGDay(ctx context.Context, client *http.Client, id, date string) (*cctvEPGDoc, error) {
	q := url.Values{}
	q.Set("c", id)
	q.Set("serviceId", cctvEPGServiceID)
	q.Set("d", date)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cctvEPGEndpoint+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) Zhangping/1.0")
	req.Header.Set("Referer", "https://tv.cctv.com/live/")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("央视节目单接口返回 %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxCCTVEPGBytes))
	if err != nil {
		return nil, err
	}
	doc := &cctvEPGDoc{}
	if err := json.Unmarshal(data, doc); err != nil {
		return nil, fmt.Errorf("央视节目单格式无法解析")
	}
	if doc.Data == nil {
		return nil, fmt.Errorf("央视节目单接口无数据")
	}
	return doc, nil
}
