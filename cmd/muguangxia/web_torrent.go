package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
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
var btVideoExt = []string{".mp4", ".mkv", ".avi", ".mov", ".wmv", ".flv", ".ts", ".m2ts", ".rmvb", ".webm", ".m4v", ".mpg", ".mpeg", ".3gp"}

// btSubtitleExt covers sidecar subtitles that should travel with the videos
// the user picked in the resource preview.
var btSubtitleExt = []string{".srt", ".ass", ".ssa", ".sub", ".vtt", ".sup"}

func hasAnyExt(name string, exts []string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, ext := range exts {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

func isBTPlayableName(name string) bool { return hasAnyExt(name, btVideoExt) }

// btFileEntry is one file inside a parsed torrent, shown in the resource
// preview before the user decides what to stream or save.
type btFileEntry struct {
	Index int    `json:"index"`
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	Video bool   `json:"video"`
	Sub   bool   `json:"sub,omitempty"`
}

// btResource is the metadata produced by parsing a magnet or .torrent link:
// just the file list (nothing is downloaded yet).
type btResource struct {
	Hash  string        `json:"hash"`
	Title string        `json:"title"`
	Total int64         `json:"total"`
	Files []btFileEntry `json:"files"`
}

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

// btOpenResult 是打开一条 BT 资源后的本地播放信息。
type btOpenResult struct {
	StreamURL string
	Title     string
	Hash      string
	Index     int
}

// open 添加磁力任务，等拿到种子信息后返回本地可播地址。
func (b *btStreamer) open(ctx context.Context, magnet string) (btOpenResult, error) {
	return b.openAt(ctx, magnet, -1)
}

// openAt 和 open 一样，但可以指定要播种子里的哪一个文件（-1 表示自动挑最大的视频）。
func (b *btStreamer) openAt(ctx context.Context, magnet string, index int) (btOpenResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(magnet)), "magnet:") {
		return btOpenResult{}, errors.New("不是磁力链接")
	}
	if err := b.start(); err != nil {
		return btOpenResult{}, err
	}
	t, err := b.addMagnet(ctx, magnet)
	if err != nil {
		return btOpenResult{}, err
	}
	return b.preparePlayableAt(t, magnetDisplayName(magnet), index)
}

// addMagnet adds a magnet to the shared playback client, reusing a torrent
// that is already in memory (speed probing or a previous preview) and waiting
// for its metadata without starting any file download.
func (b *btStreamer) addMagnet(ctx context.Context, magnet string) (*torrent.Torrent, error) {
	if h := btihOf(magnet); h != "" {
		b.mu.Lock()
		ready := b.items[h]
		b.mu.Unlock()
		if ready != nil && ready.Info() != nil {
			return ready, nil
		}
	}
	b.mu.Lock()
	client := b.client
	b.mu.Unlock()
	t, err := client.AddMagnet(withPublicTrackers(magnet))
	if err != nil {
		return nil, errors.New("这个磁力链接无法解析：" + err.Error())
	}
	timer := time.NewTimer(75 * time.Second)
	defer timer.Stop()
	select {
	case <-t.GotInfo():
	case <-ctx.Done():
		t.Drop()
		return nil, ctx.Err()
	case <-timer.C:
		t.Drop()
		return nil, errors.New("75 秒内没连上做种节点，这个资源可能没人做种，换一条磁力试试")
	}
	return t, nil
}

// addTorrent fetches and loads a .torrent link, waiting only for metadata.
func (b *btStreamer) addTorrent(ctx context.Context, rawURL string) (*torrent.Torrent, error) {
	mi, err := fetchTorrentMeta(ctx, rawURL)
	if err != nil {
		return nil, err
	}
	hash := mi.HashInfoBytes().HexString()
	b.mu.Lock()
	existing := b.items[hash]
	client := b.client
	b.mu.Unlock()
	if existing != nil && existing.Info() != nil {
		return existing, nil
	}
	t, err := client.AddTorrent(mi)
	if err != nil {
		return nil, errors.New("这个种子文件无法加载：" + err.Error())
	}
	if t.Info() == nil {
		timer := time.NewTimer(15 * time.Second)
		select {
		case <-t.GotInfo():
			timer.Stop()
		case <-ctx.Done():
			timer.Stop()
			t.Drop()
			return nil, ctx.Err()
		case <-timer.C:
			timer.Stop()
			t.Drop()
			return nil, errors.New("种子文件缺少可用的文件信息")
		}
	}
	// 自带 tracker 的种子不用补；没有 tracker 的补上公共 tracker，否则只靠 DHT 很慢。
	meta := t.Metainfo()
	if len(meta.UpvertedAnnounceList()) == 0 {
		t.AddTrackers([][]string{btTrackers})
	}
	return t, nil
}

