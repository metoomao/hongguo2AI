/* 红果小剧场 · 前端 */
const $ = (s, r = document) => r.querySelector(s);
const $$ = (s, r = document) => [...r.querySelectorAll(s)];

const state = {
  tab: 'recommend',
  items: [],
  cursor: '',
  hasMore: false,
  loading: false,
  lib: { follows: [], history: [], settings: { quality: '720p', auto_next: true } },
  cfg: {},
  search: { kw: '', filter: '', items: [], cursor: '', hasMore: false, loading: false, sel: {}, rows: [], rowsFor: '' },
  dec: null,
  decAt: 0, // 上一次探测完成的时间（失败也算）：设置页靠它区分「还没查」和「查不到」
  decFresh: false, // 本次运行刚装好/修好解码器：要提示重开程序
  decBusy: false,
  upd: null,       // 版本更新状态快照（/api/update）
  updPoll: 0,      // 下载期间轮询进度的定时器
  updSkip: '',     // 用户点过「先不管」的那个版本号：本次运行不再弹提示条
  account: { logged_in: false, name: '', avatar: '' }, // 红果账号登录态
  qrPoll: 0,       // 扫码轮询定时器
};

const QUALITIES = ['1080p', '720p', '540p', '480p', '360p'];
const QUALITY_LABEL = { '1080p': '1080P', '720p': '720P', '540p': '540P', '480p': '480P', '360p': '360P' };

// 播放倍速档位：短剧信息量小，1.5x/2x 是刚需，3x 留给"就想知道结局"的人。
const SPEEDS = [0.5, 0.75, 1, 1.25, 1.5, 2, 3];
const SPEED_LABEL = { 0.5: '0.5X', 0.75: '0.75X', 1: '1.0X', 1.25: '1.25X', 1.5: '1.5X', 2: '2.0X', 3: '3.0X' };

function speedLabel(v) {
  return SPEED_LABEL[v] || (Number(v) || 1) + 'X';
}
// 兜底：设置文件里可能存着老版本/手改的值，落到最近的合法档位。
function clampSpeed(v) {
  v = Number(v);
  if (!(v > 0)) return 1;
  return SPEEDS.reduce((best, s) => (Math.abs(s - v) < Math.abs(best - v) ? s : best), 1);
}

/* ---------------- 基础 ---------------- */
// 每个请求都必须有上限：以前 fetch 没超时，上游或本地服务只要有一个请求挂住，
// 页面就会永远停在骨架屏上，谁也点不动（只能杀进程）。默认 20 秒，慢接口自己传 opts.timeout。
const API_TIMEOUT = 20000;

async function api(path, opts) {
  const o = Object.assign({}, opts || {});
  const ms = Number(o.timeout) > 0 ? Number(o.timeout) : API_TIMEOUT;
  delete o.timeout;
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), ms);
  if (!o.signal) o.signal = ctrl.signal;
  let res;
  try {
    res = await fetch(path, o);
  } catch (e) {
    if (e && (e.name === 'AbortError' || (o.signal === ctrl.signal && ctrl.signal.aborted))) {
      throw new Error('等了 ' + Math.round(ms / 1000) + ' 秒都没响应');
    }
    throw new Error('连不上本地服务（' + ((e && e.message) || '网络错误') + '）');
  } finally {
    clearTimeout(timer);
  }
  let body = null;
  try { body = await res.json(); } catch (e) { body = null; }
  if (!res.ok) throw new Error((body && body.error) || ('请求失败 ' + res.status));
  return body;
}

function toast(msg, ms = 2300) {
  const el = $('#toast');
  el.textContent = msg;
  el.classList.add('show');
  clearTimeout(el._t);
  el._t = setTimeout(() => el.classList.remove('show'), ms);
}

function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

function hashStr(s) {
  let h = 2166136261;
  for (const ch of String(s || '')) { h ^= ch.codePointAt(0); h = Math.imul(h, 16777619); }
  return h >>> 0;
}

// 原应用评论头像是 user_avatar；游客态接口不返回头像，用评论 id 生成确定性卡通头像
const AV_FACES = ['🐱', '🐶', '🦊', '🐼', '🐰', '🐯', '🐨', '🌸', '🍀', '⭐', '🎈', '🍓', '🐻', '🦄', '🐧', '🍑'];
function avatarHTML(c) {
  const av = (c && c.avatar) || '';
  const who = (c && c.user) || '游客';
  const seed = (c && c.id) || who || 'guest';
  const idx = hashStr(seed) % AV_FACES.length;
  const hue = hashStr(seed + '-hue') % 360;
  const fallback = `<span class="avatar" style="${av ? 'display:none;' : ''}background:linear-gradient(135deg,hsl(${hue} 90% 88%),hsl(${(hue + 45) % 360} 90% 76%))">${AV_FACES[idx]}</span>`;
  if (!av) return fallback;
  return `<img class="avatar avatar-img" src="${esc(av)}" alt="" onerror="this.style.display='none';this.nextElementSibling.style.display='grid'">` + fallback;
}

// 把文本里的表情做成贴纸表情图；兼容原应用的 [表情名] 标记
const EMOTI_MAP = {
  '[微笑]': '😊', '[笑哭]': '😂', '[大笑]': '😆', '[赞]': '👍', '[爱心]': '❤️',
  '[流泪]': '😭', '[生气]': '😠', '[惊讶]': '😮', '[呲牙]': '😁', '[鼓掌]': '👏',
};
function richText(s) {
  let t = esc(s || '');
  t = t.replace(/\[[^\]]{1,6}\]/g, m => EMOTI_MAP[m] || m);
  return t.replace(/[\u{1F300}-\u{1FAFF}\u{2600}-\u{27BF}]\u{FE0F}?/gu, m => `<span class="emoji">${m}</span>`);
}

function fmtTime(sec) {
  sec = Math.max(0, Math.floor(sec || 0));
  const h = Math.floor(sec / 3600), m = Math.floor((sec % 3600) / 60), s = sec % 60;
  const p = n => String(n).padStart(2, '0');
  return h > 0 ? `${p(h)}:${p(m)}:${p(s)}` : `${p(m)}:${p(s)}`;
}

function kindClass(kind) {
  if (kind === '漫剧') return 'comic';
  if (kind === '电影' || kind === '电视剧') return 'film';
  return '';
}

// 没有封面就干脆什么都不画，只留 .poster / .thumb 自己的贴纸底色。
// 以前这里会画标题首字，但没封面的条目现在在列表里就被滤掉了，剩下的都是真封面，
// 偶尔加载失败也只是短暂空白，比突然冒出一个大字母干净。
function coverImg(item) {
  if (!item.cover) return '';
  // 封面走本地代理，偶发失败（上游限流）时补一次重试。
  const onerr = `if(!this.dataset.r){this.dataset.r=1;const s=this.getAttribute('src');setTimeout(()=>{this.setAttribute('src',s+(s.indexOf('?')>=0?'&':'?')+'r=1');},450);}else{this.style.opacity=0}`;
  return `<img loading="lazy" src="${item.cover}" alt="" onerror="${onerr}">`;
}

// 没有封面的一律剔除：上游下架 / 审核中 / 区域限制的剧通常只剩一个标题，
// 点进去也是「这部剧暂时看不了」，占着格子不如不显示。演员卡片的头像也走 cover 字段，
// 同一个条件一并适用（没头像的演员同样没意义）。
// 例外：整页都没封面说明是上游详情接口被限流（后端只能按标题占位），
// 这时候宁可先显示占位卡，也别给用户一张"什么都没搜到"的空白页。
function usableItems(list) {
  const all = (list || []).filter(it => !!(it && it.id));
  const ok = all.filter(it => !!it.cover);
  return ok.length ? ok : all;
}

// 上游分页偶尔会把上一页原样再给一遍，追加前按 id 去重，保证不出现重复卡片。
// key 默认按剧集 id 去重；演员榜的条目只有 user_id，要显式传进来。
function freshOnly(existing, incoming, key) {
  const k = typeof key === 'function' ? key : (x => x && x.id);
  const seen = new Set((existing || []).map(x => k(x)).filter(Boolean));
  const out = [];
  for (const it of incoming || []) {
    const id = it && k(it);
    if (!id || seen.has(id)) continue;
    seen.add(id);
    out.push(it);
  }
  return out;
}

function loadMoreHTML() {
  return `<div class="load-more hidden"><span class="load-spin"></span><span>正在加载下一页…</span></div>`;
}

/* ---------------- 列表缓存 ----------------
   每个列表页各有各的缓存：首页的三个标签、找剧的每个关键词、演员榜、
   演员作品……互相不干扰。进页面先拿缓存直接画出来，不发请求；
   页面上那个「刷新」按钮才真的回上游拉一遍（带 refresh=1 绕过服务端缓存）。
   服务端也存了一份（%APPDATA%\HongguoTheatre\lists.json），重启应用还在。 */
const listCache = new Map();

function cacheGet(key) { return listCache.get(key) || null; }
function cacheSet(key, data) { listCache.set(key, Object.assign({ at: Date.now() }, data)); }
function cacheDel(key) { listCache.delete(key); }
function cacheClearAll() { listCache.clear(); }

function clockOf(ts) {
  const d = new Date(ts);
  const p = n => String(n).padStart(2, '0');
  return p(d.getHours()) + ':' + p(d.getMinutes());
}

function cacheTip(key) {
  const c = cacheGet(key);
  return c ? '缓存于 ' + clockOf(c.at) + '，点一下重新拉' : '还没有缓存，点一下去拉一遍';
}

// 刷新按钮：鼠标停上去能看到这份数据是什么时候缓存的。
function refreshBtnHTML(id, key) {
  return `<button class="refresh-btn" id="${id}" title="${esc(cacheTip(key))}">↻ 刷新</button>`;
}

function updateRefreshTip(id, key) {
  const btn = document.getElementById(id);
  if (!btn) return;
  btn.title = cacheTip(key);
}

function bindRefresh(id, fn) {
  const btn = document.getElementById(id);
  if (!btn) return;
  btn.onclick = async () => {
    if (btn.classList.contains('busy')) return;
    btn.classList.add('busy');
    btn.textContent = '刷新中…';
    try {
      await fn();
    } catch (e) {
      toast('刷新失败：' + (e.message || ''));
    } finally {
      // 无论成功、失败还是超时，按钮都必须回到可点状态，不能一直卡在「刷新中…」。
      btn.classList.remove('busy');
      btn.textContent = '↻ 刷新';
      updateRefreshTip(id, btn.dataset.key || '');
    }
  };
}

function setListLoading(body, on) {
  const el = body && body.querySelector('.load-more');
  if (el) el.classList.toggle('hidden', !on);
}

/* 结果不足一屏时页面没有滚动条，scroll 事件永远不会来，
   光靠「滑到底自动翻页」就会一直停在第一页、底部那句「正在加载下一页」还挂着不动。
   每画完一页补一次判断：还没填满视口就接着拉下一页。
   各页自身的 has_more / 去重逻辑负责收尾，不会无限翻。 */
function fillViewport(hasMore, loadMore) {
  if (!hasMore) return;
  requestAnimationFrame(() => {
    const v = $('#view');
    if (!v) return;
    if (v.scrollHeight > v.clientHeight + 120) return; // 已经能滚了，交给滚动触发
    loadMore();
  });
}

function restoreScroll(top) {
  const v = $('#view');
  if (!v) return;
  v.scrollTop = top;
  // 追加卡片后布局还会再排一次（图片撑高），补一帧把位置钉回去。
  requestAnimationFrame(() => {
    if (Math.abs(v.scrollTop - top) > 1) v.scrollTop = top;
  });
}

function cardHTML(it, i) {
  if (it && it.type === 'actor') return actorCardHTML({ user_id: it.id, name: it.title, avatar: it.cover }, i);
  const rots = [-1.1, 0.9, -0.5, 1.3];
  const rot = rots[i % rots.length];
  const eps = it.eps ? `<span class="badge-eps">${it.eps > 0 ? it.eps + ' 集' : '待播'}</span>` : '';
  const heat = it.heat ? `<span class="badge-heat">${esc(it.heat.replace('热度', ''))}</span>` : '';
  const tag = it.tag ? `<span class="badge-tag">${esc(it.tag)}</span>` : '';
  const kind = it.kind ? `<span class="kind ${kindClass(it.kind)}">${esc(it.kind)}</span>` : '';
  const prog = it._progress != null ? `<div class="progress-mini"><i style="width:${Math.min(100, it._progress)}%"></i></div>` : '';
  // _play = 封面左下角那枚播放按钮要播的集数（追剧 / 观看记录用）。
  // 卡片本体仍然进详情页，只有按到这颗按钮才直接开播。
  const play = it._play != null ? `<button class="card-play" data-play="${esc(String(it._play))}" title="接着看" aria-label="接着看">▶</button>` : '';
  return `<article class="card" data-id="${esc(it.id)}" style="--rot:${rot}deg;--i:${i}">
    <span class="tape"></span>
    <div class="poster">${coverImg(it)}${heat}${tag}${eps}${play}</div>
    <h3>${esc(it.title)}</h3>
    <div class="kindrow">${kind}</div>
    ${prog}
  </article>`;
}

/* 占位图必须和最终卡片长得一样：同样的胶带、3:4 海报、两行标题、一枚题材标签，
   否则加载完成的瞬间整页会往上跳一截。 */
function skCardHTML() {
  return `<article class="sk">
    <span class="tape"></span>
    <div class="poster"></div>
    <div class="sk-title"><i></i><i></i></div>
    <div class="sk-kind"></div>
  </article>`;
}

function skeletonGrid(n = 12) {
  return `<div class="grid">${Array.from({ length: n }).map(skCardHTML).join('')}</div>`;
}

function skeletonActorGrid(n = 8) {
  return `<div class="actor-grid">${Array.from({ length: n }).map(() => `<div class="sk sk-actor">
    <span class="tape"></span>
    <div class="sk-face"></div>
    <div class="sk-name"></div>
    <div class="sk-meta-row"><i></i><i></i></div>
  </div>`).join('')}</div>`;
}

function skeletonHero() {
  return `<div class="actor-hero">
    <div class="sk-face xl"></div>
    <div class="actor-hero-info">
      <div class="sk-title" style="min-height:0;margin:0;gap:9px">
        <i style="width:34%;height:22px"></i>
        <i style="width:52%;height:12px"></i>
        <i style="width:76%;height:12px"></i>
        <i style="width:64%;height:12px"></i>
      </div>
    </div>
  </div>`;
}

function skeletonDetail() {
  return `<div class="detail">
    <div class="detail-poster"><div class="sk-poster"></div></div>
    <div class="sk-lines">
      <div class="sk-line" style="width:58%;height:26px"></div>
      <div class="sk-pills"><i></i><i></i><i></i></div>
      <div class="sk-line" style="width:84%"></div>
      <div class="sk-line" style="width:72%"></div>
      <div class="sk-line" style="width:50%"></div>
    </div>
  </div>`;
}

function emptyBox(title, text, emoji = '🍿', action = '') {
  const btn = action ? `<button class="btn btn-yellow" style="margin-top:16px" onclick="${action}">再试一次</button>` : '';
  return `<div class="empty"><div class="big">${emoji}</div><h3>${esc(title)}</h3><p>${esc(text)}</p>${btn}</div>`;
}

/* ---------------- 路由 ---------------- */
function route() {
  const hash = (location.hash || '#/home').slice(1);
  const parts = hash.split('/').filter(Boolean);
  const page = parts[0] || 'home';
  $$('.rail-btn').forEach(b => b.classList.toggle('on', b.dataset.nav === '/' + page));
  closePlayer(true);

  switch (page) {
    case 'series': return renderSeries(parts[1]);
    case 'search': return renderSearch(decodeURIComponent(parts[1] || ''));
    case 'actors': return renderActors();
    case 'actor': return renderActor(parts[1]);
    case 'cast': return renderCast(decodeURIComponent(parts[1] || ''));
    case 'library': return renderLibrary();
    case 'settings': return renderSettings();
    case 'play': return openPlayer(parts[1], parts[2]);
    default: return renderHome();
  }
}

// nav(path, { replace: true }) = 替换当前这条历史记录，而不是再压一条新的。
// 只在"页面自己把用户转发到别处"时用（例如 /cast/名字 命中同名演员后跳他的主页）：
// 用 push 的话历史栈里会留下 /cast 那条，点「返回」正好落回它上面，
// 它渲染完又会立刻再转发一次，于是返回键看起来永远停在当前页、怎么点都退不出去。
// 返回 true 表示这次跳转生效了。
function nav(path, opts) {
  const target = '#' + path;
  const replace = !!(opts && opts.replace);
  if (location.hash === target) { route(); return true; }
  if (replace) {
    try {
      history.replaceState(null, '', location.pathname + location.search + target);
      route(); // replaceState 不触发 hashchange，得自己再走一遍路由
      return true;
    } catch (e) {
      // 老 WebView 不给 History API：留在原地（宁可停在 /cast 页），总比返回键卡死强
      return false;
    }
  }
  location.hash = path;
  return true;
}

// 统一的「返回」：先走浏览器历史；历史里没得退（刷新进来、外部直开、被 replace 掉）
// 时回落到上一层路由，按钮不会点了完全没反应。
function goBack(fallback) {
  if (history.length > 1) return history.back();
  nav(fallback || '/home');
}

/* ---------------- 首页 ---------------- */
function homeCacheKey() { return 'home:' + state.tab; }

async function renderHome(reset = true) {
  const view = $('#view');
  // 首页不再放追剧 tab（左侧导航的追剧入口保留）
  if (state.tab === 'follow') state.tab = 'recommend';
  if (reset) {
    view.innerHTML = `
      <div class="view-inner">
        <div class="page-head">
          <div>
            <h1 class="page-title"><span class="hl">今日放映</span> 🎬</h1>
            <p class="page-sub">红果短剧 · 免登录 · 卡片贴纸放映厅</p>
          </div>
          <div class="head-tools">
            ${refreshBtnHTML('btn-refresh-home', homeCacheKey())}
          </div>
        </div>
        <div class="tabs" id="home-tabs">
          <button class="tab" data-tab="recommend">推荐</button>
          <button class="tab" data-tab="hit">爆款</button>
          <button class="tab" data-tab="rank">热榜</button>
        </div>
        <div id="home-body">${skeletonGrid(12)}</div>
      </div>`;
    $$('#home-tabs .tab').forEach(b => b.onclick = () => {
      state.tab = b.dataset.tab;
      syncTabs();
      loadHome(true);
    });
    onNearBottom(view, maybeMoreHome);
    bindRefresh('btn-refresh-home', async () => {
      cacheDel(homeCacheKey());
      await loadHome(true, true);
      toast('这一页已经重新拉过了');
    });
    await loadLibrary();
  }
  syncTabs();
  await loadHome(reset);
}

function syncTabs() {
  $$('#home-tabs .tab').forEach(b => b.classList.toggle('on', b.dataset.tab === state.tab));
}

async function loadHome(reset, force) {
  const body = $('#home-body');
  if (!body) return;
  if (state.tab === 'follow') {
    body.innerHTML = followsSectionHTML();
    bindCards(body);
    return;
  }
  const key = homeCacheKey();
  updateRefreshTip('btn-refresh-home', key);
  // 缓存里有就直接画出来，不发请求；点「刷新」才 force 回源。
  if (reset && !force) {
    const c = cacheGet(key);
    if (c && c.items && c.items.length) {
      state.items = c.items;
      state.cursor = c.cursor || '';
      state.hasMore = !!c.hasMore;
      paintHome(body);
      return;
    }
  }
  // 只有翻页要防重复；切标签（reset）必须能打断正在跑的请求。
  if (!reset && (state.loading || !state.hasMore)) return;
  const req = (state.req = (state.req || 0) + 1);
  state.loading = true;
  if (reset) {
    state.items = [];
    state.cursor = '';
    state.hasMore = false;
    body.innerHTML = skeletonGrid(12);
  } else {
    setListLoading(body, true);
  }
  try {
    const url = `/api/home?tab=${encodeURIComponent(state.tab)}&cursor=${encodeURIComponent(reset ? '' : state.cursor || '')}`
      + (force ? '&refresh=1' : '');
    const data = await api(url);
    // 期间又切了标签：这次结果已经属于上一个标签页，丢掉，别往新骨架里塞旧数据。
    if (req !== state.req) return;
    const base = reset ? [] : state.items;
    const incoming = freshOnly(base, usableItems(data.items));
    const startIndex = base.length;
    state.items = reset ? incoming : base.concat(incoming);
    state.cursor = data.cursor || '';
    state.hasMore = !!data.has_more;
    if (!reset && !incoming.length && state.hasMore) {
      // 整页都是重复内容，当作到底了，别一直往下翻。
      state.hasMore = false;
    }
    if (reset) {
      paintHome(body);
    } else {
      // 翻页只往尾部追加，别碰滚动位置，否则滚动条会跳。
      appendCards(body, incoming, startIndex, state.hasMore);
    }
    cacheSet(key, { items: state.items, cursor: state.cursor, hasMore: state.hasMore });
    updateRefreshTip('btn-refresh-home', key);
    requestAnimationFrame(() => maybeMoreHome());
  } catch (e) {
    if (req !== state.req) return;
    if (reset) body.innerHTML = emptyBox('加载失败', e.message, '😵', 'renderHome()');
    else { setListLoading(body, false); toast('加载更多失败：' + (e.message || '')); }
  } finally {
    if (req === state.req) state.loading = false;
  }
}

