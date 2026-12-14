import { state, load, takeHashParams } from '../app.js';
import { get, post, put, del, SLOW } from '../api.js';
import { t } from '../i18n.js';
import { trErr } from '../errmsg.js';
import { keep, esc, fmtRelative, fmtDuration, fmtBytes, fmtDay, daysLeft, gbValue, gbBytes, toast, confirm, openModal, closeModal, registerActions, badge, field, fieldBox, switchRow, empty, fv, fchk, setHTML, matches, debounce, diskBrief, diskHogs } from '../ui.js';
import { loadReach, reachCell, reachToolbar, refreshDetail, setNodes, setReachListener, reach, isBad, v6Of, reachSkipped } from '../reach.js';
import { nodeIssues, trackUnsynced, diskLevel, diskPct, fwBad } from '../issues.js';
import { loadHA, roleChip, haMenuItems, setHARefresh } from '../ha.js';
import { updateButton, setUpdateListener } from '../nodeupdate.js';
import { openNodeReality, setRealityListener, realityWhy } from '../nodereality.js';

export const title = () => t('node.title');
export const subtitle = () => t('node.subtitle');
let data = { nodes: [], revision: '', role: 'master', masterId: 0, appliedAt: '' };
const isNodeView = () => data.role === 'node';
let query = '', onlyBad = false;
let groupF = null; // 按分组筛选:null = 全部,'' = 未分组,其余是组名
const unsyncedSince = new Map(); // 服务器名 → 第一次看到"未同步"的时间(一次保存后副机会有几秒未同步,不到 30 秒不算异常)
const MANY = 10; // 服务器超过这么多才给搜索框和「只看异常」(从概况点进来时不论多少台都给)

setNodes(() => data.nodes);
setReachListener(() => { renderReachBar(); renderRows(); refreshDetail(); });
setHARefresh(() => renderRows());
setUpdateListener(() => renderUpdateBar(), () => { tick().catch(() => {}); });
setRealityListener(() => { tick().catch(() => {}); load('nodes').catch(() => {}); });

export async function render(el) {
  const hp = takeHashParams('nodes'); // 概况、提示条的「查看」:#/nodes?f=bad
  if (hp.has('f')) { onlyBad = hp.get('f') === 'bad'; query = ''; }
  [data] = await Promise.all([get('nodes'), loadReach(), loadHA()]);
  trackUnsynced(unsyncedSince, data.nodes);
  const tools = data.nodes.length > MANY || onlyBad;
  if (groupF && !groupsOf().some(g => g.name === groupF)) groupF = null; // 那个组已经没有服务器了
  // 工具栏:搜索 / 分组 / 只看异常在左,检测与新增在右。接入步骤、配置修订号这类不常看的放到表格下面
  el.innerHTML = `
    <div class="toolbar">
      ${tools ? `<input type="search" id="node-q" placeholder="${t('common.search')}…" value="${esc(query)}">` : ''}
      <span id="node-groups"></span>
      ${tools ? `<label class="check-inline" title="${esc(t('node.onlyBadHelp'))}"><input type="checkbox" id="node-onlybad" ${onlyBad ? 'checked' : ''}> ${t('node.onlyBad')}</label>
      <span class="muted small" id="node-count"></span>` : ''}
      <span class="grow"></span>
      <span class="row" id="reach-bar"></span>
      <span class="row" id="upd-bar"></span>
      ${isNodeView() ? '' : `<button class="btn primary" data-act="node.add">${t('node.add')}</button>`}
    </div>
    <div id="decom-gone"></div>
    <div class="table-wrap fill"><table class="grid tight nodes" data-fit="p3:1120 rows:940 cards:620">
      <thead><tr><th>${t('nav.nodes')}</th><th class="c-addr">${t('node.address')}</th><th>${t('common.status')}</th><th class="c-reach" title="${esc(t('reach.colHint'))}">${t('reach.col')}</th><th class="c-sync c-p3">${t('node.sync')}</th><th class="c-core">${t('node.core')}</th><th class="c-online c-p3">${t('node.online')}</th><th class="c-act"></th></tr></thead>
      <tbody id="nodes-body"></tbody>
    </table></div>
    <div class="page-foot">
      <details class="howto"><summary>${esc(t(isNodeView() ? 'node.nodeViewTitle' : 'node.howtoTitle'))}</summary><p>${isNodeView() ? t('node.nodeView') : t('node.howto')}</p></details>
      <span class="grow"></span>
      <span class="muted small">${t('node.revision')} <code>${esc(data.revision || '—')}</code></span>
    </div>`;
  renderGroups();
  const q = document.getElementById('node-q');
  if (q) q.addEventListener('input', debounce(e => { query = e.target.value; renderRows(); }));
  const ob = document.getElementById('node-onlybad');
  if (ob) ob.addEventListener('change', e => { onlyBad = e.target.checked; renderRows(); });
  renderReachBar();
  renderUpdateBar();
  renderRows();
  renderDecomGone();
}

export async function tick() {
  if (!document.getElementById('nodes-body')) return;
  [data] = await Promise.all([get('nodes'), loadReach(), loadHA()]);
  trackUnsynced(unsyncedSince, data.nodes);
  renderReachBar();
  renderRows();
  renderDecomGone();
  refreshDetail();
}

// 分组:有服务器填了分组才出现一排筛选(全部 / 各组 / 未分组),表格里也按组分段
function groupsOf() {
  const by = new Map();
  for (const n of data.nodes) { const g = (n.group || '').trim(); by.set(g, (by.get(g) || 0) + 1); }
  return [...by.entries()].map(([name, n]) => ({ name, n })).sort((a, b) => (a.name === '') - (b.name === '') || a.name.localeCompare(b.name));
}
const hasGroups = () => data.nodes.some(n => (n.group || '').trim());
function renderGroups() {
  const gs = groupsOf();
  setHTML('node-groups', hasGroups() ? `<div class="seg">${[{ key: null, label: t('common.all'), n: data.nodes.length }, ...gs.map(g => ({ key: g.name, label: g.name || t('node.ungrouped'), n: g.n }))]
    .map(g => `<button data-act="node.group" data-id="${g.key === null ? '*' : esc(g.key)}" class="${g.key === groupF ? 'active' : ''}">${esc(g.label)} <span class="seg-n">${g.n}</span></button>`).join('')}</div>` : '');
}

