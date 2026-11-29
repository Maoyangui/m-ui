// 服务器自己的 Reality 握手目标(后端 web/node_reality.go):服务器页 → 更多 → Reality 握手目标。
// 三选一:跟线路(用线路里填的,默认大厂域名)/ 邻居站点(扫这台所在的网段挑一个,或自己填)/ 自己的域名(偷自己:握手转到本机的伪装站)。
// 存在服务器上,这台上的 Reality 线路都按它(线路有没绑定服务器的自定义地址时除外),订阅里这台的节点带它的 SNI。
import { get, post, put, SLOW } from './api.js';
import { t } from './i18n.js';
import { trErr } from './errmsg.js';
import { esc, toast, openModal, modalGen, registerActions } from './ui.js';

let cur = null;      // 弹框里正在设的那台:{ node, st(后端状态), mode, picked }
let onSaved = () => {};
export function setRealityListener(fn) { onSaved = fn; }

const alive = gen => gen === modalGen() && !document.getElementById('modal').hidden && document.getElementById('rt-body');
const sep = () => t('node.sep');

// 握手目标没过检测的原因(代码 → 文案,和线路表单里的「检测」同一套)
export const realityWhy = code => t('line.reality.bad.' + (code || 'connect'));

function candRow(c, picked) {
  const meta = t('rt.scan.meta', { ms: c.ms, issuer: c.issuer || '—', days: c.days });
  return `<button type="button" class="rt-cand${c.domain === picked ? ' on' : ''}" data-act="rt.pick" data-id="${esc(c.domain)}" title="${esc(c.domain + ' · ' + c.ip)}">
    <span class="rt-dot"></span><b>${esc(c.domain)}</b>${c.sameIp ? `<span class="badge ok" title="${esc(t('rt.scan.sameTip'))}">${esc(t('rt.scan.same'))}</span>` : ''}
    <span class="rt-meta">${esc(meta)}</span></button>`;
}

function scanBlock() {
  const sc = cur.st.scan || {}, list = sc.candidates || [];
  const btn = sc.running
    ? `<button type="button" class="btn sm" disabled><span class="spin"></span> ${esc(t('rt.scanning', { done: sc.done || 0, total: sc.total || '…' }))}</button>`
    : `<button type="button" class="btn sm" data-act="rt.scan" data-id="">${esc(t(sc.at ? 'rt.rescan' : 'rt.scan'))}</button>`;
  let res = '';
  if (!sc.running && sc.at) {
    if (sc.error && !list.length) res = `<p class="hint warn-text">${esc(trErr(sc.error))}</p>`;
    else if (!list.length) res = `<p class="hint">${esc(t('rt.scan.none'))} ${sc.wide ? '' : `<button type="button" class="link-btn" data-act="rt.scan" data-id="wide">${esc(t('rt.scanWide'))}</button>`}</p>`;
    else res = `<div class="rt-cands">${list.map(c => candRow(c, cur.site)).join('')}</div>${sc.wide || list.length >= 5 ? '' : `<p class="hint"><button type="button" class="link-btn" data-act="rt.scan" data-id="wide">${esc(t('rt.scanWide'))}</button></p>`}`;
  }
  return `<div class="rt-scan"><div class="row">${btn}<span class="muted small xp">${esc(t('rt.scan.help'))}</span></div>${res}</div>`;
}

function paneHTML() {
  const st = cur.st, self = st.self || {};
  if (cur.mode === 'site') {
    return `<label class="field"><span class="label">${esc(t('rt.site.label'))}</span>
      <div class="row rt-site"><input id="rt-site" value="${esc(cur.site)}" placeholder="${esc(t('rt.site.ph'))}" spellcheck="false" autocomplete="off"><button type="button" class="btn" data-act="rt.check">${esc(t('line.reality.check'))}</button></div></label>
      <div id="rt-check" class="hint" hidden></div>
      <div id="rt-scan">${scanBlock()}</div>`;
  }
  if (cur.mode === 'self') {
    return self.ok
      ? `<p class="rt-self"><b>${esc(self.domain)}</b></p><p class="hint">${esc(t('rt.self.ok'))}</p>`
      : `<p class="hint warn-text">${esc(t('rt.self.why.' + (self.why || 'nocert')))}</p>`;
  }
  return `<p class="hint">${esc(t('rt.line.help'))}</p>`;
}

function scopeHTML() {
  const st = cur.st, follow = st.follow || [], fixed = st.fixed || [];
  if (!follow.length && !fixed.length) return `<p class="hint rt-scope">${esc(t('rt.scope.none'))}</p>`;
  return `<p class="hint rt-scope">${follow.length ? esc(t('rt.scope.follow', { list: follow.join(sep()) })) : ''}${fixed.length ? ' ' + esc(t('rt.scope.fixed', { list: fixed.join(sep()) })) : ''}</p>`;
}

