// 服务器页的「检查更新 / 立即更新」(后端 web/node_update.go)。
// 检查更新:主机问每一台(连同自己)有没有新版本;有可以更新的,按钮变成「立即更新」。
// 立即更新:弹框里勾要升的(默认全勾)→ 先让副机更新,副机都好了再更新本机(本机一重启面板就断了,走面板自己那一套等它回来)。
// 每台做的还是「一键更新」那一次事务:升级前备份、下载校验验签、新版本起不来自动换回。
import { runPanelUpdate } from './app.js';
import { post, SLOW } from './api.js';
import { t } from './i18n.js';
import { trErr } from './errmsg.js';
import { esc, toast, openModal, closeModal, modalGen, registerActions } from './ui.js';

const FRESH = 10 * 60 * 1000;   // 检查结果只当 10 分钟的真:过了再点就重新查
const POLL = 3000;              // 进度多久问一次
const OFFLINE_MAX = 4 * 60;     // 更新后连不上超过这么久算没成(重启一般十几秒)
const IDLE_MAX = 40;            // 那台说「没在更新」、版本也没变,等这么久还这样算没成
const TOTAL_MAX = 14 * 60;      // 一台总共最多等这么久(下载校验的时限是 8 分钟)

let st = { phase: 'idle', rows: [], at: 0 }; // phase: idle / checking / ready(有可以更新的)
let onChange = () => {};        // 按钮要重画时通知服务器页
let afterDone = () => {};       // 有服务器更新完了:让服务器页重新取列表
let runGen = 0;                 // 进度轮询的代数:弹框关了 / 换了就停

export function setUpdateListener(redraw, refresh) { onChange = redraw; afterDone = refresh; }

// 能不能从这里更新这一台
const canPick = v => !v.disabled && !v.offline && !v.old && !!v.hasUpdate && !!v.canUpdate && !v.updating;
const pickable = () => st.rows.filter(canPick);
const newest = rows => rows.map(v => v.latest).filter(Boolean).sort(verCmp).pop() || '';
function verCmp(a, b) {
  const pa = String(a).replace(/^v/, '').split(/[.-]/).map(Number), pb = String(b).replace(/^v/, '').split(/[.-]/).map(Number);
  for (let i = 0; i < 3; i++) { const d = (pa[i] || 0) - (pb[i] || 0); if (d) return d; }
  return 0;
}

// 工具栏上的按钮。副机面板上没有(更新由主机统一点,或者它自己的「一键更新」)
export function updateButton(nodeView) {
  if (nodeView) return '';
  if (st.phase === 'checking') return `<button class="btn" disabled><span class="spin"></span> ${esc(t('nu.checking'))}</button>`;
  if (st.phase === 'ready') {
    const n = pickable().length;
    return `<button class="btn accent nu-go" data-act="nu.open" title="${esc(t('nu.readyTip', { v: newest(st.rows), n }))}">${esc(t('update.now'))}<span class="nu-n">${n}</span></button>`;
  }
  return `<button class="btn" data-act="nu.check" title="${esc(t('nu.checkTip'))}">${esc(t('nu.check'))}</button>`;
}

async function check() {
  if (st.phase === 'checking') return;
  st = { phase: 'checking', rows: [], at: 0 };
  onChange();
  let rows;
  try { rows = (await post('nodes-update', { action: 'check' }, SLOW)).nodes || []; }
  catch (e) { st = { phase: 'idle', rows: [], at: 0 }; onChange(); toast(e.message, 'err'); return; }
  const n = rows.filter(canPick).length;
  st = { phase: n ? 'ready' : 'idle', rows, at: Date.now() };
  onChange();
  if (n) { toast(t('nu.found', { v: newest(rows), n }), 'ok'); return; }
  // 没有可以从这里更新的:全都是最新就一句话;有没查到的(连不上、版本太旧、查不到发布页)把每台的情况摆出来
  const odd = rows.filter(v => !v.disabled && (v.offline || v.old || v.error || v.updating || (v.hasUpdate && !v.canUpdate)));
  if (!odd.length) { toast(t('nu.allNew', { v: newest(rows) || (rows[0] || {}).current || '' }), 'ok'); return; }
  openResult();
}