// 已经删掉、但还没收到下线通知的服务器:列表里没有它们那一行了,单独提示(主机一直在重试,删除 7 天后还没送到就自动停止)。
// 每台后面一个「不再通知」:管理员确认那台已经停掉 / 销毁时用,点了先说清后果(审计 A4)。
function renderDecomGone() {
  const gone = data.decommissions || [];
  setHTML('decom-gone', gone.length && !isNodeView()
    ? `<p class="hint warn-text decom-gone">${esc(t('node.decomPendingGone2'))} ${gone.map(d =>
      `<span class="decom-item"><b>${esc(d.name)}</b> <span class="muted" title="${esc(trErr(d.lastError || '—'))}">${esc(t('node.decomTries', { n: d.attempts || 0 }))}</span>` +
      `<button type="button" class="link-btn" data-act="node.decomForget" data-id="${d.nodeId}">${esc(t('node.decomForget'))}</button></span>`).join(t('node.sep'))}</p>` : '');
}

// 停用的副机还没收到下线通知:它仍按旧配置为所有用户服务,得让管理员看见
const decomBadge = n => n.decommission
  ? ` <span title="${esc(t('node.decomPendingHelp', { n: n.decommission.attempts || 0, err: trErr(n.decommission.lastError || '—') }))}">${badge(t('node.decomPending'), 'warn')}</span>` : '';

// 副机自己报的记账失败(要处理,红的);主机发现并已经自动对齐的账本回退(不用处理,中性的,留一小时让人知道发生过)
const LEDGER_NOTE_SECS = 3600;
function ledgerBadges(s) {
  let out = '';
  if (s.ledgerFails) out += ` <span title="${esc(t('node.ledgerFailsHelp', { n: s.ledgerFails }))}">${badge(t('node.ledgerFails', { n: s.ledgerFails }), 'danger')}</span>`;
  if (s.ledgerRegressAt && Date.now() / 1000 - s.ledgerRegressAt < LEDGER_NOTE_SECS) {
    out += ` <span title="${esc(t('node.ledgerRegressHelp', { n: s.ledgerRegressUsers || 0, time: fmtRelative(s.ledgerRegressAt) }))}">${badge(t('node.ledgerRegress'))}</span>`;
  }
  return out;
}

// 订阅里的节点地址设成了"域名"(设置 → 订阅):连接地址、自动地址用只对单独选了 IP 版本的线路生效,没填域名的副机不进订阅
const subByDomain = () => String((state.settings || {}).subServerAddr || '').toLowerCase() === 'domain';

function renderReachBar() { setHTML('reach-bar', reachToolbar(isNodeView())); }
function renderUpdateBar() { setHTML('upd-bar', updateButton(isNodeView())); }

// ---- 流量额度与到期(后端 web/node_quota.go)----
// 额度按这台服务器数据面的真实上下行算(含经它的中转,不乘倍率)。用完或到期:默认把这台停用(quota.autoOff),
// 关了「自动停用」的、主机自己那台改成只停代理服务(n.suspended);重置、加额度、续期后自己恢复。
const quotaSet = q => !!q && (q.volume > 0 || q.expiry > 0);
const quotaPct = q => (q && q.volume > 0 ? Math.min(100, Math.floor(q.used * 100 / q.volume)) : null);
// 额度写成整数 GB / TB 时不带小数(500 GB 不写成 500.00 GB)
const volText = v => { const s = fmtBytes(v, 2); return s.replace(/\.00(?= )/, '').replace(/(\.\d)0(?= )/, '$1'); };
// 用量:GB 及以下留一位小数,TB 以上留两位(1.46 TB 写成 1.5 TB 会像已经顶到 1.5 TB 的额度),都去掉尾零
const useText = v => { const s = fmtBytes(v, 2); return (/ (TB|PB)$/.test(s) ? s : fmtBytes(v, 1)).replace(/\.0+(?= )/, '').replace(/(\.\d)0(?= )/, '$1'); };
// 行里的「已用 / 额度」:两边单位一样时只写一次(412.6 / 500 GB),列窄也放得下;不一样的照常各写各的(812 MB / 500 GB)
const pairText = (used, vol) => { const a = useText(used), b = volText(vol), ua = a.split(' ')[1], ub = b.split(' ')[1]; return `${ua === ub ? a.split(' ')[0] : a} / ${b}`; };
// 恢复的条件一句话:到期的要续期;流量用完的看有没有周期重置
const quotaThen = q => t(q.state === 'expired' ? 'nq.then.renew' : (q.resetMode && q.nextReset ? 'nq.then.reset' : 'nq.then.add'), { date: fmtDay(q.nextReset) });
const quotaWhy = q => t(q.state === 'expired' ? 'nq.why.expired' : 'nq.why.traffic');
// 状态一格里的小字:为什么被拦着、什么时候恢复
function quotaNote(n) {
  const q = n.quota;
  // 不截断:什么时候恢复正是要看的那半句(状态一格窄,折成两行)
  if (!q || !q.state) return n.suspended ? `<div class="sub-cell warn-text nq-note">${esc(t('nq.heldByMaster'))}</div>` : '';
  return `<div class="sub-cell warn-text nq-note">${esc(quotaWhy(q))}${q.autoOff ? esc(t('nq.autoOffTail')) : ''} · ${esc(quotaThen(q))}</div>`;
}
const heldBadge = n => (n.suspended ? ' ' + badge(t('nq.held'), 'danger') : '');
// 名称一格里的用量条:设了额度或到期时间才有;点它打开编辑框里的那一段
function quotaLine(n) {
  const q = n.quota;
  if (!quotaSet(q)) return '';
  let cls = '';
  const parts = [], tip = [];
  if (q.volume > 0) {
    const pct = quotaPct(q);
    cls = q.state === 'traffic' || pct >= 100 ? 'full' : pct >= 80 ? 'warn' : '';
    parts.push(`<span class="nq-meter"><span class="nq-bar"><i style="width:${pct}%"></i></span><span class="nq-txt">${esc(pairText(q.used, q.volume))}</span></span>`);
    tip.push(t('nq.tip.used', { used: useText(q.used), up: useText(q.up), down: useText(q.down), pct }));
    if (q.resetMode && q.nextReset) tip.push(t('nq.nextAt', { date: fmtDay(q.nextReset) }));
  }
  if (q.expiry > 0) {
    const d = daysLeft(q.expiry);
    if (d <= 0) cls = 'full'; else if (d <= 7 && cls !== 'full') cls = 'warn';
    parts.push(`<span class="nq-exp">${esc(d <= 0 ? t('nq.why.expired') : d <= 30 ? t('nq.expIn', { n: d }) : t('nq.expAt', { date: fmtDay(q.expiry) }))}</span>`);
    tip.push(t('nq.expAt', { date: fmtDay(q.expiry) }));
  }
  if (q.volume > 0 && !q.tracked) tip.push(t('nq.notTracked'));
  tip.push(t('nq.tip.open'));
  return `<button type="button" class="nq ${cls}" data-act="node.quota" data-id="${n.id}" title="${esc(tip.join('\n'))}">${parts.join('')}</button>`;
}

