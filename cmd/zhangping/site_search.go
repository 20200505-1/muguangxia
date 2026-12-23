package main

import (
	"encoding/json"
	"net/url"
	"strings"

	"golang.org/x/net/idna"
)

// siteSearchEngine 是一个站点自己的搜索地址：%s 处放（已转义的）关键字。
// 键用域名后缀，www./m./tv. 这些子域都算同一个站。
type siteSearchEngine struct {
	suffix string
	// tmpl 是站点搜索结果页的地址模板，%s 由关键字替换。
	tmpl string
	// label 是这个轴在按钮和提示里怎么称呼，空着就用域名。
	label string
	// english 标出「这个站只认英文」：用户拿中文片名搜，得先翻成英文名。
	// 译文要联网拿，所以走到这类站时搜索会晚一步，翻译完再跳（见
	// web_translate.go）。
	english bool
}

// siteSearchEngines 是「在本站搜索」里少数几个可以直接拼地址的站：它们的搜索
// 页是固定路由，拼出来就能到。新增站点只在这里加一行。
// 顺序无所谓：匹配时取后缀最长的那个，所以 cctv.com 不会被别的站抢走。
// 表里没有的站不再退回必应，改成把词填进那个站页面上自己的搜索框
// （见 webSiteSearchScript）；找不到搜索框才明说，绝不把用户送去搜索引擎。
var siteSearchEngines = []siteSearchEngine{
	{suffix: "cctv.com", tmpl: "https://search.cctv.com/index.php?qtext=%s", label: "央视网"},
	{suffix: "cctv.cn", tmpl: "https://search.cctv.com/index.php?qtext=%s", label: "央视网"},
	{suffix: "bilibili.com", tmpl: "https://search.bilibili.com/all?keyword=%s", label: "哔哩哔哩"},
	{suffix: "youtube.com", tmpl: "https://www.youtube.com/results?search_query=%s", label: "YouTube"},
	{suffix: "weibo.com", tmpl: "https://s.weibo.com/weibo?q=%s", label: "微博"},
	{suffix: "zhihu.com", tmpl: "https://www.zhihu.com/search?type=content&q=%s", label: "知乎"},
	{suffix: "douban.com", tmpl: "https://www.douban.com/search?q=%s", label: "豆瓣"},
	{suffix: "iqiyi.com", tmpl: "https://so.iqiyi.com/so/q_%s", label: "爱奇艺"},
	{suffix: "youku.com", tmpl: "https://so.youku.com/search_video/q_%s", label: "优酷"},
	{suffix: "v.qq.com", tmpl: "https://v.qq.com/x/search/?q=%s", label: "腾讯视频"},
	{suffix: "qq.com", tmpl: "https://v.qq.com/x/search/?q=%s", label: "腾讯视频"},
	{suffix: "mgtv.com", tmpl: "https://so.mgtv.com/so?k=%s", label: "芒果TV"},
	{suffix: "douyin.com", tmpl: "https://www.douyin.com/search/%s", label: "抖音"},
	{suffix: "github.com", tmpl: "https://github.com/search?q=%s", label: "GitHub"},
	{suffix: "weread.qq.com", tmpl: "https://weread.qq.com/web/search/books?keyword=%s", label: "微信读书"},
	// 拾光影视 / 宅男网盘：搜索结果页都是固定 GET 路由，拼上关键字就能到。
	// 两个站是同一个域名下的两个子域，后缀必须写全，不能只写 time1080.xyz。
	{suffix: "tv.time1080.xyz", tmpl: "https://tv.time1080.xyz/search.php?wd=%s", label: "拾光影视"},
	{suffix: "v.time1080.xyz", tmpl: "https://v.time1080.xyz/s.php?wd=%s", label: "宅男网盘"},
	// 宅男片库 / 影视大全：一个走 MacCMS 的 /vodsearch/-------------.html，
	// 一个走自己的 search.php?q=，都是固定 GET 路由，拼上关键字就能到。
	{suffix: "znyp.top", tmpl: "https://www.znyp.top/vodsearch/-------------.html?wd=%s", label: "宅男片库"},
	{suffix: "yingshidaquan.top", tmpl: "https://yingshidaquan.top/search.php?q=%s", label: "影视大全"},
	// JtgFlix 是英文的影视库（Next.js + TMDB），搜索页固定 GET 路由；结果由前端
	// 现拉，所以只能把页面开出来看，服务端抓不到条目。它的搜索只认英文名，
	// 中文片名要先翻（english: true，见 web_translate.go）。
	{suffix: "jtgflix.xyz", tmpl: "https://jtgflix.xyz/search?q=%s", label: "JtgFlix", english: true},
}

// siteEngineHosts 是搜索引擎自己的域名。网页走到这些页面上时，「当前站点」
// 就不是它们——那是上一版站内搜索把词拼成必应查询后留下的页，顶栏那个框
// 得回到用户真正在看的那个站去，不能顺着必应继续搜。
var siteEngineHosts = []string{
	"bing.com", "google.com", "google.com.hk", "google.com.tw", "google.co.jp",
	"baidu.com", "sogou.com", "so.com", "haosou.com", "360.cn", "sm.cn",
	"duckduckgo.com", "yandex.com", "yandex.ru", "yahoo.com", "ecosia.org",
	"startpage.com", "search.brave.com", "qwant.com", "mijisou.com",
}

