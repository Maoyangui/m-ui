// 管理员:谁能进这个面板、怎么进 —— 登录账号、两步验证和通行密钥、登录日志,以及给外部程序用的 API 密钥。
// 账号一张小卡片、两步验证 + 通行密钥一张小卡片,并排(看一眼就知道现在是谁、上次从哪登录、几台设备登录着、
// 两步验证开没开、绑了几把通行密钥),改动都在弹框里做;下面一条收着的「登录日志」;外部 API 占一整行。
import { state } from '../app.js';
import { get, post, totpQrUrl } from '../api.js';
import { t } from '../i18n.js';
import { esc, toast, registerActions, field, fv, openModal, modalGen, closeMenus, badge, confirm, setHTML, fmtDate, fmtRelative, tzDate } from '../ui.js';
import { mountApiCard } from '../apikeys.js';
import { mountTotp } from '../totp.js';
import { passkeyBlocked, passkeyCancelled, passkeyRegister, uaLabel } from '../passkey.js';

export const title = () => t('adm.title');
export const subtitle = () => t('adm.subtitle');

let info = {};
let logins = { rows: [], more: false, total: 0, loaded: false, keepDays: 7, keepChoices: [1, 3, 7, 30, 0], max: 0 };

const two = n => String(n).padStart(2, '0');
// 精简的时间:今年的不写年份(11-29 03:21),往年的带年(2025-11-29 03:21)。按面板时区。
function shortTime(ts) {
  const d = tzDate(ts), now = tzDate(Math.floor(Date.now() / 1000));
  const md = `${two(d.getUTCMonth() + 1)}-${two(d.getUTCDate())} ${two(d.getUTCHours())}:${two(d.getUTCMinutes())}`;
  return d.getUTCFullYear() === now.getUTCFullYear() ? md : d.getUTCFullYear() + '-' + md;
}

// 上次登录:两行 —— 一行时间、一行 IP(用户 11-29)。有登录日志就用「这一次之前的那次」;刚升级上来还没有日志时,
// 退回以前记的那一条(「时间 IP」一串,拆开)。
function lastLogin() {
  const p = info.prevLogin;
  if (p && p.at) return { time: shortTime(p.at), full: fmtDate(p.at), ip: p.ip || '' };
  const s = String(info.lastLogins || '').trim();
  if (!s) return null;
  const i = s.lastIndexOf(' ');
  if (i <= 0) return { time: s, full: s, ip: '' };
  // 「2026-11-29 03:21:05」→「11-29 03:21」
  const m = /^(\d{4})-(\d\d-\d\d) (\d\d:\d\d)/.exec(s);
  return { time: m ? (Number(m[1]) === tzDate(Math.floor(Date.now() / 1000)).getUTCFullYear() ? '' : m[1] + '-') + m[2] + ' ' + m[3] : s.slice(0, i), full: s.slice(0, i), ip: s.slice(i + 1) };
}

