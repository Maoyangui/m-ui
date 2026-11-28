// 大陆连通检测:服务器页的一列、详情抽屉、顶部工具条文案。数据来自 GET reach(主机内存里的最近结果)。
import { get, post } from './api.js';
import { t } from './i18n.js';
import { trErr } from './errmsg.js';
import { esc, fmtRelative, fmtTime, toast, openDrawer, drawerOpen, setHTML, registerActions, badge } from './ui.js';

export let reach = null;            // 最近一次 GET reach 的结果;副机上是 { node: true }
let detailId = 0;                   // 抽屉里正在看的服务器
let onChange = () => {};            // 结果变了之后让服务器页重画这一列

export function setReachListener(fn) { onChange = fn; }

export async function loadReach() {
  try { reach = await get('reach'); } catch { reach = null; }
  return reach;
}
export const reachLoaded = () => reach !== null;

const GROUPS = ['cm', 'ct', 'cu'];
const BAD = new Set(['blocked', 'ipBlocked', 'portBlocked']);
// 结论 → 徽章颜色
const TONE = { ok: 'ok', partial: 'warn', blocked: 'danger', ipBlocked: 'danger', portBlocked: 'danger', abroadDown: 'danger', noProbes: '', error: '', noPort: '' };
// 没有结论、只给原因的几种(服务器列表那一格只写原因,不画三网的小格)
const NO_VERDICT = new Set(['error', 'noProbes', 'noPort']);

export const isBad = v => BAD.has(v) || v === 'partial';
const resultOf = id => ((reach && reach.results) || []).find(r => r.nodeId === id);
const runningFor = id => !!(reach && reach.running && (reach.runningIds || []).includes(id));
// 设置里取消了巡检的服务器(设置 → 大陆连通检测 → 巡检的服务器):不参加定时巡检和「检测大陆连通」,单独点照样能测
export const reachSkipped = id => !!(reach && (reach.skip || []).includes(id));

// ---- IPv6 入站(同一轮里的另一项,见后端 reach/v6.go)----
// 先用大陆的测点;大陆测点连不上再问境外测点,分清是入站没放行还是大陆方向不通;这次没有大陆的 IPv6 测点才只用境外的。
// 结论 → 颜色:通绿;不通、大陆不通红;只有境外测点说通的(大陆没测到)不上色;其余(只有 UDP 线路、测点不够、没测成)灰
const V6TONE = { ok: 'ok', okAbroad: '', cndown: 'danger', down: 'danger', unsure: '', udp: '', none: '', error: '' };
const V6CHIP = { ok: 'ok', cndown: 'down', down: 'down' };
// 旧版存下来的结果没有 scope:那时只用境外测点
const v6Abroad = v => v.scope !== 'cn' && v.scope !== 'both';
// 细分后的结论:通但只是境外测点说的,单独算一种(okAbroad)
const v6Kind = v => (v.state === 'ok' && v6Abroad(v) ? 'okAbroad' : v.state || 'error');
// 这台服务器最近一次 IPv6 入站检测(线路页也用);没有 = 这台订阅里没有走 IPv6 的线路,或还没测过
export const v6Of = id => { const r = resultOf(id); return r && r.v6 ? r.v6 : null; };
export const v6Label = v => t('reach.v6.s.' + v6Kind(v));
const v6Addr = v => (v.port ? `[${v.target}]:${v.port}` : v.target);
// 一句话说明这次的结论(悬停提示、详情抽屉、线路表单共用)
export function v6Explain(v) {
  if (!v) return '';
  const udp = (v.udpLines || []).join(t('reach.sep'));
  if (v.state === 'udp') return t('reach.v6.x.udp', { lines: udp });
  const addr = v6Addr(v);
  let s;
  if (v.state === 'error') s = t('reach.v6.x.error', { err: trErr(v.error || '') });
  else if (v.state === 'ok') s = t(v6Abroad(v) ? 'reach.v6.x.okAbroad' : 'reach.v6.x.ok', { addr });
  else if (v.state === 'cndown') s = t('reach.v6.x.cndown', { addr, n: v.cnTotal || 0 });
  else if (v.state === 'down') s = v.abroadSkip ? t('reach.v6.x.downCnOnly', { addr, err: trErr(v.abroadSkip) }) : t(v6Abroad(v) ? 'reach.v6.x.downAbroad' : 'reach.v6.x.down', { addr });
  else s = t('reach.v6.x.' + v.state, { addr });
  if (v.port && v.portLine) s += ' ' + t('reach.v6.portOf', { name: v.portLine, port: v.port });
  if (udp && v.state !== 'udp') s += ' ' + t('reach.v6.udpAlso', { lines: udp });
  if (v.attempt) s += ' ' + (v.attempt.verdict === 'none' ? t('reach.v6.attemptNone', { t: fmtTime(v.attempt.at) }) : t('reach.v6.attempt', { t: fmtTime(v.attempt.at), err: trErr(v.attempt.error || '') }));
  return s;
}
// 服务器列表里那一格的小标签:大陆通 ✓、入站没放行 ✕;「境外通 / 大陆不通」写出来,不能只给一个勾或叉
export function v6Chip(v) {
  const kind = v6Kind(v);
  const val = kind === 'ok' ? '✓' : kind === 'down' ? '✕' : kind === 'okAbroad' || kind === 'cndown' ? t('reach.v6.chip.' + kind) : kind === 'udp' ? 'UDP' : '?';
  return `<span class="rc ${V6CHIP[v.state] && kind !== 'okAbroad' ? V6CHIP[v.state] : ''}" title="${esc(t('reach.v6.title') + ':' + v6Label(v) + ' · ' + v6Explain(v))}">v6<b>${esc(val)}</b></span>`;
}
// 服务器这一份结论的徽章(服务器级)
export function v6Badge(v) {
  if (!v) return '';
  return `<span class="badge ${V6TONE[v6Kind(v)] || ''}" title="${esc(v6Explain(v) + ' · ' + fmtTime(v.at))}">${esc(t('reach.v6.short', { s: v6Label(v) }))}</span>`;
}

