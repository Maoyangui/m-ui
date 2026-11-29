// 帮助站的交互:目录(窄屏折叠到顶部)、右栏「本章内容」、页内搜索、代理视图、语言切换、浅色 / 深色切换、复制安装命令、
// 把页面上的「问 AI 客服」接到小窗。
// zh.html 与 en.html 共用,界面文字都写在各自的 HTML 里(data-* 属性),这里不放任何文案。不请求任何东西,纯本页操作
// (小窗和它的联网在 support.js 里:后台开着才有;这里只在它在的时候调 window.MUISupport.open)。
(function () {
  'use strict';
  var root = document.documentElement;
  var doc = document.getElementById('doc');
  var toc = document.getElementById('toc');
  var tocList = document.getElementById('toc-list');
  var tocBtn = document.getElementById('toc-btn');
  var input = document.getElementById('q');
  var clearBtn = document.getElementById('q-clear');
  var status = document.getElementById('status');
  var reseller = root.classList.contains('rv');
  var each = function (list, fn) { Array.prototype.forEach.call(list, fn); };
  var toArray = function (list) { return Array.prototype.slice.call(list); };

  // 当前视图里不显示的内容,目录和搜索都要跳过:代理视图藏 data-scope="admin" 和 .av-only,管理员视图藏 data-scope="reseller"
  // 和 .rv-only(和 help.css 里藏起来的一一对应,搜不到看不见的字)
  var hiddenScope = reseller ? '[data-scope~="admin"], .av-only' : '[data-scope~="reseller"], .rv-only';
  var scoped = function (el) { return !!(el && el.closest && el.closest(hiddenScope)); };
  var chapters = toArray(doc.querySelectorAll('.chap')).filter(function (c) { return !scoped(c); });
  var sectionsOf = function (c) { return toArray(c.children).filter(function (s) { return s.classList.contains('sec') && !scoped(s); }); };
  var titleOf = function (sec) { var h = sec.querySelector('h2, h3'); return h ? h.textContent.trim() : ''; };

  // ---- 目录 ----
  var links = {}; // id → 目录里的链接
  var items = {}; // id → 目录里的 li
  var titles = {}; // id → 标题(建目录时记下:之后标题里会多一个 # 链接,再取就不干净了)
  function buildToc() {
    var lastPart = null, ul = null;
    chapters.forEach(function (c) {
      var part = c.closest('.part');
      if (part !== lastPart || !ul) {
        lastPart = part;
        if (part && part.getAttribute('data-title')) {
          var g = document.createElement('div');
          g.className = 'grp';
          g.textContent = part.getAttribute('data-title');
          tocList.appendChild(g);
        }
        ul = document.createElement('ul');
        tocList.appendChild(ul);
      }
      var li = document.createElement('li');
      li.className = 'c';
      li.appendChild(tocLink(c.id, titleOf(c)));
      items[c.id] = li;
      var secs = sectionsOf(c);
      if (secs.length) {
        var su = document.createElement('ul');
        su.className = 's';
        secs.forEach(function (s) {
          var sl = document.createElement('li');
          sl.appendChild(tocLink(s.id, titleOf(s)));
          items[s.id] = sl;
          su.appendChild(sl);
        });
        li.appendChild(su);
      }
      ul.appendChild(li);
    });
  }
  function tocLink(id, text) {
    var a = document.createElement('a');
    a.href = '#' + id;
    a.textContent = text;
    links[id] = a;
    titles[id] = text;
    return a;
  }

  // ---- 右栏「本章内容」:读到哪一章就列哪一章的小节,读到的那一节标出来(够宽才显示,见 help.css) ----
  var rail = document.getElementById('rail');
  var railList = document.getElementById('rail-list');
  var railChap = document.getElementById('rail-chap');
  var railFor = null, railLinks = {};
  function renderRail(chap, found) {
    if (!rail || !railList) return;
    if (chap !== railFor) {
      railFor = chap;
      railLinks = {};
      railList.textContent = '';
      if (railChap) {
        railChap.textContent = chap ? titles[chap.id] || '' : '';
        railChap.setAttribute('href', chap ? '#' + chap.id : '#top');
      }
      if (chap) sectionsOf(chap).forEach(function (s) {
        var li = document.createElement('li'), a = document.createElement('a');
        a.href = '#' + s.id;
        a.textContent = titles[s.id] || '';
        li.appendChild(a);
        railList.appendChild(li);
        railLinks[s.id] = a;
      });
      rail.scrollTop = 0;
    }
    each(railList.querySelectorAll('a.active'), function (a) { a.classList.remove('active'); });
    var on = found && railLinks[found.id];
    if (on) {
      on.classList.add('active');
      // 右栏自己滚到能看见这一项(小节很多的章)
      var t = on.getBoundingClientRect().top - rail.getBoundingClientRect().top + rail.scrollTop, h = rail.clientHeight;
      if (t < rail.scrollTop + 40) rail.scrollTop = Math.max(0, t - 40);
      else if (t > rail.scrollTop + h - 60) rail.scrollTop = t - h + 60;
    }
  }

  // 标题旁的 # 链接,方便复制某一节的地址
  function addAnchors() {
    each(doc.querySelectorAll('.chap > h2, .sec > h3'), function (h) {
      var id = h.parentNode.id;
      if (!id) return;
      var a = document.createElement('a');
      a.className = 'anchor';
      a.href = '#' + id;
      a.textContent = '#';
      a.setAttribute('aria-label', h.textContent.trim());
      h.appendChild(a);
    });
  }

  // ---- 当前位置:滚动时高亮目录里的对应项,并把地址栏的 #锚点 跟上(切换语言时停在同一节) ----
  var current = null;
  var searching = false;
  function headerHeight() { return document.querySelector('.head').getBoundingClientRect().height; }
  // 地址里的 #锚点 对应的元素;锚点写坏了(不合法的百分号编码)就按原样找,找不到返回 null
  function hashTarget() {
    var raw = location.hash.slice(1), id = raw;
    if (!raw) return null;
    try { id = decodeURIComponent(raw); } catch (e) { /* 原样用 */ }
    return document.getElementById(id);
  }
  function spy() {
    var line = headerHeight() + 24, found = null, shown = [];
    chapters.forEach(function (c) {
      if (c.hidden) return;
      shown.push(c);
      if (c.getBoundingClientRect().top <= line) found = c;
      sectionsOf(c).forEach(function (s) {
        if (s.hidden) return;
        shown.push(s);
        if (s.getBoundingClientRect().top <= line) found = s;
      });
    });
    // 滚到了底:最后一章很短,顶端到不了判定线。点过的那一节(地址里的锚点)在屏幕里就停在它,否则取屏幕里最后一块。
    // 页面没有可滚的(比如搜索结果很少)时不算
    if (shown.length && window.scrollY > 0 && window.innerHeight + window.scrollY >= root.scrollHeight - 2) {
      var top = headerHeight() - 1, bottom = window.innerHeight;
      var inView = function (el) { var t = el.getBoundingClientRect().top; return t >= top && t < bottom; };
      var target = hashTarget();
      if (target && shown.indexOf(target) >= 0 && inView(target)) found = target;
      else for (var i = shown.length - 1; i >= 0; i--) if (inView(shown[i])) { found = shown[i]; break; }
    }
    if (!found && chapters.length) found = chapters[0];
    if (!found || found === current) return;
    current = found;
    each(tocList.querySelectorAll('a.active'), function (a) { a.classList.remove('active'); });
    var chap = found.classList.contains('chap') ? found : found.closest('.chap');
    if (links[found.id]) links[found.id].classList.add('active');
    if (chap && links[chap.id]) links[chap.id].classList.add('active');
    if (!searching) {
      each(tocList.querySelectorAll('li.c.open'), function (li) { if (!chap || li !== items[chap.id]) li.classList.remove('open'); });
      if (chap && items[chap.id]) items[chap.id].classList.add('open');
    }
    renderRail(chap, found);
    // 三栏时左边目录不列小节(那个链接是藏着的):让目录跟到章名
    var shownLink = links[found.id];
    if (shownLink && !shownLink.offsetParent && chap) shownLink = links[chap.id];
    keepVisible(shownLink);
    if (!searching && userScrolled && history.replaceState) history.replaceState(null, '', '#' + found.id);
  }
  // 目录自己滚到能看见当前项(只动目录,不动页面)。位置按屏幕坐标算:目录是 sticky 的,offsetTop 会随页面滚动变
  function keepVisible(a) {
    if (!a || toc.classList.contains('open') || getComputedStyle(toc).position === 'fixed') return;
    var t = a.getBoundingClientRect().top - toc.getBoundingClientRect().top + toc.scrollTop, h = toc.clientHeight;
    if (t < toc.scrollTop + 40) toc.scrollTop = Math.max(0, t - 40);
    else if (t > toc.scrollTop + h - 60) toc.scrollTop = t - h + 60;
  }
  var userScrolled = false;
  var ticking = false;
  window.addEventListener('scroll', function () {
    userScrolled = true;
    if (ticking) return;
    ticking = true;
    requestAnimationFrame(function () { ticking = false; spy(); });
  }, { passive: true });

  // ---- 窄屏:目录收在顶栏的按钮里 ----
  function setTocOpen(open) {
    toc.classList.toggle('open', open);
    if (tocBtn) tocBtn.setAttribute('aria-expanded', open ? 'true' : 'false');
  }
  if (tocBtn) tocBtn.addEventListener('click', function (e) { e.stopPropagation(); setTocOpen(!toc.classList.contains('open')); });
  toc.addEventListener('click', function (e) { if (e.target.closest('a')) setTocOpen(false); });
  document.addEventListener('click', function (e) {
    if (toc.classList.contains('open') && !toc.contains(e.target) && e.target !== tocBtn) setTocOpen(false);
  });

  // ---- 搜索:按小节过滤,多个词之间是"并且";命中的字用 CSS 高亮,不改正文 ----
  var norm = function (s) { return String(s).toLowerCase().replace(/\s+/g, ' ').trim(); };
  // 取一块的文字;代理视图里藏起来的部分不算
  function textOf(el) {
    var out = [];
    var walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT, null);
    for (var n = walk.nextNode(); n; n = walk.nextNode()) if (!scoped(n.parentNode)) out.push(n.data);
    return norm(out.join(' '));
  }
  var blocks = [];
  chapters.forEach(function (c) {
    var head = toArray(c.children).filter(function (x) { return !x.classList.contains('sec'); });
    blocks.push({ el: c, chap: c, head: true, nodes: head, text: norm(head.map(function (x) { return scoped(x) ? '' : textOf(x); }).join(' ')) });
    sectionsOf(c).forEach(function (s) { blocks.push({ el: s, chap: c, head: false, nodes: [s], text: textOf(s) }); });
  });

  var hasHighlight = typeof CSS !== 'undefined' && CSS.highlights && typeof Highlight === 'function';
  function clearMarks() { if (hasHighlight) CSS.highlights.delete('help-hit'); }
  function mark(nodes, terms) {
    if (!hasHighlight) return;
    var ranges = [];
    nodes.forEach(function (el) {
      var walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT, null);
      for (var n = walk.nextNode(); n && ranges.length < 3000; n = walk.nextNode()) {
        if (scoped(n.parentNode) || n.parentNode.closest('.anchor')) continue;
        var low = n.data.toLowerCase();
        terms.forEach(function (t) {
          for (var i = low.indexOf(t); i >= 0 && ranges.length < 3000; i = low.indexOf(t, i + t.length)) {
            var r = new Range();
            r.setStart(n, i);
            r.setEnd(n, i + t.length);
            ranges.push(r);
          }
        });
      }
    });
    try {
      if (ranges.length) CSS.highlights.set('help-hit', new Highlight(...ranges));
    } catch (e) { /* 高亮只是锦上添花,浏览器不支持时照样过滤 */ }
  }

  var askBtn = status.querySelector('.status-ask');
  function resetSearch() {
    searching = false;
    root.classList.remove('searching');
    if (askBtn) askBtn.hidden = true;
    clearMarks();
    status.hidden = true;
    chapters.forEach(function (c) { c.hidden = false; sectionsOf(c).forEach(function (s) { s.hidden = false; }); });
    each(tocList.querySelectorAll('li'), function (li) { li.hidden = false; });
    each(tocList.querySelectorAll('.grp'), function (g) { g.hidden = false; });
    each(tocList.querySelectorAll('li.c.open'), function (li) { li.classList.remove('open'); });
    current = null;
    spy();
  }

  function runSearch(q) {
    var terms = norm(q).split(' ').filter(Boolean);
    clearBtn.hidden = !q;
    if (!terms.length) { resetSearch(); return; }
    searching = true;
    root.classList.add('searching');
    clearMarks();
    var hits = 0, marked = [];
    var hit = function (b) { return terms.every(function (t) { return b.text.indexOf(t) >= 0; }); };
    chapters.forEach(function (c) {
      var own = blocks.filter(function (b) { return b.chap === c; });
      var headHit = hit(own[0]);
      var secHits = own.slice(1).filter(hit);
      var show = headHit || secHits.length > 0;
      c.hidden = !show;
      items[c.id].hidden = !show;
      items[c.id].classList.toggle('open', show);
      own.slice(1).forEach(function (b) {
        var visible = show && (headHit || secHits.indexOf(b) >= 0);
        b.el.hidden = !visible;
        if (items[b.el.id]) items[b.el.id].hidden = !visible;
      });
      if (headHit) { hits++; marked = marked.concat(own[0].nodes); }
      secHits.forEach(function (b) { hits++; marked.push(b.el); });
    });
    // 目录分组下面一个也没剩时,把分组名也藏起来
    each(tocList.querySelectorAll('.grp'), function (g) {
      var ul = g.nextElementSibling;
      g.hidden = !ul || !toArray(ul.children).some(function (li) { return !li.hidden; });
    });
    // 几个词连在一起出现时只高亮整句,免得 port 把 support 里的 port 也标出来
    var phrase = terms.join(' ');
    var phraseHit = terms.length > 1 && blocks.some(function (b) { return b.text.indexOf(phrase) >= 0; });
    mark(marked, phraseHit ? [phrase] : terms);
    status.hidden = false;
    // 只命中一处时用单数的写法(英文);占位符用 split / join 换,搜索词里的 $& 之类原样显示
    var tpl = !hits ? status.getAttribute('data-none') : (hits === 1 && status.getAttribute('data-found-one')) || status.getAttribute('data-found');
    status.querySelector('span').textContent = tpl.split('{n}').join(String(hits)).split('{q}').join(q.trim());
    // 一处都没搜到:AI 客服开着的话,给一个「问 AI 客服」(把搜的词带进输入框,不替用户发)
    if (askBtn) { askBtn.hidden = hits > 0; askBtn.setAttribute('data-ask', q.trim()); }
    current = null;
    window.scrollTo(0, 0);
    spy();
  }

  var timer = null;
  input.addEventListener('input', function () {
    clearTimeout(timer);
    timer = setTimeout(function () { runSearch(input.value); }, 120);
  });
  input.addEventListener('keydown', function (e) {
    if (e.key === 'Escape') { input.value = ''; runSearch(''); input.blur(); }
  });
  var clearSearch = function () { input.value = ''; runSearch(''); input.focus(); };
  clearBtn.addEventListener('click', clearSearch);
  status.querySelector('.status-clear').addEventListener('click', clearSearch);

  // ---- 复制(介绍区的安装命令):按钮的 data-copy 是要复制的那一块的 id ----
  each(document.querySelectorAll('[data-copy]'), function (btn) {
    var label = btn.textContent, back = null;
    var done = function () {
      btn.textContent = btn.getAttribute('data-done') || label;
      btn.classList.add('done');
      clearTimeout(back);
      back = setTimeout(function () { btn.textContent = label; btn.classList.remove('done'); }, 1600);
    };
    btn.addEventListener('click', function () {
      var src = document.getElementById(btn.getAttribute('data-copy'));
      if (!src) return;
      var text = src.textContent.trim();
      // 旧浏览器、非 https:退回选中再复制
      var fallback = function () {
        var ta = document.createElement('textarea');
        ta.value = text;
        ta.setAttribute('readonly', '');
        ta.style.position = 'fixed';
        ta.style.opacity = '0';
        document.body.appendChild(ta);
        ta.select();
        try { if (document.execCommand('copy')) done(); } catch (e) { /* 复制不了就算了,命令就在眼前,可以手选 */ }
        document.body.removeChild(ta);
      };
      if (navigator.clipboard && window.isSecureContext) navigator.clipboard.writeText(text).then(done, fallback);
      else fallback();
    });
  });

  // ---- 「问 AI 客服」:带 data-ai-open 的入口(只在小窗在的时候显示)点了打开小窗;带 data-ask 的把那句话填进输入框 ----
  document.addEventListener('click', function (e) {
    var b = e.target.closest ? e.target.closest('[data-ai-open]') : null;
    if (!b || !window.MUISupport) return;
    e.preventDefault();
    window.MUISupport.open(b.getAttribute('data-ask') || '');
  });
  // 和面板一样:按 / 聚焦搜索框
  document.addEventListener('keydown', function (e) {
    if (e.key === '/' && !e.ctrlKey && !e.metaKey && !e.altKey && !/^(INPUT|TEXTAREA|SELECT)$/.test((document.activeElement || {}).tagName || '')) {
      e.preventDefault();
      input.focus();
      input.select();
    }
    if (e.key === 'Escape' && toc.classList.contains('open')) setTocOpen(false);
  });

  // ---- 浅色 / 深色:默认跟系统;点顶栏的按钮手动切,记在本机(下次打开、404 页、小窗都照这个) ----
  var themeBtn = document.getElementById('theme-btn');
  var sysDark = window.matchMedia ? window.matchMedia('(prefers-color-scheme: dark)') : null;
  function themeNow() {
    var t = root.getAttribute('data-theme');
    if (t === 'light' || t === 'dark') return t;
    return sysDark && sysDark.matches ? 'dark' : 'light';
  }
  function labelTheme() {
    if (!themeBtn) return;
    var tip = themeBtn.getAttribute(themeNow() === 'dark' ? 'data-to-light' : 'data-to-dark') || '';
    themeBtn.setAttribute('aria-label', tip);
    themeBtn.setAttribute('title', tip);
  }
  if (themeBtn) {
    themeBtn.addEventListener('click', function () {
      var next = themeNow() === 'dark' ? 'light' : 'dark';
      root.setAttribute('data-theme', next);
      try { localStorage.setItem('m-ui-theme', next); } catch (e) { /* 记不住就只管这一次 */ }
      // 从面板点过来时地址里带着 ?theme=:去掉它,不然一刷新又回到链接上写的那个
      if (/[?&]theme=/.test(location.search) && history.replaceState) {
        var rest = location.search.slice(1).split('&').filter(function (p) { return p && p.split('=')[0] !== 'theme'; });
        history.replaceState(null, '', location.pathname + (rest.length ? '?' + rest.join('&') : '') + location.hash);
      }
      labelTheme();
    });
    if (sysDark) {
      var onSys = function () { labelTheme(); };
      if (sysDark.addEventListener) sysDark.addEventListener('change', onSys);
      else if (sysDark.addListener) sysDark.addListener(onSys);
    }
    labelTheme();
  }

  // 记住这次看的是哪种语言:直接打开站点首页(index.html)时按它跳
  try { localStorage.setItem('m-ui-lang', /^zh/i.test(document.documentElement.lang || '') ? 'zh' : 'en'); } catch (e) {}

  // ---- 切换语言:带上视图参数和当前所在的小节 ----
  var langLink = document.getElementById('lang-link');
  if (langLink) langLink.addEventListener('click', function () {
    var base = langLink.getAttribute('href').split(/[?#]/)[0];
    langLink.href = base + location.search + (current ? '#' + current.id : location.hash);
  });

  buildToc();
  addAnchors();
  // 打开时带着 #锚点:等目录建好再定位一次(窄屏顶栏更高,浏览器自己那一下可能被挡住)
  var target = hashTarget();
  if (target && !target.closest('[hidden]') && !scoped(target)) target.scrollIntoView();
  spy();
})();