// 还在用安装时的默认密码:卡片上标出来,按钮变成醒目的「立即修改」
function accountCard() {
  const weak = !!(state.status || {}).defaultPassword;
  const ll = lastLogin();
  const n = Number(info.sessions) || 0, nLog = Number(info.logins) || 0;
  // 名字下面三行,左边名目、右边值:上次登录的时间、登录 IP(用户 11-29:一行时间、一行 IP)、现在几台设备登录着(右边小按钮点开看、能踢)。
  // 右边那张卡片(两步验证 + 通行密钥)比较高,这三行让这张自然和它差不多高,名字和按钮之间不再空出一大块
  const row = (k, v, x = '') => `<div class="adm-meta-row"><span class="adm-meta-k">${esc(k)}</span><span class="adm-meta-v">${v}</span><span class="adm-meta-x">${x}</span></div>`;
  const rows = (ll
    ? row(t('adm.lastLogin'), `<span class="adm-ll" title="${esc(ll.full)}">${esc(ll.time)}</span>`) + (ll.ip ? row(t('adm.lastIp'), `<span class="adm-ll adm-ip" title="${esc(ll.ip)}">${esc(ll.ip)}</span>`) : '')
    : row(t('adm.lastLogin'), `<span class="adm-ll muted">${esc(t('adm.neverLogin'))}</span>`))
    + row(t('adm.sessions'), `<span class="adm-sess-n">${esc(t('adm.sess.count', { n }))}</span>`,
      `<button class="btn sm" data-act="adm.sessions" title="${esc(t('adm.sess.help'))}">${esc(t('adm.sess.view'))}</button>`)
    // 登录日志也在这张卡片里(用户 11-29:整段摆在页面上把页面拉得太长,下面还有外部 API):一行写着现在几条,点「查看」开弹窗
    + row(t('adm.logins'), `<span class="adm-log-n">${esc(nLog ? t('api.log.total', { n: nLog }) : t('adm.neverLogin'))}</span>`,
      `<button class="btn sm" data-act="adm.logins" title="${esc(t('adm.logins.help'))}">${esc(t('adm.sess.view'))}</button>`);
  return `<div class="card-head"><h2>${t('adm.account')}</h2>${weak ? badge(t('adm.defaultPw'), 'warn') : ''}</div>
    <div class="adm-who"><span class="adm-ava"><i class="i i-user"></i></span><div><b>${esc(info.username || '')}</b></div></div>
    <div class="adm-meta">${rows}</div>
    ${weak ? `<p class="hint warn">${esc(t('alert.defaultPw'))}</p>` : ''}
    <div class="card-acts"><button class="btn sm${weak ? ' primary' : ''}" data-act="adm.editAccount">${t(weak ? 'alert.changeNow' : 'adm.accountEdit')}</button></div>`;
}

function editAccount() {
  openModal(t('adm.accountEdit'), `<div class="form-grid">
      <div class="full">${field(t('set.newUser'), `<input id="pw-user" autocomplete="username" placeholder="${esc(info.username || '')}">`)}</div>
      ${field(t('set.oldPass'), `<input id="pw-old" type="password" autocomplete="current-password">`)}
      ${field(t('set.newPass'), `<input id="pw-new" type="password" autocomplete="new-password">`)}
    </div>
    <p class="hint">${esc(t('adm.accountEditHelp'))}</p>`, async () => {
    await post('password', { username: fv('pw-user'), oldPassword: fv('pw-old'), newPassword: fv('pw-new') });
    toast(t('set.adminUpdated'), 'ok');
    setTimeout(() => post('logout').then(() => location.reload()), 1200);
  }, { saveText: t('set.updateAdmin') });
  const old = document.getElementById('pw-old');
  if (old) setTimeout(() => old.focus(), 60); // 多数人只改密码:焦点放在原密码上,用户名那格留空就是不改
}

// ---- 已登录设备:轻量弹框,列出现在登录着的浏览器,不认识的踢出去 ----
// 一行:设备(浏览器 · 系统;认不出就写标识的开头)、IP、登录时间和最近活动、踢出。升级前就登录着的没有记录,写明。
function uaCell(ua) {
  const label = uaLabel(ua);
  if (!ua) return `<span class="muted">${esc(t('adm.sess.unknown'))}</span>`;
  return `<span class="ua" title="${esc(ua)}">${esc(label || ua)}</span>`;
}
function sessionsHTML(list) {
  if (!list.length) return `<p class="muted">${esc(t('common.empty'))}</p>`;
  const others = list.filter(s => !s.current).length;
  return `<p class="hint xp">${esc(t('adm.sess.help'))}</p>
    <div class="adm-sess">${list.map(s => `<div class="adm-sess-row${s.current ? ' cur' : ''}">
      <div class="adm-sess-main"><b>${uaCell(s.ua)}</b>${s.current ? badge(t('adm.sess.current'), 'ok') : ''}${s.via === 'passkey' ? badge(t('adm.pk'), '') : ''}
        <span class="muted small">${[s.ip ? esc(s.ip) : '', s.createdAt ? esc(t('adm.sess.loginAt', { t: shortTime(s.createdAt) })) : '', s.seenAt && !s.current ? esc(t('adm.sess.seen', { t: fmtRelative(s.seenAt) })) : ''].filter(Boolean).join('<span class="sep">·</span>')}</span></div>
      ${s.current ? '' : `<button class="btn sm danger" data-act="adm.kick" data-id="${esc(s.id)}">${t('adm.sess.kick')}</button>`}
    </div>`).join('')}</div>
    ${others > 1 ? `<div class="card-acts end"><button class="btn sm ghost danger" data-act="adm.kick" data-id="">${esc(t('adm.sess.kickAll', { n: others }))}</button></div>` : ''}`;
}
async function openSessions() {
  openModal(t('adm.sessions'), `<div id="adm-sess-body"><p class="muted">${esc(t('common.loading'))}</p></div>`, null, { cancelText: t('common.close') });
  const gen = modalGen();
  const r = await get('admin/sessions').catch(e => ({ error: e.message }));
  if (gen !== modalGen()) return; // 弹框已经换成别的了
  setHTML('adm-sess-body', r.error ? `<p class="hint warn">${esc(r.error)}</p>` : sessionsHTML(r.sessions || []));
}

