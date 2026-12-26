package main

// webSpiderScript 在网站视图里注入一个“本站解析”面板。
//
// 进到影片详情页就自动解析：先把线路和磁力都抓出来，随即在后台给每条线路
// 实测速度，按“画质至少 1080P、速度撑得住这个画质”排出前三条推荐，其余
// 按画质分组折叠起来。磁力要连种子，所以等用户切到磁力页再测，只测最可能
// 播得动的那几条。
//
// 只用 createElement 和 style，站点自己设了 CSP 也能跑。
const webSpiderScript = `(function () {
  if (window.__xmSpider) { try { window.__xmSpider.refresh(); } catch (e) {} return 'ok'; }
  if (!document.body) return 'no-body';

  var QUALITY_ORDER = ['4K', '1080P', '720P', '480P', '蓝光', 'WEB', '高清', '其他'];
  // 各档画质流畅播放需要的持续带宽（Mbps），与后端 qualityNeedMbps 一致。
  var NEED = { 2160: 25, 1440: 15, 1080: 8, 720: 4.5, 480: 2.5, 360: 1.5 };

  function mk(tag, css, text) {
    var n = document.createElement(tag);
    if (css) n.style.cssText = css;
    if (text !== undefined && text !== null) n.textContent = text;
    return n;
  }

  function qualityOf(s) {
    var t = (s || '').toLowerCase();
    if (/2160p|4k|uhd/.test(t)) return '4K';
    if (/1440p|2k/.test(t)) return '1440P';
    if (/1080p|fhd/.test(t)) return '1080P';
    if (/720p/.test(t)) return '720P';
    if (/480p|360p/.test(t)) return '480P';
    if (/blu-?ray|蓝光/.test(t)) return '蓝光';
    if (/web-?dl|webrip/.test(t)) return 'WEB';
    if (/超清|高清/.test(t)) return '高清';
    return '';
  }

  function heightOfQuality(q) {
    if (q === '4K') return 2160;
    if (q === '1440P') return 1440;
    if (q === '1080P') return 1080;
    if (q === '720P') return 720;
    if (q === '480P') return 480;
    return 0;
  }

  function needFor(h) {
    if (!h) return 4.5;
    var best = 0;
    for (var k in NEED) {
      var kv = parseInt(k, 10);
      if (h >= kv && NEED[k] > best) best = NEED[k];
    }
    return best || 4.5;
  }

  function sizeOf(s) {
    var m = (s || '').match(/[\[\(]\s*(\d+(?:\.\d+)?)\s*([MKG])B?\s*[\]\)]/i);
    return m ? m[1] + m[2].toUpperCase() : '';
  }

  function pageTitle() {
    var h = document.querySelector('h1');
    var t = h && h.textContent ? h.textContent.replace(/\s+/g, ' ').trim() : '';
    if (!t) t = (document.title || '').replace(/\s+/g, ' ').trim();
    t = t.replace(/在线观看[\s\S]*$/, '').replace(/[-_|—]\s*[^-_|—]{0,10}\s*$/, '').replace(/\s*\(\d{4}\)\s*$/, '').trim();
    return t || location.hostname;
  }

  // 详情页海报：记进历史后，“继续观看”里就有封面，而不是一块黑底。
  function picOf() {
    var el = document.querySelector('.lazy, .pic img, .img img, .detail-pic img, .stui-content__thumb img');
    var src = el ? (el.getAttribute('data-original') || el.getAttribute('data-src') || el.getAttribute('src') || '') : '';
    if (!src) {
      var meta = document.querySelector('meta[property="og:image"]');
      src = meta ? (meta.getAttribute('content') || '') : '';
    }
    src = (src || '').trim();
    if (!src) return '';
    if (src.indexOf('//') === 0) return location.protocol + src;
    if (src.charAt(0) === '/') return location.origin + src;
    return src;
  }

  function call(method, args) {
    return new Promise(function (resolve, reject) {
      var tries = 0;
      (function wait() {
        if (window.mygo && window.mygo.call) { resolve(window.mygo.call(method, args)); return; }
        if (++tries > 120) { reject(new Error('幕光匣桥接没有就绪，刷新一下页面再试')); return; }
        setTimeout(wait, 100);
      })();
    });
  }

  function parseMaybe(v) {
    if (typeof v === 'string') { try { return JSON.parse(v); } catch (e) { return null; } }
    return v;
  }

  // asList 把桥接回来的东西统一成数组。mygo 可能直接给数组、给一层或两层
  // JSON 字符串、也可能给 {data:"..."} / {result:...} 这类包装，一处格式差异
  // 就会让面板悄悄空掉，所以这里逐层剥。
  function asList(raw) {
    var v = raw, guard = 0;
    while (typeof v === 'string' && guard++ < 4) v = parseMaybe(v);
    if (Array.isArray(v)) return v;
    if (v && typeof v === 'object') {
      var keys = ['data', 'list', 'results', 'items', 'value', 'result', 'ok'];
      for (var i = 0; i < keys.length; i++) {
        if (v[keys[i]] === undefined || v[keys[i]] === null) continue;
        var inner = asList(v[keys[i]]);
        if (inner.length) return inner;
      }
    }
    return [];
  }

  var root = mk('div', 'position:fixed;right:18px;bottom:22px;z-index:2147483600;font:13px/1.55 system-ui,"Microsoft YaHei",sans-serif;color:#f3f3f7;text-align:left;');
  var btn = mk('button', 'all:unset;box-sizing:border-box;display:inline-flex;align-items:center;gap:6px;padding:9px 16px;border-radius:20px;background:linear-gradient(135deg,#ff5f6d,#ff9966);color:#fff;font-weight:600;cursor:pointer;box-shadow:0 8px 24px rgba(0,0,0,.42);', '解析本站');
  var panel = mk('div', 'display:none;margin-top:10px;width:468px;max-width:78vw;max-height:70vh;overflow:auto;border-radius:14px;background:rgba(18,18,24,.985);border:1px solid rgba(255,255,255,.14);box-shadow:0 20px 52px rgba(0,0,0,.6);padding:14px;');
  var toast = mk('div', 'position:fixed;right:18px;bottom:88px;z-index:2147483601;display:none;max-width:420px;padding:8px 14px;border-radius:10px;background:rgba(18,18,24,.96);border:1px solid rgba(255,255,255,.16);color:#f3f3f7;font:12.5px/1.5 system-ui,"Microsoft YaHei",sans-serif;box-shadow:0 10px 30px rgba(0,0,0,.5);');

  var toastTimer = 0;
  function say(msg, hold) {
    toast.textContent = msg;
    toast.style.display = 'block';
    clearTimeout(toastTimer);
    toastTimer = setTimeout(function () { toast.style.display = 'none'; }, hold || 4200);
  }

  function copyText(text) {
    if (navigator.clipboard && navigator.clipboard.writeText) {
      return navigator.clipboard.writeText(text);
    }
    return new Promise(function (resolve, reject) {
      var area = mk('textarea', 'position:fixed;left:-9999px;top:0;', text);
      document.body.appendChild(area);
      area.select();
      var ok = false;
      try { ok = document.execCommand('copy'); } catch (e) { ok = false; }
      document.body.removeChild(area);
      if (ok) { resolve(); } else { reject(new Error('复制失败')); }
    });
  }

  function smallButton(text, bg) {
    return mk('button', 'all:unset;box-sizing:border-box;padding:4px 10px;border-radius:7px;font-size:12px;cursor:pointer;background:' + (bg || 'rgba(255,255,255,.12)') + ';color:#f3f3f7;white-space:nowrap;', text);
  }

  function badge(text, css) {
    return mk('span', 'flex:0 0 auto;padding:2px 7px;border-radius:6px;font-size:11px;font-weight:600;white-space:nowrap;' + (css || 'background:rgba(255,120,90,.2);color:#ffb199;'), text);
  }

  function qualityBadge(q) {
    var bg = 'background:rgba(255,120,90,.2);color:#ffb199;';
    if (q === '4K') bg = 'background:rgba(160,110,255,.25);color:#cbb0ff;';
    else if (q === '1080P') bg = 'background:rgba(90,200,160,.22);color:#8fe0c2;';
    else if (q === '720P') bg = 'background:rgba(90,160,255,.2);color:#a8c9ff;';
    return badge(q || '未知', bg);
  }

  function row(css) {
    return mk('div', css || 'display:flex;align-items:center;gap:8px;padding:7px 9px;border-radius:9px;background:rgba(255,255,255,.05);margin-bottom:6px;');
  }

  function collectMags() {
    var mags = [], seen = {};
    var anchors = document.querySelectorAll('a[href^="magnet:"]');
    for (var i = 0; i < anchors.length; i++) {
      var a = anchors[i];
      // 有些站点是用脚本给 a.href 赋值的，attribute 可能还是空的，读属性更保险。
      var href = a.getAttribute('href') || a.href || '';
      var bt = (href.match(/btih:([a-z0-9]+)/i) || [])[1] || href;
      if (!bt) bt = 'm' + mags.length + '-' + (a.getAttribute('data-clipboard-text') || '').slice(0, 12);
      if (seen[bt]) continue;
      seen[bt] = 1;
      var dn = '';
      try { dn = decodeURIComponent((href.match(/[?&]dn=([^&]+)/) || [])[1] || ''); } catch (e) { dn = ''; }
      var around = (a.textContent || '') + ' ' + (a.parentNode ? a.parentNode.textContent : '');
      around = around.replace(/\s+/g, ' ');
      mags.push({ key: bt, href: href, dn: dn, around: around, q: qualityOf(dn + ' ' + around), size: sizeOf(around) || sizeOf(dn) });
    }
    return mags;
  }

  function collectLines() {
    var lines = [], seen = {};
    // 站点把线路名放在 .py-tabs 的 li 里，每条线路的剧集放在一个 ul.player 里，
    // 两者顺序一一对应；对不上时退回“页面里所有 /py/ 链接”。
    var tabs = document.querySelectorAll('.py-tabs li');
    var lists = document.querySelectorAll('ul.player');
    if (tabs.length && tabs.length === lists.length) {
      for (var t = 0; t < tabs.length; t++) {
        var a = lists[t].querySelector('a[href*="/py/"]');
        if (!a) continue;
        var href = a.getAttribute('href') || '';
        if (!href || seen[href]) continue;
        seen[href] = 1;
        var name = (tabs[t].textContent || '').replace(/\s+/g, ' ').trim() || '线路 ' + (t + 1);
        lines.push({ key: href, name: name, href: a.href || href, episode: (a.textContent || '').replace(/\s+/g, ' ').trim() });
      }
      if (lines.length) return lines;
    }
    var anchors = document.querySelectorAll('a[href*="/py/"]');
    for (var i = 0; i < anchors.length; i++) {
      var la = anchors[i];
      var lhref = la.getAttribute('href') || '';
      if (!lhref || seen[lhref]) continue;
      seen[lhref] = 1;
      lines.push({
        key: lhref,
        name: (la.textContent || '').replace(/\s+/g, ' ').trim() || '线路 ' + (lines.length + 1),
        href: la.href || lhref,
        episode: (lhref.split('/').pop() || '').replace(/\.html?$/i, '')
      });
    }
    return lines;
  }

  // ===== 状态 =====
  var st = {
    lines: [], mags: [],
    lp: {}, mp: {},          // 线路/磁力测速结果，按 key 存
    probing: false, magProbing: false,
    recQualified: 0, recTotal: 0,
    tab: 'line',
    openLines: false, openMag: false, groups: {},
    built: false
  };

  function probeOf(item, kind) {
    return (kind === 'line' ? st.lp : st.mp)[item.key] || null;
  }

  function speedText(p) {
    if (!p || !p.ok || !p.mbps) return '';
    var mbs = p.mbps / 8;
    if (mbs >= 1) return mbs.toFixed(1) + ' MB/s';
    return (mbs * 1024).toFixed(0) + ' KB/s';
  }

  function verdictOf(p) {
    if (!p) return { text: '未测', color: '#9aa0ad' };
    if (!p.ok) return { text: p.note || '不可用', color: '#ff9b9b' };
    var need = needFor(p.height);
    var ratio = p.mbps / need;
    if (ratio >= 1.4) return { text: '流畅', color: '#8fe0c2' };
    if (ratio >= 1) return { text: '够用', color: '#ffd894' };
    return { text: '会卡', color: '#ff9b9b' };
  }

  function scoreOf(p) {
    if (!p || !p.ok || !p.mbps) return -1;
    return p.mbps / needFor(p.height);
  }

  // 推荐：只要“画质 ≥1080P 且实测带宽达到该画质的流畅线”的链接，按
  // “实测/需求”的比值降序取前三条；达标不足三条时最多补一条同画质但实测
  // 偏慢的作备用，不拿 720P 及以下充数——那样只会让人以为快、结果卡。
  function collect() {
    var all = [];
    st.lines.forEach(function (l) {
      var p = probeOf(l, 'line');
      if (p) all.push({ kind: 'line', item: l, p: p, h: p.height || heightOfQuality(qualityOf(l.name)) });
    });
    st.mags.forEach(function (m) {
      var p = probeOf(m, 'mag');
      if (p) all.push({ kind: 'mag', item: m, p: p, h: p.height || heightOfQuality(m.q) });
    });
    return all;
  }

  function recommend() {
    var all = collect();
    var good = all.filter(function (x) { return x.p.ok && x.h >= 1080 && scoreOf(x.p) >= 1; });
    good.sort(function (a, b) { return scoreOf(b.p) - scoreOf(a.p); });
    var pick = good.slice(0, 3);
    st.recQualified = pick.length;
    if (pick.length < 3) {
      var near = all.filter(function (x) { return x.p.ok && x.h >= 1080 && good.indexOf(x) < 0; });
      near.sort(function (a, b) { return (b.p.mbps || 0) - (a.p.mbps || 0); });
      pick = pick.concat(near.slice(0, 1));
    }
    st.recTotal = all.length;
    return pick;
  }

  function playLine(line, at) {
    say('正在打开线路：' + line.name + ' …', 60000);
    call('webBridge.Play', {
      page: location.href, title: pageTitle(), pic: picOf(), line: line.name,
      episode: line.episode || '', url: line.href, at: at || 0
    }).then(function () {
      say('已开始播放：' + line.name);
      panel.style.display = 'none';
      btn.textContent = '解析本站';
    }).catch(function (e) {
      say('播放失败：' + (e && e.message ? e.message : e), 15000);
    });
  }

  function playMagnet(item, at) {
    say('正在连接种子（最多等 75 秒）：' + (item.dn || '磁力任务') + ' …', 80000);
    call('webBridge.MagnetPlay', {
      page: location.href, title: pageTitle(), pic: picOf(),
      line: '磁力 ' + (item.q || ''),
      episode: '', url: item.href, magnet: item.href, at: at || 0
    }).then(function () {
      say('开始边下边播：' + (item.dn || '磁力任务'));
      panel.style.display = 'none';
      btn.textContent = '解析本站';
    }).catch(function (e) {
      say('磁力播放失败：' + (e && e.message ? e.message : e), 15000);
    });
  }

  function downloadMagnet(item) {
    say('正在加入幕光匣下载（整部种子资源）：' + (item.dn || '磁力任务') + ' …');
    call('webBridge.Magnet', item.dn || '磁力任务', item.href)
      .then(function (res) {
        say(typeof res === 'string' && res ? res : '已加入幕光匣下载任务，可在「下载」页查看进度');
      })
      .catch(function (e) { say('加入下载失败：' + (e && e.message ? e.message : e) + '，可以点“复制”再试'); });
  }

  function playAny(x) {
    if (x.kind === 'line') playLine(x.item, 0);
    else playMagnet(x.item, 0);
  }

  // ===== 测速 =====
  // 线路逐条测、测一条回填一条：面板上的“已完成 N / 总数”会一路往上走，
  // 而不是憋四十多秒一次性刷出来。并发压到 3 条——同时开六个播放页，站点
  // 会直接把后几个请求挡掉，测出来全是“播放页打不开”。失败的放回队尾再试
  // 一次，重试还不行才认。
  function probeLines() {
    if (st.probing || !st.lines.length) return;
    st.probing = true;
    render();
    var queue = st.lines.slice(0, 24);
    var running = 0;

    function one(item) {
      running++;
      call('webBridge.ProbeLines', JSON.stringify([{
        key: item.key, kind: 'line', page: location.href, url: item.href, quality: '', label: item.name
      }])).then(function (raw) {
        var list = asList(raw), got = null;
        if (list) list.forEach(function (r) { if (r && r.key === item.key) got = r; });
        if (got) st.lp[got.key] = got;
        if (!(got && got.ok) && !item._retry) {
          item._retry = 1;
          queue.push(item);
        }
      }).catch(function () {
        if (!item._retry) {
          item._retry = 1;
          queue.push(item);
        }
      }).then(function () {
        running--;
        if (running === 0 && !queue.length) st.probing = false;
        render();
        if (running > 0 || queue.length) next();
      });
    }

    function next() {
      while (running < 3 && queue.length) one(queue.shift());
    }
    next();
  }

  // 磁力只测最可能播得动的几条：优先 1080P，其次 720P、4K，各取一条。
  function magnetCandidates() {
    var want = ['1080P', '4K', '720P', '高清', '蓝光', '其他'];
    var picked = [], seen = {};
    want.forEach(function (q) {
      for (var i = 0; i < st.mags.length; i++) {
        var m = st.mags[i];
        if (m.q !== q || seen[m.key]) continue;
        seen[m.key] = 1;
        picked.push(m);
        break;
      }
    });
    // 再补两条 1080P 的，方便比较不同压制组的速度。
    var extra = 0;
    for (var j = 0; j < st.mags.length && extra < 2; j++) {
      var mm = st.mags[j];
      if (mm.q !== '1080P' || seen[mm.key]) continue;
      seen[mm.key] = 1;
      picked.push(mm);
      extra++;
    }
    return picked.slice(0, 6);
  }

  // 磁力逐条测、测一条回填一条：一次调用测五条要等一分多钟才出结果，
// 中途面板全是“未测速”，看着像坏了。并发仍然控制在 2 条。
  function probeMagnets(items) {
    if (st.magProbing) return;
    var queue = (items && items.length ? items : magnetCandidates()).slice(0, 6);
    if (!queue.length) return;
    st.magProbing = true;
    var total = queue.length, left = total, running = 0;
    say('正在测磁力：' + total + ' 条，约需 1 分半 …', 150000);
    render();

    function one(item) {
      running++;
      call('webBridge.ProbeMagnets', JSON.stringify([{
        key: item.key, kind: 'magnet', page: location.href, url: item.href, quality: item.q, label: item.dn
      }])).then(function (raw) {
        var list = asList(raw);
        if (list.length) {
          var before = Object.keys(st.mp).length;
          list.forEach(function (r) {
            if (!r) return;
            if (!r.key) r.key = item.key;   // 后端没回 key 时用请求里的 key 兜底
            if (r.key) st.mp[r.key] = r;
          });
          if (Object.keys(st.mp).length > before) {
            say('磁力已测 ' + Object.keys(st.mp).length + ' 条', 4000);
          } else {
            var f = list[0] || {};
            say('磁力结果字段对不上：' + JSON.stringify(f).slice(0, 160), 25000);
          }
        } else {
          say('这条磁力没测出结果，原始返回：' + String(raw).slice(0, 120), 15000);
        }
      }).catch(function (e) {
        say('磁力测速出错：' + (e && e.message ? e.message : e), 8000);
      }).then(function () {
        running--;
        left--;
        if (left <= 0) st.magProbing = false;
        render();
        if (left > 0) next();
      });
    }

    function next() {
      while (running < 2 && queue.length) one(queue.shift());
    }
    next();
  }

  // ===== 渲染 =====
  function head() {
    var box = mk('div', 'display:flex;align-items:center;gap:10px;padding-bottom:8px;border-bottom:1px solid rgba(255,255,255,.1);');
    box.appendChild(mk('div', 'flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-size:14px;font-weight:700;', pageTitle()));
    var refresh = smallButton('重新解析');
    refresh.onclick = function () { st.lp = {}; st.mp = {}; scan(false); };
    box.appendChild(refresh);
    var close = smallButton('关闭');
    close.onclick = function () { panel.style.display = 'none'; btn.textContent = '解析本站'; };
    box.appendChild(close);
    return box;
  }

  function statusLine() {
    var text = '', color = '#9aa0ad';
    if (st.probing) { text = '正在实测线路速度 · 已完成 ' + Object.keys(st.lp).length + ' / ' + st.lines.length; color = '#ffd894'; }
    else if (st.magProbing) { text = '正在连种子测磁力 · 已完成 ' + Object.keys(st.mp).length + ' 条，约需 1 分半'; color = '#ffd894'; }
    else {
      var total = st.lines.length + st.mags.length;
      var done = Object.keys(st.lp).length + Object.keys(st.mp).length;
      text = '已测 ' + done + ' / ' + total + ' 条 · 按速度与画质排好序';
    }
    return mk('div', 'margin:8px 0 2px;font-size:11.5px;color:' + color + ';', text);
  }

  function card(x, index, isTop) {
    var r = row(isTop
      ? 'display:flex;align-items:center;gap:8px;padding:9px 10px;border-radius:10px;background:rgba(255,255,255,.07);border:1px solid rgba(255,255,255,.1);margin-bottom:6px;'
      : 'display:flex;align-items:center;gap:8px;padding:7px 9px;border-radius:9px;background:rgba(255,255,255,.05);margin-bottom:6px;');
    var v = verdictOf(x.p);
    var idx = mk('div', 'flex:0 0 16px;font-size:12px;font-weight:700;color:#ffb199;text-align:center;', String(index));
    r.appendChild(idx);
    var q = x.p.height ? (x.p.height >= 2160 ? '4K' : x.p.height + 'P') : (x.item.q || '');
    if (q) r.appendChild(qualityBadge(q));
    var info = mk('div', 'flex:1;min-width:0;');
    var title = x.kind === 'line' ? x.item.name : (x.item.dn || '未命名资源');
    if (title.length > 42) title = title.slice(0, 42) + '…';
    info.appendChild(mk('div', 'font-size:12px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;', title));
    var sub = [];
    var sp = speedText(x.p);
    if (sp) sub.push(sp);
    sub.push(v.text);
    if (x.kind === 'mag' && x.p.peers) sub.push(x.p.peers + ' 节点');
    if (x.kind === 'mag' && x.item.size) sub.push(x.item.size);
    info.appendChild(mk('div', 'font-size:11px;color:' + v.color + ';', sub.join(' · ')));
    r.appendChild(info);
    var play = smallButton('播放', 'rgba(255,110,80,.9)');
    play.onclick = function () { playAny(x); };
    r.appendChild(play);
    return r;
  }

  function sectionTitle(text, open, onToggle, extra) {
    var box = mk('div', 'display:flex;align-items:center;gap:6px;margin:12px 0 6px;cursor:pointer;');
    box.appendChild(mk('div', 'font-size:12px;font-weight:600;color:#9aa0ad;letter-spacing:.03em;', (open ? '▾ ' : '▸ ') + text));
    if (extra) box.appendChild(mk('div', 'font-size:11px;color:#6f7683;', extra));
    box.onclick = onToggle;
    return box;
  }

  function render() {
    var scrollTop = panel.scrollTop;
    panel.textContent = '';
    panel.appendChild(head());
    panel.appendChild(statusLine());

    var rec = recommend();
    if (rec.length) {
      var title = st.recQualified >= rec.length
        ? '推荐播放 · 画质 ≥1080P 且速度够用'
        : '推荐播放 · 画质 ≥1080P';
      panel.appendChild(mk('div', 'margin:10px 0 6px;font-size:12px;font-weight:600;color:#ffb199;letter-spacing:.03em;', title));
      rec.forEach(function (x, i) { panel.appendChild(card(x, i + 1, true)); });
      if (st.recQualified < rec.length) {
        panel.appendChild(mk('div', 'font-size:11px;color:#8f95a1;margin:-2px 0 4px 2px;', '实测带宽达不到这条画质的有 ' + (rec.length - st.recQualified) + ' 条，只留作备用，优先点前面达标的。'));
      } else if (st.recQualified < 3 && st.recTotal >= 3) {
        panel.appendChild(mk('div', 'font-size:11px;color:#8f95a1;margin:-2px 0 4px 2px;', '实测下来够 1080P 流畅播放的只有 ' + st.recQualified + ' 条，其余请展开下面的清单自选。'));
      }
    } else if (!st.probing) {
      panel.appendChild(mk('div', 'margin:10px 0 6px;font-size:12px;color:#9aa0ad;', '没有测到 ≥1080P 且速度够用的链接，下面清单里可以自己挑。'));
    } else {
      panel.appendChild(mk('div', 'margin:10px 0 6px;font-size:12px;color:#9aa0ad;', '测速完成后这里会出现 2–3 条推荐。'));
    }

    // 线路：默认折叠，展开后按实测画质分组。
    if (st.lines.length) {
      panel.appendChild(sectionTitle('全部线路 · ' + st.lines.length, st.openLines, function () {
        st.openLines = !st.openLines;
        render();
      }, st.openLines ? '' : '点击展开其他画质'));
      if (st.openLines) {
        var groups = {};
        st.lines.forEach(function (l) {
          var p = probeOf(l, 'line');
          var q = p && p.height ? (p.height >= 2160 ? '4K' : p.height + 'P') : (p && !p.ok ? '没测通' : (qualityOf(l.name) || '待测'));
          (groups[q] = groups[q] || []).push(l);
        });
        var order = ['4K', '2160P', '1440P', '1080P', '720P', '480P', '蓝光', '高清', '其他', '没测通', '待测'];
        order.forEach(function (q) {
          var list = groups[q];
          if (!list || !list.length) return;
          panel.appendChild(mk('div', 'margin:8px 0 4px;font-size:11.5px;font-weight:600;color:#8d93a1;', q + ' · ' + list.length));
          list.forEach(function (l) {
            var p = probeOf(l, 'line');
            var r = row();
            r.appendChild(mk('div', 'flex:1;min-width:0;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;', l.name));
            if (p) {
              var v = verdictOf(p);
              r.appendChild(mk('div', 'font-size:11px;color:' + v.color + ';white-space:nowrap;', (speedText(p) || '—') + ' · ' + v.text));
            }
            var play = smallButton('在线播放', 'rgba(90,160,255,.85)');
            play.onclick = function () { playLine(l, 0); };
            r.appendChild(play);
            panel.appendChild(r);
          });
        });
      }
    }

    // 磁力：单独一段，第一次展开时才测速。
    if (st.mags.length) {
      if (!st.magProbing && !Object.keys(st.mp).length) {
        var mprobe = smallButton('测磁力速度（4K / 1080P 各一条）', 'rgba(150,120,255,.85)');
        mprobe.onclick = function () { probeMagnets(null); };
        var mbar = mk('div', 'margin:8px 0 2px;');
        mbar.appendChild(mprobe);
        panel.appendChild(mbar);
      }
      panel.appendChild(sectionTitle('磁力下载 · ' + st.mags.length, st.openMag, function () {
        st.openMag = !st.openMag;
        if (st.openMag && !Object.keys(st.mp).length) probeMagnets(null);
        render();
      }, st.openMag ? '' : '点击展开并测速'));
      if (st.openMag) {
        if (st.magProbing) {
          panel.appendChild(mk('div', 'padding:8px 2px;font-size:11.5px;color:#ffd894;', '正在连种子测速：先测 1080P / 4K / 720P 各一条，测一条显示一条…'));
        }
        var mgs = {};
        st.mags.forEach(function (m) {
          var p = probeOf(m, 'mag');
          var q = (p && p.height) ? (p.height >= 2160 ? '4K' : p.height + 'P') : (m.q || '其他');
          (mgs[q] = mgs[q] || []).push(m);
        });
        QUALITY_ORDER.concat(['1440P']).forEach(function (q) {
          var list = mgs[q];
          if (!list || !list.length) return;
          list.sort(function (a, b) {
            var pa = probeOf(a, 'mag'), pb = probeOf(b, 'mag');
            return (pb && pb.mbps ? pb.mbps : -1) - (pa && pa.mbps ? pa.mbps : -1);
          });
          var open = st.groups[q] || false;
          var bar = mk('div', 'display:flex;align-items:center;gap:6px;margin:8px 0 4px;cursor:pointer;');
          bar.appendChild(mk('div', 'font-size:11.5px;font-weight:600;color:#ffb199;', (open ? '▾ ' : '▸ ') + q + ' · ' + list.length));
          var probeOne = mk('div', 'font-size:11px;color:#6f7683;', '点击展开');
          bar.appendChild(probeOne);
          bar.onclick = function () { st.groups[q] = !open; render(); };
          panel.appendChild(bar);
          var show = open ? list : list.slice(0, 1);
          show.forEach(function (m) {
            var p = probeOf(m, 'mag');
            var r = row();
            var info = mk('div', 'flex:1;min-width:0;');
            var nameText = m.dn || '未命名资源';
            if (nameText.length > 46) nameText = nameText.slice(0, 46) + '…';
            info.appendChild(mk('div', 'font-size:11.5px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;', nameText));
            var sub = [];
            if (m.size) sub.push(m.size);
            if (p) {
              var v = verdictOf(p);
              if (speedText(p)) sub.push(speedText(p));
              sub.push(v.text);
              if (p.peers) sub.push(p.peers + ' 节点');
            } else {
              sub.push('未测速');
            }
            info.appendChild(mk('div', 'font-size:10.5px;color:' + (p ? verdictOf(p).color : '#8d93a1') + ';', sub.join(' · ')));
            r.appendChild(info);
            var watch = smallButton('播放', 'rgba(90,160,255,.85)');
            watch.onclick = function () { playMagnet(m, 0); };
            r.appendChild(watch);
            var down = smallButton('下载', 'rgba(255,110,80,.85)');
            down.onclick = function () { downloadMagnet(m); };
            r.appendChild(down);
            var cp = smallButton('复制');
            cp.onclick = function () {
              copyText(m.href).then(function () { say('磁力链接已复制'); })
                .catch(function () { say('复制失败，请手动选中链接'); });
            };
            r.appendChild(cp);
            panel.appendChild(r);
          });
          if (!open && list.length > 1) {
            var more = mk('div', 'font-size:11px;color:#9aa0ad;padding:2px 2px 6px;cursor:pointer;', '展开其余 ' + (list.length - 1) + ' 条 ' + q);
            more.onclick = function () { st.groups[q] = true; render(); };
            panel.appendChild(more);
          }
        });
      }
    }

    if (!st.lines.length && !st.mags.length) {
      panel.appendChild(mk('div', 'padding:14px 2px;color:#9aa0ad;font-size:12.5px;', '这个页面上没找到播放线路或磁力链接。进到影片详情页再点“解析本站”。'));
    }
    panel.scrollTop = scrollTop;
  }

  // 单页站（星际穿越这一族）详情页是 Vue 渲染的，DOM 里既没有磁力 a，也没有
  // 逐条线路的 tab，硬抓只能捞到一两条。这类站点改由 Go 侧走 /res/downurl 接口
  // 解析，字段和 DOM 采集完全一致，这里只做去重合并。
  function mergeParsed(data) {
    if (!data) return 0;
    var added = 0, i, j, hit;
    (data.lines || []).forEach(function (l) {
      hit = false;
      for (j = 0; j < st.lines.length && !hit; j++) {
        if (st.lines[j].key === l.key || st.lines[j].href === l.href) hit = true;
      }
      if (!hit) { st.lines.push(l); added++; }
    });
    (data.mags || []).forEach(function (m) {
      hit = false;
      for (j = 0; j < st.mags.length && !hit; j++) {
        if (st.mags[j].key === m.key) hit = true;
      }
      if (!hit) { st.mags.push(m); added++; }
    });
    return added;
  }

  function finishScan(auto) {
    st.built = true;
    if (st.lines.length || st.mags.length) {
      btn.textContent = '解析本站 · ' + st.lines.length + ' 线路 / ' + st.mags.length + ' 磁力';
    }
    render();
    if (auto !== false) {
      panel.style.display = 'block';
    }
    if (st.lines.length && !Object.keys(st.lp).length && !st.probing) {
      // 一帧之后再发测速，先把清单画出来，别让面板空着等。
      setTimeout(probeLines, 120);
    }
  }

  // 这一族站点会按 TLS/UA/时序判定“不是浏览器”，Go 直读就算借到 cookie 也常被
  // 重新挑战。页面本身就跑在浏览器里、会话也是现成的，先让页面自己 fetch 接口，
  // 只把 JSON 原文交给 Go 做字段映射；页面这条路不通再退回直读。
  function parseViaPage() {
    var html = document.documentElement.outerHTML || '';
    var m = html.match(/const\s+id\s*=\s*'([A-Za-z0-9]{3,32})'\s*;\s*const\s+dir\s*=\s*'([a-z]{2,8})'/);
    if (!m) {
      return Promise.reject(new Error('页面上没有资源接口'));
    }
    var url = location.origin + '/res/downurl/' + m[2] + '/' + m[1];
    return fetch(url, { credentials: 'include', headers: { 'X-Requested-With': 'XMLHttpRequest' } }).then(function (r) {
      if (!r.ok) throw new Error('资源接口 ' + r.status);
      return r.text();
    }).then(function (text) {
      if (!/^\s*\{/.test(text)) throw new Error('资源接口没返回 JSON（登录态可能掉了）');
      return call('webBridge.ParseSiteData', JSON.stringify({
        body: text,
        origin: location.origin,
        title: pageTitle()
      })).then(parseMaybe);
    });
  }

  // 面板可能在页面还没 load 完时就扫了一遍，这时 const 还没进 DOM，正则一失败就
  // 退回 Go 直读，白白多解一次人机验证。还没 load 完就等一下重读，load 完了还
  // 没有才说明这页真没接口。
  function parseViaPageTries(n) {
    return parseViaPage().catch(function (e) {
      var why = (e && e.message) || String(e || '');
      if (n > 1 && document.readyState !== 'complete' && why.indexOf('没有资源接口') >= 0) {
        return new Promise(function (ok) { setTimeout(ok, 300); }).then(function () {
          return parseViaPageTries(n - 1);
        });
      }
      throw e;
    });
  }

  // 央视（cctv.com / cctv.cn / cntv.cn）这一族页面的播放器是 Flash 控件，
  // WebView2 里只会剩个“不支持此插件”的方块，DOM 里也没有 m3u8。但页面自己
  // 跑在浏览器里，视频 ID（32 位 guid）就在它的脚本里，捞出来交给 Go 调央视
  // 官方接口换 m3u8 就能播。专题页对裸请求会甩 error.html，所以必须走这条。
  function isCCTVPage() {
    var h = (location.hostname || '').toLowerCase();
    return /(^|\.)(cctv\.com|cctv\.cn|cntv\.cn)$/.test(h);
  }

  // 专题页会把每一集的 guid 都写在页面里，全收下来：面板里就是一份能点的集表，
  // 不必等用户在网页那边（Flash 控件根本点不动）换集。
  function guidsIn(html) {
    var out = [], seen = {};
    function add(g) {
      g = (g || '').toLowerCase();
      if (!/^[0-9a-f]{32}$/.test(g) || seen[g] || out.length >= 12) return;
      seen[g] = 1; out.push(g);
    }
    var re = /(?:videoCenterId|guid|pid)["']?\s*[:=]\s*["']([0-9a-f]{32})["']/gi, m;
    while ((m = re.exec(html || '')) && out.length < 12) add(m[1]);
    // 页面里还有 data-guid / href 之类的裸写法，兜一层：只收“整串 hex 且被引号包住”的。
    var re2 = /["']([0-9a-f]{32})["']/gi;
    while ((m = re2.exec(html || '')) && out.length < 12) add(m[1]);
    return out;
  }

  function cctvGuid() {
    var g = (window.guid && /^[0-9a-f]{32}$/i.test(String(window.guid))) ? String(window.guid).toLowerCase() : '';
    if (g) return [g];
    var list = guidsIn(document.documentElement.outerHTML || '');
    if (list.length) return list;
    // 播放器有时被塞在同源 iframe 里，guid 在子文档。
    var fs = document.querySelectorAll('iframe'), i, d, w;
    for (i = 0; i < fs.length && !list.length; i++) {
      try {
        d = fs[i].contentDocument;
        w = fs[i].contentWindow;
        if (w && w.guid && /^[0-9a-f]{32}$/i.test(String(w.guid))) list = [String(w.guid).toLowerCase()];
        if (!list.length && d) list = guidsIn(d.documentElement.outerHTML || '');
      } catch (e) {}
    }
    return list;
  }

  function parseCCTV() {
    var gs = cctvGuid();
    if (!gs.length) return Promise.reject(new Error('这页没找到央视视频 ID'));
    return call('webBridge.CCTV', JSON.stringify({ guids: gs, page: location.href, title: pageTitle() })).then(parseMaybe);
  }

  function scan(auto) {
    st.lines = collectLines();
    st.mags = collectMags();
    // DOM 抓得残缺（单页站就是这样）就再走一遍接口解析，两边的结果合并去重。
    if (st.lines.length >= 2 && st.mags.length >= 2) {
      finishScan(auto);
      return;
    }
    btn.textContent = '解析中…';
    var start;
    if (isCCTVPage()) {
      start = parseCCTV().catch(function (e) {
        call('webBridge.Note', '央视解析没成：' + ((e && e.message) || e));
        return parseViaPageTries(3);
      });
    } else {
      start = parseViaPageTries(3);
    }
    start.catch(function (e) {
      var why = (e && e.message) || String(e || '');
      call('webBridge.Note', '页面内解析没成：' + why);
      // 页面内这条路走不通（不是这一族站点、或接口还要别的头），退回 Go 直读。
      return call('webBridge.ParseSite', location.href).then(parseMaybe);
    }).then(function (data) {
      var added = mergeParsed(data);
      if (added || (data && (data.lines || []).length)) {
        say('接口解析：' + (data.title || pageTitle()) + ' · ' + st.lines.length + ' 线路 / ' + st.mags.length + ' 磁力');
      } else {
        call('webBridge.Note', '接口解析回来是空的：' + JSON.stringify(data).slice(0, 120));
      }
      finishScan(auto);
    }).catch(function (e) {
      var why = (e && e.message) || String(e || '未知原因');
      call('webBridge.Note', '接口解析失败：' + why);
      say('接口解析失败：' + why);
      finishScan(auto);
    });
  }

  function toggle() {
    if (panel.style.display === 'none') {
      panel.style.display = 'block';
      btn.textContent = '收起';
      if (!st.built) scan(true);
    } else {
      panel.style.display = 'none';
      btn.textContent = st.lines.length || st.mags.length ? ('解析本站 · ' + st.lines.length + ' 线路 / ' + st.mags.length + ' 磁力') : '解析本站';
    }
  }

  btn.onclick = toggle;
  root.appendChild(btn);
  root.appendChild(panel);
  document.body.appendChild(root);
  document.body.appendChild(toast);

  window.__xmSpider = {
    refresh: function () { if (panel.style.display !== 'none') { st.built = false; scan(true); } },
    scan: scan,
    toggle: toggle,
    render: render,
    // auto 续播：有磁力链接就按磁力续，否则按上次的线路名找回同一条线路。
    // 单页站的线路只在接口里，DOM 抓不到，所以本地找不到就现解析一次再找。
    auto: function (lineName, at, magnet) {
      if (magnet) {
        playMagnet({ href: magnet, dn: pageTitle(), around: '', q: '' }, at || 0);
        return lineName || '磁力续播';
      }
      var want = (lineName || '').trim();
      function pick() {
        var lines = st.lines.length ? st.lines : collectLines();
        if (!lines.length) return null;
        var hit = null;
        for (var i = 0; i < lines.length && !hit; i++) {
          if (!want) break;
          if (lines[i].name === want || lines[i].name.indexOf(want) >= 0 || want.indexOf(lines[i].name) >= 0) hit = lines[i];
        }
        return hit || lines[0];
      }
      var hit = pick();
      if (hit) { playLine(hit, at || 0); return hit.name; }
      say('正在找回上次的线路…', 20000);
      parseViaPageTries(3).catch(function () {
        return call('webBridge.ParseSite', location.href).then(parseMaybe);
      }).then(function (data) {
        mergeParsed(data);
        var h = pick();
        if (h) { playLine(h, at || 0); return; }
        say('没找到上次那条线路，手动点一条吧', 12000);
      }).catch(function (e) {
        var why = (e && e.message) ? e.message : '';
        call('webBridge.Note', '续播失败：' + (why || e));
        say(why || '续播失败，手动点一条线路吧', 15000);
      });
      return want || '续播';
    }
  };

  // 进详情页就自动解析：不必再手动点一次按钮。单页站（星际穿越这一族）的
  // 线路不在 DOM 里，只有页头那句 const id='…';const dir='…'，认它也算详情页。
  var hasDetail = document.querySelectorAll('a[href*="/py/"]').length > 0 ||
    document.querySelectorAll('a[href^="magnet:"]').length > 0 ||
    /const\s+id\s*=\s*'[A-Za-z0-9]{3,32}'\s*;\s*const\s+dir\s*=/.test(document.documentElement.outerHTML || '');
  if (hasDetail) {
    scan(true);
  }
  return 'ok';
})()`
