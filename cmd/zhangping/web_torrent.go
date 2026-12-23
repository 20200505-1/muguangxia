package main

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/egoist/mygo"
)

// 磁力边下边播：内置一个 torrent 客户端，把种子里的视频文件用一个本地
// HTTP 服务暴露出来（支持 Range），再交给 mpv 播放。mpv 读到哪就下到哪，
// 不用等整部片子下完。

const btCacheDirName = "bt-cache"

// btVideoExt 用来在种子里挑出要播放的文件：优先最大的视频文件。
var btVideoExt = []string{".mp4", ".mkv", ".avi", ".mov", ".wmv", ".flv", ".ts", ".m2ts", ".rmvb", ".webm"}

// btTrackers 是站点给的磁力通常不带 tracker 时补上的公共 tracker。DHT 在
// 国内常被 UDP 限制，只靠 DHT 经常几分钟都连不上一个节点，加上 HTTP/UDP
// tracker 后实测 1.8 秒就能拿到种子信息。
var btTrackers = []string{
	"udp://tracker.opentrackr.org:1337/announce",
	"udp://open.tracker.cl:1337/announce",
	"udp://tracker.torrent.eu.org:451/announce",
	"udp://exodus.desync.com:6969/announce",
	"udp://tracker.openbittorrent.com:6969/announce",
	"udp://open.demonii.com:1337/announce",
	"udp://opentracker.io:6969/announce",
	"http://tracker.opentrackr.org:1337/announce",
}

// withPublicTrackers 给不带 tracker 的磁力补上公共 tracker。
func withPublicTrackers(magnet string) string {
	lower := strings.ToLower(magnet)
	if strings.Contains(lower, "&tr=") || strings.Contains(lower, "?tr=") {
		return magnet
	}
	sep := "&"
	if !strings.Contains(magnet, "?") {
		sep = "?"
	}
	var sb strings.Builder
	sb.WriteString(magnet)
	for _, tr := range btTrackers {
		sb.WriteString(sep + "tr=" + url.QueryEscape(tr))
		sep = "&"
	}
	return sb.String()
}

// btStreamer 管一个 torrent 客户端和一个本地播放服务，进程内只建一次。
type btStreamer struct {
	mu     sync.Mutex
	client *torrent.Client
	srv    *http.Server
	base   string
	dir    string
	items  map[string]*torrent.Torrent
	ready  map[string]bool
}

// open 添加磁力任务，等拿到种子信息后返回本地可播地址。
func (b *btStreamer) open(magnet string) (string, error) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(magnet)), "magnet:") {
		return "", errors.New("不是磁力链接")
	}
	if err := b.start(); err != nil {
		return "", err
	}
	b.mu.Lock()
	client := b.client
	b.mu.Unlock()

	// 测速时已经把这条磁力加进引擎了，直接复用，别丢下已下的分片重来。
	if h := btihOf(magnet); h != "" {
		b.mu.Lock()
		ready := b.items[h]
		b.mu.Unlock()
		if ready != nil && ready.Info() != nil {
			if idx, err := pickTorrentFile(ready); err == nil {
				files := ready.Files()
				files[idx].Download()
				return fmt.Sprintf("%s/stream/%s?i=%d", b.base, h, idx), nil
			}
		}
	}

	t, err := client.AddMagnet(withPublicTrackers(magnet))
	if err != nil {
		return "", errors.New("这个磁力链接无法解析：" + err.Error())
	}
	select {
	case <-t.GotInfo():
	case <-time.After(75 * time.Second):
		t.Drop()
		return "", errors.New("75 秒内没连上做种节点，这个资源可能没人做种，换一条磁力试试")
	}
	idx, err := pickTorrentFile(t)
	if err != nil {
		t.Drop()
		return "", err
	}
	f := t.Files()[idx]
	// 只下要播的那一个文件，其余文件不动。
	t.Files()[idx].Download()
	b.mu.Lock()
	b.items[t.InfoHash().HexString()] = t
	b.mu.Unlock()
	url := fmt.Sprintf("%s/stream/%s?i=%d", b.base, t.InfoHash().HexString(), idx)
	_ = f
	return url, nil
}

