package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
)

// 账号密码不该常驻：绝大多数站点根本不需要登录，那一行只会挡视线。
// 这里只做两件事——判断地址栏右边要不要露出口，以及在需要的时候探一次登录框。

// webNeedCreds 决定地址栏右边的账号入口和下面的输入行要不要出现：
//   - 用户自己把它打开了；
//   - 这个站真的挡了登录框（needLogin）；
//   - 本地已经为这个站存过账号（那就有“改/删”的需求）。
func (a *app) webNeedCreds() bool {
	if a.web.accountsOpen || a.web.needLogin {
		return true
	}
	if a.web.creds == nil {
		return false
	}
	host := webHost(a.web.url)
	if host == "" {
		host = webHost(a.web.input)
	}
	if host == "" {
		return false
	}
	_, _, ok := a.lookupWebCred(host)
	return ok
}

// webLoginProbeScript 只看一眼这页有没有登录框：看得见的密码输入框，或者
// “请先登录”这类墙上的提示。命中的把结果交给 Go，由界面决定露出账号入口。
const webLoginProbeScript = `(function(){
  function shown(doc,el){
    try{
      var r=el.getBoundingClientRect();
      if(r.width<8||r.height<8) return false;
      var st=doc.defaultView.getComputedStyle(el);
      if(!st) return true;
      if(st.visibility==='hidden'||st.display==='none'||st.opacity==='0') return false;
      return true;
    }catch(e){ return true; }
  }
  function hit(doc){
    try{
      var pw=doc.querySelectorAll('input[type=password]');
      for(var i=0;i<pw.length;i++){ if(shown(doc,pw[i])) return true; }
      var t=(doc.body&&doc.body.innerText||'');
      if(t&&/请先登录|登录后(查看|播放|下载)|立即登录|会员登录|Sign in to continue/i.test(t.slice(0,4000))) return true;
    }catch(e){}
    return false;
  }
  if(hit(document)) return 'login';
  var fr=document.querySelectorAll('iframe');
  for(var i=0;i<fr.length;i++){
    try{ if(fr[i].contentDocument && hit(fr[i].contentDocument)) return 'login'; }catch(e){}
  }
  return 'none';
})()`