// 副机视角:自己是"本机",主机那行标"主机 · 最近同步",其它副机标"主机管理";副机不探测别的机器。
// 第一个标签是主机容灾里的角色(主机 · 本机 / 备用 N / 副机 / 原主机 · 失联),点开是小卡片(见 ha.js)
function statusCell(n) {
  const chip = roleChip(n, data);
  if (n.isLocal) return (chip || badge(t('node.local'), 'primary')) + heldBadge(n) + (n.suspended ? quotaNote(n) : '');
  if (isNodeView()) {
    if (n.id === data.masterId) return `${chip || badge(t('role.master'), 'primary')}${data.appliedAt ? ` <span class="muted small">${t('node.lastSync')} ${fmtRelative(Number(data.appliedAt))}</span>` : ''}`;
    return chip || badge(t('node.byMaster'));
  }
  if (!n.enabled) return chip + badge(t('common.disabled')) + decomBadge(n) + (n.quota && n.quota.autoOff ? quotaNote(n) : '');
  const s = n.status;
  if (!s) return chip + badge(t('node.pending'), 'warn');
  // 在线但有话要说(配置推不下去、数据面没应用成功、记账出问题):这台机器并没有离线,但管理员必须看见。
  // 第二行小字:有话要说就写原因(黄),否则是版本号 + 主机名
  if (s.ok) {
    const meta = [s.version ? 'v' + s.version : '', s.hostname || ''].filter(Boolean).join(' · ');
    return `${chip}${badge(t('common.online'), 'ok')}${n.light ? ' ' + badge(t('node.lightBadge')) : ''}${heldBadge(n)}${s.versionMismatch ? ' ' + badge(t('node.versionMismatch'), 'warn') : ''}${s.noConnFails ? ` <span title="${esc(t('node.noConnFailsHelp'))}">${badge(t('node.noConnFails'))}</span>` : ''}${ledgerBadges(s)}${s.error
      ? `<div class="sub-cell ellip warn-text" title="${esc(trErr(s.error))}">${esc(shortErr(s.error))}</div>`
      : n.suspended ? quotaNote(n)
      : (meta ? `<div class="sub-cell ellip" title="${esc(meta)}">${esc(meta)}</div>` : '')}`;
  }
  return `${chip}${badge(t('common.offline'), 'danger')}<div class="sub-cell ellip" title="${esc(trErr(s.error || ''))}">${esc(shortErr(s.error))}${s.lastSeen ? ` · ${t('node.lastSeen')} ${fmtRelative(s.lastSeen)}` : ''}</div>`;
}

// 副机报错原文是 Go 的网络错误,又长又带完整 URL(列表里会把表格撑出横向滚动条)。
// 这里只显示原因,完整内容留在 title 里。
function shortErr(raw) {
  const e = trErr(String(raw || ''));
  if (!e) return t('node.errUnknown');
  // 用整词匹配状态码:端口 4031、IP 段里都可能出现 "403" 这三个字
  const map = [
    [/context deadline exceeded|timeout/, 'node.errTimeout'],
    [/connection refused/, 'node.errRefused'],
    [/no such host|dns/, 'node.errDns'],
    [/指纹|fingerprint/, 'node.errFp'],
    [/certificate|x509/, 'node.errCert'],
    [/\b40[13]\b/, 'node.errToken'],
  ];
  for (const [re, key] of map) if (re.test(e.toLowerCase())) return t(key);
  const tail = e.split(': ').pop().trim();
  return tail.length > 48 ? tail.slice(0, 48) + '…' : tail;
}

function syncCell(n) {
  if (n.isLocal) return '—';
  if (isNodeView()) return n.id === data.masterId && data.appliedAt ? badge(t('node.synced'), 'ok') : '—';
  const s = n.status || {};
  if (!s.ok) return '—';
  // 时间显示"最后一次联系"(每 5 秒一轮)。推送只在配置真的变了才发,拿它当时间会让人以为同步停了。
  const push = s.lastPush ? `${t('node.pushedAt')} ${fmtRelative(s.lastPush)}` : t('node.neverPushed');
  return (s.synced ? badge(t('node.synced'), 'ok') : badge(t('node.unsynced'), 'warn')) +
    (s.lastSeen ? ` <span class="muted small" title="${esc(push)}">${fmtRelative(s.lastSeen)}</span>` : '');
}

// 重载失败:线上还是旧配置,要在这一行里看得见
const reloadBadge = err => err ? ` <span class="badge danger" title="${esc(err)}">${t('node.reloadFailed')}</span>` : '';

// 证书自动续期在失败:红色徽标,悬停看是哪张、为什么(副机一般没配通知,以前只看得到锁后面的天数)
function certFailBadge(n) {
  let list = [];
  try { list = Array.isArray(n.certs) ? n.certs : (n.certs ? JSON.parse(n.certs) : []); } catch { list = []; }
  const bad = list.filter(c => c.autoRenew && c.renewErr);
  if (!bad.length) return '';
  const why = bad.map(c => `${c.name}: ${trErr(c.renewErr)}`).join('\n');
  return ` <span class="badge danger" title="${esc(why)}">${t('node.certFail')}</span>`;
}
// 证书剩余天数(正用着的证书里最少的):剩 14 天以内变黄、7 天以内变红
const certDaysText = d => `<span class="${d <= 7 ? 'danger-text' : d <= 14 ? 'warn-text' : ''}" title="${t('cert.daysLeft')}">${esc(t('node.certLeft', { n: d }))}</span>`;

// 磁盘快满 / 满了:数据面那一格的小字里加一段,悬停看明细;不到告警线不占地方
function diskText(d) {
  const lv = diskLevel(d);
  if (!lv) return '';
  const tip = [diskBrief(d), diskHogs(d)].filter(Boolean).join('\n');
  return `<span class="${lv === 'bad' ? 'danger-text' : 'warn-text'}" title="${esc(tip)}">${esc(t('node.diskUsed', { n: diskPct(d) }))}</span>`;
}

// 端口被这台机器上别的程序占着、因此没开的入站(中转入口 / 新线路):红色徽标,悬停看是哪个、被谁占着
function blockedBadge(list) {
  if (!list || !list.length) return '';
  const tip = list.map(b => t('node.blockedItem', {
    what: t(/ ⇄\d+$/.test(b.tag) ? 'node.blockedFw' : 'node.blockedLine'), tag: b.tag, port: b.port, net: (b.net || 'tcp').toUpperCase(),
    by: b.by ? t('node.blockedBy', { by: b.by }) : '',
  })).join('\n') + '\n' + t('node.blockedHelp');
  return ` <span class="badge danger" title="${esc(tip)}">${esc(t('node.blocked', { n: list.length }))}</span>`;
}