// pickTorrentFile 在种子里挑最大的视频文件，没有视频就取最大的文件。
func pickTorrentFile(t *torrent.Torrent) (int, error) {
	files := t.Files()
	if len(files) == 0 {
		return 0, errors.New("这个种子里没有文件")
	}
	best, bestSize := -1, int64(-1)
	for i, f := range files {
		name := strings.ToLower(f.DisplayPath())
		if f.Length() <= 0 {
			continue
		}
		video := false
		for _, ext := range btVideoExt {
			if strings.HasSuffix(name, ext) {
				video = true
				break
			}
		}
		if !video {
			continue
		}
		if f.Length() > bestSize {
			best, bestSize = i, f.Length()
		}
	}
	if best >= 0 {
		return best, nil
	}
	for i, f := range files {
		if f.Length() > bestSize {
			best, bestSize = i, f.Length()
		}
	}
	if best < 0 {
		return 0, errors.New("这个种子里没有可播放的文件")
	}
	return best, nil
}

// start 懒启动客户端和本地服务，端口用系统分配的空闲端口。
func (b *btStreamer) start() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.client != nil {
		return nil
	}
	dir := b.dir
	if dir == "" {
		base, err := mygo.App.Path(mygo.PathUserData)
		if err != nil {
			return errors.New("找不到缓存目录：" + err.Error())
		}
		dir = filepath.Join(base, btCacheDirName)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return errors.New("无法创建缓存目录：" + err.Error())
	}
	cfg := torrent.NewDefaultClientConfig()
	cfg.DataDir = dir
	cfg.Seed = false
	cfg.ListenPort = 0
	cfg.NoDefaultPortForwarding = true
	cfg.DisableIPv6 = true
	client, err := torrent.NewClient(cfg)
	if err != nil {
		return errors.New("BT 引擎启动失败：" + err.Error())
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		client.Close()
		return errors.New("本地播放端口占用：" + err.Error())
	}
	b.client = client
	b.dir = dir
	b.items = make(map[string]*torrent.Torrent)
	b.ready = make(map[string]bool)
	b.base = "http://" + ln.Addr().String()
	b.srv = &http.Server{Handler: http.HandlerFunc(b.serve)}
	go func() {
		_ = b.srv.Serve(ln)
	}()
	return nil
}

// serve 把种子里的文件按 Range 请求发出去，读到哪下载到哪。
func (b *btStreamer) serve(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/stream/") {
		http.NotFound(w, r)
		return
	}
	hash := strings.TrimPrefix(r.URL.Path, "/stream/")
	b.mu.Lock()
	t := b.items[hash]
	b.mu.Unlock()
	if t == nil {
		http.Error(w, "任务不存在", http.StatusNotFound)
		return
	}
	idx := 0
	if v := r.URL.Query().Get("i"); v != "" {
		fmt.Sscanf(v, "%d", &idx)
	}
	files := t.Files()
	if idx < 0 || idx >= len(files) {
		http.Error(w, "文件不存在", http.StatusNotFound)
		return
	}
	f := files[idx]
	w.Header().Set("Content-Type", contentTypeOf(f.DisplayPath()))
	w.Header().Set("Accept-Ranges", "bytes")
	rd := f.NewReader()
	defer rd.Close()
	http.ServeContent(w, r, filepath.Base(f.DisplayPath()), time.Time{}, rd)
}

// contentTypeOf 给 mpv 一个明确的类型，避免它靠探测多等一轮。
func contentTypeOf(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4":
		return "video/mp4"
	case ".mkv":
		return "video/x-matroska"
	case ".webm":
		return "video/webm"
	case ".ts", ".m2ts":
		return "video/mp2t"
	case ".avi":
		return "video/x-msvideo"
	case ".flv":
		return "video/x-flv"
	default:
		return "application/octet-stream"
	}
}

// close 在程序退出时收拾干净。
func (b *btStreamer) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.srv != nil {
		_ = b.srv.Close()
	}
	if b.client != nil {
		b.client.Close()
	}
	b.client = nil
	b.items = nil
}