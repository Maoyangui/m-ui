// Live Demo 冒烟测试:浏览器里把 site/dist 按线上路径(/m-ui/)回填(page.route,不在本机起监听端口),打开 /m-ui/demo/,
// 检查:页面 200、没有 JS 报错、没有任何 /api/ 或外部请求、几个主要页面都渲染出演示数据、
// 演示里的增删改在本页生效、刷新后复原、手机宽度不出现横向滚动、fixture 里没有非文档保留的 IP 或未抹掉的密钥。
//
// 还点一遍本版的新界面:帮助说明按钮、续费 / 换套餐对话框、落地页 logo 上传、IPv6 入站检测、「握手失败」筛选、主机容灾(角色标签、备用卡片、设置页就绪检查)、证书续期、还原提示,
// 写操作后要有"演示模式,刷新即恢复"的提示。
//
//   node site/build.mjs && npm i --no-save playwright-core && node site/tools/demo-smoke.mjs [en|zh]
//
// 不带参数时中英文界面各跑一遍。用本机 Chrome(CHROME_CHANNEL,默认 chrome),和截图脚本一致,不下载浏览器;
// Chrome 经管道(--remote-debugging-pipe)控制,不开调试端口。
import { readFileSync, existsSync, statSync } from 'node:fs';
import { deflateSync, crc32 } from 'node:zlib';
import { join, dirname, extname } from 'node:path';
import { fileURLToPath } from 'node:url';
import { hostname } from 'node:os';
import { chromium } from 'playwright-core';

const ROOT = join(dirname(fileURLToPath(import.meta.url)), '..');
const DIST = join(ROOT, 'dist');
const BASE = '/m-ui/';
const TYPES = { '.html': 'text/html; charset=utf-8', '.js': 'text/javascript', '.css': 'text/css', '.json': 'application/json', '.png': 'image/png', '.svg': 'image/svg+xml', '.ico': 'image/x-icon', '.webp': 'image/webp', '.woff2': 'font/woff2', '.xml': 'application/xml', '.txt': 'text/plain' };
const failures = [];
const fail = m => { failures.push(m); console.log('✗', m); };
const pass = m => console.log('✓', m);

if (!existsSync(join(DIST, 'demo', 'index.html'))) { console.log('site/dist/demo 不存在,先 node site/build.mjs'); process.exit(1); }

// ---- 1. fixture 静态检查(不需要浏览器)----
const fixPath = join(DIST, 'demo', 'js', 'fixtures.json');
const raw = readFileSync(fixPath, 'utf8');
const fx = JSON.parse(raw);
const fixturesOnly = JSON.stringify(fx.fixtures);
const okIp = ip => /^(192\.0\.2|198\.51\.100|203\.0\.113)\./.test(ip) || /^(127\.|0\.0\.0\.0|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.|104\.28\.)/.test(ip);
const badIps = [...new Set((fixturesOnly.replace(/Chrome\/[\d.]+/g, '').match(/\b(?:\d{1,3}\.){3}\d{1,3}\b/g) || []).filter(ip => ip.split('.').every(o => Number(o) <= 255) && !okIp(ip)))];
if (badIps.length) fail(`fixture 里有非文档保留的 IPv4:${badIps.join(', ')}`); else pass('fixture 只含文档保留 IP');
const SECRET = /private_key|privatekey|password|secret|apitoken|agenttoken|totp|(^|_)token$/i;
const leaks = [];
const walk = (v, k = '', p = '') => { if (Array.isArray(v)) v.forEach((x, i) => walk(x, '', `${p}[${i}]`)); else if (v && typeof v === 'object') for (const [kk, vv] of Object.entries(v)) walk(vv, kk, p + '.' + kk); else if (typeof v === 'string' && k !== 'subToken' && SECRET.test(k) && v.length > 3 && !v.startsWith('demo-')) leaks.push(p); };
walk(fx.fixtures);
if (leaks.length) fail(`fixture 里有未抹掉的密钥字段:${leaks.slice(0, 5).join(', ')}`); else pass('fixture 密钥字段已全部替换为占位');
const host = hostname();
if (host.length > 3 && raw.includes(host)) fail(`fixture 里出现了本机主机名 ${host}`); else pass('fixture 不含本机主机名');
if (/(?:[0-9a-f]{1,4}:){4,7}[0-9a-f]{0,4}/i.test(fixturesOnly.replace(/2001:db8::10/g, ''))) fail('fixture 里有未抹掉的 IPv6'); else pass('fixture 不含真实 IPv6');
if (!(fx.fixtures['GET users'] || []).some(u => u.name === 'demo-alice')) fail('fixture 里没有 demo-alice'); else pass('fixture 含演示用户');
// 「建议 / 支持」页在面板里是 Go 模板,演示站要预先按中英渲染(build.mjs 的 buildDemoSupport);原样拷过去会把 {{…}} 露给访客
for (const [lang, title] of [['zh', '建议与支持'], ['en', 'Feedback &amp; Support']]) {
  const f = join(DIST, 'demo', `support.${lang}.html`);
  const s = existsSync(f) ? readFileSync(f, 'utf8') : '';
  if (!s) fail(`演示站没有 support.${lang}.html`);
  else if (s.includes('{{')) fail(`support.${lang}.html 里还有模板语法`);
  else if (!s.includes(`<title>${title}`)) fail(`support.${lang}.html 的标题不对`);
  else pass(`支持页 ${lang} 已渲染(无模板语法)`);
}
if (!existsSync(join(DIST, 'demo', 'support-qr.png'))) fail('演示站没有打赏二维码 support-qr.png'); else pass('支持页二维码在');

// ---- 2. 路径前缀与 GitHub Pages 一致:浏览器里拦下请求,从 site/dist 回填,不起本地服务 ----
const origin = 'https://demo-smoke.invalid';
const DEMO = `${origin}${BASE}demo/`;
async function serveDist(ctx) {
  await ctx.route('**/*', route => {
    const url = new URL(route.request().url());
    if (url.origin !== origin) return route.abort('blockedbyclient'); // 外部请求一律拦下(下面的请求审计会记到)
    const p = decodeURIComponent(url.pathname);
    if (!p.startsWith(BASE)) return route.fulfill({ status: 404, body: 'not found' });
    let file = join(DIST, p.slice(BASE.length));
    if (existsSync(file) && statSync(file).isDirectory()) file = join(file, 'index.html');
    if (!existsSync(file) || statSync(file).isDirectory()) return route.fulfill({ status: 404, body: 'not found' });
    return route.fulfill({ status: 200, contentType: TYPES[extname(file)] || 'application/octet-stream', body: readFileSync(file) });
  });
}
// 一张 w×h 的纯色 PNG(给 logo 上传用)
function makePng(w, h) {
  const chunk = (type, data) => { const len = Buffer.alloc(4); len.writeUInt32BE(data.length); const td = Buffer.concat([Buffer.from(type), data]); const crc = Buffer.alloc(4); crc.writeUInt32BE(crc32(td) >>> 0); return Buffer.concat([len, td, crc]); };
  const ihdr = Buffer.alloc(13); ihdr.writeUInt32BE(w, 0); ihdr.writeUInt32BE(h, 4); ihdr[8] = 8; ihdr[9] = 2;
  const row = Buffer.concat([Buffer.from([0]), Buffer.alloc(w * 3, 0x40)]);
  return Buffer.concat([Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]), chunk('IHDR', ihdr), chunk('IDAT', deflateSync(Buffer.concat(Array(h).fill(row)))), chunk('IEND', Buffer.alloc(0))]);
}

