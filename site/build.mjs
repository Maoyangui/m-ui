// 文档 / 介绍站生成器:零依赖的 Node 脚本,把 site/content/<lang>/*.html 套进 site/layout.html,
// 输出到 site/dist(GitHub Pages 用 Actions 部署)。同时生成 sitemap.xml、robots.txt、
// feed.xml(Releases + 文章)、404、IndexNow 密钥文件、文章索引页,以及给发布脚本用的 content.json。
//
//   node site/build.mjs            → site/dist/
//   INCLUDE_FUTURE=1 node …        → 连未到发布日期的文章一起生成(本地预览用)
//
// 内容文件第一行是一段 JSON 注释,例如:
//   <!--meta {"title":"…","description":"…","nav":"Getting started","order":2} -->
// 文章额外字段:type "article"、date(站点发布日,未到不生成)、discussionDate(发到 Discussions 的日期)、
// discussion(true = 到日期后由 content 工作流发一份到 Discussions)、summary。
// 正文里的 {{base}} 会替换成站点根路径(GitHub Pages 的 /m-ui/),所有内部链接都用它。
import { readFileSync, writeFileSync, mkdirSync, readdirSync, existsSync, copyFileSync, statSync, cpSync } from 'node:fs';
import { join, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = dirname(fileURLToPath(import.meta.url));
const REPO = join(ROOT, '..');
const DIST = join(ROOT, 'dist');
const SITE = 'https://maoyangui.github.io/m-ui/';
const BASE = '/m-ui/';
const GITHUB = 'https://github.com/Maoyangui/m-ui';
const AUTHOR = { name: 'Maoyangui', url: 'https://github.com/Maoyangui' };
// 搜索身份:仓库只叫 m-ui,但 "m-ui" 这个词被别的项目占满了,所以对外一律带上限定语
const BRAND = { en: 'm-ui · sing-box panel by Maoyangui', zh: 'm-ui · Maoyangui 的 sing-box 面板' };
// 页脚的赞助位(付费广告,标明「赞助商」,链接带 rel="sponsored")。只放中文页的页脚一处;面板和客户端里不放广告。
// 换赞助商 / 到期撤下:改这里(留空字符串就不显示)和 README 里「赞助商」那一行。
const SPONSOR = { zh: '\n    <p class="muted small sponsor">赞助商 · <a href="https://t.me/a88321" rel="sponsored noopener" target="_blank">TikTok 广告户 @a88321</a></p>', en: '' };
const LANGS = { en: { prefix: '', hreflang: 'en', html: 'en' }, zh: { prefix: 'zh/', hreflang: 'zh-Hans', html: 'zh-CN' } };
const TODAY = new Date().toISOString().slice(0, 10);
const INCLUDE_FUTURE = process.env.INCLUDE_FUTURE === '1';

const esc = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;');
const out = (rel, data) => { const p = join(DIST, rel); mkdirSync(dirname(p), { recursive: true }); writeFileSync(p, data); };
const walk = (dir, list = []) => { for (const f of readdirSync(dir)) { const p = join(dir, f); statSync(p).isDirectory() ? walk(p, list) : list.push(p); } return list; };

const layout = readFileSync(join(ROOT, 'layout.html'), 'utf8');
const pages = []; // {lang, slug, meta, body}
const scheduled = []; // 未到日期的文章(不生成,但记进 content.json 让发布脚本知道)
for (const lang of Object.keys(LANGS)) {
  const dir = join(ROOT, 'content', lang);
  if (!existsSync(dir)) continue;
  for (const file of walk(dir).filter(f => f.endsWith('.html'))) {
    const raw = readFileSync(file, 'utf8');
    const m = raw.match(/^<!--meta\s*([\s\S]*?)-->/);
    if (!m) throw new Error('缺 meta 注释: ' + file);
    const meta = JSON.parse(m[1]);
    const slug = file.slice(dir.length + 1).replace(/\\/g, '/').replace(/\.html$/, '');
    // 正文里的 HTML 注释只给写文档的人看(比如给还没合并的功能留的位置),不进生成的页面
    const page = { lang, slug, meta, body: raw.slice(m[0].length).replace(/<!--[\s\S]*?-->\s*/g, '').trim() };
    if (meta.date && meta.date > TODAY && !INCLUDE_FUTURE) { scheduled.push(page); continue; }
    pages.push(page);
  }
}

const t = {
  en: { github: 'GitHub', install: 'Install', help: 'Help', helpLong: 'Help site', helpUrl: 'https://help.godusevpn.org/en.html', switch: '中文', switchLang: 'zh', releases: 'Releases', discussions: 'Discussions', feed: 'Feed', about: 'About', articles: 'Articles', articlesNav: 'Articles', articlesDesc: 'Technical write-ups on how m-ui is built: embedded sing-box, hot reload, multi-server sync, lines, quotas, backups.', license: 'GPL-3.0 · built on sing-box · by Maoyangui', readMore: 'Read', buy: 'Get a subscription' },
  zh: { github: 'GitHub', install: '安装', help: '帮助', helpLong: '帮助站', helpUrl: 'https://help.godusevpn.org/zh.html', switch: 'English', switchLang: 'en', releases: '发布', discussions: '讨论区', feed: '订阅', about: '关于', articles: '文章', articlesNav: '文章', articlesDesc: '关于 m-ui 怎么做的技术文章:内嵌 sing-box、热更新、多服务器同步、线路、配额、备份。', license: 'GPL-3.0 · 基于 sing-box · Maoyangui 出品', readMore: '阅读', buy: '不想自己搭建?选购节点' },
};

// 文章索引页由这里生成(不用手写内容文件):/articles/ 与 /zh/articles/
for (const lang of Object.keys(LANGS)) {
  const arts = pages.filter(p => p.lang === lang && p.meta.type === 'article').sort((a, b) => (b.meta.date || '').localeCompare(a.meta.date || ''));
  if (!arts.length) continue;
  const tr = t[lang];
  const list = arts.map(a => `<li><a href="${BASE}${LANGS[lang].prefix}${a.slug}/">${esc(a.meta.title)}</a><span class="muted small"> · ${esc(a.meta.date || '')}</span><p class="muted">${esc(a.meta.summary || a.meta.description || '')}</p></li>`).join('\n');
  pages.push({ lang, slug: 'articles', meta: { title: `${tr.articles} · m-ui`, description: tr.articlesDesc, nav: tr.articlesNav, order: 8 }, body: `<article class="doc"><h1>${tr.articles}</h1><p class="lead">${tr.articlesDesc}</p><ul class="article-list">${list}</ul></article>` });
}

// 页面路径:index → 根;其余 → <slug>/;中文加 zh/ 前缀
const pathOf = (lang, slug) => LANGS[lang].prefix + (slug === 'index' ? '' : slug + '/');
const urlOf = (lang, slug) => SITE + pathOf(lang, slug);
const has = (lang, slug) => pages.some(p => p.lang === lang && p.slug === slug);

const navFor = (lang, current) => pages
  .filter(p => p.lang === lang && p.meta.nav)
  .sort((a, b) => (a.meta.order || 99) - (b.meta.order || 99))
  .map(p => `<a href="${BASE}${pathOf(lang, p.slug)}"${p.slug === current ? ' aria-current="page"' : ''}>${esc(p.meta.nav)}</a>`)
  .join('');

const ogImage = existsSync(join(ROOT, 'assets', 'og.png')) ? SITE + 'assets/og.png' : SITE + 'logo.svg';

// 实体图谱:每页都带同一组 @graph,让搜索引擎把 m-ui、Maoyangui/m-ui、sing-box panel 和站点串起来。
// name 是仓库名 m-ui,alternateName 才是带限定语的搜索身份;sameAs 指向仓库与 Releases。
let latestVersion = '';
function graph(p) {
  const L = LANGS[p.lang];
  const nodes = [
    { '@type': 'Person', '@id': AUTHOR.url + '#person', name: AUTHOR.name, url: AUTHOR.url, sameAs: [AUTHOR.url] },
    { '@type': 'WebSite', '@id': SITE + '#website', name: 'm-ui', alternateName: [BRAND.en, 'm-ui sing-box panel'], url: SITE, inLanguage: ['en', 'zh-CN'], publisher: { '@id': AUTHOR.url + '#person' } },
    { '@type': 'SoftwareApplication', '@id': SITE + '#software', name: 'm-ui', alternateName: [BRAND.en, 'm-ui sing-box panel', 'Maoyangui/m-ui'],
      applicationCategory: 'NetworkingApplication', applicationSubCategory: 'sing-box panel', operatingSystem: 'Linux',
      url: SITE, downloadUrl: GITHUB + '/releases/latest', installUrl: SITE + 'getting-started/', softwareHelp: { '@type': 'CreativeWork', url: SITE + 'getting-started/' },
      ...(latestVersion ? { softwareVersion: latestVersion } : {}),
      license: 'https://www.gnu.org/licenses/gpl-3.0.html', isAccessibleForFree: true, offers: { '@type': 'Offer', price: '0', priceCurrency: 'USD' },
      author: { '@id': AUTHOR.url + '#person' }, sameAs: [GITHUB, GITHUB + '/releases', GITHUB + '/discussions'], image: ogImage,
      description: 'Embedded sing-box control plane for self-hosted and multi-server deployments: one Go binary, lines instead of inbound/outbound/route, dry-run and rollback on every apply, hot user/upstream reload, one master for many servers, subscriptions, resellers, WARP and certificates.' },
    { '@type': 'SoftwareSourceCode', '@id': GITHUB + '#source', name: 'Maoyangui/m-ui', alternateName: 'm-ui', codeRepository: GITHUB, programmingLanguage: 'Go', runtimePlatform: 'Linux',
      license: 'https://www.gnu.org/licenses/gpl-3.0.html', author: { '@id': AUTHOR.url + '#person' }, targetProduct: { '@id': SITE + '#software' }, url: GITHUB },
  ];
  if (p.meta.type === 'article') {
    nodes.push({ '@type': 'TechArticle', '@id': urlOf(p.lang, p.slug) + '#article', headline: p.meta.title, description: p.meta.description, url: urlOf(p.lang, p.slug),
      datePublished: p.meta.date || TODAY, dateModified: p.meta.updated || p.meta.date || TODAY, inLanguage: L.html, image: ogImage,
      author: { '@id': AUTHOR.url + '#person' }, publisher: { '@id': AUTHOR.url + '#person' }, about: { '@id': SITE + '#software' }, isPartOf: { '@id': SITE + '#website' } });
  } else {
    nodes.push({ '@type': 'WebPage', '@id': urlOf(p.lang, p.slug), url: urlOf(p.lang, p.slug), name: p.meta.title, description: p.meta.description, inLanguage: L.html,
      isPartOf: { '@id': SITE + '#website' }, about: { '@id': SITE + '#software' }, ...(p.meta.date ? { datePublished: p.meta.date } : {}), ...(p.meta.updated ? { dateModified: p.meta.updated } : {}) });
  }
  return JSON.stringify({ '@context': 'https://schema.org', '@graph': nodes });
}

function render(p) {
  const L = LANGS[p.lang], tr = t[p.lang];
  const other = tr.switchLang;
  const switchHref = BASE + pathOf(other, has(other, p.slug) ? p.slug : 'index');
  const alternates = Object.keys(LANGS).filter(l => has(l, p.slug))
    .map(l => `<link rel="alternate" hreflang="${LANGS[l].hreflang}" href="${urlOf(l, p.slug)}">`).join('\n  ')
    + `\n  <link rel="alternate" hreflang="x-default" href="${urlOf('en', has('en', p.slug) ? p.slug : 'index')}">`;
  return layout
    .replaceAll('{{lang}}', L.html)
    .replaceAll('{{title}}', esc(p.meta.title))
    .replaceAll('{{description}}', esc(p.meta.description || ''))
    .replaceAll('{{canonical}}', urlOf(p.lang, p.slug))
    .replaceAll('{{alternates}}', alternates)
    .replaceAll('{{og_image}}', ogImage)
    .replaceAll('{{og_type}}', p.meta.type === 'article' ? 'article' : 'website')
    .replaceAll('{{og_locale}}', p.lang === 'zh' ? 'zh_CN' : 'en_US')
    .replaceAll('{{jsonld}}', `<script type="application/ld+json">${graph(p)}</script>`)
    .replaceAll('{{nav}}', navFor(p.lang, p.slug))
    .replaceAll('{{switch_href}}', switchHref)
    .replaceAll('{{switch_label}}', tr.switch)
    .replaceAll('{{brand_line}}', esc(BRAND[p.lang]))
    .replaceAll('{{sponsor}}', SPONSOR[p.lang] || '')
    .replaceAll('{{t_help}}', tr.help).replaceAll('{{t_help_long}}', tr.helpLong).replaceAll('{{help_url}}', tr.helpUrl)
    .replaceAll('{{t_github}}', tr.github).replaceAll('{{t_install}}', tr.install).replaceAll('{{t_about}}', tr.about).replaceAll('{{t_articles}}', tr.articles).replaceAll('{{t_buy}}', tr.buy)
    .replaceAll('{{t_releases}}', tr.releases).replaceAll('{{t_discussions}}', tr.discussions).replaceAll('{{t_feed}}', tr.feed).replaceAll('{{t_license}}', tr.license)
    .replaceAll('{{home}}', BASE + pathOf(p.lang, 'index'))
    .replaceAll('{{getting_started}}', BASE + pathOf(p.lang, 'getting-started'))
    .replaceAll('{{about}}', BASE + pathOf(p.lang, 'about'))
    .replaceAll('{{articles}}', BASE + pathOf(p.lang, 'articles'))
    .replaceAll('{{content}}', p.body)
    .replaceAll('{{social}}', social[p.lang] || '')
    .replaceAll('{{tested}}', testedHtml(p.lang))
    .replaceAll('{{demo}}', SITE + 'demo/')
    .replaceAll('{{github}}', GITHUB)
    .replaceAll('{{author_url}}', AUTHOR.url)
    .replaceAll('{{year}}', String(new Date().getFullYear()))
    .replaceAll('{{base}}', BASE);
}

// feed.xml 需要 Releases,先取(取不到就空),softwareVersion 也从这里来
async function fetchReleases() {
  try {
    const headers = { 'User-Agent': 'm-ui-site', Accept: 'application/vnd.github+json' };
    if (process.env.GITHUB_TOKEN) headers.Authorization = 'Bearer ' + process.env.GITHUB_TOKEN;
    const res = await fetch('https://api.github.com/repos/Maoyangui/m-ui/releases?per_page=20', { headers, signal: AbortSignal.timeout(15000) });
    if (res.ok) return (await res.json()).filter(r => !r.draft && !r.prerelease && /^v\d/.test(r.tag_name || ''));
    console.warn(`取不到 Releases(HTTP ${res.status}${res.status === 403 ? ',多半是没带 GITHUB_TOKEN 被限流' : ''}),feed 只含文章`);
  } catch (e) { console.warn('取不到 Releases,feed 只含文章:', e.message); }
  return [];
}
const releases = await fetchReleases();
latestVersion = releases[0] ? String(releases[0].tag_name || '').replace(/^v/, '') : '';

// 社交证明(star / fork / 最新版本)与安装测试矩阵都在构建时从 GitHub API 取,写死进页面;
// 取不到就不显示,页面里不放任何运行时脚本或第三方组件。
async function gh(path) {
  try {
    const headers = { 'User-Agent': 'm-ui-site', Accept: 'application/vnd.github+json' };
    if (process.env.GITHUB_TOKEN) headers.Authorization = 'Bearer ' + process.env.GITHUB_TOKEN;
    const res = await fetch('https://api.github.com/repos/Maoyangui/m-ui' + path, { headers, signal: AbortSignal.timeout(15000) });
    if (res.ok) return await res.json();
    console.warn('GitHub API ' + path + ' → ' + res.status);
  } catch (e) { console.warn('GitHub API 取不到 ' + path + ':', e.message); }
  return null;
}
const repoInfo = await gh('');
const social = {};
for (const lang of Object.keys(LANGS)) {
  const parts = [];
  if (repoInfo && repoInfo.stargazers_count > 0) parts.push(`<a href="${GITHUB}/stargazers" rel="noopener">★ ${repoInfo.stargazers_count}</a>`);
  if (repoInfo && repoInfo.forks_count > 0) parts.push(`<a href="${GITHUB}/forks" rel="noopener">${repoInfo.forks_count} ${lang === 'zh' ? '个 fork' : 'forks'}</a>`);
  if (latestVersion) parts.push(`<a href="${GITHUB}/releases/latest" rel="noopener">${lang === 'zh' ? '最新版' : 'latest'} v${latestVersion}</a>`);
  social[lang] = parts.length ? ' · ' + parts.join(' · ') : '';
}

// "自动测试过的平台":只读 install-test 工作流在 main 上最近一次完成的运行,任务名 full-<os>-<arch> / logic-<image> 就是数据源。
// 没跑过、没跑成的平台不会出现 ✓;取不到数据就明说没有记录。
async function fetchTested() {
  const runs = await gh('/actions/workflows/install-test.yml/runs?branch=main&status=completed&per_page=1');
  const run = runs && runs.workflow_runs && runs.workflow_runs[0];
  if (!run) return null;
  const jobs = await gh(`/actions/runs/${run.id}/jobs?per_page=50`);
  const rows = [];
  for (const j of (jobs && jobs.jobs) || []) {
    let m;
    if ((m = /^full-(.+)-(amd64|arm64)$/.exec(j.name))) rows.push({ kind: 'full', platform: m[1], arch: m[2], ok: j.conclusion === 'success' });
    else if ((m = /^logic-(.+)$/.exec(j.name))) rows.push({ kind: 'logic', platform: m[1], arch: 'amd64', ok: j.conclusion === 'success' });
  }
  rows.sort((a, b) => a.kind.localeCompare(b.kind) || a.platform.localeCompare(b.platform) || a.arch.localeCompare(b.arch));
  return { date: String(run.updated_at || run.created_at).slice(0, 10), sha: String(run.head_sha).slice(0, 7), url: run.html_url, rows };
}
const tested = await fetchTested();
const PLATFORM = s => { const m = /^([a-z]+)[-:]?([\d.]*)(?:-arm)?$/.exec(s); const names = { ubuntu: 'Ubuntu', debian: 'Debian', rockylinux: 'Rocky Linux', almalinux: 'AlmaLinux', centos: 'CentOS', fedora: 'Fedora', alpine: 'Alpine' }; return m ? `${names[m[1]] || m[1]} ${m[2]}`.trim() : s; };
function testedHtml(lang) {
  const zh = lang === 'zh';
  const wf = `${GITHUB}/actions/workflows/install-test.yml`;
  if (!tested || !tested.rows.length) return `<p class="muted">${zh ? '还没有记录到自动安装测试的结果;<a href="' + wf + '" rel="noopener">install-test</a> 工作流第一次跑完后这里会自动列出。' : 'No automated installation run has been recorded yet; this list fills in by itself after the first <a href="' + wf + '" rel="noopener">install-test</a> run completes.'}</p>`;
  const li = tested.rows.map(r => {
    const what = r.kind === 'full'
      ? (zh ? '真机全程:安装脚本 → systemd 服务 → 面板返回 200 → 再装一次 → 卸载' : 'full run: installer → systemd service → panel answers → upgrade → uninstall')
      : (zh ? '容器:安装脚本逻辑(dry-run)与静态二进制能启动,没有 systemd' : 'container: installer logic (dry-run) and the binary starts, no systemd');
    const mark = r.ok ? '✓' : (zh ? '✗ 最近一次失败' : '✗ failed in the latest run');
    return `<li><b>${esc(PLATFORM(r.platform))} · ${r.arch}</b> — ${what} <span class="${r.ok ? 'ok' : 'bad'}">${mark}</span></li>`;
  }).join('\n');
  const foot = zh
    ? `最近一次运行:${tested.date},提交 <a href="${GITHUB}/commit/${tested.sha}" rel="noopener"><code>${tested.sha}</code></a>(<a href="${tested.url}" rel="noopener">日志</a>)。不在列表里的平台就是没有测过。`
    : `Latest run: ${tested.date}, commit <a href="${GITHUB}/commit/${tested.sha}" rel="noopener"><code>${tested.sha}</code></a> (<a href="${tested.url}" rel="noopener">log</a>). Anything not listed has not been tested.`;
  return `<ul class="tested">\n${li}\n</ul>\n<p class="muted small">${foot}</p>`;
}

for (const p of pages) out(pathOf(p.lang, p.slug) + 'index.html', render(p));

// 静态资源:样式、品牌 logo、截图、OG 图
mkdirSync(join(DIST, 'assets'), { recursive: true });
for (const f of readdirSync(join(ROOT, 'assets'))) copyFileSync(join(ROOT, 'assets', f), join(DIST, 'assets', f));
copyFileSync(join(REPO, 'brand', 'logo.svg'), join(DIST, 'logo.svg'));
const shots = join(REPO, 'docs', 'screenshots');
if (existsSync(shots)) {
  mkdirSync(join(DIST, 'img'), { recursive: true });
  for (const f of readdirSync(shots).filter(f => f.endsWith('.png'))) copyFileSync(join(shots, f), join(DIST, 'img', f));
}

// Live Demo:面板前端(web/assets)原样复制到 /demo/,只把入口换成 demo.js(内存传输层 + 演示数据)。
// 前端一改,站点一构建,演示就跟着变;没有第二份 UI 代码。
const demoSrc = join(REPO, 'web', 'assets');
const demoFix = join(ROOT, 'demo', 'fixtures.json');
if (existsSync(demoSrc) && existsSync(demoFix)) {
  cpSync(demoSrc, join(DIST, 'demo'), { recursive: true });
  let html = readFileSync(join(demoSrc, 'index.html'), 'utf8');
  if (!html.includes('src="js/app.js"')) throw new Error('web/assets/index.html 里没有 js/app.js 入口,Live Demo 组装失败');
  html = html.replace('src="js/app.js"', 'src="js/demo.js"')
    .replace(/<title>[^<]*<\/title>/, '<title>m-ui live demo · sing-box panel</title>')
    .replace('<head>', `<head>\n  <meta name="description" content="Try the real m-ui interface on sample data: no login, no backend, changes reset on refresh.">\n  <link rel="canonical" href="${SITE}demo/">`);
  out('demo/index.html', html);
  copyFileSync(join(REPO, 'brand', 'logo.svg'), join(DIST, 'demo', 'logo.svg')); // 面板里 logo.svg 由 Go 端从 brand/ 提供
  copyFileSync(join(ROOT, 'demo', 'demo.js'), join(DIST, 'demo', 'js', 'demo.js'));
  copyFileSync(demoFix, join(DIST, 'demo', 'js', 'fixtures.json'));
  copyFileSync(join(ROOT, 'demo', 'camo.json'), join(DIST, 'demo', 'js', 'camo.json')); // 页面伪装的样页(设置页预览用,按需读)
  copyFileSync(join(ROOT, 'demo', 'sub-templates.json'), join(DIST, 'demo', 'js', 'sub-templates.json')); // 订阅模板的现成写法(设置页的选择框用,按需读)
  buildDemoSupport(join(demoSrc, 'support.html'));
} else console.warn('没有 site/demo/fixtures.json,跳过 Live Demo');

// 「建议 / 支持」页:面板里是 web/support.go 按语言渲染的 Go 模板,演示站是静态的 —— 原样拷过去会把 {{if eq .Lang "zh"}} 这些露出来。
// 这里按中、英各渲染一份 support.zh.html / support.en.html(Online = false:功德箱、设备数要面板后端,演示里不放,也就不联网),
// support.html 换成按 ?lang(没有就按浏览器语言)跳过去的小页;打赏二维码用 site/demo/support-qr.png(与 handleSupportQR 同参数生成)。
function buildDemoSupport(src) {
  const tpl = readFileSync(src, 'utf8');
  const brand = readFileSync(join(REPO, 'brand', 'brand.go'), 'utf8');
  const bc = name => { const m = brand.match(new RegExp(`\\b${name}\\s*=\\s*"([^"]*)"`)); if (!m) throw new Error('brand.go 里找不到 ' + name); return m[1]; };
  const tron = bc('Tron');
  const base = {
    Telegram: bc('Telegram'), TelegramURL: 'https://t.me/' + bc('Telegram'), TelegramGroupURL: 'https://t.me/' + bc('TelegramGroup'),
    Tron: tron, TronHead: tron.slice(0, 4), TronTail: tron.slice(-4), Repo: 'https://github.com/' + bc('RepoPath'), Site: bc('Site'),
    Version: 'demo', Online: false,
  };
  const esc = v => String(v).replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&#34;');
  // 只认这页用到的几种写法:{{if eq .X "v"}} / {{if .X}} … {{else}} … {{end}}(可嵌套)、{{.X}};遇到别的就报错,别悄悄漏到页面上
  const render = data => {
    const toks = tpl.split(/(\{\{[^}]*\}\})/);
    let i = 0;
    const block = () => {
      let out = '';
      while (i < toks.length) {
        const tk = toks[i];
        if (!tk.startsWith('{{')) { out += tk; i++; continue; }
        const body = tk.slice(2, -2).trim();
        if (body === 'else' || body === 'end') return out;
        i++;
        let m;
        if ((m = body.match(/^if eq \.(\w+) "([^"]*)"$/)) || (m = body.match(/^if \.(\w+)$/))) {
          if (!(m[1] in data)) throw new Error(`support.html:没有变量 .${m[1]}`);
          const ok = m[2] !== undefined ? String(data[m[1]]) === m[2] : !!data[m[1]];
          const yes = block(); let no = '';
          if (toks[i] && toks[i].slice(2, -2).trim() === 'else') { i++; no = block(); }
          if (!toks[i] || toks[i].slice(2, -2).trim() !== 'end') throw new Error('support.html:if 没有配对的 end');
          i++;
          out += ok ? yes : no;
        } else if ((m = body.match(/^\.(\w+)$/))) {
          if (!(m[1] in data)) throw new Error(`support.html:没有变量 .${m[1]}`);
          out += esc(data[m[1]]);
        } else throw new Error('support.html:演示站不认识的模板写法 ' + tk);
      }
      return out;
    };
    const html = block();
    if (i < toks.length) throw new Error('support.html:多出来的 ' + toks[i]);
    return html;
  };
  for (const lang of ['zh', 'en']) {
    const html = render({ ...base, Lang: lang }).replace('src="support/qr"', 'src="support-qr.png"');
    if (/\{\{|\}\}/.test(html)) throw new Error('演示站支持页渲染后还有模板语法');
    out(`demo/support.${lang}.html`, html);
  }
  copyFileSync(join(ROOT, 'demo', 'support-qr.png'), join(DIST, 'demo', 'support-qr.png'));
  out('demo/support.html', `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><meta name="robots" content="noindex"><title>m-ui</title>
<script>(function(){var l=new URLSearchParams(location.search).get('lang');if(l!=='zh'&&l!=='en'){l=/^zh/i.test(navigator.language||'')?'zh':'en';}location.replace('support.'+l+'.html'+location.hash);})();</script>
</head><body><p><a href="support.zh.html">建议与支持</a> · <a href="support.en.html">Feedback &amp; Support</a></p></body></html>\n`);
}

