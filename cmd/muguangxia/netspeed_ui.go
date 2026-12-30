package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
)

type netSpeedState struct {
	running      bool
	phase        netSpeedPhase
	status       string
	err          string
	pingMs       float64
	jitterMs     float64
	lossPct      float64
	downloadMbps float64
	uploadMbps   float64
	currentMbps  float64

	overallProgress float64
	phaseProgress   float64
	downSamples     []float64
	upSamples       []float64

	info   netSpeedInfo
	server string

	history       []netSpeedResult
	historyLoaded bool
	historyErr    string

	runID      uint64
	cancel     context.CancelFunc
	startedAt  time.Time
	finishedAt time.Time
}

// openNetSpeed 打开网络测速页；返回键会自动停止仍在进行的测速。
func (a *app) openNetSpeed() {
	if !a.netSpeed.historyLoaded {
		a.loadNetSpeedHistory()
	}
	if strings.TrimSpace(a.netSpeed.server) == "" {
		a.netSpeed.server = netSpeedOfficialServerName
	}
	if strings.TrimSpace(a.netSpeed.info.Server) == "" {
		a.netSpeed.info.Server = netSpeedOfficialServerName
	}
	if !a.netSpeed.running && a.netSpeed.phase == netSpeedIdle {
		a.netSpeed.status = "点「开始测速」自动选择最优信通院官方节点，测量延迟、抖动、丢包、下载和上传；全程约 20 秒。"
	}
	a.push(routeNetSpeed)
}

func (a *app) leaveNetSpeed() {
	if a.netSpeed.cancel != nil {
		a.netSpeed.cancel()
		a.netSpeed.cancel = nil
	}
	if a.netSpeed.running {
		a.netSpeed.running = false
		a.netSpeed.phase = netSpeedCanceled
		a.netSpeed.status = "已取消测速"
		a.netSpeed.runID++
	}
}

func (a *app) startNetSpeed() {
	if a.netSpeed.running {
		return
	}
	if a.netSpeed.cancel != nil {
		a.netSpeed.cancel()
		a.netSpeed.cancel = nil
	}
	st := &a.netSpeed
	st.runID++
	id := st.runID
	ctx, cancel := context.WithCancel(context.Background())
	st.cancel = cancel
	st.running = true
	st.phase = netSpeedLatency
	st.err = ""
	st.status = "正在准备测速…"
	st.pingMs, st.jitterMs, st.lossPct = 0, 0, 0
	st.downloadMbps, st.uploadMbps = 0, 0
	st.currentMbps = 0
	st.overallProgress = 0
	st.phaseProgress = 0
	st.downSamples = nil
	st.upSamples = nil
	st.startedAt = time.Now()
	st.finishedAt = time.Time{}
	st.info = netSpeedInfo{Server: netSpeedOfficialServerName}
	st.server = netSpeedOfficialServerName
	if !st.historyLoaded {
		a.loadNetSpeedHistory()
	}

	go func() {
		defer cancel()
		cfg := newNetSpeedConfig()
		res, err := runNetSpeedTest(ctx, cfg, netSpeedCallbacks{
			OnUpdate: func(u netSpeedUpdate) {
				a.dispatchUI(func() {
					if a.closed || a.netSpeed.runID != id {
						return
					}
					a.applyNetSpeedUpdate(u)
				})
			},
			OnInfo: func(info netSpeedInfo) {
				a.dispatchUI(func() {
					if a.closed || a.netSpeed.runID != id {
						return
					}
					a.applyNetSpeedInfo(info)
				})
			},
		})
		a.dispatchUI(func() {
			if a.closed || a.netSpeed.runID != id {
				return
			}
			a.finishNetSpeed(res, err)
		})
	}()
}

func (a *app) stopNetSpeed() {
	if a.netSpeed.cancel != nil {
		a.netSpeed.cancel()
		a.netSpeed.cancel = nil
	}
	if a.netSpeed.running {
		a.netSpeed.running = false
		a.netSpeed.phase = netSpeedCanceled
		a.netSpeed.status = "已取消测速"
		a.netSpeed.runID++
	}
}

func (a *app) applyNetSpeedUpdate(u netSpeedUpdate) {
	st := &a.netSpeed
	st.phase = u.Phase
	if u.Status != "" {
		st.status = u.Status
	}
	st.overallProgress = u.OverallProgress
	st.phaseProgress = u.PhaseProgress
	if u.CurrentMbps > 0 || u.Phase == netSpeedLatency {
		st.currentMbps = u.CurrentMbps
	}
	if u.PingMs > 0 {
		st.pingMs = u.PingMs
	}
	if u.JitterMs > 0 {
		st.jitterMs = u.JitterMs
	}
	if u.LossPct > 0 || u.Phase == netSpeedLatency || u.Phase == netSpeedDownload || u.Phase == netSpeedUpload || u.Phase == netSpeedDone {
		st.lossPct = u.LossPct
	}
	if u.DownloadMbps > 0 || u.Phase == netSpeedDownload || u.Phase == netSpeedUpload || u.Phase == netSpeedDone {
		st.downloadMbps = u.DownloadMbps
	}
	if u.UploadMbps > 0 || u.Phase == netSpeedUpload || u.Phase == netSpeedDone {
		st.uploadMbps = u.UploadMbps
	}
	if u.DownSamples != nil {
		st.downSamples = append(st.downSamples[:0], u.DownSamples...)
	}
	if u.UpSamples != nil {
		st.upSamples = append(st.upSamples[:0], u.UpSamples...)
	}
}