// 首页列表的画法：缓存命中和刚拉完数据都走这一条路。
function paintHome(body) {
  body.innerHTML = state.items.length
    ? `<div class="grid">${state.items.map(cardHTML).join('')}</div>${state.hasMore ? loadMoreHTML() : ''}`
    : emptyBox('这里空空的', '换个标签，或者去「找剧」搜一部试试');
  bindCards(body);
  restoreScroll(0);
  fillViewport(state.hasMore, maybeMoreHome);
}

function nearBottom() {
  const v = $('#view');
  return !!v && v.scrollTop + v.clientHeight > v.scrollHeight - 500;
}

/* 滚到接近底部才继续加载。scroll 事件一秒能来几十次，而判断「到底没有」
   要读 scrollHeight，每次读都会强制浏览器同步布局，卡片一多就掉帧。
   用 rAF 节流：一帧最多判断一次，滚动就不再触发多余的重排。 */
function onNearBottom(el, fn) {
  let queued = false;
  el.onscroll = () => {
    if (queued) return;
    queued = true;
    requestAnimationFrame(() => {
      queued = false;
      if (el.scrollTop + el.clientHeight > el.scrollHeight - 500) fn();
    });
  };
}

function maybeMoreHome() {
  if (state.tab === 'follow' || !state.hasMore || state.loading || !nearBottom()) return;
  loadHome(false);
}

// 翻页时只追加新卡片，不重建已有 DOM，避免封面重新加载和滚动跳变
function appendCards(body, items, startIndex, hasMore) {
  let grid = body.querySelector('.grid');
  // 占位骨架（.sk）和真卡片同处一个 .grid，绝不能往骨架里追加，否则占位图永远留着。
  if (grid && grid.querySelector('.sk')) {
    grid.remove();
    grid = null;
  }
  if (!grid) {
    body.innerHTML = `<div class="grid"></div>${hasMore ? loadMoreHTML() : ''}`;
    grid = body.querySelector('.grid');
  }
  if (items.length) {
    grid.insertAdjacentHTML('beforeend', items.map((it, i) => cardHTML(it, startIndex + i)).join(''));
    bindCards(grid);
  }
  let more = body.querySelector('.load-more');
  if (hasMore) {
    if (!more) { body.insertAdjacentHTML('beforeend', loadMoreHTML()); more = body.querySelector('.load-more'); }
    // 只是「还有下一页」，不代表此刻正在下：转圈留给真正发请求的那一刻，
    // 否则用户会看到一个永远转着的「正在加载下一页」。
    more.classList.add('hidden');
  } else if (more) {
    more.remove();
  }
}

function bindCards(root) {
  $$('.card', root).forEach(c => {
    c.onclick = e => {
      if (c.dataset.actor) return nav('/actor/' + c.dataset.actor);
      if (!c.dataset.id) return;
      // 只有点到封面上的播放按钮才直接开播，点卡片其他地方都是进详情。
      const pb = e.target.closest('.card-play');
      if (pb) {
        e.stopPropagation();
        return playSeries(c.dataset.id, Number(pb.dataset.play) || 1);
      }
      nav('/series/' + c.dataset.id);
    };
  });
}

function followsSectionHTML() {
  const fs = state.lib.follows || [];
  if (!fs.length) return emptyBox('还没有追剧', '在剧集详情页点「追剧」，这里就会长出一张贴纸', '📌');
  return `<div class="grid">${fs.map((f, i) => cardHTML({
    id: f.series_id, title: f.title, cover: f.cover, eps: f.eps,
    _progress: f.eps && f.last_ep ? (f.last_ep / f.eps) * 100 : null,
    _play: followEp(f),
  }, i)).join('')}</div>`;
}

// 追剧卡片点开就播：优先接着观看记录里的那一集，其次用追剧时记下的集数。
function followEp(f) {
  const h = (state.lib.history || []).find(x => x.series_id === f.series_id);
  return (h && h.ep_num) || f.last_ep || 1;
}

// 追剧 / 观看记录卡片直接拉起播放器：详情接口只是为了拿到集 id，页面本身不跳转，
// 所以关掉播放器还是回到这张列表上（P.from 记住来路，playerBack 里用）。
async function playSeries(sid, epNum) {
  if (!sid) return;
  const key = 'series:' + sid;
  let d = (cacheGet(key) || {}).detail;
  if (!d) {
    try {
      d = await api('/api/series?id=' + encodeURIComponent(sid));
      cacheSet(key, { detail: d });
    } catch (e) {
      toast('这部暂时打不开：' + (e.message || ''));
      return;
    }
  }
  const eps = (d && d.episodes) || [];
  const ep = eps.find(x => x.number === epNum && x.playable !== false)
    || eps.find(x => x.number === epNum)
    || eps.find(x => x.playable !== false)
    || eps[0];
  if (!ep) { toast('这部剧暂时看不了'); return; }
  openPlayer(sid, ep.id, location.hash);
}

/* ---------------- 详情 ---------------- */
async function renderSeries(id) {
  const view = $('#view');
  // 地址里没 id：属于"坏地址"，替换掉当前这条，别在历史里留一个会反复转发的空路由。
  if (!id) return nav('/home', { replace: true });
  // 顶部一行：左边返回，右边刷新（详情也会变：热度、选集都是上游给的）。
  const backRow = `<div class="top-row"><button class="back" onclick="goBack('/home')">← 返回</button>${refreshBtnHTML('btn-refresh-series', 'series:' + id)}</div>`;
  view.innerHTML = `<div class="view-inner">${backRow}${skeletonDetail()}</div>`;
  const key = 'series:' + id;
  let d = (cacheGet(key) || {}).detail;
  try {
    if (!d) {
      d = await api('/api/series?id=' + encodeURIComponent(id));
      cacheSet(key, { detail: d });
    }
    updateRefreshTip('btn-refresh-series', key);
  } catch (e) {
    view.innerHTML = `<div class="view-inner">${backRow}${emptyBox('剧集加载失败', e.message, '😵', `renderSeries('${esc(id)}')`)}</div>`;
    return;
  }
  const hist = (state.lib.history || []).find(h => h.series_id === id);
  const following = (state.lib.follows || []).some(f => f.series_id === id);
  const eps = d.episodes || [];
  if (!eps.length) {
    view.innerHTML = `<div class="view-inner">${backRow}${emptyBox('这部剧暂时看不了', '片源已下架或还没有上线，换一部试试吧', '📭')}</div>`;
    return;
  }
  const resumeEp = hist ? clampEp(d, hist.ep_num) : eps[0].number;

  view.innerHTML = `<div class="view-inner">
    ${backRow}
    <div class="detail">
      <div>
        <div class="detail-poster">
          <span class="tape"></span>
          <div class="poster">${coverImg(d)}</div>
        </div>
        <div class="detail-actions">
          <button class="btn btn-primary" id="btn-watch">${hist ? '继续看 第' + resumeEp + '集' : '开始播放'} ▶</button>
          <button class="btn ${following ? 'on' : 'btn-yellow'}" id="btn-follow">${following ? '已追剧 ✓' : '＋ 追剧'}</button>
        </div>
      </div>
      <div class="detail-info">
        <h1>${esc(d.title)}</h1>
        <div class="detail-meta">
          ${d.kind ? `<span class="pill">${esc(d.kind)}</span>` : ''}
          ${d.season_index ? `<span class="pill">第${d.season_index}季</span>` : ''}
          ${d.status === 'finished' ? '<span class="pill">已完结</span>' : ''}
          <span class="pill">全 ${eps.length || d.eps || 0} 集</span>
          ${d.heat_text ? `<span class="pill hot">${esc(d.heat_text)}</span>` : ''}
          ${d.pay_type === 'free' ? '<span class="pill free">免费</span>' : ''}
        </div>
        <p class="desc">${esc(d.desc || '这部剧还没写简介，先看两集感受一下。')}</p>
        ${castRowHTML(d.cast)}
        ${seasonRowHTML(d)}
        <div class="sec-title">选集 <span class="count">${eps.length} 集</span></div>
        <div class="eps-grid" id="eps-grid">
          ${eps.map(e => `<button class="epchip ${e.number === resumeEp ? 'cur' : ''} ${hist && hist.ep_num === e.number ? 'seen' : ''}" data-ep="${esc(e.id)}" data-num="${e.number}" ${e.playable === false ? 'disabled title="本集不可播"' : ''}>${e.number}</button>`).join('')}
        </div>
      </div>
    </div>
  </div>`;

  $('#btn-watch').onclick = () => {
    const e = eps.find(x => x.number === resumeEp) || eps[0];
    if (e) openPlayer(id, e.id);
  };
  bindRefresh('btn-refresh-series', async () => {
    // 强制回源：把内存里的详情丢掉，再带 refresh=1 拉一次。
    cacheDel('series:' + id);
    const fresh = await api('/api/series?id=' + encodeURIComponent(id) + '&refresh=1');
    cacheSet('series:' + id, { detail: fresh });
    await renderSeries(id);
    toast('已经重新拉过了');
  });
  $('#btn-follow').onclick = async () => {
    if (following) {
      const list = await api('/api/unfollow', { method: 'POST', body: JSON.stringify({ id }) });
      applyFollows(list);
      toast('已取消追剧');
    } else {
      const list = await api('/api/follow', { method: 'POST', body: JSON.stringify({ series_id: id, title: d.title, cover: d.cover, eps: eps.length || d.eps, last_ep: resumeEp }) });
      applyFollows(list);
      toast('已加入追剧');
    }
    renderSeries(id);
  };
  $$('#eps-grid .epchip').forEach(b => {
    b.onclick = () => openPlayer(id, b.dataset.ep);
  });
  $$('.cast-chip').forEach(b => {
    b.onclick = () => nav('/cast/' + encodeURIComponent(b.dataset.name));
  });
  $$('.season-chip').forEach(b => {
    b.onclick = () => {
      if (b.classList.contains('cur')) return;
      nav('/series/' + encodeURIComponent(b.dataset.sid));
    };
  });
}

// 详情页的演员/角色行：真人剧是"演员·A B"，漫剧多是"角色·A B"。
function castRowHTML(cast) {
  const list = (cast || []).filter(c => c && c.name);
  if (!list.length) return '';
  const allRoles = list.every(c => c.role);
  return `<div class="cast-row">
    <span class="cast-label">${allRoles ? '角色' : '演员'}</span>
    ${list.map(c => `<button class="cast-chip" data-name="${esc(c.name)}" title="看看 ${esc(c.name)} 演过的剧">${esc(c.name)}</button>`).join('')}
  </div>`;
}

// 多季剧的季列表：后台只在真的有 2 季以上时才给 d.seasons，没有就整行不显示。
function seasonRowHTML(d) {
  const list = (d.seasons || []).filter(s => s && s.id);
  if (list.length < 2) return '';
  const cur = d.season_index || 0;
  return `<div class="season-row">
    <span class="cast-label">季</span>
    ${list.map(s => {
      const pending = !s.eps;
      return `<button class="season-chip ${s.index === cur ? 'cur' : ''}" data-sid="${esc(s.id)}" ${pending && s.index !== cur ? 'disabled' : ''} title="${esc(s.title || ('第' + s.index + '季'))}${s.eps ? ' · 全 ' + s.eps + ' 集' : ' · 还没上线'}">第${s.index}季<em>${pending ? '待播' : s.eps + '集'}</em></button>`;
    }).join('')}
  </div>`;
}

function clampEp(d, num) {
  const eps = d.episodes || [];
  if (!eps.length) return 1;
  const hit = eps.find(e => e.number === num);
  return hit ? num : eps[0].number;
}

/* ---------------- 搜索 ---------------- */
let sugTimer = 0;
/* ---------------- 找剧 ---------------- */
// 分类块：全部 / 真人剧 / 漫剧 / AI 剧 / 影视剧，这些本质都是列表页，各自留一份缓存。
// 搜索关键词是**多出来的一个分类块**（排在这一排最后）：它是一次性查询，
// 每次搜索新建一块、既不读也不写缓存，免得和上面那些块、以及首页三个标签的缓存互相串。
function isKwBlock() { return state.search.filter === 'kw'; }

// 只有列表类分类块才有缓存；关键词块永远回源，所以不需要 key。
function searchCacheKey() {
  return 'search:browse:' + (state.search.filter || '') + '|' + selQS();
}

async function renderSearch(q) {
  const view = $('#view');
  const kw = (q || '').trim();
  state.search.kw = kw;
  // 有关键词就直接落在那个关键词块上，没有就停在「全部」。
  state.search.filter = kw ? 'kw' : '';
  state.search.items = [];
  state.search.cursor = '';
  state.search.hasMore = false;
  state.search.sel = {};
  state.search.rows = [];
  state.search.rowsFor = '';
  view.innerHTML = `<div class="view-inner">
    <div class="page-head">
      <div>
        <h1 class="page-title"><span class="hl">找一部</span> 🔍</h1>
        <p class="page-sub" id="s-sub">按剧名、演员、题材都能搜</p>
      </div>
      <div class="head-tools">
        <span id="s-head-slot"></span>
        <div class="search-box" style="position:relative">
          <svg viewBox="0 0 24 24" width="18" height="18"><circle cx="10.6" cy="10.6" r="6.2" fill="none" stroke="currentColor" stroke-width="2"/><path d="m15.4 15.4 4.4 4.4" stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg>
          <input id="s-input" placeholder="搜点什么…" value="${esc(kw)}" autocomplete="off">
          <button class="search-go" id="s-go">搜</button>
          <div id="sug" class="sug-box hidden"></div>
        </div>
      </div>
    </div>
    <div class="tabs" id="s-filters">
      <button class="tab" data-f="">全部</button>
      <button class="tab" data-f="real">真人剧</button>
      <button class="tab" data-f="comic">漫剧</button>
      <button class="tab" data-f="ai">AI 剧</button>
      <button class="tab" data-f="film">影视剧</button>
      ${kw ? `<button class="tab kw" data-f="kw" title="搜索「${esc(kw)}」· 实时结果，不进缓存">🔍 ${esc(kw)}</button>` : ''}
    </div>
    <div class="filtbar hidden" id="s-filt"></div>
    <div id="s-body">${skeletonGrid(10)}</div>
  </div>`;
  if (!kw) {
    const hint = document.createElement('p');
    hint.className = 'page-sub';
    hint.style.margin = '-2px 0 12px';
    hint.textContent = '没搜关键词时按下面的分类随便逛 👇';
    $('#s-body').before(hint);
  }

  const input = $('#s-input');
  input.focus();
  input.onkeydown = e => {
    if (e.key === 'Enter') {
      const v = input.value.trim();
      if (v) nav('/search/' + encodeURIComponent(v));
    }
  };
  input.oninput = () => {
    clearTimeout(sugTimer);
    const v = input.value.trim();
    if (!v) { $('#sug').classList.add('hidden'); return; }
    sugTimer = setTimeout(() => loadSuggest(v), 220);
  };
  $('#s-go').onclick = () => {
    const v = input.value.trim();
    if (v) nav('/search/' + encodeURIComponent(v));
  };
  $$('#s-filters .tab').forEach(b => {
    b.onclick = () => {
      if (b.dataset.f === state.search.filter) return;
      state.search.filter = b.dataset.f;
      state.search.sel = {};
      syncSearchTabs();
      state.search.items = [];
      state.search.cursor = '';
      state.search.hasMore = false;
      if (useFilterMode()) loadFilters();
      else {
        state.search.rows = [];
        state.search.rowsFor = '';
        $('#s-filt').classList.add('hidden');
      }
      renderSearchHead();
      doSearch(true);
    };
  });
  onNearBottom(view, maybeMoreSearch);
  // 没输关键词也先拉一屏推荐流，找剧页不该是空的。
  syncSearchTabs();
  renderSearchHead();
  if (useFilterMode()) loadFilters();
  doSearch(true);
}

function syncSearchTabs() {
  $$('#s-filters .tab').forEach(x => x.classList.toggle('on', x.dataset.f === state.search.filter));
}

// 右上角「↻ 刷新」只属于有缓存的分类块；关键词块本来就是实时结果，不给这个按钮。
function renderSearchHead() {
  const slot = $('#s-head-slot');
  if (slot) slot.innerHTML = isKwBlock() ? '' : refreshBtnHTML('btn-refresh-search', searchCacheKey());
  const sub = $('#s-sub');
  if (sub) {
    sub.textContent = isKwBlock()
      ? '「' + state.search.kw + '」的实时结果 · 不进缓存'
      : '按剧名、演员、题材都能搜';
  }
  bindRefresh('btn-refresh-search', refreshSearchList);
}

async function refreshSearchList() {
  cacheDel(searchCacheKey());
  await doSearch(true, true);
  toast('这一页已经重新拉过了');
}

// 列表类分类块走"分类筛选"接口；影视剧和关键词块不在筛选场景里，走 /api/search。
function useFilterMode() {
  return !isKwBlock() && state.search.filter !== 'film';
}

function selQS() {
  return Object.entries(state.search.sel || {}).map(([k, v]) => k + ':' + v).join(',');
}

async function loadFilters() {
  const bar = $('#s-filt');
  if (!bar) return;
  const tab = state.search.filter;
  if (state.search.rowsFor === tab && state.search.rows.length) {
    renderFilterBar();
    return;
  }
  bar.classList.remove('hidden');
  bar.innerHTML = '<span class="filt-hint">分类加载中…</span>';
  try {
    const d = await api('/api/filters?tab=' + encodeURIComponent(tab));
    if (state.search.filter !== tab) return;
    state.search.rows = d.rows || [];
    state.search.rowsFor = tab;
    renderFilterBar();
  } catch (e) {
    bar.innerHTML = `<span class="filt-hint">分类没拉到：${esc(e.message || '')}</span>`;
  }
}

function renderFilterBar() {
  const bar = $('#s-filt');
  if (!bar) return;
  if (!state.search.rows.length) {
    bar.classList.add('hidden');
    return;
  }
  bar.classList.remove('hidden');
  bar.innerHTML = state.search.rows.map(r => {
    const picked = state.search.sel[r.key] || '';
    const hit = (r.options || []).find(o => o.value === picked);
    const label = r.name.replace(/^全部/, '') || r.name;
    return `<div class="fdrop${picked ? ' active' : ''}" data-key="${esc(r.key)}">
      <button class="fchip">${esc(label)}<b>${esc(hit ? hit.name : '全部')}</b>
        <svg viewBox="0 0 24 24" width="12" height="12"><path d="m6 9 6 6 6-6" fill="none" stroke="currentColor" stroke-width="2.6" stroke-linecap="round" stroke-linejoin="round"/></svg>
      </button>
      <div class="fmenu hidden">
        <button class="fopt${picked ? '' : ' on'}" data-v="">全部</button>
        ${(r.options || []).map(o => `<button class="fopt${picked === o.value ? ' on' : ''}" data-v="${esc(o.value)}">${esc(o.name)}</button>`).join('')}
      </div>
    </div>`;
  }).join('');
  bindFilterBar();
}

function bindFilterBar() {
  const bar = $('#s-filt');
  if (!bar) return;
  $$('.fdrop', bar).forEach(drop => {
    const chip = drop.querySelector('.fchip');
    const menu = drop.querySelector('.fmenu');
    chip.onclick = e => {
      e.stopPropagation();
      const open = !menu.classList.contains('hidden');
      closeFilterMenus();
      if (!open) {
        menu.classList.remove('hidden');
        drop.classList.add('open');
      }
    };
    $$('.fopt', menu).forEach(b2 => {
      b2.onclick = e => {
        e.stopPropagation();
        const key = drop.dataset.key;
        if (b2.dataset.v) state.search.sel[key] = b2.dataset.v;
        else delete state.search.sel[key];
        closeFilterMenus();
        renderFilterBar();
        state.search.items = [];
        state.search.cursor = '';
        doSearch(true);
      };
    });
  });
}

function closeFilterMenus() {
  $$('#s-filt .fmenu').forEach(m => m.classList.add('hidden'));
  $$('#s-filt .fdrop').forEach(d => d.classList.remove('open'));
}

document.addEventListener('click', () => {
  if ($('#s-filt')) closeFilterMenus();
});

function maybeMoreSearch() {
  if (!state.search.hasMore || state.search.loading || !nearBottom()) return;
  doSearch(false);
}

async function loadSuggest(q) {
  try {
    const list = await api('/api/suggest?q=' + encodeURIComponent(q));
    const box = $('#sug');
    if (!box) return;
    if (!list.length) { box.classList.add('hidden'); return; }
    box.innerHTML = list.map(s => `<div class="sug-item" data-q="${esc(s)}">${esc(s)}</div>`).join('');
    box.classList.remove('hidden');
    $$('.sug-item', box).forEach(it => it.onclick = () => nav('/search/' + encodeURIComponent(it.dataset.q)));
  } catch (e) { /* 忽略 */ }
}