// ---- 3. 浏览器 ----
const browser = await chromium.launch({ channel: process.env.CHROME_CHANNEL || 'chrome', headless: true });
const langs = process.argv[2] ? [process.argv[2]] : ['en', 'zh'];
for (const lang of langs) {
console.log(`\n==== ${lang === 'zh' ? '中文界面' : 'English UI'} ====`);
const ctx = await browser.newContext({ viewport: { width: 1280, height: 800 }, locale: lang === 'zh' ? 'zh-CN' : 'en-US' });
await serveDist(ctx);
await ctx.addInitScript(l => { try { localStorage.setItem('m-ui-lang', l); } catch {} }, lang);
const page = await ctx.newPage();
const errors = [], requests = [], badResponses = [];
page.on('console', m => { if (m.type() === 'error') errors.push(m.text()); });
page.on('pageerror', e => errors.push(String(e)));
page.on('request', r => requests.push(r.url()));
page.on('response', r => { if (r.status() >= 400) badResponses.push(`${r.status()} ${r.url()}`); });
// 页面图标(logo.svg)在翻页 / 刷新的瞬间常被浏览器中断(net::ERR_ABORTED,main 上原来就时有时无):只放过这一种,别的失败照样算
page.on('requestfailed', r => { const why = (r.failure() || {}).errorText || ''; if (why === 'net::ERR_ABORTED' && r.url().endsWith('/logo.svg')) return; badResponses.push(`failed ${r.url()} ${why}`); });

const first = await page.goto(DEMO + '#/dashboard', { waitUntil: 'networkidle' });
if (first.status() !== 200) fail(`/demo/ 返回 ${first.status()}`); else pass('/demo/ 200');
await page.waitForSelector('#page', { timeout: 15000 });
await page.waitForTimeout(800);
if (await page.locator('#demo-bar').count()) pass('演示提示条已显示'); else fail('没有演示提示条 #demo-bar');
if (await page.locator('#login:not([hidden])').count()) fail('演示页显示了登录框'); else pass('不需要登录');

const expect = { dashboard: /online|在线|users|用户/i, users: /demo-alice/, lines: /Tokyo-HY2/, nodes: /Frankfurt/, upstreams: /./, plans: /./, resellers: /./, exts: /./, settings: /./, cert: /./, ops: /./, fw: /ufw/, backup: /./, logs: /./, admin: /./, account: /./ };
for (const [route, re] of Object.entries(expect)) {
  await page.goto(`${DEMO}#/${route}`);
  await page.waitForTimeout(700);
  const text = (await page.locator('#page').innerText().catch(() => '')).trim();
  if (text.length < 20) fail(`#/${route} 页面几乎为空`); else if (/Cannot read properties|is not defined|TypeError|undefined \(reading/.test(text)) fail(`#/${route} 页面渲染出错:${text.slice(0, 120)}`); else if (!re.test(text)) fail(`#/${route} 没渲染出预期内容`); else pass(`#/${route} 渲染正常(${text.length} 字符)`);
}

// 深链接:直接打开用户页也应到用户页
await page.goto(`${DEMO}#/users`, { waitUntil: 'networkidle' });
await page.waitForTimeout(500);
if (/demo-bob/.test(await page.locator('#page').innerText())) pass('深链接 /demo/#/users 直达用户页'); else fail('深链接 /demo/#/users 未直达用户页');

// 写操作在内存里生效,刷新后复原
const mut = await page.evaluate(async () => {
  const m = await import('./js/api.js');
  const created = await m.post('users', { name: 'smoke-test', enabled: true, lineIds: [1] });
  const listed = (await m.get('users')).some(u => u.name === 'smoke-test');
  await m.post(`users/${created.id}/reset`, {});
  await m.del(`users/${created.id}`);
  const gone = !(await m.get('users')).some(u => u.name === 'smoke-test');
  const again = await m.post('users', { name: 'smoke-test-2', enabled: true, lineIds: [1] });
  return { id: created.id, listed, gone, again: !!again.id };
});
if (mut.listed && mut.gone && mut.again) pass('演示写操作(新建 / 重置 / 删除)在内存里生效'); else fail(`演示写操作异常:${JSON.stringify(mut)}`);
await page.reload({ waitUntil: 'networkidle' });
await page.waitForTimeout(600);
if (/smoke-test-2/.test(await page.locator('#page').innerText())) fail('刷新后改动没有复原'); else pass('刷新后复原');

// 证书库、套餐绑定规则、外部节点改名:新接口在演示里也要能走通
const fresh = await page.evaluate(async () => {
  const m = await import('./js/api.js');
  const c = await m.get('cert');
  await m.post('cert/use', { name: '*.example.net', target: 'panel' });
  const c2 = await m.get('cert');
  const plans = await m.get('plans?all=1');
  await m.put('plans/2', { ...plans[1], ruleIds: [1] });
  const plans2 = await m.get('plans');
  const rule = await m.get('rules/1');
  const ex = await m.get('exts');
  const before = await m.get('exts/1/nodes'); // 隐藏 / 改名按节点指纹(key)只收增量,带版本号
  const keyOf = n => before.nodes.find(x => x.name === n).key;
  await m.put('exts/1/nodes/prefs', { rev: before.rev, hide: [{ key: keyOf('HK-1') }], rename: [{ key: keyOf('JP-2'), to: '日本二号' }] });
  const nodes = await m.get('exts/1/nodes');
  const tmpl = await m.get('sub-templates');
  return {
    certs: c.certs.length, picked: c2.certs.find(x => x.name === '*.example.net').forPanel, panel: c2.panelCert,
    planRules: plans2[1].ruleIds, rulePlans: rule.planIds, exts: ex.length,
    hidden: nodes.nodes.find(n => n.name === 'HK-1').hidden, renamed: nodes.nodes.find(n => n.name === 'JP-2').rename, keyword: nodes.nodes.find(n => n.name.includes('官网')).keyword,
    tmpl: !!tmpl.clash && !!tmpl.singbox,
  };
});
if (fresh.certs === 3 && fresh.picked && /_\.example\.net/.test(fresh.panel) && fresh.planRules.includes(1) && fresh.rulePlans.includes(2) && fresh.exts === 1 && fresh.hidden && fresh.renamed === '日本二号' && fresh.keyword && fresh.tmpl) pass('证书库 / 套餐绑定规则 / 外部节点筛选 / 订阅模板在演示里走得通');
else fail(`新接口演示异常:${JSON.stringify(fresh)}`);
await page.reload({ waitUntil: 'networkidle' });
await page.waitForTimeout(400);

// 界面上真的点一下:切到 lines 页,点第一条线路的开关(演示应当成功而不是 403)
await page.goto(`${DEMO}#/lines`); await page.waitForTimeout(600);
const toggle = page.locator('#page input[type=checkbox], #page .switch, #page [data-toggle]').first();
if (await toggle.count()) { await toggle.click().catch(() => {}); await page.waitForTimeout(400); pass('线路开关可点击'); }

// 本版新界面:帮助按钮、续费 / 换套餐对话框、logo 上传、IPv6 入站检测、握手失败、证书续期状态、还原提示
const note = lang === 'zh' ? '演示模式,刷新即恢复' : 'Demo mode: resets on refresh';
const toastText = () => page.locator('#toast').innerText().catch(() => '');
await page.goto(`${DEMO}#/dashboard`); await page.waitForTimeout(1000);
const help = await page.locator('#btn-help').getAttribute('href').catch(() => '');
// 帮助说明 0.8.3 起在帮助站(单独部署),演示里不再带一份
if (help && help.startsWith(`https://help.godusevpn.org/${lang}.html`)) pass(`帮助说明按钮指向帮助站 ${help}`); else fail(`帮助说明按钮地址不对:${help}`);
if (existsSync(join(DIST, 'demo', 'help'))) fail('演示站里还带着帮助页(应该只在帮助站)'); else pass('演示站不再带帮助页');
// 最近入站连接是一张表三档筛选(连接 / 被拒 / 握手失败),默认显示「连接」;握手 / 认证失败要点「握手失败」才列出
const dashText = await page.locator('#page').innerText();
if (/2001:db8:1:2::8/.test(dashText)) pass('最近入站连接含 IPv6 来源'); else fail('最近入站连接没有 IPv6 来源');
const failSeg = page.locator('#dash-conn-seg [data-act="dash.connF"][data-id="failed"]');
if (await failSeg.count()) {
  const segLabel = (await failSeg.innerText()).trim();
  if (/2/.test(segLabel)) pass(`「握手失败」筛选按钮写出条数:${segLabel}`); else fail(`「握手失败」筛选按钮没写条数:${segLabel}`);
  await failSeg.click(); await page.waitForTimeout(500);
  const failText = await page.locator('#dash-conns').innerText().catch(() => '');
  if (/198\.51\.100\.23/.test(failText) && /203\.0\.113\.99/.test(failText)) pass('「握手失败」筛选列出握手 / 认证失败的来源'); else fail(`「握手失败」筛选里没有握手 / 认证失败的来源:${failText.slice(0, 200)}`);
  if (/198\.51\.100\.23|203\.0\.113\.99/.test(dashText)) fail('「连接」筛选里混进了握手失败的来源'); else pass('「连接」筛选里不含握手失败的来源');
} else fail('最近入站连接没有「握手失败」筛选');

await page.goto(`${DEMO}#/users`); await page.waitForTimeout(800);
await page.locator('[data-act="user.renew"]').first().evaluate(b => b.click());
await page.waitForTimeout(900);
if (await page.locator('#modal:not([hidden]) #f-periods').count()) pass('续费对话框打开(带期数)'); else fail('续费对话框没打开');
if ((await page.locator('#rn-preview').innerText().catch(() => '')).trim()) pass('续费对话框显示预览'); else fail('续费对话框没有预览');
await page.fill('#f-periods', '3');
await page.waitForTimeout(600);
await page.click('#modal-save'); await page.waitForTimeout(1300);
const t1 = await toastText();
if (t1.includes(note)) pass(`续费后提示「${t1}」`); else fail(`续费后没有演示提示:${t1}`);
await page.locator('[data-act="user.change"]').first().evaluate(b => b.click());
await page.waitForTimeout(1000);
if (await page.locator('#modal:not([hidden])').count()) pass('换套餐对话框打开'); else fail('换套餐对话框没打开');
await page.click('#modal-cancel').catch(() => {});
await page.waitForTimeout(300);

await page.goto(`${DEMO}#/settings`); await page.waitForTimeout(900);
const fileInput = page.locator('#set-logo-file');
if (await fileInput.count()) {
  await fileInput.setInputFiles({ name: 'logo.png', mimeType: 'image/png', buffer: makePng(240, 80) });
  await page.waitForTimeout(1600);
  const logo = await page.evaluate(async () => (await (await import('./js/api.js')).get('sub-logo')));
  const t2 = await toastText();
  if (logo && logo.set) pass('落地页 logo 上传在演示里生效'); else fail('落地页 logo 上传没生效');
  if (t2.includes(note)) pass(`logo 上传后提示「${t2}」`); else fail(`logo 上传后没有演示提示:${t2}`);
} else fail('设置页没有 logo 上传');

await page.goto(`${DEMO}#/nodes`); await page.waitForTimeout(1000);
if (await page.locator('#page .rc', { hasText: 'v6' }).count()) pass('服务器页显示 IPv6 入站检测'); else fail('服务器页没有 IPv6 入站检测');
// 按服务器名找那一行(服务器按分组分段后,行的先后不固定)
await page.locator('#nodes-body tr', { hasText: 'Frankfurt' }).locator('[data-act="reach.detail"]').first().evaluate(b => b.click()).catch(() => {});
await page.waitForTimeout(700);
if (/2001:db8:7::30/.test(await page.locator('#drawer-body').innerText().catch(() => ''))) pass('大陆连通详情里有 IPv6 入站一节'); else fail('大陆连通详情没有 IPv6 入站');
await page.keyboard.press('Escape');

// 主机容灾:服务器页的角色标签(主机 · 本机、备用 1、备用 2)、点开的卡片、设置页的容灾卡片与就绪检查
await page.goto(`${DEMO}#/nodes`); await page.waitForTimeout(1000);
const chips = await page.locator('#page .role-chip').allInnerTexts();
const want = lang === 'zh' ? ['主机', '备用 1', '备用 2'] : ['Master', 'Standby 1', 'Standby 2'];
if (want.every(w => chips.some(c => c.includes(w)))) pass(`服务器页显示容灾角色:${chips.map(c => c.replace(/\s*▾/, '')).join(' / ')}`); else fail(`服务器页容灾角色不对:${JSON.stringify(chips)}`);
await page.locator('#page .role-chip.k-standby').first().evaluate(b => b.click()).catch(() => {});
await page.waitForTimeout(900);
const card = await page.locator('.ha-pop').innerText().catch(() => '');
if (card && /[0-9a-f]{16}/.test(card) && !/ha\.|\{[a-z]+\}|undefined|NaN/.test(card)) pass('备用卡片显示副本时间与公钥指纹'); else fail(`备用卡片内容不对:${card.slice(0, 160)}`);
if (/(演示模式|Demo mode)/.test(card) && await page.locator('.ha-pop [data-act="ha.setMaster"][disabled]').count()) pass('卡片里「设为主机」写明演示不真做'); else fail('卡片里的「设为主机」没写明演示模式');
await page.keyboard.press('Escape');
await page.goto(`${DEMO}#/settings`); await page.waitForTimeout(1200);
const haCard = await page.locator('#ha-card').innerText().catch(() => '');
const ready = await page.locator('#ha-card .ha-check li').count();
const confirmSel = await page.locator('#ha-card input[name="ha-mode"][value="confirm"]').isChecked().catch(() => false);
if (ready >= 5 && confirmSel && !/ha\.ready|\{[a-z]+\}|undefined/.test(haCard)) pass(`设置页主机容灾:默认「先确认再接任」,就绪检查 ${ready} 项`); else fail(`设置页主机容灾卡片不对(选中确认模式:${confirmSel},检查 ${ready} 项):${haCard.slice(0, 160)}`);

// 设置页的保存条:改一项就在底部浮出来;清单里逐项列出(容灾卡片的改动也算),能单独撤销;保存后收起
await page.locator('#set-subUpdates').fill('8');
await page.waitForTimeout(300);
const barTxt = await page.locator('#set-bar:not([hidden])').innerText().catch(() => '');
if (/1/.test(barTxt)) pass('设置页改一项后底部浮出保存条'); else fail(`设置页改动后没有保存条:${barTxt.slice(0, 80)}`);
await page.locator('#ha-card input[name="ha-mode"][value="auto"]').check().catch(() => {});
await page.waitForTimeout(300);
await page.locator('[data-act="set.barToggle"]').click().catch(() => {});
await page.waitForTimeout(300);
const barRows = await page.locator('#set-bar .sb-row').count();
if (barRows === 2) pass('保存条清单列出两处改动(含主机容灾)'); else fail(`保存条清单行数不对:${barRows}`);
await page.locator('#set-bar .sb-row [data-act="set.undo"]').last().click().catch(() => {}); // 撤销容灾那一项
await page.waitForTimeout(300);
if (await page.locator('#ha-card input[name="ha-mode"][value="confirm"]').isChecked().catch(() => false)) pass('保存条里单独撤销一项,控件跟着还原'); else fail('撤销后容灾模式没还原');
await page.locator('[data-act="set.saveAll"]').click().catch(() => {});
await page.waitForTimeout(1500);
if (await page.locator('#set-bar[hidden]').count()) pass('保存后保存条收起'); else fail('保存后保存条还在');

await page.goto(`${DEMO}#/cert`); await page.waitForTimeout(900);
const renewCells = await page.locator('#page [data-act="cert.autorenew"]').count();
if (renewCells) pass(`证书页显示自动续期状态(${renewCells} 个开关)`); else fail('证书页没有自动续期一列');
await page.locator('#page [data-act="cert.renew"]').first().evaluate(b => b.click()).catch(() => {});
await page.waitForTimeout(800);
if (await page.locator('#modal:not([hidden])').count()) await page.click('#modal-save').catch(() => {});
await page.waitForTimeout(1200);
const t3 = await toastText();
if (t3.includes(note)) pass(`证书续期后提示「${t3}」`); else fail(`证书续期后没有演示提示:${t3}`);

await page.goto(`${DEMO}?restore=1#/dashboard`); await page.waitForTimeout(1000);
if (await page.locator('#restore-bar').count()) {
  pass('还原提示条能显示');
  await page.click('#restore-ack'); await page.waitForTimeout(500);
  if (await page.locator('#restore-bar').count()) fail('还原提示「知道了」点了没消失'); else pass('还原提示「知道了」生效');
} else fail('?restore=1 时没有还原提示条');

// 故障处理掉以后,提醒要跟着消失(演示里的故障状态跟着操作走;以前巡检结果是一份死数据,修好了、删掉了还在报)
await page.goto(`${DEMO}#/dashboard`); await page.waitForTimeout(1000);
const attnOf = () => page.locator('#dash-attn-card').innerText().catch(() => '');
const attn0 = await attnOf();
if (/Frankfurt-exit/.test(attn0)) pass('概况「需要处理」列出故障的上游'); else fail(`概况没有列出故障的上游:${attn0.slice(0, 160)}`);
const stillBad = await page.evaluate(async () => {
  const api = await import('./js/api.js');
  await api.post('upstreams/test');
  const h = await api.get('upstreams/health');
  return ((h.results || []).find(r => r.name === 'Frankfurt-exit') || { servers: [{}] }).servers.every(s => s.state === 'fail');
});
if (stillBad) pass('没修的上游再测一遍还是不通(不会一测就自己变好)'); else fail('没修的上游一测就变通了');
// 没测通的原因不列在页面上:在悬停提示里(结论和那一行各有),点一下那一行才在下面露出来
await page.goto(`${DEMO}#/upstreams`); await page.waitForTimeout(900);
await page.locator('#up-res-1 .hbtn').click(); await page.waitForTimeout(300);
const why = await page.evaluate(() => {
  const sub = document.getElementById('up-sub-1'), sum = document.querySelector('#up-res-1 .hbtn'), item = sub && sub.querySelector('.hitem.why'), hw = item && item.querySelector('.hwhy');
  const shown = el => !!el && getComputedStyle(el).display !== 'none';
  const before = shown(hw), listed = /generate_204/.test(document.getElementById('up-body').innerText);
  if (item) item.focus();
  return { rows: sub ? sub.querySelectorAll('.hrow').length : 0, tipSum: !!sum && /generate_204/.test(sum.title), tipRow: !!item && /generate_204/.test(item.title), before, listed, after: shown(hw) };
});
if (why.rows >= 1 && why.tipSum && why.tipRow && !why.before && !why.listed && why.after) pass('上游页:故障原因在悬停提示里,平时不列出来,点那一行才露出来');
else fail(`上游页的故障原因不对:${JSON.stringify(why)}`);
await page.evaluate(async () => {
  const api = await import('./js/api.js');
  const u = (await api.get('upstreams')).find(x => x.name === 'Frankfurt-exit');
  await api.put('upstreams/' + u.id, u); // 编辑保存 = 修好了
});
await page.goto(`${DEMO}#/upstreams`); await page.waitForTimeout(500);
await page.goto(`${DEMO}#/dashboard`); await page.waitForTimeout(1200);
const attn1 = await attnOf();
if (!/Frankfurt-exit/.test(attn1)) pass('上游修好(编辑保存)后,概况不再报它故障'); else fail(`上游修好后概况还在报:${attn1.slice(0, 160)}`);
// 还有线路在用的上游删不掉(演示站和后端同一口径),报错里点名是哪些线路;「跟随」是个开关:停下不删来源、上游也还在,能再打开
const guard = await page.evaluate(async () => {
  const api = await import('./js/api.js');
  const ups = await api.get('upstreams');
  const fra = ups.find(x => x.name === 'Frankfurt-exit'), la = ups.find(x => x.name === 'LA-streaming');
  let delErr = '';
  try { await api.del('upstreams/' + fra.id); } catch (e) { delErr = e.message; }
  const still = (await api.get('upstreams')).some(x => x.id === fra.id);
  await api.put(`upstreams/${la.id}/source`, { follow: false });
  const off = (await api.get('upstreams')).find(x => x.id === la.id);
  await api.put(`upstreams/${la.id}/source`, { follow: true });
  const on = (await api.get('upstreams')).find(x => x.id === la.id);
  return { delErr, still, offStop: off && off.source ? off.source.stop : 'gone', onStop: on && on.source ? on.source.stop || '' : 'gone' };
});
if (guard.still && /Tokyo-HY2/.test(guard.delErr) && /Global-SS2022/.test(guard.delErr) && guard.offStop === 'user' && guard.onStop === '') pass('在用的上游删不掉并点名线路;停止跟随后上游和来源都还在,能再打开');
else fail(`上游的删除拦截 / 跟随开关不对:${JSON.stringify(guard)}`);
await page.goto(`${DEMO}#/upstreams`); await page.waitForTimeout(700);
await page.locator('#up-body [data-act="up.del"]').first().click(); await page.waitForTimeout(300);
const inUse = await page.evaluate(() => ({ title: document.getElementById('modal-title').textContent, rows: document.querySelectorAll('#modal-body .up-inuse li').length, danger: document.getElementById('modal-save').classList.contains('danger') }));
if (/Frankfurt-exit/.test(inUse.title) && inUse.rows === 2 && !inUse.danger) pass('上游页:点删除先列出在用它的线路,不给删除按钮');
else fail(`点删除在用的上游,弹出来的不对:${JSON.stringify(inUse)}`);
await page.keyboard.press('Escape'); await page.waitForTimeout(200);
// 中转入口换个端口:那台服务器上的「端口被占」跟着消失
const blockedOf = () => page.evaluate(async () => ((await (await import('./js/api.js')).get('nodes')).nodes.find(n => n.id === 2).status.blocked || []).length);
const b0 = await blockedOf();
await page.evaluate(async () => {
  const api = await import('./js/api.js');
  const l = (await api.get('lines')).find(x => x.id === 1);
  await api.put('lines/1', { ...l, forwards: (l.forwards || []).map(f => (f.via === 2 ? { ...f, port: 30011 } : f)) });
});
const b1 = await blockedOf();
if (b0 === 1 && b1 === 0) pass('中转入口换了端口,「端口被占」跟着消失'); else fail(`「端口被占」没有跟着线路变:改前 ${b0} 条、改后 ${b1} 条`);
// 上游的结果按服务器记:又有两台服务器上的线路用了同一条上游,延迟那一格就多出两个点(以前不管线路怎么改都只有 Tokyo 一个点);点开逐台看
const upServers = () => page.evaluate(async () => (((await (await import('./js/api.js')).get('upstreams/health')).results || []).find(r => r.name === 'LA-streaming') || { servers: [] }).servers.map(s => s.name));
const us0 = await upServers();
await page.evaluate(async () => {
  const api = await import('./js/api.js');
  const ls = await api.get('lines');
  for (const id of [2, 3]) await api.put('lines/' + id, { ...ls.find(x => x.id === id), upstreamId: 2 });
});
const us1 = await upServers();
if (us0.length === 1 && us1.length === 3) pass('上游的结果跟着线路部署到的服务器走(1 台 → 3 台)'); else fail(`上游的结果没有跟着线路变:改前 ${us0.join('/')},改后 ${us1.join('/')}`);
await page.goto(`${DEMO}#/dashboard`); await page.waitForTimeout(400);
await page.goto(`${DEMO}#/upstreams`); await page.waitForTimeout(900);
const dots = await page.locator('#up-res-2 .hdots .hd').count();
await page.locator('#up-res-2 .hbtn').click(); await page.waitForTimeout(300);
// 展开的明细是该行下面的一条通栏(表格排法),每台服务器正好一行
const rowsOpen = await page.locator('#up-sub-2 .hrow').count();
const rowH = await page.locator('#up-sub-2 .hrow').evaluateAll(els => Math.max(0, ...els.map(e => e.getBoundingClientRect().height)));
if (dots === 3 && rowsOpen === 3 && rowH > 0 && rowH < 34) pass('上游页:三台在用就是三个点,点这一行在下面展开,每台一行');
else fail(`上游页的点 / 展开行数不对:${dots} 个点、${rowsOpen} 行、最高的一行 ${Math.round(rowH)}px`);
// 节点设置页(用户 N6):每条线路一行汇总,下面是它的直连和中转入口各一行(sn-child)。节点多时默认按线路收起,
// 节点不多(演示站 11 个,不超过 12 个)默认全展开(审查后调整:只有两三条线路的面板不用再一条条点开;门槛的单测在 web/jstest/snfold.test.mjs);
// 「全部收起」「全部展开」都好使;倍率一格分得出跟随服务器和单独设的;行里的开关点了就存;设置弹框改倍率
await page.goto(`${DEMO}#/subnodes`); await page.waitForTimeout(900);
const snCount = () => page.evaluate(() => ({ lines: document.querySelectorAll('#sn-body tr.sn-line').length, kids: document.querySelectorAll('#sn-body tr.sn-child').length, open: document.querySelectorAll('#sn-body tr.sn-line.open').length }));
const snOpen = await snCount();
if (snOpen.lines >= 3 && snOpen.kids >= 5 && snOpen.kids <= 12 && snOpen.open === snOpen.lines) pass(`节点设置页:节点不多(${snOpen.kids} 个)时默认全展开(${snOpen.lines} 条线路)`); else fail(`节点设置页节点不多时默认没展开:${JSON.stringify(snOpen)}`);
await page.locator('#sn-fold').click(); await page.waitForTimeout(400);
const snFold = await snCount();
if (snFold.lines === snOpen.lines && snFold.kids === 0 && snFold.open === 0) pass('节点设置页:点「全部收起」后每条线路只剩一行汇总'); else fail(`节点设置页「全部收起」没收起:${JSON.stringify(snFold)}`);
await page.locator('#sn-fold').click(); await page.waitForTimeout(400);
const sn0 = await page.evaluate(() => ({
  rows: document.querySelectorAll('#sn-body tr.sn-child').length, groups: document.querySelectorAll('#sn-body tr.sn-line').length,
  own: document.querySelectorAll('#sn-body tr.sn-child .sn-own').length, follow: document.querySelectorAll('#sn-body tr.sn-child .sn-follow').length,
  off: document.querySelectorAll('#sn-body tr.sn-child .switch input:not(:checked)').length,
}));
if (sn0.rows >= 5 && sn0.groups >= 3 && sn0.own >= 1 && sn0.follow >= 1 && sn0.rows === sn0.own + sn0.follow) pass(`节点设置页:全部展开后 ${sn0.rows} 个节点按 ${sn0.groups} 条线路分组,单独设倍率的 ${sn0.own} 个、跟随服务器的 ${sn0.follow} 个`);
else fail(`节点设置页展开后的行不对:${JSON.stringify(sn0)}`);
await page.locator('#sn-body tr.sn-child .switch input:checked').first().evaluate(el => el.click()); await page.waitForTimeout(500);
const snOff = await page.locator('#sn-body tr.sn-child .switch input:not(:checked)').count();
if (snOff === sn0.off + 1) pass('节点设置页:行里的「输出到订阅」开关点了就存'); else fail(`节点设置页的开关没存上:关着的 ${sn0.off} → ${snOff}`);
await page.locator('#sn-body tr.sn-child [data-act="sn.edit"]').first().click(); await page.waitForTimeout(500);
await page.locator('#sn-ratio').fill('2.5'); await page.locator('#sn-cap').fill('40');
await page.locator('#modal-save').click(); await page.waitForTimeout(700);
const sn1 = await page.evaluate(() => { const tr = document.querySelector('#sn-body tr.sn-child'); return { open: !document.getElementById('modal').hidden, text: tr ? tr.innerText.replace(/\s+/g, ' ') : '' }; });
if (!sn1.open && /×2\.5/.test(sn1.text) && /40/.test(sn1.text)) pass('节点设置页:设置弹框里改倍率和容量,保存后行里跟着变(展开状态保持)'); else fail(`节点设置页保存后不对:${JSON.stringify(sn1)}`);
await page.locator('#sn-only [data-id="own"]').click(); await page.waitForTimeout(300);
const snOwn = await page.evaluate(() => ({ rows: document.querySelectorAll('#sn-body tr.sn-child').length, follow: document.querySelectorAll('#sn-body tr.sn-child .sn-follow').length }));
if (snOwn.rows >= 2 && snOwn.rows < sn0.rows) pass(`节点页:「单独设置的」只留下设过的 ${snOwn.rows} 个`); else fail(`节点页筛选不对:${JSON.stringify(snOwn)}`);
// 节点页的筛选(线路 / 服务器 / 类型)和勾选批量:筛出一台服务器上的节点 → 全选 → 批量设倍率 → 这些行都变
await page.locator('#sn-only [data-id="all"]').click(); await page.waitForTimeout(200);
await page.locator('#sn-f-server').selectOption({ index: 2 }); await page.waitForTimeout(300);
const snSrv = await page.locator('#sn-body tr.sn-child').count();
await page.locator('#sn-f-kind').selectOption('relay'); await page.waitForTimeout(300);
const snRelay = await page.evaluate(() => ({ rows: document.querySelectorAll('#sn-body tr.sn-child').length, badges: document.querySelectorAll('#sn-body tr.sn-child .sn-node .badge').length }));
if (snSrv >= 1 && snSrv < sn0.rows && snRelay.rows === snRelay.badges) pass(`节点页:按服务器筛出 ${snSrv} 个,再按类型只留中转的 ${snRelay.rows} 个`);
else fail(`节点页按服务器 / 类型筛选不对:服务器 ${snSrv} 个,中转 ${JSON.stringify(snRelay)}`);
await page.locator('#sn-f-kind').selectOption(''); await page.waitForTimeout(300);
await page.locator('#sn-sel-all').click(); await page.waitForTimeout(300);
const snBar = await page.evaluate(() => ({ shown: !document.getElementById('sn-batch-bar').hidden, text: document.getElementById('sn-batch-count').textContent, checked: document.querySelectorAll('#sn-body tr.sn-child input.sel:checked').length }));
await page.locator('[data-act="sn.batch"][data-id="ratio"]').click(); await page.waitForTimeout(400);
await page.locator('#sn-b-ratio').fill('4'); await page.locator('#modal-save').click(); await page.waitForTimeout(700);
const snAfter = await page.evaluate(() => ({ rows: document.querySelectorAll('#sn-body tr.sn-child').length, x4: [...document.querySelectorAll('#sn-body tr.sn-child .sn-own')].filter(b => b.textContent.trim() === '×4').length }));
if (snBar.shown && snBar.checked === snSrv && snAfter.x4 === snSrv) pass(`节点页:筛选后全选 ${snSrv} 个,批量设倍率,这些行都变成 ×4`);
else fail(`节点页批量设倍率不对:${JSON.stringify({ snBar, snAfter, snSrv })}`);
await page.locator('[data-act="sn.batch"][data-id="off"]').click(); await page.waitForTimeout(600);
const snOffAll = await page.locator('#sn-body tr.sn-child .switch input:checked').count();
await page.locator('[data-act="sn.clearSel"]').click(); await page.waitForTimeout(300);
const snCleared = await page.evaluate(() => document.getElementById('sn-batch-bar').hidden);
await page.locator('[data-act="sn.clearFilter"]').click(); await page.waitForTimeout(400);
const snAll = await page.locator('#sn-body tr.sn-child').count();
if (snOffAll === 0 && snCleared && snAll === sn0.rows) pass('节点页:批量「不输出」、取消选择、清除筛选都生效'); else fail(`节点页批量 / 清除不对:${JSON.stringify({ snOffAll, snCleared, snAll })}`);
// 概况「24 小时流量」那一格点开是流量明细:三栏排行,换范围后还在
await page.goto(`${DEMO}#/dashboard`); await page.waitForTimeout(900);
await page.locator('[data-act="dash.traffic"]').first().click(); await page.waitForTimeout(700);
const tbCols = await page.locator('.tb-cols .tb-col').count(), tbRows = await page.locator('.tb-cols .tb-row').count();
await page.locator('#tb-range [data-id="720"]').click(); await page.waitForTimeout(700);
const tbCols30 = await page.locator('.tb-cols .tb-col').count();
if (tbCols === 3 && tbRows >= 6 && tbCols30 === 3) pass('概况的流量一格点开是流量明细(用户 / 线路 / 服务器三栏,可换范围)'); else fail(`流量明细不对:${tbCols} 栏 ${tbRows} 行,30 天 ${tbCols30} 栏`);
await page.keyboard.press('Escape'); await page.waitForTimeout(200);
// 流量图跟着所选的范围走:概况「流量走势」选 7 天是 6 小时一根、横轴标日期,选 1 小时是 5 分钟一根、横轴标钟点(对齐到 5 分钟),
// 24 小时是一小时一根;用户详情的流量图选 30 天是一天一根。以前演示数据的桶宽跟不上前端,选了 7 天、30 天画出来的还是
// 最近一小时的分钟柱,横轴也是分钟
const chartOf = sel => page.evaluate(s => {
  const el = document.querySelector(s), c = el && el.__chart;
  return c ? { n: c.points.length, span: c.opts.span, labs: [...el.querySelectorAll('text.xlab')].map(x => x.textContent), total: c.points.reduce((a, p) => a + p.up + p.down, 0) } : null;
}, sel);
const dayLab = /^\d{1,2}\/\d{1,2}$/, hmLab = /^\d\d:\d\d$/;
const pick = async (sel, id) => { await page.locator(`${sel}[data-id="${id}"]`).click(); await page.waitForTimeout(700); };
await pick('#dash-range button', 168); const ch7 = await chartOf('#dash-chart');
await pick('#dash-range button', 1); const ch1 = await chartOf('#dash-chart');
await pick('#dash-range button', 24); const ch24 = await chartOf('#dash-chart');

if (ch7 && ch7.span === 21600 && ch7.n === 29 && ch7.labs.length >= 3 && ch7.labs.every(x => dayLab.test(x))
  && ch1 && ch1.span === 300 && ch1.n === 13 && ch1.labs.length >= 3 && ch1.labs.every(x => hmLab.test(x) && Number(x.slice(3)) % 5 === 0)
  && ch24 && ch24.span === 3600 && ch24.n === 25 && ch24.labs.every(x => /^\d\d:00$/.test(x)) && ch7.total > ch24.total * 3 && ch24.total > ch1.total * 5 && ch1.total > 0)
  pass('概况的流量走势跟着范围走(7 天 = 6 小时一根、横轴是日期;24 小时 = 一小时一根;1 小时 = 5 分钟一根)');
else fail(`概况的流量走势没跟着范围走:${JSON.stringify({ ch7, ch24, ch1 })}`);
await page.goto(`${DEMO}#/users`); await page.waitForTimeout(700);
await page.locator('[data-act="user.detail"]').first().click(); await page.waitForTimeout(900);
const ud7 = await chartOf('#ud-chart');
await pick('[data-act="user.chartRange"]', 720); const ud30 = await chartOf('#ud-chart');
await pick('[data-act="user.chartRange"]', 24); const ud24 = await chartOf('#ud-chart');
if (ud7 && ud7.span === 21600 && ud7.n === 29 && ud7.labs.every(x => dayLab.test(x)) && ud30 && ud30.span === 86400 && ud30.n === 31 && ud30.labs.length >= 3 && ud30.labs.every(x => dayLab.test(x))
  && ud24 && ud24.span === 3600 && ud24.n === 25 && ud30.total > ud7.total * 2 && ud7.total > ud24.total * 3 && ud24.total > 0)
  pass('用户详情的流量图跟着范围走(30 天 = 一天一根、7 天 = 6 小时一根、24 小时 = 一小时一根)');
else fail(`用户详情的流量图没跟着范围走:${JSON.stringify({ ud7, ud30, ud24 })}`);
await page.keyboard.press('Escape'); await page.waitForTimeout(300);
// 每一页进第二次也要出得来。以前「内容没变就不重画」只比字符串:换页时页面区被换成「加载中」,回到内容没变的页面
// (备份页必现)就一直停在「加载中」,看着像点了没反应
{
  const navs = await page.evaluate(() => [...document.querySelectorAll('#nav a[data-page]')].map(a => a.dataset.page));
  const stuck = [];
  for (let round = 0; round < 2; round++) {
    for (const name of navs) {
      await page.locator(`#nav a[data-page="${name}"]`).click();
      let ok = false;
      for (let i = 0; i < 40 && !ok; i++) {
        await page.waitForTimeout(50);
        ok = await page.evaluate(n => { const p = document.getElementById('page'), s = (p.innerText || '').trim(); return p.dataset.page === n && s.length > 0 && !/^(加载中|Loading)[.…]*$/.test(s); }, name);
      }
      if (!ok) stuck.push(`${name}(第 ${round + 1} 次)`);
    }
  }
  if (navs.length >= 10 && !stuck.length) pass(`侧栏 ${navs.length} 页各进两次都出得来(没有停在「加载中」的)`); else fail(`这些页面点进去停在「加载中」:${stuck.join('、') || '侧栏没找到'}`);
}
// 用户行「更多」里的停用 / 启用:启用着的显示停用,点了状态变成停用、这一项变成启用
await page.goto(`${DEMO}#/users`); await page.waitForTimeout(900);
const row2 = '#users-table tbody tr:nth-child(2)';
const menuLabel = async () => { await page.locator(`${row2} details.menu > summary`).click(); await page.waitForTimeout(200); return (await page.locator(`${row2} [data-act="user.toggle"]`).innerText()).trim(); };
const lb0 = await menuLabel();
await page.locator(`${row2} [data-act="user.toggle"]`).click(); await page.waitForTimeout(900);
const st1 = (await page.locator(`${row2} td:nth-child(3)`).innerText()).trim();
const lb1 = await menuLabel();
await page.keyboard.press('Escape'); await page.waitForTimeout(150);
if (/停用|Disable/.test(lb0) && /停用|Disabled/.test(st1) && /启用|Enable/.test(lb1) && lb0 !== lb1) pass('用户「更多」里的停用 / 启用跟着状态换'); else fail(`用户的停用 / 启用不对:菜单 ${lb0} → 状态 ${st1} → 菜单 ${lb1}`);
// 备份页:存一份到服务器,列表多一行;定时备份的四项都在页面上(开关、钟点、份数、推送到 Telegram)
await page.goto(`${DEMO}#/backup`); await page.waitForTimeout(900);
const bk0 = await page.locator('.bk-list tbody tr').count();
await page.locator('[data-act="bk.run"]').click(); await page.waitForTimeout(900);
const bk1 = await page.locator('.bk-list tbody tr').count();
const schedCtl = await page.evaluate(() => ['bk-on', 'bk-hour', 'bk-keep', 'bk-tg'].filter(id => { const el = document.getElementById(id); return el && el.getClientRects().length > 0 || (el && el.closest('.switch') && el.closest('.switch').getClientRects().length > 0); }).length);
if (bk0 >= 1 && bk1 === bk0 + 1 && schedCtl === 4) pass('备份页:存一份列表多一行,定时备份的四项都在页面上'); else fail(`备份页不对:${bk0} → ${bk1} 行,定时备份控件 ${schedCtl}/4`);

// 防火墙页:三台服务器各一行,点开看端口;规则的防呆(拉黑自己先拦下、确认了才存)、集群服务器不让拉黑;
// 放开 / 撤销;黑名单一条可以移出、可以升成规则。演示站的校验照着后端做,报的是同一句话
await page.goto(`${DEMO}#/fw`); await page.waitForTimeout(800);
const fwRows = await page.locator('#wall-sys tbody tr:not(.wall-sub)').count();
await page.locator('[data-act="fw.expand"][data-id="2"]').click(); await page.waitForTimeout(500);
const fwChips = await page.locator('#wall-sys tr.wall-sub .chip').count();
if (fwRows === 3 && fwChips >= 3) pass(`防火墙页:三台服务器,展开看到这台用到的 ${fwChips} 个端口`); else fail(`防火墙页的服务器表不对:${fwRows} 行,展开后 ${fwChips} 个端口`);
const fwApi = await page.evaluate(async () => {
  const api = await import('./js/api.js');
  const out = {};
  const tryIt = async fn => { try { await fn(); return 'ok'; } catch (e) { return (e.data && e.data.code) || String(e.status); } };
  const me = (await api.get('fw')).myIp;
  out.lock = await tryIt(() => api.post('fw/rules', { kind: 'deny', sources: me }));
  out.forced = await tryIt(() => api.post('fw/rules', { kind: 'deny', sources: me, force: true }));
  out.cluster = await tryIt(() => api.post('fw/rules', { kind: 'deny', sources: '198.51.100.10' }));
  out.sshNoMe = await tryIt(() => api.post('fw/rules', { kind: 'only', proto: 'tcp', ports: '22', sources: '203.0.113.200' }));
  out.allowSrc = await tryIt(() => api.post('fw/rules', { kind: 'allow', ports: '8080', sources: '203.0.113.200' }));
  let v = await api.get('fw');
  out.rules = v.rules.length;
  const mine = v.rules.find(r => r.sources === me + '/32');
  v = await api.del('fw/rules/' + mine.id);
  out.afterDel = v.rules.length;
  const sg = await api.post('fw/servers/2/open');
  out.opened = sg.state.opened === true && sg.state.blocking === false;
  const back = await api.post('fw/servers/2/undo');
  out.undone = !back.state.opened && back.state.blocking === true && back.state.allow === 'ok';
  v = await api.put('fw/settings', { autoAllow: false });
  out.allowOff = v.servers.find(s => s.id === 2).state.allow;
  await api.put('fw/settings', { autoAllow: true });
  v = await api.post('fw/bans', { ip: '203.0.113.99', note: 'smoke', seconds: 3600 });
  const b = v.bans.find(x => x.ip === '203.0.113.99');
  v = await api.post(`fw/bans/${b.id}/promote`, { nodeIds: [1] });
  out.promoted = v.rules.some(r => r.origin === 'ban' && r.sources === '203.0.113.99/32' && r.expiry > 0);
  v = await api.del('fw/bans/' + b.id);
  out.banGone = !v.bans.some(x => x.ip === '203.0.113.99');
  out.delLocal = await tryIt(() => api.del('nodes/1'));
  out.delCert = await tryIt(() => api.post('cert/delete', { name: 'panel.example.com' }));
  return out;
});
if (fwApi.lock === 'self_lockout' && fwApi.forced === 'ok' && fwApi.cluster === '400' && fwApi.sshNoMe === 'self_lockout' && fwApi.allowSrc === '400'
  && fwApi.afterDel === fwApi.rules - 1 && fwApi.opened && fwApi.undone && fwApi.allowOff === 'off' && fwApi.promoted && fwApi.banGone) pass('防火墙:拉黑自己先拦下、集群服务器不让拉黑、放开 / 撤销、关掉自动放行、黑名单升成规则');
else fail(`防火墙的演示逻辑不对:${JSON.stringify(fwApi)}`);
if (fwApi.delLocal === '400' && fwApi.delCert === '400') pass('演示站和后端一样:本机删不掉、正在用的证书删不掉'); else fail(`演示站的删除保护不对:${JSON.stringify({ delLocal: fwApi.delLocal, delCert: fwApi.delCert })}`);
await page.goto(`${DEMO}#/fw`); await page.waitForTimeout(600);
await page.locator('#wall-rules .card-head [data-act="fw.rule.add"]').click(); await page.waitForTimeout(300);
await page.locator('.wall-kind input[value="only"]').check({ force: true }); await page.waitForTimeout(150);
await page.fill('#wall-ports', '22'); await page.fill('#wall-src', '203.0.113.200');
await page.locator('#modal-save').click(); await page.waitForTimeout(500);
const lockUi = await page.evaluate(() => ({ title: document.getElementById('modal-title').textContent, danger: document.getElementById('modal-save').classList.contains('danger'), text: document.getElementById('modal-body').textContent }));
if (lockUi.danger && /22/.test(lockUi.text) && /198\.51\.100\.77/.test(lockUi.text)) pass('防火墙:会把自己挡在外面的规则,保存时先说明后果、再确认一次');
else fail(`防呆的确认框不对:${JSON.stringify(lockUi).slice(0, 200)}`);
await page.keyboard.press('Escape'); await page.waitForTimeout(300);
await page.keyboard.press('Escape'); await page.waitForTimeout(200);

// 线路详情:测大陆连通(一个地址一行;TCP 的线路写「正常」,UDP 的线路只 ping 了地址、写明这一点)
await page.goto(`${DEMO}#/lines`); await page.reload(); await page.waitForTimeout(900);
const openLineDetail = name => page.evaluate(n => { const el = [...document.querySelectorAll('[data-act="line.detail"]')].find(e => (e.closest('tr, .card, li') || document.body).textContent.includes(n)); if (el) el.click(); return !!el; }, name);
const lrState = () => page.evaluate(() => { const rows = [...document.querySelectorAll('#ld-reach .ld-rrow')]; const btn = document.getElementById('ld-reach-btn');
  return { rows: rows.length, chips: rows.map(r => r.querySelectorAll('.rc').length), verdicts: rows.map(r => (r.querySelector('.vd') || {}).textContent || ''), spin: !!document.querySelector('#ld-reach .spin'),
    addrs: rows.map(r => (r.querySelector('.ad') || {}).textContent || ''), note: !!document.querySelector('#ld-reach .hint'), btn: btn ? btn.textContent.trim() : '', busy: btn ? btn.disabled : true, head: (document.querySelector('#ld-reach .ld-reach-h') || {}).textContent || '' }; });
if (await openLineDetail('Global-SS2022')) {
  await page.waitForTimeout(900);
  const before = await lrState();
  await page.locator('#ld-reach-btn').click(); await page.waitForTimeout(400);
  const during = await lrState();
  await page.waitForTimeout(6200);
  const done = await lrState();
  if (before.rows === 0 && before.btn && !before.busy && during.busy && during.rows === 3 && during.spin
    && done.rows === 3 && !done.spin && !done.busy && done.btn !== before.btn && done.chips.every(n => n === 3) && done.verdicts.every(v => v && v === done.verdicts[0]) && done.addrs.every(a => /:28388$/.test(a)) && !done.note && /\d\d:\d\d/.test(done.head))
    pass(`线路详情「测大陆连通」:三台服务器各一行(地址带线路端口),逐个出结果,三家运营商的小标和结论「${done.verdicts[0]}」都在`);
  else fail(`线路详情「测大陆连通」不对:${JSON.stringify({ before, during, done })}`);
  await page.keyboard.press('Escape'); await page.waitForTimeout(300);
  await openLineDetail('Tokyo-HY2'); await page.waitForTimeout(900);
  await page.locator('#ld-reach-btn').click(); await page.waitForTimeout(6600);
  const udp = await lrState();
  if (udp.rows === 3 && !udp.spin && udp.note && udp.verdicts.every(v => v && v !== done.verdicts[0]) && udp.addrs[1].endsWith(':30001') && udp.addrs[2] === 'relay.example.net:443')
    pass(`线路详情「测大陆连通」:UDP 的线路写「${udp.verdicts[0]}」并说明只 ping 了地址;两个中转入口测的是入口自己的地址和端口`);
  else fail(`UDP 线路的大陆连通结果不对:${JSON.stringify(udp)}`);
  await page.keyboard.press('Escape'); await page.waitForTimeout(300);
} else fail('线路页没找到 Global-SS2022');

// 流量奖励:顶栏的金币、活动页四页、入账筛选、积分榜查地址、登记地址、留名捐赠(提交 → 等到账 → 到账上榜)、
// 「godusevpn 节点订阅」的链接、去设置里关闭(精确到那一行)、设置里关掉后金币消失
await page.goto(`${DEMO}#/dashboard`); await page.reload(); await page.waitForSelector('.rw-coin', { timeout: 15000 }); await page.waitForTimeout(600);
const rwCoin = await page.evaluate(() => { const b = document.querySelector('.rw-coin'); return b ? { svg: !!b.querySelector('svg.rw-coin-svg'), ring: !!b.querySelector('.rw-ring'), n: (b.querySelector('.rw-n') || {}).textContent || '', tip: !!document.querySelector('.rw-tip') } : null; });
if (rwCoin && rwCoin.svg && !rwCoin.ring && rwCoin.n === '3' && rwCoin.tip) pass('流量奖励:顶栏有金币(没有外圈)、角标 3 积分、没登记时在概览页冒提醒气泡'); else fail(`顶栏的金币不对:${JSON.stringify(rwCoin)}`);
// 气泡不挡操作:点一下别处就收起,金币右下角留一个小点;换到别的页面也不再冒
await page.mouse.click(400, 500); await page.waitForTimeout(300);
const rwTip2 = await page.evaluate(() => ({ tip: !!document.querySelector('.rw-tip'), dot: !!document.querySelector('.rw-coin .rw-dot') }));
if (!rwTip2.tip && rwTip2.dot) pass('提醒气泡点别处就收起,金币上留一个小点'); else fail(`提醒气泡收起后不对:${JSON.stringify(rwTip2)}`);
await page.locator('.rw-coin').click(); await page.waitForTimeout(1300);
const rwOpen = await page.evaluate(() => ({ open: !!document.querySelector('#rw-ov:not([hidden]) .rw-sheet'), tabs: document.querySelectorAll('#rw-tabs button').length, pool: Number((document.getElementById('rw-pool-n') || { dataset: {} }).dataset.v) || 0,
  rows: document.querySelectorAll('#rw-led .rw-row:not(.head)').length, kept: !!document.querySelector('.rw-note.ok'), tipGone: !document.querySelector('.rw-tip'),
  // 奖池从哪来:两路钱各一行 + 一行合计,两行加起来就是合计、也就是页头那个数(差一分钱以内算对:各自四舍五入过)
  parts: [...document.querySelectorAll('.rw-src-row .rw-src-v')].map(e => Number(e.textContent.replace(/[^0-9.]/g, ''))), sum: Number(((document.querySelector('.rw-src-sum .rw-src-sv b') || {}).textContent || '').replace(/[^0-9.]/g, '')),
  // 页面上不列收款地址,也没有「不留名直接转」的入口(只有留名捐赠计入奖池)
  gone: !document.querySelector('.rw-chains, .rw-chain-row, .rw-eq, .rw-src-bar, [data-act="rw.dnAnon"]'),
  sub: (document.querySelector('.rw-src a.rw-link') || {}).href || '' }));
const rwSumOk = rwOpen.parts.length === 2 && rwOpen.parts.every(v => v > 0) && Math.abs(rwOpen.parts[0] + rwOpen.parts[1] - rwOpen.sum) < 0.011 && Math.abs(rwOpen.sum - rwOpen.pool) < 0.006;
if (rwOpen.open && rwOpen.tabs === 4 && rwOpen.pool > 0 && rwOpen.rows === 10 && rwSumOk && rwOpen.gone && !rwOpen.kept && rwOpen.tipGone && rwOpen.sub === 'https://godusevpn.org/subscription/') pass('活动页:四页、奖池数字、「奖池从哪来」两行加起来等于合计、逐笔入账十条、节点订阅链接可点、不列收款地址');
else fail(`活动页打开后不对:${JSON.stringify(rwOpen)}`);
await page.locator('[data-act="rw.ledKind"][data-v="donation"]').click(); await page.waitForTimeout(500);
const rwDon = await page.evaluate(() => { const r = [...document.querySelectorAll('#rw-led .rw-row:not(.head)')]; return { n: r.length, all: r.every(x => x.querySelector('.rw-tag.don')), named: r.filter(x => (x.querySelector('.c-name') || { textContent: '' }).textContent.trim()).length }; });
await page.locator('[data-act="rw.ledChain"][data-v="tron"]').click(); await page.waitForTimeout(500);
const rwTron = await page.locator('#rw-led .rw-row:not(.head)').count();
const rwTronEmpty = await page.locator('#rw-led .rw-empty').count();
if (rwDon.n > 0 && rwDon.all && rwDon.named === rwDon.n && rwTron === 0 && rwTronEmpty === 1) pass(`入账明细:按「捐赠」筛出 ${rwDon.n} 条,每一条都带留名;再按 TRON 筛是空的(捐赠只在 Solana 上),说明白没有`); else fail(`入账明细的筛选不对:${JSON.stringify(rwDon)} tron=${rwTron} empty=${rwTronEmpty}`);
// 邀请来的订单(2026-11-30 起):先扣掉给推广者的返佣再按比例计入 —— 逐笔带「邀请」小标(悬停说扣了多少),计入额 = (金额 − 返佣) × 40%;
// BSC 付的能按链筛出来,链的图标是 BSC 的,交易链接到 BscScan
await page.locator('[data-act="rw.ledChain"][data-v=""]').click(); await page.waitForTimeout(400);
await page.locator('[data-act="rw.ledKind"][data-v="order"]').click(); await page.waitForTimeout(500);
const rwRef = await page.evaluate(() => [...document.querySelectorAll('#rw-led .rw-row:not(.head)')].filter(r => r.querySelector('.rw-tag.ref')).map(r => {
  const num = s => Number(String(s || '').replace(/[^0-9.]/g, '')), f = (r.querySelector('.c-cnt small') || {}).textContent || '', m = /^[(]([0-9.,]+) − ([0-9.,]+)[)] × ([0-9]+)%$/.exec(f.trim());
  return { amt: num(r.querySelector('.c-amt').textContent), cnt: num(r.querySelector('.c-cnt b').textContent), f, a: m ? num(m[1]) : NaN, c: m ? num(m[2]) : NaN, rate: m ? Number(m[3]) : NaN, tip: r.querySelector('.rw-tag.ref').title };
}));
const rwRefOk = rwRef.length >= 2 && rwRef.every(x => x.a === x.amt && x.c > 0 && x.rate === 40 && Math.abs(x.cnt - Math.round((x.amt - x.c) * 40) / 100) < 0.011 && x.tip.includes(x.c.toFixed(2)));
await page.locator('[data-act="rw.ledKind"][data-v=""]').click(); await page.waitForTimeout(300);
await page.locator('[data-act="rw.ledChain"][data-v="bsc"]').click(); await page.waitForTimeout(500);
const rwBsc = await page.evaluate(() => { const r = [...document.querySelectorAll('#rw-led .rw-row:not(.head)')]; return { n: r.length, icons: r.filter(x => x.querySelector('.rw-ci svg.rw-chain.bsc')).length, links: r.map(x => (x.querySelector('.c-from a.rw-ib') || {}).href || '') }; });
if (rwRefOk && rwBsc.n === 2 && rwBsc.icons === 2 && rwBsc.links.every(h => h.startsWith('https://bscscan.com/tx/0x'))) pass(`奖池明细:${rwRef.length} 笔邀请来的订单带「邀请」小标、计入额先扣返佣;按 BSC 筛出 2 笔,图标和交易链接(BscScan)都对`);
else fail(`邀请订单 / BSC 的入账不对:${JSON.stringify(rwRef)} ${JSON.stringify(rwBsc)}`);
await page.locator('#rw-tabs button[data-v="board"]').click(); await page.waitForTimeout(700);
const rwBrd0 = await page.evaluate(() => ({ rows: document.querySelectorAll('#rw-brd .rw-row:not(.head)').length, av: document.querySelectorAll('.rw-av').length, first: (document.querySelector('#rw-brd .rw-a') || { dataset: {} }).dataset.v || '' }));
await page.fill('#rw-q', rwBrd0.first.slice(0, 6)); await page.waitForTimeout(800);
const rwFound = await page.locator('#rw-brd .rw-row:not(.head)').count();
if (rwBrd0.rows === 10 && rwBrd0.av === 0 && rwFound >= 1 && rwFound < 10) pass('积分榜:每页十条、地址前没有彩色圆点、按地址能查到'); else fail(`积分榜不对:${JSON.stringify(rwBrd0)} 查到 ${rwFound}`);
// 登记地址:填错有提示,填对之后「我的」那条显示地址、积分榜里有「我」
await page.locator('.rw-me [data-act="rw.bindNow"]').click(); await page.waitForTimeout(300);
await page.fill('#rw-addr-in', 'not-an-address'); await page.locator('[data-act="rw.bindSave"]').click(); await page.waitForTimeout(300);
const rwBindErr = (await page.locator('#rw-bind-err').textContent() || '').trim();
await page.fill('#rw-addr-in', '7xKXtg2CW87d97TXJSDpbD5jBkheTqA83TZRuJosgAsU'); await page.locator('[data-act="rw.bindSave"]').click(); await page.waitForTimeout(900);
await page.fill('#rw-q', ''); await page.waitForTimeout(800);
const rwBound = await page.evaluate(() => ({ addr: (document.querySelector('.rw-addr-v code') || {}).textContent || '', me: document.querySelectorAll('#rw-brd .rw-row.me').length, cta: !!document.querySelector('.rw-me-c.cta') }));
if (rwBindErr && /7xKXt/.test(rwBound.addr) && rwBound.me === 1 && !rwBound.cta) pass('登记地址:填错有提示;登记后显示地址,积分榜里「我」那一行钉在最上面'); else fail(`登记地址不对:err=${rwBindErr} ${JSON.stringify(rwBound)}`);
// 留名捐赠
await page.locator('[data-act="rw.toDonate"]').click(); await page.waitForTimeout(700);
await page.locator('[data-act="rw.dnSubmit"]').click(); await page.waitForTimeout(200);
const rwDnErr = (await page.locator('#rw-dn-err').textContent() || '').trim();
await page.fill('#rw-dn-name', 'smoke 测试'); await page.fill('#rw-dn-amt', '12.34'); await page.locator('[data-act="rw.dnSubmit"]').click(); await page.waitForTimeout(800);
const rwWait = await page.evaluate(() => ({ timer: (document.getElementById('rw-dn-t') || {}).textContent || '', amt: (document.querySelector('.rw-dn-amt b') || {}).textContent || '', qr: ((document.querySelector('.rw-dn-qr img') || {}).src || '').slice(0, 14), board: document.querySelectorAll('#rw-dnr .rw-row:not(.head)').length }));
if (rwDnErr && /^5\d:\d\d$/.test(rwWait.timer) && /^12\.\d{2,3}$/.test(rwWait.amt) && Number(rwWait.amt) > 12.34 && Number(rwWait.amt) < 12.44 && rwWait.qr === 'data:image/svg' && rwWait.board >= 5) pass(`留名捐赠:空着提交有提示;提交后给出带零头的金额 ${rwWait.amt}(填的是 12.34)、倒计时 ${rwWait.timer}、收款二维码;下面是捐赠榜`);
else fail(`留名捐赠的等待状态不对:err=${rwDnErr} ${JSON.stringify(rwWait)}`);
await page.waitForTimeout(31500); // 演示站 20 秒后模拟到账,活动页每 10 秒查一次
const rwPaid = await page.evaluate(() => ({ done: !!document.querySelector('.rw-dn.done'), me: [...document.querySelectorAll('#rw-dnr .rw-row.me .c-dname b')].map(b => b.textContent).join() }));
if (rwPaid.done && rwPaid.me === 'smoke 测试') pass('留名捐赠:到账后显示「收到了」,捐赠榜里出现这个名字'); else fail(`留名捐赠到账后不对:${JSON.stringify(rwPaid)}`);
await page.locator('#rw-tabs button[data-v="pool"]').click(); await page.waitForTimeout(500);
await page.locator('[data-act="rw.ledKind"][data-v=""]').click(); await page.waitForTimeout(300);
await page.locator('[data-act="rw.ledChain"][data-v=""]').click(); await page.waitForTimeout(700);
const rwLedName = await page.evaluate(() => (document.querySelector('#rw-led .rw-row:not(.head) .c-name') || {}).textContent || '');
if (rwLedName === 'smoke 测试') pass('逐笔入账:最新一条是刚才那笔捐赠,带着留名'); else fail(`逐笔入账里没看到留名:${rwLedName}`);
// 规则页:去设置里关闭 → 设置页的那一行
await page.locator('#rw-tabs button[data-v="rules"]').click(); await page.waitForTimeout(500);
const rwRules = await page.locator('.rw-rules li').count();
await page.locator('[data-act="rw.toSettings"]').click(); await page.waitForTimeout(1800);
const rwSet = await page.evaluate(() => ({ hash: location.hash, focus: (document.activeElement || {}).id || '', inView: (() => { const el = document.getElementById('set-rewardEnabled'); if (!el) return false; const r = el.getBoundingClientRect(); return r.top > 0 && r.bottom < innerHeight; })(), ov: !!document.querySelector('#rw-ov:not([hidden])') }));
if (rwRules === 5 && rwSet.hash === '#/settings' && rwSet.focus === 'set-rewardEnabled' && rwSet.inView && !rwSet.ov) pass('规则五条;「去设置里关闭」跳到设置页、正好停在「流量奖励」那个开关上'); else fail(`去设置里关闭不对:规则 ${rwRules} 条 ${JSON.stringify(rwSet)}`);
await page.locator('label.switch:has(#set-rewardEnabled)').click(); await page.waitForTimeout(300);
await page.locator('[data-act="set.saveAll"]').click(); await page.waitForTimeout(1200);
const rwOff = await page.locator('.rw-coin').count();
await page.locator('label.switch:has(#set-rewardEnabled)').click(); await page.waitForTimeout(300);
await page.locator('[data-act="set.saveAll"]').click(); await page.waitForTimeout(1200);
const rwOn = await page.locator('.rw-coin').count();
if (rwOff === 0 && rwOn === 1) pass('设置里关掉流量奖励:金币消失;再打开:金币回来'); else fail(`设置里的开关不对:关 ${rwOff} 开 ${rwOn}`);

// ---- 0.8.3 的新界面 ----
// 服务器页「检查更新」:两台副机落后一个版本 → 按钮变「立即更新 2」→ 默认全勾 → 下载并校验、重启、已更新
await page.goto(`${DEMO}#/nodes`); await page.waitForTimeout(900);
await page.locator('#upd-bar [data-act="nu.check"]').click(); await page.waitForTimeout(1200);
const nuReady = await page.locator('#upd-bar [data-act="nu.open"] .nu-n').innerText().catch(() => '');
await page.locator('#upd-bar [data-act="nu.open"]').click().catch(() => {}); await page.waitForTimeout(500);
const nuPick = await page.evaluate(() => { const list = [...document.querySelectorAll('#nu-pick input[type=checkbox]')]; return { n: list.length, checked: list.filter(c => c.checked).length, text: (document.getElementById('nu-pick') || {}).innerText || '' }; });
await page.locator('#modal-save').click(); await page.waitForTimeout(1500);
const nuRun = await page.evaluate(() => ({ rows: document.querySelectorAll('#nu-jobs .nu-row').length, busy: document.querySelectorAll('#nu-jobs .spin').length }));
await page.waitForTimeout(8500);
const nuDone = await page.evaluate(() => ({ ok: [...document.querySelectorAll('#nu-jobs .nu-mark')].filter(m => m.textContent === '✓').length, head: (document.getElementById('nu-head') || {}).textContent || '' }));
await page.locator('#modal-cancel').click().catch(() => {}); await page.waitForTimeout(400);
await page.locator('#upd-bar [data-act="nu.check"]').click(); await page.waitForTimeout(1200);
const nuAgain = await page.locator('#upd-bar [data-act="nu.open"]').count();
if (nuReady === '2' && nuPick.n === 2 && nuPick.checked === 2 && /v0\.8\.2/.test(nuPick.text) && /v0\.8\.3/.test(nuPick.text) && nuRun.rows === 2 && nuRun.busy >= 1 && nuDone.ok === 2 && nuAgain === 0)
  pass('服务器页「检查更新」:两台可更新、默认全勾、点了走完下载 → 重启 → 已更新,再查已是最新');
else fail(`服务器页的检查更新 / 立即更新不对:${JSON.stringify({ nuReady, nuPick: { n: nuPick.n, checked: nuPick.checked }, nuRun, nuDone, nuAgain })}`);

// 每台服务器的 Reality 握手目标:扫描同网段 → 候选 → 选一个保存;法兰克福那台是自签证书,「自己的域名」选不了
await page.evaluate(() => document.querySelector('[data-act="node.reality"][data-id="3"]').click()); await page.waitForTimeout(900);
await page.locator('#rt-body [data-act="rt.mode"][data-id="site"]').click(); await page.waitForTimeout(300);
await page.locator('#rt-body [data-act="rt.scan"]').first().click(); await page.waitForTimeout(900);
const rtBusy = await page.evaluate(() => /\d/.test((document.getElementById('rt-scan') || {}).innerText || ''));
await page.waitForTimeout(3600);
const rtCands = await page.locator('#rt-body .rt-cand').count();
const rtSame = await page.locator('#rt-body .rt-cand .badge.ok').count();
await page.locator('#rt-body .rt-cand').nth(1).click(); await page.waitForTimeout(300);
const rtPicked = await page.locator('#rt-site').inputValue().catch(() => '');
await page.locator('#rt-body [data-act="rt.check"]').click().catch(() => {}); await page.waitForTimeout(700);
const rtCheck = await page.evaluate(() => { const b = document.getElementById('rt-check'); return b ? b.className : ''; });
await page.locator('#modal-save').click(); await page.waitForTimeout(900);
const rtSaved = await page.evaluate(async () => (await import('./js/api.js')).get('nodes/3/reality'));
await page.evaluate(() => document.querySelector('[data-act="node.reality"][data-id="3"]').click()); await page.waitForTimeout(900);
await page.locator('#rt-body [data-act="rt.mode"][data-id="self"]').click(); await page.waitForTimeout(300);
const rtSelfHint = await page.evaluate(() => (document.querySelector('#rt-body .rt-pane') || {}).innerText || '');
await page.locator('#modal-cancel').click(); await page.waitForTimeout(300);
if (rtBusy && rtCands === 3 && rtSame === 2 && rtPicked === 'shop.example.net' && /ok/.test(rtCheck) && rtSaved.mode === 'site' && rtSaved.site === 'shop.example.net' && rtSaved.follow.length === 1 && rtSelfHint.length > 8 && !/rt\.|undefined/.test(rtSelfHint))
  pass('Reality 握手目标:扫描出 3 个候选(2 个解析一致),选一个、检测通过、保存生效;自签证书的那台「自己的域名」写明用不了');
else fail(`Reality 握手目标不对:${JSON.stringify({ rtBusy, rtCands, rtSame, rtPicked, rtCheck, rtSaved, rtSelfHint: rtSelfHint.slice(0, 60) })}`);

// 管理员页:上次登录两行、已登录设备(能踢)、登录日志(收着,点开才取)、通行密钥
await page.goto(`${DEMO}#/admin`); await page.waitForTimeout(1000);
const admCard = await page.evaluate(() => ({ ll: document.querySelectorAll('.adm-ll').length, ip: (document.querySelector('.adm-ip') || {}).textContent || '', n: (document.querySelector('.adm-sess-n') || {}).textContent || '', pk: document.querySelectorAll('.adm-pk-row').length }));
await page.locator('[data-act="adm.sessions"]').click(); await page.waitForTimeout(700);
const sess0 = await page.evaluate(() => ({ rows: document.querySelectorAll('.adm-sess-row').length, cur: document.querySelectorAll('.adm-sess-row.cur').length, kick: document.querySelectorAll('[data-act="adm.kick"]').length }));
await page.locator('[data-act="adm.kick"]').first().click(); await page.waitForTimeout(900);
const sess1 = await page.locator('.adm-sess-row').count();
await page.locator('#modal-cancel').click(); await page.waitForTimeout(300);
await page.locator('[data-act="adm.logins"]').click(); await page.waitForTimeout(800); // 登录日志在卡片的一行里,点「查看」开弹窗
const log0 = await page.evaluate(() => ({ rows: document.querySelectorAll('#adm-log-body tbody tr').length, fail: document.querySelectorAll('#adm-log-body tr.adm-log-fail').length, more: document.querySelectorAll('[data-act="adm.logMore"]').length }));
await page.locator('[data-act="adm.logMore"]').click(); await page.waitForTimeout(700);
const log1 = await page.locator('#adm-log-body tbody tr').count();
// 弹窗里选多久以后自动删除:选了就保存(演示数据最老的在十天前,选 1 天后只剩最近一天的);再选回不自动删除
const keep0 = (await page.locator('#adm-log-keep .pick-v').innerText().catch(() => '')).trim();
await page.locator('#adm-log-keep > summary').click(); await page.waitForTimeout(200);
const keepOpts = await page.locator('#adm-log-keep .menu-list button').count();
await page.locator('#adm-log-keep [data-act="adm.logKeep"][data-id="1"]').click(); await page.waitForTimeout(900);
const keep1 = { label: (await page.locator('#adm-log-keep .pick-v').innerText().catch(() => '')).trim(), rows: await page.locator('#adm-log-body tbody tr').count(), del: await page.locator('#modal [data-act*="clear"], #modal [data-act*="logDel"]').count() };
await page.locator('#modal-cancel').click(); await page.waitForTimeout(300);
const logCard = await page.evaluate(() => ({ rows: document.querySelectorAll('#adm-acct .adm-meta-row').length, n: (document.querySelector('.adm-log-n') || {}).textContent || '', inline: document.querySelectorAll('#page details.adm-log, #page #adm-log').length }));
if (keep0 && keepOpts === 5 && keep1.label && keep1.label !== keep0 && keep1.rows >= 1 && keep1.rows < 30 && keep1.del === 0 && logCard.rows === 4 && logCard.inline === 0 && /\d/.test(logCard.n))
  pass('登录日志:在卡片的一行里点开弹窗;自动删除五档、选了就生效(选 1 天后只剩最近一天的),没有手动删除;页面上不再有整段日志');
else fail(`登录日志的弹窗 / 自动删除不对:${JSON.stringify({ keep0, keepOpts, keep1, logCard })}`);
await page.locator('[data-act="adm.pkAdd"]').click(); await page.waitForTimeout(400);
await page.locator('#pk-name').fill('smoke'); await page.locator('#pk-pw').fill('x');
await page.locator('#modal-save').click(); await page.waitForTimeout(900);
const pkErr = await page.evaluate(() => (document.getElementById('modal-err') || {}).textContent || '');
await page.locator('#modal-cancel').click(); await page.waitForTimeout(300);
if (admCard.ll === 2 && admCard.ip === '198.51.100.7' && /^3\D/.test(admCard.n) && admCard.pk === 2 && sess0.rows === 3 && sess0.cur === 1 && sess0.kick >= 2 && sess1 === 2 && log0.rows === 30 && log0.fail >= 3 && log0.more === 1 && log1 === 46 && pkErr.length > 10)
  pass('管理员页:上次登录分两行、已登录设备 3 台踢掉一台剩 2 台、登录日志先给 30 条再点出全部 46 条(失败的标出来)、通行密钥两把,演示里不真绑定');
else fail(`管理员页的新界面不对:${JSON.stringify({ admCard, sess0, sess1, log0, log1, pkErr: pkErr.slice(0, 40) })}`);

// 上游页:按来源筛选的选择框在,行首有拖动把手;调顺序的接口在演示里生效
await page.goto(`${DEMO}#/upstreams`); await page.waitForTimeout(900);
const upUi = await page.evaluate(() => ({ handles: document.querySelectorAll('#page td.handle').length, rows: document.querySelectorAll('#page tbody tr[data-id], #page tbody tr.up-row').length }));
const upSort = await page.evaluate(async () => {
  const api = await import('./js/api.js');
  const before = (await api.get('upstreams')).map(u => u.id);
  await api.post('upstreams/sort', [...before].reverse());
  const after = (await api.get('upstreams')).map(u => u.id);
  await api.post('upstreams/sort', before);
  return { before, after };
});
if (upUi.handles >= 2 && upSort.before.length >= 2 && upSort.after.join() === [...upSort.before].reverse().join()) pass(`上游页:${upUi.handles} 行都有拖动把手,调顺序在演示里生效`);
else fail(`上游页的排序不对:${JSON.stringify({ upUi, upSort })}`);

// 请求审计
const external = requests.filter(u => !u.startsWith(origin));
const apiCalls = requests.filter(u => /\/api\//.test(u));
if (external.length) fail(`有外部请求:${[...new Set(external)].slice(0, 5).join(', ')}`); else pass(`没有外部请求(共 ${requests.length} 个请求,全部本地)`);
if (apiCalls.length) fail(`有 /api/ 请求:${[...new Set(apiCalls)].slice(0, 5).join(', ')}`); else pass('没有 /api/ 请求');
const realBad = badResponses.filter(u => !/favicon/.test(u));
if (realBad.length) fail(`有失败的资源请求:${[...new Set(realBad)].slice(0, 5).join(', ')}`); else pass('所有资源请求成功');
const realErrors = errors.filter(e => !/favicon/.test(e));
if (realErrors.length) fail(`浏览器报错:${realErrors.slice(0, 3).join(' | ')}`); else pass('没有 JS 报错');

// 手机宽度不横向滚动
const m = await ctx.newPage();
await m.setViewportSize({ width: 390, height: 844 });
for (const route of ['dashboard', 'users', 'lines', 'nodes', 'cert', 'settings', 'fw']) {
  await m.goto(`${DEMO}#/${route}`); await m.waitForTimeout(700);
  const over = await m.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
  if (over > 1) fail(`手机宽度下 #/${route} 横向溢出 ${over}px`); else pass(`手机宽度 #/${route} 不溢出`);
}
// 活动页在手机宽度下:四页都不能横向溢出,关闭按钮不压着金币
await m.goto(`${DEMO}#/dashboard`); await m.waitForTimeout(800);
await m.locator('.rw-coin').click(); await m.waitForTimeout(1200);
for (const tab of ['pool', 'board', 'donate', 'rules']) {
  await m.locator(`#rw-tabs button[data-v="${tab}"]`).click(); await m.waitForTimeout(700);
  const o = await m.evaluate(() => { const sc = document.getElementById('rw-scroll'); const bad = [...sc.querySelectorAll('*')].filter(el => { const r = el.getBoundingClientRect(); return r.width > 0 && (r.right > innerWidth + 1 || r.left < -1); }).length; return { over: sc.scrollWidth - sc.clientWidth, bad }; });
  if (o.over > 1 || o.bad) fail(`手机宽度下活动页「${tab}」横向溢出:${JSON.stringify(o)}`); else pass(`手机宽度 活动页「${tab}」不溢出`);
}
const mx = await m.evaluate(() => { const a = document.querySelector('.rw-x').getBoundingClientRect(), b = document.querySelector('.rw-art .rw-coin-svg').getBoundingClientRect(); return !(a.right < b.left || a.left > b.right || a.bottom < b.top || a.top > b.bottom); });
if (mx) fail('手机宽度下活动页的关闭按钮压在金币上'); else pass('手机宽度 活动页的关闭按钮不压金币');

await ctx.close();
}

await browser.close();
console.log(failures.length ? `\n${failures.length} 项失败` : '\nLive Demo 冒烟测试全部通过');
process.exit(failures.length ? 1 : 0);