// sitemap:每个 URL 带上语言替代;没有日期的页面用站点构建日
const urls = pages.map(p => {
  const alts = Object.keys(LANGS).filter(l => has(l, p.slug)).map(l => `<xhtml:link rel="alternate" hreflang="${LANGS[l].hreflang}" href="${urlOf(l, p.slug)}"/>`).join('');
  return `<url><loc>${urlOf(p.lang, p.slug)}</loc><lastmod>${p.meta.updated || p.meta.date || TODAY}</lastmod>${alts}</url>`;
});
out('sitemap.xml', `<?xml version="1.0" encoding="UTF-8"?>\n<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9" xmlns:xhtml="http://www.w3.org/1999/xhtml">\n${urls.join('\n')}\n</urlset>\n`);
out('robots.txt', `User-agent: *\nAllow: /\nSitemap: ${SITE}sitemap.xml\n`);
// 404 页没有自己的地址(GitHub Pages 对任何不存在的路径回它):不写指向 /404/ 的 canonical,告诉搜索引擎别收录
out('404.html', render({ lang: 'en', slug: '404', meta: { title: 'Not found · m-ui', description: '' }, body: `<section class="hero"><h1>404</h1><p class="lead">That page does not exist. <a href="${BASE}">Back to the start</a>.</p></section>` })
  .replace(/<link rel="canonical" href="[^"]*">/, '<meta name="robots" content="noindex">')
  .replace(SITE + '404/', SITE));