async function doSearch(reset, force) {
  const body = $('#s-body');
  if (!body) return;
  // 列表类分类块当普通列表页缓存；关键词块每次都回源。
  const cacheable = !isKwBlock();
  const key = searchCacheKey();
  if (cacheable) updateRefreshTip('btn-refresh-search', key);
  // 缓存里有就直接画出来，不发请求；点「刷新」才 force 回源。
  if (reset && !force && cacheable) {
    const c = cacheGet(key);
    if (c && c.items && c.items.length) {
      state.search.items = c.items;
      state.search.cursor = c.cursor || '';
      state.search.hasMore = !!c.hasMore;
      paintSearch(body);
      return;
    }
  }
  // 切筛选/换关键词（reset）要能打断上一次请求，只有翻页需要防重。
  if (!reset && (state.search.loading || !state.search.hasMore)) return;
  const req = (state.search.req = (state.search.req || 0) + 1);
  state.search.loading = true;
  if (reset) {
    state.search.items = [];
    state.search.cursor = '';
    body.innerHTML = skeletonGrid(10);
  } else setListLoading(body, true);
  try {
    const url = (useFilterMode()
      ? `/api/filter?tab=${encodeURIComponent(state.search.filter)}&sel=${encodeURIComponent(selQS())}`
      : `/api/search?q=${encodeURIComponent(isKwBlock() ? state.search.kw : '')}&filter=${encodeURIComponent(isKwBlock() ? '' : state.search.filter)}`)
      + '&cursor=' + encodeURIComponent(reset ? '' : state.search.cursor)
      + (force ? '&refresh=1' : '');
    const data = await api(url);
    if (req !== state.search.req) return;
    const base = reset ? [] : state.search.items;
    const items = freshOnly(base, usableItems(data.items));
    const startIndex = base.length;
    state.search.items = reset ? items : base.concat(items);
    state.search.cursor = data.cursor || '';
    state.search.hasMore = !!data.has_more;
    // 搜索结果里常混着话题条目，整页都被过滤掉时别无限往下翻。
    if (reset) state.search.emptyPages = 0;
    else if (!items.length) {
      state.search.emptyPages = (state.search.emptyPages || 0) + 1;
      if (state.search.emptyPages >= 2) state.search.hasMore = false;
    } else state.search.emptyPages = 0;
    if (reset) {
      paintSearch(body);
    } else {
      // 同上：尾部追加不碰滚动条。
      appendCards(body, items, startIndex, state.search.hasMore);
    }
    if (cacheable) {
      cacheSet(key, { items: state.search.items, cursor: state.search.cursor, hasMore: state.search.hasMore });
      updateRefreshTip('btn-refresh-search', key);
    }
    requestAnimationFrame(() => maybeMoreSearch());
  } catch (e) {
    if (req !== state.search.req) return;
    if (reset) body.innerHTML = emptyBox('搜索失败', e.message, '😵', `doSearch(true)`);
    else { setListLoading(body, false); toast('加载更多失败：' + (e.message || '')); }
  } finally {
    if (req === state.search.req) state.search.loading = false;
  }
}

// 找剧列表的画法：缓存命中和刚拉完数据都走这一条路。
function paintSearch(body) {
  body.innerHTML = state.search.items.length
    ? `<div class="grid">${state.search.items.map(cardHTML).join('')}</div>${state.search.hasMore ? loadMoreHTML() : ''}`
    : (isKwBlock()
      ? emptyBox('没搜到这部剧', '换个关键词，或者少打几个字试试', '🤔')
      : emptyBox('这里暂时没内容', '直接搜个剧名试试，或者换个分类看看', '🎬', `doSearch(true)`));
  bindCards(body);
  restoreScroll(0);
  fillViewport(state.search.hasMore, maybeMoreSearch);
}

/* ---------------- 演员 ---------------- */
const actorState = { items: [], cursor: '', hasMore: false, loading: false };
const worksState = { userID: '', items: [], cursor: '', hasMore: false, loading: false };
const castState = { name: '', items: [], cursor: '', hasMore: false, loading: false };

// 圆形头像：有图就用图，没有就用名字首字 + 确定性配色。
function avatarBubble(name, avatar, cls = '') {
  const initial = esc((name || '果').trim().slice(0, 1));
  const hue = hashStr(name || 'x') % 360;
  const bg = `background:linear-gradient(135deg,hsl(${hue} 92% 88%),hsl(${(hue + 40) % 360} 88% 74%))`;
  if (!avatar) return `<div class="actor-avatar ${cls} noimg" style="${bg}">${initial}</div>`;
  return `<div class="actor-avatar ${cls}" style="${bg}">${initial}<img src="${esc(avatar)}" alt="" loading="lazy" onerror="this.style.display='none'"></div>`;
}

function actorCardHTML(a, i) {
  const rots = [-1.2, 1.1, -0.6, 0.8];
  const meta = [a.works ? a.works + ' 部作品' : '', a.fans || '', a.score || ''].filter(Boolean);
  return `<article class="card actor-card" data-actor="${esc(a.user_id)}" style="--rot:${rots[i % 4]}deg;--i:${i}">
    <span class="tape"></span>
    <div class="actor-photo">${avatarBubble(a.name, a.avatar, 'lg')}</div>
    <h3>${esc(a.name)}</h3>
    <div class="actor-meta">${meta.map(m => `<span>${esc(m)}</span>`).join('')}</div>
  </article>`;
}

function bindActorCards(root) {
  $$('.actor-card', root).forEach(c => c.onclick = () => nav('/actor/' + c.dataset.actor));
}

async function renderActors() {
  const view = $('#view');
  actorState.items = []; actorState.cursor = ''; actorState.hasMore = false;
  view.innerHTML = `<div class="view-inner">
    <div class="page-head">
      <div>
        <h1 class="page-title"><span class="hl">演员表</span> 🎭</h1>
        <p class="page-sub">红果演员榜 · 点开一位看看 TA 演过哪些剧</p>
      </div>
      <div class="head-tools">${refreshBtnHTML('btn-refresh-actors', 'actors')}</div>
    </div>
    <div id="actor-body">${skeletonActorGrid(8)}</div>
  </div>`;
  onNearBottom(view, maybeMoreActors);
  bindRefresh('btn-refresh-actors', async () => {
    cacheDel('actors');
    await loadActors(true, true);
    toast('演员榜已经重新拉过了');
  });
  await loadActors(true);
}

function maybeMoreActors() {
  if (!actorState.hasMore || actorState.loading || !nearBottom()) return;
  loadActors(false);
}

async function loadActors(reset, force) {
  const body = $('#actor-body');
  if (!body) return;
  const key = 'actors';
  updateRefreshTip('btn-refresh-actors', key);
  // 缓存里有就直接画出来，不发请求；点「刷新」才 force 回源。
  if (reset && !force) {
    const c = cacheGet(key);
    if (c && c.items && c.items.length) {
      actorState.items = c.items;
      actorState.cursor = c.cursor || '';
      actorState.hasMore = !!c.hasMore;
      paintActors(body);
      return;
    }
  }
  if (!reset && (actorState.loading || !actorState.hasMore)) return;
  const req = (actorState.req = (actorState.req || 0) + 1);
  actorState.loading = true;
  if (!reset) setListLoading(body, true);
  try {
    const d = await api('/api/actors?cursor=' + encodeURIComponent(reset ? '' : actorState.cursor) + (force ? '&refresh=1' : ''));
    if (req !== actorState.req) return;
    const items = d.items || [];
    const base = reset ? [] : actorState.items;
    const fresh = freshOnly(base, items, a => a && a.user_id);
    const start = base.length;
    actorState.items = reset ? fresh : base.concat(fresh);
    actorState.cursor = d.cursor || '';
    actorState.hasMore = !!d.has_more;
    if (reset) {
      paintActors(body);
    } else {
      const grid = body.querySelector('.actor-grid');
      if (grid) grid.insertAdjacentHTML('beforeend', fresh.map((a, i) => actorCardHTML(a, start + i)).join(''));
    }
    let more = body.querySelector('.load-more');
    if (actorState.hasMore && !more) {
      body.insertAdjacentHTML('beforeend', loadMoreHTML());
      more = body.querySelector('.load-more');
    }
    if (more) more.classList.toggle('hidden', true);
    bindActorCards(body);
    cacheSet(key, { items: actorState.items, cursor: actorState.cursor, hasMore: actorState.hasMore });
    updateRefreshTip('btn-refresh-actors', key);
    fillViewport(actorState.hasMore, maybeMoreActors);
  } catch (e) {
    if (req !== actorState.req) return;
    if (reset) body.innerHTML = emptyBox('演员榜加载失败', e.message, '😵', 'renderActors()');
    else { setListLoading(body, false); toast('加载更多失败：' + (e.message || '')); }
  } finally {
    if (req === actorState.req) actorState.loading = false;
  }
}

// 演员榜的画法：缓存命中和刚拉完数据都走这一条路。
function paintActors(body) {
  body.innerHTML = actorState.items.length
    ? `<div class="actor-grid"></div>${actorState.hasMore ? loadMoreHTML() : ''}`
    : emptyBox('榜上暂时没有人', '过一会儿再来看看', '🎭');
  const grid = body.querySelector('.actor-grid');
  if (grid) grid.innerHTML = actorState.items.map((a, i) => actorCardHTML(a, i)).join('');
  bindActorCards(body);
  fillViewport(actorState.hasMore, maybeMoreActors);
}

async function renderActor(id) {
  const view = $('#view');
  if (!id) return nav('/actors');
  worksState.userID = id;
  worksState.items = []; worksState.cursor = ''; worksState.hasMore = false;
  view.innerHTML = `<div class="view-inner">
    <div class="top-row"><button class="back" onclick="goBack('/actors')">← 返回</button>${refreshBtnHTML('btn-refresh-works', 'works:' + id)}</div>
    <div id="actor-hero">${skeletonHero()}</div>
    <div class="sec-title">演过的剧 <span class="count" id="works-count"></span></div>
    <div id="actor-works">${skeletonGrid(6)}</div>
  </div>`;
  onNearBottom(view, maybeMoreWorks);
  bindRefresh('btn-refresh-works', async () => {
    cacheDel('works:' + worksState.userID);
    await loadWorks(true, true);
    toast('作品列表已经重新拉过了');
  });
  try {
    const p = await api('/api/actor?id=' + encodeURIComponent(id));
    const hero = $('#actor-hero');
    if (hero) {
      const bits = [];
      if (p.followers) bits.push(fmtCount(p.followers) + ' 粉丝');
      if (p.likes) bits.push(fmtCount(p.likes) + ' 获赞');
      hero.innerHTML = `<div class="actor-hero">
        ${avatarBubble(p.name, p.avatar, 'xl')}
        <div class="actor-hero-info">
          <h1>${esc(p.name || '这位演员')}</h1>
          <div class="detail-meta">
            ${(p.tags || []).map(t => `<span class="pill">${esc(t)}</span>`).join('')}
            ${bits.map(b => `<span class="pill">${esc(b)}</span>`).join('')}
          </div>
          <p class="desc">${esc(p.desc || '这位演员还没写简介。')}</p>
        </div>
      </div>`;
    }
  } catch (e) {
    const hero = $('#actor-hero');
    if (hero) hero.innerHTML = emptyBox('演员主页加载失败', e.message, '😵');
  }
  await loadWorks(true);
}

function maybeMoreWorks() {
  if (!worksState.hasMore || worksState.loading || !nearBottom()) return;
  loadWorks(false);
}

async function loadWorks(reset, force) {
  const body = $('#actor-works');
  if (!body) return;
  const key = 'works:' + worksState.userID;
  updateRefreshTip('btn-refresh-works', key);
  // 缓存里有就直接画出来，不发请求；点「刷新」才 force 回源。
  if (reset && !force) {
    const c = cacheGet(key);
    if (c && c.items && c.items.length) {
      worksState.items = c.items;
      worksState.cursor = c.cursor || '';
      worksState.hasMore = !!c.hasMore;
      paintWorks(body);
      return;
    }
  }
  if (!reset && (worksState.loading || !worksState.hasMore)) return;
  const req = (worksState.req = (worksState.req || 0) + 1);
  worksState.loading = true;
  if (!reset) setListLoading(body, true);
  try {
    const d = await api('/api/actor/works?id=' + encodeURIComponent(worksState.userID) + '&cursor=' + encodeURIComponent(reset ? '' : worksState.cursor) + (force ? '&refresh=1' : ''));
    if (req !== worksState.req) return;
    const base = reset ? [] : worksState.items;
    const items = freshOnly(base, usableItems(d.items));
    const start = base.length;
    worksState.items = reset ? items : base.concat(items);
    worksState.cursor = d.cursor || '';
    worksState.hasMore = !!d.has_more;
    if (reset) worksState.emptyPages = 0;
    else if (!items.length) {
      // 上游把同一页原样再给一遍时，别一直往下翻。
      worksState.emptyPages = (worksState.emptyPages || 0) + 1;
      if (worksState.emptyPages >= 2) worksState.hasMore = false;
    } else worksState.emptyPages = 0;
    if (reset) {
      paintWorks(body);
    } else {
      appendCards(body, items, start, worksState.hasMore);
    }
    const cnt = $('#works-count');
    if (cnt) cnt.textContent = worksState.items.length ? worksState.items.length + ' 部' : '';
    let more = body.querySelector('.load-more');
    if (worksState.hasMore && !more) {
      body.insertAdjacentHTML('beforeend', loadMoreHTML());
      more = body.querySelector('.load-more');
    }
    if (more) more.classList.toggle('hidden', true);
    cacheSet(key, { items: worksState.items, cursor: worksState.cursor, hasMore: worksState.hasMore });
    updateRefreshTip('btn-refresh-works', key);
    fillViewport(worksState.hasMore, maybeMoreWorks);
  } catch (e) {
    if (req !== worksState.req) return;
    if (reset) body.innerHTML = emptyBox('作品加载失败', e.message, '😵', `loadWorks(true)`);
    else { setListLoading(body, false); toast('加载更多失败：' + (e.message || '')); }
  } finally {
    if (req === worksState.req) worksState.loading = false;
  }
}

// 演员作品列表的画法：缓存命中和刚拉完数据都走这一条路。
function paintWorks(body) {
  body.innerHTML = worksState.items.length
    ? `<div class="grid">${worksState.items.map(cardHTML).join('')}</div>${worksState.hasMore ? loadMoreHTML() : ''}`
    : emptyBox('还没收录作品', '这位演员的剧暂时没上架', '📭');
  bindCards(body);
  const cnt = $('#works-count');
  if (cnt) cnt.textContent = worksState.items.length ? worksState.items.length + ' 部' : '';
  fillViewport(worksState.hasMore, maybeMoreWorks);
}

// 详情页点演员名：先按名字搜，命中演员条目就直接进演员主页。
async function renderCast(name) {
  const view = $('#view');
  castState.name = name || '';
  castState.items = []; castState.cursor = ''; castState.hasMore = false;
  view.innerHTML = `<div class="view-inner">
    <button class="back" onclick="goBack('/home')">← 返回</button>
    <div class="cast-hero">
      ${avatarBubble(name, '', 'lg')}
      <div class="cast-hero-info">
        <h1>${esc(name || '演员')}</h1>
        <p class="page-sub">按 TA 的名字找到的作品</p>
      </div>
      <div class="head-tools">${refreshBtnHTML('btn-refresh-cast', 'cast:' + castState.name)}</div>
    </div>
    <div id="cast-body">${skeletonGrid(6)}</div>
  </div>`;
  onNearBottom(view, maybeMoreCast);
  bindRefresh('btn-refresh-cast', async () => {
    cacheDel('cast:' + castState.name);
    await loadCast(true, true);
    toast('这一页已经重新拉过了');
  });
  await loadCast(true);
}

function maybeMoreCast() {
  if (!castState.hasMore || castState.loading || !nearBottom()) return;
  loadCast(false);
}

async function loadCast(reset, force) {
  if (!castState.name) return;
  const body = $('#cast-body');
  if (!body) return;
  const key = 'cast:' + castState.name;
  updateRefreshTip('btn-refresh-cast', key);
  // 缓存里有就直接画出来，不发请求；点「刷新」才 force 回源。
  if (reset && !force) {
    const c = cacheGet(key);
    if (c && c.items && c.items.length) {
      castState.items = c.items;
      castState.cursor = c.cursor || '';
      castState.hasMore = !!c.hasMore;
      paintCast(body);
      return;
    }
  }
  if (!reset && (castState.loading || !castState.hasMore)) return;
  const req = (castState.req = (castState.req || 0) + 1);
  castState.loading = true;
  if (!reset) setListLoading(body, true);
  try {
    const d = await api('/api/search?q=' + encodeURIComponent(castState.name) + '&filter=&cursor=' + encodeURIComponent(reset ? '' : castState.cursor) + (force ? '&refresh=1' : ''));
    if (req !== castState.req) return;
    const raw = d.items || [];
    // 搜出来第一位如果是同名的演员条目，直接跳他的主页。
    // 必须用 replace：/cast/名字 只是"查一下"这一跳的中转站，不该留在历史里，
    // 否则用户点「返回」会回到这张页、它又立刻跳到演员主页，返回键等于失灵。
    if (reset) {
      const hit = raw.find(it => it.type === 'actor' && it.title === castState.name);
      if (hit && nav('/actor/' + hit.id, { replace: true })) return;
      // 转发没成（不支持 replaceState）就照常把作品列表画出来，页面至少是能用的
    }
    const base = reset ? [] : castState.items;
    const items = freshOnly(base, usableItems(raw));
    const start = base.length;
    castState.items = reset ? items : base.concat(items);
    castState.cursor = d.cursor || '';
    castState.hasMore = !!d.has_more;
    if (reset) castState.emptyPages = 0;
    else if (!items.length) {
      castState.emptyPages = (castState.emptyPages || 0) + 1;
      if (castState.emptyPages >= 2) castState.hasMore = false;
    } else castState.emptyPages = 0;
    if (reset) {
      paintCast(body);
    } else {
      appendCards(body, items, start, castState.hasMore);
    }
    let more = body.querySelector('.load-more');
    if (castState.hasMore && !more) {
      body.insertAdjacentHTML('beforeend', loadMoreHTML());
      more = body.querySelector('.load-more');
    }
    if (more) more.classList.toggle('hidden', true);
    cacheSet(key, { items: castState.items, cursor: castState.cursor, hasMore: castState.hasMore });
    updateRefreshTip('btn-refresh-cast', key);
    fillViewport(castState.hasMore, maybeMoreCast);
  } catch (e) {
    if (req !== castState.req) return;
    if (reset) body.innerHTML = emptyBox('没搜到作品', e.message, '😵', `loadCast(true)`);
    else { setListLoading(body, false); toast('加载更多失败：' + (e.message || '')); }
  } finally {
    if (req === castState.req) castState.loading = false;
  }
}

// 按名字搜到的作品列表的画法：缓存命中和刚拉完数据都走这一条路。
function paintCast(body) {
  body.innerHTML = castState.items.length
    ? `<div class="grid">${castState.items.map(cardHTML).join('')}</div>${castState.hasMore ? loadMoreHTML() : ''}`
    : emptyBox('没找到作品', '换个名字搜搜看，或者去演员榜逛逛', '🎭', `nav('/actors')`);
  bindCards(body);
  fillViewport(castState.hasMore, maybeMoreCast);
}

function fmtCount(n) {
  if (n >= 100000000) return (n / 100000000).toFixed(1).replace(/\.0$/, '') + ' 亿';
  if (n >= 10000) return (n / 10000).toFixed(1).replace(/\.0$/, '') + ' 万';
  return String(n);
}

/* ---------------- 账号登录 ---------------- */
async function loadAccount() {
  try {
    state.account = await api('/api/account/me');
  } catch (e) { /* keep old */ }
}

function accountPanelHTML() {
  const a = state.account || {};
  if (a.logged_in) {
    return `<div class="panel">
      <h3>红果账号</h3>
      <div class="setrow" style="align-items:center">
        <span style="font-weight:800;font-size:14px">当前账号</span>
        ${a.avatar ? `<img src="${esc(a.avatar)}" alt="" style="width:34px;height:34px;border-radius:50%;border:2px solid var(--ink);margin-left:10px;object-fit:cover" onerror="this.style.display='none'">` : ''}
        <span style="font-weight:900;margin-left:8px">${esc(a.name || '红果用户')}</span>
      </div>
      <p class="hint">登录状态下，追剧与观看记录和红果云端双向同步：这里点的「追剧」手机 App 里也能看到，App 里追的剧登录后会自动出现在这里。</p>
      <div class="setrow">
        <span style="font-weight:800;font-size:14px">云端同步</span>
        <button class="btn btn-ghost" id="acct-sync" style="padding:7px 16px;font-size:13px">立即同步</button>
      </div>
      <div class="setrow">
        <span style="font-weight:800;font-size:14px">退出登录</span>
        <button class="btn btn-ghost" id="acct-logout" style="padding:7px 16px;font-size:13px">退出</button>
      </div>
    </div>`;
  }
  return `<div class="panel">
    <h3>红果账号</h3>
    <p class="hint">现在用的是免登录模式：追剧和观看记录只存在本机。登录红果账号后，两边云端双向同步——手机上追的剧，登录后自动出现在「追剧」页。</p>
    <div class="setrow">
      <span style="font-weight:800;font-size:14px">登录</span>
      <button class="btn btn-yellow" id="acct-login" style="padding:7px 16px;font-size:13px">扫码登录</button>
    </div>
  </div>`;
}