func (a *app) applyNetSpeedInfo(info netSpeedInfo) {
	st := &a.netSpeed
	if info.Server == "" {
		info.Server = netSpeedOfficialServerName
	}
	st.info = info
	st.server = info.Server
	// 信息有时比测速完成得晚；把刚写入历史的那条补全。
	if st.phase == netSpeedDone && len(st.history) > 0 {
		rec := &st.history[0]
		if rec.Server == "" || rec.Server == netSpeedOfficialServerName || rec.Server == netSpeedDefaultServerName {
			rec.Server = info.Server
		}
		if rec.Location == "" {
			rec.Location = info.Location
		}
		if rec.ISP == "" {
			rec.ISP = info.ISP
		}
		a.saveNetSpeedHistory()
	}
}

func (a *app) finishNetSpeed(res netSpeedResult, err error) {
	st := &a.netSpeed
	st.cancel = nil
	st.running = false
	st.finishedAt = time.Now()
	if err != nil {
		if errors.Is(err, context.Canceled) {
			st.phase = netSpeedCanceled
			st.status = "已取消测速"
			return
		}
		st.phase = netSpeedFailed
		st.err = netSpeedFriendlyError(err)
		st.status = "测速失败：" + st.err
		return
	}
	st.phase = netSpeedDone
	st.err = ""
	st.overallProgress = 1
	st.phaseProgress = 1
	st.pingMs = res.PingMs
	st.jitterMs = res.JitterMs
	st.lossPct = res.LossPct
	st.downloadMbps = res.DownloadMbps
	st.uploadMbps = res.UploadMbps
	st.currentMbps = res.DownloadMbps
	st.status = netSpeedSummaryText(res.DownloadMbps, res.UploadMbps, res.PingMs, res.JitterMs)
	if res.Server == "" || res.Server == netSpeedOfficialServerName || res.Server == netSpeedDefaultServerName {
		if st.info.Server != "" {
			res.Server = st.info.Server
		}
	}
	if res.Server == "" {
		res.Server = netSpeedOfficialServerName
	}
	if res.Location == "" {
		res.Location = st.info.Location
	}
	if res.ISP == "" {
		res.ISP = st.info.ISP
	}
	st.history = append([]netSpeedResult{res}, st.history...)
	if len(st.history) > netSpeedHistoryLimit {
		st.history = st.history[:netSpeedHistoryLimit]
	}
	a.saveNetSpeedHistory()
}

func (a *app) clearNetSpeedHistory() {
	a.netSpeed.history = nil
	a.netSpeed.historyErr = ""
	a.saveNetSpeedHistory()
}

type netSpeedMetric struct {
	label      string
	value      string
	unit       string
	rating     string
	ratingTone ui.Color
	detail     string
	color      ui.Color
	big        bool
}

func netSpeedMetricTile(c *ui.Context, p appPalette, m netSpeedMetric) {
	padV, valueSize, labelSize := float32(12), float32(21), float32(11.5)
	if m.big {
		padV, valueSize, labelSize = 13, 26, 12
	}
	card := ui.Column(c).Grow(1).MinWidth(0).Padding(13, padV).Gap(3).Radius(12).
		Background(p.surfaceInner).Border(1, p.divider)
	card.Children(func() {
		ui.Text(c, m.label).FontSize(labelSize).TextColor(p.textFaint)
		ui.Row(c).AlignItems(ui.Center).Gap(5).Children(func() {
			ui.Text(c, m.value).FontSize(valueSize).Bold().TextColor(m.color)
			ui.Text(c, m.unit).FontSize(11).TextColor(p.textFaint)
		})
		ui.Row(c).AlignItems(ui.Center).Gap(5).Children(func() {
			if m.rating != "" && m.rating != "—" {
				ui.Box(c).Size(5, 5).Radius(3).Background(m.ratingTone)
			}
			ui.Text(c, m.rating).FontSize(10.5).TextColor(m.ratingTone).Shrink(0)
			if m.detail != "" {
				ui.Text(c, "· "+m.detail).FontSize(10.5).TextColor(p.textFaint).Grow(1).MinWidth(0).SingleLine()
			}
		})
	})
}

func netSpeedRatingTone(p appPalette, rating string) ui.Color {
	switch rating {
	case "优秀":
		return p.successText
	case "良好":
		return p.accent
	case "一般":
		return p.gold
	case "较差":
		return p.dangerText
	default:
		return p.textFaint
	}
}

// netSpeedDownRating / netSpeedUpRating 参考 Speed Test World 的评级分档：
// 下载 ≥100 Mbps、上传 ≥50 Mbps 为优秀；延迟 <20 ms、抖动 <5 ms 为优秀。
func netSpeedDownRating(mbps float64) string {
	switch {
	case mbps <= 0:
		return "—"
	case mbps >= 100:
		return "优秀"
	case mbps >= 50:
		return "良好"
	case mbps >= 20:
		return "一般"
	default:
		return "较差"
	}
}

func netSpeedUpRating(mbps float64) string {
	switch {
	case mbps <= 0:
		return "—"
	case mbps >= 50:
		return "优秀"
	case mbps >= 20:
		return "良好"
	case mbps >= 10:
		return "一般"
	default:
		return "较差"
	}
}