// 运行了多久,只写最大的那个单位(小字里放不下「71天 19小时 14分」)
function upShort(sec) {
  const s = Number(sec) || 0;
  if (s >= 86400) return t('node.upD', { n: Math.floor(s / 86400) });
  if (s >= 3600) return t('node.upH', { n: Math.floor(s / 3600) });
  return t('node.upM', { n: Math.max(1, Math.floor(s / 60)) });
}

// 数据面一格:第一行状态徽标(+ 要处理的问题),第二行小字是运行时长、证书剩余天数、磁盘
// 防火墙那一页的事(规则没落下去、端口没放行成)在这一行也点一下:徽标带原因,点了去防火墙页
function fwBadge(f) {
  if (!fwBad(f)) return '';
  return ` <a class="badge warn" href="#/fw" title="${esc(f.error ? trErr(f.error) : t('fw.d.rules.noengine'))}">${esc(t('node.fwBad'))}</a>`;
}

// 这台自己的 Reality 握手目标连不上了(每台自己看护,连续两次没过才报):这台上的 Reality 线路这时连不上
function realityBadge(n, code) {
  if (!code || !n.realityMode) return '';
  return ` <button type="button" class="badge danger" data-act="node.reality" data-id="${n.id}" title="${esc(t('rt.badTip', { site: n.realitySite || '', why: realityWhy(code) }))}">${esc(t('rt.bad'))}</button>`;
}

function coreCell(n) {
  const sub = parts => { const p = parts.filter(Boolean); return p.length ? `<div class="sub-cell">${p.join(' · ')}</div>` : ''; };
  if (n.isLocal) {
    const rl = state.status.reload || {};
    return badge(state.status.coreRunning ? t('dash.running') : t('dash.stopped'), state.status.coreRunning ? 'ok' : 'danger')
      + reloadBadge(rl.at && !rl.ok ? `${trErr(rl.op)}: ${trErr(rl.error)}` : '') + certFailBadge(n) + blockedBadge(state.status.blocked) + fwBadge(state.status.fw) + realityBadge(n, state.status.realityError)
      + sub([diskText(state.status.disk)]);
  }
  const s = n.status || {};
  if (!s.ok) return '—';
  return badge(s.coreRunning ? t('dash.running') : t('dash.stopped'), s.coreRunning ? 'ok' : 'danger')
    + reloadBadge(s.reloadError) + certFailBadge(n) + blockedBadge(s.blocked) + fwBadge(s.fw) + realityBadge(n, s.realityError)
    + sub([s.uptime ? `<span title="${esc(fmtDuration(s.uptime))}">${esc(upShort(s.uptime))}</span>` : '', s.certDays !== undefined ? certDaysText(s.certDays) : '', diskText(s.disk)]);
}

function actionsCell(n) {
  if (isNodeView()) return '';
  // 更多菜单里的项:一项一个按钮;容灾等以后加的操作也往这里放
  const more = [
    `<button data-act="node.quota" data-id="${n.id}">${t('nq.menu')}</button>`, // 没设过额度的服务器行里没有用量条,入口在这里(和编辑框里是同一段)
    n.isLocal || !n.enabled ? '' : `<button data-act="node.push" data-id="${n.id}">${t('node.push')}</button>`,
    n.isLocal || !n.certFp ? '' : `<button data-act="node.resetCert" data-id="${n.id}" title="${esc(n.certFp)}">${t('node.resetCert')}</button>`,
    n.isLocal || n.enabled ? `<button data-act="node.reality" data-id="${n.id}">${t('rt.menu')}</button>` : '', // 这台自己的 Reality 握手目标(邻居站点 / 自己的域名)
    n.isLocal || n.enabled ? `<button data-act="node.diskClean" data-id="${n.id}">${t('node.diskClean')}</button>` : '',
    haMenuItems(n),
    n.isLocal ? '' : `<hr><button class="danger" data-act="node.del" data-id="${n.id}">${t('common.delete')}</button>`,
  ].filter(Boolean);
  return `<button class="btn sm" data-act="node.test" data-id="${n.id}">${t('common.test')}</button>
        <button class="btn sm" data-act="node.edit" data-id="${n.id}">${t('common.edit')}</button>
        ${more.length ? `<details class="menu"><summary class="btn sm">${t('common.more')}</summary><div class="menu-list">${more.join('').replace(/^<hr>/, '')}</div></details>` : ''}`;
}

// 「只看异常」的口径(和概况「需要处理」同一份,见 issues.js):离线、数据面停止、重载失败、下线通知未送达、记账失败、
// 未同步超过 30 秒、版本不一致;再加上大陆连通不通 / 部分不通、证书有问题、IPv6 入站不通(有检测结果时)
function nodeBad(n) {
  // 被流量额度 / 到期停下来的不算异常:那是自己设的规则到点生效(行里照样标着「已停止服务」「停用」和原因)
  if (!n.isLocal && nodeIssues(n, { unsyncedFor: trackUnsynced(unsyncedSince, data.nodes)(n.name), now: data.now || Date.now() / 1000 }).length) return true;
  if (n.isLocal) {
    const rl = state.status.reload || {};
    if ((rl.at && !rl.ok) || !state.status.coreRunning) return true;
  }

  // 设置里取消了巡检的服务器:单独测出来的结果只在那一格看,不算异常
  if (!reachSkipped(n.id)) {
    const r = ((reach && reach.results) || []).find(x => x.nodeId === n.id);
    if (r && isBad(r.verdict)) return true;
    const v6 = v6Of(n.id);
    if (v6 && (v6.state === 'down' || v6.state === 'cndown')) return true;
  }
  if (n.realityMode && (n.isLocal ? state.status.realityError : (n.status || {}).realityError)) return true;
  if ((state.status.certAlerts || []).some(a => (a.nodeId || 0) === (n.isLocal ? 0 : n.id))) return true;
  return certFailBadge(n) !== '';
}
function visibleNodes() {
  return data.nodes.filter(n => matches(query, n.name, n.domain, n.addr, n.publicIp, n.publicIp6, n.group)
    && (groupF === null || (n.group || '').trim() === groupF) && (!onlyBad || nodeBad(n)));
}

// 探测到的 IPv4 / IPv6(publicIp 有 IPv4 时是 IPv4,老版本副机在纯 IPv6 机器上报的是 v6)
const isV4 = s => /^\d{1,3}(\.\d{1,3}){3}$/.test(s);
function detected(n) {
  const pub = (n.publicIp || '').trim(), pub6 = (n.publicIp6 || '').trim();
  return { v4: isV4(pub) ? pub : '', v6: pub6.includes(':') ? pub6 : (pub.includes(':') ? pub : '') };
}
// 连接地址留空时订阅里用哪个(与后端 model.AutoIP 一致):选 IPv6 优先 v6,否则优先 v4;选的那个没有就用另一个
function autoAddr(n, fam = n.addrFamily) {
  const { v4, v6 } = detected(n);
  if (v6 && (fam === 'v6' || !v4)) return { ip: v6, fam: 'v6' };
  return v4 ? { ip: v4, fam: 'v4' } : { ip: '', fam: '' };
}
const detectedText = n => { const d = detected(n); return t('node.detected', { v4: d.v4 || t('node.none'), v6: d.v6 || t('node.none') }); };

