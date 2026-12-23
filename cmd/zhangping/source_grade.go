package main

import (
	"fmt"
	"strings"
	"time"

	"zhangping/internal/config"
)

// 片源「够不够用」的判定：站点开得开只是底线，能用才算数。
// 这里按打开站点的耗时给站点分档，够快才算达标；档位只用于展示和汇总，
// 不影响自动清理（清理只看连不连得上）。
const (
	siteGradeGoodCap = 800 * time.Millisecond  // 达标：点开就出片
	siteGradeSlowCap = 1500 * time.Millisecond // 偏慢：能看，切换时有等待
)

type siteGrade int

const (
	gradeUnknown siteGrade = iota
	gradeGood
	gradeSlow
	gradeSlower
	gradeFailed
)

func gradeFor(d time.Duration, failed bool) siteGrade {
	switch {
	case failed:
		return gradeFailed
	case d <= 0:
		return gradeUnknown
	case d <= siteGradeGoodCap:
		return gradeGood
	case d <= siteGradeSlowCap:
		return gradeSlow
	default:
		return gradeSlower
	}
}

func gradeName(g siteGrade) string {
	switch g {
	case gradeGood:
		return "达标"
	case gradeSlow:
		return "偏慢"
	case gradeSlower:
		return "很慢"
	case gradeFailed:
		return "失效"
	default:
		return "未测"
	}
}

// gradeOrder 是汇总行的展示顺序：先报好的，后报需要处理的。
var gradeOrder = []siteGrade{gradeGood, gradeSlow, gradeSlower, gradeFailed, gradeUnknown}

// sourceGradeCounts 数一遍源管理页上会列出的站点各档有多少个。
// 和测速用的是同一批站点（speedTestEntries），两边数字对得上。
func (a *app) sourceGradeCounts() map[siteGrade]int {
	counts := map[siteGrade]int{}
	for _, entry := range a.speedTestEntries() {
		key := entry.Key()
		var d time.Duration
		if measured, ok := a.latency.get(key); ok {
			d = measured
		}
		counts[gradeFor(d, a.isSiteFailed(key))]++
	}
	return counts
}

// sourceGradeSummary 把计数拼成一句「达标 12 · 偏慢 3 · 失效 2」，零的不报。
func sourceGradeSummary(counts map[siteGrade]int) string {
	parts := make([]string, 0, len(gradeOrder))
	for _, g := range gradeOrder {
		if counts[g] == 0 {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %d", gradeName(g), counts[g]))
	}
	return strings.Join(parts, " · ")
}

// sourceGradeLine 是源管理页上那句汇总；还没导入片源时为空。
func (a *app) sourceGradeLine() string {
	if a.library.root == nil || len(a.library.documents) == 0 {
		return ""
	}
	return sourceGradeSummary(a.sourceGradeCounts())
}

// announceLoadedSource 在用户刚添加/换掉片源后，先说清这个地址里到底有什么，
// 再自动测一遍：添加完在页面上自己看得到「几个站点、几个网盘站、几个直播源」，
// 不用先点进去才知道是不是空壳。TVBox 配置里跑不了的站点也如实报出来，
// 免得用户以为导进来了却搜不到东西。
func (a *app) announceLoadedSource(doc *config.Config) {
	if doc == nil {
		return
	}
	sites, pan, skippedJar, skippedOther := 0, 0, 0, 0
	for _, site := range doc.Sites {
		if site.Kind.Unsupported() {
			if site.Kind == config.KindCSP {
				skippedJar++
			} else {
				skippedOther++
			}
			continue
		}
		sites++
		if isPanSiteKind(site.Kind) {
			pan++
		}
	}
	skipped := skippedJar + skippedOther
	a.speedTest.skippedNote = ""
	parts := make([]string, 0, 5)
	if sites > 0 {
		parts = append(parts, fmt.Sprintf("%d 个站点", sites))
	}
	if pan > 0 {
		parts = append(parts, fmt.Sprintf("其中网盘站 %d 个", pan))
	}
	if skippedJar > 0 {
		parts = append(parts, fmt.Sprintf("跳过 %d 个 Android 专用站点", skippedJar))
	}
	if skippedOther > 0 {
		parts = append(parts, fmt.Sprintf("跳过 %d 个脚本类站点", skippedOther))
	}
	if len(doc.Lines) > 0 {
		parts = append(parts, fmt.Sprintf("%d 个多仓入口", len(doc.Lines)))
	}
	if len(doc.Lives) > 0 {
		parts = append(parts, fmt.Sprintf("%d 个直播源", len(doc.Lives)))
	}
	if len(parts) == 0 {
		a.setNotice("片源已加载，但里面没有可用的站点")
		return
	}
	if sites == 0 && skipped > 0 {
		// All-jar configs (like 王小二) look "imported but empty" otherwise.
		a.setNotice(fmt.Sprintf("片源已加载，但 %d 个站点全是 Android 专用抓取脚本（jar），电脑版跑不了，安卓版可支持", skipped))
		return
	}
	// 导入提示只活一两秒就被「测速完成」顶掉，跳过数带过去，别让用户白看。
	if skippedJar > 0 {
		a.speedTest.skippedNote = fmt.Sprintf("另有 %d 个 Android 专用站点未收录", skippedJar)
	}
	if skippedOther > 0 {
		if a.speedTest.skippedNote == "" {
			a.speedTest.skippedNote = fmt.Sprintf("另有 %d 个脚本类站点未收录", skippedOther)
		} else {
			a.speedTest.skippedNote += fmt.Sprintf("、%d 个脚本类站点", skippedOther)
		}
	}
	a.setNotice("片源已加载：" + strings.Join(parts, "，") + "，正在逐个测速…")
	a.scheduleSourceSpeedTest()
}

// scheduleSourceSpeedTest 让测速晚一步开始：多仓配置的站点是异步铺开的，
// 立刻测会拿到空列表，报一句「还没有可测速的站点」。
func (a *app) scheduleSourceSpeedTest() {
	run := func() {
		if a.closed || len(a.speedTestEntries()) == 0 {
			return
		}
		a.startSourceSpeedTest()
	}
	if a.dispatch == nil {
		run()
		return
	}
	dispatch := a.dispatch
	time.AfterFunc(1200*time.Millisecond, func() { dispatch(run) })
}