package main

import (
	"strconv"
	"strings"
	"time"

	"github.com/anacrolix/torrent"
)

// 磁力体检：一条片常挂十几个磁力，4K 的原盘动辄十几 G，做种的人却往往比
// 1080P 少得多，直接点“在线播放”就是等。测速先连上节点、看 peers、实下
// 几秒算出速度，再决定推荐哪条。

// btihOf 取磁力里的 info hash，作为任务标识。
func btihOf(magnet string) string {
	lower := strings.ToLower(magnet)
	i := strings.Index(lower, "urn:btih:")
	if i < 0 {
		return ""
	}
	rest := magnet[i+len("urn:btih:"):]
	if end := strings.IndexAny(rest, "&"); end >= 0 {
		rest = rest[:end]
	}
	return strings.ToLower(strings.TrimSpace(rest))
}

// probe 给一条磁力做体检；拿到的任务会留在引擎里，随后点播放直接复用，
// 不会把已下的分片丢掉重来。
func (b *btStreamer) probe(magnet string, a *app) webProbeResult {
	res := webProbeResult{Kind: "magnet", Quality: qualityOfName(magnet)}
	if err := b.start(); err != nil {
		res.Note = err.Error()
		return res
	}
	b.mu.Lock()
	client := b.client
	existing := b.items[btihOf(magnet)]
	b.mu.Unlock()

	t := existing
	if t == nil {
		added, err := client.AddMagnet(withPublicTrackers(magnet))
		if err != nil {
			res.Note = "这条磁力解析不了"
			return res
		}
		select {
		case <-added.GotInfo():
		case <-time.After(18 * time.Second):
			added.Drop()
			res.Note = "18 秒没连上做种节点"
			return res
		}
		t = added
	}
	if t.Info() == nil {
		res.Note = "种子信息还没到"
		return res
	}
	name := t.Name()
	idx, err := pickTorrentFile(t)
	if err != nil {
		res.Note = err.Error()
		return res
	}
	files := t.Files()
	f := files[idx]
	res.Size = f.Length()
	if h := heightFromName(name + " " + f.DisplayPath()); h > 0 {
		res.Height = h
		if res.Quality == "" {
			res.Quality = qualityOfName(name)
		}
	}
	f.Download()
	b.mu.Lock()
	b.items[t.InfoHash().HexString()] = t
	b.mu.Unlock()

	// 采样：刚连上的五六秒都在握手和找分片，速度没有参考价值，先丢掉，
	// 再量后 8 秒实际落盘的字节，peers 取整个过程的峰值。窗口太短会把慢热
	// 的种子判成“会卡”，所以宁可多等几秒。
	var base int64
	var measureFrom time.Time
	peers := 0
	for i := 0; i < 26; i++ {
		time.Sleep(500 * time.Millisecond)
		if st := t.Stats(); st.ActivePeers > peers {
			peers = st.ActivePeers
		}
		if i == 10 {
			base = f.BytesCompleted()
			measureFrom = time.Now()
		}
	}
	got := f.BytesCompleted() - base
	elapsed := time.Since(measureFrom).Seconds()
	if elapsed < 0.5 {
		elapsed = 0.5
	}
	res.Peers = peers
	if got <= 0 {
		res.Note = "连上了但没有数据，做种的人太少"
		return res
	}
	res.Mbps = round1(float64(got) * 8 / elapsed / 1e6)
	res.OK = true
	if res.Height > 0 {
		res.Note = streamNote(res.Height, res.Mbps)
	} else {
		res.Note = "已连上 " + itoa(peers) + " 个节点"
	}
	if res.Height >= 2160 && res.Mbps < needMbpsFor(2160) {
		res.Note = "4K 源速度不够，播放会频繁缓冲"
	}
	// 测过的种子不会一直留着：过一会儿用户还没点播放，就撤掉任务，别让
	// 面板测过的十几个资源在后台持续吃带宽。
	if a != nil {
		go b.releaseIfUnused(a, t, 100*time.Second)
	}
	return res
}

// releaseIfUnused 撤掉没被播放使用的测速任务。
func (b *btStreamer) releaseIfUnused(a *app, t *torrent.Torrent, wait time.Duration) {
	time.Sleep(wait)
	hash := t.InfoHash().HexString()
	if playing := strings.ToLower(a.playingWebStream); playing != "" && strings.Contains(playing, hash) {
		return
	}
	b.mu.Lock()
	if b.items[hash] == t {
		delete(b.items, hash)
	}
	b.mu.Unlock()
	t.Drop()
}

// qualityOfName 与前端面板的判定保持一致。
func qualityOfName(s string) string {
	h := heightFromName(s)
	switch {
	case h >= 2160:
		return "4K"
	case h >= 1080:
		return "1080P"
	case h >= 720:
		return "720P"
	case h >= 480:
		return "480P"
	}
	t := strings.ToLower(s)
	switch {
	case strings.Contains(t, "blu-ray") || strings.Contains(t, "bluray") || strings.Contains(t, "蓝光"):
		return "蓝光"
	case strings.Contains(t, "超清") || strings.Contains(t, "高清"):
		return "高清"
	}
	return "其他"
}

func itoa(v int) string {
	return strconv.Itoa(v)
}
