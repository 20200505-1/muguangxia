package main

import (
	"image"
	"time"

	mpvplayer "github.com/arixbit/mygo-player"
)

// 网页源里的贴片广告（“澳门新葡京”那种整屏横幅图）是插在流里的一个静态画面段，
// 和正片没有边界标记，播放列表里也看不出来（920 段、154 个 DISCONTINUITY，
// 广告段跟正常段没区别）。所以只能看画面：
// 每隔 0.9 秒抓一帧视频（不含字幕），连续几帧几乎一动不动、而且颜色非常艳，
// 就判定是贴片广告 —— 静音并往后跳，画面重新有变化就停下，恢复声音。
const (
	adScanEvery   = 900 * time.Millisecond
	adStillFrames = 4
	adSeekStep    = 10 * time.Second
	adSeekCap     = 180 * time.Second
	adCols        = 32
	adRows        = 18
)

// frameGrabber 由能交出当前画面像素的播放引擎实现（广告识别要看画面本身）。
type frameGrabber interface {
	GrabFrame() (*image.RGBA, error)
}

// GrabFrame 抓一帧纯画面（不含字幕、不含 UI），用于广告静止检测。
func (m *mpvMediaPlayer) GrabFrame() (*image.RGBA, error) {
	return m.p.Screenshot(mpvplayer.ScreenshotVideo)
}

type adWatcher struct {
	prev        []uint8
	still       int
	inAd        bool
	skipped     time.Duration
	lastPos     time.Duration
	savedVolume float64
	muted       bool
}

var adWatch adWatcher

// startAdWatcher 起一个长期协程，只有网页播放时才真正干活。
func (a *app) startAdWatcher() {
	go func() {
		for {
			time.Sleep(adScanEvery)
			a.scanForAd()
		}
	}()
}

// webPlayer 在 UI 线程上取当前播放器，顺手确认是不是网页播放。
func (a *app) webPlayer() mediaPlayer {
	if a.dispatch == nil {
		return nil
	}
	var p mediaPlayer
	live := false
	done := make(chan struct{})
	a.dispatch(func() {
		if !a.closed && a.playingWeb {
			p = a.player
			live = a.playingWebLive
		}
		close(done)
	})
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	if live {
		// 直播没有固定时长，往后跳会把画面的 GOP 撕开（满屏彩块），不检测。
		return nil
	}
	return p
}

func (a *app) scanForAd() {
	p := a.webPlayer()
	if p == nil || !p.Playing() {
		adWatch.reset(nil)
		return
	}
	pos := p.Position()
	dur := p.Duration()
	// 直播窗口通常几十秒、短片段也几十秒，这类时长的“静止画面”多半是演播室
	// 定机位或解码恢复中，跳过去只会把流撕坏。只在正经点播里做贴片检测。
	if dur > 0 && dur < 4*time.Minute {
		adWatch.reset(nil)
		return
	}
	if pos == adWatch.lastPos {
		// 卡缓冲或刚跳完还没出画面：不算“静止”，否则会把卡顿当广告一直跳。
		return
	}
	adWatch.lastPos = pos
	g, ok := p.(frameGrabber)
	if !ok {
		return
	}
	img, err := g.GrabFrame()
	if err != nil || img == nil {
		return
	}
	thumb := adThumb(img)
	if len(thumb) == 0 {
		return
	}
	quiet, chroma := adQuiet(adWatch.prev, thumb)
	adWatch.prev = thumb
	if quiet {
		adWatch.still++
	} else {
		adWatch.still = 0
		if adWatch.inAd {
			adWatch.finish(a, p)
		}
		return
	}
	if adWatch.still < adStillFrames || chroma < 0.20 {
		return
	}
	if dur > 0 && pos+adSeekStep >= dur {
		adWatch.finish(a, p)
		return
	}
	if adWatch.skipped >= adSeekCap {
		adWatch.finish(a, p)
		return
	}
	adWatch.begin(a, p, pos)
	p.Seek(pos + adSeekStep)
	adWatch.skipped += adSeekStep
	adWatch.still = 0
	adWatch.prev = nil
	adWatch.lastPos = 0
}

func (w *adWatcher) begin(a *app, p mediaPlayer, pos time.Duration) {
	if w.inAd {
		return
	}
	w.inAd = true
	w.skipped = 0
	w.savedVolume = p.Volume()
	if w.savedVolume > 0 {
		p.SetMuted(true)
		w.muted = true
	}
	logWebPlay("检测到贴片广告：%s，静音并跳到 %s", pos.Round(time.Second), (pos + adSeekStep).Round(time.Second))
	a.dispatch(func() {
		if !a.closed {
			a.setNotice("检测到贴片广告，自动跳过")
		}
	})
}

func (w *adWatcher) finish(a *app, p mediaPlayer) {
	if !w.inAd {
		w.reset(nil)
		return
	}
	skipped := w.skipped
	muted := w.muted
	w.inAd = false
	w.muted = false
	w.still = 0
	w.prev = nil
	w.skipped = 0
	w.lastPos = 0
	if muted {
		p.SetMuted(false)
	}
	if skipped > 0 {
		logWebPlay("跳过广告结束：共跳过 %s", skipped.Round(time.Second))
		a.dispatch(func() {
			if !a.closed {
				a.setNotice("已跳过 " + skipped.Round(time.Second).String() + " 广告")
			}
		})
	}
}

// reset 清掉检测状态；inAd 还在时先把声音恢复，避免静音卡住。
func (w *adWatcher) reset(p mediaPlayer) {
	if w.muted && p != nil {
		p.SetMuted(false)
	}
	w.inAd = false
	w.muted = false
	w.still = 0
	w.prev = nil
	w.skipped = 0
	w.lastPos = 0
}

// adThumb 把整帧压成 32x18 的取色点，够判断动没动、艳不艳。
func adThumb(img *image.RGBA) []uint8 {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 16 || h < 16 {
		return nil
	}
	out := make([]uint8, adCols*adRows*3)
	for cy := 0; cy < adRows; cy++ {
		y := b.Min.Y + (2*cy+1)*h/(2*adRows)
		for cx := 0; cx < adCols; cx++ {
			x := b.Min.X + (2*cx+1)*w/(2*adCols)
			i := img.PixOffset(x, y)
			o := (cy*adCols + cx) * 3
			out[o] = img.Pix[i]
			out[o+1] = img.Pix[i+1]
			out[o+2] = img.Pix[i+2]
		}
	}
	return out
}

// adQuiet 比较两帧缩略图：变化点很少算“静止”，并返回整体彩度（0..1）。
// 影视画面大多是低彩度的，整屏赌场横幅是高彩度，两个条件一起用才不容易误判。
func adQuiet(prev, cur []uint8) (bool, float64) {
	if len(prev) != len(cur) || len(cur) == 0 {
		return false, 0
	}
	n := len(cur) / 3
	changed := 0
	var satSum float64
	for i := 0; i < n; i++ {
		r := int(cur[i*3])
		g := int(cur[i*3+1])
		b := int(cur[i*3+2])
		mx, mn := r, r
		if g > mx {
			mx = g
		}
		if b > mx {
			mx = b
		}
		if g < mn {
			mn = g
		}
		if b < mn {
			mn = b
		}
		satSum += float64(mx-mn) / 255
		if absInt(r-int(prev[i*3])) > 10 || absInt(g-int(prev[i*3+1])) > 10 || absInt(b-int(prev[i*3+2])) > 10 {
			changed++
		}
	}
	return changed*100 <= n*4, satSum / float64(n)
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