// ---- 通行密钥:和两步验证同一张卡片,排在它下面 ----
function passkeyBlock() {
  const list = info.passkeys || [];
  // 这次打开面板的方式下能不能用:服务端说了原因(http / ip)就按它;否则看浏览器支不支持
  const why = info.passkeyWhy || passkeyBlocked();
  const host = location.hostname;
  const rows = list.map(p => {
    const other = p.rpId && p.rpId !== host; // 绑在别的域名下的:在这个地址用不了
    const meta = other ? t('adm.pk.otherDomain', { d: p.rpId })
      : [t('adm.pk.addedAt', { t: shortTime(p.createdAt) }), p.lastUsedAt ? t('adm.pk.usedAt', { t: fmtRelative(p.lastUsedAt) }) : t('adm.pk.never')].join(' · ');
    return `<div class="adm-pk-row"><i class="i i-key"></i><div><b title="${esc(p.name)}">${esc(p.name)}</b><span class="muted small${other ? ' warn-text' : ''}">${esc(meta)}</span></div>
      <button class="btn xs ghost danger" data-act="adm.pkDel" data-id="${p.id}">${t('common.delete')}</button></div>`;
  }).join('');
  return `<div class="card-head sub"><h3>${t('adm.pk')}</h3>${badge(list.length ? t('adm.pk.count', { n: list.length }) : t('adm.pk.none'), list.length ? 'ok' : '')}</div>
    ${why ? `<p class="hint adm-pk-why">${esc(t('adm.pk.why.' + why))}</p>` : `<p class="hint xp">${esc(t('adm.pk.help'))}</p>`}
    ${!why && info.passkeyCert ? `<p class="hint warn-text adm-pk-cert">${esc(t('adm.pk.cert'))}</p>` : ''}
    ${rows ? `<div class="adm-pk-list">${rows}</div>` : ''}
    <div class="card-acts"><button class="btn sm${list.length ? '' : ' primary'}" data-act="adm.pkAdd" ${why ? 'disabled' : ''}>${t('adm.pk.add')}</button></div>`;
}
const renderPasskeys = () => setHTML('adm-pk', passkeyBlock());

function addPasskey() {
  openModal(t('adm.pk.add'), `<p class="hint xp">${esc(t('adm.pk.addHelp'))}</p>
    <div class="form-grid">
      <div class="full">${field(t('adm.pk.name'), `<input id="pk-name" maxlength="40" autocomplete="off" placeholder="${esc(t('adm.pk.namePh'))}">`)}</div>
      <div class="full">${field(t('adm.password'), `<input id="pk-pw" type="password" autocomplete="current-password">`)}</div>
    </div>`, async () => {
    let r;
    // 没起名字的:按界面语言给一个带时间的(服务端的兜底名字是中文的)
    try { r = await passkeyRegister(fv('pk-pw'), fv('pk-name').trim() || t('adm.pk.defaultName', { t: shortTime(Math.floor(Date.now() / 1000)) })); }
    catch (e) {
      if (e && e.code === 'exists') throw new Error(t('adm.pk.exists'));
      if (passkeyCancelled(e)) throw new Error(t('adm.pk.cancelled'));
      throw e;
    }
    info.passkeys = r.passkeys || [];
    renderPasskeys();
    toast(t('adm.pk.added'), 'ok');
  }, { saveText: t('adm.pk.next') });
  const pw = document.getElementById('pk-name');
  if (pw) setTimeout(() => pw.focus(), 60);
}