// 地址一格:订阅里用的那个地址;手填的标"手动",自动的标出 IPv6、或选了 IPv6 却没有 IPv6(小字)。悬停看探测到的两个地址
function addrCell(n) {
  const auto = autoAddr(n);
  const addr = n.addr || auto.ip;
  if (!addr) return '<span class="muted">—</span>';
  const tag = n.addr ? t('node.addrManual')
    : n.addrFamily === 'v6' && auto.fam === 'v4' ? t('node.v6Fallback')
    : auto.fam === 'v6' ? 'IPv6' : '';
  // IPv4 不从中间折;IPv6 太长时只在冒号后折行
  const ip = addr.includes(':') ? esc(addr).replace(/:/g, ':<wbr>') : `<span class="nowrap">${esc(addr)}</span>`;
  return `<span class="mono" title="${esc(detectedText(n))}">${ip}</span>${tag ? `<div class="sub-cell">${esc(tag)}</div>` : ''}`;
}

function renderRows() {
  const body = document.getElementById('nodes-body');
  if (!body) return;
  const rows = visibleNodes();
  const cnt = document.getElementById('node-count');
  if (cnt) cnt.textContent = `${rows.length} / ${data.nodes.length}`;
  if (!rows.length) { setHTML(body, `<tr><td colspan="8">${empty(onlyBad && data.nodes.length ? t('node.noBad') : undefined)}</td></tr>`); return; }
  // 名称一格:名字 + 倍率,下面一行小字是域名(每行都写一遍 API 地址太吵:它在编辑框里,悬停名字也看得到)
  const row = n => {
    const s = n.status || {};
    const domain = n.domain || (n.isLocal ? state.settings.webDomain || '' : '');
    return `<tr>
      <td class="primary-cell"><span class="node-name" title="${esc(n.apiUrl && !isNodeView() ? n.apiUrl : n.name)}">${esc(n.name)}</span>${n.ratio && n.ratio !== 1 ? ' ' + badge('×' + n.ratio) : ''}${n.apiUrl && !isNodeView() && isPlain(n.apiUrl) ? ` <span title="${esc(t('node.plainHelp'))}">${badge(t('node.plain'), 'warn')}</span>` : ''}${domain ? `<div class="sub-cell ellip" title="${esc(domain)}">${esc(domain)}</div>` : ''}${isNodeView() ? '' : quotaLine(n)}</td>
      <td class="c-addr">${addrCell(n)}</td>
      <td>${statusCell(n)}</td>
      <td class="reach-td c-reach">${reachCell(n, isNodeView())}</td>
      <td class="c-sync c-p3">${syncCell(n)}</td>
      <td class="c-core">${coreCell(n)}</td>
      <td class="num c-online c-p3">${n.isLocal ? (state.status.onlineUsers ?? '—') : (s.ok ? s.onlineUsers : '—')}</td>
      <td class="actions c-act">${actionsCell(n)}</td></tr>`;
  };
  // 看全部、又有分组时按组分段(组名一行,下面是这一组的服务器);筛了某一组、或没人填分组就平铺
  let html;
  if (groupF === null && hasGroups()) {
    html = groupsOf().map(g => {
      const list = rows.filter(n => (n.group || '').trim() === g.name);
      // 组名后面一支笔:改组名(整组一起改;名字是自己起的,不是预设的地区)。未分组没有名字可改
      const rename = g.name && !isNodeView() ? ` <button class="btn xs ghost grp-rename" data-act="node.groupRename" data-id="${esc(g.name)}" title="${esc(t('node.groupRename'))}" aria-label="${esc(t('node.groupRename'))}"><i class="i i-pencil"></i></button>` : '';
      return list.length ? `<tr class="grp-row"><td colspan="8">${esc(g.name || t('node.ungrouped'))} <span class="muted">${list.length}</span>${rename}</td></tr>` + list.map(row).join('') : '';
    }).join('');
  } else html = rows.map(row).join('');
  // 每 5 秒刷新一次:内容没变就不动 DOM(整表重画会让鼠标下的按钮、提示闪一下)
  setHTML(body, html);
  renderGroups();
}

