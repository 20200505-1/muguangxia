package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/anacrolix/torrent/metainfo"
	"zhangping/internal/pan"
)

// 种子链接（.torrent）和磁力走同一套内置 BT 引擎：种子文件本身只有几十 KB，
// 先取回 metainfo 解析出文件列表，再交给本地 HTTP 服务给 mpv 边下边播。

const (
	torrentLinkUA       = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	maxTorrentFileBytes = 16 << 20
	btSpeedWarmup       = 3 * time.Second
	btSpeedWindow       = 5 * time.Second
)

// isTorrentURL 判断是不是一个 http/https 的 .torrent 种子文件链接。
func isTorrentURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	return strings.HasSuffix(strings.ToLower(strings.TrimRight(u.Path, "/")), ".torrent")
}

// torrentDisplayName 从链接路径取一个可读名字（去掉 .torrent 后缀）。
func torrentDisplayName(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Path == "" {
		return "种子文件"
	}
	base := path.Base(u.Path)
	if base == "." || base == "/" || base == "" {
		return "种子文件"
	}
	base = strings.TrimSpace(base)
	if strings.HasSuffix(strings.ToLower(base), ".torrent") {
		base = strings.TrimSpace(base[:len(base)-len(".torrent")])
	}
	if base == "" {
		return "种子文件"
	}
	return base
}

// recognizedLinkHint 给输入框下面的一行“已识别”提示，告诉用户这条链接能怎么用。
func recognizedLinkHint(raw string) string {
	link := cleanUserURL(raw)
	if link == "" {
		return ""
	}
	lower := strings.ToLower(link)
	switch {
	case extractMagnet(link) != "" || strings.HasPrefix(lower, "magnet:?"):
		return "已识别：磁力链接 · 可边下边播，也可以加入下载"
	case isTorrentURL(link):
		return "已识别：种子链接（.torrent）· 可边下边播，也可以加入下载"
	case strings.HasPrefix(lower, "ed2k://") || extractEd2k(link) != "":
		return "已识别：电驴链接 · 暂不支持直接播放或下载"
	}
	if ref, ok := pan.ParseShareURL(link); ok {
		if ref.Provider == pan.ProviderPikPak {
			return "已识别：PikPak 网盘分享 · 可在线播放或下载"
		}
		return fmt.Sprintf("已识别：%s 网盘分享 · 可在线播放或下载", ref.Provider.Label())
	}
	return ""
}

// fetchTorrentMeta 下载并校验一个 .torrent 文件。链接可能指向登录页、404 页面
// 或被重定向到 HTML，所以大小、状态码和 metainfo 解析都要卡住。
func fetchTorrentMeta(ctx context.Context, rawURL string) (*metainfo.MetaInfo, error) {
	if !isTorrentURL(rawURL) {
		return nil, errors.New("不是 .torrent 种子链接")
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("种子链接无效：" + err.Error())
	}
	req.Header.Set("User-Agent", torrentLinkUA)
	req.Header.Set("Accept", "application/x-bittorrent, application/octet-stream;q=0.9, */*;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	if u, err := url.Parse(rawURL); err == nil && u.Scheme != "" && u.Host != "" {
		req.Header.Set("Referer", u.Scheme+"://"+u.Host+"/")
	}
	resp, err := downloadHTTPClient.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, err
		}
		return nil, errors.New("下载种子文件失败：" + err.Error())
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, fmt.Errorf("种子链接拒绝访问（HTTP %d），链接可能已过期或需要登录后重新复制", resp.StatusCode)
		case http.StatusNotFound, http.StatusGone:
			return nil, fmt.Errorf("种子文件不存在（HTTP %d），链接可能已失效", resp.StatusCode)
		default:
			return nil, fmt.Errorf("下载种子文件失败：HTTP %d", resp.StatusCode)
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxTorrentFileBytes+1))
	if err != nil {
		return nil, errors.New("读取种子文件失败：" + err.Error())
	}
	if len(data) == 0 {
		return nil, errors.New("种子文件是空的，链接可能已失效")
	}
	if len(data) > maxTorrentFileBytes {
		return nil, errors.New("这个文件超过 16 MB，不像是 .torrent 种子文件")
	}
	mi, err := metainfo.Load(bytes.NewReader(data))
	if err != nil {
		return nil, errors.New("这个链接不是有效的 .torrent 种子文件（页面可能已失效或需要登录）")
	}
	if _, err := mi.UnmarshalInfo(); err != nil {
		return nil, errors.New("种子文件缺少可用的文件信息")
	}
	return mi, nil
}