// ---- 一条线路在某台服务器上的 IPv6 入站结论(线路页、线路表单)----
// 每台服务器只测一个端口(第一条走 IPv6 的 TCP 线路),UDP 线路(hysteria2 / tuic)测点测不了。所以按线路说话:
// 测到的就是这条线路的端口才给通 / 不通;UDP 线路写"未测(UDP)";别的 TCP 线路写"未测到此端口",不借别的线路的结论
// (以前整台服务器的"通"贴在每条线路上:安全组只放了 TCP 时 hysteria2 那行也是绿色的"通")。没测成、没有测点是整台的事,照旧显示。
const UDP_PROTOS = new Set(['hysteria2', 'tuic']);
const hasCustomAddrs = l => {
  let a = l.addrs;
  if (typeof a === 'string') { try { a = JSON.parse(a); } catch { a = null; } }
  return Array.isArray(a) && a.length > 0;
};
// 返回 ok / down / unsure / none / error(服务器那份结论),udpLine(UDP 线路),otherPort(没测到这条线路的端口);
// 没有结论也不是 UDP 线路时返回 null
export function v6ForLine(v, l) {
  if (UDP_PROTOS.has(l.protocol)) return 'udpLine';
  if (!v) return null;
  if (v.state === 'error' || v.state === 'none') return v.state;
  // 自定义地址的线路测的可能是 server_port,只按线路名认;其余按线路名或端口认(端口在一台服务器上不会重复)
  const tested = v.port > 0 && (v.portLine === l.name || (!hasCustomAddrs(l) && v.port === Number(l.port)));
  return tested ? v.state : 'otherPort';
}
export function v6LineBadge(v, l) {
  const st = v6ForLine(v, l);
  if (!st) return '';
  if (st === 'udpLine') {
    return `<span class="badge" title="${esc(t('reach.v6.lineUdp', { port: l.port || '' }))}">${esc(t('reach.v6.short', { s: t('reach.v6.s.udpLine') }))}</span>`;
  }
  if (st === 'otherPort') {
    const why = v.state === 'udp' ? t('reach.v6.lineNoTcp', { port: l.port || '' })
      : t('reach.v6.lineOther', { port: l.port || '', name: v.portLine || '', tport: v.port, s: v6Label(v) });
    return `<span class="badge" title="${esc(why + ' · ' + fmtTime(v.at))}">${esc(t('reach.v6.short', { s: t('reach.v6.s.otherPort') }))}</span>`;
  }
  return v6Badge(v);
}

export const verdictTone = v => TONE[v] || '';
export const v6Tone = v => V6TONE[v6Kind(v)] || '';
export function groupChip(g) {
  const label = t('reach.g.' + g.key + '.short');
  const title = `${t('reach.g.' + g.key)} ${g.total ? t('reach.okOf', { ok: g.ok, total: g.total }) : t('reach.noProbe')}${g.ok && g.avgMs ? ' · ' + Math.round(g.avgMs) + ' ms' : ''}`;
  const val = !g.total ? '–' : g.ok ? (g.avgMs ? Math.round(g.avgMs) : '✓') : '✕';
  return `<span class="rc ${g.state}" title="${esc(title)}">${esc(label)}<b>${esc(String(val))}</b></span>`;
}