func netSpeedPingRating(ms float64) string {
	switch {
	case ms <= 0:
		return "—"
	case ms < 20:
		return "优秀"
	case ms < 50:
		return "良好"
	case ms < 300:
		return "一般"
	default:
		return "较差"
	}
}

func netSpeedJitterRating(ms float64) string {
	switch {
	case ms <= 0:
		return "—"
	case ms < 5:
		return "优秀"
	case ms < 15:
		return "良好"
	case ms < 30:
		return "一般"
	default:
		return "较差"
	}
}

func netSpeedLossRating(pct float64) string {
	switch {
	case pct <= 0.05:
		return "优秀"
	case pct <= 0.5:
		return "良好"
	case pct <= 2:
		return "一般"
	default:
		return "较差"
	}
}

// netSpeedTransferSeconds 按十进制单位推算传输耗时：bytes × 8 ÷ (Mbps × 1e6)。
func netSpeedTransferSeconds(mbps, bytes float64) float64 {
	if mbps <= 0 || bytes <= 0 || math.IsNaN(mbps) || math.IsInf(mbps, 0) {
		return 0
	}
	return bytes * 8 / (mbps * 1e6)
}

func formatNetSpeedTransferTime(seconds float64) string {
	if seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return "—"
	}
	switch {
	case seconds < 0.1:
		return "< 0.1 秒"
	case seconds < 1:
		return fmt.Sprintf("%.2f 秒", seconds)
	case seconds < 10:
		return fmt.Sprintf("%.1f 秒", seconds)
	case seconds < 60:
		return fmt.Sprintf("%.0f 秒", seconds)
	case seconds < 3600:
		minutes := int(seconds / 60)
		secs := int(math.Round(seconds - float64(minutes)*60))
		if secs >= 60 {
			minutes++
			secs = 0
		}
		if secs == 0 {
			return fmt.Sprintf("%d 分钟", minutes)
		}
		return fmt.Sprintf("%d 分 %d 秒", minutes, secs)
	default:
		hours := int(seconds / 3600)
		mins := int(math.Round((seconds - float64(hours)*3600) / 60))
		if mins >= 60 {
			hours++
			mins = 0
		}
		if mins == 0 {
			return fmt.Sprintf("%d 小时", hours)
		}
		return fmt.Sprintf("%d 小时 %d 分钟", hours, mins)
	}
}

func netSpeedStepOrder(phase netSpeedPhase) int {
	switch phase {
	case netSpeedLatency:
		return 1
	case netSpeedDownload:
		return 2
	case netSpeedUpload:
		return 3
	case netSpeedDone:
		return 4
	default:
		return 0
	}
}

func netSpeedStepPill(c *ui.Context, p appPalette, label string, step int, phase netSpeedPhase) {
	active := netSpeedStepOrder(phase) == step
	done := netSpeedStepOrder(phase) > step
	bg := p.surfaceSubtle
	border := p.divider
	fg := p.textFaint
	switch {
	case active:
		bg, border, fg = p.accentSoft, p.accentBorder, p.accent
	case done:
		bg, border, fg = p.successSoft, p.successBorder, p.successText
	}
	ui.Row(c).Padding(4, 10).Radius(999).Background(bg).Border(1, border).Children(func() {
		ui.Text(c, label).FontSize(11).TextColor(fg)
		if done {
			ui.Text(c, "✓").FontSize(11).TextColor(fg)
		}
	})
}

func (a *app) netSpeedView(c *ui.Context) {
	p := paletteFor(c)
	st := &a.netSpeed
	if !st.historyLoaded {
		a.loadNetSpeedHistory()
	}
	ui.Scroll(c).Key("netspeed-scroll").Label("网络测速").Fill().Gap(14).
		ScrollbarStyle(appScrollbar).Children(func() {
		ui.Column(c).Key("netspeed-body").FillWidth().AlignItems(ui.Center).
			Padding(0, scrollGutter, 0, 0).Gap(14).Children(func() {
			a.netSpeedHeroCard(c, p, st)
			a.netSpeedGuideCard(c, p)
			a.netSpeedHistoryCard(c, p, st)
			a.netSpeedAboutCard(c, p)
		})
	})
}

func netSpeedBadge(c *ui.Context, p appPalette, label string, dot ui.Color) {
	row := ui.Row(c).Padding(5, 10).Radius(999).Background(p.surfaceSubtle).Border(1, p.divider).Gap(5)
	row.Children(func() {
		if dot.A > 0 {
			ui.Box(c).Size(7, 7).Radius(4).Background(dot)
		}
		ui.Text(c, label).FontSize(11).TextColor(p.textMuted)
	})
}

