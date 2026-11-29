// 线路页(web/assets/js/pages/lines.js)里 IP 版本的判断:用桩模块加载真实的 lines.js,核对它和后端
// (sub.EntriesFromNodes / sub.resolveAddrs / model.FamilyIPs)给出的地址族一致。
// 运行:node --test web/jstest/lines.test.mjs(CI 里和 exts.test.mjs 一起跑)。
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const src = process.env.LINES_JS || path.join(here, '..', 'assets', 'js', 'pages', 'lines.js');

const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'lines-test-'));
fs.mkdirSync(path.join(dir, 'pages'));
fs.copyFileSync(src, path.join(dir, 'pages', 'lines.js'));
const stub = (name, body) => fs.writeFileSync(path.join(dir, name), body);
// takeHashParams:线路页进来时看地址里有没有 ?new=…(概览「开始使用」的「一键建线路」),这里没有参数
stub('app.js', `export const state = globalThis.__state; export async function load() {} export const takeHashParams = () => new URLSearchParams('');`);
stub('api.js', `export const SLOW = {}; export const get = async () => ({}); export const post = get; export const put = get; export const del = get;`);
stub('i18n.js', `export const t = (k) => k;`);
stub('errmsg.js', `export const trErr = (m) => m;`);
stub('ui.js', `export const keep = (s) => s; export const toggleBatchBar = (bar, show) => { if (bar) bar.hidden = !show; }; export const openSettingsAt = () => {}; export const esc = (s) => String(s ?? ''); export const toast = () => {}; export const confirm = async () => true;
export const openModal = () => {}; export const registerActions = () => {}; export const badge = (s) => String(s); export const dot = () => '';
export const field = () => ''; export const fieldBox = () => ''; export const check = () => ''; export const empty = () => ''; export const fv = (id) => (globalThis.__fv || {})[id] ?? '';
export const fchk = () => true; export const matches = () => true; export const debounce = (f) => f; export const setHTML = () => {};
export const chipList = (a) => a.join(''); export const switchRow = () => '';
export const openDrawer = () => {}; export const hostPort = (h, p) => h + ':' + p; export const drawerOpen = () => false; export const setText = () => {}; export const fmtBytes = (n) => String(n); export const tzOffsetMinutes = () => 0; export const fmtTime = (ts) => 'T' + ts;`);
stub('chart.js', `export const barChart = () => {}; export const bucketFor = () => 3600;`);
stub('relayip.js', `export const serverOfIP = () => ''; export const viaOf = () => null; export const relayIPs = () => new Set();`);
stub('certpicker.js', `export const openCertDrawer = () => {}; export const certLabel = (s) => s;`);
stub('reach.js', `export const loadReach = async () => null; export const reachLoaded = () => true; export const v6Of = (id) => (globalThis.__v6 || {})[id] || null;
export const v6LineBadge = () => ''; export const v6ForLine = (v, l) => ((l.protocol === 'hysteria2' || l.protocol === 'tuic') ? 'udpLine' : v ? v.state : null);
export const groupChip = (g) => '[' + g.key + ':' + g.state + ']'; export const v6Chip = (v) => '[v6:' + v.state + ']'; export const v6Label = (v) => 'v6.' + v.state; export const v6Explain = (v) => 'why ' + v.state;
export const v6Tone = (v) => (v.state === 'ok' ? 'ok' : v.state === 'cndown' ? 'danger' : ''); export const verdictLabel = (v) => 'reach.v.' + (v || 'none');
export const verdictTone = (v) => ({ ok: 'ok', partial: 'warn', blocked: 'danger', portBlocked: 'danger', abroadDown: 'danger' })[v] || '';`);
stub(path.join('pages', 'upstreams.js'), `export const editRelayUpstream = () => {};`);

globalThis.__state = { settings: {}, nodes: [], lines: [] };
let cbs = [], fams = {};
globalThis.document = {
  getElementById: () => null,
  querySelectorAll: (sel) => (sel === '.node-cb' ? cbs : []),
  querySelector: (sel) => { const m = sel.match(/data-node="(\d+)"/); return m && fams[m[1]] !== undefined ? { value: fams[m[1]], disabled: false } : null; },
};
const lines = await import(pathToFileURL(path.join(dir, 'pages', 'lines.js')).href);