// 服务器页"大陆连通"那一格
export function reachCell(n, nodeView) {
  if (nodeView || (reach && reach.node)) return `<span class="muted small">${t('reach.byMaster')}</span>`;
  if (!n.enabled && !n.isLocal) return '—';
  const r = resultOf(n.id);
  if (runningFor(n.id)) {
    return `<button class="reach-cell" data-act="reach.detail" data-id="${n.id}"><span class="badge primary"><span class="spin"></span> ${t('reach.running')}</span>${r ? `<div class="sub-cell">${t('reach.last')} ${esc(verdictLabel(r.verdict))}</div>` : ''}</button>`;
  }
  const skip = reachSkipped(n.id);
  if (!r) return `<button class="reach-cell" data-act="reach.one" data-id="${n.id}"${skip ? ` title="${esc(t('reach.skipTip'))}"` : ''}><span class="badge">${t(skip ? 'reach.skip' : 'reach.never')}</span><div class="sub-cell link">${t('reach.clickToCheck')}</div></button>`;
  const chips = (NO_VERDICT.has(r.verdict)
    ? `<span class="muted small ellip" title="${esc(trErr(r.error || ''))}">${esc(shortReason(r))}</span>`
    : (r.groups || []).filter(g => GROUPS.includes(g.key)).map(groupChip).join('')) + (r.v6 ? v6Chip(r.v6) : '')
    + (skip ? `<span class="rc" title="${esc(t('reach.skipTip'))}">${esc(t('reach.skip'))}</span>` : '');
  const warn = r.attempt ? ` <span class="warn-text small" title="${esc(t('reach.attemptFailed', { t: fmtTime(r.attempt.at), err: trErr(r.attempt.error || '') }))}">⚠</span>` : '';
  return `<button class="reach-cell" data-act="reach.detail" data-id="${n.id}" title="${esc(t('reach.openDetail'))}">
    <span class="badge ${TONE[r.verdict] || ''}">${esc(verdictLabel(r.verdict))}</span> <span class="muted small">${fmtRelative(r.at)}</span>${warn}
    <div class="rc-row">${chips}</div></button>`;
}

// 大陆那项根本没测(没有可测的 IPv4 入口,没发请求)
const untested = r => r.verdict === 'noPort' && !(r.measurements || []).length;

function shortReason(r) {
  if (r.verdict === 'noProbes') return t('reach.v.noProbes');
  const e = trErr(String(r.error || ''));
  return e.length > 26 ? e.slice(0, 26) + '…' : (e || t('reach.v.error'));
}

export const verdictLabel = v => t('reach.v.' + (v || 'none'));

// 页头工具条右侧:自动巡检的节奏 + "检测全部"按钮
export function reachToolbar(nodeView) {
  if (nodeView || !reach || reach.node) return '';
  const auto = reach.auto
    ? t('reach.autoOn', { m: reach.minutes, next: reach.nextRun ? fmtTime(reach.nextRun) : '—' })
    : t('reach.autoOff');
  return `<span class="muted small reach-sum" title="${esc(t('reach.autoHint'))}">${esc(auto)} · <a href="#/settings" data-act="go.setting" data-id="sec-reach">${t('reach.settings')}</a></span>
    <button class="btn" data-act="reach.all" ${reach.running ? 'disabled' : ''}>${reach.running ? `<span class="spin"></span> ${t('reach.running')}` : t('reach.checkAll')}</button>`;
}

function explain(r) {
  if (r.verdict === 'partial') {
    const down = (r.groups || []).filter(g => GROUPS.includes(g.key) && g.state === 'down').map(g => t('reach.g.' + g.key));
    return t('reach.x.partial', { down: down.join(t('reach.sep')) });
  }
  if (r.verdict === 'error') return t('reach.x.error', { err: trErr(r.error || '') });
  if (r.verdict === 'noPort') return t('reach.x.noPort', { why: trErr(r.error || '') });
  return t('reach.x.' + r.verdict);
}

function portText(r) {
  if (untested(r)) return t('reach.port.untested');
  if (!r.port) return t('reach.port.none');
  if (r.portFrom === 'line') return t('reach.port.line', { port: r.port, name: r.portLine || '' });
  if (r.portFrom === 'sub') return t('reach.port.sub', { port: r.port });
  if (r.portFrom === 'api') return t('reach.port.api', { port: r.port });
  return String(r.port);
}

