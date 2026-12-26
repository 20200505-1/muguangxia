package main

import (
	"sync/atomic"

	"github.com/egoist/mygo"
)

// 站点自己插进来的赌博广告（“澳门新葡京”之类）不是烧在视频里的：
// 抽样了整集 12 个时间点的画面，视频源干净，广告来自第三方广告网络
// （js.ccdns.cn 的 mizhiady 套件把 img.bwcgee.cn 上的图贴到播放器上）。
// 两条路一起堵：
//   1. 内容规则在请求层直接拦掉广告域名，脚本和图都不下载；
//   2. 预载脚本在文档开始解析前就驻进去，秒级巡查 + DOM 变化即扫，
//      把已经插上来的广告节点拆掉（脚本拦不住时还有这一层）。
const webAdRulesID = "zhangping-ads-v1"

// WebKit 内容拦截格式：url-filter 是正则，不支持 "|" 与 "\d"。
// 这个站点的排版 CSS（hanju.css）和封面图（jiasu.ccdns.cn）也挂在同名域下，
// 所以只能掐广告套件自己的路径：/ady/ 下的脚本、img.php 出的横幅图、
// 以及存创意的 bwcgee。
const webAdRulesJSON = `[
 {"trigger": {"url-filter": ".*js\\.ccdns\\.cn/ady/.*"}, "action": {"type": "block"}},
 {"trigger": {"url-filter": ".*js\\.ccdns\\.cn/img\\.php.*"}, "action": {"type": "block"}},
 {"trigger": {"url-filter": ".*bwcgee\\.cn.*"}, "action": {"type": "block"}}
]`

// webAdPurgeScript 在任何页面脚本之前执行：先拆广告域名上的标签，
// 再按赌博广告文案拆小文本块。只动命中的节点，不碰播放器本身。
const webAdPurgeScript = `(function(){
  if (window.__xmAdPurge) { return }
  window.__xmAdPurge = 1;
  var TEXT = /\u65b0\u8461\u4eac|\u6fb3\u95e8|\u5a1b\u4e50\u57ce|\u767e\u5bb6\u4e50|\u8001\u864e\u673a|\u5f69\u91d1|\u9996\u5b58|\u6d17\u7801|\u771f\u4eba\u5a1b\u4e50|\u535a\u5f69|\u6295\u6ce8|\u5f00\u6237\u9001/;
  function isAdURL(u) {
    if (!u) { return false }
    u = String(u);
    return /js\.ccdns\.cn\/(ady|img\.php)|bwcgee\./i.test(u);
  }
  function drop(el) {
    if (!el || !el.parentNode) { return }
    try { el.style.setProperty('display', 'none', 'important') } catch (e) {}
    try { el.parentNode.removeChild(el) } catch (e) {}
  }
  function sweep() {
    var i, n, u;
    var tags = document.querySelectorAll('script[src],img[src],iframe[src],embed[src],object[data]');
    for (i = 0; i < tags.length; i++) {
      n = tags[i];
      u = n.getAttribute('src') || n.getAttribute('data');
      if (isAdURL(u)) { drop(n) }
    }
    var leaves = document.querySelectorAll('div,span,p,em,i,strong,font,label,li');
    for (i = 0; i < leaves.length; i++) {
      n = leaves[i];
      if (n.children && n.children.length > 0) { continue }
      var t = (n.textContent || '').trim();
      if (t.length === 0 || t.length > 40) { continue }
      if (TEXT.test(t)) { drop(n) }
    }
  }
  var pending = 0;
  function queue() {
    if (pending) { return }
    pending = setTimeout(function () { pending = 0; try { sweep() } catch (e) {} }, 250);
  }
  function start() {
    try { sweep() } catch (e) {}
    var n = 0;
    var timer = setInterval(function () {
      try { sweep() } catch (e) {}
      if (++n > 240) { clearInterval(timer) }
    }, 500);
    try {
      new MutationObserver(queue).observe(document.documentElement, { childList: true, subtree: true });
    } catch (e) {}
  }
  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', start);
  } else {
    start();
  }
})();`

// webAdRules 由 startWebAdRules 在窗口就绪时编好，之后每个网页视图复用它。
var webAdRules atomic.Pointer[mygo.ContentRules]

// startWebAdRules 编译拦截规则。规则很少，编译在毫秒级，
// 所以同步做完：网页视图都是之后才建的，一定能带上规则。
func startWebAdRules() {
	rules, err := mygo.CompileContentRules(webAdRulesID, webAdRulesJSON)
	if err != nil {
		logWebPlay("广告拦截规则编译失败：%v", err)
		return
	}
	webAdRules.Store(rules)
	logWebPlay("广告拦截规则就绪：ccdns.cn / bwcgee / mizhiady")
}

// webAdPageOptions 把拦截规则和预载脚本塞进网页视图的参数里。
func webAdPageOptions(options mygo.PageOptions) mygo.PageOptions {
	options.PreloadScript = webAdPurgeScript
	options.PreloadAllFrames = true
	if rules := webAdRules.Load(); rules != nil {
		options.ContentRules = append(options.ContentRules, rules)
	}
	return options
}