// ---- 每一行右边那句话 ----
const arrow = v => `<span class="nu-ver">${esc(v.current || '')} <span class="nu-arrow">→</span> <b>${esc(v.latest || '')}</b></span>`;
function rowNote(v) {
  if (v.disabled) return { text: t('nu.s.disabled') };
  if (v.old) return { text: t('nu.s.old'), tone: 'warn', tip: t('nu.s.oldTip') };
  if (v.offline) return { text: t('nu.s.offline'), tone: 'danger', tip: trErr(v.error || '') };
  if (v.updating) return { html: `<span class="spin"></span> ${esc(t('nu.s.updating'))}` };
  if (v.hasUpdate && !v.canUpdate) return { html: arrow(v), sub: t('nu.s.cannot'), tone: 'warn', tip: t('nu.s.cannotTip') };
  if (v.hasUpdate) return { html: arrow(v) };
  if (v.error) return { text: t('nu.s.unknown'), tone: 'warn', tip: trErr(v.error) };
  return { text: t('nu.s.latest', { v: v.current || '' }) };
}
function noteHTML(n) {
  const main = n.html || esc(n.text || '');
  return `<span class="nu-note${n.tone ? ' ' + n.tone + '-text' : ''}"${n.tip ? ` title="${esc(n.tip)}"` : ''}>${main}${n.sub ? `<small>${esc(n.sub)}</small>` : ''}</span>`;
}
const nameHTML = v => `<span class="nu-name"><b title="${esc(v.name)}">${esc(v.name)}</b>${v.isLocal ? `<span class="chip">${esc(t('node.local'))}</span>` : ''}</span>`;

// 没有能更新的、但有几台没查到:只看结果
function openResult() {
  openModal(t('nu.title'), `<p class="hint">${esc(t('nu.noneHint'))}</p>
    <div class="nu-list">${st.rows.map(v => `<div class="nu-row off">${nameHTML(v)}${noteHTML(rowNote(v))}</div>`).join('')}</div>`, null, { cancelText: t('common.close') });
}

// 勾选要更新的(默认全勾);不能从这里更新的排在下面、灰着、写原因
function openPick() {
  if (Date.now() - st.at > FRESH) { check(); return; } // 结果放久了:重新查,查完按钮会再变
  const can = pickable(), rest = st.rows.filter(v => !canPick(v));
  if (!can.length) { st = { phase: 'idle', rows: [], at: 0 }; onChange(); return; }
  const local = can.some(v => v.isLocal), slaves = can.filter(v => !v.isLocal).length;
  const order = local && slaves ? t('nu.orderBoth') : local ? t('nu.orderLocal') : t('nu.orderSlaves');
  openModal(t('nu.title'), `
    <p class="hint">${esc(order)}</p>
    <p class="hint xp">${esc(t('nu.what'))}</p>
    <div class="check-list one-col nu-list" id="nu-pick">${can.map(v => `<label class="nu-row"><input type="checkbox" value="${v.id}" checked>${nameHTML(v)}${noteHTML(rowNote(v))}</label>`).join('')}</div>
    ${rest.length ? `<details class="nu-rest"><summary>${esc(t('nu.rest', { n: rest.length }))}</summary><div class="nu-list">${rest.map(v => `<div class="nu-row off">${nameHTML(v)}${noteHTML(rowNote(v))}</div>`).join('')}</div></details>` : ''}`,
  async () => {
    const ids = [...document.querySelectorAll('#nu-pick input:checked')].map(x => Number(x.value));
    if (!ids.length) throw new Error(t('nu.pickOne'));
    const jobs = can.filter(v => ids.includes(v.id)).map(v => ({ id: v.id, name: v.name, isLocal: v.isLocal, from: v.current, target: v.latest, rbAt: v.rolledBackAt || 0, phase: 'wait', msg: '', since: 0, idle: 0, lost: 0 }));
    setTimeout(() => runUpdate(jobs), 0); // 等这个框关掉再开进度框
  }, { saveText: t('nu.start', { n: can.length }) });
  const list = document.getElementById('nu-pick'), save = document.getElementById('modal-save');
  const sync = () => {
    const n = list.querySelectorAll('input:checked').length;
    save.textContent = t('nu.start', { n });
    save.disabled = !n;
  };
  list.addEventListener('change', sync);
}