function groupBlock(g) {
  const name = t('reach.g.' + g.key) + (g.key === 'hk' ? ` <span class="muted small">${t('reach.control')}</span>` : '');
  const stateBadge = !g.total ? `<span class="badge">${t('reach.noProbe')}</span>`
    : `<span class="badge ${{ ok: 'ok', weak: 'warn', down: 'danger' }[g.state] || ''}">${t('reach.okOf', { ok: g.ok, total: g.total })}</span>`;
  const probes = (g.probes || []).map(p => `<li><span class="ellip">${esc(p.city || '?')} · ${esc(p.network || '')} <span class="muted">AS${p.asn}</span></span>
      <span class="${p.offline ? 'muted' : p.ok ? 'ok-text' : 'danger-text'}">${p.offline ? t('reach.offline') : p.ok ? (p.avgMs ? Math.round(p.avgMs) + ' ms' : '✓') : t('reach.fail')}</span></li>`).join('');
  return `<div class="reach-g">
      <div class="reach-g-head"><span class="reach-g-name">${name}</span>${stateBadge}<span class="muted small num">${g.ok && g.avgMs ? Math.round(g.avgMs) + ' ms' : ''}</span></div>
      ${probes ? `<details><summary>${t('reach.probes', { n: (g.probes || []).length })}</summary><ul class="reach-probes">${probes}</ul></details>` : ''}
    </div>`;
}

// 详情抽屉里的"IPv6 入站"一节:结论、大陆 / 境外各连上几个、每个测点(大陆的写明运营商)
function v6Block(v) {
  const where = p => (p.country === 'CN' && p.group ? t('reach.g.' + p.group) + ' · ' : '') + ([p.country, p.city].filter(Boolean).join(' · ') || '?');
  const probes = (v.probes || []).map(p => `<li><span class="ellip">${esc(where(p))} · ${esc(p.network || '')} <span class="muted">AS${p.asn}</span></span>
      <span class="${p.offline ? 'muted' : p.ok ? 'ok-text' : 'danger-text'}">${p.offline ? t('reach.offline') : p.ok ? (p.avgMs ? Math.round(p.avgMs) + ' ms' : '✓') : t('reach.fail')}</span></li>`).join('');
  // 两头都问过的分开写(大陆 0/4 · 境外 4/4);只问了一头的写一个数
  const abTotal = (v.total || 0) - (v.cnTotal || 0), abOk = (v.ok || 0) - (v.cnOk || 0);
  const counts = v.scope === 'both'
    ? `${badge(t('reach.v6.cnOf', { ok: v.cnOk || 0, total: v.cnTotal || 0 }))} ${abTotal ? badge(t('reach.v6.abOf', { ok: abOk, total: abTotal })) : ''}`
    : v.total ? badge(t(v.scope === 'cn' ? 'reach.v6.cnOf' : 'reach.v6.abOf', { ok: v.ok, total: v.total })) : '';
  return `<section><h3>${t('reach.v6.title')}</h3>
    <div class="reach-hero ${V6TONE[v6Kind(v)] || ''}"><div class="v">${esc(v6Label(v))} ${counts}</div><p>${esc(v6Explain(v))}</p></div>
    <dl class="kv reach-meta"><dt>${t('reach.target')}</dt><dd class="mono">${esc(v6Addr(v))}</dd><dt>${t('reach.at')}</dt><dd>${fmtTime(v.at)}</dd></dl>
    ${probes ? `<details><summary>${t('reach.probes', { n: (v.probes || []).length })}</summary><ul class="reach-probes">${probes}</ul></details>` : ''}
    <p class="hint xp">${t('reach.v6.note')}</p></section>`;
}

function historyStrip(id) {
  const h = ((reach && reach.history) || {})[id] || [];
  if (!h.length) return '';
  return `<section><h3>${t('reach.history', { n: h.length })}</h3><div class="reach-hist">${h.map(p =>
    `<i class="${TONE[p.verdict] || 'none'}" title="${esc(fmtTime(p.at) + ' · ' + verdictLabel(p.verdict) + ' · ' + t(p.auto ? 'reach.auto' : 'reach.manual'))}"></i>`).join('')}</div></section>`;
}