const dual = { id: 1, name: '双栈', publicIp: '203.0.113.1', publicIp6: '2001:db8::1' };
const dualV6 = { id: 2, name: '默认v6', publicIp: '203.0.113.2', publicIp6: '2001:db8::2', addrFamily: 'v6' };
const v6Missing = { id: 3, name: '选v6没有', publicIp: '203.0.113.3', addrFamily: 'v6' };
const manual6 = { id: 4, name: '手填v6', addr: '[2001:db8::4]', publicIp: '203.0.113.4' };
const pure6 = { id: 5, name: '纯v6', publicIp: '2001:db8::5', publicIp6: '2001:db8::5' };

test('没单独选时的地址族:和订阅一致(选了 IPv6 却没探测到就用 IPv4)', () => {
  globalThis.__state.settings = {};
  assert.equal(lines.serverFamily(dual), 'IPv4');
  assert.equal(lines.serverFamily(dualV6), 'IPv6');
  assert.equal(lines.serverFamily(v6Missing), 'IPv4');
  assert.equal(lines.serverFamily(manual6), 'IPv6');
  assert.equal(lines.serverFamily(pure6), 'IPv6');
});

test('订阅地址用域名时:默认由 DNS 决定,服务器的"自动地址用 IPv6"不算;单独选了的照样给 IP', () => {
  globalThis.__state.settings = { subServerAddr: 'domain' };
  try {
    assert.equal(lines.serverFamily(dualV6), 'dns');
    assert.equal(lines.lineUsesV6({}, dualV6), false);
    assert.equal(lines.lineUsesV6({ nodeFamily: { 1: 'v6' } }, dual), true);
  } finally { globalThis.__state.settings = {}; }
});

test('线路在这台给不给 IPv6:单独选了且有那个地址才算;自定义地址看这台拿得到的那几条里有没有写成这台自己的 IPv6', () => {
  assert.equal(lines.lineUsesV6({ nodeFamily: { 1: 'v6' } }, dual), true);
  assert.equal(lines.lineUsesV6({ nodeFamily: { 3: 'v6' } }, v6Missing), false); // 没有 IPv6:订阅里退回 IPv4
  assert.equal(lines.lineUsesV6({ nodeFamily: { 2: 'v4' } }, dualV6), false);
  assert.equal(lines.lineUsesV6({}, dualV6), true);
  assert.equal(lines.lineUsesV6({ nodeFamily: '{"1":"v6"}' }, dual), true); // 接口里是 JSON 字符串
  // 自定义地址整体替换服务器地址:写成 IPv4 / 域名的不算(单独选了 v6 也不算),写成这台自己 IPv6 的算(审查第 9 条),
  // 写法不同(大写、补零、方括号)也认
  assert.equal(lines.lineUsesV6({ nodeFamily: { 1: 'v6' }, addrs: [{ server: '1.2.3.4' }] }, dual), false);
  assert.equal(lines.lineUsesV6({ addrs: [{ server: 'hk.example.com' }] }, dualV6), false);
  assert.equal(lines.lineUsesV6({ addrs: [{ server: '::ffff:1.2.3.4' }] }, dual), false); // IPv4 映射地址按 IPv4
  assert.equal(lines.lineUsesV6({ addrs: '[{"server":"[2001:DB8:0::1]"}]' }, dual), true);
  assert.equal(lines.lineUsesV6({ addrs: [{ server: '2001:db8::4' }] }, manual6), true); // 手填的连接地址也是这台的
  // 别的 IPv6(国内中转、CDN 的入口)不算这台的,写了 node_id 也一样:这台不用为它放行 IPv6
  assert.equal(lines.lineUsesV6({ addrs: [{ server: '2001:db8::9' }] }, dual), false);
  assert.equal(lines.lineUsesV6({ addrs: [{ server: '240e:1:2::1', server_port: 30000, node_id: 1 }] }, dual), false);
  assert.equal(lines.lineUsesV6({ addrs: [{ server: '2001:db8::5' }] }, v6Missing), false); // 这台根本没有 IPv6
  // node_id 写了别的服务器的地址这台拿不到;键名不分大小写(老数据)
  assert.equal(lines.lineUsesV6({ addrs: [{ server: '2001:db8::1', node_id: 2 }] }, dual), false);
  assert.equal(lines.lineUsesV6({ addrs: [{ Server: '2001:db8::1', Node_Id: 1 }] }, dual), true);
});