function bindAccountPanel() {
  const login = $('#acct-login');
  if (login) login.onclick = () => openLoginDialog();
  const sync = $('#acct-sync');
  if (sync) sync.onclick = async () => {
    sync.disabled = true; sync.textContent = '同步中…';
    try {
      state.lib = await api('/api/account/sync', { method: 'POST' });
      toast('云端数据已同步');
    } catch (e) { toast(e.message); }
    sync.disabled = false; sync.textContent = '立即同步';
    if (location.hash === '#/library') renderLibrary();
  };
  const out = $('#acct-logout');
  if (out) out.onclick = async () => {
    state.lib = await api('/api/account/logout', { method: 'POST' });
    state.account = { logged_in: false, name: '', avatar: '' };
    toast('已退出登录，本地追剧保留');
    if (location.hash === '#/settings') renderSettings();
  };
}

// 登录态刷新后，只替换设置页第一块（账号面板），不整页重建。
function refreshAccountPanel() {
  const panel = document.querySelector('#view .panel');
  if (!panel) return;
  panel.outerHTML = accountPanelHTML();
  bindAccountPanel();
}

let loginToken = '';
let loginMode = 'qr';

// 登录弹窗：扫码 / 短信两种方式。
function openLoginDialog() {
  openDialog('登录红果账号', `
    <p class="hint">下方是红果官网的登录页（本地反代）：用<strong>红果 App 扫一扫</strong>扫页面上的二维码，
    在手机上确认登录。人机验证、滑块都走官方页面。登录成功后这个弹窗自动关闭，
    追剧和观看记录自动和云端对齐。</p>
    <div style="text-align:center;margin:14px 0">
      <iframe id="official-frame" src="" style="width:100%;max-width:760px;height:600px;border:2px solid var(--ink);border-radius:16px;background:#fff"></iframe>
    </div>
    <p class="hint" id="official-tip" style="text-align:center">正在打开官网登录页…</p>`, async (root) => {
    let officialURL = '';
    try { officialURL = (await api('/api/account/official')).url || ''; } catch (e) {}
    const frame = $('#official-frame');
    const tip = $('#official-tip');
    if (!officialURL || !frame) {
      if (tip) tip.textContent = '官网反代未就绪，请稍后再试';
      return;
    }
    frame.src = officialURL;
    if (tip) tip.textContent = '在下方网页里点「登录」，用红果 App 扫码';
    clearInterval(state.qrPoll);
    state.qrPoll = setInterval(async () => {
      let r;
      try { r = await api('/api/account/me'); } catch (e) { return; }
      if (!r.logged_in) return;
      clearInterval(state.qrPoll);
      const merged = await api('/api/account/sync', { method: 'POST' }).catch(() => null);
      state.lib = merged || state.lib;
      finishLogin({ user: { name: r.name, avatar: r.avatar } });
    }, 2000);
  });
}

/* ---------------- 追剧 ---------------- */
async function loadLibrary() {
  try {
    state.lib = await api('/api/library');
  } catch (e) { /* keep old */ }
}

function applyFollows(list) {
  state.lib.follows = list;
}

async function renderLibrary() {
  const view = $('#view');
  await loadLibrary();
  const h = state.lib.history || [];
  const f = state.lib.follows || [];
  view.innerHTML = `<div class="view-inner">
    <div class="page-head">
      <div>
        <h1 class="page-title"><span class="hl">我的追剧</span> 📌</h1>
        <p class="page-sub">${f.length} 部在追 · ${h.length} 部看过${state.account.logged_in ? ' · ☁️ 已登录，云端同步中' : ''}</p>
      </div>
      ${h.length ? '<button class="btn btn-ghost" id="clear-hist">清空观看记录</button>' : ''}
    </div>
    <div class="sec-title">追剧中 <span class="count">${f.length}</span></div>
    ${f.length ? `<div class="grid">${f.map((x, i) => cardHTML({ id: x.series_id, title: x.title, cover: x.cover, eps: x.eps, _progress: x.eps && x.last_ep ? (x.last_ep / x.eps) * 100 : null, _play: followEp(x) }, i)).join('')}</div>` : emptyBox('还没追任何剧', '看中哪部，进详情页点一下「追剧」', '📌')}
    <div class="sec-title" style="margin-top:38px">最近看过 <span class="count">${h.length}</span></div>
    ${h.length ? h.map(x => `<div class="row" data-id="${esc(x.series_id)}">
        <div class="thumb">${coverImg(x)}</div>
        <div class="meta"><h4>${esc(x.title)}</h4><p>看到第 ${x.ep_num} 集${x.dur ? ' · ' + Math.round((x.pos / x.dur) * 100) + '%' : ''}</p>${x.dur ? `<div class="rowbar"><i style="width:${Math.min(100, Math.round((x.pos / x.dur) * 100))}%"></i></div>` : ''}</div>
        <button class="go" data-play="${esc(String(x.ep_num || 1))}" title="接着看">▶</button>
      </div>`).join('') : emptyBox('还没有观看记录', '随便点开一集，进度会记在这里', '🕘')}
  </div>`;
  bindCards(view);
  // 整行进详情；右边那颗 ▶ 才直接续播（没有集号就退回详情页）。
  $$('.row', view).forEach(r => {
    r.onclick = () => nav('/series/' + r.dataset.id);
    const g = $('.go', r);
    if (!g) return;
    g.onclick = e => {
      e.stopPropagation();
      const n = Number(g.dataset.play) || 0;
      if (n > 0) return playSeries(r.dataset.id, n);
      nav('/series/' + r.dataset.id);
    };
  });
  const clear = $('#clear-hist');
  if (clear) clear.onclick = async () => {
    for (const x of h) await api('/api/history/remove', { method: 'POST', body: JSON.stringify({ id: x.series_id }) });
    await loadLibrary();
    renderLibrary();
    toast('已清空观看记录');
  };
}

/* ---------------- 设置 ---------------- */
async function renderSettings() {
  const st = state.lib.settings || {};
  // 还没进过播放器时 P 里只有默认值，进设置页先按设置文件对齐一次
  if (!P.open) applyVolume(st.volume == null ? 0.9 : st.volume, !!st.muted, false);
  // 先把页面画出来再取数：解码器那一项要跑 PowerShell 查包状态（半秒起步），
  // 串着 await 就等于「点了设置，界面半天不动」。先用上一次的快照顶上，回来再补。
  $('#view').innerHTML = settingsHTML(st, state.cfg, state.dec);
  bindSettings(st);
  bindAccountPanel();

  // 三件事并行；谁先回来补谁那一块，页面本身已经能点能滚了。
  loadLibrary().then(() => {
    const el = $('#set-vol');
    if (!el) return;
    const s = state.lib.settings || {};
    // 极少数情况下（刚启动就点设置）页面是拿默认值画的，这里按真实设置对齐一遍。
    $$('#q-seg button').forEach(x => x.classList.toggle('on', x.dataset.q === (s.quality || '720p')));
    const au = $('#autonext');
    if (au) {
      const on = s.auto_next !== false;
      au.className = 'btn ' + (on ? 'on' : 'btn-ghost');
      au.textContent = on ? '已开启' : '已关闭';
      au.style.padding = '7px 16px'; au.style.fontSize = '13px';
    }
    if (!P.open) applyVolume(s.volume == null ? 0.9 : s.volume, !!s.muted, false);
    if (document.activeElement !== el) syncSetVol();
  }).catch(() => {});
  loadDecoder().then(() => { if ($('#dec-body')) paintDecPanel(); });
  api('/api/config').then(c => { state.cfg = c; patchSettingsStats(); }).catch(() => {});
  // 账号登录态：登录/退出后设置页要能切换面板。
  loadAccount().then(refreshAccountPanel).catch(() => {});
  // 版本：先用内存快照画，再后台查一次（6 小时内直接吃缓存，不会每次都回源）
  api('/api/update').then(u => { state.upd = u; paintUpdPanel(); paintUpdBanner(); }).catch(() => {});
  updCheck(false).catch(() => {});
}

// 设置页的结构。cfg / d 允许为空：空的时候显示占位，取回来再补。
function settingsHTML(st, cfg, d) {
  cfg = cfg || {};
  return `<div class="view-inner">
    <div class="page-head">
      <div>
        <h1 class="page-title"><span class="hl">设置</span> ⚙️</h1>
        <p class="page-sub">播放偏好与本地缓存</p>
      </div>
    </div>

    ${accountPanelHTML()}

    <div class="panel">
      <h3>清晰度</h3>
      <p class="hint">越高越清楚，也越占缓存。切换后会重新下载当前这一集。</p>
      <div class="seg" id="q-seg">
        ${QUALITIES.map(q => `<button data-q="${q}" class="${st.quality === q ? 'on' : ''}">${QUALITY_LABEL[q]}</button>`).join('')}
      </div>
    </div>

    <div class="panel">
      <h3>解码</h3>
      <p class="hint">红果的视频是 H.265（HEVC），Windows 上只能靠系统里那个 HEVC 解码器来解。缺它的时候最常见的样子是「有声音、画面全黑」，而且不报错——所以这里把它摊开写清楚。</p>
      <div id="dec-body">${decPanelBodyHTML(d)}</div>
    </div>

    <div class="panel">
      <h3>音量</h3>
      <p class="hint">播放时也能直接调：鼠标停在控制栏的喇叭上出滑杆，点喇叭静音，↑ ↓ 微调、M 静音。</p>
      <div class="setrow">
        <span style="font-weight:800;font-size:14px">视频音量</span>
        <b id="set-vol-pct" style="font-size:14px">${Math.round(P.volume * 100)}%</b>
      </div>
      <input class="vol-range" id="set-vol" type="range" min="0" max="100" step="1" value="${Math.round(P.volume * 100)}">
    </div>

    <div class="panel">
      <h3>连播</h3>
      <p class="hint">一集播完自动接下一集。</p>
      <div class="setrow">
        <span style="font-weight:800;font-size:14px">自动下一集</span>
        <button class="btn ${st.auto_next ? 'on' : 'btn-ghost'}" id="autonext" style="padding:7px 16px;font-size:13px">${st.auto_next ? '已开启' : '已关闭'}</button>
      </div>
    </div>

    <div class="panel">
      <h3>本地缓存</h3>
      <p class="hint">解密后的分集存在本机，二次播放秒开。缓存上限 <span id="cache-cap">${Math.round((cfg.cache_mb || 4096) / 1024)} GB</span>，超出自动清理最旧的。</p>
      <div class="setrow">
        <span style="font-weight:800;font-size:14px">当前占用</span>
        <span id="cache-size" style="font-weight:900">${cfg.cache_size != null ? fmtSize(cfg.cache_size) : '计算中…'}</span>
      </div>
      <div class="setrow">
        <span style="font-weight:800;font-size:14px">清理缓存</span>
        <button class="btn btn-ghost" id="clear-cache" style="padding:7px 16px;font-size:13px">清空</button>
      </div>
    </div>

    <div class="panel">
      <h3>列表缓存</h3>
      <p class="hint">首页、找剧、演员榜这些列表第一次拉下来就存在本机，下次进页面直接显示缓存，想看最新的点页面右上角的「刷新」。</p>
      <div class="setrow">
        <span style="font-weight:800;font-size:14px">已缓存列表</span>
        <span id="lists-count" style="font-weight:900">${cfg.lists != null ? (cfg.lists || 0) + ' 份' : '—'}</span>
      </div>
      <div class="setrow">
        <span style="font-weight:800;font-size:14px">清空列表缓存</span>
        <button class="btn btn-ghost" id="clear-lists" style="padding:7px 16px;font-size:13px">清空</button>
      </div>
    </div>

    <div class="panel">
      <h3>匿名设备</h3>
      <p class="hint">红果不需要登录，每次请求都用一台虚拟手机的身份。若提示「匿名设备被限流」，换一台会重新注册一部<strong>不同机型</strong>的手机，本机按旧设备缓存的列表和播放地址也一起清掉。</p>
      <div class="setrow">
        <span style="font-weight:800;font-size:14px">当前设备</span>
        <span id="dev-name" style="font-weight:900">${esc(cfg.device || '—')}</span>
      </div>
      <div class="setrow">
        <span style="font-weight:800;font-size:14px">换一台</span>
        <button class="btn btn-ghost" id="reset-dev" style="padding:7px 16px;font-size:13px">换机型</button>
      </div>
    </div>

    <div class="panel">
      <h3>版本更新</h3>
      <p class="hint">从 GitHub Releases 查新版本，后台静默检查，不挡启动。下载完先核对 SHA-256 再替换；替换失败（占用、权限、新版本起不来）会自动回滚到原来的 exe。</p>
      <div id="upd-body">${updPanelBodyHTML(state.upd)}</div>
    </div>

    <p style="text-align:center;font-size:12px;color:var(--ink-3);font-weight:700;margin:26px 0 0">
      红果小剧场 ${esc(cfg.version || '')} · 非官方客户端，内容版权归红果短剧所有
    </p>
  </div>`;
}

// 设置页上的交互绑定。拆出来是因为页面会先画、数据后到：
// 补数据时只重画某一块，不能整页重建（会丢滚动位置和正在拖的滑杆）。
function bindSettings(st) {
  $$('#q-seg button').forEach(b => b.onclick = async () => {
    const q = b.dataset.q;
    const cur = state.lib.settings || st;
    const s = await api('/api/settings', { method: 'POST', body: JSON.stringify({ ...cur, quality: q }) });
    state.lib.settings = s;
    $$('#q-seg button').forEach(x => x.classList.toggle('on', x === b));
    toast('清晰度：' + QUALITY_LABEL[q]);
  });

  bindDecButtons();
  bindUpdBtns();
  const setVol = $('#set-vol');
  if (setVol) {
    setVol.style.setProperty('--fill', setVol.value + '%');
    setVol.oninput = () => {
      applyVolume(Number(setVol.value) / 100, false, false);
      $('#set-vol-pct').textContent = Math.round(P.volume * 100) + '%';
    };
    setVol.onchange = () => saveVolume();
  }
  $('#autonext').onclick = async () => {
    // 每次点击都按"当前存储值"取反。这里不能用渲染时那份快照 st：
    // st 是进页面时拷下来的旧值，连点两次算出来的还是同一个结果，
    // 表现就是"点了没反应、得退出页面重进才能再切"。
    const cur = state.lib.settings || st;
    const next = !(cur.auto_next !== false);
    const s = await api('/api/settings', { method: 'POST', body: JSON.stringify({ ...cur, auto_next: next }) });
    state.lib.settings = s;
    const on = s.auto_next !== false;
    $('#autonext').className = 'btn ' + (on ? 'on' : 'btn-ghost');
    $('#autonext').textContent = on ? '已开启' : '已关闭';
    $('#autonext').style.padding = '7px 16px'; $('#autonext').style.fontSize = '13px';
    toast(on ? '已开启自动连播' : '已关闭自动连播');
  };
  $('#clear-cache').onclick = async () => {
    const r = await api('/api/cache/clear', { method: 'POST' });
    $('#cache-size').textContent = '0 B';
    toast('已清理 ' + fmtSize(r.freed || 0));
  };
  $('#clear-lists').onclick = async () => {
    const r = await api('/api/cache/lists', { method: 'POST' });
    cacheClearAll();
    $('#lists-count').textContent = '0 份';
    toast('已清空 ' + (r.cleared || 0) + ' 份列表缓存');
  };
  $('#reset-dev').onclick = async () => {
    const btn = $('#reset-dev');
    btn.disabled = true;
    btn.textContent = '换机中…';
    try {
      const r = await api('/api/reset-device', { method: 'POST' });
      // 换了设备，上游给的数据不一样了，旧的列表缓存一起丢掉。
      await api('/api/cache/lists', { method: 'POST' });
      cacheClearAll();
      if (r.device) $('#dev-name').textContent = r.device;
      toast('已换成 ' + (r.device || '新的匿名设备'));
    } catch (e) {
      toast('重置失败：' + e.message);
    } finally {
      btn.disabled = false;
      btn.textContent = '换机型';
    }
  };
}

// 设置页的数据是后到的：这里只改数字，不动结构，免得把滚动位置弄丢。
function patchSettingsStats() {
  const c = state.cfg || {};
  const sz = $('#cache-size');
  if (sz) sz.textContent = fmtSize(c.cache_size || 0);
  const lc = $('#lists-count');
  if (lc) lc.textContent = (c.lists || 0) + ' 份';
  const dn = $('#dev-name');
  if (dn && c.device) dn.textContent = c.device;
  const cap = $('#cache-cap');
  if (cap) cap.textContent = Math.round((c.cache_mb || 4096) / 1024) + ' GB';
}

// 设置页那条音量滑杆（不是播放器里的 #vol-range）。
function syncSetVol() {
  const el = $('#set-vol');
  if (!el) return;
  const pct = Math.round(P.volume * 100);
  el.value = String(pct);
  el.style.setProperty('--fill', pct + '%');
  const t = $('#set-vol-pct');
  if (t) t.textContent = pct + '%';
}

// 解码器那块单独重画：状态回来之前写「查询中…」，回来后原地换按钮和说明。
function paintDecPanel() {
  const box = $('#dec-body');
  if (!box) return;
  box.innerHTML = decPanelBodyHTML(state.dec);
  bindDecButtons();
}

function decPanelBodyHTML(d) {
  const ok = !!d && d.state === 'ok';
  const pending = !d && !state.decAt;
  const btn = (id, cls, label) =>
    `<button class="btn ${cls}" id="${id}" style="padding:7px 16px;font-size:13px">${label}</button>`;
  if (pending) {
    return `<div class="setrow">
        <span style="font-weight:800;font-size:14px">HEVC 解码器</span>
        <span style="font-weight:900" id="dec-state">查询中…</span>
      </div>
      <p class="hint" style="margin:12px 0 0">正在查系统里有没有 HEVC 解码器…</p>`;
  }
  return `
      <div class="setrow">
        <span style="font-weight:800;font-size:14px">HEVC 解码器</span>
        <span style="font-weight:900" id="dec-state">${decStateText(d)}</span>
      </div>
      <div class="setrow" style="gap:8px;flex-wrap:wrap;justify-content:flex-end">
        ${!ok && d && d.can_install ? btn('dec-btn-install', 'btn-yellow', '自动安装') : ''}
        ${d && d.can_repair ? btn('dec-btn-repair', 'btn-yellow', '修复注册') : ''}
        ${ok ? '' : btn('dec-btn-store', 'btn-ghost', '去商店安装') + btn('dec-btn-store-web', 'btn-ghost', '网页版页面')}
        ${d && d.can_install ? btn('dec-btn-reveal', 'btn-ghost', '打开安装包位置') : ''}
      </div>
      <p class="hint" style="margin:12px 0 0">${decHintText(d)}</p>`;
}

function fmtSize(n) {
  if (n > 1 << 30) return (n / (1 << 30)).toFixed(1) + ' GB';
  if (n > 1 << 20) return (n / (1 << 20)).toFixed(0) + ' MB';
  return Math.max(0, Math.round(n / 1024)) + ' KB';
}

/* ---------------- 系统 HEVC 解码器 ---------------- */
/* 红果的视频是 H.265，Windows 上只有 Media Foundation 那一个解码器能解。
   缺了它最难受的表现不是报错，而是"有声音、画面全黑"，用户根本不知道
   出了什么事。所以启动就查一次、缺了就挂条提示，黑屏时也答得出下一步。 */

function dec() { return state.dec || null; }

async function loadDecoder() {
  try { state.dec = await api('/api/decoder'); }
  catch (e) { state.dec = null; }
  state.decAt = Date.now();
  paintDecBanner();
  return state.dec;
}

function decStateText(d) {
  if (!d) return '查询失败';
  switch (d.state) {
    case 'ok': return '已就绪' + (d.version ? ' · ' + d.version : '');
    case 'missing': return '未安装';
    case 'broken': return '状态异常' + (d.detail ? ' · ' + d.detail : '');
    default: return '探测失败' + (d.detail ? ' · ' + d.detail : '');
  }
}

function paintDecBanner() {
  const el = $('#dec-banner');
  if (!el) return;
  const d = dec();
  // 刚装完/刚修好：即使探测已经变成 ok，也要提示重开程序——MFT 是进程启动时枚举的。
  if (state.decFresh) {
    el.innerHTML = `<span class="dec-icon">!</span>
      <p>HEVC 解码器已就绪，重开一次程序才会生效</p>
      <div class="dec-acts">
        <button class="btn btn-yellow" id="dec-store">立即重启</button>
        <button class="dec-close" id="dec-close" title="先不管">✕</button>
      </div>`;
    el.classList.remove('hidden');
    $('#dec-store').onclick = () => restartApp('正在重启…');
    $('#dec-close').onclick = () => el.classList.add('hidden');
    return;
  }
  if (!d || d.state === 'ok') {
    el.classList.add('hidden');
    el.innerHTML = '';
    return;
  }
  const text = d.state === 'broken'
    ? `HEVC 解码器状态异常（${esc(d.detail || '未知')}），画面很可能出不来`
    : d.state === 'missing'
      ? '系统还没有 HEVC 解码器，红果的视频会只有声音、没有画面'
      : '查不到系统的 HEVC 解码器状态，画面可能会黑';
  el.innerHTML = `<span class="dec-icon">!</span>
    <p>${text}</p>
    <div class="dec-acts">
      ${d.can_install ? '<button class="btn btn-yellow" id="dec-install">自动安装</button>' : ''}
      ${d.can_repair ? '<button class="btn btn-yellow" id="dec-repair">修复注册</button>' : ''}
      <button class="btn btn-ghost" id="dec-store">去商店安装</button>
      <button class="btn btn-ghost" id="dec-restart">已安装，重启</button>
      <button class="dec-close" id="dec-close" title="先不管">✕</button>
    </div>`;
  el.classList.remove('hidden');
  if (d.can_install) $('#dec-install').onclick = () => installDecoder();
  if (d.can_repair) $('#dec-repair').onclick = () => repairDecoder();
  $('#dec-store').onclick = () => openDecoderStore();
  $('#dec-restart').onclick = () => restartApp();
  $('#dec-close').onclick = () => el.classList.add('hidden');
}