// ---- 进度 ----
const PHASE = { wait: 'nu.p.wait', run: 'nu.p.run', restart: 'nu.p.restart', done: 'nu.p.done', fail: 'nu.p.fail', hold: 'nu.p.hold', local: 'nu.p.local' };
function jobHTML(j) {
  const busy = j.phase === 'run' || j.phase === 'restart' || j.phase === 'local';
  const tone = j.phase === 'done' ? 'ok' : j.phase === 'fail' ? 'danger' : j.phase === 'hold' ? 'warn' : '';
  const icon = busy ? '<span class="spin"></span>' : j.phase === 'done' ? '<span class="nu-mark">✓</span>' : j.phase === 'fail' ? '<span class="nu-mark">✕</span>' : '';
  // 失败只写一句人话;那台回的原话(下载地址、校验细节这类)放在悬停里
  const text = j.phase === 'done' ? t('nu.p.done', { v: j.target }) : j.phase === 'fail' ? (j.short || t('nu.p.fail'))
    : j.phase === 'wait' && j.isLocal ? t('nu.p.waitLocal') : t(PHASE[j.phase]);
  return `<div class="nu-row${j.phase === 'wait' || j.phase === 'hold' ? ' off' : ''}">${nameHTML(j)}<span class="nu-note${tone ? ' ' + tone + '-text' : ''}"${j.phase === 'fail' && j.msg ? ` title="${esc(j.msg)}"` : ''}>${icon} ${esc(text)}</span></div>`;
}
const settled = j => j.phase === 'done' || j.phase === 'fail';