// IndexNow 密钥文件:内容就是密钥本身,放在站点根目录
const keyFile = join(ROOT, 'indexnow.key');
if (existsSync(keyFile)) { const key = readFileSync(keyFile, 'utf8').trim(); if (key) out(key + '.txt', key); }

// content.json:发布脚本(site/publish.mjs)据此决定哪篇文章该发到 Discussions
const manifest = [...pages, ...scheduled].filter(p => p.meta.type === 'article').map(p => ({
  lang: p.lang, slug: p.slug, title: p.meta.title, summary: p.meta.summary || p.meta.description || '', url: urlOf(p.lang, p.slug),
  date: p.meta.date || '', discussionDate: p.meta.discussionDate || p.meta.date || '', discussion: !!p.meta.discussion, published: pages.includes(p),
  source: `content/${p.lang}/${p.slug}.html`,
}));
out('content.json', JSON.stringify({ site: SITE, github: GITHUB, generated: TODAY, articles: manifest }, null, 2));

// feed.xml:Atom,Releases 与已发布文章按时间混排
const entries = [
  ...releases.map(r => ({ title: `m-ui ${r.tag_name} · sing-box panel release`, url: r.html_url, date: r.published_at || r.created_at, text: (r.body || '').slice(0, 4000) })),
  ...pages.filter(p => p.meta.type === 'article').map(p => ({ title: p.meta.title, url: urlOf(p.lang, p.slug), date: (p.meta.date || TODAY) + 'T00:00:00Z', text: p.meta.summary || p.meta.description || '' })),
].sort((a, b) => b.date.localeCompare(a.date));
copyFileSync(join(ROOT, 'feed.xsl'), join(DIST, 'feed.xsl')); // 浏览器直接打开 feed.xml 时套的样式
out('feed.xml', `<?xml version="1.0" encoding="utf-8"?>
<?xml-stylesheet type="text/xsl" href="feed.xsl"?>
<feed xmlns="http://www.w3.org/2005/Atom">
  <title>m-ui · sing-box panel by Maoyangui — releases and articles</title>
  <subtitle>New versions and technical write-ups for m-ui, the embedded sing-box multi-server panel</subtitle>
  <link href="${SITE}feed.xml" rel="self"/>
  <link href="${SITE}"/>
  <id>${SITE}</id>
  <author><name>${AUTHOR.name}</name><uri>${AUTHOR.url}</uri></author>
  <updated>${esc(entries[0] ? entries[0].date : new Date().toISOString())}</updated>
${entries.map(e => `  <entry>
    <title>${esc(e.title)}</title>
    <link href="${esc(e.url)}"/>
    <id>${esc(e.url)}</id>
    <updated>${esc(e.date)}</updated>
    <content type="text">${esc(e.text)}</content>
  </entry>`).join('\n')}
</feed>
`);
console.log(`站点已生成:${pages.length} 个页面(${scheduled.length} 篇待发布),${releases.length} 条 release → ${DIST}`);