// inspect 解析磁力或 .torrent 链接并返回文件列表，不下载任何文件内容。
// 已解析过的种子会留在内存里，随后点「边下边播」直接复用，不用再等一次元数据。
func (b *btStreamer) inspect(ctx context.Context, raw string) (btResource, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	raw = strings.TrimSpace(raw)
	if err := b.start(); err != nil {
		return btResource{}, err
	}
	var (
		t        *torrent.Torrent
		fallback string
		err      error
	)
	switch {
	case strings.HasPrefix(strings.ToLower(raw), "magnet:?"):
		fallback = magnetDisplayName(raw)
		t, err = b.addMagnet(ctx, raw)
	case isTorrentURL(raw):
		fallback = torrentDisplayName(raw)
		t, err = b.addTorrent(ctx, raw)
	default:
		return btResource{}, errors.New("不是磁力链接或 .torrent 种子链接")
	}
	if err != nil {
		return btResource{}, err
	}
	hash := t.InfoHash().HexString()
	b.mu.Lock()
	if b.items == nil {
		b.items = make(map[string]*torrent.Torrent)
	}
	b.items[hash] = t
	b.mu.Unlock()
	title := strings.TrimSpace(t.Name())
	if title == "" {
		title = strings.TrimSpace(fallback)
	}
	res := btResource{Hash: hash, Title: title}
	for i, f := range t.Files() {
		name := f.DisplayPath()
		if name == "" {
			name = filepath.Base(f.Path())
		}
		entry := btFileEntry{
			Index: i,
			Name:  name,
			Size:  f.Length(),
			Video: isBTPlayableName(name),
			Sub:   hasAnyExt(name, btSubtitleExt),
		}
		res.Files = append(res.Files, entry)
		if entry.Size > 0 {
			res.Total += entry.Size
		}
	}
	return res, nil
}

// videoEpisodes lists every video file in a parsed torrent as a playlist in
// natural filename order, so a season pack plays through automatically.
func (b *btStreamer) videoEpisodes(hash string) []webEpisode {
	b.mu.Lock()
	t := b.items[hash]
	base := b.base
	b.mu.Unlock()
	if t == nil || t.Info() == nil || base == "" {
		return nil
	}
	type videoRef struct {
		index int
		name  string
	}
	var vids []videoRef
	for i, f := range t.Files() {
		name := f.DisplayPath()
		if name == "" {
			name = filepath.Base(f.Path())
		}
		if f.Length() <= 0 || !isBTPlayableName(name) {
			continue
		}
		vids = append(vids, videoRef{index: i, name: filepath.Base(name)})
	}
	sort.SliceStable(vids, func(i, j int) bool { return naturalLess(vids[i].name, vids[j].name) })
	eps := make([]webEpisode, 0, len(vids))
	for i, v := range vids {
		eps = append(eps, webEpisode{
			Num:  i + 1,
			Name: v.name,
			URL:  fmt.Sprintf("%s/stream/%s?i=%d", base, hash, v.index),
		})
	}
	return eps
}

// preparePlayable 挑出种子里最大的视频文件并登记到本地播放表。
func (b *btStreamer) preparePlayable(t *torrent.Torrent, fallbackTitle string) (btOpenResult, error) {
	return b.preparePlayableAt(t, fallbackTitle, -1)
}

// preparePlayableAt 登记指定文件（-1 表示自动挑最大的视频），只下要播的那一个文件。
func (b *btStreamer) preparePlayableAt(t *torrent.Torrent, fallbackTitle string, wantIndex int) (btOpenResult, error) {
	idx, err := pickTorrentFileAt(t, wantIndex)
	if err != nil {
		return btOpenResult{}, err
	}
	t.Files()[idx].Download()
	hash := t.InfoHash().HexString()
	b.mu.Lock()
	if b.items == nil {
		b.items = make(map[string]*torrent.Torrent)
	}
	b.items[hash] = t
	b.mu.Unlock()
	title := strings.TrimSpace(t.Name())
	if title == "" {
		title = strings.TrimSpace(fallbackTitle)
	}
	return btOpenResult{
		StreamURL: fmt.Sprintf("%s/stream/%s?i=%d", b.base, hash, idx),
		Title:     title,
		Hash:      hash,
		Index:     idx,
	}, nil
}

// pickTorrentFile 在种子里挑最大的视频文件，没有视频就取最大的文件。
func pickTorrentFile(t *torrent.Torrent) (int, error) {
	return pickTorrentFileAt(t, -1)
}

// pickTorrentFileAt returns want when it is a valid file index, otherwise it
// falls back to the largest video (or largest file) in the torrent.
func pickTorrentFileAt(t *torrent.Torrent, want int) (int, error) {
	files := t.Files()
	if len(files) == 0 {
		return 0, errors.New("这个种子里没有文件")
	}
	if want >= 0 && want < len(files) && files[want].Length() > 0 {
		return want, nil
	}
	best, bestSize := -1, int64(-1)
	for i, f := range files {
		name := strings.ToLower(f.DisplayPath())
		if f.Length() <= 0 || !isBTPlayableName(name) {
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
	// 播单切到下一个视频时，只给当前请求的这个文件加速下载。
	f.Download()
	w.Header().Set("Content-Type", contentTypeOf(f.DisplayPath()))
	w.Header().Set("Accept-Ranges", "bytes")
	// 顺序播放至少要提前多缓存几十秒：默认 readahead 只有几 MB，
	// 4K 原盘一会儿就把缓冲读空，mpv 会频繁卡住等下一块。
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	rd := f.NewReader()
	rd.SetReadahead(32 << 20)
	rd.SetContext(ctx)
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