function runUpdate(jobs) {
  const gen = ++runGen;
  const local = jobs.find(j => j.isLocal), slaves = jobs.filter(j => !j.isLocal);
  openModal(t('nu.title'), `<p class="hint" id="nu-head"></p><div class="nu-list" id="nu-jobs"></div><div class="card-acts end" id="nu-acts" hidden></div>`, null, { cancelText: t('common.close') });
  const mg = modalGen();
  const alive = () => gen === runGen && mg === modalGen() && !document.getElementById('modal').hidden && document.getElementById('nu-jobs');
  const draw = (head, acts) => {
    if (!alive()) return;
    document.getElementById('nu-jobs').innerHTML = jobs.map(jobHTML).join('');
    if (head !== undefined) document.getElementById('nu-head').textContent = head;
    const box = document.getElementById('nu-acts');
    box.hidden = !acts;
    box.innerHTML = acts || '';
  };
  // short:行里写的那一句;msg:悬停看的原话(没有就不带)
  const fail = (j, short, msg) => { j.phase = 'fail'; j.short = short; j.msg = trErr(msg || ''); };
  // 一台的最新状态 → 这台走到哪一步了
  const apply = (j, v, now) => {
    if (!v) { fail(j, t('nu.f.gone')); return; }
    if (v.current && v.current === j.target) { j.phase = 'done'; return; }
    if (v.rolledBackAt && v.rolledBackAt !== j.rbAt) { fail(j, t('nu.f.rolledBack'), v.rolledBack); return; }
    if (v.offline) { // 重启的那十几秒连不上是正常的
      if (!j.lost) j.lost = now;
      if (now - j.lost > OFFLINE_MAX) fail(j, t('nu.f.offline'), v.error); else j.phase = 'restart';
      return;
    }
    j.lost = 0;
    if (v.old) { fail(j, t('nu.s.old')); return; }
    if (v.updating) { j.phase = 'run'; j.idle = 0; return; }
    if (v.error) { fail(j, t('nu.f.failed'), v.error); return; }
    // 没在更新、没报错、版本也没变:可能正卡在两次状态之间,等一小会儿
    if (!j.idle) j.idle = now;
    if (now - j.idle > IDLE_MAX) fail(j, t('nu.f.idle'));
  };
  const finish = () => {
    st = { phase: 'idle', rows: [], at: 0 };
    onChange();
    afterDone();
  };
  const goLocal = async () => {
    if (!alive()) return;
    local.phase = 'local';
    draw(t('nu.h.local'));
    try { await runPanelUpdate(); } // 成功后页面等面板回来、自己刷新
    catch (e) { fail(local, t('nu.f.failed'), e.message); draw(t(sum().ok ? 'nu.h.doneBad' : 'nu.h.noneOk', sum())); finish(); }
  };
  const sum = () => ({ ok: jobs.filter(j => j.phase === 'done').length, bad: jobs.filter(j => j.phase === 'fail').length });
  const afterSlaves = () => {
    const bad = slaves.filter(j => j.phase === 'fail').length;
    if (!local) { draw(t(!bad ? 'nu.h.done' : sum().ok ? 'nu.h.doneBad' : 'nu.h.noneOk', sum())); finish(); return; }
    if (!bad) { goLocal(); return; }
    // 有副机没更新成:本机先不动(主机比副机新,下发的配置副机可能认不全),让管理员决定
    local.phase = 'hold';
    draw(t('nu.h.hold', { n: bad }), `<button class="btn sm" data-act="nu.localAnyway">${esc(t('nu.localAnyway'))}</button>`);
    held = { go: goLocal, alive };
    finish(); // 副机那几台的结果已经定了:按钮回到「检查更新」、列表重取(本机更不更新由上面那个按钮决定)
  };
  const poll = async () => {
    if (!alive()) return;
    const ids = slaves.filter(j => !settled(j)).map(j => j.id);
    if (!ids.length) { afterSlaves(); return; }
    let by = {};
    try { for (const v of (await post('nodes-update', { action: 'status', ids })).nodes || []) by[v.id] = v; }
    catch { by = null; } // 主机自己这一下没答上(网络抖动):这一轮不算
    if (!alive()) return;
    const now = Date.now() / 1000;
    for (const j of slaves) {
      if (settled(j)) continue;
      if (by) apply(j, by[j.id], now);
      if (!settled(j) && now - j.since > TOTAL_MAX) fail(j, t('nu.f.timeout'));
    }
    draw();
    if (slaves.every(settled)) { afterSlaves(); return; }
    setTimeout(poll, POLL);
  };
  (async () => {
    st = { phase: 'idle', rows: [], at: 0 }; // 开始了:工具栏的按钮回到「检查更新」(那份检查结果已经过时;窗口关了想再看进度就再查一次)
    onChange();
    draw(slaves.length ? t('nu.h.slaves') : t('nu.h.local'));
    if (!slaves.length) { goLocal(); return; }
    let by = {};
    try { for (const v of (await post('nodes-update', { action: 'run', ids: slaves.map(j => j.id) }, SLOW)).nodes || []) by[v.id] = v; }
    catch (e) { for (const j of slaves) fail(j, t('nu.f.notStarted'), e.message); draw(t('nu.h.noneOk', sum())); finish(); return; }
    const now = Date.now() / 1000;
    for (const j of slaves) {
      const v = by[j.id];
      j.since = now;
      if (v && v.updating) j.phase = 'run';
      else if (v && v.current && v.current === j.target) j.phase = 'done';
      else if (!v) fail(j, t('nu.f.gone'));
      else if (v.old) fail(j, t('nu.s.old'));
      else if (v.offline) fail(j, t('nu.s.offline'), v.error);
      else fail(j, t('nu.f.notStarted'), v.error);
    }
    draw();
    setTimeout(poll, POLL);
  })();
}
let held = null; // 副机有没成的、本机等管理员决定时:点「仍然更新本机」走这里

registerActions({
  'nu.check': () => check(),
  'nu.open': () => openPick(),
  'nu.localAnyway': () => { const h = held; held = null; if (h && h.alive()) h.go(); else closeModal(); },
});