// 编辑框里「流量额度与到期」那一段。三项设置一排(总流量 / 重置周期 / 到期时间),下面是「用完或到期后自动停用」的开关 ——
// 开和关各是什么后果写在开关底下,随开关换(关着时要提醒:同步本身还会消耗流量)。已经有用量的,段首一行用量条。
// 正被拦着的(用完 / 到期),最上面一句话说清现在怎样、怎么恢复。
const expiryDate = ts => (ts ? new Date(ts * 1000).toISOString().slice(0, 10) : '');
// 「每月 [ ] 日」「每 [ ] 天」这类句子里嵌一个输入框:译文里用 {input} 占位
const withInput = (key, input) => { const [a, b = ''] = t(key).split('{input}'); return `${a ? `<span>${esc(a)}</span>` : ''}${input}${b ? `<span>${esc(b)}</span>` : ''}`; };
function quotaSection(n) {
  const q = n.quota || {};
  const mode = q.resetMode || '';
  const alert = q.state ? `<div class="alert-bar nq-alert"><span>${esc(t(q.autoOff ? 'nq.alert.off' : 'nq.alert.hold', { why: quotaWhy(q) }))} ${esc(t(q.state === 'expired' ? 'nq.alert.renew' : (q.resetMode && q.nextReset ? 'nq.alert.reset' : 'nq.alert.add'), { date: fmtDay(q.nextReset) }))}</span></div>` : '';
  const pct = quotaPct(q);
  const usage = q.tracked || q.used > 0 ? `<div class="nq-use">
      ${q.volume > 0 ? `<span class="nq-bar ${q.state === 'traffic' || pct >= 100 ? 'full' : pct >= 80 ? 'warn' : ''}"><i style="width:${pct}%"></i></span>` : ''}
      <span class="nq-use-txt">${esc(q.volume > 0 ? t('nq.usedOf', { used: useText(q.used), total: volText(q.volume), pct }) : t('nq.used', { used: useText(q.used) }))}<span class="muted"> · ${esc(t('nq.updown', { up: useText(q.up), down: useText(q.down) }))}${q.periodStart ? ' · ' + esc(t('nq.since', { date: fmtDay(q.periodStart) })) : ''}</span></span>
      ${n.id && q.used > 0 ? `<button type="button" class="btn sm" data-act="node.quotaReset" data-id="${n.id}">${esc(t('nq.reset'))}</button>` : ''}
    </div>` : '';
  const old = n.id && !n.isLocal && n.status && n.status.ok && !q.tracked && verLess(n.status.version, '0.8.0');
  return `<h3 class="form-sec" id="nq-sec">${esc(t('nq.sec'))}</h3>
    ${alert}${usage}
    <div class="nq-grid">
      ${field(t('nq.vol'), `<input id="f-qvol" type="number" min="0" step="any" value="${gbValue(q.volume)}">`, t('nq.volHelp'))}
      ${fieldBox(t('nq.cycle'), `<div class="nq-cycle"><select id="f-qmode"><option value="">${esc(t('nq.mode.none'))}</option><option value="month" ${mode === 'month' ? 'selected' : ''}>${esc(t('nq.mode.month'))}</option><option value="days" ${mode === 'days' ? 'selected' : ''}>${esc(t('nq.mode.days'))}</option></select>
        <span class="nq-cyc" data-mode="month">${withInput('nq.monthOn', `<input id="f-qday" type="number" min="1" max="31" value="${q.resetDay || 1}">`)}</span>
        <span class="nq-cyc" data-mode="days">${withInput('nq.daysEvery', `<input id="f-qdays" type="number" min="1" max="3650" value="${q.resetDays || 30}">`)}</span></div>
        <span class="help xp" id="f-qcycle-help"></span>`)}
      ${field(t('nq.exp'), `<input id="f-qexp" type="date" value="${expiryDate(q.expiry)}">`, t('nq.expHelp'))}
    </div>
    ${old ? `<p class="hint warn-text">${esc(t('nq.notTracked'))}</p>` : ''}
    ${n.isLocal ? `<p class="hint xp">${esc(t('nq.localHelp'))}</p>`
    : `<label class="sw-row nq-auto"><div><b>${esc(t('nq.auto'))}</b><small class="xp" id="f-qauto-help"></small></div><span class="switch"><input type="checkbox" id="f-qauto" ${q.autoDisable === false ? '' : 'checked'}><span></span></span></label>`}`;
}
// 版本号比大小(只比点分的数字;解析不出来的当不小于)
function verLess(a, b) {
  const pa = String(a || '').split('.').map(Number), pb = String(b).split('.').map(Number);
  if (pa.some(x => !Number.isFinite(x))) return false;
  for (let i = 0; i < 3; i++) { if ((pa[i] || 0) !== (pb[i] || 0)) return (pa[i] || 0) < (pb[i] || 0); }
  return false;
}
// 表单里的额度设置(和后端 nodeQuotaReq 同一份字段);到期按那一天的 23:59:59 算(和用户的到期时间同一个算法)
function readQuota(n) {
  const mode = fv('f-qmode'), exp = fv('f-qexp');
  const out = {
    volume: gbBytes(fv('f-qvol') || 0), resetMode: mode,
    resetDays: mode === 'days' ? Number(fv('f-qdays')) || 0 : 0, resetDay: mode === 'month' ? Number(fv('f-qday')) || 0 : 0,
    expiry: exp ? Math.floor(new Date(exp + 'T23:59:59').getTime() / 1000) : 0,
  };
  if (!n.isLocal) out.autoDisable = fchk('f-qauto');
  return out;
}
// 和原来的比:没动过就不带(不带就不改,也不多记一笔审计)。到期只比到天:原来存的就是那天的 23:59:59
function quotaChanged(n, v) {
  const q = n.quota || {};
  return v.volume !== (q.volume || 0) || v.resetMode !== (q.resetMode || '') || v.resetDays !== (q.resetDays || 0) || v.resetDay !== (q.resetDay || 0)
    || fv('f-qexp') !== expiryDate(q.expiry) || (!n.isLocal && v.autoDisable !== (q.autoDisable !== false));
}
function bindQuota(n) {
  const q = n.quota || {};
  const sync = () => {
    const mode = fv('f-qmode');
    document.querySelectorAll('.nq-cyc').forEach(el => { el.hidden = el.dataset.mode !== mode; });
    const same = mode === (q.resetMode || '') && (mode !== 'days' || Number(fv('f-qdays')) === q.resetDays) && (mode !== 'month' || Number(fv('f-qday')) === q.resetDay);
    document.getElementById('f-qcycle-help').textContent = !mode ? t('nq.cycleNone')
      : same && q.nextReset ? t('nq.nextAt', { date: fmtDay(q.nextReset) }) : t(mode === 'month' ? 'nq.cycleMonth' : 'nq.cycleDays');
    const auto = document.getElementById('f-qauto'), help = document.getElementById('f-qauto-help');
    if (auto && help) { help.textContent = t(auto.checked ? 'nq.autoOn' : 'nq.autoOff'); help.classList.toggle('warn-text', !auto.checked); }
  };
  for (const id of ['f-qmode', 'f-qdays', 'f-qday', 'f-qauto']) { const el = document.getElementById(id); if (el) el.addEventListener(el.type === 'checkbox' || el.tagName === 'SELECT' ? 'change' : 'input', sync); }
  sync();
}