function decOK() { const d = state.dec; return !!d && d.state === 'ok'; }

// 设置页那段说明文字：按当前状态给"下一步该点哪个按钮"。
function decHintText(d) {
  if (!d) return '查不到解码器状态，可能是安全软件拦了查询命令。';
  if (d.state === 'ok') {
    return '已就绪' + (d.version ? '（' + esc(d.version) + '）' : '') +
      '。装完或修完解码器必须重开一次程序才生效（解码器是进程启动时枚举的）。';
  }
  if (d.state === 'broken') {
    return '扩展装着但状态是「' + esc(d.detail || '异常') + '」，这种包在、注册坏了的情况，点「修复注册」原地重注册即可，不用卸载；' +
      '修不好就先卸载再装：PowerShell 里运行 <span style="white-space:nowrap">Get-AppxPackage ' + esc(d.family || 'Microsoft.HEVCVideoExtension') + ' | Remove-AppxPackage</span>。';
  }
  if (d.can_install) {
    return '程序目录里有离线安装包 <span style="white-space:nowrap">' + esc(d.installer || '') + '</span>，点「自动安装」直接侧载。' +
      '这条路不查商店授权，所以「商店装不上 / 免费 OEM 版提示此应用不可用 / 付费版装了没画面」的机器都能成。装完必须重开程序。';
  }
  return '商店深链打不开（精简版系统删了 Store）就用「网页版页面」，或者把 <span style="white-space:nowrap">HEVC视频扩展-双击安装.appx</span> 放到程序目录，重开后再点「自动安装」。';
}

function bindDecButtons() {
  const store = $('#dec-btn-store'), web = $('#dec-btn-store-web');
  if (store) store.onclick = () => openDecoderStore();
  if (web) web.onclick = () => openDecoderStore(true);
  const inst = $('#dec-btn-install');
  if (inst) inst.onclick = () => installDecoder();
  const rep = $('#dec-btn-repair');
  if (rep) rep.onclick = () => repairDecoder();
  const rev = $('#dec-btn-reveal');
  if (rev) rev.onclick = () => revealInstaller();
}

/* ---------------- 版本更新 ---------------- */
/* 检查走 GitHub Releases 的 update.json（latest 直链，不占 API 配额）。
   节流、下载、SHA-256 校验、替换和回滚都在后端；这里只画状态、按状态给按钮。 */

function updWhen(ts) {
  if (!ts) return '';
  const d = Date.now() / 1000 - Number(ts);
  if (d < 60) return '刚刚';
  if (d < 3600) return Math.round(d / 60) + ' 分钟前';
  if (d < 86400) return Math.round(d / 3600) + ' 小时前';
  return Math.round(d / 86400) + ' 天前';
}

function updPct(u) {
  if (!u || !u.total) return 0;
  return Math.max(0, Math.min(100, Math.round((u.received / u.total) * 100)));
}

function updPanelBodyHTML(u) {
  u = u || {};
  const btn = (id, cls, label) =>
    `<button class="btn ${cls}" id="${id}" style="padding:7px 16px;font-size:13px">${label}</button>`;
  const acts = inner => `<div class="setrow" style="gap:8px;flex-wrap:wrap;justify-content:flex-end;margin-top:12px">${inner}</div>`;
  const head = `<div class="setrow">
      <span style="font-weight:800;font-size:14px">当前版本</span>
      <span style="font-weight:900">v${esc(u.current || (state.cfg && state.cfg.version) || '')}</span>
    </div>`;

  if (!u.checked && !u.error) {
    return head + `<p class="hint" style="margin:12px 0 0">正在检查有没有新版本…</p>`;
  }
  if (!u.has_update) {
    const tip = u.error
      ? '检查失败：' + esc(u.error)
      : '已经是最新版本' + (u.checked_at ? '（上次检查 ' + updWhen(u.checked_at) + '）' : '');
    return head + `<p class="hint" style="margin:12px 0 0${u.error ? ';color:var(--red)' : ''}">${tip}</p>` +
      acts(btn('upd-check', 'btn-ghost', u.checking ? '检查中…' : '检查更新') + btn('upd-page', 'btn-ghost', '打开发布页'));
  }

  let mid = `<div class="setrow">
      <span style="font-weight:800;font-size:14px">最新版本</span>
      <span style="font-weight:900;color:var(--red)">v${esc(u.latest || '')}${u.size ? ' · ' + fmtSize(u.size) : ''}</span>
    </div>`;
  if (u.notes) mid += `<p class="hint" style="margin:10px 0 0">${esc(u.notes)}</p>`;

  if (u.phase === 'downloading') {
    const pct = updPct(u);
    mid += `<div class="upd-bar"><i style="width:${pct}%"></i></div>
      <p class="hint" style="margin:8px 0 0">正在下载 ${pct}% · ${fmtSize(u.received || 0)} / ${fmtSize(u.total || 0)}${u.speed ? ' · ' + fmtSize(u.speed) + '/s' : ''}</p>`;
  } else if (u.phase === 'ready') {
    mid += `<p class="hint" style="margin:10px 0 0">已下载并通过 SHA-256 校验，重启后生效。</p>`;
  } else if (u.phase === 'applying') {
    mid += `<p class="hint" style="margin:10px 0 0">正在替换程序文件…</p>`;
  } else if (u.error) {
    mid += `<p class="hint" style="margin:10px 0 0;color:var(--red)">${esc(u.error)}</p>`;
  }

  let row;
  if (u.phase === 'downloading' || u.phase === 'applying') {
    row = btn('upd-page', 'btn-ghost', '打开发布页');
  } else if (u.phase === 'ready') {
    row = btn('upd-apply', 'btn-yellow', '重启并更新') + btn('upd-page', 'btn-ghost', '打开发布页');
  } else {
    row = btn('upd-download', 'btn-yellow', u.error ? '重新下载' : '下载更新')
      + btn('upd-check', 'btn-ghost', '重新检查')
      + btn('upd-page', 'btn-ghost', '打开发布页');
  }
  return head + mid + acts(row);
}

function paintUpdPanel() {
  const box = $('#upd-body');
  if (!box) return;
  box.innerHTML = updPanelBodyHTML(state.upd);
  bindUpdBtns();
}

function bindUpdBtns() {
  const c = $('#upd-check'); if (c) c.onclick = () => updCheck(true);
  const d = $('#upd-download'); if (d) d.onclick = () => updDownload();
  const a = $('#upd-apply'); if (a) a.onclick = () => updApply();
  const p = $('#upd-page'); if (p) p.onclick = () => updOpenPage();
}

// 顶部那条「有新版本」提示条，跟解码器那条一样挂在滚动容器外面。
function paintUpdBanner() {
  const el = $('#upd-banner');
  if (!el) return;
  const u = state.upd;
  if (!u || !u.has_update || (state.updSkip && state.updSkip === u.latest)) {
    el.classList.add('hidden');
    el.innerHTML = '';
    return;
  }
  let text = `有新版本 v${esc(u.latest || '')} 可用（当前 v${esc(u.current || '')}）`;
  let acts = '<button class="btn btn-yellow" id="upd-bn-go">立即更新</button>';
  if (u.phase === 'downloading') {
    text += ' · 下载中 ' + updPct(u) + '%';
    acts = '<button class="btn btn-ghost" id="upd-bn-page">打开发布页</button>';
  } else if (u.phase === 'ready') {
    text += ' · 已下载';
    acts = '<button class="btn btn-yellow" id="upd-bn-go">重启并更新</button>';
  } else if (u.phase === 'applying') {
    text += ' · 正在替换…';
    acts = '';
  } else if (u.error) {
    text += ' · ' + esc(u.error);
    acts = '<button class="btn btn-yellow" id="upd-bn-go">重新下载</button><button class="btn btn-ghost" id="upd-bn-page">发布页</button>';
  }
  el.innerHTML = `<span class="dec-icon">↑</span><p>${text}</p>
    <div class="dec-acts">${acts}${u.force ? '' : '<button class="dec-close" id="upd-bn-close" title="先不管">✕</button>'}</div>`;
  el.classList.remove('hidden');

  const go = $('#upd-bn-go');
  if (go) go.onclick = () => {
    const cur = state.upd || {};
    if (cur.phase === 'ready') updApply(); else updDownload();
  };
  const pg = $('#upd-bn-page');
  if (pg) pg.onclick = () => updOpenPage();
  const cl = $('#upd-bn-close');
  if (cl) cl.onclick = () => { state.updSkip = (state.upd && state.upd.latest) || ''; paintUpdBanner(); };
}

async function updCheck(force) {
  try {
    state.upd = await api('/api/update/check', {
      method: 'POST',
      body: JSON.stringify({ force: !!force }),
      timeout: force ? 16000 : 12000,
    });
  } catch (e) {
    state.upd = Object.assign({ checked: true }, state.upd || {}, { error: e.message || '检查失败', checking: false });
  }
  paintUpdPanel();
  paintUpdBanner();
  if (state.upd && state.upd.phase === 'downloading') updPollStart();
  return state.upd;
}

async function updDownload() {
  try {
    state.upd = await api('/api/update/download', { method: 'POST' });
  } catch (e) {
    toast('下载失败：' + e.message, 4200);
    return;
  }
  paintUpdPanel();
  paintUpdBanner();
  updPollStart();
}

async function updApply() {
  $('#veil-text').textContent = '正在替换程序并重启…';
  $('#veil').classList.remove('hidden');
  try {
    await api('/api/update/apply', { method: 'POST', timeout: 15000 });
  } catch (e) {
    $('#veil').classList.add('hidden');
    toast('更新失败：' + e.message, 4600);
    return;
  }
  // 正常情况下这个窗口会被新进程顶掉。失败时后端把 phase 置成 error，得把遮罩收起来。
  const t0 = Date.now();
  const timer = setInterval(async () => {
    let u = null;
    try { u = await api('/api/update'); } catch (e) { clearInterval(timer); return; }
    state.upd = u;
    if (u && u.phase === 'error') {
      clearInterval(timer);
      $('#veil').classList.add('hidden');
      paintUpdPanel();
      paintUpdBanner();
      toast('更新失败：' + (u.error || '未知原因'), 5200);
      return;
    }
    if (Date.now() - t0 > 8000) clearInterval(timer);
  }, 500);
}

async function updOpenPage() {
  try { await api('/api/update/page', { method: 'POST' }); }
  catch (e) { toast('打不开浏览器：' + e.message, 4200); }
}

function updPollStart() {
  updPollStop();
  state.updPoll = setInterval(async () => {
    try { state.upd = await api('/api/update'); }
    catch (e) { updPollStop(); return; }
    paintUpdPanel();
    paintUpdBanner();
    if (!state.upd || state.upd.phase !== 'downloading') updPollStop();
  }, 700);
}

function updPollStop() {
  if (state.updPoll) { clearInterval(state.updPoll); state.updPoll = 0; }
}

function setDecBusy(on, label) {
  const t = label || '处理中…';
  const s = $('#dec-state');
  if (s) s.textContent = on ? t : decStateText(state.dec);
  ['#dec-btn-install', '#dec-btn-repair', '#dec-btn-store', '#dec-btn-store-web', '#dec-btn-reveal',
    '#dec-install', '#dec-repair', '#dec-store'].forEach(sel => {
      const b = document.querySelector(sel);
      if (b) b.disabled = !!on;
    });
}

// 装：走 /api/decoder/install，服务端用 Add-AppxPackage 侧载程序目录里的离线包。
async function installDecoder() {
  if (state.decBusy) return;
  state.decBusy = true;
  setDecBusy(true, '正在安装…');
  toast('正在安装 HEVC 解码器，可能要十几秒…', 8000);
  let r;
  try { r = await api('/api/decoder/install', { method: 'POST', timeout: 210000 }); }
  catch (e) { r = { ok: false, message: e.message }; }
  state.decBusy = false;
  if (r && r.state) state.dec = r.state;
  if (r && r.ok) {
    state.decFresh = true;
    if (r.state) state.dec = { ...r.state, state: 'ok' };
    setDecBusy(false);
    paintDecBanner();
    toast((r.message || '已安装') + '，重开程序后生效', 8000);
    refreshDecRow();
    return;
  }
  setDecBusy(false);
  const msg = (r && (r.message || r.code)) || '安装失败';
  toast(msg, 11000);
  paintDecBanner();
  refreshDecRow(msg);
}

// 修：已装但 Status 不对，原地 Add-AppxPackage -Register。
async function repairDecoder() {
  if (state.decBusy) return;
  state.decBusy = true;
  setDecBusy(true, '正在修复…');
  let r;
  try { r = await api('/api/decoder/repair', { method: 'POST', timeout: 210000 }); }
  catch (e) { r = { ok: false, message: e.message }; }
  state.decBusy = false;
  if (r && r.state) state.dec = r.state;
  if (r && r.ok) {
    state.decFresh = true;
    if (r.state) state.dec = { ...r.state, state: 'ok' };
    setDecBusy(false);
    paintDecBanner();
    toast((r.message || '已修复') + '，重开程序后生效', 8000);
    refreshDecRow();
    return;
  }
  setDecBusy(false);
  const msg = (r && (r.message || r.code)) || '修复失败';
  toast(msg, 11000);
  refreshDecRow(msg);
}

async function revealInstaller() {
  try { await api('/api/decoder/reveal', { method: 'POST' }); }
  catch (e) { toast('打开目录失败：' + e.message, 5000); }
}

// 装/修之后只刷新这一行，不重排整个设置页（重排会打断用户正在点的别的东西）。
function refreshDecRow(errMsg) {
  const s = $('#dec-state');
  if (!s) return;
  s.textContent = errMsg ? '操作失败' : decStateText(state.dec) + (state.decFresh ? ' · 重启生效' : '');
  const row = s.closest('.panel');
  if (row && state.decFresh) {
    // 把「自动安装 / 修复」换成一个「立即重启」，别让用户以为还要再点一次安装。
    ['#dec-btn-install', '#dec-btn-repair', '#dec-btn-store', '#dec-btn-store-web'].forEach(sel => {
      const b = document.querySelector(sel);
      if (b) b.remove();
    });
    if (!document.querySelector('#dec-btn-restart-now')) {
      const box = row.querySelector('.setrow:last-of-type');
      if (box) {
        const b = document.createElement('button');
        b.className = 'btn btn-yellow';
        b.id = 'dec-btn-restart-now';
        b.style.cssText = 'padding:7px 16px;font-size:13px';
        b.textContent = '立即重启';
        b.onclick = () => restartApp('正在重启…');
        box.insertBefore(b, box.firstChild);
      }
    }
  }
}


// 直接开商店安装页。装完回来点「已安装，重启」——MFT 是进程启动时枚举的，
// 不重启这个进程等于没装。web=true 走网页版，给没有 Store 应用的机器兜底。
async function openDecoderStore(web) {
  const useWeb = web === true || web === 1;
  try {
    await api('/api/decoder/store' + (useWeb ? '?web=1' : ''), { method: 'POST' });
    toast(useWeb ? '已用浏览器打开商店页面' : '已在商店打开「HEVC 视频扩展」，装完点「已安装，重启」', 5200);
  } catch (e) {
    toast('打开商店失败：' + e.message + '，可手动访问 apps.microsoft.com/detail/9N4WGH0Z6VHQ', 6000);
  }
}

async function restartApp(tip) {
  $('#veil-text').textContent = tip || '正在重启…';
  $('#veil').classList.remove('hidden');
  try {
    await api('/api/restart', { method: 'POST' });
    // 新进程会开一个新窗口，这个窗口随后由旧进程退出带走，不用等回包
  } catch (e) {
    $('#veil').classList.add('hidden');
    toast('重启失败：' + e.message, 4200);
  }
}

/* ---------------- 播放器 ---------------- */
const P = {
  open: false,
  sid: '',
  eid: '',
  series: null,
  quality: '',
  speed: 1,
  volume: 0.9,
  muted: false,
  jobKey: '',
  srcKey: '',
  poll: 0,
  saveTimer: 0,
  hideTimer: 0,
  resumeAt: 0,
  epNum: 1,
  from: '',
  sideTab: 'episodes',
  epGroup: 0,
  reelBusy: false,
  reelPending: 0,
  comments: null,
  danmaku: [],
  danmakuTotal: 0,
  dmCursor: '',
  dmHasMore: false,
  dmLoading: false,
  dmShown: new Set(),
  dmSeen: new Set(),
  dmNextStart: 0,
  dmLastTime: 0,
  dmOn: true,
  dmLevel: 0,
  dmArea: 'auto',
  dmSize: 1,
  dmTrackAt: null,
  watchdog: 0,
  earlyEndKey: '', // 已经为哪一集的「提前结束」重取过一次
};

/* 弹幕密度档位：等级越高弹幕越少，纵向落点也越往上下两端收。 */
const DM_LEVELS = [
  { name: '满屏', ratio: 1.00, note: '全部弹幕，铺满整个画面' },
  { name: '较多', ratio: 0.75, note: '去掉约四分之一，画面中间开始变稀' },
  { name: '适中', ratio: 0.55, note: '一半左右，中间区域基本空出来' },
  { name: '较少', ratio: 0.38, note: '少量弹幕，集中到画面上下两端' },
  { name: '极简', ratio: 0.25, note: '只留最少量，且只在最上和最下' },
];
const DM_TRACKS = [8, 17, 26, 35, 44, 53, 62, 71];
const DM_TRACK_WEIGHTS = [
  [1, 1, 1, 1, 1, 1, 1, 1],
  [1, 1, .9, .6, .3, .6, .9, 1],
  [1, 1, .8, .25, 0, .25, .8, 1],
  [1, .9, .4, 0, 0, 0, .4, .9],
  [1, .3, 0, 0, 0, 0, .3, 1],
];
const DM_AREA_NAME = { auto: '智能', full: '全屏', top: '上半', bottom: '下半' };

// 设置倍速：P.speed 是唯一事实来源，video 上同时改 playbackRate（当前）和
// defaultPlaybackRate（下次 load 后的初值），换集、切清晰度都不会掉回 1x。
function applySpeed(rate, persist) {
  const v = clampSpeed(rate);
  P.speed = v;
  const video = $('#video');
  video.defaultPlaybackRate = v;
  video.playbackRate = v;
  const chip = $('#btn-speed-menu');
  if (chip) chip.textContent = speedLabel(v);
  if (persist) {
    const st = state.lib.settings || {};
    api('/api/settings', { method: 'POST', body: JSON.stringify({ ...st, speed: v }) })
      .then(s => state.lib.settings = s).catch(() => {});
  }
  return v;
}

// 键盘 [ / ] 按档位走一格
function stepSpeed(dir) {
  const i = SPEEDS.indexOf(clampSpeed(P.speed));
  const next = SPEEDS[Math.max(0, Math.min(SPEEDS.length - 1, i + dir))];
  if (next === P.speed) return;
  applySpeed(next, true);
  toast('倍速 ' + speedLabel(next), 900);
}

/* 音量：P.volume / P.muted 是唯一事实来源，video.volume 只是它的投影。
   换集时 video.load() 会把音量重置回默认值，所以 playSrc 的 loadedmetadata 里还要再 apply 一次。 */
function clampVol(v) {
  const n = Number(v);
  if (!Number.isFinite(n)) return 0.9;
  return Math.min(1, Math.max(0, n));
}

// 音量拖一下就是几十次 input，不必每次都发请求：停手 500ms 再落盘。
let volSaveTimer = 0;
function saveVolume() {
  clearTimeout(volSaveTimer);
  volSaveTimer = setTimeout(() => {
    const st = state.lib.settings || {};
    // 音量为 0 时同时记成静音，否则下次启动会被当成「没设置过」扳回默认音量。
    const muted = P.muted || P.volume <= 0;
    api('/api/settings', { method: 'POST', body: JSON.stringify({ ...st, volume: P.volume, muted: muted }) })
      .then(s => state.lib.settings = s).catch(() => {});
  }, 500);
}

function applyVolume(vol, muted, persist) {
  P.volume = clampVol(vol);
  P.muted = !!muted || P.volume <= 0;
  const video = $('#video');
  if (video) {
    video.volume = P.volume;
    video.muted = P.muted;
  }
  syncVolUI();
  if (persist) saveVolume();
  return P.volume;
}

// 静音/恢复：静音只翻 muted，音量值留着，取消静音能回到原位。
function toggleMute() {
  if (P.muted || P.volume <= 0) applyVolume(P.volume > 0 ? P.volume : 0.9, false, true);
  else applyVolume(P.volume, true, true);
  toast(P.muted ? '已静音（M 恢复）' : '音量 ' + Math.round(P.volume * 100) + '%', 1000);
}