// probeWebLogin 在页面加载后探一次登录框。Vue 站/弹窗登录是脚本渲染的，
// load 那一刻 DOM 里可能还没有，所以隔两秒再补一次。
func (a *app) probeWebLogin(host string) {
	view := a.web.view
	if view == nil || view.IsDestroyed() {
		return
	}
	if time.Since(a.web.probeAt) < 400*time.Millisecond {
		return
	}
	a.web.probeAt = time.Now()
	page := a.web.url
	go func() {
		for i, delay := range []time.Duration{0, 2200 * time.Millisecond} {
			if i > 0 {
				time.Sleep(delay)
			}
			if view.IsDestroyed() || a.web.url != page {
				return
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			res, err := view.Page().EvalContext(ctx, webLoginProbeScript)
			cancel()
			if err != nil {
				continue
			}
			if strings.TrimSpace(fmt.Sprint(res)) != "login" {
				continue
			}
			a.web.needLogin = true
			logWebPlay("站点要登录：%s（已为它露出账号入口）", host)
			if a.window != nil {
				a.window.Invalidate()
			}
			return
		}
	}()
}

// TakeOver 接管网页里正在播的视频：页面脚本把地址（或 hls.js 实际拉的
// m3u8）交上来，这里直接走 Play，把画面接到幕光匣自己的播放器里。
func (b webBridge) TakeOver(req webPlayRequest) (string, error) {
	if b.a == nil {
		return "", nil
	}
	stream := strings.TrimSpace(req.URL)
	if stream == "" {
		return "", nil
	}
	if strings.TrimSpace(req.Line) == "" {
		req.Line = "网页播放器"
	}
	if strings.TrimSpace(req.Title) == "" {
		req.Title = "网页视频"
	}
	logWebPlay("接管网页播放：%s（页 %s）", shortURL(stream), shortURL(req.Page))
	return b.Play(req)
}

// injectTakeOver 在站点页里盯住 <video>：一开播就把画面接到幕光匣的播放器，
// 不在网页里放。页面里是 blob:（hls.js 之类）时，改从它真正请求的 m3u8 里取。
func (a *app) injectTakeOver(view *mygo.WebView) {
	if view == nil || view.IsDestroyed() {
		return
	}
	go func() {
		time.Sleep(900 * time.Millisecond)
		if view.IsDestroyed() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := view.Page().EvalContext(ctx, webTakeOverScript); err != nil {
			logWebPlay("接管脚本注入失败：%v", err)
		}
	}()
}

// webTakeOverScript 在站点页里跑：找 <video>（含同源 iframe 与自定义元素的
// shadow DOM），一开播就把地址交回幕光匣。取不到地址时用页面实际请求过的 m3u8
// 兜底；两边都没有就记一条日志，方便查是哪一步没接上。
const webTakeOverScript = `(function(){
  if(window.__xmTakeOver) return 'skip';
  window.__xmTakeOver=true;
  var done={}, noted=0;
  // 央视（cctv.com / cctv.cn / cntv.cn）自家域名：播放器尺寸不能当门槛用。
  function cctvHost(){
    var h=(location.hostname||'').toLowerCase();
    return /(^|\.)(cctv\.com|cctv\.cn|cntv\.cn)$/.test(h);
  }
  function note(msg){
    if(noted>=6) return; noted++;
    try{ if(window.mygo&&window.mygo.call){ window.mygo.call('webBridge.Note','接管：'+msg); } }catch(e){}
  }
  function docs(){
    var out=[];
    (function walk(doc,depth){
      if(!doc||depth>3||out.length>8) return;
      out.push(doc);
      var fr=[];
      try{ fr=doc.querySelectorAll('iframe'); }catch(e){}
      for(var i=0;i<fr.length;i++){
        try{ if(fr[i].contentDocument) walk(fr[i].contentDocument,depth+1); }catch(e){}
      }
      var els=[];
      try{ els=doc.querySelectorAll('*'); }catch(e){}
      for(var j=0;j<els.length;j++){
        var sr=null;
        try{ sr=els[j].shadowRoot; }catch(e){}
        if(sr) walk(sr,depth+1);
      }
    })(document,0);
    return out;
  }
  function direct(u){
    if(!u) return '';
    if(!/^https?:\/\//i.test(u)) return '';
    if(!/\.(m3u8|mp4|flv|ts|webm)(\?|#|$)/i.test(u)) return '';
    return u;
  }
  function fromPerf(doc){
    var best='';
    try{
      var list=doc.defaultView.performance.getEntriesByType('resource')||[];
      for(var i=0;i<list.length;i++){
        var n=list[i].name||'';
        if(/\.m3u8(\?|#|$)/i.test(n)) best=n;
      }
    }catch(e){}
    return best;
  }
  function hide(v){
    // 交回幕光匣之前先把网页播放器藏掉：用户不该先看到一帧网页画面再被切走。
    try{ v.__xmHide=[v.style.visibility,v.style.opacity]; v.style.visibility='hidden'; v.style.opacity='0'; }catch(e){}
  }
  function show(v){
    try{ if(v.__xmHide){ v.style.visibility=v.__xmHide[0]||''; v.style.opacity=v.__xmHide[1]||''; v.__xmHide=null; } }catch(e){}
  }
  // 清掉查询串和锚点：选集比较和拿地址都只用干净地址。
  function clean(u){
    try{ return String(u||'').split('#')[0].split('?')[0]; }catch(e){ return ''; }
  }
  // 取这一页的选集清单：把当前地址最后的数字当成“第几集”，同前缀的链接
  // 就是同剧的其它集。页面没有这种链接（纯 JS 选集）就返回空，播放器里也
  // 就不显示上一集/下一集，不会点到空气。
  function episodes(){
    var out=[];
    var base=clean(location.href);
    var m=base.match(/^(.*?\/[^\/]*?)(\d+)(\.html?|\/)?$/);
    if(!m) return out;
    var prefix=m[1], set={}, as=[];
    try{ as=document.querySelectorAll('a[href]'); }catch(e){ return out; }
    for(var i=0;i<as.length;i++){
      var href=clean(as[i].href||'');
      if(!href||href.indexOf(prefix)!==0) continue;
      var mm=href.slice(prefix.length).match(/^(\d+)(?:\.html?|\/)?$/);
      if(!mm) continue;
      var n=parseInt(mm[1],10);
      if(!n||n>5000||set[n]) continue;
      set[n]=1; out.push({n:n,url:href});
    }
    out.sort(function(x,y){return x.n-y.n});
    if(out.length>400) out=out.slice(0,400);
    return out;
  }
  function currentEp(){
    var base=clean(location.href);
    var m=base.match(/(\d+)(?:\.html?)?$/);
    if(m) return parseInt(m[1],10)||0;
    return 0;
  }
  function grab(v,doc){
    if(!v) return;
    var dur=v.duration;
    var src=direct(v.currentSrc||v.src||'')||direct(fromPerf(doc||document));
    var live=(dur===Infinity);
    if(!src){
      // 广告、预告、封面动画都不到一分半，别抢；但没地址的要记一笔。
      if(dur&&isFinite(dur)&&dur<90) return;
      note('视频没有可播放地址（可能是 blob/加密流），dur='+(dur||0));
      return;
    }
    // 直播流的 duration 是 Infinity，同样要接。
    if(!live&&(!dur||!isFinite(dur)||dur<90)) return;
    try{
      var r=v.getBoundingClientRect();
      var area=(r.width*r.height)/((window.innerWidth||1)*(window.innerHeight||1));
      // 央视这族页面（尤其 2017 前后那批专题页）播放器还是 Flash/ActiveX，H5
      // 兜底出来的 <video> 只有指甲盖大，占比 0.06 上下；按 0.12 的门槛永远抢不到，
      // 页面里就只剩个“不支持此插件”。央视自家域名放宽到 0.01，宁可抢错也让它能播。
      var floor=cctvHost()?0.01:0.12;
      if(area<floor){ note('视频窗口太小，不抢（占比 '+area.toFixed(2)+'）'); return; }
    }catch(e){}
    if(done[src]) return;
    done[src]=1;
    try{ v.pause(); }catch(e){}
    hide(v);
    var req={page:location.href,url:src,line:'网页播放器',episode:'',
             title:(document.title||'').replace(/\s*[-_|].*\s*$/,'').slice(0,80),
             ep:currentEp(),eps:episodes()};
    // 选集常常是 AJAX 填进来的，刚进页面时抓到的还是空表：等 700ms 再抓一次。
    // 只重试一次，接管的总延迟仍在 1 秒内。
    if(!req.eps.length&&!done.__epRetry){
      done.__epRetry=1;
      setTimeout(function(){
        req.eps=episodes();
        send(req,v);
      },700);
      return;
    }
    send(req,v);
  }
  function send(req,v){
    try{
      if(window.mygo&&window.mygo.call){
        // 结构体参数要传对象，不能传 JSON 字符串（桥接会按 json 解第一个参数）。
        var p=window.mygo.call('webBridge.TakeOver',req);
        if(p&&p.then) p.then(function(r){ if(!r||String(r).indexOf('ok')<0){ show(v); } },
                              function(e){ show(v); note('交回幕光匣失败：'+e); });
      }else{ show(v); }
    }catch(e){ show(v); note('交回幕光匣失败：'+e); }
  }
  function scan(){
    var ds=docs(), seen=0;
    for(var i=0;i<ds.length;i++){
      var vs=[];
      try{ vs=ds[i].querySelectorAll('video'); }catch(e){}
      seen+=vs.length;
      for(var j=0;j<vs.length;j++){
        var v=vs[j];
        // 有了源就抢，不等它真的放到 1 秒——播放页一出现就接管，网页那层几乎看不到。
        var has=direct(v.currentSrc||v.src||'');
        if(has&&(v.readyState>=1||!v.paused||v.currentTime>0)) grab(v,ds[i]);
        else if(!v.paused&&v.currentTime>1) grab(v,ds[i]);
      }
    }
    // 一个 video 都看不见，多半是播放器在跨域 iframe / canvas 里，留个证据。
    if(!seen&&!done.__novideo&&Date.now()-t0>6000){ done.__novideo=1; note('这页没有可访问的 video（播放器可能在跨域 iframe 或 canvas 里）'); }
  }
  document.addEventListener('play',function(e){
    var v=e.target;
    if(!v||String(v.tagName).toLowerCase()!=='video') return;
    var doc=v.ownerDocument||document;
    grab(v,doc);
  },true);
  document.addEventListener('loadedmetadata',function(e){
    var v=e.target;
    if(!v||String(v.tagName).toLowerCase()!=='video') return;
    grab(v,v.ownerDocument||document);
  },true);
  var t0=Date.now();
  // 前 20 秒盯紧点（播放页基本都是这几秒里建播放器），之后降频。
  var fast=setInterval(scan,700);
  setTimeout(function(){ clearInterval(fast); setInterval(scan,2500); },20000);
  return 'ok';
})()`