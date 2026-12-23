package main

// remotePage 是手机打开的那一页。故意写成单文件、无外部依赖：手机浏览器打开
// 就能用，所有请求都带上地址里的配对码。
//
// 配色和动效照 LxMine（安卓版 mine-stage/lxmine/style.css）那套深色舞台：
// 近黑底 + 青绿/暖金两团舞台光 + 金色强调色 + 半透磨砂面，动效走
// cubic-bezier(.2,1.16,.3,1) 的弹簧手感。
const remotePage = `<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">
<meta name="theme-color" content="#07080a">
<title>幕光匣遥控</title>
<style>
  :root {
    color-scheme: dark;
    --bg: #07080a;
    --text: #f5f4f2;
    --muted: #9b9c9f;
    --line: rgba(255, 255, 255, .1);
    --accent: #f4d28a;
    --accent-ink: #14120b;
    --glass: rgba(10, 12, 14, .44);
    --spring: cubic-bezier(.2, 1.16, .3, 1);
    --radius: 20px;
  }
  * { box-sizing: border-box; -webkit-tap-highlight-color: transparent; }
  html, body { min-height: 100%; }
  body {
    margin: 0; padding: 18px 14px 34px; color: var(--text); overflow-x: hidden;
    font: 15px/1.55 "HarmonyOS Sans SC", "PingFang SC", "Microsoft YaHei", -apple-system, sans-serif;
    background:
      radial-gradient(90% 62% at 50% 112%, rgba(83, 115, 106, .55) 0%, transparent 62%),
      radial-gradient(60% 44% at 84% -6%, rgba(211, 182, 111, .20) 0%, transparent 70%),
      linear-gradient(180deg, #060708 0%, #0f1b1f 52%, #050607 100%);
    background-attachment: fixed;
  }
  body::after {
    content: ""; position: fixed; inset: 0; z-index: 0; pointer-events: none;
    background: radial-gradient(130% 90% at 50% 45%, transparent 35%, rgba(0, 0, 0, .55) 100%);
  }
  .wrap { position: relative; z-index: 1; max-width: 640px; margin: 0 auto; }
  h1 { font-size: 19px; margin: 0 0 2px; letter-spacing: .4px; }
  .sub { color: var(--muted); font-size: 12.5px; margin-bottom: 14px; }
  .card {
    background: var(--glass); border: .5px solid rgba(255, 255, 255, .16);
    border-radius: var(--radius); padding: 15px; margin-bottom: 12px; min-width: 0;
    backdrop-filter: blur(16px) saturate(1.1); -webkit-backdrop-filter: blur(16px) saturate(1.1);
    box-shadow: inset 0 .75px 0 rgba(255, 255, 255, .18), inset 0 -.75px 0 rgba(255, 255, 255, .1),
                0 14px 34px rgba(0, 0, 0, .34);
    animation: rise .5s var(--spring) both;
  }
  .title { font-size: 15.5px; font-weight: 600; margin-bottom: 6px; word-break: break-all; }
  .meta { color: var(--muted); font-size: 12.5px; }
  .bar { height: 4px; background: rgba(255, 255, 255, .12); border-radius: 2px; margin: 10px 0 12px; overflow: hidden; }
  .bar > i { display: block; height: 100%; width: 0; background: var(--accent); border-radius: 2px; transition: width .4s var(--spring); }
  .row { display: flex; gap: 10px; flex-wrap: wrap; }
  button {
    flex: 1 1 auto; min-width: 84px; padding: 11px 12px; border-radius: 13px;
    border: .5px solid rgba(255, 255, 255, .14); background: rgba(255, 255, 255, .08);
    color: var(--text); font-size: 14.5px; font-weight: 600; cursor: pointer;
    transition: transform .18s cubic-bezier(.2, .8, .2, 1), background .2s ease;
  }
  button:active { transform: scale(.96); }
  button:disabled { opacity: .55; }
  button.primary {
    background: linear-gradient(180deg, #fbe6b4, var(--accent)); border-color: transparent;
    color: var(--accent-ink); box-shadow: 0 8px 22px rgba(244, 210, 138, .18), inset 0 1px 0 rgba(255, 255, 255, .5);
  }
  input, select {
    width: 100%; padding: 11px 12px; border-radius: 13px; border: .5px solid rgba(255, 255, 255, .16);
    background: rgba(0, 0, 0, .32); color: var(--text); font-size: 14.5px;
    transition: border-color .2s ease, background .2s ease;
  }
  input:focus, select:focus { outline: none; border-color: rgba(244, 210, 138, .65); background: rgba(0, 0, 0, .42); }
  label { display: block; color: var(--muted); font-size: 12.5px; margin: 10px 0 5px; }
  .msg { font-size: 12.5px; margin-top: 10px; color: var(--muted); word-break: break-all; }
  .msg.err { color: #ff9c8a; }
  .msg.ok { color: #8fd9a8; }
  .range { display: flex; align-items: center; gap: 10px; margin-top: 12px; min-width: 0; }
  .range > span { flex: 0 0 auto; white-space: nowrap; }
  .range input[type=range] { flex: 1 1 0; width: auto; min-width: 0; padding: 0; background: none; border: none; accent-color: var(--accent); }

  /* ---- 模式切换：搜影视 / 看直播 ---- */
  .seg {
    position: relative; display: flex; gap: 4px; padding: 4px; margin: 16px 0 8px;
    border-radius: 17px; background: rgba(255, 255, 255, .06); border: .5px solid var(--line);
  }
  .seg button {
    position: relative; z-index: 1; flex: 1; min-width: 0; border: 0; background: transparent;
    color: var(--muted); font-weight: 650; padding: 9px 0; border-radius: 13px;
    transition: color .26s ease;
  }
  .seg button.on { color: var(--accent-ink); }
  .seg-pill {
    position: absolute; top: 4px; left: 4px; height: calc(100% - 8px); width: calc(50% - 6px);
    border-radius: 13px; background: linear-gradient(180deg, #fbe6b4, var(--accent));
    box-shadow: 0 8px 20px rgba(244, 210, 138, .22), inset 0 1px 0 rgba(255, 255, 255, .55);
    transition: transform .42s var(--spring);
  }
  .seg.vod .seg-pill { transform: translateX(calc(100% + 4px)); }
  .modehint { margin: 2px 2px 12px; color: var(--muted); font-size: 12.5px; transition: opacity .24s ease; }

  /* ---- 折叠：同一时间只开一边 ---- */
  .pane {
    overflow: hidden; max-height: 0; opacity: 0; transform: translateY(-8px);
    transition: max-height .46s var(--spring), opacity .26s ease, transform .46s var(--spring);
  }
  .pane.open { max-height: 3200px; opacity: 1; transform: none; }
  /* 收起时连内边距/描边一起收掉，否则会留一条被切掉一半的玻璃条 */
  .card.pane {
    padding-top: 0; padding-bottom: 0; margin-bottom: 0; border-width: 0; box-shadow: none;
    transition: max-height .46s var(--spring), opacity .26s ease, transform .46s var(--spring),
                padding .46s var(--spring), margin .46s var(--spring), border-width .3s ease, box-shadow .3s ease;
  }
  .card.pane.open {
    padding-top: 15px; padding-bottom: 15px; margin-bottom: 12px; border-width: .5px;
    box-shadow: inset 0 .75px 0 rgba(255, 255, 255, .18), inset 0 -.75px 0 rgba(255, 255, 255, .1),
                0 14px 34px rgba(0, 0, 0, .34);
  }

  /* ---- 搜索结果 ---- */
  .hit {
    display: flex; gap: 10px; align-items: center; padding: 9px; margin-top: 8px;
    border-radius: 15px; background: rgba(255, 255, 255, .055); border: .5px solid rgba(255, 255, 255, .1);
    animation: rise .44s var(--spring) both;
    transition: transform .2s cubic-bezier(.2, .8, .2, 1), background .2s ease;
  }
  .hit:active { transform: scale(.985); background: rgba(255, 255, 255, .11); }
  .hit img { width: 46px; height: 64px; border-radius: 10px; object-fit: cover; background: #141618; flex: 0 0 auto; }
  .hit .body { flex: 1 1 auto; min-width: 0; }
  .hit .name { font-size: 14.5px; font-weight: 600; word-break: break-all; }
  .hit .note { color: var(--muted); font-size: 12px; margin-top: 2px; }
  .hit .go { flex: 0 0 auto; color: var(--accent); font-size: 12.5px; font-weight: 650; }
  .spin {
    display: inline-block; width: 12px; height: 12px; margin-right: 6px; vertical-align: -1px;
    border: 2px solid rgba(255, 255, 255, .25); border-top-color: var(--accent); border-radius: 50%;
    animation: turn .8s linear infinite;
  }
  .lines { display: flex; flex-wrap: wrap; gap: 7px; margin-top: 10px; }
  .chip {
    border: .5px solid var(--line); background: rgba(255, 255, 255, .07); color: var(--text);
    padding: 7px 11px; border-radius: 11px; font-size: 13px; font-weight: 550; flex: 0 0 auto; min-width: 0;
    transition: transform .18s cubic-bezier(.2, .8, .2, 1), background .2s ease, color .2s ease;
  }
  .chip:active { transform: scale(.94); }
  .chip.on { background: var(--accent); border-color: transparent; color: var(--accent-ink); }
  .epbox { max-height: 264px; overflow-y: auto; margin-top: 2px; }
  .file { display: flex; gap: 10px; align-items: flex-start; padding: 9px 0; border-top: .5px solid rgba(255, 255, 255, .08); min-width: 0; }
  .file:first-of-type { border-top: none; }
  .fbody { flex: 1 1 auto; min-width: 0; }
  .fname { font-size: 13.5px; word-break: break-all; }
  .fmeta { color: var(--muted); font-size: 11.5px; margin-top: 2px; word-break: break-all; }
  .fnote { color: #f0d9a8; font-size: 12px; margin-top: 3px; word-break: break-all; }
  .fgo { flex: 0 0 auto; padding: 7px 12px; min-width: 0; font-size: 13px; border-radius: 10px; }
  .hint { color: #7c8489; font-size: 11.5px; margin-top: 8px; }
  .upbar { height: 4px; background: rgba(255, 255, 255, .12); border-radius: 2px; margin-top: 10px; overflow: hidden; display: none; }
  .upbar > i { display: block; height: 100%; width: 0; background: var(--accent); transition: width .2s; }
  .toast {
    position: fixed; left: 50%; bottom: 26px; transform: translate(-50%, 14px); z-index: 30;
    padding: 10px 16px; border-radius: 13px; background: rgba(20, 18, 11, .92); color: var(--accent-ink);
    background-color: var(--accent); font-size: 13.5px; font-weight: 650; opacity: 0; pointer-events: none;
    transition: opacity .24s ease, transform .32s var(--spring);
  }
  .toast.show { opacity: 1; transform: translate(-50%, 0); }
  @keyframes rise { from { opacity: 0; transform: translateY(10px); } to { opacity: 1; transform: none; } }
  @keyframes turn { to { transform: rotate(360deg); } }
  @media (prefers-reduced-motion: reduce) {
    * { animation-duration: .001s !important; transition-duration: .001s !important; }
  }
</style>
</head>
<body>
<div class="wrap">
  <h1>幕光匣遥控</h1>
  <div class="sub">同一 Wi-Fi 下可用 · 地址里带配对码才能连上</div>

  <div class="card" id="nowCard">
    <div class="title" id="title">未在播放</div>
    <div class="meta" id="meta">—</div>
    <div class="bar"><i id="progress"></i></div>
    <div class="row">
      <button class="primary" id="toggle">播放 / 暂停</button>
      <button id="stop">停止</button>
    </div>
    <div class="range">
      <span class="meta">音量</span>
      <input type="range" id="volume" min="0" max="100" value="80">
      <span class="meta" id="volumeLabel">80</span>
    </div>
  </div>

  <div class="seg" id="seg">
    <span class="seg-pill"></span>
    <button id="segLive" class="on">看直播</button>
    <button id="segVod">搜影视</button>
  </div>
  <div class="modehint" id="modeHint">现在是直播控制：片库搜索已收起。</div>

  <div class="pane open" id="paneLive">
    <div class="card">
      <div class="title">切台</div>
      <label>直播频道</label>
      <select id="channel"><option value="">（还没加载频道）</option></select>
      <div class="row" style="margin-top:10px">
        <button class="primary" id="switch">切到这个台</button>
      </div>
    </div>

    <div class="card">
      <div class="title">投链接</div>
      <label>视频直链（mp4 / m3u8）或直播单源</label>
      <input id="playURL" placeholder="https://… 或 http://…">
      <div class="row" style="margin-top:10px">
        <button class="primary" id="playBtn">投到电脑播放</button>
      </div>
    </div>

    <div class="card">
      <div class="title">加片源</div>
      <label>影视配置地址或直播源（m3u / txt）</label>
      <input id="sourceURL" placeholder="https://…/config.json 或 /live.m3u">
      <div class="row" style="margin-top:10px">
        <button class="primary" id="sourceBtn">检测并添加</button>
      </div>
      <div class="msg" id="sourceMsg"></div>
    </div>
  </div>

  <div class="pane" id="paneVod">
    <div class="card">
      <div class="title">搜影视剧</div>
      <div class="meta">在电脑的整个片库里搜，搜到点一部，选线路和集数就能开播。</div>
      <div class="row" style="margin-top:10px; flex-wrap:nowrap">
        <input id="q" placeholder="片名，例如：流浪地球" style="flex:1 1 auto">
        <button class="primary" id="searchBtn" style="flex:0 0 auto; min-width:76px">搜索</button>
      </div>
      <div class="msg" id="searchMsg"></div>
      <div id="hits"></div>
    </div>

    <div class="card pane" id="titlePanel">
      <div class="row" style="flex-wrap:nowrap; align-items:center">
        <img id="titlePic" alt="" style="width:46px;height:64px;border-radius:10px;object-fit:cover;background:#141618;flex:0 0 auto">
        <div style="flex:1 1 auto; min-width:0">
          <div class="title" id="titleName" style="margin-bottom:2px">—</div>
          <div class="meta" id="titleNote">—</div>
        </div>
        <button id="titleClose" style="flex:0 0 auto; min-width:0; padding:8px 11px; font-size:13px">收起</button>
      </div>
      <div class="lines" id="lineTabs"></div>
      <div class="epbox"><div class="lines" id="epChips"></div></div>
    </div>
  </div>

  <div class="card">
    <div class="title">传文件</div>
    <div class="meta" id="shareFolder">同一 Wi-Fi 下，电脑和手机互相传</div>
    <label>选文件传给电脑（可多选）</label>
    <input type="file" id="upFile" multiple>
    <label>给这次传的文件加个标注（可不填）</label>
    <input id="upNote" placeholder="例如：第三集字幕 / 给客厅电视用">
    <div class="row" style="margin-top:10px">
      <button class="primary" id="upBtn">传上去</button>
      <button id="shareRefresh">刷新</button>
    </div>
    <div class="upbar" id="upBar"><i id="upFill"></i></div>
    <div class="msg" id="shareMsg"></div>
    <div id="shareList"></div>
  </div>
</div>
<div class="toast" id="toast"></div>

<script>
const token = new URLSearchParams(location.search).get('t') || '';
const api = (path, opts) => {
  const url = path + (path.includes('?') ? '&' : '?') + 't=' + encodeURIComponent(token);
  return fetch(url, opts).then(async r => {
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(data.err || ('请求失败 ' + r.status));
    return data;
  });
};
const post = (path, body) => api(path, {
  method: 'POST',
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify(body)
});
const $ = id => document.getElementById(id);

function fmt(sec) {
  if (!sec || sec <= 0) return '--:--';
  const s = Math.floor(sec);
  return Math.floor(s / 60) + ':' + String(s % 60).padStart(2, '0');
}
let toastTimer = 0;
function toast(text) {
  const box = $('toast');
  box.textContent = text;
  box.classList.add('show');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => box.classList.remove('show'), 1800);
}

// ---- 两种遥控模式：同一时间只展开一边 ----
let mode = localStorage.getItem('zp.remote.mode') || 'live';
function setMode(next) {
  mode = next;
  try { localStorage.setItem('zp.remote.mode', next); } catch (e) {}
  const vod = next === 'vod';
  $('seg').classList.toggle('vod', vod);
  $('segLive').classList.toggle('on', !vod);
  $('segVod').classList.toggle('on', vod);
  $('paneLive').classList.toggle('open', !vod);
  $('paneVod').classList.toggle('open', vod);
  $('modeHint').textContent = vod
    ? '现在是片库搜索：直播控制已收起，点「看直播」回去切台。'
    : '现在是直播控制：片库搜索已收起，点「搜影视」去搜片子。';
}
$('segLive').onclick = () => setMode('live');
$('segVod').onclick = () => setMode('vod');
setMode(mode);

let dragging = false;

async function refresh() {
  try {
    const st = await api('/api/state');
    $('title').textContent = st.title || (st.live ? '直播中' : '未在播放');
    const parts = [];
    if (st.live) parts.push('直播');
    else if (st.duration > 0) parts.push(fmt(st.position) + ' / ' + fmt(st.duration));
    if (st.channels > 0) parts.push(st.channels + ' 个频道');
    if (st.error) parts.push(st.error);
    $('meta').textContent = parts.join(' · ') || '—';
    const pct = st.duration > 0 ? Math.min(100, st.position / st.duration * 100) : 0;
    $('progress').style.width = pct + '%';
    if (!dragging) {
      $('volume').value = Math.round((st.volume || 0) * 100);
      $('volumeLabel').textContent = $('volume').value;
    }
  } catch (e) {
    $('meta').textContent = e.message;
  }
}

async function loadChannels() {
  try {
    const list = await api('/api/channels');
    const sel = $('channel');
    if (!list.length) {
      setTimeout(loadChannels, 4000);
      return;
    }
    if (sel.dataset.loaded === String(list.length) && sel.options.length === list.length) return;
    sel.dataset.loaded = String(list.length);
    sel.innerHTML = '';
    list.forEach(ch => {
      const opt = document.createElement('option');
      opt.value = String(ch.index);
      opt.textContent = ch.group ? (ch.group + ' · ' + ch.name) : ch.name;
      sel.appendChild(opt);
    });
  } catch (e) { /* 没有频道就不显示 */ }
}

$('toggle').onclick = () => post('/api/command', { cmd: 'toggle' }).catch(e => toast(e.message));
$('stop').onclick = () => post('/api/command', { cmd: 'stop' }).catch(e => toast(e.message));
$('volume').oninput = () => { $('volumeLabel').textContent = $('volume').value; dragging = true; };
$('volume').onchange = () => {
  dragging = false;
  post('/api/command', { cmd: 'volume', value: Number($('volume').value) / 100 }).catch(e => toast(e.message));
};
$('switch').onclick = () => {
  const v = $('channel').value;
  if (v === '') return;
  post('/api/play', { channel: Number(v) }).then(() => toast('已切到 ' + $('channel').selectedOptions[0].textContent)).catch(e => toast(e.message));
};
$('playBtn').onclick = async () => {
  const url = $('playURL').value.trim();
  if (!url) return;
  try { await post('/api/play', { url }); $('playURL').value = ''; toast('开始播放'); }
  catch (e) { toast(e.message); }
};
$('sourceBtn').onclick = async () => {
  const url = $('sourceURL').value.trim();
  const box = $('sourceMsg');
  if (!url) return;
  box.className = 'msg';
  box.textContent = '正在检测…';
  try {
    const r = await post('/api/source', { url });
    box.className = 'msg ok';
    box.textContent = (r.duplicate ? '已存在：' : '已添加：') + (r.detail || r.kind);
    $('sourceURL').value = '';
    loadChannels();
  } catch (e) {
    box.className = 'msg err';
    box.textContent = e.message;
  }
};

// ---- 搜影视剧 ----
let searchSeq = 0;
let currentLine = 0;
let pollTimer = 0;
let openTitleName = '';

function renderHits(items) {
  const box = $('hits');
  box.innerHTML = '';
  items.forEach((item, i) => {
    const hit = document.createElement('div');
    hit.className = 'hit';
    hit.style.animationDelay = Math.min(i * 28, 320) + 'ms';
    const img = document.createElement('img');
    img.loading = 'lazy';
    img.alt = '';
    if (item.pic) img.src = item.pic;
    img.onerror = () => { img.style.visibility = 'hidden'; };
    const body = document.createElement('div');
    body.className = 'body';
    const name = document.createElement('div');
    name.className = 'name';
    name.textContent = item.title;
    const note = document.createElement('div');
    note.className = 'note';
    note.textContent = [item.year, item.note].filter(Boolean).join(' · ');
    body.appendChild(name);
    body.appendChild(note);
    const go = document.createElement('div');
    go.className = 'go';
    go.textContent = '选集 ›';
    hit.appendChild(img);
    hit.appendChild(body);
    hit.appendChild(go);
    hit.onclick = () => openTitle(item);
    box.appendChild(hit);
  });
}

async function doSearch() {
  const q = $('q').value.trim();
  if (!q) { $('q').focus(); return; }
  const seq = ++searchSeq;
  $('hits').innerHTML = '';
  $('searchMsg').className = 'msg';
  $('searchMsg').innerHTML = '<span class="spin"></span>正在问片库里的站点，最多等 8 秒…';
  $('searchBtn').disabled = true;
  $('titlePanel').classList.remove('open');
  clearTimeout(pollTimer);
  try {
    const r = await api('/api/search?q=' + encodeURIComponent(q));
    if (seq !== searchSeq) return;
    if (r.err) {
      $('searchMsg').className = 'msg err';
      $('searchMsg').textContent = r.err;
      return;
    }
    const items = r.items || [];
    renderHits(items);
    $('searchMsg').className = 'msg';
    $('searchMsg').textContent = items.length
      ? ('找到 ' + items.length + ' 部，点一部去选线路和集数')
      : '没搜到，换个片名或再点一次搜索';
  } catch (e) {
    if (seq !== searchSeq) return;
    $('searchMsg').className = 'msg err';
    $('searchMsg').textContent = e.message;
  } finally {
    if (seq === searchSeq) $('searchBtn').disabled = false;
  }
}
$('searchBtn').onclick = doSearch;
$('q').addEventListener('keydown', e => { if (e.key === 'Enter') doSearch(); });
$('titleClose').onclick = () => {
  clearTimeout(pollTimer);
  $('titlePanel').classList.remove('open');
  openTitleName = '';
};

async function openTitle(item) {
  openTitleName = item.title;
  currentLine = 0;
  $('titlePanel').classList.add('open');
  setTimeout(() => $('titlePanel').scrollIntoView({ behavior: 'smooth', block: 'nearest' }), 140);
  $('titleName').textContent = item.title;
  $('titleNote').textContent = '正在让电脑打开…';
  $('lineTabs').innerHTML = '';
  $('epChips').innerHTML = '';
  const pic = $('titlePic');
  if (item.pic) { pic.src = item.pic; pic.style.visibility = 'visible'; } else { pic.removeAttribute('src'); pic.style.visibility = 'hidden'; }
  try {
    await post('/api/title', { name: item.title, pic: item.pic || '' });
  } catch (e) {
    $('titleNote').textContent = e.message;
    return;
  }
  waitTitle(0);
}

function waitTitle(tries) {
  clearTimeout(pollTimer);
  pollTimer = setTimeout(async () => {
    if (openTitleName === '') return;
    try {
      const st = await api('/api/title');
      const same = !st.name || st.name === openTitleName;
      if (st.ready && same) {
        $('titleNote').textContent = '点一集就在电脑上开播';
        renderLines(st.lines || []);
        return;
      }
      $('titleNote').innerHTML = '<span class="spin"></span>' + (same ? (st.note || '正在找能播的站点…') : '等电脑切到这部…');
    } catch (e) {
      $('titleNote').textContent = e.message;
    }
    if (tries < 30) waitTitle(tries + 1);
    else $('titleNote').textContent = '电脑那边还没读出来，回电脑上看看是不是站点都失效了';
  }, 900);
}

function renderLines(lines) {
  const tabs = $('lineTabs');
  tabs.innerHTML = '';
  if (!lines.length) {
    $('titleNote').textContent = '这部片没有能播的线路';
    return;
  }
  lines.forEach((line, i) => {
    const chip = document.createElement('button');
    chip.className = 'chip' + (i === currentLine ? ' on' : '');
    chip.textContent = line.name + ' · ' + line.episodes.length + ' 集';
    chip.onclick = () => { currentLine = i; renderLines(lines); };
    tabs.appendChild(chip);
  });
  const box = $('epChips');
  box.innerHTML = '';
  const line = lines[Math.min(currentLine, lines.length - 1)];
  const eps = line.episodes || [];
  eps.forEach((name, i) => {
    const chip = document.createElement('button');
    chip.className = 'chip';
    chip.textContent = epLabel(name, i, eps.length);
    chip.onclick = () => playEpisode(line.name, i, chip);
    box.appendChild(chip);
  });
}

// 站点给的集名常常只是「播放」「高清」这种废话，单片就叫「正片」，
// 多集就退回「第 N 集」，免得一排一模一样的按钮。
const epGeneric = /^(播放|正片|高清|HD|超清|在线观看|立即播放)$/i;
function epLabel(name, i, total) {
  const t = (name || '').trim();
  if (!t || epGeneric.test(t)) return total > 1 ? ('第 ' + (i + 1) + ' 集') : '正片';
  return t;
}

async function playEpisode(line, index, chip) {
  try {
    await post('/api/episode', { line, index });
    const all = $('epChips').querySelectorAll('.chip');
    all.forEach(el => el.classList.remove('on'));
    if (chip) chip.classList.add('on');
    const label = chip ? chip.textContent : '';
    toast(label && label !== '正片' ? ('已开始播放 · ' + label) : '已开始播放');
  } catch (e) {
    toast(e.message);
  }
}

refresh();
loadChannels();

// ---- 传文件 ----
const humanSize = n => {
  if (!n) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0, v = n;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return (i ? v.toFixed(1) : v) + ' ' + units[i];
};
const shareWhen = at => {
  const d = new Date(at);
  if (!at || isNaN(d.getTime())) return '—';
  const now = new Date();
  const hm = String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
  return d.toDateString() === now.toDateString() ? hm : (d.getMonth() + 1) + '-' + d.getDate() + ' ' + hm;
};
const shareMsg = (text, cls) => { const box = $('shareMsg'); box.className = 'msg ' + (cls || ''); box.textContent = text; };
const shareHeading = (list, text) => {
  const h = document.createElement('div');
  h.className = 'meta';
  h.style.margin = '12px 0 2px';
  h.textContent = text;
  list.appendChild(h);
};
function shareRow(item, downloadable) {
  const row = document.createElement('div');
  row.className = 'file';
  const body = document.createElement('div');
  body.className = 'fbody';
  const name = document.createElement('div');
  name.className = 'fname';
  name.textContent = item.name;
  const meta = document.createElement('div');
  meta.className = 'fmeta';
  const bits = [humanSize(item.size)];
  if (item.dir === 'out') bits.push('电脑 · ' + shareWhen(item.at));
  else bits.push('已存到电脑');
  meta.textContent = bits.join(' · ');
  body.appendChild(name);
  body.appendChild(meta);
  if (item.note) {
    const note = document.createElement('div');
    note.className = 'fnote';
    note.textContent = '标注：' + item.note;
    body.appendChild(note);
  }
  row.appendChild(body);
  if (downloadable) {
    const go = document.createElement('button');
    go.className = 'fgo';
    go.textContent = '下载';
    go.onclick = () => { location.href = '/api/share/file?id=' + encodeURIComponent(item.id) + '&t=' + encodeURIComponent(token); };
    row.appendChild(go);
  }
  return row;
}
async function loadShare() {
  try {
    const data = await api('/api/share');
    if (data.folder) $('shareFolder').textContent = '电脑收件目录：' + data.folder;
    const list = $('shareList');
    list.innerHTML = '';
    const incoming = (data.items || []).filter(x => x.dir === 'out');
    const uploaded = (data.items || []).filter(x => x.dir === 'in');
    if (!incoming.length && !uploaded.length) {
      const hint = document.createElement('div');
      hint.className = 'hint';
      hint.textContent = '还没有文件。电脑上「互传」页加进来的文件会出现在这里。';
      list.appendChild(hint);
      return;
    }
    if (incoming.length) {
      shareHeading(list, '电脑发来的 · 点下载');
      incoming.forEach(it => list.appendChild(shareRow(it, true)));
    }
    if (uploaded.length) {
      shareHeading(list, '我传上去的');
      uploaded.forEach(it => list.appendChild(shareRow(it, false)));
    }
  } catch (e) {
    shareMsg(e.message, 'err');
  }
}
function uploadBatch() {
  const files = Array.from($('upFile').files || []);
  if (!files.length) { shareMsg('先选文件', 'err'); return; }
  const note = $('upNote').value.trim();
  const total = files.reduce((sum, f) => sum + f.size, 0) || 1;
  let done = 0;
  const bar = $('upBar'), fill = $('upFill');
  bar.style.display = 'block';
  fill.style.width = '0%';
  const setPct = pct => { fill.style.width = Math.max(0, Math.min(100, pct)) + '%'; };
  let lastAt = Date.now(), lastSent = 0, speed = 0, lastDraw = 0;
  const report = sent => {
    const now = Date.now();
    if (now - lastDraw < 200) return;
    lastDraw = now;
    const dt = (now - lastAt) / 1000;
    if (dt > 0.05) {
      const inst = (sent - lastSent) / dt;
      speed = speed > 0 ? speed * 0.4 + inst * 0.6 : inst;
      lastAt = now; lastSent = sent;
    }
    const pct = Math.min(100, sent / total * 100);
    setPct(pct);
    let text = '正在上传 ' + Math.floor(pct) + '% · ' + fmtSpeed(speed);
    if (speed > 0) {
      const left = (total - sent) / speed;
      if (left >= 1) text += ' · 剩 ' + fmtLeft(left);
    }
    shareMsg(text);
  };
  const fmtSpeed = bps => {
    if (!(bps > 0)) return '算速度中…';
    return bps >= 1048576 ? (bps / 1048576).toFixed(1) + ' MB/s' : Math.round(bps / 1024) + ' KB/s';
  };
  const fmtLeft = sec => {
    sec = Math.ceil(sec);
    if (sec < 60) return sec + ' 秒';
    return Math.floor(sec / 60) + ' 分 ' + String(sec % 60).padStart(2, '0') + ' 秒';
  };
  const finish = (text, cls) => {
    if (text) shareMsg(text, cls);
    setTimeout(() => { bar.style.display = 'none'; }, 600);
    $('upFile').value = '';
    $('upNote').value = '';
    loadShare();
  };
  shareMsg('正在上传…');
  const step = i => {
    if (i >= files.length) { finish('传到电脑了，' + files.length + ' 个文件', 'ok'); return; }
    const file = files[i];
    const xhr = new XMLHttpRequest();
    const url = '/api/share/upload?t=' + encodeURIComponent(token) + (note ? '&note=' + encodeURIComponent(note) : '');
    xhr.open('POST', url);
    xhr.upload.onprogress = e => { if (e.lengthComputable) report(done + e.loaded); };
    xhr.onload = () => {
      let data = {};
      try { data = JSON.parse(xhr.responseText); } catch (_) {}
      if (xhr.status >= 200 && xhr.status < 300) { done += file.size; setPct(done / total * 100); step(i + 1); }
      else { finish(data.err || ('上传失败 ' + xhr.status), 'err'); }
    };
    xhr.onerror = () => finish('网络断了，重试一次', 'err');
    const form = new FormData();
    form.append('file', file, file.name);
    xhr.send(form);
  };
  step(0);
}
$('upBtn').onclick = uploadBatch;
$('shareRefresh').onclick = loadShare;
loadShare();
setInterval(refresh, 1200);
</script>
</body>
</html>`