// 新增 / 编辑服务器。从上到下四段,每段回答一件事:
//   这台叫什么、归哪一组、流量怎么算 → 怎么连上它的面板(副机才有)→ 订阅里给用户哪个地址 → 流量额度与到期
// 开关(跳过证书校验、自动停用、启用)各占一整行、带一句说明,跟着它管的那一段:不再是表单末尾并排的小勾选框
// focus = 'quota':从行里的用量条点进来,打开后滚到额度那一段
function editNode(id, focus) {
  const n = id ? data.nodes.find(x => x.id === id) : { enabled: true, insecure: true };
  const byDomain = subByDomain();
  const famHelp = [t('node.addrFamHelp'), id ? keep(detectedText(n)) : '', byDomain ? keep(t('node.addrDnsHelp')) : '']; // 探测到的地址、订阅用域名时的提醒:一直显示
  const link = n.isLocal ? '' : `
    <h3 class="form-sec">${t('node.sec.link')}</h3>
    <div class="nd-link">
      <div>${field(t('node.apiUrl'), `<input id="f-api" value="${esc(n.apiUrl || '')}" placeholder="https://tw.example.com:2053/app/">`, t('node.apiUrlHelp'))}<p class="hint warn-text" id="f-api-plain" ${isPlain(n.apiUrl) ? '' : 'hidden'}>${esc(t('node.plainHelp'))}</p></div>
      ${field(t('node.token'), `<input id="f-token" type="password" autocomplete="off" placeholder="${n.hasToken ? t('node.tokenKeep') : ''}">`, t('node.tokenHelp'))}
      ${switchRow('f-insecure', t('node.insecure'), n.insecure !== false, t('node.insecureHelp'))}
      ${switchRow('f-light', t('node.light'), !!n.light, t('node.lightHelp'))}
    </div>`;
  openModal(id ? t('node.edit') : t('node.add'), `
    <div class="nd-form">
      <div class="nd-top">
        ${field(t('common.name'), `<input id="f-name" value="${esc(n.name || '')}" placeholder="台湾">`, t('node.nameHelp'))}
        ${field(t('node.group'), `<input id="f-group" list="f-group-list" maxlength="24" value="${esc(n.group || '')}" placeholder="${esc(t('node.groupPh'))}"><datalist id="f-group-list">${groupsOf().filter(g => g.name).map(g => `<option value="${esc(g.name)}">`).join('')}</datalist>`, t('node.groupShort'))}
        ${field(t('node.ratio'), `<input id="f-ratio" type="number" min="0" max="100" step="0.1" value="${n.ratio || 1}">`, t('node.ratioShort'))}
        ${field(t('common.sort'), `<input id="f-sort" type="number" value="${n.sort || 0}">`)}
      </div>
      ${link}
      <h3 class="form-sec">${t('node.sec.addr')}</h3>
      <div class="form-grid cols-2">
        ${field(t('node.domain'), `<input id="f-domain" value="${esc(n.domain || '')}" placeholder="tw.example.com">`, [t('node.domainHelp'), byDomain ? keep(t('node.domainDnsHelp')) : ''])}
        ${fieldBox(t('node.addr'), `<div class="nd-addr"><input id="f-addr" value="${esc(n.addr || '')}" placeholder="${esc(autoAddr(n).ip || t('node.addrAuto'))}">
          <select id="f-family" title="${esc(t('node.familyHelp') + (byDomain ? ' ' + t('node.familyDnsHelp') : ''))}"><option value="">${t('node.famAuto4')}</option><option value="v6" ${n.addrFamily === 'v6' ? 'selected' : ''}>${t('node.famAuto6')}</option></select></div>`, famHelp)}
      </div>
      ${quotaSection(n)}
      ${n.isLocal ? '' : `<div class="nd-enabled">${switchRow('f-enabled', t('common.enabled'), n.enabled !== false, n.quota && n.quota.autoOff ? keep(t('nq.enabledAutoOff')) : t('node.enabledHelp'))}</div>`}
    </div>`, async () => {
    const body = {
      name: fv('f-name').trim(), domain: fv('f-domain').trim(), sort: Number(fv('f-sort')) || 0,
      addr: fv('f-addr').trim(), addrFamily: fv('f-family'), ratio: Number(fv('f-ratio')) || 1, group: fv('f-group').trim(),
      apiUrl: n.isLocal ? '' : fv('f-api').trim(), token: n.isLocal ? '' : fv('f-token'),
      insecure: n.isLocal ? false : fchk('f-insecure'), light: n.isLocal ? false : fchk('f-light'), enabled: n.isLocal ? true : fchk('f-enabled'),
    };
    const quota = readQuota(n);
    if (id ? quotaChanged(n, quota) : (quota.volume > 0 || quota.expiry > 0 || quota.resetMode)) body.quota = quota; // 额度和服务器一起存(同一笔);没动就不带
    const r = id ? await put('nodes/' + id, body, SLOW) : await post('nodes', body); // 停用时主机要先给它推空用户表
    await load('settings', 'nodes'); // 线路编辑器里的"部署到服务器"依赖 state.nodes
    toast(t('set.saved'), 'ok');
    render(document.getElementById('page'));
    if (r && r.decommissionError) notice(t('node.decomFailTitle'), t('node.decomFail', { name: body.name, err: trErr(r.decommissionError) }));
    // 额度一改就判:调低到已用以下(或者已经到期)的,保存完这台已经按设置被拦下 —— 说一声,免得人以为还在用
    else if (body.quota && r && (r.suspended || (body.enabled && r.enabled === false))) notice(t('nq.savedTitle'), t(r.suspended ? 'nq.savedHeld' : 'nq.savedOff', { name: body.name }));
  }, { wide: true });
  bindQuota(n);
  // 从用量条点进来:滚到额度那一段、光标落在总流量上。要排在弹窗自己「聚焦第一个输入框」之后(那一下会把内容滚回顶上)
  if (focus === 'quota') setTimeout(() => { const sec = document.getElementById('nq-sec'), v = document.getElementById('f-qvol'); if (sec && v) { v.focus({ preventScroll: true }); sec.scrollIntoView({ block: 'start' }); } }, 90);
  const api = document.getElementById('f-api');
  if (api) api.addEventListener('input', () => { document.getElementById('f-api-plain').hidden = !isPlain(api.value); });
  // 换了地址族,连接地址框的灰字跟着换成会用的那个地址
  document.getElementById('f-family').addEventListener('change', e => {
    document.getElementById('f-addr').placeholder = autoAddr(n, e.target.value).ip || t('node.addrAuto');
  });
}

// 必须让人看见的结果(下线通知没发到、线路被一并停用):弹窗,不用两秒多就消失的 toast。等当前弹窗关掉再开
const notice = (title, msg) => setTimeout(() => confirm(msg, { title, okText: t('node.ack'), notice: true }), 0);

// 副机 API 地址是 http:// 时,令牌与用户凭据走明文:不拦,但要看得见
const isPlain = url => /^http:\/\//i.test(String(url || '').trim());