function draw() {
  const body = document.getElementById('rt-body');
  if (!body) return;
  const st = cur.st, self = st.self || {};
  const seg = [['', 'rt.m.line'], ['site', 'rt.m.site'], ['self', 'rt.m.self']].map(([m, k]) =>
    `<button type="button" data-act="rt.mode" data-id="${m}" class="${cur.mode === m ? 'active' : ''}">${esc(t(k))}</button>`).join('');
  const changed = cur.mode !== (st.mode || '') || (cur.mode === 'site' && cur.site !== (st.site || '')) || (cur.mode === 'self' && self.domain !== st.site);
  body.innerHTML = `<p class="hint xp">${esc(t('rt.intro'))}</p>
    <div class="seg rt-seg" role="tablist">${seg}</div>
    <div class="rt-pane">${paneHTML()}</div>
    ${scopeHTML()}
    <p class="hint warn-text rt-warn" id="rt-warn" ${changed && (st.follow || []).length ? '' : 'hidden'}>${esc(t('rt.warn'))}</p>`;
  const input = document.getElementById('rt-site');
  if (input) input.addEventListener('input', () => { cur.site = input.value.trim().toLowerCase(); syncWarn(); markPicked(); });
  const save = document.getElementById('modal-save');
  if (save) save.disabled = cur.mode === 'self' && !self.ok;
}
function syncWarn() {
  const st = cur.st, w = document.getElementById('rt-warn');
  if (!w) return;
  const changed = cur.mode !== (st.mode || '') || (cur.mode === 'site' && cur.site !== (st.site || ''));
  w.hidden = !(changed && (st.follow || []).length);
}
function markPicked() {
  document.querySelectorAll('.rt-cand').forEach(b => b.classList.toggle('on', b.dataset.id === cur.site));
}

// 扫描在跑:每 1.5 秒取一次进度,只重画扫描那一块(输入框里正打着的字不动)。
// 一个弹框只跑一个轮询:扫描中在三种类型之间来回切、又点一次扫描,都不另起一个(不然每切一次多一份请求)
let pollingGen = 0;
async function pollScan(gen) {
  if (pollingGen === gen) return;
  pollingGen = gen;
  try { await pollLoop(gen); } finally { if (pollingGen === gen) pollingGen = 0; }
}
async function pollLoop(gen) {
  while (alive(gen) && cur && cur.st.scan && cur.st.scan.running) {
    await new Promise(r => setTimeout(r, 1500));
    if (!alive(gen)) return;
    let st;
    try { st = await get(`nodes/${cur.node.id}/reality`); } catch { continue; }
    if (!alive(gen)) return;
    cur.st.scan = st.scan || {};
    const box = document.getElementById('rt-scan');
    if (box) box.innerHTML = scanBlock();
    // 扫完了、还没填过:把最好的那个填上(管理员可以改)
    if (!cur.st.scan.running && !cur.site && (cur.st.scan.candidates || []).length) {
      cur.site = cur.st.scan.candidates[0].domain;
      const input = document.getElementById('rt-site');
      if (input) input.value = cur.site;
      markPicked(); syncWarn();
    }
  }
}

export async function openNodeReality(node) {
  cur = null;
  openModal(t('rt.title', { name: node.name }), `<div id="rt-body"><p class="muted">${esc(t('common.loading'))}</p></div>`, async () => {
    if (!cur) return;
    const body = { mode: cur.mode, site: cur.mode === 'site' ? cur.site : '' };
    if (cur.mode === 'site' && !cur.site) throw new Error(t('rt.pickSite'));
    await put(`nodes/${node.id}/reality`, body, SLOW);
    toast(t('common.saved'), 'ok');
    onSaved();
  });
  const gen = modalGen();
  const save = document.getElementById('modal-save');
  save.disabled = true;
  let st;
  try { st = await get(`nodes/${node.id}/reality`); } catch (e) { st = { error: e.message }; }
  if (!alive(gen)) return;
  const body = document.getElementById('rt-body');
  if (st.old) { body.innerHTML = `<p class="hint warn-text">${esc(t('rt.old'))}</p>`; save.hidden = true; return; }
  if (st.error && st.mode === undefined) { body.innerHTML = `<p class="hint warn-text">${esc(trErr(st.error))}</p>`; save.hidden = true; return; }
  cur = { node, st, mode: st.mode || '', site: st.mode === 'site' ? (st.site || '') : '' };
  save.disabled = false;
  draw();
  if (st.error) { const p = document.createElement('p'); p.className = 'hint warn-text'; p.textContent = trErr(st.error); body.prepend(p); }
  pollScan(gen);
}

registerActions({
  'rt.mode': id => { if (!cur) return; cur.mode = id; draw(); if (cur.mode === 'site') pollScan(modalGen()); },
  'rt.pick': id => {
    if (!cur) return;
    cur.site = id;
    const input = document.getElementById('rt-site');
    if (input) input.value = id;
    markPicked(); syncWarn();
    const box = document.getElementById('rt-check');
    if (box) box.hidden = true;
  },
  'rt.scan': async (id, btn) => {
    if (!cur) return;
    const gen = modalGen();
    if (btn) btn.disabled = true;
    try {
      const st = await post(`nodes/${cur.node.id}/reality`, { action: 'scan', wide: id === 'wide' }, SLOW);
      if (!alive(gen)) return;
      cur.st.scan = st.scan || { running: true };
    } catch (e) {
      if (!alive(gen)) return;
      cur.st.scan = { running: false, at: Date.now() / 1000, error: e.message, candidates: [] };
    }
    const box = document.getElementById('rt-scan');
    if (box) box.innerHTML = scanBlock();
    pollScan(gen);
  },
  'rt.check': async (_, btn) => {
    if (!cur) return;
    const gen = modalGen(), box = document.getElementById('rt-check');
    const server = (document.getElementById('rt-site').value || '').trim();
    if (!server) { box.hidden = false; box.className = 'hint bad'; box.textContent = t('rt.pickSite'); return; }
    btn.disabled = true; box.hidden = false; box.className = 'hint'; box.textContent = t('rt.checking');
    try {
      const r = await post(`nodes/${cur.node.id}/reality`, { action: 'check', server }, SLOW);
      if (!alive(gen)) return;
      box.textContent = r.ok ? t('rt.check.ok', { ms: r.ms }) : realityWhy(r.error);
      box.className = 'hint ' + (r.ok ? 'ok' : 'bad');
    } catch (e) {
      if (alive(gen)) { box.textContent = e.message; box.className = 'hint bad'; }
    } finally { btn.disabled = false; }
  },
});