func (a *app) netSpeedHeroCard(c *ui.Context, p appPalette, st *netSpeedState) {
	card := ui.Column(c).Key("netspeed-card").FillWidth().MaxWidth(1000).Padding(20).Gap(14).Radius(16)
	applyPane(card, p, p.surfaceMat)
	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
				ui.Text(c, "网络测速").FontSize(18).Bold()
				ui.Text(c, "接入中国信通院「全球网测」官方节点，自动探测并选择最优节点；覆盖延迟、抖动、丢包、下载与上传。").FontSize(12).TextColor(p.textFaint).Wrap()
			})
			ui.Row(c).Gap(8).Shrink(0).Children(func() {
				netSpeedBadge(c, p, "信通院官方节点", p.success)
				netSpeedBadge(c, p, "自动选优 · 加密存储", ui.Color{})
			})
		})

		ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(18).Children(func() {
			a.netSpeedGaugeColumn(c, p, st)
			a.netSpeedSummaryColumn(c, p, st)
		})

		a.netSpeedChartsRow(c, p, st)
		netSpeedTransferCard(c, p, st)
		a.netSpeedInfoBox(c, p, st)
	})
}

func (a *app) netSpeedGaugeColumn(c *ui.Context, p appPalette, st *netSpeedState) {
	value := st.currentMbps
	if st.phase == netSpeedDone {
		value = st.downloadMbps
	}
	scale := netSpeedGaugeMax(value, st.downloadMbps, st.uploadMbps, netSpeedPeak(st.downSamples), netSpeedPeak(st.upSamples))
	ui.Column(c).Width(332).Shrink(0).AlignItems(ui.Center).Gap(8).Children(func() {
		gauge := ui.Box(c.Key("netspeed-gauge")).FillWidth().Height(228).PassThrough().
			Draw(netSpeedGaugeDraw(p, value, scale))
		gauge.Children(func() {
			ui.Column(c).Absolute().Top(132).Left(0).Right(0).AlignItems(ui.Center).Gap(1).PassThrough().Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(5).PassThrough().Children(func() {
					ui.Text(c, formatNetSpeedValue(value)).FontSize(38).Bold().TextColor(p.text)
					ui.Text(c, "Mbps").FontSize(12).TextColor(p.textMuted)
				})
				ui.Text(c, netSpeedGaugeCaption(st)).FontSize(11).TextColor(p.textFaint)
			})
		})

		ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
			netSpeedStepPill(c, p, "延迟", 1, st.phase)
			netSpeedStepPill(c, p, "下载", 2, st.phase)
			netSpeedStepPill(c, p, "上传", 3, st.phase)
		})

		var btn ui.Element
		if st.running {
			btn = glassButton(c, "停止测速").Padding(9, 30)
		} else {
			label := "开始测速"
			if st.phase == netSpeedDone {
				label = "重新测速"
			}
			btn = primaryButton(c, label).Padding(9, 30)
		}
		if btn.Clicked() {
			if st.running {
				a.stopNetSpeed()
			} else {
				a.startNetSpeed()
			}
		}
		hint := "测速过程中请尽量保持网络空闲"
		switch {
		case st.running:
			hint = "正在测速，可随时点「停止测速」取消"
		case st.phase == netSpeedDone:
			hint = "结果已加密保存到本机测速记录"
		}
		ui.Text(c, hint).FontSize(11).TextColor(p.textFaint).SingleLine()
	})
}

func netSpeedGaugeCaption(st *netSpeedState) string {
	switch st.phase {
	case netSpeedLatency:
		return "正在测量延迟、抖动与丢包"
	case netSpeedDownload:
		return "实时下载速度"
	case netSpeedUpload:
		return "实时上传速度"
	case netSpeedDone:
		return "最终下载速度"
	case netSpeedCanceled:
		return "测速已取消"
	case netSpeedFailed:
		return "测速失败"
	default:
		return "点击下方按钮开始"
	}
}

func netSpeedPeak(samples []float64) float64 {
	var peak float64
	for _, v := range samples {
		if v > peak {
			peak = v
		}
	}
	return peak
}