// webIsSearchEngine 判断这个地址是不是搜索引擎自己的页面。
func webIsSearchEngine(pageURL string) bool {
	host := strings.ToLower(webHost(pageURL))
	if host == "" {
		return false
	}
	for _, suffix := range siteEngineHosts {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

// ddysSearchTemplate 认低端影视这一族镜像域名（www.ddys.run / .fun / .la …）：
// 它们挂着同一套站、同一套搜索路由，所以不逐条列域名，按前缀认，并且用
// 眼前这个域名拼——主域名挂了自动换到备胎域名时，搜索也得在备胎上搜。
func ddysSearchTemplate(host string) (string, bool) {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimPrefix(h, "www.")
	if !strings.HasPrefix(h, "ddys.") {
		return "", false
	}
	tld := h[strings.LastIndex(h, ".")+1:]
	if tld == "" || len(tld) > 6 {
		return "", false
	}
	return "https://" + host + "/search/-------------.html?wd=%s", true
}

// siteEnginesForHost 先看这一族镜像域名，再看固定表。
func siteEnginesForHost(host string) (siteSearchEngine, bool) {
	if tmpl, ok := ddysSearchTemplate(host); ok {
		return siteSearchEngine{suffix: strings.TrimPrefix(strings.ToLower(host), "www."), tmpl: tmpl, label: "低端影视"}, true
	}
	return siteSearchEngineByHost(host)
}

// siteSearchEngineFor 找出某个页面地址该用哪个站的搜索：后缀最长的赢，
// 这样 m.cctv.com 和 tv.cctv.com 都落到 cctv.com 那一行。
func siteSearchEngineFor(pageURL string) (siteSearchEngine, bool) {
	return siteEnginesForHost(webHost(pageURL))
}

// siteEngineWantsEnglish 说这个站是不是只认英文名：认，就先把中文片名翻过去。
func siteEngineWantsEnglish(host string) bool {
	e, ok := siteEnginesForHost(host)
	return ok && e.english
}

func siteSearchEngineByHost(host string) (siteSearchEngine, bool) {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return siteSearchEngine{}, false
	}
	best, found := siteSearchEngine{}, false
	for _, e := range siteSearchEngines {
		if host != e.suffix && !strings.HasSuffix(host, "."+e.suffix) {
			continue
		}
		if !found || len(e.suffix) > len(best.suffix) {
			best, found = e, true
		}
	}
	return best, found
}

// siteSearchURL 由页面地址和关键字拼出搜索结果页。只对表里的站成立：
// 表里没有的站返回空，交给页面自己的搜索框（那才是站内搜索，也不用绕搜索引擎）。
func siteSearchURL(pageURL, keyword string) (string, string) {
	if webHost(pageURL) == "" {
		return "", ""
	}
	return siteSearchURLForHost(webHost(pageURL), keyword)
}

// siteSearchURLForHost 同 siteSearchURL，但直接按主机名找。
func siteSearchURLForHost(host, keyword string) (string, string) {
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return "", ""
	}
	e, ok := siteEnginesForHost(host)
	if !ok {
		return "", ""
	}
	return strings.Replace(e.tmpl, "%s", url.QueryEscape(keyword), 1), e.label
}

// siteSearchName 是搜索框里那个站怎么称呼：表里有的用中文名，没有就报域名。
// 中文域名按 Unicode 显示（xn--kivn76b41nnhi.com 读不出来，星际穿越.com 可以）。
func siteSearchName(pageURL string) string {
	return siteSearchLabel(webHost(pageURL))
}

func siteSearchLabel(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" {
		return ""
	}
	if e, ok := siteEnginesForHost(host); ok && e.label != "" {
		return e.label
	}
	short := strings.TrimPrefix(host, "www.")
	if strings.Contains(short, "xn--") {
		if uni, err := idna.ToUnicode(short); err == nil && uni != "" {
			short = uni
		}
	}
	return short
}

// siteSearchFromEngineQuery 从搜索引擎结果页的查询串里扒出 site: 后面那个域名。
// 旧版站内搜索把词拼成「必应 + site:站名」，用户那边留下的就是这么一条地址；
// 认得出来就能直接回到那个站去搜，不用让人自己再点一遍。
func siteSearchFromEngineQuery(pageURL string) string {
	u, err := url.Parse(strings.TrimSpace(pageURL))
	if err != nil {
		return ""
	}
	q := u.Query()
	for _, key := range []string{"q", "query", "wd", "word", "keyword"} {
		raw, ok := q[key]
		if !ok || len(raw) == 0 {
			continue
		}
		text := strings.ToLower(raw[0])
		i := strings.Index(text, "site:")
		if i < 0 {
			continue
		}
		rest := text[i+len("site:"):]
		end := strings.IndexAny(rest, " &+?#/")
		if end >= 0 {
			rest = rest[:end]
		}
		rest = strings.Trim(rest, ".")
		if rest == "" || !strings.Contains(rest, ".") {
			continue
		}
		return rest
	}
	return ""
}