test('IPv6 规范写法:补全、去前导零、小写;不是 IPv6 的返回空', () => {
  assert.equal(lines.v6Norm('[2001:DB8:0::1]'), '2001:db8:0:0:0:0:0:1');
  assert.equal(lines.v6Norm('2001:0db8::0001'), lines.v6Norm('2001:db8::1'));
  assert.equal(lines.v6Norm('::'), '0:0:0:0:0:0:0:0');
  assert.equal(lines.v6Norm('::ffff:1.2.3.4'), '0:0:0:0:0:ffff:102:304');
  assert.equal(lines.v6Norm('1:2:3:4:5:6:7:8'), '1:2:3:4:5:6:7:8');
  for (const bad of ['', '1.2.3.4', 'hk.example.com', '1:2', '1::2::3', '1:2:3:4:5:6:7:8::', '12345::1', '::1.2.3.256']) assert.equal(lines.v6Norm(bad), '', bad);
});

test('"全部服务器"的线路:单独选了 IP 版本的、以及线路在上面走 IPv6 的服务器都列出来(审查第 15 条)', () => {
  globalThis.__state.nodes = [dual, dualV6, v6Missing, pure6, { ...pure6, id: 6, enabled: false }];
  assert.deepEqual(lines.allServersShown({}), [2, 5]); // 默认给 IPv6 的两台(停用的那台不列)
  assert.deepEqual(lines.allServersShown({ nodeFamily: { 1: 'v6', 3: 'v4' } }), [1, 2, 3, 5]);
  assert.deepEqual(lines.allServersShown({ addrs: [{ server: '1.2.3.4' }] }), []);
  assert.deepEqual(lines.allServersShown({ addrs: [{ server: '2001:db8::5' }, { server: '240e::1' }] }), [5]); // 只有 5 自己的 IPv6
});

test('表单里的这条线路:名字、协议、端口、自定义地址;UDP 线路和测出不通的直接展开自检要点', () => {
  globalThis.__fv = { 'f-name': ' hy6 ', 'f-protocol': 'hysteria2', 'f-port': '8444', 'f-addrs': '' };
  const l = lines.formLine();
  assert.deepEqual(l, { name: 'hy6', protocol: 'hysteria2', port: 8444, addrs: [] });
  globalThis.__v6 = { 1: { state: 'ok' }, 2: { state: 'down' } };
  assert.equal(lines.v6TipsOpen(l, [dual]), true); // UDP:测不了,只能照着要点抓包
  assert.equal(lines.v6TipsOpen({ ...l, protocol: 'trojan' }, [dual]), false);
  assert.equal(lines.v6TipsOpen({ ...l, protocol: 'trojan' }, [dual, dualV6]), true);
  globalThis.__v6 = {};
});

test('表单:按勾选的服务器与下拉算出哪些服务器走 IPv6(全不勾 = 全部;填了自定义地址的看自定义地址)', () => {
  globalThis.__state.nodes = [dual, dualV6, v6Missing];
  cbs = [{ value: '1', checked: true }, { value: '2', checked: false }, { value: '3', checked: true }];
  fams = { 1: 'v6', 3: 'v6' };
  globalThis.__fv = { 'f-addrs': '' };
  assert.deepEqual(lines.formV6Servers().map(n => n.id), [1]);
  cbs = cbs.map(c => ({ ...c, checked: false }));
  assert.deepEqual(lines.formV6Servers().map(n => n.id), [1, 2]);
  globalThis.__fv = { 'f-addrs': '[{"server":"2001:db8::2"}]' };
  assert.deepEqual(lines.formV6Servers().map(n => n.id), [2]); // 没写 node_id:每台都拿到这个地址,但它只是 2 自己的 IPv6
  globalThis.__fv = { 'f-addrs': '[{"server":"2001:db8::9"}]' };
  assert.deepEqual(lines.formV6Servers(), []); // 中转的 IPv6:哪台都不用为它放行 IPv6
  globalThis.__fv = { 'f-addrs': '[{"server":"2001:db8::1","node_id":1},{"server":"240e::1","node_id":3}]' };
  assert.deepEqual(lines.formV6Servers().map(n => n.id), [1]);
  globalThis.__fv = { 'f-addrs': '[{"server":"1.2.3.4"}]' };
  assert.deepEqual(lines.formV6Servers(), []);
  globalThis.__fv = {};
});