func (a *app) netSpeedSummaryColumn(c *ui.Context, p appPalette, st *netSpeedState) {
	latency, jitter, loss, down, up := "—", "—", "—", "—", "—"
	downRating, upRating := "—", "—"
	pingRating, jitterRating, lossRating := "—", "—", "—"
	downDetail, upDetail := "4 路并发下行", "3 路并发上行"
	if st.pingMs > 0 {
		latency = formatNetSpeedMs(st.pingMs)
		pingRating = netSpeedPingRating(st.pingMs)
	}
	if st.jitterMs > 0 {
		jitter = formatNetSpeedMs(st.jitterMs)
		jitterRating = netSpeedJitterRating(st.jitterMs)
	}
	if st.pingMs > 0 {
		loss = fmt.Sprintf("%.1f", st.lossPct)
		lossRating = netSpeedLossRating(st.lossPct)
	}
	if st.downloadMbps > 0 {
		down = formatNetSpeedValue(st.downloadMbps)
		downRating = netSpeedDownRating(st.downloadMbps)
		downDetail = formatNetSpeedMBps(st.downloadMbps)
	}
	if st.uploadMbps > 0 {
		up = formatNetSpeedValue(st.uploadMbps)
		upRating = netSpeedUpRating(st.uploadMbps)
		upDetail = formatNetSpeedMBps(st.uploadMbps)
	}
	ui.Column(c).Grow(1).MinWidth(280).Gap(10).Children(func() {
		ui.Row(c).FillWidth().Gap(10).Children(func() {
			netSpeedMetricTile(c, p, netSpeedMetric{
				label: "下载 DOWNLOAD", value: down, unit: "Mbps", big: true,
				rating: downRating, ratingTone: netSpeedRatingTone(p, downRating),
				detail: downDetail, color: p.accent,
			})
			netSpeedMetricTile(c, p, netSpeedMetric{
				label: "上传 UPLOAD", value: up, unit: "Mbps", big: true,
				rating: upRating, ratingTone: netSpeedRatingTone(p, upRating),
				detail: upDetail, color: p.gold,
			})
		})
		ui.Row(c).FillWidth().Gap(10).Children(func() {
			netSpeedMetricTile(c, p, netSpeedMetric{
				label: "延迟", value: latency, unit: "ms",
				rating: pingRating, ratingTone: netSpeedRatingTone(p, pingRating),
				detail: "TCP 握手中位数", color: p.text,
			})
			netSpeedMetricTile(c, p, netSpeedMetric{
				label: "抖动", value: jitter, unit: "ms",
				rating: jitterRating, ratingTone: netSpeedRatingTone(p, jitterRating),
				detail: "相邻样本波动", color: p.text,
			})
			netSpeedMetricTile(c, p, netSpeedMetric{
				label: "丢包", value: loss, unit: "%",
				rating: lossRating, ratingTone: netSpeedRatingTone(p, lossRating),
				detail: "延迟阶段统计", color: p.text,
			})
		})

		ui.Column(c).FillWidth().Gap(7).Padding(12, 13).Radius(12).Background(p.surfaceSubtle).Border(1, p.divider).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Text(c, st.phase.label()).FontSize(12.5).Bold().TextColor(p.text).Grow(1)
				ui.Text(c, fmt.Sprintf("%d%%", int(math.Round(float64(clampUnit(float32(st.overallProgress)))*100)))).FontSize(11.5).TextColor(p.textMuted)
			})
			ui.Progress(c, float64(clampUnit(float32(st.overallProgress)))).Height(4).FillWidth().Label("测速进度")
			status := st.status
			if status == "" {
				status = " "
			}
			ui.Text(c, status).FontSize(11.5).TextColor(p.textMuted).Wrap()
			if st.err != "" {
				ui.Text(c, st.err).FontSize(11.5).TextColor(p.dangerText).Wrap()
			}
		})
	})
}

func (a *app) netSpeedChartsRow(c *ui.Context, p appPalette, st *netSpeedState) {
	ui.Row(c).FillWidth().Gap(12).Children(func() {
		netSpeedTrendCard(c, p, "下载速度走势", "netspeed-chart-down", st.downSamples, p.accent)
		netSpeedTrendCard(c, p, "上传速度走势", "netspeed-chart-up", st.upSamples, p.gold)
	})
}

func netSpeedTrendCard(c *ui.Context, p appPalette, title, key string, samples []float64, color ui.Color) {
	card := ui.Column(c).Grow(1).MinWidth(0).Padding(14, 14).Gap(8).Radius(12).
		Background(p.surfaceInner).Border(1, p.divider)
	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(7).Children(func() {
			ui.Box(c).Size(8, 8).Radius(4).Background(color)
			ui.Text(c, title).FontSize(13).Bold().Grow(1)
			ui.Text(c, "Mbps").FontSize(10.5).TextColor(p.textFaint)
		})
		chart := ui.Box(c.Key(key)).FillWidth().Height(130).PassThrough().
			Draw(netSpeedTrendDraw(p, samples, color))
		chart.Children(func() {
			if len(samples) == 0 {
				ui.Column(c).Absolute().Fill().AlignItems(ui.Center).Justify(ui.Center).PassThrough().Children(func() {
					ui.Text(c, "开始测速后显示实时走势").FontSize(11.5).TextColor(p.textFaint)
				})
			}
		})
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			if len(samples) > 0 {
				peak := netSpeedPeak(samples)
				latest := samples[len(samples)-1]
				ui.Text(c, "峰值 "+formatNetSpeedValue(peak)+" Mbps").FontSize(10.5).TextColor(p.textFaint)
				ui.Text(c, "最新 "+formatNetSpeedValue(latest)+" Mbps").FontSize(10.5).TextColor(p.textFaint).Grow(1).TextAlign(ui.End)
			} else {
				ui.Text(c, "实时采样").FontSize(10.5).TextColor(p.textFaint)
			}
		})
	})
}

func netSpeedTransferCard(c *ui.Context, p appPalette, st *netSpeedState) {
	downText, upText := "—", "—"
	downNote, upNote := "开始测速后估算", "开始测速后估算"
	if st.downloadMbps > 0 {
		downText = formatNetSpeedTransferTime(netSpeedTransferSeconds(st.downloadMbps, 1e9))
		downNote = fmt.Sprintf("按下载 %s Mbps 计算", formatNetSpeedValue(st.downloadMbps))
	}
	if st.uploadMbps > 0 {
		upText = formatNetSpeedTransferTime(netSpeedTransferSeconds(st.uploadMbps, 100e6))
		upNote = fmt.Sprintf("按上传 %s Mbps 计算", formatNetSpeedValue(st.uploadMbps))
	}
	box := ui.Column(c).FillWidth().Padding(14, 15).Gap(10).Radius(12).
		Background(p.surfaceInner).Border(1, p.divider)
	box.Children(func() {
		ui.Text(c, "传输时间估算").FontSize(13).Bold()
		ui.Row(c).FillWidth().Gap(28).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
				ui.Text(c, "下载 1 GB 文件").FontSize(11.5).TextColor(p.textFaint)
				ui.Text(c, downText).FontSize(23).Bold().TextColor(p.text)
				ui.Text(c, downNote).FontSize(10.5).TextColor(p.textFaint).SingleLine()
			})
			ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
				ui.Text(c, "上传 100 MB 文件").FontSize(11.5).TextColor(p.textFaint)
				ui.Text(c, upText).FontSize(23).Bold().TextColor(p.text)
				ui.Text(c, upNote).FontSize(10.5).TextColor(p.textFaint).SingleLine()
			})
		})
		ui.Text(c, "根据本次测速计算的理论估算。使用十进制单位：1 GB = 1000 MB，不包含协议开销和网络波动。").
			FontSize(10.5).TextColor(p.textFaint).Wrap()
	})
}