function delPasskey(id) {
  const p = (info.passkeys || []).find(x => String(x.id) === String(id));
  if (!p) return;
  openModal(t('adm.pk.delTitle'), `<p class="hint">${esc(t('adm.pk.delHelp', { name: p.name }))}</p>
    ${field(t('adm.password'), `<input id="pk-dpw" type="password" autocomplete="current-password">`)}`, async () => {
    const r = await post('admin/passkey/delete', { id: p.id, password: fv('pk-dpw') });
    info.passkeys = r.passkeys || [];
    renderPasskeys();
    toast(t('adm.pk.deleted'), 'ok');
  }, { saveText: t('common.delete'), danger: true });
}

// ---- 登录日志:卡片上那一行点「查看」,在轻量弹窗里看;时间 / IP / 浏览器三列,失败的在时间后面标出来 ----
// 日志不能手动删除(进了面板的人抹不掉自己是怎么进来的),只能选多久以后自动删除:弹窗右上角的选择框,选了就保存。
const keepLabel = d => (d === 0 ? t('adm.log.keepNever') : d === 30 ? t('adm.log.keepMonth') : t('adm.log.keepDays', { n: d }));
function keepPick() {
  const cur = logins.keepDays;
  return `<details class="menu pick sm" id="adm-log-keep"><summary class="pick-box" aria-label="${esc(t('adm.log.keep'))}" title="${esc(t('adm.log.keepTip'))}"><span class="pick-v">${esc(keepLabel(cur))}</span></summary>
    <div class="menu-list">${(logins.keepChoices || []).map(d => `<button type="button" data-act="adm.logKeep" data-id="${d}" class="${d === cur ? 'on' : ''}"><span class="pick-name">${esc(keepLabel(d))}</span></button>`).join('')}</div></details>`;
}
function loginRow(l) {
  const label = uaLabel(l.ua);
  const fail = l.ok ? '' : ` ${badge(t('adm.log.fail'), 'danger')}`;
  const why = l.ok ? '' : `<div class="sub-cell muted">${esc(t('adm.log.why.' + (l.note || 'password')))}${l.user ? ' · ' + esc(l.user) : ''}</div>`;
  const via = l.ok && l.via === 'passkey' ? ` ${badge(t('adm.pk'), '')}` : '';
  return `<tr${l.ok ? '' : ' class="adm-log-fail"'}><td class="num" title="${esc(fmtDate(l.at))}">${esc(shortTime(l.at))}${fail}${via}${why}</td>
    <td class="num">${esc(l.ip || '')}</td>
    <td class="adm-ua"><span class="ua" title="${esc(l.ua || '')}">${l.ua ? esc(label ? label : l.ua) : '<span class="muted">—</span>'}</span>${label && l.ua && label !== l.ua ? `<span class="muted small ua-raw" title="${esc(l.ua)}">${esc(l.ua)}</span>` : ''}</td></tr>`;
}
function loginsHTML() {
  if (!logins.loaded) return `<p class="muted">${esc(t('common.loading'))}</p>`;
  const head = `<p class="hint xp">${esc(t('adm.log.help', { max: logins.max || 2000 }))}</p>
    <div class="adm-log-bar"><span class="muted small">${esc(t('api.log.total', { n: logins.total }))}</span>${keepPick()}</div>`;
  if (!logins.rows.length) return head + `<p class="muted">${esc(t('adm.log.empty'))}</p>`;
  return head + `<div class="table-wrap"><table class="grid adm-log-grid"><thead><tr><th>${t('adm.log.time')}</th><th>IP</th><th>${t('adm.log.ua')}</th></tr></thead>
    <tbody>${logins.rows.map(loginRow).join('')}</tbody></table></div>
    ${logins.more ? `<div class="card-acts end"><button class="btn sm ghost" data-act="adm.logMore">${t('common.more')}</button></div>` : ''}`;
}
async function loadLogins(more) {
  const last = more && logins.rows.length ? logins.rows[logins.rows.length - 1].id : 0;
  try {
    const r = await get('admin/logins?limit=30' + (last ? '&before=' + last : ''));
    logins = { rows: more ? logins.rows.concat(r.logins || []) : (r.logins || []), more: !!r.more, total: r.total || 0, loaded: true,
      keepDays: Number.isInteger(r.keepDays) ? r.keepDays : 7, keepChoices: r.keepChoices || [1, 3, 7, 30, 0], max: r.max || 0 };
    // 卡片上那一行的条数跟着变(刚按新的期限删过、或者别处又登录了)
    if (info.logins !== logins.total) { info.logins = logins.total; setHTML('adm-acct', accountCard()); }
  } catch (e) { toast(e.message, 'err'); logins.loaded = true; }
  setHTML('adm-log-body', loginsHTML());
}
async function openLogins() {
  logins = { ...logins, rows: [], more: false, loaded: false };
  openModal(t('adm.logins'), `<div id="adm-log-body">${loginsHTML()}</div>`, null, { cancelText: t('common.close'), wide: true });
  await loadLogins(false);
}

