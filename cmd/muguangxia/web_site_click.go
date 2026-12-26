package main

import (
	"time"

	"github.com/egoist/mygo/ui"
)

// 站点卡片的单击/双击分家。
//
// 侧栏那行卡片同时挂两个动作：单击打开站点、双击把网址复制走（§76）。
// 系统给的事件序列是先一次 Click、再一次 DoubleClick，早期实现是「第一下
// 照常打开、第二下只复制」，结果是双击的第一下已经把站点打开了——用户想
// 复制网址，页面却先跳走了。
//
// 这里把单击压后 webSiteClickWindow()：这段时间内等不到第二下，才真的打开；
// 第二下来了（DoubleClicked）就取消这次待打开，只复制。代价是单击慢半拍，
// 这个代价用户已知情并接受（§79）。
//
// 等待窗口跟系统的「双击速度」走（§80）：系统设成 350ms 的双击间隔，这里就
// 等 350ms；但不低于 180ms（再短接不住第二下），也不高于 350ms（再长单击发木）。
const (
	defaultDoubleClickWindow = 500 * time.Millisecond
	webSiteClickWindowMin    = 180 * time.Millisecond
	webSiteClickWindowMax    = 350 * time.Millisecond
)

// webSiteClickWindow 是单击实际等多久：夹在上下限之间的系统双击间隔。
func webSiteClickWindow() time.Duration {
	window := systemDoubleClickWindow()
	if window < webSiteClickWindowMin {
		return webSiteClickWindowMin
	}
	if window > webSiteClickWindowMax {
		return webSiteClickWindowMax
	}
	return window
}

// webSiteClickState 记着「哪一次单击还在等」。
type webSiteClickState struct {
	// seq 每次按下都 +1，定时器回来发现自己那一版已被顶掉就直接退出，
	// 免得上一取消掉的定时器把站点又打开一遍。
	seq   int
	site  webSite
	timer *time.Timer
	// muteClick 拦掉双击之后紧跟的那一次 Clicked：框架对第二下会先报
	// DoubleClicked 再报 Clicked（按下/抬起各一次），只取消一次不够，
	// 抬手那次又会把打开排进队列。
	muteClick time.Time
}

// queueWebSiteOpen 把「打开这个站点」压进一个双击间隔那么长的等待窗口。
func (a *app) queueWebSiteOpen(site webSite) {
	// 没有 UI 线程（单测）时不存在双击时序，直接打开，测试才跑得动。
	if a.dispatch == nil {
		a.openWebSite(site)
		return
	}
	if !a.webSiteClick.muteClick.IsZero() && time.Now().Before(a.webSiteClick.muteClick) {
		// 刚双击过：这一下是同一串事件里的抬手，不打开。
		return
	}
	a.cancelWebSiteOpen()
	a.webSiteClick.seq++
	seq := a.webSiteClick.seq
	a.webSiteClick.site = site
	dispatch := a.dispatch
	a.webSiteClick.timer = time.AfterFunc(webSiteClickWindow(), func() {
		dispatch(func() { a.flushWebSiteOpen(seq) })
	})
}

// flushWebSiteOpen 是等待窗口到期后的落点：只有最新那一版还作数。
func (a *app) flushWebSiteOpen(seq int) {
	if seq != a.webSiteClick.seq {
		return
	}
	site := a.webSiteClick.site
	a.webSiteClick.site = webSite{}
	a.webSiteClick.timer = nil
	if a.closed || site.URL == "" {
		return
	}
	a.openWebSite(site)
}

// cancelWebSiteOpen 取消待打开的站点：第二下到了，或者窗口要关了。
func (a *app) cancelWebSiteOpen() {
	if a.webSiteClick.timer != nil {
		a.webSiteClick.timer.Stop()
		a.webSiteClick.timer = nil
	}
	a.webSiteClick.seq++
	a.webSiteClick.site = webSite{}
}

// webSiteDoubleClicked 处理站点卡片的双击：取消待打开的那次单击，只复制网址。
func (a *app) webSiteDoubleClicked(site webSite, c *ui.Context) {
	a.cancelWebSiteOpen()
	// 第二下的抬起还会再报一次 Clicked，这里把紧跟的一次系统双击间隔内的
	// 单击挡掉，否则排队 → 打开，双击就还是会把站点打开。窗口不封顶：
	// 系统把双击速度调得很慢时，第二下也可能来得很晚。
	a.webSiteClick.muteClick = time.Now().Add(systemDoubleClickWindow())
	target := site.URL
	c.WriteClipboardThen(target, func(err error) {
		if err != nil {
			a.setNotice("复制网址失败：" + err.Error())
			return
		}
		// 只弹提示，不把那行网址换成「已复制」——网址刚复制走，
		// 眼睛多半还盯着它想看对不对。
		a.setNotice("已复制网址：" + target)
	})
}