registerActions({
  'node.group': id => { groupF = id === '*' ? null : id; renderRows(); },
  'node.groupRename': from => {
    openModal(t('node.groupRename'), `<div class="form-grid">${field(t('node.groupNew'), `<input id="f-gname" maxlength="24" value="${esc(from)}">`, keep(t('node.groupRenameHelp', { n: data.nodes.filter(n => (n.group || '').trim() === from).length })))}</div>`, async () => {
      const to = fv('f-gname').trim();
      if (to !== from) await post('nodes/group', { from, to });
      if (groupF === from) groupF = to || null;
      await load('nodes');
      toast(t('set.saved'), 'ok');
      render(document.getElementById('page'));
    });
  },
  'node.add': () => editNode(null),
  'node.edit': id => editNode(Number(id)),
  'node.quota': id => editNode(Number(id), 'quota'),
  // 重置用量:点第一下按钮变成「确认清零」,4 秒内再点才执行(不弹确认框 —— 确认框和编辑框是同一个弹窗,一弹就把填了一半的表单顶掉了)。
  // 清完按新的数据把编辑框重新打开在这一段:看得到用量归零、这台恢复没有
  'node.quotaReset': async (id, btn) => {
    if (btn.dataset.armed !== '1') {
      btn.dataset.armed = '1'; btn.textContent = t('nq.resetSure'); btn.classList.add('danger');
      setTimeout(() => { if (btn.isConnected && btn.dataset.armed === '1' && !btn.disabled) { btn.dataset.armed = ''; btn.textContent = t('nq.reset'); btn.classList.remove('danger'); } }, 4000);
      return;
    }
    btn.disabled = true;
    try {
      await post(`nodes/${id}/quota/reset`, undefined, SLOW);
      closeModal();
      await load('nodes');
      await render(document.getElementById('page'));
      toast(t('nq.resetDone'), 'ok');
      editNode(Number(id), 'quota');
    } catch (e) { toast(e.message, 'err'); btn.disabled = false; }
  },
  'node.test': async (id, btn) => {
    btn.disabled = true;
    try {
      const r = await post(`nodes/${id}/test`, undefined, SLOW);
      if (r.ok) toast(t('node.testOk', { v: r.version || '', core: r.coreRunning ? t('dash.running') : t('dash.stopped') }), 'ok');
      else toast(trErr(r.error), 'err');
    } catch (e) { toast(e.message, 'err'); }
    finally { btn.disabled = false; }
  },
  'node.diskClean': id => openDiskClean(Number(id)),
  'node.reality': id => { const n = data.nodes.find(x => x.id === Number(id)); if (n) openNodeReality(n); },
  'node.push': async (id, btn) => {
    btn.disabled = true;
    try { await post(`nodes/${id}/push`, undefined, SLOW); toast(t('node.pushed'), 'ok'); data = await get('nodes'); renderRows(); }
    catch (e) { toast(e.message, 'err'); }
    finally { btn.disabled = false; }
  },
  'node.resetCert': async (id, btn) => {
    if (!await confirm(t('node.resetCertConfirm'), { okText: t('node.resetCert') })) return;
    btn.disabled = true;
    try { await post(`nodes/${id}/resetcert`); toast(t('node.resetCertDone'), 'ok'); data = await get('nodes'); renderRows(); }
    catch (e) { toast(e.message, 'err'); }
    finally { btn.disabled = false; }
  },
  'node.decomForget': async id => {
    const g = (data.decommissions || []).find(x => x.nodeId === Number(id));
    if (!g) return;
    if (!await confirm(t('node.decomForgetBody'), { title: t('node.decomForgetTitle', { name: g.name }), danger: true, okText: t('node.decomForget') })) return;
    try {
      await del('nodes/decommission/' + id);
      await load('nodes'); render(document.getElementById('page')); toast(t('node.decomForgotten', { name: g.name }), 'ok');
    } catch (e) { toast(trErr(e.message), 'err'); }
  },
  'node.del': async id => {
    const n = data.nodes.find(x => x.id === Number(id));
    if (!await confirm(t('node.delConfirm', { name: n.name }), { danger: true, okText: t('common.delete') })) return;
    try {
      const r = await del('nodes/' + id, SLOW); // 主机要先给它推空用户表
      await load('nodes'); render(document.getElementById('page')); toast(t('common.deleted'), 'ok');
      const msgs = [];
      if ((r.disabledLines || []).length) msgs.push(t('node.linesDisabled', { names: r.disabledLines.join(t('node.sep')) }));
      const revoked = [...(r.revokedUsers || []), ...(r.revokedResellers || [])];
      if (revoked.length) msgs.push(t('node.scopeRevoked', { names: revoked.join(t('node.sep')) }));
      if (r.removedFwRules > 0) msgs.push(t('node.fwRulesRemoved', { n: r.removedFwRules }));
      if (r.decommissionError) msgs.push(t('node.decomFail', { name: n.name, err: trErr(r.decommissionError) }));
      if (msgs.length) notice(t(r.decommissionError ? 'node.decomFailTitle' : 'common.deleted'), msgs.join('\n'));
    } catch (e) { toast(e.message, 'err'); }
  },
});

// ---- 清理磁盘 ----
// 先说清会清什么(和运维页同一个任务);装了谷歌云 Ops Agent 的才问要不要一起停用。开始后换成进度框,
// 每 1.5 秒问一次那台的运维任务输出,结束写结果和清理后的占用,刷新列表。
function openDiskClean(id) {
  const n = data.nodes.find(x => x.id === id);
  if (!n) return;
  const d = n.isLocal ? state.status.disk : (n.status || {}).disk;
  const now = d && d.total ? `<p>${esc(t('node.dc.now', { brief: diskBrief(d) }))}${diskHogs(d) ? `<br><span class="muted small">${esc(diskHogs(d))}</span>` : ''}</p>` : '';
  const agent = d && d.opsAgent ? `<label class="field check check-wrap"><input type="checkbox" id="dc-agent"><span>${esc(t('node.dc.opsAgent'))}</span></label>` : '';
  openModal(t('node.dc.title', { name: n.name }), `${now}<p class="hint">${esc(t('node.dc.intro'))}</p>${agent}`, async () => {
    const opsAgent = !!(document.getElementById('dc-agent') || {}).checked;
    await post(`nodes/${id}/disk-clean`, { opsAgent }, SLOW);
    diskCleanProgress(n);
  }, { saveText: t('node.dc.start') });
}

let dcGen = 0;
function diskCleanProgress(n) {
  const gen = ++dcGen;
  openModal(t('node.dc.title', { name: n.name }), `<p id="dc-state">${esc(t('node.dc.running'))}</p><pre class="log" id="dc-log"></pre>`, null, { cancelText: t('common.close'), wide: true });
  const open = () => gen === dcGen && !document.getElementById('modal').hidden && document.getElementById('dc-log');
  const step = async () => {
    if (!open()) return; // 进度框关了、换成别的了
    let st;
    try { st = await get(`nodes/${n.id}/disk-clean`); } catch (e) { st = { error: e.message }; }
    if (!open()) return;
    const log = document.getElementById('dc-log'), head = document.getElementById('dc-state');
    if (st.error) { head.textContent = t('node.dc.failed', { err: st.error }); head.className = 'danger-text'; return; }
    log.textContent = (st.log || []).join('\n');
    log.scrollTop = log.scrollHeight;
    if (st.running) { setTimeout(step, 1500); return; }
    const last = st.last || {};
    head.textContent = last.ok ? t('node.dc.done') + (st.disk && st.disk.total ? ' · ' + t('node.dc.after', { brief: diskBrief(st.disk) }) : '') : t('node.dc.failed', { err: trErr(last.error || '') });
    head.className = last.ok ? 'ok-text' : 'danger-text';
    get('nodes').then(r => { data = r; renderRows(); }).catch(() => {});
  };
  setTimeout(step, 800);
}