export async function render(el) {
  info = await get('admin/info');
  el.innerHTML = `
    <div class="adm-top">
      <section class="card" id="adm-acct">${accountCard()}</section>
      <section class="card adm-2fa"><div id="adm-totp"></div><div id="adm-pk" class="adm-pk">${passkeyBlock()}</div></section>
    </div>
    <section class="card" id="adm-api"></section>`;
  await Promise.all([
    mountTotp({
      el: 'adm-totp',
      manual: true,
      initial: { enabled: !!info.totpEnabled, pending: info.totpPending ? info.totpPending.secret : '' },
      state: async () => { info = { ...info, ...(await get('admin/info')) }; return { enabled: !!info.totpEnabled, pending: info.totpPending ? info.totpPending.secret : '' }; },
      qr: () => totpQrUrl('admin'),
      begin: secret => post('admin/totp/setup', secret ? { secret } : {}),
      enable: code => post('admin/totp/enable', { code }),
      cancel: () => post('admin/totp/cancel'),
      disable: (password, code) => post('admin/totp/disable', { password, code }),
    }),
    mountApiCard({
      el: 'adm-api',
      prefix: 'admin/api',
      url: info.apiBase || '',
      enabled: !!info.apiEnabled,
      repo: (state.status || {}).repo || '',
      toggle: on => post('admin/api', { enabled: on }),
    }),
  ]);
  // 从顶部「还是默认密码」那条提示点过来的(#/admin?pw):直接弹出修改框,地址里的 ?pw 去掉(刷新不再弹)
  if (/[?&]pw\b/.test(location.hash)) {
    history.replaceState(null, '', location.pathname + location.search + '#/admin');
    editAccount();
  }
}

registerActions({
  'adm.editAccount': () => editAccount(),
  'adm.sessions': () => openSessions(),
  'adm.kick': async (id, btn) => {
    // 确认框和设备列表是同一个窗口:点了取消要回到设备列表,不能把人直接送回页面
    if (!id && !await confirm(t('adm.sess.kickAllConfirm'), { danger: true })) { openSessions(); return; }
    if (btn) btn.disabled = true;
    try {
      const r = await post('admin/sessions/kick', id ? { id } : { all: true });
      toast(t('adm.sess.kicked', { n: r.kicked || 0 }), 'ok');
    } catch (e) { toast(e.message, 'err'); }
    // 踢完重新列一遍(弹框还开着的话),卡片上的数字跟着变
    const r = await get('admin/sessions').catch(() => null);
    if (r) {
      info.sessions = (r.sessions || []).length;
      setHTML('adm-acct', accountCard());
      // 踢一个:弹框还开着,原地换列表。踢出其它全部:中间过了一个确认框(和弹框是同一个窗口),把设备列表重新打开
      if (!id) openSessions();
      else if (document.getElementById('adm-sess-body')) setHTML('adm-sess-body', sessionsHTML(r.sessions || []));
    }
  },
  'adm.pkAdd': () => addPasskey(),
  'adm.pkDel': id => delPasskey(id),
  'adm.logMore': () => loadLogins(true),
  'adm.logins': () => openLogins(),
  // 选了就保存;过了新期限的那些当场就删掉了,重新取一遍
  'adm.logKeep': async id => {
    closeMenus();
    const days = Number(id);
    if (!Number.isInteger(days) || days === logins.keepDays) return;
    try { await post('admin/logins/keep', { days }); toast(t('common.saved'), 'ok'); }
    catch (e) { toast(e.message, 'err'); }
    await loadLogins(false);
  },
});
