package main

import (
	"strings"
	"sync/atomic"
	"time"
)

// decodeHealth 收集 libmpv 的解码错误。整帧码流数据坏掉时 ffmpeg 会连着吐
// "h264: error while decoding MB ..." 这类 error 级日志，这是判断"画面数据
// 坏了"最可靠的信号：渲染、上传、着色器出问题都不会让解码器报错。
type decodeHealth struct {
	n     atomic.Int32
	first atomic.Int64
}

func newDecodeHealth() *decodeHealth { return &decodeHealth{} }

func (d *decodeHealth) note(level, prefix, text string) {
	if d == nil || !isDecodeErrorText(text) {
		return
	}
	if d.n.Add(1) == 1 {
		d.first.Store(time.Now().UnixNano())
	}
}

func (d *decodeHealth) count() int {
	if d == nil {
		return 0
	}
	return int(d.n.Load())
}

func (d *decodeHealth) reset() {
	if d == nil {
		return
	}
	d.n.Store(0)
	d.first.Store(0)
}

func isDecodeErrorText(s string) bool {
	if s == "" {
		return false
	}
	if strings.Contains(s, "error while decoding") {
		return true
	}
	return strings.Contains(s, "concealing ") && strings.Contains(s, " errors")
}

// 起播后的头半分钟盯解码错误：确认画面数据坏了就自救，最多三次。
const (
	pictureGuardWindow  = 30 * time.Second
	pictureGuardPoll    = 700 * time.Millisecond
	pictureGuardErrors  = 2
	pictureGuardRetries = 3
)

// watchPictureHealth 在每个新播放器上挂一次健康检查。坏帧在 ffmpeg 里会被
// error concealment 填成彩色块继续播，不报错也不停，所以只能靠解码日志发现。
func (a *app) watchPictureHealth(p mediaPlayer) {
	mp, ok := p.(*mpvMediaPlayer)
	if !ok || mp.health == nil {
		return
	}
	go func() {
		deadline := time.Now().Add(pictureGuardWindow)
		tries, seen := 0, 0
		for time.Now().Before(deadline) {
			time.Sleep(pictureGuardPoll)
			if mp.isClosed() {
				return
			}
			n := mp.health.count()
			if n <= seen {
				continue
			}
			seen = n
			if n < pictureGuardErrors {
				continue
			}
			tries++
			mp.health.reset()
			seen = 0
			a.recoverPicture(p, tries)
			if tries >= pictureGuardRetries {
				return
			}
		}
	}()
}

// recoverPicture 把画面从坏数据里救出来：点播往后跳一个 GOP（mpv 的普通
// seek 落在关键帧上，跳过去就脱离了坏掉的参考帧链），直播没法跳，只能按
// 原地址重新拉一次流。
func (a *app) recoverPicture(p mediaPlayer, attempt int) {
	run := func() {
		if a.player != p {
			return
		}
		if a.playingLive || a.playingWebLive || a.playingDirectLive {
			if a.pictureRepull >= 1 || a.playingURL == "" {
				a.status = "这条线路画面数据损坏，换条线路试试"
				a.syncNowPlaying()
				return
			}
			a.pictureRepull++
			raw, headers := a.playingURL, a.playingHeaders
			a.status = "画面数据异常，正在重新拉流"
			a.syncNowPlaying()
			go func() {
				time.Sleep(300 * time.Millisecond)
				a.dispatch(func() { a.playURL(raw, headers) })
			}()
			return
		}
		pos := p.Position()
		// 有多条线路时先换线路：源坏了换一条比在坏数据里跳更干净。
		if len(a.playingStreams) > 1 {
			next := (a.playingStreamIdx + 1) % len(a.playingStreams)
			if next != a.playingStreamIdx {
				a.switchPlayingStream(next)
				a.showPlayerOSD("画面数据异常，已换到下一条线路")
				return
			}
		}
		p.Seek(pos + time.Duration(attempt)*2*time.Second)
		a.showPlayerOSD("画面数据异常，已跳过损坏片段")
	}
	if a.dispatch != nil {
		a.dispatch(run)
		return
	}
	run()
}