// webLooksLikeSearchPage 判断这一页是不是站点的搜索结果页：地址里带 /search、
// /vodsearch 这类路由，或者带 q / wd / keyword 这类查询参数，就算。
// 侧栏的站名不该被这种页面的标题改掉。
func webLooksLikeSearchPage(pageURL string) bool {
	u, err := url.Parse(strings.TrimSpace(pageURL))
	if err != nil {
		return false
	}
	path := strings.ToLower(u.Path)
	for _, mark := range []string{"/search", "vodsearch", "/so/", "/s?q", "search.php", "search.html"} {
		if strings.Contains(path, mark) {
			return true
		}
	}
	for _, key := range []string{"q", "wd", "kw", "keyword", "query", "searchword", "keyboard", "search"} {
		if u.Query().Get(key) != "" {
			return true
		}
	}
	return false
}

// webSiteSearchScript 把词交给页面自己的搜索框：页面上哪个输入框写着“搜索”
// 就往哪填，然后按它所在表单自己的提交方式交上去（requestSubmit 会走到站点
// 的 onsubmit 校验，跟人手点一样）。脚本跑在页面里，站点的验证码/通行 cookie
// 都在，比在 Go 里猜搜索地址靠谱得多。
//
// 返回 'form'（表单已提交）、'input'（点了旁边的搜索按钮）、
// 'filled'（只填进去，没找到提交方式）、'none'（这页没有搜索框）。
func webSiteSearchScript(keyword string) string {
	q, _ := json.Marshal(strings.TrimSpace(keyword))
	return `(function(q){
  if(!q) return 'none';
  function shown(el){
    try{
      var r=el.getBoundingClientRect();
      if(r.width<8||r.height<8) return false;
      var st=el.ownerDocument.defaultView.getComputedStyle(el);
      if(st&&(st.visibility==='hidden'||st.display==='none')) return false;
      return true;
    }catch(e){ return true; }
  }
  function score(el){
    var name=(el.name||'').toLowerCase(), id=(el.id||'').toLowerCase(), cls=String(el.className||'').toLowerCase();
    var ph=String(el.placeholder||''), s=0;
    if(/^(wd|q|kw|key|keys|keyword|keyboard|word|searchword|query|search|s|k|text)$/.test(name)) s+=60;
    if(/search|soso|query|so-/.test(id+' '+cls)) s+=24;
    if(/搜索|搜片|片名|请输入|search/i.test(ph)) s+=30;
    if(el.type==='search') s+=20;
    if(/pass|pwd|user|login|mail|phone|code|verify/i.test(name+' '+id+' '+ph)) s-=90;
    return s;
  }
  function pick(doc){
    var list=doc.querySelectorAll('input'), best=null, top=0;
    for(var i=0;i<list.length;i++){
      var el=list[i], t=(el.type||'text').toLowerCase();
      if(t!=='text'&&t!=='search'&&t!=='') continue;
      if(el.disabled||el.readOnly) continue;
      if(!shown(el)) continue;
      var sc=score(el);
      if(sc>top){ top=sc; best=el; }
    }
    return top>=20?best:null;
  }
  function fill(el,v){
    var d=Object.getOwnPropertyDescriptor(el.ownerDocument.defaultView.HTMLInputElement.prototype,'value');
    if(d&&d.set){ d.set.call(el,v); } else { el.value=v; }
    el.dispatchEvent(new Event('input',{bubbles:true}));
    el.dispatchEvent(new Event('change',{bubbles:true}));
  }
  function docs(){
    var out=[document], fr=document.querySelectorAll('iframe');
    for(var i=0;i<fr.length;i++){
      try{ if(fr[i].contentDocument&&fr[i].contentDocument.body) out.push(fr[i].contentDocument); }catch(e){}
    }
    return out;
  }
  var all=docs(), el=null;
  for(var i=0;i<all.length&&!el;i++) el=pick(all[i]);
  if(!el) return 'none';
  fill(el,q);
  var form=el.form||(el.closest?el.closest('form'):null);
  if(form){
    try{ if(form.requestSubmit){ form.requestSubmit(); return 'form'; } }catch(e){}
    var btn=form.querySelector('input[type=submit],button[type=submit],button,input[type=image]');
    if(btn){ try{ btn.click(); return 'form'; }catch(e){} }
    try{ form.submit(); return 'form'; }catch(e){}
  }
  try{ el.focus(); }catch(e){}
  ['keydown','keypress','keyup'].forEach(function(k){
    try{
      el.dispatchEvent(new KeyboardEvent(k,{key:'Enter',code:'Enter',keyCode:13,which:13,bubbles:true,cancelable:true}));
    }catch(e){}
  });
  var box=(el.closest&&el.closest('div,form,section,header'))||document;
  var near=box.querySelector('button,[class*=search],[class*=btn]');
  if(near&&near.click){ try{ near.click(); return 'input'; }catch(e){} }
  return 'filled';
})(` + string(q) + `);`
}