func (a *app) netSpeedInfoBox(c *ui.Context, p appPalette, st *netSpeedState) {
	server := st.info.Server
	if strings.TrimSpace(server) == "" {
		server = netSpeedOfficialServerName
	}
	location := strings.TrimSpace(st.info.Location)
	isp := strings.TrimSpace(st.info.ISP)
	network := strings.TrimSpace(strings.Join(nonEmptyStrings(isp, location), " · "))
	if network == "" {
		if st.running {
			network = "正在识别当前网络…"
		} else {
			network = "开始测速后自动识别"
		}
	}
	ip := strings.TrimSpace(st.info.IP)
	if ip == "" {
		ip = "—"
	}
	box := ui.Column(c).FillWidth().Padding(12, 14).Gap(6).Radius(12).Background(p.surfaceSubtle).Children(func() {
		netSpeedInfoRow(c, p, "测速节点", server)
		netSpeedInfoRow(c, p, "当前网络", network)
		netSpeedInfoRow(c, p, "出口 IP", ip)
		netSpeedInfoRow(c, p, "选点策略", "TCP 延迟探测 → 前 3 个候选并行申请会话 → TCP 与会话响应综合最优者优先")
		netSpeedInfoRow(c, p, "安全性", "已加密 · HTTPS 节点匹配 · 令牌签名 · 测速记录 AES-256-GCM 加密存储")
	})
	_ = box
}

func netSpeedInfoRow(c *ui.Context, p appPalette, label, value string) {
	ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(10).Children(func() {
		ui.Text(c, label).Width(62).Shrink(0).FontSize(11.5).TextColor(p.textFaint)
		ui.Text(c, value).Grow(1).MinWidth(0).FontSize(11.5).TextColor(p.textMuted).Wrap()
	})
}

func nonEmptyStrings(values ...string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (a *app) netSpeedGuideCard(c *ui.Context, p appPalette) {
	card := ui.Column(c).Key("netspeed-guide-card").FillWidth().MaxWidth(1000).Padding(20).Gap(12).Radius(16)
	applyPane(card, p, p.surfaceMat)
	card.Children(func() {
		ui.Text(c, "相关网络指南").FontSize(15).Bold()
		ui.Text(c, "这些是阅读建议，单次测速不能确定网络故障原因。").FontSize(11.5).TextColor(p.textFaint)
		ui.Row(c).FillWidth().AlignItems(ui.Stretch).Gap(12).Children(func() {
			netSpeedGuideTile(c, p, "延迟、抖动与网络使用体验", "理解响应时间和波动，将它们与带宽区分开来。", p.accent)
			netSpeedGuideTile(c, p, "如何理解测速结果", "综合理解下载、上传、延迟、抖动和丢包，不用一个数字判断整条连接。", p.gold)
			netSpeedGuideTile(c, p, "如何正确测试网络速度", "建立测速基准、公平比较多次结果，测速时尽量保持网络空闲，了解测速能说明什么。", p.success)
		})
	})
}

func netSpeedGuideTile(c *ui.Context, p appPalette, title, desc string, color ui.Color) {
	tile := ui.Column(c).Grow(1).MinWidth(0).MinHeight(104).Padding(13, 14).Gap(7).Radius(12).
		Background(p.surfaceInner).Border(1, p.divider)
	tile.Children(func() {
		ui.Box(c).Width(26).Height(3).Radius(2).Background(color.Alpha(0.9))
		ui.Text(c, title).FontSize(12.5).Bold().TextColor(p.text).Wrap()
		ui.Text(c, desc).FontSize(11.5).TextColor(p.textMuted).Wrap()
	})
}

func (a *app) netSpeedHistoryCard(c *ui.Context, p appPalette, st *netSpeedState) {
	card := ui.Column(c).Key("netspeed-history-card").FillWidth().MaxWidth(1000).Padding(20).Gap(10).Radius(16)
	applyPane(card, p, p.surfaceMat)
	card.Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(c, "测速记录").FontSize(15).Bold()
				ui.Text(c, "最近 12 次测速，仅保存在本机并以 AES-256-GCM 加密；不会保存出口 IP。").FontSize(11.5).TextColor(p.textFaint)
			})
			ui.Row(c).Padding(3, 8).Radius(999).Background(p.successSoft).Border(1, p.successBorder).Gap(4).Children(func() {
				ui.Text(c, "已加密存储").FontSize(10.5).TextColor(p.successText)
			})
			if len(st.history) > 0 {
				if ghostButton(c, "清空记录").Clicked() {
					a.clearNetSpeedHistory()
				}
			}
		})
		if len(st.history) == 0 {
			ui.Column(c).FillWidth().Padding(16).Radius(12).Background(p.surfaceSubtle).AlignItems(ui.Center).Gap(4).Children(func() {
				ui.Text(c, "还没有测速记录").FontSize(13).Bold().TextColor(p.textMuted)
				ui.Text(c, "完成一次测速后会自动加密保存在这里。").FontSize(11.5).TextColor(p.textFaint)
			})
			return
		}
		for i, rec := range st.history {
			if i > 0 {
				ui.Divider(c).FillWidth()
			}
			a.netSpeedHistoryRow(c, p, rec)
		}
	})
}