function syncVolUI() {
  const muted = P.muted || P.volume <= 0;
  const pct = Math.round(P.volume * 100);
  const range = $('#vol-range');
  range.value = String(pct);
  range.style.setProperty('--fill', pct + '%');
  const label = $('#vol-pct');
  label.textContent = muted ? '静音' : pct + '%';
  $('#btn-vol').classList.toggle('mute', muted);
  $('#ico-vol-hi').classList.toggle('hidden', muted || P.volume < 0.5);
  $('#ico-vol-low').classList.toggle('hidden', muted || P.volume >= 0.5);
  $('#ico-vol-off').classList.toggle('hidden', !muted);
  const mb = $('#vol-mute');
  mb.classList.toggle('on', muted);
  mb.textContent = muted ? '取消静音' : '静音';
}

// fromHash：从列表页直接拉起播放器时传进来（追剧 / 观看记录），关掉播放器就回到那一页。
// 从详情页、/play 路由进来的都不传，行为保持原样。
async function openPlayer(sid, eid, fromHash) {
  if (!sid || !eid) return nav('/home', { replace: true });
  // 直接从播放页启动（刷新、外部拉起）时，先在下面垫一张详情页，关掉播放器不至于空屏。
  if (!$('#view').innerHTML.trim() && sid) renderSeries(sid);
  P.from = fromHash || '';
  const el = $('#player');
  el.classList.remove('hidden');
  el.setAttribute('aria-hidden', 'false');
  document.body.classList.add('player-mode');
  P.open = true;
  P.sid = sid;
  P.eid = eid;
  P.resumeAt = 0;
  P.quality = (state.lib.settings && state.lib.settings.quality) || '720p';
  $('#btn-quality-menu').textContent = QUALITY_LABEL[P.quality] || P.quality;
  P.speed = clampSpeed(state.lib.settings && state.lib.settings.speed);
  $('#btn-speed-menu').textContent = speedLabel(P.speed);
  // 音量跟着设置走：不静音就恢复上次那一格，静音则保持静音（音量值仍留着）
  const stVol = state.lib.settings || {};
  applyVolume(stVol.volume, !!stVol.muted, false);

  const video = $('#video');
  video.pause();
  video.removeAttribute('src');
  video.load();
  P.srcKey = '';

  showLoading(true, '正在取片…', 0.02);
  $('#player-error').classList.add('hidden');
  $('#player').classList.remove('side-collapsed');
  $('#danmaku-layer').innerHTML = '';
  P.sideTab = 'episodes';
  P.epGroup = 0;
  P.fsGroup = 0;
  toggleFsEps(false);
  reelReset();
  P.reelBusy = false;
  P.mediaRetry = 0;
  P.comments = null;
  P.danmaku = [];
  P.danmakuTotal = 0;
  P.dmCursor = '';
  P.dmHasMore = false;
  P.dmShown = new Set();
  P.dmSeen = new Set();
  P.dmNextStart = 0;
  P.dmTrackAt = new Array(DM_TRACKS.length).fill(0);
  P.dmLastTime = 0;
  const dms = dmSettings();
  P.dmOn = dms.on;
  P.dmLevel = dms.level;
  P.dmArea = dms.area;
  P.dmSize = dms.size;
  syncDmUI();
  toggleDmPanel(false);
  switchSideTab('episodes');

  // 剧集信息（用于标题、选集、连播）
  if (!P.series || P.series.id !== sid) {
    try {
      const cached = (cacheGet('series:' + sid) || {}).detail;
      P.series = cached || await api('/api/series?id=' + encodeURIComponent(sid));
      cacheSet('series:' + sid, { detail: P.series });
    }
    catch (e) { P.series = P.series || null; }
  }
  const ep = P.series ? (P.series.episodes || []).find(x => x.id === eid) : null;
  P.epNum = ep ? ep.number : 1;
  $('#ptitle').textContent = P.series ? P.series.title : '正在播放';
  $('#pep').textContent = '第 ' + P.epNum + ' 集';
  $('#side-title').textContent = P.series ? P.series.title : '正在播放';
  renderSideDesc();
  syncFollowButton();
  renderSidePanel(true);
  if (ep) cacheSet('series:' + sid, { detail: P.series });

  const hist = (state.lib.history || []).find(h => h.series_id === sid);
  if (hist && hist.ep_id === eid && hist.pos > 3) P.resumeAt = hist.pos;

  // 已有缓存则直接播
  const cachedKey = eid + '_' + P.quality;
  try {
    const j = await api('/api/job?id=' + encodeURIComponent(cachedKey));
    if (j && j.state === 'ready') {
      P.jobKey = cachedKey;
      playSrc(cachedKey);
      return;
    }
  } catch (e) { /* 没有任务就新建 */ }

  startPrepare();
}

async function startPrepare() {
  showLoading(true, '正在取片…', 0.02);
  try {
    const job = await api('/api/play', {
      method: 'POST',
      body: JSON.stringify({ sid: P.sid, eid: P.eid, quality: P.quality }),
    });
    P.jobKey = job.id;
    pollJob();
  } catch (e) {
    showError('取片失败', e.message);
  }
}

function pollJob() {
  clearTimeout(P.poll);
  if (!P.open) return;
  P.poll = setTimeout(async () => {
    try {
      const j = await api('/api/job?id=' + encodeURIComponent(P.jobKey));
      if (!P.open) return;
      if (j.state === 'ready') {
        playSrc(P.jobKey);
        return;
      }
      if (j.state === 'error') {
        showError('这一集放不出来', j.message || '未知错误');
        return;
      }
      const label = j.state === 'resolving' ? '正在解析播放地址…' : j.state === 'decrypting' ? '正在解密画面…' : '正在下载第 ' + P.epNum + ' 集…';
      showLoading(true, label, j.progress || 0.02);
      pollJob();
    } catch (e) {
      showError('播放准备失败', e.message);
    }
  }, 420);
}

function currentSrcKey(video) {
  try {
    return new URL(video.currentSrc || video.src || location.href).searchParams.get('k') || '';
  } catch (e) {
    return '';
  }
}

// probeMedia 只探 2 个字节，用来区分「流拿不到（404/502）」和「流能拿到但解不了」。
// 这两种情况浏览器都报 code 4，但一个该重试取片，一个该装解码器，不能混。
async function probeMedia(key) {
  try {
    const r = await fetch('/media?k=' + encodeURIComponent(key), { headers: { Range: 'bytes=0-1' } });
    return r.ok;
  } catch (e) {
    return false;
  }
}

function resetVideo() {
  const video = $('#video');
  clearTimeout(P.watchdog);
  video.onerror = null;
  video.pause();
  video.removeAttribute('src');
  video.load();
  P.srcKey = '';
  document.documentElement.dataset.videoState = '';
}

function playSrc(key) {
  const video = $('#video');
  const onMeta = () => {
    video.removeEventListener('loadedmetadata', onMeta);
    document.documentElement.dataset.videoState = 'ready ' + video.videoWidth + 'x' + video.videoHeight + ' d=' + (video.duration || 0).toFixed(1);
    syncDmLayerBox();
    if (P.resumeAt > 0 && P.resumeAt < video.duration - 5) video.currentTime = P.resumeAt;
    // load() 会把 volume/muted 重置成元素默认值，这里按 P 里的状态重新盖住。
    applyVolume(P.volume, P.muted, false);
    // 换 src / load() 会把 playbackRate 重置回 defaultPlaybackRate，这里再钉一次，
    // 免得切集、切清晰度之后倍速悄悄掉回 1x。
    video.playbackRate = P.speed || 1;
    const p = video.play();
    if (p && p.catch) p.catch(() => { showLoading(false); });
    startSaving();
    renderSidePanel(true);
    loadDanmaku(true).then(() => prefetchDanmaku(3));
    showLoading(false);
    armWatchdog(video);
    // 上下滑切集：新一集画面就绪，胶片从反方向滑入
    if (P.reelPending) { const d = P.reelPending; reelSlideIn(d); }
  };
  video.addEventListener('loadedmetadata', onMeta);
  if (video.readyState >= 1 && currentSrcKey(video) === key && P.srcKey === key) { onMeta(); return; }
  // 切集时旧视频还留在 readyState>=1，必须先卸掉，否则只会改标题不换片。
  if (currentSrcKey(video) !== key || P.srcKey !== key) resetVideo();
  showLoading(false);
  P.srcKey = key;
  video.src = '/media?k=' + encodeURIComponent(key);
  video.onerror = async () => {
    clearTimeout(P.watchdog);
    const code = video.error && video.error.code;
    document.documentElement.dataset.videoState = 'error ' + code;
    if (code === 4) {
      // 服务端还没准备好这一集时 /media 回 404，浏览器给的是同一个 code 4。
      // 先确认流到底通不通：通不了就重新准备，别让用户去装解码器。
      const alive = await probeMedia(key);
      if (!alive) {
        if (P.open && P.srcKey === key && (P.mediaRetry = (P.mediaRetry || 0) + 1) <= 2) {
          P.srcKey = '';
          resetVideo();
          showLoading(true, '这一集还没准备好，正在重新取片…', 0.02);
          startPrepare();
          return;
        }
        showError('这一集暂时取不到',
          '服务端没能拿到这一集的视频流（可能是内容已下架或网络抖动）。可以换一集，或稍后重试。',
          [{ label: '重试', primary: true, onClick: () => { P.mediaRetry = 0; startPrepare(); } }]);
        return;
      }
      showError('系统缺少 HEVC 解码器',
        '红果用的是 H.265 编码，Windows 上靠系统的 HEVC 解码器来解。程序目录里带了离线安装包的话，点「自动安装」直接装（不用商店）；否则点「去商店安装」，装完回来点「已安装，重启」。',
        [
          ...(dec() && dec().can_install
            ? [{ label: '自动安装', primary: true, onClick: () => installDecoder() }] : []),
          { label: '去商店安装', primary: !(dec() && dec().can_install), onClick: () => openDecoderStore() },
          { label: '已安装，重启', onClick: () => restartApp() },
        ]);
    } else {
      showError('播放失败', '错误码 ' + (code || '未知') + '，可以试试切清晰度或重试。');
    }
  };
  scheduleHide();
}

function showLoading(on, text, progress, sub) {
  const el = $('#player-loading');
  el.classList.toggle('hidden', !on);
  if (!on) return;
  if (text) $('#loading-text').textContent = text;
  $('#loading-sub').textContent = sub || '首次播放要下载并解密，稍等几秒';
  const p = Math.max(0, Math.min(1, progress || 0));
  $('#ring-fg').style.strokeDashoffset = String(113 * (1 - p));
}

// 视频轨没解出来时 <video> 根本不报错：音频照走、videoWidth 一直是 0。
// 所以不靠 onerror，靠"元数据到了但尺寸是 0"来判断。
function armWatchdog(video) {
  clearTimeout(P.watchdog);
  P.watchdog = setTimeout(() => {
    if (!P.open || video.error) return;
    if (video.videoWidth === 0 && video.readyState >= 1) showNoPicture();
  }, 1600);
}

// 黑屏但有声：视频轨没解出来。绝大多数是系统缺 HEVC 解码器，
// 解码器在却仍然黑屏，就只剩显卡解码通路这一种可能了。
function showNoPicture() {
  document.documentElement.dataset.videoState = 'no-picture';
  const d = dec() || {};
  const installed = d.state === 'ok';
  if (installed) {
    showError('只有声音，没有画面',
      '声音能出来说明文件和网络都没问题，卡住的是 HEVC 视频轨。解码器是装着的，那就是显卡这条解码通路走不通——远程桌面、虚拟机、双显卡选错卡都会这样，换成本地窗口和非远程会话再试。',
      []);
    return;
  }
  const acts = [];
  if (d.can_install) acts.push({ label: '自动安装', primary: true, onClick: () => installDecoder() });
  if (d.can_repair) acts.push({ label: '修复注册', primary: !d.can_install, onClick: () => repairDecoder() });
  acts.push({ label: '去商店安装', primary: !d.can_install && !d.can_repair, onClick: () => openDecoderStore() });
  acts.push({ label: '已安装，重启', onClick: () => restartApp() });
  acts.push({ label: '浏览器打开商店', onClick: () => openDecoderStore(true) });
  showError('只有声音，没有画面',
    '声音能出来说明文件和网络都没问题，卡住的是 HEVC 视频轨——系统里缺 HEVC 解码器。程序目录里带离线包就点「自动安装」；扩展装着但状态不对（付费版装了仍没画面就是这种）就点「修复注册」。',
    acts);
}

function showError(title, text, actions) {
  showLoading(false);
  reelReset();
  P.reelBusy = false;
  $('#player-error').classList.remove('hidden');
  $('#playerr-title').textContent = title;
  $('#playerr-text').textContent = text || '';
  const list = actions || [];
  const box = $('#playerr-actions');
  box.innerHTML = list.map((a, i) =>
    `<button class="btn ${a.primary ? 'btn-primary' : 'btn-ghost'}" data-i="${i}">${esc(a.label)}</button>`).join('');
  box.classList.toggle('hidden', list.length === 0);
  list.forEach((a, i) => {
    const b = box.querySelector('[data-i="' + i + '"]');
    if (b) b.onclick = a.onClick;
  });
  // 有明确下一步时就不放"重试"了，那个按钮在这儿纯属摆设
  $('#playerr-retry').classList.toggle('hidden', list.length > 0);
  $('#playerr-retry').onclick = () => {
    $('#player-error').classList.add('hidden');
    startPrepare();
  };
}

function closePlayer(silent) {
  const el = $('#player');
  P.from = '';
  if (el.classList.contains('hidden')) { P.open = false; return; }
  const video = $('#video');
  if (P.sid && P.eid && video.duration) saveProgress(true);
  clearTimeout(P.poll);
  clearInterval(P.saveTimer);
  video.pause();
  video.removeAttribute('src');
  video.load();
  el.classList.add('hidden');
  el.setAttribute('aria-hidden', 'true');
  $('#danmaku-layer').innerHTML = '';
  reelReset();
  P.reelBusy = false;
  reelShowTip(null);
  P.srcKey = '';
  document.body.classList.remove('player-mode');
  toggleFsEps(false);
  if (document.body.classList.contains('fullscreen')) toggleFull(false);
  P.open = false;
  $('#player-error').classList.add('hidden');
  if (!silent) loadLibrary();
}

// 播放器的「返回 / Esc 退出」。
// 播放器是盖在详情页上的浮层，点开它并不会压一条历史记录——
// 所以不能直接 history.back()：那会越过详情页，跳回更上面一层（首页 / 搜索页），
// 看起来就是"上一级路由回不去"。底下本来就是这部剧的详情页时，关掉浮层就够了。
function playerBack() {
  const sid = P.sid;
  const from = P.from;
  closePlayer();
  // 从追剧 / 观看记录直接拉起的：底下的列表页还在，关掉浮层就回到原处，
  // 不必绕去详情页（那条路由本来也没压进历史）。
  if (from) return;
  if (sid && location.hash === '#/series/' + sid) return;
  if (sid) return nav('/series/' + sid, { replace: true });
  goBack('/home');
}

function nextEp(delta) {
  if (!P.series) return;
  const eps = (P.series.episodes || []).filter(e => e.playable !== false);
  const idx = eps.findIndex(e => e.id === P.eid);
  const target = eps[idx + delta];
  if (!target) { toast(delta > 0 ? '已经是最后一集了' : '已经是第一集'); return; }
  P.eid = target.id;
  P.epNum = target.number;
  P.resumeAt = 0;
  $('#pep').textContent = '第 ' + target.number + ' 集';
  resetVideo();
  clearDanmaku();
  $('#player-error').classList.add('hidden');
  showLoading(true, '正在取片…', 0.02);
  startPrepare();
  renderSidePanel(true);
}

/* ---------------- 上下滑切集（轮播） ----------------
   视频 + 弹幕是一整块「胶片」(#ep-reel)：上下滑/滚轮时整块垂直滑出，
   新一集就绪后从反方向滑入，类似轮播图翻页。 */

function epNeighbor(delta) {
  if (!P.series) return null;
  const eps = (P.series.episodes || []).filter(e => e.playable !== false);
  const idx = eps.findIndex(e => e.id === P.eid);
  return eps[idx + delta] || null;
}

function reelSet(transform, opacity, animate) {
  const reel = $('#ep-reel');
  if (!reel) return;
  reel.classList.toggle('anim', !!animate);
  reel.style.transform = transform;
  reel.style.opacity = opacity;
}

function reelReset() {
  clearTimeout(P.reelFail);
  P.reelPending = 0;
  reelSet('', 1, false);
}

function reelShowTip(html, sticky) {
  const tip = $('#ep-swipe-tip');
  if (!tip) return;
  if (!html) { tip.classList.remove('show'); return; }
  tip.innerHTML = html;
  tip.classList.add('show');
  clearTimeout(P.tipTimer);
  if (!sticky) P.tipTimer = setTimeout(() => tip.classList.remove('show'), 1100);
}

function tipHTML(prefix, num) {
  return prefix + '<span class="ep-num"> 第 ' + num + ' 集</span>';
}

/* 滚轮/键盘触发：胶片滑出 → 切集 → 新一集就绪后反向滑入 */
function swipeSwitch(delta) {
  if (!P.open || P.reelBusy) return;
  const target = epNeighbor(delta);
  if (!target) {
    // 到头了：胶片朝那个方向轻轻顶一下再弹回来
    reelShowTip(delta > 0 ? '已经是最后一集了' : '已经是第一集');
    reelSet('translateY(' + (delta > 0 ? -16 : 16) + 'px)', 1, true);
    setTimeout(() => reelSet('translateY(0)', 1, true), 170);
    return;
  }
  P.reelBusy = true;
  P.reelPending = delta;
  reelShowTip(tipHTML(delta > 0 ? '下一集 ·' : '上一集 ·', target.number));
  reelSet('translateY(' + (delta > 0 ? -46 : 46) + '%)', 0, true);
  setTimeout(() => {
    nextEp(delta);
    // 万一新集迟迟加载不出来，8 秒后强制把胶片放回原位
    clearTimeout(P.reelFail);
    P.reelFail = setTimeout(() => { reelReset(); P.reelBusy = false; }, 9000);
  }, 320);
}

/* 新一集 loadedmetadata 时调用：从反方向滑入 */
function reelSlideIn(delta) {
  clearTimeout(P.reelFail);
  reelSet('translateY(' + (delta > 0 ? 46 : -46) + '%)', 0, false);
  requestAnimationFrame(() => requestAnimationFrame(() => {
    reelSet('translateY(0)', 1, true);
    P.reelBusy = false;
    P.reelPending = 0;
  }));
}

/* 鼠标/触摸按住拖动：跟手预览，松手过阈值就翻页 */
function bindReelDrag(stage) {
  const reel = $('#ep-reel');
  let drag = null;
  stage.addEventListener('pointerdown', e => {
    if (!P.open || P.reelBusy) return;
    if (e.target.closest('.player-bar,.player-top,.fs-eps,.player-loading,.player-error')) return;
    if (e.pointerType === 'mouse' && e.button !== 0) return;
    drag = { id: e.pointerId, y: e.clientY, dy: 0, moved: false };
  });
  stage.addEventListener('pointermove', e => {
    if (!drag || e.pointerId !== drag.id) return;
    drag.dy = e.clientY - drag.y;
    if (!drag.moved && Math.abs(drag.dy) > 12) drag.moved = true;
    if (!drag.moved || P.reelBusy) return;
    reelSet('translateY(' + (drag.dy * 0.42) + 'px)', 1, false);
    const dir = drag.dy < 0 ? 1 : -1;
    const target = epNeighbor(dir);
    reelShowTip(target ? tipHTML(dir > 0 ? '松手看下一集 ·' : '松手看上一集 ·', target.number)
      : (dir > 0 ? '已经是最后一集了' : '已经是第一集'), true);
  });
  const finish = e => {
    if (!drag || (e.pointerId !== undefined && e.pointerId !== drag.id)) return;
    const dy = drag.dy;
    if (drag.moved && Math.abs(dy) > 80 && !P.reelBusy) {
      const dir = dy < 0 ? 1 : -1;
      reelSet('translateY(0)', 1, true);
      swipeSwitch(dir);
    } else if (drag.moved) {
      reelSet('translateY(0)', 1, true);
      reelShowTip(null);
    }
    // 不清 drag：随后的 click 事件还要靠 drag.moved 区分“拖动”和“点击暂停”
  };
  stage.addEventListener('pointerup', finish);
  stage.addEventListener('pointercancel', finish);
  // 拖动过的松手不算点击：别把暂停/播放切了
  stage.addEventListener('click', e => {
    if (drag && drag.moved) { e.stopPropagation(); e.preventDefault(); }
    drag = null;
  }, true);
}

function compact(n) {
  n = Number(n) || 0;
  if (n >= 10000) return (n / 10000).toFixed(n >= 100000 ? 0 : 1).replace(/\.0$/, '') + '万';
  return String(n);
}