// openTorrent 解析一个 .torrent 链接并登记到本地播放服务，返回可交给 mpv 的地址。
func (b *btStreamer) openTorrent(ctx context.Context, rawURL string) (btOpenResult, error) {
	return b.openTorrentAt(ctx, rawURL, -1)
}

// openTorrentAt 和 openTorrent 一样，但可以指定要播的文件索引（-1 自动挑最大的视频）。
func (b *btStreamer) openTorrentAt(ctx context.Context, rawURL string, index int) (btOpenResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !isTorrentURL(rawURL) {
		return btOpenResult{}, errors.New("不是 .torrent 种子链接")
	}
	if err := b.start(); err != nil {
		return btOpenResult{}, err
	}
	t, err := b.addTorrent(ctx, rawURL)
	if err != nil {
		return btOpenResult{}, err
	}
	return b.preparePlayableAt(t, torrentDisplayName(rawURL), index)
}

type btSpeedSample struct {
	OK       bool
	Complete bool
	Mbps     float64
	Peers    int
}

// sampleSpeed 在播放开始后采样真实的落盘速度，用来告诉用户这条 BT 流够不够。
// 先跳过 warmup（握手、找分片），再量 window 内 completed 字节增量。
func (b *btStreamer) sampleSpeed(hash string, warmup, window time.Duration) btSpeedSample {
	return b.sampleSpeedAt(hash, -1, warmup, window)
}

// sampleSpeedAt 和 sampleSpeed 一样，但量的是指定文件（index<0 时量最大的视频）。
func (b *btStreamer) sampleSpeedAt(hash string, index int, warmup, window time.Duration) btSpeedSample {
	b.mu.Lock()
	t := b.items[hash]
	b.mu.Unlock()
	if t == nil || t.Info() == nil {
		return btSpeedSample{}
	}
	idx, err := pickTorrentFileAt(t, index)
	if err != nil {
		return btSpeedSample{}
	}
	f := t.Files()[idx]
	if warmup > 0 {
		time.Sleep(warmup)
	}
	base := f.BytesCompleted()
	total := f.Length()
	peers := 0
	if st := t.Stats(); st.ActivePeers > peers {
		peers = st.ActivePeers
	}
	if total > 0 && base >= total {
		return btSpeedSample{OK: true, Complete: true, Peers: peers}
	}
	start := time.Now()
	deadline := time.NewTimer(window)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer deadline.Stop()
	defer ticker.Stop()
loop:
	for {
		select {
		case <-deadline.C:
			break loop
		case <-ticker.C:
			if st := t.Stats(); st.ActivePeers > peers {
				peers = st.ActivePeers
			}
		}
	}
	elapsed := time.Since(start).Seconds()
	if elapsed < 0.5 {
		elapsed = 0.5
	}
	got := f.BytesCompleted() - base
	if got < 0 {
		got = 0
	}
	return btSpeedSample{
		OK:       true,
		Complete: total > 0 && f.BytesCompleted() >= total,
		Mbps:     float64(got) * 8 / elapsed / 1e6,
		Peers:    peers,
	}
}

// btSpeedMessage 把采样结果翻译成播放器里的一句 OSD 提示。
func btSpeedMessage(name string, s btSpeedSample) string {
	if !s.OK {
		return ""
	}
	if s.Complete {
		return "边下边播 · 资源已缓存，可流畅播放"
	}
	speed := fmt.Sprintf("%.1f MB/s", s.Mbps/8)
	if s.Peers == 0 && s.Mbps < 0.1 {
		return "边下边播 · 暂未连上做种节点，可能卡顿"
	}
	if h := heightFromName(name); h > 0 {
		return fmt.Sprintf("边下边播 · %s · %s %s", speed, qualityOfName(name), streamNote(h, s.Mbps))
	}
	switch {
	case s.Mbps >= 8:
		return "边下边播 · " + speed + " · 速度足够正常播放"
	case s.Mbps >= 4.5:
		return "边下边播 · " + speed + " · 可流畅播放 720P"
	default:
		return "边下边播 · " + speed + " · 速度偏慢，可能卡顿"
	}
}