func (a *app) netSpeedHistoryRow(c *ui.Context, p appPalette, rec netSpeedResult) {
	ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(12).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
					ui.Text(c, "下载").FontSize(11).TextColor(p.textFaint)
					ui.Text(c, formatNetSpeedValue(rec.DownloadMbps)).FontSize(16).Bold().TextColor(p.accent)
					ui.Text(c, "Mbps").FontSize(10.5).TextColor(p.textFaint)
				})
				ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
					ui.Text(c, "上传").FontSize(11).TextColor(p.textFaint)
					ui.Text(c, formatNetSpeedValue(rec.UploadMbps)).FontSize(16).Bold().TextColor(p.gold)
					ui.Text(c, "Mbps").FontSize(10.5).TextColor(p.textFaint)
				})
				ui.Text(c, fmt.Sprintf("延迟 %s ms · 抖动 %s ms · 丢包 %.1f%%", formatNetSpeedMs(rec.PingMs), formatNetSpeedMs(rec.JitterMs), rec.LossPct)).
					FontSize(11).TextColor(p.textMuted)
			})
			where := strings.TrimSpace(strings.Join(nonEmptyStrings(rec.ISP, rec.Location, rec.Server), " · "))
			if where == "" {
				where = "本机网络"
			}
			ui.Text(c, where).FontSize(11).TextColor(p.textFaint).SingleLine()
		})
		when := "刚刚"
		if !rec.At.IsZero() {
			when = rec.At.Local().Format("01-02 15:04")
		}
		ui.Text(c, when).FontSize(11).TextColor(p.textFaint).Shrink(0)
	})
}

func (a *app) netSpeedAboutCard(c *ui.Context, p appPalette) {
	settingsCard(c, p, "测速说明", "结果仅供了解当前网络状况参考；节点、运营商路由、时段和网络空闲程度都会影响数值。", func() {
		lines := []string{
			"测试流程：先用 TCP 握手探测候选节点，再对延迟最低的 3 个节点并行申请测速会话，按「TCP 延迟 + 会话响应」综合择优；随后测量延迟、抖动、丢包，再以 4 路并发下载、3 路并发上传，并自动剔除前 20% 的慢启动数据。",
			"测速节点：中国信通院「全球网测」官方测速节点，按当前网络归属与运营商自动匹配就近节点；官方节点接口不可用时才回退到 Cloudflare 备用节点。测速流量不经过幕光匣服务器。",
			"加密与隐私：节点匹配与网络信息查询走 HTTPS；官方会话使用 MD5 令牌签名；测速测试流为随机数据，不含账号与本地文件。测速记录以 AES-256-GCM 加密存储，密钥与密文分离保存；不保存出口 IP，也不上传账号或播放记录。",
			"独立实现：本功能是参照公开测速流程自行实现的兼容测速工具，并非全球网测官方客户端，仅供个人了解网络状况使用，请勿高频重复测速。",
		}
		for _, line := range lines {
			ui.Row(c).FillWidth().AlignItems(ui.Start).Gap(7).Children(func() {
				ui.Text(c, "•").FontSize(12).TextColor(p.accent)
				ui.Text(c, line).Grow(1).MinWidth(0).FontSize(11.5).TextColor(p.textMuted).Wrap()
			})
		}
	})
}