function renderSideDesc() {
  const box = $('#side-desc');
  if (!box) return;
  const s = P.series || {};
  const desc = (s.desc || '').trim();

  // 封面
  const img = $('#side-cover-img');
  const fb = $('#side-cover-fallback');
  if (fb) fb.textContent = (s.title || '果').slice(0, 1);
  if (img) {
    img.onerror = () => { img.style.display = 'none'; };
    if (s.cover) { img.style.display = ''; img.src = s.cover; }
    else img.style.display = 'none';
  }

  // 标签放在海报卡片里（不是展开区）
  const eps = (s.episodes || []).length || s.eps || 0;
  const pills = [];
  if (s.heat_text) pills.push(`<span class="pill hot">${esc(s.heat_text)}</span>`);
  if (eps) pills.push(`<span class="pill">全 ${eps} 集</span>`);
  if (s.kind) pills.push(`<span class="pill">${esc(s.kind)}</span>`);
  if (s.status === 'finished') pills.push('<span class="pill">已完结</span>');
  else if (s.status && s.status !== 'unknown') pills.push('<span class="pill">更新中</span>');
  if (s.pay_type === 'free') pills.push('<span class="pill free">免费</span>');
  $('#side-tags').innerHTML = pills.join('');

  // 简介默认 3 行截断，展开后显示全文（全文就是同一段，不重复渲染）
  $('#side-desc-text').textContent = desc || '这部剧还没写简介，先看两集感受一下。';
  const toggle = $('#side-detail-toggle');
  const hasMore = desc.length > 60;
  toggle.style.display = hasMore ? '' : 'none';
  toggle.textContent = '展开详细 ▾';
  box.classList.remove('open');
  toggle.onclick = () => {
    const open = box.classList.toggle('open');
    toggle.textContent = open ? '收起 ▴' : '展开详细 ▾';
  };
}

function playEpisode(eid, num) {
  if (!eid) return;
  P.eid = eid;
  P.epNum = Number(num) || P.epNum;
  P.resumeAt = 0;
  $('#pep').textContent = '第 ' + P.epNum + ' 集';
  resetVideo();
  clearDanmaku();
  $('#player-error').classList.add('hidden');
  showLoading(true, '正在取片…', 0.02);
  startPrepare();
  renderSidePanel(true);
  renderFsEps();
}

function renderSidePanel(followCurrent) {
  if (!P.series) return;
  const eps = P.series.episodes || [];
  const cur = eps.find(x => x.id === P.eid);
  if (followCurrent && cur) P.epGroup = Math.floor(Math.max(0, cur.number - 1) / 30);
  const totalGroups = Math.ceil(eps.length / 30);
  $('#ep-groups').innerHTML = Array.from({ length: totalGroups }, (_, i) =>
    `<button data-g="${i}" class="${i === P.epGroup ? 'on' : ''}">${i * 30 + 1}-${Math.min((i + 1) * 30, eps.length)}</button>`).join('');
  $$('#ep-groups button').forEach(b => b.onclick = () => { P.epGroup = Number(b.dataset.g) || 0; renderSidePanel(); });

  const page = eps.slice(P.epGroup * 30, P.epGroup * 30 + 30);
  $('#ep-list').innerHTML = page.map(e =>
    `<button class="epchip ${e.id === P.eid ? 'cur' : ''} ${e.playable === false ? 'disabled' : ''}" data-ep="${esc(e.id)}" data-num="${e.number}">${e.number}</button>`).join('');
  $$('.epchip', $('#ep-list')).forEach(b => b.onclick = () => {
    if (b.classList.contains('disabled')) return toast('这一集暂时看不了');
    playEpisode(b.dataset.ep, b.dataset.num);
  });
  if (cur) {
    const c = P.comments;
    // 评论看的是整部剧的剧评时，标签上的数字跟列表保持一致，
    // 不要被当前这一集的分集评论数盖回去。
    const n = c && c.kind === 'series' ? (c.total || 0) : (cur.comment_count || 0);
    $('#tab-comment-count').textContent = compact(n);
  }
  syncFollowButton();
}

/* 全屏时的选集浮层：右侧面板在全屏下是隐藏的，这里单独给一块能滑动的选集板 */
function renderFsEps() {
  const box = $('#fs-eps');
  if (!box || !P.series) return;
  const eps = P.series.episodes || [];
  if (typeof P.fsGroup !== 'number' || P.fsGroup < 0) P.fsGroup = 0;
  const totalGroups = Math.max(1, Math.ceil(eps.length / 30));
  P.fsGroup = Math.min(P.fsGroup, totalGroups - 1);
  $('#fs-eps-count').textContent = ' · 共 ' + eps.length + ' 集';
  $('#fs-eps-groups').innerHTML = Array.from({ length: totalGroups }, (_, i) =>
    `<button data-g="${i}" class="${i === P.fsGroup ? 'on' : ''}">${i * 30 + 1}-${Math.min((i + 1) * 30, eps.length)}</button>`).join('');
  $$('#fs-eps-groups button').forEach(b => b.onclick = () => {
    P.fsGroup = Number(b.dataset.g) || 0;
    renderFsEps();
  });
  const page = eps.slice(P.fsGroup * 30, P.fsGroup * 30 + 30);
  $('#fs-eps-list').innerHTML = page.map(e =>
    `<button class="epchip ${e.id === P.eid ? 'cur' : ''} ${e.playable === false ? 'disabled' : ''}" data-ep="${esc(e.id)}" data-num="${e.number}">${e.number}</button>`).join('');
  $$('.epchip', $('#fs-eps-list')).forEach(b => b.onclick = () => {
    if (b.classList.contains('disabled')) return toast('这一集暂时看不了');
    playEpisode(b.dataset.ep, b.dataset.num);
  });
}

function toggleFsEps(force) {
  const box = $('#fs-eps');
  if (!box) return;
  const on = typeof force === 'boolean' ? force : box.classList.contains('hidden');
  box.classList.toggle('hidden', !on);
  if (on) {
    const cur = ((P.series && P.series.episodes) || []).find(x => x.id === P.eid);
    P.fsGroup = cur ? Math.floor(Math.max(0, cur.number - 1) / 30) : 0;
    renderFsEps();
    const curEl = $('#fs-eps-list .epchip.cur');
    if (curEl && curEl.scrollIntoView) curEl.scrollIntoView({ block: 'center' });
  }
  syncEpBtn();
}

function switchSideTab(tab) {
  P.sideTab = tab;
  $$('.side-tab').forEach(b => b.classList.toggle('on', b.dataset.tab === tab));
  ['episodes', 'comments', 'danmaku'].forEach(t => $('#pane-' + t).classList.toggle('hidden', t !== tab));
  $('#player').classList.remove('side-collapsed');
  if (tab === 'episodes') renderSidePanel();
  if (tab === 'comments' && !P.comments) loadComments(true);
  if (tab === 'danmaku') { renderDanmakuList(); if (!P.danmaku.length && !P.dmLoading) loadDanmaku(true); }
  syncEpBtn();
}

// 右侧面板是否收起来了。
function sideCollapsed() {
  return $('#player').classList.contains('side-collapsed');
}

// 控制栏「选集」按钮的亮灯：全屏看浮层开没开，非全屏看面板是否展开在选集页。
function syncEpBtn() {
  const b = $('#btn-listeplist');
  if (!b) return;
  const fs = document.body.classList.contains('fullscreen');
  const on = fs
    ? !$('#fs-eps').classList.contains('hidden')
    : (!sideCollapsed() && P.sideTab === 'episodes');
  b.classList.toggle('on', on);
}

// 「选集」是开关而不是单向打开：面板已经开在选集页时，再点一次就收起来。
function toggleSideTab(tab) {
  if (!sideCollapsed() && P.sideTab === tab) {
    $('#player').classList.add('side-collapsed');
    syncEpBtn();
    return;
  }
  switchSideTab(tab);
}

function syncFollowButton() {
  const b = $('#side-follow');
  if (!b) return;
  const on = !!P.sid && (state.lib.follows || []).some(f => f.series_id === P.sid);
  b.classList.toggle('on', on);
  b.textContent = on ? '♥ 已追' : '♡ 追剧';
}

async function toggleFollow() {
  if (!P.sid || !P.series) return;
  const on = (state.lib.follows || []).some(f => f.series_id === P.sid);
  if (on) {
    state.lib.follows = await api('/api/unfollow', { method: 'POST', body: JSON.stringify({ id: P.sid }) });
    toast('已取消追剧');
  } else {
    state.lib.follows = await api('/api/follow', {
      method: 'POST',
      body: JSON.stringify({ series_id: P.sid, title: P.series.title, cover: P.series.cover, eps: P.series.eps || (P.series.episodes || []).length, last_ep: P.epNum }),
    });
    toast('已加入追剧');
  }
  syncFollowButton();
}

async function loadComments(reset) {
  if (!P.sid || !P.eid || P.commentsLoading) return;
  if (reset) { P.comments = null; $('#comment-list').innerHTML = ''; }
  P.commentsLoading = true;
  $('#comment-more').classList.add('hidden');
  try {
    const cursor = reset ? '' : (P.comments && P.comments.cursor) || '';
    const kind = reset ? 'series' : ((P.comments && P.comments.kind) || 'series');
    const q = `/api/comments?sid=${encodeURIComponent(P.sid)}&eid=${encodeURIComponent(P.eid)}&kind=${kind}&cursor=${encodeURIComponent(cursor)}`;
    const page = await api(q);
    if (!P.comments || reset) P.comments = { items: [], total: 0, cursor: '', has_more: false, kind };
    P.comments.items.push(...(page.items || []));
    P.comments.cursor = page.cursor || '';
    P.comments.has_more = !!page.has_more;
    P.comments.total = page.total || P.comments.total;
    P.comments.kind = page.kind || kind;
    renderComments();
    $('#tab-comment-count').textContent = compact(P.comments.total || 0);
  } catch (e) {
    if (reset) $('#comment-list').innerHTML = `<div class="side-empty">评论暂时加载不出来<br>${esc(e.message || '')}</div>`;
  } finally {
    P.commentsLoading = false;
  }
}

function renderComments() {
  const box = $('#comment-list');
  const items = P.comments ? P.comments.items : [];
  if (!items.length) {
    box.innerHTML = '<div class="side-empty">还没有评论，来抢个沙发～</div>';
  } else {
    box.innerHTML = items.map(c => {
      const who = c.user || '游客';
      const imgs = (c.images || []).map(u => `<img class="comment-img" src="${esc(u)}" alt="表情" onerror="this.style.display='none'">`).join('');
      const badge = [
        c.vip ? '<b class="comment-badge vip">VIP</b>' : '',
        c.author ? '<b class="comment-badge author">作者</b>' : '',
        c.official ? '<b class="comment-badge cert">认证</b>' : '',
      ].join('');
      const rate = c.score ? `<div class="comment-rate"><b>${c.score}</b> 分${c.score_note ? `<span>${esc(c.score_note)}</span>` : ''}</div>` : '';
      const acts = [`♡ ${compact(c.likes || 0)}`];
      if (c.replies) acts.push(`回复 ${compact(c.replies)}`);
      if (c.views) acts.push(`浏览 ${compact(c.views)}`);
      return `<div class="comment-item">
        <div class="who">${avatarHTML(c)}<span class="name">${esc(who)}</span>${badge}<span class="when">${esc(c.time || '')}</span></div>
        ${rate}
        ${c.text || imgs ? `<div class="txt">${c.text ? richText(c.text) : ''}${imgs ? `<div class="comment-imgs">${imgs}</div>` : ''}</div>` : ''}
        <div class="acts">${acts.join(' · ')}</div>
      </div>`;
    }).join('');
  }
  $('#comment-more').classList.toggle('hidden', !(P.comments && P.comments.has_more));
}

async function loadDanmaku(reset) {
  if (!P.sid || !P.eid || P.dmLoading) return;
  P.dmLoading = true;
  $('#danmaku-more').classList.add('hidden');
  try {
    let q = `/api/danmaku?sid=${encodeURIComponent(P.sid)}&eid=${encodeURIComponent(P.eid)}`;
    if (reset) {
      P.danmaku = [];
      P.dmCursor = '';
      P.dmSeen = new Set();
      P.dmShown = new Set();
      P.dmLastTime = 0;
      P.dmNextStart = 0;
      // 从当前位置往回 3 秒起，刚拖到的这一段弹幕也能出来。
      q += '&start=' + Math.max(0, Math.floor((($('#video').currentTime || 0) - 3) * 1000));
    } else if (P.dmCursor) {
      q += '&cursor=' + encodeURIComponent(P.dmCursor);
    } else if (P.dmNextStart) {
      // 游标断了但还有下一段：接着上一段的结束时间往下要。
      q += '&start=' + P.dmNextStart;
    } else {
      q += '&start=' + Math.floor(($('#video').currentTime || 0) * 1000);
    }
    const page = await api(q);
    const fresh = [];
    for (const d of page.items || []) {
      const id = d.id || (d.text + '@' + (d.offset_ms || 0));
      if (P.dmSeen.has(id)) continue;
      P.dmSeen.add(id);
      fresh.push(d);
    }
    P.danmaku.push(...fresh);
    P.danmaku.sort((a, b) => (a.offset_ms || 0) - (b.offset_ms || 0));
    P.danmakuTotal = page.total || P.danmakuTotal;
    const end = page.end_ms || 0;
    const stuck = !fresh.length && end > 0 && end <= P.dmNextStart;
    P.dmCursor = page.cursor || '';
    P.dmNextStart = end || P.dmNextStart;
    P.dmHasMore = !!page.has_more && !stuck;
    $('#tab-danmaku-count').textContent = compact(P.danmakuTotal);
    renderDanmakuList();
  } catch (e) {
    if (!P.danmaku.length) $('#danmaku-list').innerHTML = `<div class="side-empty">弹幕暂时加载不出来<br>${esc(e.message || '')}</div>`;
  } finally {
    P.dmLoading = false;
    $('#danmaku-more').classList.toggle('hidden', !P.dmHasMore);
  }
}

// 弹幕一次只回一页，开播时顺手多备几页：不然画面上的弹幕永远只有零星几条，
// 密度设置也就看不出效果。
async function prefetchDanmaku(pages) {
  for (let i = 0; i < (pages || 3); i++) {
    if (!P.open || !P.dmHasMore) return;
    await loadDanmaku(false);
  }
}

function renderDanmakuList() {
  const box = $('#danmaku-list');
  if (!P.danmaku.length) { box.innerHTML = '<div class="side-empty">这一集还没有弹幕</div>'; return; }
  box.innerHTML = P.danmaku.map(d =>
    `<div class="danmaku-item" data-at="${d.offset_ms || 0}"><span class="dm-avatar">${AV_FACES[hashStr(d.id || d.text || '') % AV_FACES.length]}</span><span class="at">${fmtTime((d.offset_ms || 0) / 1000)}</span><span class="dt">${richText(d.text)}</span></div>`).join('');
  $$('.danmaku-item', box).forEach(el => el.onclick = () => {
    const v = $('#video');
    if (v.duration) { v.currentTime = Number(el.dataset.at) / 1000; v.play(); }
  });
}

function clearDanmaku() {
  $('#danmaku-layer').innerHTML = '';
  P.dmShown = new Set();
  P.dmTrackAt = new Array(DM_TRACKS.length).fill(0);
  P.dmLastTime = 0;
}

// 选一条纵向轨道：在权重不为 0 的轨道里挑「最久没被占用」的那条，
// 权重大的更容易被选中。这样既不会几条弹幕挤在同一行，也会随密度档位往上下两端收。
function pickDmTrack(now) {
  let tracks = DM_TRACKS;
  let weights;
  if (P.dmArea === 'top') {
    tracks = DM_TRACKS.slice(0, 4); weights = [1.7, 1.4, 1.1, .8];
  } else if (P.dmArea === 'bottom') {
    tracks = DM_TRACKS.slice(4); weights = [.8, 1.1, 1.4, 1.7];
  } else if (P.dmArea === 'full') {
    weights = DM_TRACK_WEIGHTS[0];
  } else {
    weights = DM_TRACK_WEIGHTS[Math.min(P.dmLevel, DM_TRACK_WEIGHTS.length - 1)];
  }
  const at = P.dmTrackAt || (P.dmTrackAt = new Array(DM_TRACKS.length).fill(0));
  const t = now || 0;
  let best = -1;
  let bestScore = -1;
  for (let i = 0; i < tracks.length; i++) {
    const w = weights[i];
    if (w <= 0) continue;
    const idx = DM_TRACKS.indexOf(tracks[i]);
    // 加一点抖动，第一次全空时也不会永远挑同一行
    const score = ((t - (at[idx] || 0)) + Math.random() * 1200) * w;
    if (score > bestScore) { bestScore = score; best = idx; }
  }
  if (best < 0) best = 0;
  at[best] = t;
  return DM_TRACKS[best];
}

// 弹幕层横向铺满整个播放区、纵向只覆盖视频画面：
// 竖屏剧左右会留大片黑边，弹幕挤在窄条里既容易被裁掉也看不全，放到黑边上正好；
// 而上下黑边（横屏剧的 letterbox）保持干净，弹幕不会压到画面以外。
function syncDmLayerBox() {
  const stage = $('#player-stage');
  const video = $('#video');
  const layer = $('#danmaku-layer');
  if (!stage || !video || !layer) return;
  const cw = stage.clientWidth;
  const ch = stage.clientHeight;
  layer.style.right = 'auto';
  layer.style.bottom = 'auto';
  if (!video.videoWidth || !video.videoHeight || !cw || !ch) {
    layer.style.left = '0';
    layer.style.top = '0';
    layer.style.width = '100%';
    layer.style.height = '100%';
    return;
  }
  const scale = Math.min(cw / video.videoWidth, ch / video.videoHeight);
  const h = Math.round(video.videoHeight * scale);
  layer.style.left = '0';
  layer.style.width = cw + 'px';
  layer.style.top = Math.round((ch - h) / 2) + 'px';
  layer.style.height = h + 'px';
}

function emitDanmaku(t) {
  if (!P.dmOn || !P.danmaku.length) return;
  const layer = $('#danmaku-layer');
  if (!layer) return;
  const ms = t * 1000;
  const level = Math.min(Math.max(P.dmLevel | 0, 0), DM_LEVELS.length - 1);
  // 按弹幕自身 hash 做稳定抽样：同一集里同一条永远同命运，切档位不会忽有忽无。
  const bar = DM_LEVELS[level].ratio * 1000;
  const cls = 'dm s' + Math.min(Math.max(P.dmSize | 0, 0), 2);
  for (const d of P.danmaku) {
    const off = d.offset_ms || 0;
    if (off < ms - 1200 || off > ms + 1500) continue;
    const id = d.id || (d.text + '@' + off);
    if (P.dmShown.has(id)) continue;
    P.dmShown.add(id);
    if (bar < 1000 && hashStr(id) % 1000 >= bar) continue;
    const el = document.createElement('div');
    el.className = cls;
    el.innerHTML = richText(d.text);
    el.style.top = pickDmTrack(off) + '%';
    el.style.animationDuration = (7 + Math.random() * 3).toFixed(1) + 's';
    layer.appendChild(el);
    // 飞行距离按弹幕层实际宽度算，弹幕正好从右边缘飞到左边缘（竖屏剧也不会在窄条里被截断）
    el.style.setProperty('--dm-travel', (layer.clientWidth + el.offsetWidth + 40) + 'px');
    el.addEventListener('animationend', () => el.remove());
  }
  if (P.dmShown.size > 400) P.dmShown = new Set();
  if (P.dmHasMore && !P.dmLoading && P.danmaku.length) {
    const last = P.danmaku[P.danmaku.length - 1].offset_ms || 0;
    if (ms > last - 6000) loadDanmaku(false);
  }
}

function dmSettings() {
  const st = state.lib.settings || {};
  const num = (v, lo, hi, dw) => {
    const n = Number(v);
    return Number.isFinite(n) ? Math.min(Math.max(Math.round(n), lo), hi) : dw;
  };
  return {
    on: st.danmaku !== false,
    level: num(st.dm_level, 0, 4, 0),
    area: DM_AREA_NAME[st.dm_area] ? st.dm_area : 'auto',
    size: num(st.dm_size, 0, 2, 1),
  };
}

function syncDmUI() {
  const btn = $('#btn-danmaku');
  if (btn) btn.classList.toggle('off', !P.dmOn);
  const sw = $('#dmp-on');
  if (sw) sw.setAttribute('aria-checked', P.dmOn ? 'true' : 'false');
  const panel = $('#dm-panel');
  if (panel) panel.classList.toggle('dim', !P.dmOn);
  const range = $('#dmp-level');
  if (range) {
    range.value = String(P.dmLevel);
    range.style.setProperty('--fill', (P.dmLevel / (DM_LEVELS.length - 1) * 100) + '%');
  }
  const ln = $('#dmp-level-name');
  if (ln) ln.textContent = DM_LEVELS[P.dmLevel].name;
  const note = $('#dmp-level-note');
  if (note) note.textContent = DM_LEVELS[P.dmLevel].note;
  const an = $('#dmp-area-name');
  if (an) an.textContent = DM_AREA_NAME[P.dmArea] || '智能';
  $$('#dmp-area button').forEach(b => b.classList.toggle('on', b.dataset.v === P.dmArea));
  $$('#dmp-size button').forEach(b => b.classList.toggle('on', Number(b.dataset.v) === P.dmSize));
}

function saveDmSettings() {
  const st = state.lib.settings || {};
  api('/api/settings', {
    method: 'POST',
    body: JSON.stringify({ ...st, danmaku: P.dmOn, dm_level: P.dmLevel, dm_area: P.dmArea, dm_size: P.dmSize }),
  }).then(s => state.lib.settings = s).catch(() => {});
}