// 线路详情「测大陆连通」:一个地址一行的结论怎么写(t 在这里原样返回键名)
test('测大陆连通的一行:还在测、测不了、IPv6、TCP、UDP 各写什么', () => {
  const v = lines.lineReachVerdict;
  const groups = [{ key: 'cm', state: 'ok', ok: 3, total: 3 }, { key: 'ct', state: 'down', ok: 0, total: 3 }, { key: 'cu', state: 'ok', ok: 2, total: 3 }, { key: 'hk', state: 'ok', ok: 2, total: 2 }];
  // 还在测:只有一个转圈,没有结论
  assert.deepEqual(v({ state: 'pending', target: '203.0.113.1', port: 443 }), { label: 'reach.running', tone: '', title: '', chips: '', wait: true });
  // UDP 又走 IPv6:测点测不了,如实写「未测」并说怎么自己确认
  const skip = v({ state: 'skipped', skip: 'udp6', udp: true, v6: true, target: '2001:db8::1', port: 4545 });
  assert.deepEqual([skip.label, skip.tone, skip.title, skip.chips], ['reach.v6.s.udpLine', '', 'reach.v6.lineUdp', '']);
  // IPv6 的地址:用 IPv6 入站那一套的结论和解释
  const six = v({ state: 'done', v6: true, target: '2001:db8::1', port: 443, v6r: { state: 'cndown', scope: 'both' } });
  assert.deepEqual([six.label, six.tone, six.title, six.chips], ['v6.cndown', 'danger', 'why cndown', '[v6:cndown]']);
  assert.equal(v({ state: 'done', v6: true, target: '2001:db8::1', port: 443, error: 'x' }).label, 'v6.error', '没带结果的按没测成算');
  // TCP:结论照服务器页的叫法;小标只有三家运营商,香港对照写在悬停里
  const tcp = v({ state: 'done', verdict: 'partial', groups });
  assert.deepEqual([tcp.label, tcp.tone, tcp.chips], ['reach.v.partial', 'warn', '[cm:ok][ct:down][cu:ok]']);
  assert.match(tcp.title, /reach\.x\.partial/);
  assert.match(tcp.title, /reach\.g\.hk/);
  assert.equal(v({ state: 'done', verdict: 'ok', groups }).label, 'reach.v.ok');
  // 大陆、香港都连不上:不写「境外也不通」(国内中转入口本来就可能只放行大陆),写「都不可达」,解释用提示里的那一句
  const both = v({ state: 'done', verdict: 'abroadDown', note: 'bothDown', groups: [] });
  assert.deepEqual([both.label, both.tone, both.title], ['ext.reachBothDown', 'danger', 'ext.reachNote.bothDown']);
  // UDP 的线路只 ping 了地址:通的时候不写「正常」
  const udp = v({ state: 'done', udp: true, verdict: 'ok', note: 'udpPing', groups });
  assert.deepEqual([udp.label, udp.tone], ['line.reach.pingOk', 'ok']);
  assert.match(udp.title, /ext\.reachNote\.udpPing/);
  assert.equal(v({ state: 'done', udp: true, verdict: 'blocked', note: 'udpPing', groups }).label, 'reach.v.blocked', 'ping 都不通的照常写结论');
  // 没测成:不画运营商的小标,原因在悬停里
  const err = v({ state: 'done', verdict: 'error', error: '额度不够', groups });
  assert.deepEqual([err.label, err.chips, err.title], ['reach.v.error', '', 'reach.x.error']);
});