// netSpeedGaugeDraw 画一个 270° 的测速表盘：底弧、刻度、彩色进度弧、指针和中心轴。
func netSpeedGaugeDraw(p appPalette, value, scale float64) func(*ui.Painter, ui.Rect) {
	return func(pt *ui.Painter, r ui.Rect) {
		if r.W < 120 || r.H < 120 {
			return
		}
		if scale <= 0 {
			scale = 100
		}
		cx := r.X + r.W/2
		cy := r.Y + r.H*0.555
		radius := float32(math.Min(float64(r.W/2-34), float64(r.H*0.47)))
		if radius < 50 {
			radius = 50
		}
		const startDeg, sweepDeg = 135.0, 270.0
		arcPts := func(from, to float64) [][2]float32 {
			if to < from {
				to = from
			}
			steps := int(math.Ceil(64 * (to - from)))
			if steps < 3 {
				steps = 3
			}
			pts := make([][2]float32, 0, steps+1)
			for i := 0; i <= steps; i++ {
				t := from + (to-from)*float64(i)/float64(steps)
				ang := (startDeg + sweepDeg*t) * math.Pi / 180
				pts = append(pts, [2]float32{
					cx + radius*float32(math.Cos(ang)),
					cy + radius*float32(math.Sin(ang)),
				})
			}
			return pts
		}

		pt.StrokePolyline(arcPts(0, 1), 14, p.controlBg)
		pt.StrokePolyline(arcPts(0, 1), 1, p.divider)

		for i := 0; i <= 10; i++ {
			t := float64(i) / 10
			ang := (startDeg + sweepDeg*t) * math.Pi / 180
			inner, outer := radius+7, radius+12
			if i%5 == 0 {
				inner = radius + 4
			}
			pt.StrokePolyline([][2]float32{
				{cx + inner*float32(math.Cos(ang)), cy + inner*float32(math.Sin(ang))},
				{cx + outer*float32(math.Cos(ang)), cy + outer*float32(math.Sin(ang))},
			}, 1.2, p.textFaint.Alpha(0.85))
		}

		frac := 0.0
		if value > 0 && scale > 0 {
			frac = math.Max(0, math.Min(1, value/scale))
		}
		if frac > 0.004 {
			pt.StrokePolyline(arcPts(0, frac), 24, p.accent.Alpha(0.12))
			segments := int(math.Ceil(frac * 54))
			if segments < 2 {
				segments = 2
			}
			for i := 0; i < segments; i++ {
				t0 := frac * float64(i) / float64(segments)
				t1 := frac * float64(i+1) / float64(segments)
				color := p.accent.Mix(p.success, float32(t0))
				pt.StrokePolyline(arcPts(t0, t1), 14, color)
			}
		}

		// 指针
		ang := (startDeg + sweepDeg*frac) * math.Pi / 180
		tip := radius - 30
		pt.StrokePolyline([][2]float32{
			{cx, cy},
			{cx + tip*float32(math.Cos(ang)), cy + tip*float32(math.Sin(ang))},
		}, 3, p.text)
		pt.Fill(ui.Rect{X: cx - 6, Y: cy - 6, W: 12, H: 12}, p.text, 6)
		pt.Fill(ui.Rect{X: cx - 2.4, Y: cy - 2.4, W: 4.8, H: 4.8}, p.surface, 2.4)

		// 刻度两端的量程文字
		pt.Text(cx-radius*0.86-6, cy+radius*0.76, "0", 11, p.textFaint)
		maxLabel := formatNetSpeedValue(scale)
		pt.Text(cx+radius*0.62, cy+radius*0.76, maxLabel, 11, p.textFaint)
	}
}

func netSpeedTrendDraw(p appPalette, samples []float64, color ui.Color) func(*ui.Painter, ui.Rect) {
	return func(pt *ui.Painter, r ui.Rect) {
		if r.W < 40 || r.H < 20 {
			return
		}
		// 参考 Speed Test World 的走势图：横向虚线网格、折线、折线下方半透明面积渐变。
		for g := 1; g <= 3; g++ {
			y := r.Y + r.H*float32(g)/4
			for x := r.X; x < r.X+r.W; x += 9 {
				x2 := x + 4
				if x2 > r.X+r.W {
					x2 = r.X + r.W
				}
				pt.Line(x, y, x2, y, 1, p.divider.Alpha(0.62))
			}
		}
		pt.Line(r.X, r.Y+r.H, r.X+r.W, r.Y+r.H, 1, p.divider)

		if len(samples) == 0 {
			return
		}
		peak := netSpeedPeak(samples)
		scale := math.Max(10, peak*1.12)
		pts := make([][2]float32, 0, len(samples))
		for i, v := range samples {
			if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
				v = 0
			}
			var x float32
			if len(samples) == 1 {
				x = r.X + 8
			} else {
				x = r.X + r.W*float32(i)/float32(len(samples)-1)
			}
			y := r.Y + 7 + (r.H-15)*(1-float32(math.Min(1, v/scale)))
			pts = append(pts, [2]float32{x, y})
		}
		if len(pts) == 1 {
			pt.Fill(ui.Rect{X: pts[0][0] - 4, Y: pts[0][1] - 4, W: 8, H: 8}, color.Alpha(0.22), 4)
			pt.Fill(ui.Rect{X: pts[0][0] - 3, Y: pts[0][1] - 3, W: 6, H: 6}, color, 3)
			return
		}

		var path ui.Path
		path.MoveTo(r.X, r.Y+r.H)
		path.LineTo(pts[0][0], pts[0][1])
		for i := 1; i < len(pts); i++ {
			midX := (pts[i-1][0] + pts[i][0]) / 2
			midY := (pts[i-1][1] + pts[i][1]) / 2
			path.QuadTo(pts[i-1][0], pts[i-1][1], midX, midY)
		}
		path.LineTo(pts[len(pts)-1][0], pts[len(pts)-1][1])
		path.LineTo(r.X+r.W, r.Y+r.H)
		path.Close()
		pt.FillPathGradient(&path, ui.LinearGradient{
			Angle: 180,
			Stops: []ui.GradientStop{
				{Color: color.Alpha(0.30), At: 0},
				{Color: color.Alpha(0.02), At: 1},
			},
		})
		pt.StrokePolyline(pts, 5.5, color.Alpha(0.11))
		pt.StrokePolyline(pts, 2.2, color)
		last := pts[len(pts)-1]
		pt.Fill(ui.Rect{X: last[0] - 4.5, Y: last[1] - 4.5, W: 9, H: 9}, color.Alpha(0.22), 4.5)
		pt.Fill(ui.Rect{X: last[0] - 3, Y: last[1] - 3, W: 6, H: 6}, color, 3)
	}
}