function setDmOn(on) {
  P.dmOn = !!on;
  if (!P.dmOn) clearDanmaku();
  else { P.dmShown = new Set(); P.dmLastTime = 0; }
  syncDmUI();
  saveDmSettings();
}

function toggleDmPanel(force) {
  const panel = $('#dm-panel');
  if (!panel) return;
  const show = typeof force === 'boolean' ? force : panel.classList.contains('hidden');
  panel.classList.toggle('hidden', !show);
  $('#btn-dm-set').classList.toggle('on', show);
  if (show) {
    // 几个浮层互斥：打开弹幕面板时才收起清晰度/倍速菜单，关闭时不能动它们
    $('#quality-menu').classList.add('hidden');
    $('#speed-menu').classList.add('hidden');
    syncDmUI();
    scheduleHide();
  }
}

function saveProgress(force) {
  const video = $('#video');
  if (!P.sid || !P.eid || !video.duration) return;
  const payload = {
    series_id: P.sid,
    title: P.series ? P.series.title : '',
    cover: P.series ? P.series.cover : '',
    ep_id: P.eid,
    ep_num: P.epNum,
    pos: video.currentTime,
    dur: video.duration,
  };
  const body = JSON.stringify(payload);
  if (force && navigator.sendBeacon) { navigator.sendBeacon('/api/progress', body); return; }
  fetch('/api/progress', { method: 'POST', body }).catch(() => {});
  // 本地同步一份，返回详情页时能立刻看到进度
  const h = state.lib.history || [];
  const i = h.findIndex(x => x.series_id === P.sid);
  const rec = { ...payload };
  if (i >= 0) h[i] = rec; else h.unshift(rec);
  state.lib.history = h;
}

function startSaving() {
  clearInterval(P.saveTimer);
  P.saveTimer = setInterval(() => {
    if (!P.open) return;
    const video = $('#video');
    if (!video.paused && video.duration) saveProgress(false);
  }, 5000);
}

function scheduleHide() {
  const shell = $('#player');
  clearTimeout(P.hideTimer);
  shell.classList.remove('hide-ui');
  P.hideTimer = setTimeout(() => {
    const video = $('#video');
    const epsOpen = $('#fs-eps') && !$('#fs-eps').classList.contains('hidden');
    const dmOpen = $('#dm-panel') && !$('#dm-panel').classList.contains('hidden');
    const pbar = $('#pbar');
    const scrubbing = pbar && pbar.classList.contains('scrubbing');
    if (video && !video.paused && !epsOpen && !dmOpen && !scrubbing) shell.classList.add('hide-ui');
  }, 2600);
}

/* 播放器交互 */
function bindPlayer() {
  const video = $('#video');
  const btnPlay = $('#btn-play');
  const icoPlay = $('#ico-play');
  const icoPause = $('#ico-pause');

  const syncPlayIcon = () => {
    const paused = video.paused;
    icoPlay.classList.toggle('hidden', !paused);
    icoPause.classList.toggle('hidden', paused);
  };

  btnPlay.onclick = () => { video.paused ? video.play() : video.pause(); syncPlayIcon(); };
  video.addEventListener('play', syncPlayIcon);
  video.addEventListener('pause', syncPlayIcon);

  video.onclick = () => { video.paused ? video.play() : video.pause(); syncPlayIcon(); };
  video.ondblclick = () => toggleFull();

  // 拖到没加载过的时间段时重新取一次弹幕，不然那一段一条都没有。
  let seekDmTimer = 0;
  video.addEventListener('seeked', () => {
    clearTimeout(seekDmTimer);
    seekDmTimer = setTimeout(() => {
      if (!P.open || !P.danmaku.length) return;
      const t = video.currentTime * 1000;
      const first = P.danmaku[0].offset_ms || 0;
      const last = P.danmaku[P.danmaku.length - 1].offset_ms || 0;
      if (t >= first - 8000 && t <= last + 8000) return;
      P.dmShown = new Set();
      $('#danmaku-layer').innerHTML = '';
      loadDanmaku(true).then(() => prefetchDanmaku(2));
    }, 600);
  });

  $('#btn-back').onclick = playerBack;
  $('#btn-full').onclick = toggleFull;

  $('#btn-listeplist').onclick = () => {
    // 全屏时右侧面板是隐藏的，选集改走浮层；非全屏用右侧面板，两者都是开关。
    if (document.body.classList.contains('fullscreen')) toggleFsEps();
    else toggleSideTab('episodes');
  };
  $('#fs-eps-close').onclick = () => toggleFsEps(false);
  $('#side-close').onclick = () => { $('#player').classList.add('side-collapsed'); syncEpBtn(); };
  $$('.side-tab').forEach(b => b.onclick = () => toggleSideTab(b.dataset.tab));
  $('#side-follow').onclick = toggleFollow;
  $('#comment-more').onclick = () => loadComments(false);
  $('#danmaku-more').onclick = () => loadDanmaku(false);

  // 弹幕开关与设置（原来在右侧弹幕面板里，挪到控制栏）
  $('#btn-danmaku').onclick = () => setDmOn(!P.dmOn);
  $('#btn-dm-set').onclick = e => { e.stopPropagation(); toggleDmPanel(); };
  $('#dmp-on').onclick = () => setDmOn(!P.dmOn);
  const dmpLevel = $('#dmp-level');
  dmpLevel.oninput = () => {
    P.dmLevel = Math.min(Math.max(Number(dmpLevel.value) | 0, 0), DM_LEVELS.length - 1);
    syncDmUI();
  };
  dmpLevel.onchange = () => saveDmSettings();
  $$('#dmp-area button').forEach(b => b.onclick = () => { P.dmArea = b.dataset.v; syncDmUI(); saveDmSettings(); });
  $$('#dmp-size button').forEach(b => b.onclick = () => { P.dmSize = Number(b.dataset.v) | 0; syncDmUI(); saveDmSettings(); });

  const qmenu = $('#quality-menu');
  qmenu.innerHTML = QUALITIES.map(q => `<button data-q="${q}">${QUALITY_LABEL[q]}</button>`).join('');
  const smenu = $('#speed-menu');
  smenu.innerHTML = SPEEDS.map(s => `<button data-s="${s}">${speedLabel(s)}</button>`).join('');
  const toggleQualityMenu = () => {
    const show = qmenu.classList.contains('hidden');
    $$('button', qmenu).forEach(b => b.classList.toggle('on', b.dataset.q === P.quality));
    qmenu.classList.toggle('hidden', !show);
    if (show) { toggleDmPanel(false); smenu.classList.add('hidden'); $('#vol-panel').classList.add('hidden'); }
  };
  $('#btn-quality-menu').onclick = toggleQualityMenu;
  $$('button', qmenu).forEach(b => b.onclick = () => {
    const q = b.dataset.q;
    qmenu.classList.add('hidden');
    if (q === P.quality) return;
    P.quality = q;
    $('#btn-quality-menu').textContent = QUALITY_LABEL[P.quality];
    const st = state.lib.settings || {};
    api('/api/settings', { method: 'POST', body: JSON.stringify({ ...st, quality: P.quality }) }).then(s => state.lib.settings = s);
    showLoading(true, '正在取片…', 0.02);
    startPrepare();
 });

  const toggleSpeedMenu = () => {
    const show = smenu.classList.contains('hidden');
    $$('button', smenu).forEach(b => b.classList.toggle('on', Number(b.dataset.s) === P.speed));
    smenu.classList.toggle('hidden', !show);
    if (show) { toggleDmPanel(false); qmenu.classList.add('hidden'); $('#vol-panel').classList.add('hidden'); }
  };
  $('#btn-speed-menu').onclick = toggleSpeedMenu;
  $$('button', smenu).forEach(b => b.onclick = () => {
    smenu.classList.add('hidden');
    applySpeed(Number(b.dataset.s), true);
  });

  /* 音量：鼠标停上去浮出滑杆，点喇叭静音/恢复，滚轮直接在按钮上调 */
  const volPicker = $('#vol-picker');
  const volPanel = $('#vol-panel');
  const volRange = $('#vol-range');
  let volHideTimer = 0;
  const showVolPanel = on => {
    clearTimeout(volHideTimer);
    if (on) { smenu.classList.add('hidden'); qmenu.classList.add('hidden'); toggleDmPanel(false); }
    volPanel.classList.toggle('hidden', !on);
  };
  volPicker.addEventListener('mouseenter', () => showVolPanel(true));
  volPicker.addEventListener('mouseleave', () => { volHideTimer = setTimeout(() => showVolPanel(false), 300); });
  // 拖动即时出声，松手才落盘；滑杆一旦动就说明用户想听声音，顺手取消静音。
  volRange.oninput = () => applyVolume(Number(volRange.value) / 100, false, false);
  volRange.onchange = () => saveVolume();
  $('#btn-vol').onclick = () => toggleMute();
  $('#vol-mute').onclick = () => toggleMute();
  $('#vol-max').onclick = () => { applyVolume(1, false, true); toast('音量 100%', 900); };
  $('#btn-vol').addEventListener('wheel', e => {
    e.preventDefault();
    applyVolume(P.volume + (e.deltaY < 0 ? 0.05 : -0.05), false, true);
  }, { passive: false });

  // 拖到没补过数据的位置时要等后端从 CDN 把新位置拉回来，这期间浏览器只发
  // waiting、画面纹丝不动，看起来就像卡死了。超过 400ms 还没恢复才提示，
  // 避免正常补块时闪来闪去。
  let bufTimer = 0;
  const bufOn = () => {
    if (!P.open || video.error) return;
    clearTimeout(bufTimer);
    bufTimer = setTimeout(() => {
      // 拖动中别用遮罩盖住进度条，松手后 endScrub 会再补一次提示。
      if (bar.classList.contains('scrubbing')) return;
      if (!video.paused && video.readyState < 3) showLoading(true, '正在缓冲…', 0.03, '已拖到新位置，正在取这一段的数据');
    }, 400);
  };
  const bufOff = () => {
    clearTimeout(bufTimer);
    const el = $('#player-loading');
    if (el && !el.classList.contains('hidden') && $('#loading-text').textContent === '正在缓冲…') showLoading(false);
  };
  video.addEventListener('waiting', bufOn);
  video.addEventListener('stalled', bufOn);
  video.addEventListener('playing', bufOff);
  video.addEventListener('timeupdate', () => { if (video.readyState >= 3) bufOff(); });

  // 进度条：点击和拖动都算，拖的过程中按 180ms 节流真正 seek，
  // 既能实时预览画面，又不会每一帧都向后端发一次 Range。
  const bar = $('#pbar');
  let scrubbing = false;
  let lastRatio = 0;
  let lastSeekAt = 0;
  const ratioAt = e => {
    const r = bar.getBoundingClientRect();
    return Math.max(0, Math.min(1, (e.clientX - r.left) / r.width));
  };
  const paintBar = ratio => {
    const dur = Number.isFinite(video.duration) ? video.duration : 0;
    $('#pbar-fill').style.width = ratio * 100 + '%';
    $('#pbar-knob').style.left = ratio * 100 + '%';
    $('#ptime').textContent = fmtTime(ratio * dur) + ' / ' + fmtTime(dur);
  };
  const seekTo = ratio => {
    const dur = video.duration;
    if (!Number.isFinite(dur) || dur <= 0) return;
    video.currentTime = ratio * dur;
  };
  bar.addEventListener('pointerdown', e => {
    if (e.pointerType === 'mouse' && e.button !== 0) return;
    if (!P.open || !Number.isFinite(video.duration) || video.duration <= 0) return;
    e.preventDefault();
    scrubbing = true;
    clearTimeout(P.hideTimer);
    $('#player').classList.remove('hide-ui');
    bar.classList.add('scrubbing');
    try { bar.setPointerCapture(e.pointerId); } catch (err) {}
    lastRatio = ratioAt(e);
    paintBar(lastRatio);
    seekTo(lastRatio);
    lastSeekAt = performance.now();
  });
  bar.addEventListener('pointermove', e => {
    if (!scrubbing) return;
    lastRatio = ratioAt(e);
    paintBar(lastRatio);
    const now = performance.now();
    if (now - lastSeekAt > 180) {
      lastSeekAt = now;
      // 拖到最右端先不提交，免得拖动路上就触发 ended 连播；松手时再落位。
      if (lastRatio < 1) seekTo(lastRatio);
    }
  });
  const endScrub = e => {
    if (!scrubbing) return;
    scrubbing = false;
    bar.classList.remove('scrubbing');
    try { bar.releasePointerCapture(e.pointerId); } catch (err) {}
    // 松手落在进度条上时以松手位置为准；指针被系统取消则用最后一次的位置。
    if (e.type === 'pointerup') lastRatio = ratioAt(e);
    paintBar(lastRatio);
    seekTo(lastRatio);
    // 拖到的位置可能还没补好，松手后卡住也要有提示。
    bufOn();
    scheduleHide();
  };
  bar.addEventListener('pointerup', endScrub);
  bar.addEventListener('pointercancel', endScrub);

  video.addEventListener('timeupdate', () => {
    if (!video.duration) return;
    const p = (video.currentTime / video.duration) * 100;
    // 拖动中进度条跟手，别让 timeupdate 把画面拉回旧位置。
    if (!scrubbing) {
      $('#pbar-fill').style.width = p + '%';
      $('#pbar-knob').style.left = p + '%';
      $('#ptime').textContent = fmtTime(video.currentTime) + ' / ' + fmtTime(video.duration);
    }
    emitDanmaku(video.currentTime);
    // 快看完时预取下一集
    if (p > 62 && p < 64 && P.series) {
      const eps = (P.series.episodes || []).filter(e => e.playable !== false);
      const idx = eps.findIndex(e => e.id === P.eid);
      const nxt = eps[idx + 1];
      if (nxt) api('/api/play', { method: 'POST', body: JSON.stringify({ sid: P.sid, eid: nxt.id, quality: P.quality }) }).catch(() => {});
    }
  });

  video.addEventListener('ended', () => {
    // 数据不全时浏览器同样会抛 ended：缓存被截断、边下边送中途断了，都会让
    // 进度停在离片尾还很远的地方。这种情况直接连播，用户看到的就是
    // 「一集播到一半自己跳下一集」。先按同一集重取一次（后端会把缺的块补齐），
    // 同一个 srcKey 只兜一次，避免真的播不出来时无限重试。
    const dur = video.duration || 0;
    if (dur > 0 && dur - video.currentTime > 2 && P.earlyEndKey !== P.srcKey) {
      P.earlyEndKey = P.srcKey;
      toast('这一集数据不完整，正在重新取片…', 2600);
      P.srcKey = '';
      resetVideo();
      showLoading(true, '正在重新取片…', 0.02);
      startPrepare();
      return;
    }
    const auto = state.lib.settings ? state.lib.settings.auto_next !== false : true;
    if (!auto) return;
    const eps = P.series ? (P.series.episodes || []).filter(e => e.playable !== false) : [];
    const idx = eps.findIndex(e => e.id === P.eid);
    if (idx >= 0 && eps[idx + 1]) nextEp(1);
    else toast('全剧播完啦 🎉');
  });

  const shell = $('#player');
  shell.addEventListener('mousemove', scheduleHide);

  /* 上下滑切集：滚轮 + 拖拽 + PageUp/PageDown */
  const stage = $('#player-stage');
  bindReelDrag(stage);
  let wheelAcc = 0;
  let wheelTimer = 0;
  stage.addEventListener('wheel', e => {
    if (!P.open) return;
    // 浮层、控制栏里正常滚动，别抢
    if (e.target.closest('.fs-eps,.player-bar,.player-top,.pop-menu,.dm-panel')) return;
    e.preventDefault();
    if (P.reelBusy) return;
    // 触控板一次来一小格，攒到一定量才算一次翻页
    wheelAcc += e.deltaY;
    clearTimeout(wheelTimer);
    wheelTimer = setTimeout(() => { wheelAcc = 0; }, 180);
    if (Math.abs(wheelAcc) > 100) {
      const dir = wheelAcc > 0 ? 1 : -1;
      wheelAcc = 0;
      swipeSwitch(dir);
    }
  }, { passive: false });

  // 播放区尺寸变了（进出全屏、收起右侧面板、窗口缩放）要重新贴合弹幕层。
  if (window.ResizeObserver) {
    const ro = new ResizeObserver(() => syncDmLayerBox());
    ro.observe($('#player-stage'));
  } else {
    window.addEventListener('resize', syncDmLayerBox);
  }
  document.addEventListener('click', e => {
    if (!e.target.closest('.pop-picker')) {
      $('#quality-menu').classList.add('hidden');
      $('#speed-menu').classList.add('hidden');
    }
    if (!e.target.closest('.dm-picker')) {
      toggleDmPanel(false);
    }
  });

  document.addEventListener('keydown', e => {
    if (!P.open) return;
    if (e.key === 'Escape') {
      if (!$('#dm-panel').classList.contains('hidden')) { toggleDmPanel(false); return; }
      if (!$('#quality-menu').classList.contains('hidden')) { $('#quality-menu').classList.add('hidden'); return; }
      if (!$('#speed-menu').classList.contains('hidden')) { $('#speed-menu').classList.add('hidden'); return; }
      if (!$('#fs-eps').classList.contains('hidden')) { toggleFsEps(false); return; }
      if (document.body.classList.contains('fullscreen')) { toggleFull(false); return; }
      if (!$('#dialog').classList.contains('hidden')) return closeDialog();
      playerBack();
      return;
    }
    if (e.target && /input|textarea/i.test(e.target.tagName)) return;
    if (e.code === 'Space') { e.preventDefault(); video.paused ? video.play() : video.pause(); }
    if (e.key === 'ArrowRight') video.currentTime += 5;
    if (e.key === 'ArrowLeft') video.currentTime -= 5;
    if (e.key === 'ArrowUp') { e.preventDefault(); applyVolume(P.volume + 0.05, false, true); toast('音量 ' + Math.round(P.volume * 100) + '%', 900); }
    if (e.key === 'ArrowDown') { e.preventDefault(); applyVolume(P.volume - 0.05, false, true); toast('音量 ' + Math.round(P.volume * 100) + '%', 900); }
    if (e.key === 'PageDown') { e.preventDefault(); swipeSwitch(1); }
    if (e.key === 'PageUp') { e.preventDefault(); swipeSwitch(-1); }
    if (e.key.toLowerCase() === 'f') toggleFull();
    if (e.key.toLowerCase() === 'd') { setDmOn(!P.dmOn); toast(P.dmOn ? '弹幕：开' : '弹幕：关', 900); }
    if (e.key.toLowerCase() === 'm') toggleMute();
    if (e.key === '[') stepSpeed(-1);
    if (e.key === ']') stepSpeed(1);
  });
}

async function toggleFull(force) {
  const on = typeof force === 'boolean' ? force : !document.body.classList.contains('fullscreen');
  document.body.classList.toggle('fullscreen', on);
  $('#player').classList.toggle('fullscreen', on);
  if (!on) toggleFsEps(false);
  syncEpBtn();
  scheduleHide();
  try {
    if (window.hgFullscreen) {
      await window.hgFullscreen(on);
    } else if (on) {
      if (!document.fullscreenElement && $('#player').requestFullscreen) await $('#player').requestFullscreen();
    } else if (document.fullscreenElement && document.exitFullscreen) {
      await document.exitFullscreen();
    }
  } catch (e) {
    document.body.classList.toggle('fullscreen', !on);
    $('#player').classList.toggle('fullscreen', !on);
    toast('浏览器拒绝了全屏，请点一下画面再试');
  }
}
document.addEventListener('fullscreenchange', () => {
  if (window.hgFullscreen) return;
  const on = !!document.fullscreenElement;
  document.body.classList.toggle('fullscreen', on);
  $('#player').classList.toggle('fullscreen', on);
});

/* dialog */
function openDialog(title, bodyHTML, after) {
  const d = $('#dialog');
  d.innerHTML = `<div class="dialog-card"><h3>${esc(title)}</h3><div id="dlg-body">${bodyHTML}</div>
    <div class="actions" style="margin-top:18px"><button class="btn btn-ghost" id="dlg-close">关闭</button></div></div>`;
  d.classList.remove('hidden');
  $('#dlg-close').onclick = closeDialog;
  if (after) after($('#dlg-body'));
}
function closeDialog() {
  clearInterval(state.qrPoll);
  $('#dialog').classList.add('hidden');
  $('#dialog').innerHTML = '';
}

/* ---------------- 启动 ---------------- */
window.addEventListener('hashchange', route);
$$('.rail-btn[data-nav]').forEach(b => b.onclick = () => nav(b.dataset.nav));
bindPlayer();

(async function boot() {
  await loadLibrary();
  loadAccount().catch(() => {});
  try {
    const cfg = await api('/api/config');
    state.cfg = cfg;
    $('#rail-version').textContent = 'v' + (cfg.version || '1.0');
  } catch (e) {}
  loadDecoder(); // 后台查，别拦着首屏
  // 启动 10 秒后再查更新：不在启动路径上，网络慢的时候也拖不住首屏。
  setTimeout(() => { updCheck(false).catch(() => {}); }, 10000);
  if (!location.hash) location.hash = '#/home';
  route();
})();