// ---- 协议 × 加密方式(用户 11-26:「不适配的线路组合…在保存的时候或者选择的时候就应该拦」「在前端选择的时候就隐藏或者灰色不让选」)----
// i18n 的桩原样返回键名,所以这里比的是「用了哪条文案」;哪些配得上和后端是不是一张表由 web/combo_test.go(Go 那边)核对。
test('协议配不上的加密方式:表单里置灰;库里存着配不上的换成默认方式并写明', () => {
  assert.equal(lines.comboWhy('hysteria2', 'reality'), 'line.combo.quic');
  assert.equal(lines.comboWhy('tuic', 'reality'), 'line.combo.quic');
  for (const p of ['anytls', 'vmess', 'http']) assert.equal(lines.comboWhy(p, 'reality'), 'line.combo.noLink', p);
  for (const p of ['hysteria2', 'tuic', 'anytls']) assert.equal(lines.comboWhy(p, 'none'), 'line.combo.needTls', p);
  for (const p of ['shadowsocks', 'socks', 'mixed']) for (const m of ['cert', 'reality']) assert.equal(lines.comboWhy(p, m), 'line.combo.noTls', p + m);
  const fits = { vless: ['cert', 'reality', 'none'], trojan: ['cert', 'reality', 'none'], vmess: ['cert', 'none'], http: ['cert', 'none'], hysteria2: ['cert'], tuic: ['cert'], anytls: ['cert'], shadowsocks: ['none'], socks: ['none'], mixed: ['none'] };
  for (const [p, ms] of Object.entries(fits)) for (const m of ms) assert.equal(lines.comboWhy(p, m), '', p + '+' + m);
  assert.equal(lines.comboWhy('nope', 'reality'), ''); // 不认识的协议、不认识的方式不归它管
  assert.equal(lines.comboWhy('vless', 'weird'), '');

  const btn = (html, m) => html.match(new RegExp('<button type="button" data-tls="' + m + '"[^>]*>'))[0];
  // Hysteria2:三格都在,只有「证书」能点
  let html = lines.dynSection('hysteria2', {}, {}, {});
  assert.match(btn(html, 'cert'), /class="active">/);
  for (const m of ['reality', 'none']) assert.match(btn(html, m), /class="off" aria-disabled="true" title="line\.combo\.(quic|needTls)">/, m);
  assert.match(html, /id="f-tlsmode" value="cert"/);
  assert.match(html, /id="f-combo-msg" hidden>/); // 新建:没有「已换成」那句
  // VLESS:三种都能点
  html = lines.dynSection('vless', {}, {}, {});
  for (const m of ['cert', 'reality', 'none']) assert.doesNotMatch(btn(html, m), /off|aria-disabled/, m);
  assert.match(btn(html, 'reality'), /class="active">/);
  // 库里存着 Hysteria2 + Reality(以前存得下):换成证书,并写明换了什么
  html = lines.dynSection('hysteria2', { mode: 'reality', reality: { private_key: 'k' } }, {}, {});
  assert.match(html, /id="f-tlsmode" value="cert"/);
  assert.match(btn(html, 'cert'), /class="active">/);
  assert.match(btn(html, 'reality'), /class="off"/);
  assert.match(html, /id="f-combo-msg" >line\.combo\.fixed</);
  // VMess + Reality:换成这个协议默认的「不加密」
  html = lines.dynSection('vmess', { mode: 'reality' }, {}, {});
  assert.match(html, /id="f-tlsmode" value="none"/);
  assert.match(html, /id="f-combo-msg" >line\.combo\.fixed</);
  // 配得上的原样
  html = lines.dynSection('trojan', { mode: 'none' }, {}, {});
  assert.match(html, /id="f-tlsmode" value="none"/);
  assert.match(html, /id="f-combo-msg" hidden>/);
});

test('能存、但有的客户端连不上的两种配法常显一句;列表里给配不上的线路挂标;算法下拉不列起不来的', () => {
  assert.equal(lines.comboNote('trojan', 'none', 'tcp'), 'line.trojanPlain');
  assert.equal(lines.comboNote('trojan', 'none', 'ws'), 'line.trojanPlain');
  assert.equal(lines.comboNote('vless', 'reality', 'ws'), 'line.realityTr');
  assert.equal(lines.comboNote('trojan', 'reality', 'http'), 'line.realityTr');
  for (const tr of ['tcp', 'grpc', 'httpupgrade']) assert.equal(lines.comboNote('vless', 'reality', tr), '', tr); // httpupgrade 有它自己那句
  assert.equal(lines.comboNote('vless', 'cert', 'ws'), '');
  assert.equal(lines.comboNote('vless', 'none', 'ws'), '');
  assert.match(lines.comboBadge({ protocol: 'hysteria2', tls: { mode: 'reality' } }), /badge danger[^]*line\.combo\.bad/);
  assert.match(lines.comboBadge({ protocol: 'vmess', tls: '{"mode":"reality"}' }), /line\.combo\.bad/); // 接口里是 JSON 字符串
  assert.equal(lines.comboBadge({ protocol: 'hysteria2', tls: { mode: 'cert' } }), '');
  assert.equal(lines.comboBadge({ protocol: 'hysteria2' }), ''); // 没写 = 这个协议的默认方式
  assert.equal(lines.comboBadge({ protocol: 'vless', tls: { mode: 'reality' } }), '');
  assert.ok(!lines.SS_METHODS.includes('2022-blake3-chacha20-poly1305') && !lines.SS_METHODS.includes('none'));
});
