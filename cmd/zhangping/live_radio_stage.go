package main

import (
	"math"
	"strings"
	"time"

	"zhangping/internal/iptv"
	"github.com/egoist/mygo/ui"
)

// liveRadioNowPlaying 取正在播的广播台。只有纯音频台才走这块自绘画面：
// 有视频轨的台照旧把画面交给播放器，别在视频上盖一层动效。
func (a *app) liveRadioNowPlaying() (iptv.Channel, bool) {
	if !a.playingLive && !a.playingDirectLive {
		return iptv.Channel{}, false
	}
	i := a.live.playingChannel
	if i < 0 || i >= len(a.live.channels) {
		return iptv.Channel{}, false
	}
	ch := a.live.channels[i]
	if !liveIsRadio(ch) {
		return iptv.Channel{}, false
	}
	return ch, true
}

// liveRadioStage 是广播台播放时盖在画面上的那一层。纯音频台 mpv 只出声不
// 出画，播放器那块画布是空的，窗口看上去就是一整片黑，很像卡住了。这里画
// 一条自己刷帧的频谱，再把台名和此刻在播的节目摆出来：一眼能看出声音在走。
func (a *app) liveRadioStage(c *ui.Context, stageH float32) {
	ch, ok := a.liveRadioNowPlaying()
	if !ok {
		return
	}
	pal := paletteFor(c)
	// 暂停时频谱停在那儿不动：声音都停了还跳，会让人以为在放。
	paused := a.player != nil && !a.player.Playing()
	caption := "正在收听 · 只有声音"
	if paused {
		caption = "已暂停 · 只有声音"
	}
	compact := stageH < 260
	nameSize, capSize, barH := float32(26), float32(13), float32(54)
	if compact {
		nameSize, capSize, barH = 18, 11.5, 34
	}
	ui.Box(c.Key("live-radio-stage")).Absolute().Left(0).Right(0).Top(0).Bottom(0).PassThrough().
		Label("广播正在收听：只播放声音，画面是频谱").Children(func() {
		ui.Box(c.Key("live-radio-wash")).Fill().PassThrough().
			Draw(func(pt *ui.Painter, r ui.Rect) { paintLiveRadioWash(pt, r, paused) })
		ui.Column(c.Key("live-radio-copy")).Absolute().Left(0).Right(0).Top(0).Bottom(0).Center().Gap(10).
			PassThrough().Children(func() {
			ui.Box(c.Key("live-radio-bars")).Width(168).Height(barH).Shrink(0).PassThrough().
				Draw(func(pt *ui.Painter, r ui.Rect) { paintLiveRadioBars(pt, r, pal, paused) })
			ui.Row(c.Key("live-radio-chip")).Padding(1, 8, 3, 7).Radius(5).Gap(5).
				AlignItems(ui.Center).Background(pal.accentSoft).PassThrough().Children(func() {
				ui.Icon(c, iconVolumeHigh).Size(10, 10).TextColor(pal.accentLightText).PassThrough()
				ui.Text(c, "广播").FontSize(10.5).Bold().TextColor(pal.accentLightText).PassThrough()
			})
			ui.Text(c, strings.TrimSpace(ch.Name)).FontSize(nameSize).Bold().SingleLine().
				TextColor(pal.text).PassThrough()
			ui.Text(c, caption).FontSize(capSize).TextColor(pal.textMuted).PassThrough()
			if compact || stageH < 380 {
				return
			}
			if now := strings.TrimSpace(a.liveProgramTitleOf(ch)); now != "" {
				ui.Text(c, "正在播出："+now).FontSize(12.5).TextColor(pal.textFaint).SingleLine().PassThrough()
			}
		})
	})
}

// paintLiveRadioWash 是频谱背后的底：一块深色，中间一团随呼吸明暗的光。
// 每次画完约好下一帧，动画才连得上（ui 只在有东西要求时才重画）。
func paintLiveRadioWash(pt *ui.Painter, r ui.Rect, paused bool) {
	if r.W <= 0 || r.H <= 0 {
		return
	}
	sec := float64(pt.Now().UnixMilli()) / 1000
	breathe := 0.5 + 0.5*math.Sin(sec*2*math.Pi/5.6)
	if !paused {
		pt.After(time.Second / 30)
	}
	glow := ui.RGBA(uint8(34+18*breathe), uint8(58+26*breathe), uint8(96+34*breathe), 1)
	pt.Fill(r, ui.RGB(9, 11, 16), 0)
	pt.FillRadialGradient(r, ui.RadialGradient{
		Stops: []ui.GradientStop{
			{Color: glow, At: 0},
			{Color: ui.RGBA(16, 21, 30, 1), At: 0.55},
			{Color: ui.RGB(8, 9, 13), At: 1},
		},
	}, 0)
}

// paintLiveRadioBars 画一排高低起伏的竖条：每根条按两个不同周期的正弦叠
// 起来，看着像有人在说话，不会整齐划一地一起上下跳。
func paintLiveRadioBars(pt *ui.Painter, r ui.Rect, pal appPalette, paused bool) {
	if r.W <= 0 || r.H <= 0 {
		return
	}
	sec := float64(pt.Now().UnixMilli()) / 1000
	if !paused {
		pt.After(time.Second / 30)
	}
	const bars = 13
	barW, gap := float32(5), float32(7)
	total := float32(bars)*barW + float32(bars-1)*gap
	if total > r.W {
		barW = (r.W - float32(bars-1)*gap) / float32(bars)
		if barW < 2 {
			barW, gap = (r.W-float32(bars-1)*2)/float32(bars), 2
		}
		total = float32(bars)*barW + float32(bars-1)*gap
	}
	x := r.X + (r.W-total)/2
	base := r.Y + r.H
	for i := 0; i < bars; i++ {
		phase := float64(i) * 0.62
		wave := 0.5 + 0.5*math.Sin(sec*3.4+phase)
		wave2 := 0.5 + 0.5*math.Sin(sec*1.6+phase*1.9)
		level := 0.22 + 0.78*(wave*0.62+wave2*0.38)
		if paused {
			// 停住的时候留一排矮矮的静态条，像还没开口。
			level = 0.18 + 0.12*math.Abs(math.Sin(phase*2.7))
		}
		h := r.H * float32(level)
		if h < 3 {
			h = 3
		}
		at := x + float32(i)*(barW+gap)
		col := pal.accent
		// 两头淡一点：中间那几根是“主声”，边上像余音。
		middle := float64(bars-1) / 2
		edge := 1 - float32(math.Abs(float64(i)-middle)/middle)*0.55
		pt.Fill(ui.Rect{X: at, Y: base - h, W: barW, H: h}, col.Alpha(0.35+0.6*edge), barW/2)
	}
}