function detailHTML(n) {
  const r = resultOf(n.id);
  const running = runningFor(n.id);
  const q = reach && reach.quota;
  const head = r ? `${r.attempt ? `<p class="hint warn-text" style="margin:0 0 .6rem">${esc(t('reach.attemptFailed', { t: fmtTime(r.attempt.at), err: trErr(r.attempt.error || '') }))}</p>` : ''}<div class="reach-hero ${TONE[r.verdict] || ''}">
      <div class="v">${esc(verdictLabel(r.verdict))}${r.rechecked ? ` <span class="badge">${t('reach.rechecked')}</span>` : ''}</div>
      <p>${esc(explain(r))}</p>
    </div>
    <dl class="kv reach-meta">
      <dt>${t('reach.target')}</dt><dd class="mono">${esc(r.target || '—')}${r.port ? ':' + r.port : ''}</dd>
      <dt>${t('reach.portFrom')}</dt><dd>${esc(portText(r))}</dd>
      <dt>${t('reach.at')}</dt><dd>${fmtTime(r.at)} · ${t(r.auto ? 'reach.auto' : 'reach.manual')}</dd>
    </dl>${!untested(r) && (r.portFrom === 'sub' || r.portFrom === 'api' || !r.port) ? `<p class="hint">${t(r.tcpV6Only ? (r.portFrom === 'sub' ? 'reach.v6TcpOnlySub' : 'reach.v6TcpOnly') : r.port ? 'reach.noTcpLine' : 'reach.pingOnly')}${r.portFrom === 'api' && !r.tcpV6Only ? ' ' + t('reach.apiPortNote') : ''}</p>` : ''}` : `<p class="hint">${t('reach.neverHint')}</p>`;
  const groups = r && r.verdict !== 'error' && !untested(r) ? `<section><h3>${t('reach.byCarrier')}</h3>${(r.groups || []).map(groupBlock).join('')}</section>` : '';
  const icmp = r && r.icmp ? `<p class="hint">${esc(t('reach.icmp', { cn: `${r.icmp.cnOk}/${r.icmp.cnTotal}`, hk: `${r.icmp.hkOk}/${r.icmp.hkTotal}` }))}</p>`
    : r && r.icmpError ? `<p class="hint">${esc(t('reach.icmpFail', { err: trErr(r.icmpError) }))}</p>` : '';
  const quota = q ? `<p class="hint">${esc(t('reach.quota', { r: q.remaining, l: q.limit, n: reach.perCheck || 15 }))}${q.resetAt ? ' · ' + esc(t('reach.quotaReset', { t: fmtTime(q.resetAt) })) : ''}</p>` : '';
  return `${head}
    <div class="row" style="margin:.8rem 0 1rem"><button class="btn primary" data-act="reach.one" data-id="${n.id}" ${running || (reach && reach.running) ? 'disabled' : ''}>${running ? `<span class="spin"></span> ${t('reach.running')}` : t('reach.checkNow')}</button></div>
    ${groups}${icmp}${r && r.v6 ? v6Block(r.v6) : ''}${historyStrip(n.id)}
    <section><p class="hint xp">${t('reach.note')}</p>${quota}${reach && reach.error ? `<p class="hint danger-text">${esc(trErr(reach.error))}</p>` : ''}</section>`;
}

let nodesRef = () => [];
export function setNodes(fn) { nodesRef = fn; }

function openDetail(id) {
  const n = nodesRef().find(x => x.id === id);
  if (!n) return;
  detailId = id;
  const html = detailHTML(n);
  openDrawer(esc(t('reach.drawerTitle', { name: n.name })), html);
  const body = document.getElementById('drawer-body');
  if (body) { body.__muiHTML = html; delete body.dataset.reachSig; }
}

// 刷新时抽屉开着就原地更新(内容没变不动 DOM,展开的明细不会合上)
export function refreshDetail() {
  if (!detailId || !drawerOpen()) { detailId = 0; return; }
  const n = nodesRef().find(x => x.id === detailId);
  if (!n) return;
  const body = document.getElementById('drawer-body');
  if (body && body.querySelector('details[open]')) {
    // 有展开的明细:只在结果真的变了时重画
    const r = resultOf(detailId);
    const sig = r ? r.at + r.verdict + runningFor(detailId) : String(runningFor(detailId));
    if (body.dataset.reachSig === sig) return;
    body.dataset.reachSig = sig;
  }
  setHTML(body, detailHTML(n));
}

async function run(nodeId, btn) {
  if (btn) btn.disabled = true;
  try {
    await post('reach/run', { nodeId: nodeId || 0 });
    toast(t('reach.started'), 'ok');
  } catch (e) { toast(e.message, 'err'); }
  await loadReach();
  onChange();
  document.dispatchEvent(new CustomEvent('mui:acted'));
}

registerActions({
  'reach.all': (_, btn) => run(0, btn),
  'reach.one': (id, btn) => run(Number(id), btn),
  'reach.detail': id => openDetail(Number(id)),
});
