/*
 * Designer 页面脚本。
 *
 * 结构：状态（S）→ 渲染（工作区/插件/文件树/标签/清单/问题/构建/联调）→
 * 编辑器（高亮、行号、补全、诊断）。没有框架，因为这一页需要的只有
 * "局部重绘"与"一个请求返回后重绘哪块"，用几十个函数就够，且不引入构建链。
 */
(function () {
  'use strict';

  var root = document.getElementById('page-designer');
  if (!root) return;

  var $ = function (id) { return document.getElementById(id); };
  var apiBase = '/api/designer';

  // ---------- 界面语言 ----------
  // 文案以中文源文为键：平台把产品词典并进 window.__i18n，这里按当前语言换词。
  // 换词只发生在文本节点与提示属性上，不参与任何逻辑判断，代码里仍是中文一份。
  var T = (function () {
    var dict = {};
    var CJK = /[\u4e00-\u9fff]/;
    var keys = [];
    var ATTRS = ['title', 'placeholder', 'aria-label'];
    var quiet = false;

    // 词典由壳子在页面末尾注入，本页脚本可能先跑：取用时才读，不依赖加载顺序。
    function ready() {
      if (keys.length) return true;
      dict = window.__i18n || {};
      keys = Object.keys(dict).filter(function (k) { return CJK.test(k); })
        .sort(function (a, b) { return b.length - a.length; });
      return keys.length > 0;
    }

    // text 逐字扫描：命中已有的键就换成译文，没命中的原样照抄，
    // 于是「已保存 foo.go」这类拼接出来的句子也能整段换掉。
    function text(s) {
      if (!s || !CJK.test(s) || !ready()) return s;
      var out = '', i = 0;
      while (i < s.length) {
        var hit = '';
        for (var n = 0; n < keys.length; n++) {
          if (s.startsWith(keys[n], i)) { hit = keys[n]; break; }
        }
        if (hit) { out += dict[hit]; i += hit.length; } else { out += s.charAt(i); i++; }
      }
      return out;
    }

    // 这些容器里装的是用户自己的内容（代码、描述、日志），替他改字就是改数据：
    // 只翻译它们的属性，里面的正文一律不动。
    var SKIP_CHILD = /^(TEXTAREA|INPUT|PRE|CODE|SCRIPT|STYLE)$/;

    function walk(n) {
      if (n.nodeType === 3) {
        var v = text(n.nodeValue);
        if (v !== n.nodeValue) n.nodeValue = v;
        return;
      }
      if (n.nodeType !== 1) return;
      for (var a = 0; a < ATTRS.length; a++) {
        var attr = ATTRS[a], cur = n.getAttribute(attr);
        if (cur) {
          var w = text(cur);
          if (w !== cur) n.setAttribute(attr, w);
        }
      }
      if (SKIP_CHILD.test(n.tagName) || n.hasAttribute('data-raw')) return;
      for (var c = n.firstChild; c; c = c.nextSibling) walk(c);
    }

    function apply(el) {
      if (quiet || !el || !ready()) return;
      quiet = true;
      try { walk(el); } finally { quiet = false; }
    }

    return { ready: ready, text: text, apply: apply };
  })();

  var S = {
    state: null,
    ws: '',
    unit: '',
    unitView: null,
    tree: [],
    collapsed: {},
    // selPath 是文件树里被点中的那一项（相对路径）：单击只选中，双击才打开/展开。
    selPath: '',
    tabs: [],
    active: '',
    manifest: null,
    draft: null,
    issues: [],
    completion: null,
    busy: false,
    run: null,
    runTimer: null,
    dbg: null,
    dbgTimer: null,
    bps: {},
    dbgStopKey: '',
    // con 是当前控制台页签；conClear 记两个控制台各自「清空显示」时的水位。
    con: 'proc',
    conClear: { proc: 0, dbg: 0 },
    saveTimer: null,
    manifestTimer: null
  };

  // PROJ_TAB 是工程配置页在标签栏里的占位路径：它不是磁盘上的文件，
  // 打开 .uspp 时才有这一页，写代码时不会有。
  var PROJ_TAB = '@project';

  function projectTab() {
    return S.tabs.filter(function (t) { return t.kind === 'project'; })[0] || null;
  }

  // ---------- 基础工具 ----------

  function esc(s) {
    return String(s == null ? '' : s)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }

  var LANG_LABEL = {
    go: 'Go', json: 'JSON', html: 'HTML', css: 'CSS',
    js: 'JavaScript', md: 'Markdown', text: '纯文本', '-': '-'
  };
  function langLabel(lang) {
    return LANG_LABEL[lang] || (lang ? String(lang) : '纯文本');
  }

  // appVersion：构建时注入的版本与提交号，缺失时只显示 dev。
  function appVersion() {
    var st = S.state || {};
    var v = st.version || 'dev';
    var c = st.commit;
    if (!c || c === 'none') return v;
    return v + ' · ' + c;
  }

  function enc(s) { return encodeURIComponent(s == null ? '' : s); }

  function api(path, opts) {
    var o = opts || {};
    o.headers = Object.assign({ 'Content-Type': 'application/json' }, o.headers || {});
    return fetch(apiBase + path, o).then(function (res) {
      return res.text().then(function (text) {
        var data = null;
        try { data = text ? JSON.parse(text) : null; } catch (e) { data = null; }
        if (!res.ok) {
          var msg = data && data.error ? data.error.message : ('HTTP ' + res.status);
          var err = new Error(msg);
          err.code = data && data.error ? data.error.code : '';
          err.payload = data;
          throw err;
        }
        return data;
      });
    });
  }

  function post(path, body) {
    return api(path, { method: 'POST', body: JSON.stringify(body || {}) });
  }

  var msgTimer = 0;
  function say(text, bad) {
    var bar = document.querySelector('.dz-bar');
    var el = document.querySelector('.dz-msg');
    if (!el) {
      el = document.createElement('span');
      el.className = 'dz-msg';
      el.style.cssText = 'font-size:11px;color:var(--dim);max-width:420px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap';
      bar.appendChild(el);
    }
    el.textContent = text || '';
    el.style.color = bad ? 'var(--err)' : 'var(--ok)';
    // 开始页把顶栏整体收起了，但"打不开这个工程"这种事必须能看见：
    // 有话说的时候把顶栏露出来，说完再收回去。
    if (bar) bar.hidden = !text && S.start;
    clearTimeout(msgTimer);
    msgTimer = setTimeout(function () {
      el.textContent = '';
      if (bar && S.start) bar.hidden = true;
    }, 5000);
  }

  // 多行字段按内容自动长高：先归零再取 scrollHeight，避免越改越高。
  function autosize(el) {
    if (!el || el.tagName !== 'TEXTAREA') return;
    el.style.height = 'auto';
    el.style.height = Math.max(el.scrollHeight, 30) + 'px';
  }

  function unitUrl(q) {
    return q + (q.indexOf('?') >= 0 ? '&' : '?') + 'ws=' + enc(S.ws) + '&unit=' + enc(S.unit);
  }

  function activeTab() {
    for (var i = 0; i < S.tabs.length; i++) if (S.tabs[i].path === S.active) return S.tabs[i];
    return null;
  }

  // ---------- 状态与选择 ----------

  // booted 为假表示页面刚载入：不自动接管上次的工程，先停在开始页。
  var booted = false;

  // 页面上的「工程」就是一个插件工程：把一个工作区里的每个插件单元摊平，
  // 一个单元即一个工程，界面上不再出现「插件」这一层。
  function projects() {
    var out = [];
    ((S.state && S.state.workspaces) || []).forEach(function (w) {
      (w.units || []).forEach(function (u) {
        var raw = String(u.dir == null ? '' : u.dir);
        var dir = raw.replace(/\//g, '\\');
        var path = (!dir || dir === '.') ? w.path : (w.path + '\\' + dir);
        out.push({
          key: w.id + '|' + u.id, ws: w.id, unit: u.id,
          name: u.label || u.id,
          kind: u.kind, issues: u.issues,
          exists: u.exists, path: path,
          createdAt: w.created_at || '', lastOpenedAt: w.last_opened_at || ''
        });
      });
    });
    // 最近打开的排前面；同一工程里多个单元保持原有顺序。
    out.sort(function (a, b) { return String(b.lastOpenedAt).localeCompare(String(a.lastOpenedAt)); });
    return out;
  }

  // fmtTime 把 RFC3339 转成界面上好读的「2026-12-14 15:32」。
  function fmtTime(iso) {
    if (!iso) return '';
    var d = new Date(iso);
    if (isNaN(d.getTime())) return String(iso);
    var p = function (n) { return (n < 10 ? '0' : '') + n; };
    return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes());
  }

  function projectOf(ws, unit) {
    var list = projects();
    for (var i = 0; i < list.length; i++) if (list[i].ws === ws && list[i].unit === unit) return list[i];
    return null;
  }

  function refresh(keep) {
    return api('/state').then(function (st) {
      S.state = st;
      renderEnvPanel();

      var keepIt = booted && keep && S.ws && S.unit && projectOf(S.ws, S.unit);
      if (!keepIt) {
        stopRunPoll(); stopDebugPoll();
        S.ws = ''; S.unit = ''; S.unitView = null;
        S.tree = []; S.tabs = []; S.active = ''; S.selPath = '';
        S.manifest = null; S.draft = null;
        S.dbg = null; S.bps = {};
      }
      booted = true;

      if (!S.ws || !S.unit) {
        renderStart();
        showStart(true);
        renderBar();
        showProjectPage(false);
        renderTabs(); renderTree(); setEditor('');
        renderManifest(); renderIssues();
        S.unitView = null;
        $('dz-tree-title').textContent = '文件';
        return;
      }
      showStart(false);
      renderBar();
      return selectUnit(S.unit, true);
    }).catch(function (e) {
      say(e.message, true);
    });
  }

  function selectUnit(id, firstLoad) {
    stopRunPoll();
    stopDebugPoll();
    S.dbg = null;
    S.dbgStopKey = '';
    S.bps = {};
    S.unit = id;
    S.unitView = null;
    var refs = (S.state && S.state.workspaces) || [];
    for (var i = 0; i < refs.length; i++) {
      if (refs[i].id !== S.ws) continue;
      var us = refs[i].units || [];
      for (var j = 0; j < us.length; j++) if (us[j].id === id) S.unitView = us[j];
    }
    return Promise.all([
      api(unitUrl('/tree')).then(function (d) { S.tree = sourceEntries(d.entries); }),
      loadManifest()
    ]).then(function () {
      S.collapsed = {};
      renderTree();
      renderTabs();
      renderBar();
      var has = function (p) { return S.tree.some(function (e) { return !e.dir && e.path === p; }); };
      if (!S.tabs.length) {
        var pick = has('plugin.go') ? 'plugin.go' : (has('plugin.json') ? 'plugin.json' : '');
        if (pick) {
          openFile(pick);
        } else {
          setEditor('');
        }
      } else {
        activate(S.active);
      }
      // 切工程/首次打开都要读一次运行状态：预览进程在后台继续活着，界面不能谎报“未运行”。
      refreshRun();
    }).catch(function (e) { say(e.message, true); });
  }

  // 工程菜单的开合只有一处：按钮、动作、点外面、Esc 都走它。
  function closeProjMenu() {
    var menu = $('dz-menu-proj');
    if (!menu) return;
    menu.classList.remove('open');
    $('dz-menu-proj-btn').setAttribute('aria-expanded', 'false');
    $('dz-menu-proj-pop').hidden = true;
  }

  function renderBar() {
    var nameEl = $('dz-ws-name');
    var list = projects();
    var sbPath = $('dz-sb-path');
    // 状态栏左侧写工程目录的绝对路径：多人共用一台机器时，"hello-probe" 这点信息不够。
    var cur = null;
    for (var i = 0; i < list.length; i++) {
      if (list[i].ws === S.ws && list[i].unit === S.unit) { cur = list[i]; break; }
    }
    if (sbPath) sbPath.textContent = (cur && cur.path) || '未打开工程';
    // 开始页自带工程入口：顶栏不摆工程控件。
    if (S.start) {
      if (nameEl) nameEl.textContent = '未打开工程';
      var emptyHost = $('dz-proj-list');
      if (emptyHost) emptyHost.innerHTML = '';
      return;
    }
    // 顶栏那颗按钮就是当前工程名：点它才出工程列表与新建/打开/关闭，
    // 不再另立一个"工程"标签，也没有第二排按钮。
    if (nameEl) nameEl.textContent = (cur && cur.name) || '未打开工程';
    var host = $('dz-proj-list');
    if (host) {
      host.innerHTML = list.map(function (p) {
        var on = p.ws === S.ws && p.unit === S.unit;
        return '<button type="button" role="menuitemradio" aria-checked="' + (on ? 'true' : 'false') +
          '" data-key="' + esc(p.key) + '"' + (on ? ' class="on"' : '') + '>' +
          '<span class="dz-projlabel">' + esc(p.name) + '</span>' +
          (on ? '<span class="dz-check" aria-hidden="true">✓</span>' : '') +
          '</button>';
      }).join('');
    }
    var sep = $('dz-proj-sep');
    if (sep) sep.hidden = !list.length;
    $('dz-ws-close').disabled = !S.ws;
  }

  // 开始页：未打开工程时代替工作台。
  function showStart(on) {
    S.start = !!on;
    $('dz-start').hidden = !on;
    $('dz-work').hidden = on;
    // 开始页本身就是工程入口：顶栏不再重复工程控件。
    $('dz-menu-proj').hidden = on;
    // 没有工程就没有构建、运行、调试、停止可谈：连那条空工具栏一起收掉，
    // 不留一排点不动的图标在那儿问"这是干什么的"。
    var bar = $('dz-bar');
    if (bar) bar.hidden = on;
  }

  function renderStart() {
    var host = $('dz-start-list');
    var list = projects();
    if (!list.length) {
      host.innerHTML = '<div class="dz-start-empty">还没有工程。先新建一个，或把已有的插件目录打开。</div>';
      return;
    }
    host.innerHTML = list.map(function (p) {
      var bad = p.exists ? '' : '<span class="dz-start-bad">目录已不在</span>';
      var issues = p.issues > 0 ? '<span class="dz-start-bad">' + p.issues + ' 个问题</span>' : '';
      // 路径给绝对值：工程不一定建在 run\projects 底下，相对路径认不出它是哪台机器上的哪一层。
      return '<div class="dz-start-row" data-key="' + esc(p.key) + '" role="button" tabindex="0" title="' + esc(p.path) + '">' +
        '<span class="dz-start-name" data-raw>' + esc(p.name) + '</span>' +
        '<button type="button" class="mini ghost dz-start-more" data-more="' + esc(p.key) + '" title="更多" aria-haspopup="menu">…</button>' +
        '<span class="dz-start-path" data-raw title="' + esc(p.path) + '">' + esc(p.path) + '</span>' +
        '<span class="dz-start-meta">' + issues + bad + '</span>' +
        '<span class="dz-start-time"><i>最近打开 ' + esc(fmtTime(p.lastOpenedAt) || '—') + '</i><i>创建 ' + esc(fmtTime(p.createdAt) || '—') + '</i></span>' +
        '</div>';
    }).join('');
    Array.prototype.forEach.call(host.querySelectorAll('.dz-start-row'), function (row) {
      row.addEventListener('click', function (ev) {
        if (ev.target.closest('[data-more]')) return;
        openProject(row.getAttribute('data-key'));
      });
      row.addEventListener('keydown', function (ev) {
        if (ev.key === 'Enter' || ev.key === ' ') { ev.preventDefault(); openProject(row.getAttribute('data-key')); }
      });
    });
    Array.prototype.forEach.call(host.querySelectorAll('[data-more]'), function (btn) {
      btn.addEventListener('click', function (ev) {
        ev.stopPropagation();
        var key = btn.getAttribute('data-more'), hit = null;
        list.forEach(function (x) { if (x.key === key) hit = x; });
        if (hit) projectMenu(btn, hit);
      });
    });
  }

  // ---------- 工程卡的「…」菜单 ----------

  var KIND_TEXT = {
    service: '常驻服务（长期运行，响应平台调度）',
    page: '页面插件（只出界面，没有进程）',
    oneshot: '一次性任务（平台调用一次，处理完就退出）'
  };

  // showMenu 在按钮下方贴一个动作菜单：点外面或按 Esc 收起，只挂一层。
  var menuBox = null;
  function closeMenu() {
    if (!menuBox) return;
    menuBox.remove();
    menuBox = null;
    document.removeEventListener('mousedown', menuOutside, true);
    document.removeEventListener('keydown', menuEscape, true);
  }
  function menuOutside(ev) {
    if (menuBox && !menuBox.contains(ev.target)) closeMenu();
  }
  function menuEscape(ev) {
    if (ev.key === 'Escape') { ev.preventDefault(); closeMenu(); }
  }
  function showMenu(anchor, items) {
    closeMenu();
    var box = document.createElement('div');
    box.className = 'dz-menu';
    box.setAttribute('role', 'menu');
    items.forEach(function (it) {
      if (it.sep) {
        var hr = document.createElement('div');
        hr.className = 'dz-menu-sep';
        box.appendChild(hr);
        return;
      }
      var b = document.createElement('button');
      b.type = 'button';
      b.className = 'dz-menu-item' + (it.danger ? ' danger' : '');
      b.setAttribute('role', 'menuitem');
      b.textContent = it.label;
      b.addEventListener('click', function (ev) {
        ev.stopPropagation();
        closeMenu();
        it.run();
      });
      box.appendChild(b);
    });
    document.body.appendChild(box);
    // 右对齐到按钮右下角；贴边时往回收，别让菜单跑出窗口。
    var r = anchor.getBoundingClientRect();
    var w = box.offsetWidth, h = box.offsetHeight;
    var left = Math.min(r.right - w, window.innerWidth - w - 8);
    var top = r.bottom + 4;
    if (top + h > window.innerHeight - 8) top = Math.max(8, r.top - h - 4);
    box.style.left = Math.max(8, left) + 'px';
    box.style.top = top + 'px';
    menuBox = box;
    document.addEventListener('mousedown', menuOutside, true);
    document.addEventListener('keydown', menuEscape, true);
  }

  function projectMenu(anchor, p) {
    var items = [];
    // 目录已不在时，「打开」与「打开所在文件夹」都依赖目录可解析，注定失败，
    // 只保留「属性」「移除」。
    if (p.exists) {
      items.push({ label: '打开', run: function () { openProject(p.key); } });
      items.push({ label: '打开所在文件夹', run: function () { revealProject(p); } });
    }
    items.push({ label: '属性', run: function () { projectInfo(p); } });
    items.push({ sep: true });
    items.push({ label: '移除', danger: true, run: function () { removeProject(p); } });
    showMenu(anchor, items);
  }

  function revealProject(p) {
    post('/reveal', { ws: p.ws, unit: p.unit })
      .then(function () { say('已在文件管理器中打开'); })
      .catch(function (e) { say(e.message, true); });
  }

  function removeProject(p) {
    post('/workspaces/remove', { id: p.ws })
      .then(function () { return refresh(false); })
      .catch(function (e) { say(e.message, true); });
  }

  // projectInfo 用只读弹窗摊开一个工程的属性，操作按钮不再挤在卡片上。
  function projectInfo(p) {
    var rows = [
      ['名称', p.name],
      ['标识', p.unit],
      ['路径', p.path],
      ['运行方式', KIND_TEXT[p.kind] || '一次性任务'],
      ['状态', !p.exists ? '目录已不在' : (p.issues > 0 ? p.issues + ' 个问题' : '正常')],
      ['创建', fmtTime(p.createdAt) || '—'],
      ['最近打开', fmtTime(p.lastOpenedAt) || '—']
    ];
    info('工程属性', rows);
  }

  function info(title, rows) {
    var modal = $('dz-info');
    if (!modal) return;
    $('dz-info-title').textContent = title;
    $('dz-info-body').innerHTML = '<dl class="dz-kv dz-info-kv">' + rows.map(function (r) {
      return '<dt>' + esc(r[0]) + '</dt><dd>' + esc(r[1]) + '</dd>';
    }).join('') + '</dl>';
    modal.hidden = false;
    var close = function () {
      modal.hidden = true;
      $('dz-info-close').onclick = null;
      modal.onclick = null;
      document.removeEventListener('keydown', onKey);
    };
    var onKey = function (ev) {
      if (ev.key === 'Escape') { ev.preventDefault(); close(); }
    };
    $('dz-info-close').onclick = close;
    modal.onclick = function (ev) { if (ev.target === modal) close(); };
    document.addEventListener('keydown', onKey);
    $('dz-info-close').focus();
  }

  // openProject 接一个「工程」键（工作区｜单元）：打开它，并把它记成当前工程。
  function openProject(key) {
    if (!key) return Promise.resolve();
    var parts = key.split('|');
    var ws = parts[0], unit = parts[1];
    if (!ws || !unit) return Promise.resolve();
    return flushManifest().then(function () { return flushSave(); }).then(function () {
      return post('/workspaces/active', { id: ws });
    }).then(function () {
      stopRunPoll();
      S.run = null;
      renderRun(null);
      S.ws = ws; S.unit = unit; S.tabs = []; S.active = ''; showProjectPage(false);
      showStart(false);
      return refresh(true);
    }).catch(function (e) { say(e.message, true); });
  }

  // newProject 一次建完一个工程：工作区与插件单元在后台一起建，页面上只有一个工程。
  function newProject() {
    var types = (S.state && S.state.types) || [];
    var typeOpts = types.map(function (t) { return { value: t.id, label: t.label }; });
    if (!typeOpts.length) typeOpts = [{ value: 'us-plugin', label: 'US 插件' }];
    ask('新建工程', [
      { key: 'name', label: '名称', placeholder: '例如：探针示例' },
      { key: 'id', label: '标识（同时作为目录名）', placeholder: 'hello-probe' },
      { key: 'type', label: '类型', type: 'select', options: typeOpts },
      { key: 'kind', label: '形态（页面类型忽略）', type: 'select', options: [{ value: 'oneshot', label: '一次性：调用完就退出' }, { value: 'service', label: '常驻：长期运行' }] }
    ]).then(function (v) {
      if (!v) return;
      var id = v.id.trim();
      if (!id) { say('工程标识不能为空', true); return; }
      post('/projects', { name: v.name.trim() || id, id: id, type: v.type, kind: v.kind })
        .then(function (d) {
          S.ws = d.ws; S.unit = d.unit.id; S.tabs = []; S.active = ''; showProjectPage(false);
          stopRunPoll(); S.run = null; renderRun(null);
          showStart(false);
          return refresh(true);
        })
        .catch(function (e) { say(e.message, true); });
    });
  }

  // openProjectDir 打开一个已有工程：最近工程与「浏览本地文件夹」都直接列在同一个列表里。
  function openProjectDir() {
    var list = projects();
    var modal = $('dz-modal'), body = $('dz-modal-body');
    var ok = $('dz-modal-ok'), cancel = $('dz-modal-cancel');
    $('dz-modal-title').textContent = '打开工程';
    var rows = list.map(function (p) {
      return '<button type="button" class="dz-open-row" data-key="' + esc(p.key) + '">' +
        '<span class="dz-open-name">' + esc(p.name) + '</span>' +
        '<span class="dz-open-path">' + esc(p.path) + '</span>' +
        '<span class="dz-open-time">最近打开 ' + esc(fmtTime(p.lastOpenedAt) || '—') +
        ' · 创建 ' + esc(fmtTime(p.createdAt) || '—') +
        (p.exists ? '' : ' · <b class="dz-start-bad">目录已不在</b>') + '</span>' +
        '</button>';
    }).join('');
    var browse = '<button type="button" class="dz-open-row dz-open-browse" id="dz-open-browse">' +
      '<span class="dz-open-name">浏览本地文件夹</span>' +
      '<span class="dz-open-path">' + esc((S.state && S.state.root) ? S.state.root + '\\projects' : '') + '</span>' +
      '</button>';
    body.innerHTML = (list.length
      ? '<div class="dz-open-hint">最近工程</div><div class="dz-open-list">' + rows + '</div>'
      : '') + '<div class="dz-open-list">' + browse + '</div>';
    var box = modal.querySelector('.dz-modal-box');
    if (box) box.classList.add('wide');
    modal.hidden = false;
    // 弹窗只有一个去处：点哪一行就是哪一行，页脚不需要「确定」。
    ok.hidden = true;

    var close = function () {
      modal.hidden = true;
      if (box) box.classList.remove('wide');
      ok.onclick = null; cancel.onclick = null;
      ok.hidden = false;
      document.removeEventListener('keydown', onKey);
    };
    var onKey = function (ev) { if (ev.key === 'Escape') { ev.preventDefault(); close(); } };
    document.addEventListener('keydown', onKey);
    Array.prototype.forEach.call(body.querySelectorAll('[data-key]'), function (b) {
      b.addEventListener('click', function () {
        var k = b.getAttribute('data-key');
        close();
        openProject(k);
      });
    });
    $('dz-open-browse').addEventListener('click', function () { close(); browseProjectDir(); });
    cancel.onclick = function () { close(); };
  }

  // 当前打开工程在磁盘上的绝对目录；没打开工程时为空。
  function openedProjectDir() {
    var list = projects();
    for (var i = 0; i < list.length; i++) {
      if (list[i].ws === S.ws && list[i].unit === S.unit) return list[i].path;
    }
    return '';
  }

  // browseProjectDir 用平台的文件系统选择器挑工程：选 .uspp 文件或它的目录都行。
  function browseProjectDir() {
    if (!window.USPicker || !window.USPicker.open) {
      say('当前页面没有文件浏览器，无法选择工程', true);
      return;
    }
    var base = (S.state && S.state.root) ? S.state.root + '\\projects' : '';
    window.USPicker.open({
      target: 'local',
      mode: 'any',
      title: '选择插件工程（.uspp）',
      fsUrl: '/api/designer/fs',
      filters: [{ name: '插件工程（.uspp）', ext: ['uspp'] }],
      // 起点是工程仓；「主目录」按钮认已打开的工程，没开工程才回到工程仓。
      start: base,
      home: openedProjectDir() || base
    }).then(function (res) {
      if (!res || !res.paths || !res.paths.length) return;
      openPath(res.paths[0]);
    }).catch(function (e) { say(e.message || String(e), true); });
  }

  // openPath 把一个磁盘路径登记成当前工程并打开它的第一个单元。
  function openPath(path) {
    post('/workspaces/open', { path: path }).then(function (d) {
      return api('/state').then(function (st) {
        S.state = st;
        var wsv = (st.workspaces || []).filter(function (w) { return w.id === d.id; })[0];
        var u = wsv && (wsv.units || [])[0];
        if (!u) { say('这个目录里还没有插件工程', true); return refresh(false); }
        return openProject(d.id + '|' + u.id);
      });
    }).catch(function (e) { say(e.message, true); });
  }

  function closeWorkspace() {
    if (!S.ws) return;
    flushManifest().then(function () { return flushSave(); }).then(function () {
      return post('/workspaces/active', { id: '' });
    }).then(function () {
      stopRunPoll();
      S.run = null;
      renderRun(null);
      S.ws = ''; S.unit = ''; S.tabs = []; S.active = ''; showProjectPage(false);
      return refresh(false);
    }).catch(function (e) { say(e.message, true); });
  }

  // ---------- 文件树 ----------

  function buildTree(entries) {
    var rootNode = { name: '', dir: true, path: '', children: {}, order: [] };
    entries.forEach(function (e) {
      var parts = e.path.split('/');
      var cur = rootNode;
      parts.forEach(function (p, i) {
        var last = i === parts.length - 1;
        if (!cur.children[p]) {
          // 最后一段要看接口给的 dir：空目录本身也是一条记录，不能当成文件画出来。
          cur.children[p] = { name: p, dir: last ? !!e.dir : true, path: parts.slice(0, i + 1).join('/'), children: {}, order: [], entry: last ? e : null };
          cur.order.push(p);
        }
        cur = cur.children[p];
      });
    });
    var sort = function (node) {
      node.order.sort(function (a, b) {
        var na = node.children[a], nb = node.children[b];
        if (na.dir !== nb.dir) return na.dir ? -1 : 1;
        return a.localeCompare(b);
      });
      node.order.forEach(function (k) { sort(node.children[k]); });
    };
    sort(rootNode);
    return rootNode;
  }

  function renderTree() {
    var host = $('dz-tree');
    if (!S.unit) { host.innerHTML = '<div class="dz-tree-empty">打开一个工程</div>'; $('dz-tree-title').textContent = '文件'; return; }
    // 面板标题固定是「文件」：工程名已在顶栏写着，这里再写一遍就是同一句话说两次。
    $('dz-tree-title').textContent = '文件';
    $('dz-tree-title').title = S.unitView && S.unitView.label ? S.unitView.label : (S.unit || '文件');
    var tree = buildTree(S.tree);
    // innerHTML 重画会把滚动位置带回顶部：展开/收起、刷新都会走这里，
    // 人在树中间操作时界面不该自己跳走。
    var keepTop = host.scrollTop;
    // 选中的东西已经不在了（改过名、删过文件）就别继续指着它。
    if (S.selPath && S.selPath !== PROJ_TAB && !S.tree.some(function (e) { return e.path === S.selPath; }) && !dirExists(tree, S.selPath)) {
      S.selPath = '';
    }
    var out = [];
    // 工程文件排在文件树最前面：它就是这份工程的配置入口，点开才是表单。
    out.push(projRow());
    var walk = function (node, depth) {
      node.order.forEach(function (k) {
        var n = node.children[k];
        var isCol = !!S.collapsed[n.path];
        var ind = '';
        for (var i = 0; i < depth; i++) ind += '<i></i>';
        var ic = window.USIcons ? window.USIcons.html(n.name, n.dir, !isCol) : '';
        var sel = n.path === S.selPath ? ' sel' : '';
        if (n.dir) {
          out.push('<div class="dz-node dir' + sel + '" data-dir="' + esc(n.path) + '">' +
            '<span class="dz-ind">' + ind + '</span>' +
            '<span class="dz-arrow' + (isCol ? '' : ' open') + '"><svg viewBox="0 0 16 16"><path d="M6 3.5l4.6 4.5L6 12.5"/></svg></span>' +
            '<span class="us-ic">' + ic + '</span><span class="nm">' + esc(n.name) + '</span></div>');
          if (!isCol) walk(n, depth + 1);
        } else {
          var locked = n.path === 'plugin.json';
          out.push('<div class="dz-node' + sel + (n.path === S.active ? ' active' : '') + '" data-file="' + esc(n.path) + '">' +
            '<span class="dz-ind">' + ind + '</span><span class="dz-arrow"></span>' +
            '<span class="us-ic">' + ic + '</span><span class="nm">' + esc(n.name) + '</span>' +
            (locked ? '' : '<button class="x" data-rm="' + esc(n.path) + '" title="删除文件">×</button>') +
            '</div>');
        }
      });
    };
    walk(tree, 0);
    host.innerHTML = out.join('') || '<div class="dz-tree-empty">空目录</div>';
    host.scrollTop = keepTop;
    paintSelPath();
    // 目录：单击只选中，双击才是展开/收纳；三角本身单击即可展开（和编辑器一致）。
    host.querySelectorAll('[data-dir]').forEach(function (el) {
      el.addEventListener('click', function (ev) {
        var p = el.dataset.dir;
        if (ev.target.closest('.dz-arrow')) { toggleDirNode(p); return; }
        selectPath(p);
      });
      el.addEventListener('dblclick', function () { toggleDirNode(el.dataset.dir); });
    });
    // 文件：单击只选中，双击打开到编辑器。
    host.querySelectorAll('[data-file]').forEach(function (el) {
      el.addEventListener('click', function (ev) {
        if (ev.target.closest('[data-rm]')) return;
        selectPath(el.dataset.file);
      });
      el.addEventListener('dblclick', function (ev) {
        if (ev.target.closest('[data-rm]')) return;
        openFile(el.dataset.file);
      });
    });
    host.querySelectorAll('[data-rm]').forEach(function (btn) {
      btn.addEventListener('click', function (ev) {
        ev.stopPropagation();
        removeFile(btn.dataset.rm);
      });
    });
  }

  // projRow 画文件树顶上那一行工程文件（<工程目录名>.uspp）。
  function projFileName() {
    var list = (S.state && S.state.workspaces) || [];
    var ws = list.filter(function (w) { return w.id === S.ws; })[0];
    var path = (ws && ws.path) || '';
    var base = path.split(/[\\/]/).filter(Boolean).pop() || 'project';
    return base + '.uspp';
  }

  function projRow() {
    var nm = projFileName();
    var sel = S.selPath === PROJ_TAB ? ' sel' : '';
    var ic = window.USIcons ? window.USIcons.html(nm, false, false) : '';
    return '<div class="dz-node dz-proj' + sel + '" data-file="' + esc(PROJ_TAB) + '">' +
      '<span class="dz-ind"></span><span class="dz-arrow"></span>' +
      '<span class="us-ic">' + ic + '</span><span class="nm">' + esc(nm) + '</span></div>';
  }

  // renderTree 之外的小工具：展开/收纳、判断某个目录还在不在、画选中路径。

  function toggleDirNode(p) {
    if (S.collapsed[p]) delete S.collapsed[p];
    else {
      S.collapsed[p] = true;
      // 收起时把焦点落到目录自己身上，别让底栏指着一个已经看不见的子项。
      if (S.selPath.indexOf(p + '/') === 0) S.selPath = p;
    }
    renderTree();
  }

  function dirExists(tree, path) {
    var parts = String(path || '').split('/');
    var cur = tree;
    for (var i = 0; i < parts.length; i++) {
      var next = cur.children[parts[i]];
      if (!next) return false;
      cur = next;
    }
    return !!cur.dir;
  }

  // selectPath 只改高亮，不动树结构：单击后如果整棵树重画，双击就落在新节点上，永远等不到 dblclick。
  function selectPath(p) {
    S.selPath = p || '';
    var host = $('dz-tree');
    Array.prototype.forEach.call(host.querySelectorAll('.dz-node'), function (el) {
      var self = el.dataset.dir || el.dataset.file || '';
      el.classList.toggle('sel', self === S.selPath && S.selPath !== '');
    });
    paintSelPath();
  }

  // 文件面板底栏写的就是"当前焦点"：单击选中谁就写谁，没选中写未选择。
  function paintSelPath() {
    var el = $('dz-tree-path');
    if (!el) return;
    var text = S.selPath === PROJ_TAB ? projFileName() : (S.selPath || '未选择');
    el.textContent = text;
    el.title = text === '未选择' ? '' : text;
  }

  async function reloadTree() {
    if (!S.unit) return;
    var d = await api(unitUrl('/tree'));
    S.tree = sourceEntries(d.entries);
    renderTree();
  }

  // sourceEntries 只列源码：构建产物不进树；工程文件由树顶那一行代表，不重复。
  function sourceEntries(list) {
    return (list || []).filter(function (e) {
      var p = e.path || e.name || '';
      return !/\.(exe|zip)$/i.test(p) && !/\.uspp$/i.test(p);
    });
  }

  // ---------- 标签与编辑器 ----------

  function renderTabs() {
    var host = $('dz-tabs');
    if (!S.tabs.length) {
      host.innerHTML = '<div class="dz-tab active" style="cursor:default">（无打开文件）</div>';
      return;
    }
    host.innerHTML = S.tabs.map(function (t) {
      var name = t.kind === 'project' ? projFileName() : t.path.split('/').pop();
      return '<div class="dz-tab' + (t.path === S.active ? ' active' : '') + (t.dirty ? ' dirty' : '') + '" data-tab="' + esc(t.path) + '">' +
        '<span class="dot2"></span><span>' + esc(name) + '</span>' +
        '<button class="x" data-close="' + esc(t.path) + '" title="关闭">✕</button></div>';
    }).join('');
    host.querySelectorAll('[data-tab]').forEach(function (el) {
      el.addEventListener('click', function (ev) {
        if (ev.target.closest('[data-close]')) return;
        activate(el.dataset.tab);
      });
    });
    host.querySelectorAll('[data-close]').forEach(function (btn) {
      btn.addEventListener('click', function (ev) {
        ev.stopPropagation();
        closeTab(btn.dataset.close);
      });
    });
  }

  function openFile(path) {
    // .uspp 是工程文件，不是拿来当文本看的：点它打开这份工程的配置页。
    if (path === PROJ_TAB || /\.uspp$/i.test(path)) return openProjectPage();
    var found = S.tabs.filter(function (t) { return t.path === path; })[0];
    // 打开也算选中：文件树里高亮跟着走，底栏路径与打开的文件一致。
    S.selPath = path;
    selectPath(path);
    if (found) { activate(path); return Promise.resolve(); }
    return api(unitUrl('/file') + '&path=' + enc(path)).then(function (d) {
      S.tabs.push({ path: path, content: d.content, lang: d.language, editable: d.editable, dirty: false, mtime: d.mtime || '' });
      activate(path);
      renderTree();
    }).catch(function (e) { say(e.message, true); });
  }

  // openProjectPage 打开工程配置页：一个工程只有一页，已经开着就切过去。
  function openProjectPage() {
    S.selPath = PROJ_TAB;
    selectPath(PROJ_TAB);
    var t = projectTab();
    if (t) { activate(PROJ_TAB); return Promise.resolve(); }
    S.tabs.push({ path: PROJ_TAB, kind: 'project', content: '', lang: 'uspp', editable: false, dirty: false, mtime: '' });
    activate(PROJ_TAB);
    renderTree();
    return Promise.resolve();
  }

  // showProjectPage 在「工程配置页」与「代码编辑器」之间换：两者占同一块地方。
  function showProjectPage(on) {
    var pg = $('dz-pg'), code = $('dz-code');
    if (pg) pg.hidden = !on;
    if (code) code.hidden = !!on;
  }

  function activate(path) {
    S.active = path;
    var t = activeTab();
    if (!t) { renderTabs(); return; }
    var isProj = t.kind === 'project';
    showProjectPage(isProj);
    if (isProj) {
      $('dz-lang').textContent = 'uspp';
      renderTabs();
      renderTree();
      showPanel('manifest');
      if (!S.manifest) loadManifest();
      else { renderManifest(); renderProbeOps(); }
      updatePos();
      return;
    }
    setEditor(t.content);
    $('dz-lang').textContent = langLabel(t.lang);
    var locked = t.editable === false;
    $('dz-ta').readOnly = locked;
    renderTabs();
    renderTree();
    updatePos();
    scheduleDiagnose(0);
    closeCompletion();
    if (!locked) $('dz-ta').focus();
  }

  function setEditor(text) {
    var ta = $('dz-ta');
    ta.value = text || '';
    // 换文件从第一行看起：光标回到 0，滚动也回到 0。
    // 只清滚动不清光标没用——浏览器会把光标位置滚进视野，等于又跳到底部。
    try { ta.setSelectionRange(0, 0); } catch (e) { /* 只读时不支持，忽略 */ }
    ta.scrollTop = 0; ta.scrollLeft = 0;
    $('dz-gutter').scrollTop = 0;
    renderHighlight();
    renderGutter();
    updatePos();
  }

  function closeTab(path) {
    var t = S.tabs.filter(function (x) { return x.path === path; })[0];
    if (t && t.dirty && !window.confirm('“' + path + '”还有未保存的修改，确定关闭？')) return;
    S.tabs = S.tabs.filter(function (x) { return x.path !== path; });
    if (S.active === path) {
      S.active = S.tabs.length ? S.tabs[S.tabs.length - 1].path : '';
      if (S.active) activate(S.active);
      else {
        setEditor(''); $('dz-lang').textContent = '-'; $('dz-ta').readOnly = false;
        if ($('dz-pg')) $('dz-pg').hidden = true;
        if ($('dz-code')) $('dz-code').hidden = false;
      }
    }
    renderTabs();
  }

  function updateTabContent() {
    var t = activeTab();
    if (!t) return;
    var ta = $('dz-ta');
    if (t.content === ta.value) return;
    t.content = ta.value;
    if (!t.dirty) { t.dirty = true; renderTabs(); }
  }

  // 设计区没有保存按钮：停手 700ms 就自动写盘（IDEA 式）。Ctrl+S 只是立刻写一次。
  function scheduleSave() {
    clearTimeout(S.saveTimer);
    S.saveTimer = setTimeout(function () { S.saveTimer = null; saveActive(false, true); }, 700);
  }

  function flushSave() {
    if (!S.saveTimer) return saveActive(false, true);
    clearTimeout(S.saveTimer);
    S.saveTimer = null;
    return saveActive(false, true);
  }

  function saveActive(force, quiet) {
    var t = activeTab();
    if (!t || t.kind === 'project') return Promise.resolve();
    if (t.editable === false) {
      // 自动保存/关闭工程也会走到这里，别把这条提示当成“出错”弹给用户；
      // 只有用户主动保存只读文件时才提示。
      if (!quiet) say('这是只读文件；插件业务写在 plugin.go', false);
      return Promise.resolve();
    }
    if (!t.dirty) return Promise.resolve();
    var path = t.path, content = t.content;
    return api('/file', { method: 'PUT', body: JSON.stringify({ ws: S.ws, unit: S.unit, path: path, content: content, base_mtime: force ? '' : (t.mtime || '') }) })
      .then(function (d) {
        if (d && d.mtime) t.mtime = d.mtime;
        if (t.content === content) t.dirty = false;
        renderTabs();
        if (!quiet) say('已保存 ' + path);
        scheduleDiagnose(0);
        if (path === 'plugin.json') loadManifest().then(renderManifest);
      })
      .catch(function (e) {
        if (e.code === 'conflict' && !force) {
          var disk = (e.payload && e.payload.content) || '';
          var mtime = (e.payload && e.payload.mtime) || '';
          return askExternal(path, disk).then(function (choice) {
            if (choice === 'disk') {
              t.content = disk; t.mtime = mtime; t.dirty = false;
              if (S.active === path) activate(path);
              renderTabs();
              say('已从磁盘重新加载 ' + path);
              return;
            }
            if (choice === 'memory') return saveActive(true);
          });
        }
        say(e.message, true);
      });
  }

  // askExternal 外部程序改过磁盘时问一句：重新加载磁盘那份，还是保留内存里的。
  function askExternal(path, disk) {
    return new Promise(function (resolve) {
      var modal = $('dz-modal'), ok = $('dz-modal-ok'), cancel = $('dz-modal-cancel');
      $('dz-modal-title').textContent = '文件在磁盘上被改过';
      var preview = String(disk || '').slice(0, 600);
      $('dz-modal-body').innerHTML =
        '<div class="dz-conflict"><b>' + esc(path) + '</b> 已被其它程序修改。要哪一份？</div>' +
        '<div class="dz-conflict-tip">重新加载会丢掉内存里的改动；保留内存内容会在保存时覆盖磁盘。</div>' +
        '<pre class="dz-conflict-pre">' + esc(preview) + (String(disk || '').length > 600 ? '\n…' : '') + '</pre>';
      modal.hidden = false;
      var onKey = function (ev) {
        if (ev.key === 'Escape') { ev.preventDefault(); done(null); }
      };
      var done = function (choice) {
        modal.hidden = true;
        ok.textContent = '确定'; cancel.textContent = '取消';
        ok.onclick = null; cancel.onclick = null;
        document.removeEventListener('keydown', onKey);
        resolve(choice);
      };
      ok.textContent = '从磁盘重新加载';
      cancel.textContent = '保留内存内容';
      ok.onclick = function () { done('disk'); };
      cancel.onclick = function () { done('memory'); };
      document.addEventListener('keydown', onKey);
    });
  }

  // checkDisk 切回窗口时看一眼：当前文件在磁盘上是否被别人改过。
  var checkingDisk = false;
  function checkDisk() {
    var t = activeTab();
    if (!t || t.editable === false || checkingDisk) return;
    var path = t.path, ws = S.ws, unit = S.unit;
    checkingDisk = true;
    api(unitUrl('/file') + '&path=' + enc(path)).then(function (d) {
      checkingDisk = false;
      var cur = activeTab();
      if (!cur || cur.path !== path || S.ws !== ws || S.unit !== unit) return;
      if (!d.mtime) return;
      if (!cur.mtime) { cur.mtime = d.mtime; return; }
      if (d.mtime === cur.mtime) return;
      askExternal(path, d.content).then(function (choice) {
        if (choice === 'disk') {
          cur.content = d.content; cur.mtime = d.mtime; cur.dirty = false;
          if (S.active === cur.path) activate(cur.path);
          renderTabs();
          say('已从磁盘重新加载 ' + path);
        } else if (choice === 'memory') {
          saveActive(true);
        }
      });
    }).catch(function () { checkingDisk = false; });
  }

  function updatePos() {
    var ta = $('dz-ta');
    var upto = ta.value.slice(0, ta.selectionStart);
    var lines = upto.split('\n');
    $('dz-pos').textContent = lines.length + ':' + (lines[lines.length - 1].length + 1);
  }

  // ---------- 语法高亮 ----------

  var KW = /^(package|import|func|var|const|type|struct|interface|map|chan|return|if|else|for|range|switch|case|default|go|defer|select|break|continue|fallthrough|nil|true|false|string|int|int8|int16|int32|int64|uint|uint8|uint16|uint32|uint64|float32|float64|bool|byte|rune|error|any)$/;

  function highlightGo(src) {
    var out = '';
    var i = 0, n = src.length;
    while (i < n) {
      var c = src[i];
      var two = src.substr(i, 2);
      if (two === '//') {
        var e = src.indexOf('\n', i);
        if (e < 0) e = n;
        out += '<span class="c">' + esc(src.slice(i, e)) + '</span>';
        i = e;
        continue;
      }
      if (two === '/*') {
        var e2 = src.indexOf('*/', i + 2);
        e2 = e2 < 0 ? n : e2 + 2;
        out += '<span class="c">' + esc(src.slice(i, e2)) + '</span>';
        i = e2;
        continue;
      }
      if (c === '"' || c === '`' || c === "'") {
        var q = c, j = i + 1;
        while (j < n) {
          if (q !== '`' && src[j] === '\\') { j += 2; continue; }
          if (src[j] === q) { j++; break; }
          if (q !== '`' && src[j] === '\n') break;
          j++;
        }
        out += '<span class="s">' + esc(src.slice(i, j)) + '</span>';
        i = j;
        continue;
      }
      if (/[A-Za-z_]/.test(c)) {
        var k = i + 1;
        while (k < n && /[A-Za-z0-9_]/.test(src[k])) k++;
        var w = src.slice(i, k);
        if (KW.test(w)) out += '<span class="k">' + esc(w) + '</span>';
        else if (/^[A-Z]/.test(w)) out += '<span class="t">' + esc(w) + '</span>';
        else out += esc(w);
        i = k;
        continue;
      }
      if (/[0-9]/.test(c)) {
        var m = i + 1;
        while (m < n && /[0-9a-fA-FxX._]/.test(src[m])) m++;
        out += '<span class="n">' + esc(src.slice(i, m)) + '</span>';
        i = m;
        continue;
      }
      out += esc(c);
      i++;
    }
    return out;
  }

  function highlightJSON(src) {
    var out = '';
    var i = 0, n = src.length;
    while (i < n) {
      var c = src[i];
      if (c === '"') {
        var j = i + 1;
        while (j < n) {
          if (src[j] === '\\') { j += 2; continue; }
          if (src[j] === '"') { j++; break; }
          j++;
        }
        var rest = src.slice(j);
        var isKey = /^\s*:/.test(rest);
        out += '<span class="' + (isKey ? 'key' : 's') + '">' + esc(src.slice(i, j)) + '</span>';
        i = j;
        continue;
      }
      if (/[0-9-]/.test(c) && /[0-9-]/.test(src[i + 1] || ' ')) {
        var m = i + 1;
        while (m < n && /[0-9.eE+-]/.test(src[m])) m++;
        out += '<span class="n">' + esc(src.slice(i, m)) + '</span>';
        i = m;
        continue;
      }
      var w = /^(true|false|null)/.exec(src.slice(i, i + 5));
      if (w && !/[A-Za-z0-9_]/.test(src[i - 1] || '')) {
        out += '<span class="k">' + w[0] + '</span>';
        i += w[0].length;
        continue;
      }
      out += esc(c);
      i++;
    }
    return out;
  }

  function highlightHTML(src) {
    var out = '';
    var re = /(<!--[\s\S]*?-->)|(<\/?[A-Za-z][^\s>]*)|("[^"]*")/g;
    var last = 0, m;
    while ((m = re.exec(src))) {
      out += esc(src.slice(last, m.index));
      if (m[1]) out += '<span class="c">' + esc(m[1]) + '</span>';
      else if (m[2]) out += '<span class="tag">' + esc(m[2]) + '</span>';
      else out += '<span class="s">' + esc(m[3]) + '</span>';
      last = re.lastIndex;
    }
    out += esc(src.slice(last));
    return out;
  }

  function renderHighlight() {
    var ta = $('dz-ta');
    var t = activeTab();
    var lang = t ? t.lang : 'text';
    var src = ta.value;
    var html = lang === 'go' ? highlightGo(src) : (lang === 'json' ? highlightJSON(src) : (lang === 'html' ? highlightHTML(src) : esc(src)));
    var hl = $('dz-hl');
    // 高亮层和输入层用同一套 padding 与行高，直接对齐同一份滚动量即可：
    // 位移加在外层会连可视区一起挪走，等于把代码推出屏幕。
    hl.innerHTML = html + '\n';
    syncScroll();
  }

  function renderGutter() {
    var ta = $('dz-ta');
    var lines = ta.value.split('\n').length;
    var marks = {};
    (S.issues || []).forEach(function (it) {
      if (!it || it.source !== 'code') return;
      var t = activeTab();
      if (!t || it.path !== t.path) return;
      var cur = marks[it.line];
      if (it.level === 'error' || (it.level === 'warn' && cur !== 'err')) marks[it.line] = 'err';
      else if (!cur) marks[it.line] = 'warn';
    });
    var out = [];
    var t = activeTab();
    var mine = (t && S.bps[t.path]) || [];
    var cur = (S.dbg && S.dbg.status === 'stopped' && S.dbg.frames && S.dbg.frames[0] && t && S.dbg.frames[0].path === t.path)
      ? S.dbg.frames[0].line : 0;
    for (var i = 1; i <= lines; i++) {
      var cls = marks[i] || '';
      if (mine.indexOf(i) >= 0) cls += ' bp';
      if (i === cur) cls += ' cur';
      out.push('<span class="ln ' + cls.trim() + '" data-line="' + i + '">' + i + '</span>');
    }
    var g = $('dz-gutter');
    g.innerHTML = out.join('');
    g.scrollTop = ta.scrollTop;
  }

  // ---------- 诊断 ----------

  var diagTimer = 0;
  function scheduleDiagnose(delay) {
    clearTimeout(diagTimer);
    diagTimer = setTimeout(runDiagnose, delay == null ? 600 : delay);
  }

  function runDiagnose() {
    var t = activeTab();
    if (!t || t.lang !== 'go') {
      S.issues = (S.manifest && S.manifest.issues) || [];
      renderIssues();
      renderGutter();
      return;
    }
    api('/diagnose', {
      method: 'POST',
      body: JSON.stringify({ ws: S.ws, unit: S.unit, path: t.path, content: t.content })
    }).then(function (d) {
      var manifestIssues = (S.manifest && S.manifest.issues) || [];
      S.issues = (d.issues || []).concat(manifestIssues);
      renderIssues();
      renderGutter();
    }).catch(function () { /* 诊断失败不打断编辑 */ });
  }

  function renderIssues() {
    var all = S.issues || [];
    var errs = all.filter(function (i) { return i.level === 'error'; }).length;
    var warns = all.filter(function (i) { return i.level === 'warn'; }).length;
    var infos = all.filter(function (i) { return i.level === 'info'; }).length;
    var btn = $('dz-issue-btn');
    // 「问题」只算错误与警告：提示（比如“还没构建”）不该让新工程一打开就红着。
    $('dz-issue-count').textContent = errs + warns;
    btn.classList.toggle('has', errs + warns > 0);
    btn.title = errs + ' 错误 · ' + warns + ' 警告' + (infos ? ' · ' + infos + ' 提示' : '');

    var host = $('dz-problems');
    if (!all.length) {
      host.innerHTML = '<div class="dz-empty">没有问题</div>';
      return;
    }
    var order = { error: 0, warn: 1, info: 2 };
    all = all.slice().sort(function (a, b) {
      var oa = order[a.level] == null ? 3 : order[a.level];
      var ob = order[b.level] == null ? 3 : order[b.level];
      if (oa !== ob) return oa - ob;
      if (a.path !== b.path) return (a.path || '').localeCompare(b.path || '');
      return (a.line || 0) - (b.line || 0);
    });
    host.innerHTML = all.map(function (it, idx) {
      var lv = it.level === 'error' ? '错误' : (it.level === 'warn' ? '警告' : '提示');
      return '<div class="dz-problem ' + esc(it.level) + '" data-i="' + idx + '">' +
        '<span class="lv">' + lv + '</span><div style="min-width:0;flex:1">' +
        '<div class="msg" data-raw>' + esc(it.message) + '</div>' +
        (it.hint ? '<div class="hint" data-raw>' + esc(it.hint) + '</div>' : '') +
        '</div><span class="loc">' + esc((it.path || '') + (it.line ? ':' + it.line : '')) + '</span></div>';
    }).join('');
    host.querySelectorAll('[data-i]').forEach(function (el) {
      el.addEventListener('click', function () {
        var it = all[Number(el.dataset.i)];
        if (!it) return;
        if (it.source === 'manifest' || it.path === 'plugin.json') {
          showPanel('manifest');
          return;
        }
        jumpTo(it.path, it.line, it.col);
      });
    });
  }

  function jumpTo(path, line, col) {
    var open = function () {
      var t = activeTab();
      if (!t || t.path !== path) return Promise.resolve();
      var ta = $('dz-ta');
      var lines = ta.value.split('\n');
      var off = 0;
      for (var i = 0; i < Math.min(line - 1, lines.length); i++) off += lines[i].length + 1;
      off += Math.max(0, (col || 1) - 1);
      ta.focus();
      ta.setSelectionRange(off, off);
      var ratio = (line - 1) / Math.max(1, lines.length);
      ta.scrollTop = Math.max(0, ratio * ta.scrollHeight - ta.clientHeight / 2);
      syncScroll();
      updatePos();
    };
    if (activeTab() && activeTab().path === path) return open();
    return openFile(path).then(open);
  }

  // ---------- 补全 ----------

  function caretCoords(ta, pos) {
    var mirror = document.createElement('div');
    var cs = window.getComputedStyle(ta);
    ['fontFamily', 'fontSize', 'fontWeight', 'lineHeight', 'letterSpacing', 'paddingTop',
      'paddingRight', 'paddingBottom', 'paddingLeft', 'borderTopWidth', 'borderRightWidth',
      'borderBottomWidth', 'borderLeftWidth', 'whiteSpace', 'tabSize', 'wordBreak'].forEach(function (k) {
      mirror.style[k] = cs[k];
    });
    var box = ta.getBoundingClientRect();
    // mirror 必须落在 textarea 的同一位置：只算文本宽度而忽略元素位置，
    // 浮层会飘到页面左上角去。
    mirror.style.position = 'fixed';
    mirror.style.visibility = 'hidden';
    mirror.style.left = box.left + 'px';
    mirror.style.top = box.top + 'px';
    mirror.style.width = ta.clientWidth + 'px';
    mirror.style.whiteSpace = 'pre';
    mirror.style.overflow = 'hidden';
    mirror.textContent = ta.value.slice(0, pos);
    var span = document.createElement('span');
    span.textContent = '\u200b';
    mirror.appendChild(span);
    document.body.appendChild(mirror);
    var rect = span.getBoundingClientRect();
    var lineH = parseFloat(cs.lineHeight || 16) || 16;
    var left = rect.left - ta.scrollLeft;
    var top = rect.top - ta.scrollTop + lineH;
    document.body.removeChild(mirror);
    left = Math.max(8, Math.min(left, window.innerWidth - 300));
    top = Math.min(top, window.innerHeight - 220);
    return { left: left, top: Math.max(8, top) };
  }

  var compTimer = 0;
  function scheduleCompletion(force) {
    clearTimeout(compTimer);
    compTimer = setTimeout(function () { openCompletion(force); }, force ? 0 : 110);
  }

  function openCompletion(force) {
    var t = activeTab();
    if (!t || t.lang !== 'go') return;
    var ta = $('dz-ta');
    var offset = ta.selectionStart;
    if (offset !== ta.selectionEnd) return;
    api('/complete', {
      method: 'POST',
      body: JSON.stringify({ ws: S.ws, unit: S.unit, path: t.path, content: ta.value, offset: offset })
    }).then(function (res) {
      if (!res || !res.items || !res.items.length) { closeCompletion(); return; }
      S.completion = { items: res.items, index: 0, ctx: res.context || '' };
      renderPopup(res.context, ta, offset);
    }).catch(function () { closeCompletion(); });
  }

  function renderPopup(ctx, ta, offset) {
    var pop = $('dz-pop');
    var c = S.completion;
    if (!c) return;
    var items = c.items.slice(0, 200);
    var html = '<div class="dz-pop-head"><span>' + esc(ctx || '补全') + '</span><span style="margin-left:auto">' + items.length + ' 项</span></div>';
    html += items.map(function (it, i) {
      var ic = { field: 'F', method: 'M', func: 'f', type: 'T', const: 'C', var: 'v', keyword: 'k', snippet: '§' }[it.kind] || '·';
      return '<div class="dz-pop-item' + (i === c.index ? ' sel' : '') + '" data-i="' + i + '">' +
        '<span class="ic">' + ic + '</span><span class="lb">' + esc(it.label) + '</span>' +
        '<span class="dt">' + esc(it.detail || '') + '</span></div>';
    }).join('');
    var cur = items[c.index];
    html += '<div class="dz-pop-doc">' + esc(cur ? (cur.doc || cur.detail || cur.label) : '') + '</div>';
    pop.innerHTML = html;
    pop.hidden = false;
    var pos = caretCoords(ta, offset);
    var h = pop.offsetHeight;
    var top = pos.top;
    // 下方放不下就翻到光标上方，别让浮层被视口截掉一半。
    if (top + h > window.innerHeight - 8) top = Math.max(8, pos.top - h - 24);
    pop.style.left = Math.round(pos.left) + 'px';
    pop.style.top = Math.round(top) + 'px';
    pop.querySelectorAll('[data-i]').forEach(function (el) {
      el.addEventListener('mousedown', function (ev) {
        ev.preventDefault();
        c.index = Number(el.dataset.i);
        commitCompletion();
      });
      el.addEventListener('mouseenter', function () {
        c.index = Number(el.dataset.i);
        pop.querySelectorAll('.dz-pop-item').forEach(function (x, i) { x.classList.toggle('sel', i === c.index); });
      });
    });
  }

  function moveCompletion(delta) {
    var c = S.completion;
    if (!c) return;
    c.index = (c.index + delta + c.items.length) % c.items.length;
    var pop = $('dz-pop');
    var items = pop.querySelectorAll('.dz-pop-item');
    items.forEach(function (x, i) { x.classList.toggle('sel', i === c.index); });
    var sel = items[c.index];
    if (sel) sel.scrollIntoView({ block: 'nearest' });
    var doc = pop.querySelector('.dz-pop-doc');
    var it = c.items[c.index];
    if (doc && it) doc.textContent = it.doc || it.detail || it.label;
  }

  // wordStartAt 从光标往前吃掉一个标识符，返回它的起点。
  // 补全候选可能是几十毫秒前按当时的正文算出来的，那时光标还在更靠前的位置；
  // 直接用它带来的偏移替换，会把用户在这期间敲进去的字一起删掉。所以提交时
  // 一律以当前光标为准重算替换范围。
  function wordStartAt(v, pos) {
    var i = pos;
    while (i > 0) {
      var ch = v.charAt(i - 1);
      if (!/[0-9A-Za-z_\u00a0-\uffff]/.test(ch)) break;
      i--;
    }
    return i;
  }

  function commitCompletion() {
    var c = S.completion;
    if (!c) return;
    var it = c.items[c.index];
    if (!it) { closeCompletion(); return; }
    // 字段名以服务端的 json 为准；早期写成了 Insert，取到 undefined 时
    // 会把整个词替换成字符串 "undefined"。
    var ins = typeof it.insert === 'string' ? it.insert : String(it.label || '');
    var ta = $('dz-ta');
    if (ta.selectionStart !== ta.selectionEnd) { closeCompletion(); return; }
    var caret = ta.selectionStart;
    var start = wordStartAt(ta.value, caret);
    var before = ta.value.slice(0, start), after = ta.value.slice(caret);
    ta.value = before + ins + after;
    var next = before.length + ins.length;
    ta.setSelectionRange(next, next);
    closeCompletion();
    updateTabContent();
    renderHighlight();
    renderGutter();
    updatePos();
    ta.focus();
    scheduleDiagnose(700);
    if (ins.indexOf('\n') < 0) scheduleCompletion(false);
  }

  function closeCompletion() {
    S.completion = null;
    var pop = $('dz-pop');
    if (pop) pop.hidden = true;
  }

  // ---------- 编辑器事件 ----------

  function syncScroll() {
    var ta = $('dz-ta');
    // 高亮层自己就是个定高溢出盒：把和输入框一模一样的滚动量交给浏览器，
    // 行高、padding 都不用我再算一遍，也就不会出现"差半行"。
    var hl = $('dz-hl');
    hl.scrollTop = ta.scrollTop;
    hl.scrollLeft = ta.scrollLeft;
    $('dz-gutter').scrollTop = ta.scrollTop;
  }

  function bindEditor() {
    var ta = $('dz-ta');

    ta.addEventListener('input', function () {
      updateTabContent();
      renderHighlight();
      renderGutter();
      updatePos();
      var t = activeTab();
      if (t && t.lang === 'go') {
        var pos = ta.selectionStart;
        var ch = ta.value[pos - 1];
        if (ch === '.' || ch === ' ') scheduleCompletion(false);
        else if (/[A-Za-z_]/.test(ch || '')) scheduleCompletion(false);
        else closeCompletion();
      }
      scheduleDiagnose(700);
      scheduleSave();
    });

    ta.addEventListener('scroll', syncScroll);

    ta.addEventListener('click', function () { updatePos(); closeCompletion(); });
    ta.addEventListener('keyup', function (ev) {
      updatePos();
      if (['ArrowLeft', 'ArrowRight', 'Home', 'End'].indexOf(ev.key) >= 0) closeCompletion();
    });

    ta.addEventListener('keydown', function (ev) {
      var c = S.completion;
      if (c && !$('dz-pop').hidden) {
        if (ev.key === 'ArrowDown') { ev.preventDefault(); moveCompletion(1); return; }
        if (ev.key === 'ArrowUp') { ev.preventDefault(); moveCompletion(-1); return; }
        if (ev.key === 'Enter' || ev.key === 'Tab') { ev.preventDefault(); commitCompletion(); return; }
        if (ev.key === 'Escape') { ev.preventDefault(); closeCompletion(); return; }
      }
      if (ev.key === 'Escape') { closeCompletion(); return; }

      if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === 's') {
        ev.preventDefault();
        clearTimeout(S.saveTimer); S.saveTimer = null;
        saveActive(false);
        return;
      }
      if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === 'r') {
        ev.preventDefault();
        doRun(false);
        return;
      }
      if ((ev.ctrlKey || ev.metaKey) && ev.key === 'Enter') {
        ev.preventDefault();
        doBuild();
        showPanel('build');
        return;
      }
      if ((ev.ctrlKey || ev.metaKey) && ev.key === ' ') {
        ev.preventDefault();
        scheduleCompletion(true);
        return;
      }
      if (ev.key === 'Tab') {
        ev.preventDefault();
        var s = ta.selectionStart, e = ta.selectionEnd;
        var val = ta.value;
        if (s !== e && val.slice(s, e).indexOf('\n') >= 0) {
          var before = val.slice(0, s), sel = val.slice(s, e), after = val.slice(e);
          var lines = sel.split('\n').map(function (l) { return ev.shiftKey ? l.replace(/^ {1,2}/, '') : '  ' + l; });
          ta.value = before + lines.join('\n') + after;
          ta.setSelectionRange(s, s + lines.join('\n').length);
        } else {
          ta.value = val.slice(0, s) + '  ' + val.slice(e);
          ta.setSelectionRange(s + 2, s + 2);
        }
        updateTabContent(); renderHighlight(); renderGutter(); updatePos();
        return;
      }
      if (ev.key === 'Enter') {
        var pos = ta.selectionStart;
        var lineStart = ta.value.lastIndexOf('\n', pos - 1) + 1;
        var line = ta.value.slice(lineStart, pos);
        var indent = (/^\s*/.exec(line) || [''])[0];
        if (/[{(\[]\s*$/.test(line)) indent += '  ';
        if (indent) {
          ev.preventDefault();
          ta.value = ta.value.slice(0, pos) + '\n' + indent + ta.value.slice(ta.selectionEnd);
          ta.setSelectionRange(pos + 1 + indent.length, pos + 1 + indent.length);
          updateTabContent(); renderHighlight(); renderGutter(); updatePos();
        }
      }
    });
  }

  // ---------- 清单 ----------

  function defaultManifest() {
    var label = S.unitView ? (S.unitView.label || S.unit) : S.unit;
    return {
      id: S.unit, name: label, version: '0.1.0', kind: 'oneshot', container: 'hub',
      ui: { mode: 'declarative' }, protocol: 1, capabilities: [], config: []
    };
  }

  function loadManifest() {
    if (!S.unit) return Promise.resolve();
    return api(unitUrl('/manifest')).then(function (d) {
      applyManifest(d);
    }).catch(function (e) { say(e.message, true); });
  }

  // applyManifest 把服务端读到的清单铺到面板上：首次载入、外部改动重读都走这里。
  function applyManifest(d) {
    S.manifest = d;
    S.manifestStamp = d.stamp || 0;
    S.draftDirty = false;
    S.draft = JSON.parse(JSON.stringify(d.manifest || defaultManifest()));
    normalizeDraft();
    renderManifest();
    renderProbeOps();
    // 问题列表要跟着清单刷新：构建成功后 entry 已存在，旧的“还没构建”必须消失。
    S.issues = d.issues || [];
    renderIssues();
    renderGutter();
  }

  function normalizeDraft() {
    var d = S.draft;
    if (!d.ui) d.ui = { mode: 'declarative' };
    if (!Array.isArray(d.capabilities)) d.capabilities = [];
    // calls 是「允许调哪些插件」，缺省空数组：不写就调不到别家。
    if (!Array.isArray(d.calls)) d.calls = [];
    if (!Array.isArray(d.config)) d.config = [];
    if (!d.kind) d.kind = 'oneshot';
    if (d.kind === 'service') {
      if (!d.service) d.service = { ports: [{ name: 'http', label: 'HTTP 端口' }], mounts: [] };
      if (!Array.isArray(d.service.ports)) d.service.ports = [];
      if (!Array.isArray(d.service.mounts)) d.service.mounts = [];
    }
  }

  function setPath(obj, path, val) {
    var parts = path.split('.');
    var cur = obj;
    for (var i = 0; i < parts.length - 1; i++) {
      if (typeof cur[parts[i]] !== 'object' || cur[parts[i]] === null) cur[parts[i]] = {};
      cur = cur[parts[i]];
    }
    cur[parts[parts.length - 1]] = val;
  }

  function getPath(obj, path) {
    return path.split('.').reduce(function (o, k) { return o == null ? undefined : o[k]; }, obj);
  }

  function fInput(label, path, opts) {
    opts = opts || {};
    var v = getPath(S.draft, path);
    if (v === undefined || v === null) v = '';
    var html = '<div class="dz-field"><label>' + esc(label) + '</label>';
    if (opts.options) {
      html += '<select data-path="' + esc(path) + '">' + opts.options.map(function (o) {
        var val = typeof o === 'string' ? o : o.value;
        var lab = typeof o === 'string' ? o : (o.label || o.value);
        return '<option value="' + esc(val) + '"' + (String(val) === String(v) ? ' selected' : '') + '>' + esc(lab) + '</option>';
      }).join('') + '</select>';
    } else if (opts.multiline) {
      html += '<textarea class="dz-auto" data-path="' + esc(path) + '" rows="1"' +
        (opts.placeholder ? ' placeholder="' + esc(opts.placeholder) + '"' : '') + '>' + esc(v) + '</textarea>';
    } else {
      html += '<input data-path="' + esc(path) + '" value="' + esc(v) + '"' +
        (opts.readonly ? ' readonly' : '') +
        (opts.placeholder ? ' placeholder="' + esc(opts.placeholder) + '"' : '') + '>';
    }
    return html + '</div>';
  }

  function renderManifest() {
    if (!S.unit || !S.draft) {
      var empty = '<div class="dz-empty">打开工程后在这里配置插件</div>';
      ['dz-manifest', 'dz-call', 'dz-caps-top'].forEach(function (id) {
        var el = $(id); if (el) el.innerHTML = empty;
      });
      return;
    }
    renderProps();
    renderCall();
    renderCapChips();
    bindManifest();
  }

  // renderProps 画「属性」：插件怎么描述自己、有哪些参数、服务端口。
  function renderProps() {
    var host = $('dz-manifest');
    if (!host) return;
    var d = S.draft;
    var html = '';
    html += '<div class="dz-sec"><h4>基本信息</h4>' +
      '<div class="dz-row2">' + fInput('名称', 'name') + fInput('标识', 'id', { readonly: true }) + '</div>' +
      '<div class="dz-row2">' + fInput('版本', 'version') + fInput('形态', 'kind', {
        options: [{ value: 'oneshot', label: '一次性：调用完就退出' }, { value: 'service', label: '常驻：长期运行' }]
      }) + '</div>' +
      fInput('说明', 'description', { placeholder: '说明这个插件做什么，可换行', multiline: true }) +
      '<div class="dz-row2">' + fInput('分组', 'container') + fInput('界面', 'ui.mode', {
        options: [{ value: 'declarative', label: '平台排版' }, { value: 'custom', label: '自定义页面' }]
      }) + '</div>' +
      '<div class="dz-row2">' + fInput('入口文件', 'entry', { placeholder: '构建产物名，如 hello.exe' }) + fInput('超时(秒)', 'timeout_sec') + '</div>' +
      '</div>';

    html += '<div class="dz-sec"><h4>参数</h4>';
    if (!d.config.length) {
      html += '<div class="dz-empty" style="padding:0">这个插件还没有参数</div>';
    } else {
      html += d.config.map(function (f, i) { return cfgCard(f, i, d.config.length); }).join('');
    }
    html += '<div class="dz-actions"><button class="mini ghost" id="mf-add-cfg">＋ 参数</button></div></div>';

    if (d.kind === 'service') {
      html += '<div class="dz-sec"><h4>服务</h4>';
      html += '<table class="dz-table"><thead><tr><th>端口名</th><th>标签</th><th>建议端口</th><th></th></tr></thead><tbody>';
      d.service.ports.forEach(function (p, i) {
        html += '<tr><td><input data-port="name" data-i="' + i + '" value="' + esc(p.name || '') + '"></td>' +
          '<td><input data-port="label" data-i="' + i + '" value="' + esc(p.label || '') + '"></td>' +
          '<td><input data-port="default" data-i="' + i + '" value="' + esc(p.default || '') + '"></td>' +
          '<td><button class="rm" data-port-del="' + i + '">×</button></td></tr>';
      });
      html += '</tbody></table><div class="dz-actions"><button class="mini ghost" id="mf-add-port">＋ 端口</button></div>';
      html += '<table class="dz-table"><thead><tr><th>挂载路径</th><th>端口</th><th></th></tr></thead><tbody>';
      d.service.mounts.forEach(function (m, i) {
        html += '<tr><td><input data-mount="path" data-i="' + i + '" value="' + esc(m.path || '') + '"></td>' +
          '<td><input data-mount="port" data-i="' + i + '" value="' + esc(m.port || '') + '"></td>' +
          '<td><button class="rm" data-mount-del="' + i + '">×</button></td></tr>';
      });
      html += '</tbody></table><div class="dz-actions"><button class="mini ghost" id="mf-add-mount">＋ 挂载</button></div>';
      html += '</div>';
    }

    html += '<div class="dz-empty" id="mf-err" hidden style="color:var(--err)"></div>';

    host.innerHTML = html;
  }

  // renderCall 画「调用」：这个插件能叫哪些插件，* 用开关表示。
  function renderCall() {
    var host = $('dz-call');
    if (!host) return;
    var d = S.draft;
    var callAll = d.calls.indexOf('*') >= 0;
    var callList = d.calls.filter(function (c) { return c !== '*'; });
    host.innerHTML = '<div class="dz-sec"><h4>可调用的插件</h4>' +
      '<div class="dz-chips">' +
      callList.map(function (c, i) {
        return '<span class="dz-chip"><b data-raw>' + esc(c) + '</b><button data-call-del="' + i + '" title="移除">×</button></span>';
      }).join('') + '</div>' +
      '<input class="dz-in-line" id="mf-call-in" placeholder="插件标识，回车加入">' +
      '<label class="chk"><input type="checkbox" id="mf-call-all"' + (callAll ? ' checked' : '') +
      '><span>所有插件都给调</span></label></div>';
  }

  // renderCapChips 画「能力」顶部的声明区，下面是平台已经提供的全部方法。
  function renderCapChips() {
    var host = $('dz-caps-top');
    if (!host) return;
    host.innerHTML = '<div class="dz-sec"><h4>声明的能力</h4>' +
      '<div class="dz-chips">' +
      S.draft.capabilities.map(function (c, i) {
        return '<span class="dz-chip"><b data-raw>' + esc(c) + '</b><button data-cap-del="' + i + '" title="移除">×</button></span>';
      }).join('') + '</div>' +
      '<input class="dz-in-line" id="mf-cap-in" placeholder="能力名，回车加入"></div>';
  }

  // cfgCard 画一条参数：键名与类型在上，标签与默认值在中，必填/按实例/下拉选项在下。
  // 一屏能看清一条参数的全部字段，不用在小格子里左右挪。
  function cfgCard(f, i, n) {
    var type = f.type || 'text';
    var types = [
      { value: 'text', label: '文本' }, { value: 'password', label: '密码' },
      { value: 'number', label: '数字' }, { value: 'bool', label: '开关' },
      { value: 'select', label: '下拉' }
    ];
    var html = '<div class="dz-cfg" data-row="' + i + '">' +
      '<div class="dz-cfg-head">' +
      '<input data-cfg="key" data-i="' + i + '" value="' + esc(f.key || '') + '" placeholder="键名">' +
      '<select data-cfg="type" data-i="' + i + '">' + types.map(function (t) {
        return '<option value="' + t.value + '"' + (type === t.value ? ' selected' : '') + '>' + t.label + '</option>';
      }).join('') + '</select>' +
      '<div class="dz-cfg-ops">' +
      '<button data-cfg-up="' + i + '" title="上移"' + (i === 0 ? ' disabled' : '') + '>↑</button>' +
      '<button data-cfg-down="' + i + '" title="下移"' + (i === n - 1 ? ' disabled' : '') + '>↓</button>' +
      '<button class="rm" data-cfg-del="' + i + '" title="删除">✕</button>' +
      '</div></div>' +
      '<div class="dz-cfg-grid">' +
      '<label>标签<input data-cfg="label" data-i="' + i + '" value="' + esc(f.label || '') + '"></label>' +
      '<label>默认值<input data-cfg="default" data-i="' + i + '" value="' + esc(f.default || '') + '"></label>' +
      '</div>';
    if (type === 'select') {
      html += '<div class="dz-cfg-grid"><label>选项<input data-cfg="options" data-i="' + i + '" value="' +
        esc((f.options || []).map(function (o) { return o.value; }).join(', ')) + '" placeholder="用逗号分开"></label></div>';
    }
    html += '<div class="dz-cfg-foot">' +
      '<label class="chk"><input type="checkbox" data-cfg="required" data-i="' + i + '"' + (f.required ? ' checked' : '') + '><span>必填</span></label>' +
      '<label class="chk"><input type="checkbox" data-cfg="instance" data-i="' + i + '"' + (f.scope === 'instance' ? ' checked' : '') + '><span>按实例配置</span></label>' +
      '<label class="chk"><input type="checkbox" data-cfg="hasHint" data-i="' + i + '"' + (f.hint ? ' checked' : '') + '><span>带说明</span></label>' +
      '</div>';
    if (f.hint) {
      html += '<div class="dz-cfg-grid"><label>说明<input data-cfg="hint" data-i="' + i + '" value="' + esc(f.hint) + '"></label>' +
        '<label>占位提示<input data-cfg="placeholder" data-i="' + i + '" value="' + esc(f.placeholder || '') + '"></label></div>';
    }
    return html + '</div>';
  }

  function bindManifest() {
    var hosts = [$('dz-manifest'), $('dz-call'), $('dz-caps-top')].filter(Boolean);
    // each 在三个区段里各找一遍：属性、调用、能力分属三个页签，绑定逻辑一样。
    var each = function (sel, fn) {
      hosts.forEach(function (h) { h.querySelectorAll(sel).forEach(fn); });
    };
    each('[data-path]', function (el) {
      var handler = function () {
        var v = el.value;
        if (el.dataset.path === 'timeout_sec' || el.dataset.path.indexOf('_sec') >= 0) v = Number(v) || 0;
        setPath(S.draft, el.dataset.path, v);
        if (el.dataset.path === 'kind') { normalizeDraft(); renderManifest(); }
        scheduleManifestSave();
      };
      el.addEventListener('change', handler);
      el.addEventListener('input', function () {
        if ((el.tagName === 'INPUT' || el.tagName === 'TEXTAREA') && el.dataset.path !== 'kind') {
          setPath(S.draft, el.dataset.path, el.value);
        }
      });
    });

    // 说明这类多行字段随内容自动长高，不出现内部滚动条。
    each('textarea.dz-auto', function (el) {
      autosize(el);
      el.addEventListener('input', function () { autosize(el); });
    });

    var capIn = $('mf-cap-in');
    if (capIn) {
      capIn.addEventListener('keydown', function (ev) {
        if (ev.key !== 'Enter') return;
        ev.preventDefault();
        var v = capIn.value.trim().toLowerCase();
        if (!v) return;
        if (S.draft.capabilities.indexOf(v) < 0) S.draft.capabilities.push(v);
        renderManifest();
        scheduleManifestSave();
        var next = $('mf-cap-in');
        if (next) next.focus();
      });
    }
    each('[data-cap-del]', function (btn) {
      btn.addEventListener('click', function () {
        S.draft.capabilities.splice(Number(btn.dataset.capDel), 1);
        renderManifest();
        scheduleManifestSave();
      });
    });

    // 调用其他插件：与能力同一套「回车加入、点叉移除」的操作习惯；
    // 「所有插件都给调」是 calls 里的 *，用开关表示，不让作者记通配符。
    var callIn = $('mf-call-in');
    if (callIn) {
      callIn.addEventListener('keydown', function (ev) {
        if (ev.key !== 'Enter') return;
        ev.preventDefault();
        var v = callIn.value.trim().toLowerCase();
        if (!v || v === '*') return;
        if (S.draft.calls.indexOf(v) < 0) S.draft.calls.push(v);
        renderManifest();
        scheduleManifestSave();
        var next = $('mf-call-in');
        if (next) next.focus();
      });
    }
    each('[data-call-del]', function (btn) {
      btn.addEventListener('click', function () {
        var list = S.draft.calls.filter(function (c) { return c !== '*'; });
        list.splice(Number(btn.dataset.callDel), 1);
        if (S.draft.calls.indexOf('*') >= 0) list.unshift('*');
        S.draft.calls = list;
        renderManifest();
        scheduleManifestSave();
      });
    });
    var callAll = $('mf-call-all');
    if (callAll) {
      callAll.addEventListener('change', function () {
        var rest = S.draft.calls.filter(function (c) { return c !== '*'; });
        S.draft.calls = callAll.checked ? ['*'].concat(rest) : rest;
        renderManifest();
        scheduleManifestSave();
      });
    }

    // 参数卡：输入即改草稿，失焦或换结构时存盘；类型一改就重画（默认值与选项跟着变）。
    each('.dz-cfg [data-cfg]', function (el) {
      var i = Number(el.dataset.i), key = el.dataset.cfg;
      var apply = function () {
        var f = S.draft.config[i];
        if (!f) return;
        if (key === 'required') f.required = el.checked || undefined;
        else if (key === 'instance') f.scope = el.checked ? 'instance' : '';
        else if (key === 'hasHint') { if (el.checked) f.hint = f.hint || ''; else delete f.hint; }
        else if (key === 'options') {
          f.options = el.value.split(',').map(function (s) { return s.trim(); })
            .filter(Boolean).map(function (s) { return { value: s, label: s }; });
        } else f[key] = el.value;
      };
      if (key === 'type') {
        el.addEventListener('change', function () {
          apply();
          renderManifest();
          scheduleManifestSave();
        });
        return;
      }
      if (key === 'required' || key === 'instance' || key === 'hasHint') {
        el.addEventListener('change', function () {
          apply();
          if (key === 'hasHint') renderManifest();
          scheduleManifestSave();
        });
        return;
      }
      el.addEventListener('input', apply);
      el.addEventListener('change', function () { apply(); scheduleManifestSave(); });
    });
    each('[data-cfg-del]', function (btn) {
      btn.addEventListener('click', function () {
        S.draft.config.splice(Number(btn.dataset.cfgDel), 1);
        renderManifest();
        scheduleManifestSave();
      });
    });
    // 上下移动：参数在设置页按这个顺序出现，排错了不用删了重填。
    each('[data-cfg-up]', function (btn) {
      btn.addEventListener('click', function () {
        var i = Number(btn.dataset.cfgUp);
        if (i <= 0) return;
        var list = S.draft.config;
        var tmp = list[i - 1]; list[i - 1] = list[i]; list[i] = tmp;
        renderManifest();
        scheduleManifestSave();
      });
    });
    each('[data-cfg-down]', function (btn) {
      btn.addEventListener('click', function () {
        var i = Number(btn.dataset.cfgDown);
        var list = S.draft.config;
        if (i >= list.length - 1) return;
        var tmp = list[i + 1]; list[i + 1] = list[i]; list[i] = tmp;
        renderManifest();
        scheduleManifestSave();
      });
    });
    var addCfg = $('mf-add-cfg');
    if (addCfg) addCfg.addEventListener('click', function () {
      S.draft.config.push({ key: '', label: '', type: 'text' });
      renderManifest();
      var cards = $('dz-manifest').querySelectorAll('.dz-cfg');
      var last = cards[cards.length - 1];
      if (last) {
        var input = last.querySelector('[data-cfg="key"]');
        if (input) { input.focus(); input.scrollIntoView({ block: 'nearest' }); }
      }
      scheduleManifestSave();
    });

    each('[data-port]', function (el) {
      el.addEventListener('input', function () {
        var i = Number(el.dataset.i);
        var v = el.dataset.port === 'default' ? (Number(el.value) || 0) : el.value;
        S.draft.service.ports[i][el.dataset.port] = v;
      });
      el.addEventListener('change', function () { scheduleManifestSave(); });
    });
    each('[data-port-del]', function (btn) {
      btn.addEventListener('click', function () { S.draft.service.ports.splice(Number(btn.dataset.portDel), 1); renderManifest(); scheduleManifestSave(); });
    });
    var addPort = $('mf-add-port');
    if (addPort) addPort.addEventListener('click', function () {
      S.draft.service.ports.push({ name: '', label: '' });
      renderManifest();
      scheduleManifestSave();
    });
    each('[data-mount]', function (el) {
      el.addEventListener('input', function () {
        S.draft.service.mounts[Number(el.dataset.i)][el.dataset.mount] = el.value;
      });
      el.addEventListener('change', function () { scheduleManifestSave(); });
    });
    each('[data-mount-del]', function (btn) {
      btn.addEventListener('click', function () { S.draft.service.mounts.splice(Number(btn.dataset.mountDel), 1); renderManifest(); scheduleManifestSave(); });
    });
    var addMount = $('mf-add-mount');
    if (addMount) addMount.addEventListener('click', function () {
      S.draft.service.mounts.push({ path: '/plugin/' + S.unit, port: (S.draft.service.ports[0] || {}).name || 'http' });
      renderManifest();
      scheduleManifestSave();
    });
  }

  // 清单也走自动生效：结构按钮（增删能力/参数/端口）立即存，
  // 输入框在失焦后存，避免每敲一个字符就写一次磁盘。
  function scheduleManifestSave() {
    S.draftDirty = true;
    clearTimeout(S.manifestTimer);
    S.manifestTimer = setTimeout(function () { S.manifestTimer = null; saveManifest(true); }, 500);
  }

  // watchManifest 每两秒问一次清单的修改时间：文件在磁盘上变了（编辑器保存、
  // 外部工具改了 plugin.json）就自己重读，面板上没有「重新读取」这种东西。
  // 手上有没存完的改动时不覆盖，作者还在打字。
  function watchManifest() {
    if (!S.unit || document.hidden) return;
    if (!projectTab() || S.active !== PROJ_TAB) return;
    if (paneOn.page !== 'manifest') return;
    if (S.draftDirty || S.manifestTimer) return;
    api(unitUrl('/manifest')).then(function (d) {
      if (!d || !d.stamp || d.stamp === S.manifestStamp) return;
      applyManifest(d);
    }).catch(function () { });
  }

  function flushManifest() {
    if (!S.manifestTimer) return Promise.resolve();
    clearTimeout(S.manifestTimer);
    S.manifestTimer = null;
    return saveManifest(true);
  }

  function cleanManifest(d) {
    var out = {};
    Object.keys(d).forEach(function (k) {
      var v = d[k];
      if (v === '' || v === null || v === undefined) return;
      if (Array.isArray(v) && v.length === 0) return;
      if (k === 'ui' && v) {
        var ui = {};
        if (v.mode && v.mode !== 'declarative') ui.mode = v.mode;
        if (v.layout) ui.layout = v.layout;
        if (Object.keys(ui).length) out.ui = ui;
        return;
      }
      if (k === 'service' && v) {
        // 形态不是常驻时，service 段不能写进 plugin.json：先留在草稿里，
        // 切回常驻还能恢复，不要因为这个拦下整次保存。
        if (d.kind !== 'service') return;
        var svc = { ports: (v.ports || []).filter(function (p) { return p && p.name; }) };
        var mounts = (v.mounts || []).filter(function (m) { return m && m.path; });
        if (mounts.length) svc.mounts = mounts;
        if (v.heartbeat_sec) svc.heartbeat_sec = Number(v.heartbeat_sec);
        if (svc.ports.length) out.service = svc;
        return;
      }
      if (k === 'config') {
        var cfg = (v || []).filter(function (f) { return f && f.key; }).map(function (f) {
          var o = { key: f.key };
          // scope 的缺省值就是 shared，不写进文件，省得每次保存都多一行没信息量的东西。
          ['label', 'type', 'default', 'placeholder', 'hint'].forEach(function (x) { if (f[x]) o[x] = f[x]; });
          if (f.scope && f.scope !== 'shared') o.scope = f.scope;
          if (f.required) o.required = true;
          if (f.options && f.options.length) {
            o.options = f.options.filter(function (op) { return op && op.value; })
              .map(function (op) { return { value: op.value, label: op.label || op.value }; });
          }
          return o;
        });
        if (cfg.length) out.config = cfg;
        return;
      }
      if (k === 'protocol') { out.protocol = 1; return; }
      out[k] = v;
    });
    if (!out.protocol) out.protocol = 1;
    return out;
  }

  function saveManifest(quiet) {
    var err = $('mf-err');
    if (err) err.hidden = true;
    var body = cleanManifest(S.draft);
    return api('/manifest', { method: 'PUT', body: JSON.stringify({ ws: S.ws, unit: S.unit, manifest: body }) })
      .then(function (st) {
        S.manifest = st;
        S.manifestStamp = st.stamp || 0;
        S.draftDirty = false;
        S.issues = st.issues || [];
        renderIssues();
        renderGutter();
        if (!quiet) say('已保存');
        if (S.tabs.some(function (t) { return t.path === 'plugin.json'; })) {
          var t = S.tabs.filter(function (x) { return x.path === 'plugin.json'; })[0];
          api(unitUrl('/file') + '&path=plugin.json').then(function (d) {
            t.content = d.content; t.dirty = false;
            if (S.active === 'plugin.json') setEditor(d.content);
            renderTabs();
          });
        }
      })
      .catch(function (e) {
        if (err) { err.hidden = false; err.textContent = e.message; }
        say(e.message, true);
      });
  }

  // ---------- 构建 / 发布 / 安装 ----------

  var buildLog = [];

  function logLine(text) {
    buildLog.push(text);
    if (buildLog.length > 400) buildLog = buildLog.slice(-400);
    $('dz-build-out').textContent = buildLog.join('\n');
    $('dz-build-out').scrollTop = $('dz-build-out').scrollHeight;
  }

  function stamp(text) {
    var d = new Date();
    var p = function (n) { return String(n).padStart(2, '0'); };
    return '[' + p(d.getHours()) + ':' + p(d.getMinutes()) + ':' + p(d.getSeconds()) + '] ' + text;
  }

  function activeUnitOk() {
    if (!S.unit) { say('先打开一个工程', true); return false; }
    return true;
  }

  function doBuild() {
    if (!activeUnitOk()) return Promise.resolve();
    showPanel('build');
    logLine(stamp('构建 ' + S.unit + ' …'));
    return flushManifest().then(function () { return flushSave(); }).then(function () {
      return post('/build', { ws: S.ws, unit: S.unit });
    }).then(function (res) {
      if (res.output) logLine(res.output.trim());
      logLine(stamp(res.ok ? '构建成功（' + res.ms + ' ms）' : '构建失败：' + (res.error || '')));
      if (res.ok) { reloadTree(); loadManifest().then(renderManifest); }
      return res;
    }).catch(function (e) { logLine(stamp('构建失败：' + e.message)); });
  }

  function doPublish() {
    if (!activeUnitOk()) return Promise.resolve();
    showPanel('build');
    logLine(stamp('发布 ' + S.unit + ' …'));
    return post('/publish', { ws: S.ws, unit: S.unit }).then(function (res) {
      if (res.build && res.build.output) logLine(res.build.output.trim());
      if (!res.ok) { logLine(stamp('发布失败：' + (res.error || ''))); return; }
      logLine(stamp('已发布 ' + res.package.path + '（' + res.package.size + ' 字节）'));
    }).catch(function (e) { logLine(stamp('发布失败：' + e.message)); });
  }

  function doInstall() {
    if (!activeUnitOk()) return Promise.resolve();
    showPanel('build');
    logLine(stamp('安装到本实例：构建 → 发布 → 安装 …'));
    return post('/install', { ws: S.ws, unit: S.unit }).then(function (res) {
      if (res.build && res.build.output) logLine(res.build.output.trim());
      if (!res.ok) { logLine(stamp('安装失败：' + (res.error || ''))); return; }
      var p = res.plugin || res.install || {};
      logLine(stamp('已安装 ' + (p.id || S.unit) + ' ' + (p.version || '') + '，状态 ' + (p.loaded ? '已加载' : '未加载')));
      if (res.service_error) logLine('常驻启动: ' + res.service_error);
      loadManifest().then(renderManifest);
      refresh(true);
    }).catch(function (e) { logLine(stamp('安装失败：' + e.message)); });
  }

  // ---------- 联调 ----------

  function renderTrace(res) {
    var host = $('dz-trace');
    if (!host) return;
    if (!res) { host.innerHTML = ''; return; }
    var frames = res.frames || [];
    var head = '<div class="dz-frame ' + (res.ok ? 'out' : 'err') + '"><div class="dz-frame-head"><b>' +
      (res.ok ? '通过' : '未通过') + '</b><span>' + res.ms + ' ms</span><span>退出码 ' + res.exit_code + '</span>' +
      (res.heartbeats ? '<span>心跳 ' + res.heartbeats + '</span>' : '') + '</div>' +
      (res.error ? '<div class="dz-frame-body" style="color:var(--err)">' + esc(res.error) + '</div>' : '') +
      '<div class="dz-frame-head" style="margin-top:4px">' +
      (res.bad_cookie
        ? '拒绝路径 ' + (res.ok ? '按预期（退出码 3）' : '不符合预期')
        : '握手 ' + (res.handshake_ok ? '正常' : '异常')) +
      '</div>' +
      ((res.warnings || []).map(function (w) {
        return '<div class="dz-frame-body">· ' + esc(w) + '</div>';
      }).join('')) + '</div>';
    var rows = frames.map(function (f) {
      var cls = f.dir === 'in' ? 'in' : 'out';
      if (f.kind === 'error') cls = 'err';
      if (f.kind === 'host') cls = 'host';
      var arrow = f.dir === 'in' ? '→' : '←';
      return '<div class="dz-frame ' + cls + '"><div class="dz-frame-head"><b>' + arrow + ' ' + esc(frameKind(f.kind)) + '</b>' +
        '<span>' + f.at_ms + ' ms</span><span>' + esc(f.note || '') + '</span></div>' +
        '<div class="dz-frame-body">' + esc(f.text) + '</div></div>';
    }).join('');
    host.innerHTML = head + rows + (res.stderr ? '<div class="dz-frame err"><div class="dz-frame-head"><b>错误输出</b></div><div class="dz-frame-body">' + esc(res.stderr) + '</div></div>' : '');
  }

  // frameKind 把协议里的帧类型翻成界面上的中文。
  function frameKind(k) {
    return {
      handshake: '握手',
      request: '请求',
      host: '平台',
      heartbeat: '心跳',
      response: '响应',
      error: '错误',
      stderr: '错误输出'
    }[k] || k;
  }

  function runProbe() {
    if (!activeUnitOk()) return;
    var op = ($('dz-op').value || '').trim() || 'describe';
    var args = ($('dz-args').value || '').trim();
    var sum = $('dz-probe-sum');
    sum.textContent = '';
    sum.className = 'dz-probe-sum';
    $('dz-trace').innerHTML = '<div class="dz-empty">运行中…</div>';
    post('/probe', {
      ws: S.ws, unit: S.unit, op: op, args: args,
      bad_cookie: $('dz-badcookie').checked
    }).then(function (res) {
      var r = res.result;
      if (r) {
        renderTrace(r);
        var bits = [(res.ok ? '通过' : '未通过')];
        if (r.ms) bits.push('耗时 ' + r.ms + ' ms');
        bits.push('退出码 ' + r.exit_code);
        bits.push(r.handshake_ok ? '握手正常' : '握手失败');
        if (r.bad_cookie) bits.push('非法 cookie 已拒绝');
        sum.textContent = bits.join(' · ');
        sum.className = 'dz-probe-sum ' + (res.ok ? 'ok' : 'fail');
      } else {
        $('dz-trace').innerHTML = '<div class="dz-empty" style="color:var(--err)">' + esc(res.error || '没有结果') + '</div>';
      }
      say(res.ok ? '调用通过' : '调用未通过', !res.ok);
    }).catch(function (e) {
      $('dz-trace').innerHTML = '<div class="dz-empty" style="color:var(--err)">' + esc(e.message) + '</div>';
    });
  }

  // ---------- 运行 / 预览 ----------

  // renderRun 画运行面板：状态点、端口、内嵌页面、错误位置、日志。
  // 运行状态同时写进底部面板和状态栏：不点开面板也能知道插件在不在跑。
  function setRunBadge(text, cls) {
    var st = $('dz-run-state');
    if (st) { st.textContent = text; st.className = 'dz-run-state' + (cls ? ' ' + cls : ''); }
    var sb = $('dz-sb-run');
    if (sb) { sb.textContent = text; sb.className = 'dz-sb-item dz-sb-run' + (cls ? ' ' + cls : ''); }
  }

  function renderRun(res) {
    var state = $('dz-run-state'), view = $('dz-run-view'), log = $('dz-run-log'), locs = $('dz-run-locs');
    if (!state || !view) return;
    if (!res) {
      setRunBadge('未运行', '');
      view.hidden = true;
      if (log) log.textContent = '';
      if (locs) locs.innerHTML = '';
      var u0 = $('dz-run-url');
      if (u0) u0.textContent = '';
      var f0 = $('dz-run-frame');
      if (f0) { f0.dataset.base = ''; f0.src = 'about:blank'; }
      return;
    }
    var st = res.status || (res.running ? 'running' : 'idle');
    var text = st === 'running' ? (res.debug ? '调试中' : '运行中')
      : st === 'starting' ? '启动中…'
        : st === 'stopped' ? '已停止'
          : st === 'failed' ? '失败' : '未运行';
    if (res.error && st !== 'running') text = '失败';
    var bits = [text];
    if (st === 'running' || st === 'starting') {
      if (res.pid) bits.push('PID ' + res.pid);
      if (res.port) bits.push('端口 ' + res.port);
      if (res.heartbeats) bits.push('心跳 ' + res.heartbeats);
    }
    setRunBadge(bits.join(' · '), st === 'running' ? 'on' : ((st === 'failed' || (res.error && st !== 'running')) ? 'fail' : ''));

    var url = res.url || '';
    var frame = $('dz-run-frame');
    if (url && res.running) {
      view.hidden = false;
      $('dz-run-url').textContent = url;
      if (frame && frame.dataset.base !== url) {
        frame.dataset.base = url;
        frame.src = url + (url.indexOf('?') >= 0 ? '&' : '?') + '_=' + Date.now();
      }
    } else {
      view.hidden = true;
      if (frame) { frame.dataset.base = ''; frame.src = 'about:blank'; }
    }

    if (locs) {
      var list = (res.locations || []).map(function (l) {
        var p = projectPathOf(l.file);
        return p ? { path: p, line: l.line, text: p + ':' + l.line } : null;
      }).filter(Boolean);
      locs.innerHTML = list.map(function (l, i) {
        return '<button type="button" data-loc="' + i + '">' + esc(l.text) + '</button>';
      }).join('');
      locs.querySelectorAll('[data-loc]').forEach(function (b) {
        b.addEventListener('click', function () {
          var l = list[Number(b.dataset.loc)];
          if (l) jumpTo(l.path, l.line, 1);
        });
      });
    }
    if (log) {
      var lines = res.logs || [];
      var mf = (S.manifest && S.manifest.manifest) || S.draft || {};
      var kind = mf.kind || 'oneshot';
      log.textContent = lines.length ? lines.join('\n')
        : (res.running
          ? (kind === 'service' ? '（还没有输出）' : '（一次性插件没有 Web 页面：用「调用」发一次看响应）')
          : '（还没有输出）');
      log.scrollTop = log.scrollHeight;
    }
  }

  // projectPathOf 把日志里的绝对路径对回工程里的相对路径；对不上就返回空，
  // 免得点了跳到一个工程里不存在的文件（比如 SDK 自己的栈帧）。
  function projectPathOf(file) {
    var norm = String(file || '').replace(/\\/g, '/');
    var hit = (S.tree || []).filter(function (e) {
      if (e.dir) return false;
      var p = e.path;
      return norm === p || norm.slice(-(p.length + 1)) === '/' + p || p.slice(-(norm.length + 1)) === '/' + norm;
    })[0];
    return hit ? hit.path : '';
  }

  function stopRunPoll() {
    if (S.runTimer) { clearInterval(S.runTimer); S.runTimer = null; }
  }

  function startRunPoll() {
    stopRunPoll();
    S.runTimer = setInterval(function () {
      if (!S.unit) { stopRunPoll(); return; }
      api('/run?ws=' + enc(S.ws) + '&unit=' + enc(S.unit)).then(function (res) {
        S.run = res;
        renderRun(res);
        if (!res.running && res.status !== 'starting') stopRunPoll();
      }).catch(function () { stopRunPoll(); });
    }, 1200);
  }

  function refreshRun() {
    if (!S.unit) { renderRun(null); return Promise.resolve(); }
    return api('/run?ws=' + enc(S.ws) + '&unit=' + enc(S.unit)).then(function (res) {
      S.run = res;
      renderRun(res);
      if (res.running || res.status === 'starting') startRunPoll();
    }).catch(function () { renderRun(null); });
  }

  // doRun：先把未落盘的改动写进去（改了就生效），再构建 + 在沙箱里跑。
  function doRun(debug) {
    if (!activeUnitOk()) return Promise.resolve();
    showPanel('run');
    setRunBadge('构建中…', '');
    return flushManifest().then(function () { return flushSave(); }).then(function () {
      return post('/run', { ws: S.ws, unit: S.unit, debug: !!debug });
    }).then(function (res) {
      if (!res) return;
      renderRun(res);
      if (!res.running) {
        say(res.error || '没有跑起来', true);
        return;
      }
      say(debug ? '调试模式已启动，日志与错误位置在下面' : '已运行', false);
      startRunPoll();
    }).catch(function (e) { say(e.message, true); });
  }

  function doStopRun() {
    if (!S.unit) { say('先打开一个工程', true); return Promise.resolve(); }
    return post('/run/stop', { ws: S.ws, unit: S.unit }).then(function () {
      stopRunPoll();
      say('已停止', false);
      return refreshRun();
    }).catch(function (e) { say(e.message, true); });
  }

  // stopEverything：「停止」按钮同时收掉预览与调试，不要求用户先想是哪个在跑。
  function stopEverything() {
    var jobs = [];
    if (S.dbg && ['starting', 'running', 'stopped'].indexOf(S.dbg.status) >= 0) jobs.push(debugAction('stop'));
    jobs.push(doStopRun());
    return Promise.all(jobs).then(function () { stopDebugPoll(); });
  }

  // ---------- 调试（断点 / 单步 / 调用栈 / 变量） ----------

  function debugBps() {
    var out = {};
    Object.keys(S.bps).forEach(function (p) {
      if (S.bps[p] && S.bps[p].length) out[p] = S.bps[p].slice().sort(function (a, b) { return a - b; });
    });
    return out;
  }

  function toggleBreakpoint(path, line) {
    if (!path || !line) return;
    var list = S.bps[path] || [];
    var i = list.indexOf(line);
    if (i >= 0) list.splice(i, 1); else list.push(line);
    if (list.length) S.bps[path] = list; else delete S.bps[path];
    renderGutter();
  }

  function stopDebugPoll() {
    if (S.dbgTimer) { clearInterval(S.dbgTimer); S.dbgTimer = null; }
  }

  function startDebugPoll() {
    stopDebugPoll();
    S.dbgTimer = setInterval(function () {
      if (!S.unit) { stopDebugPoll(); return; }
      api('/debug?ws=' + enc(S.ws) + '&unit=' + enc(S.unit)).then(function (d) {
        renderDebug(d.debug);
        if (!d.debug || d.debug.status === 'idle' || d.debug.status === 'exited' || d.debug.status === 'failed') stopDebugPoll();
      }).catch(function () { stopDebugPoll(); });
    }, 800);
  }

  function refreshDebug() {
    if (!S.unit) { renderDebug(null); return Promise.resolve(); }
    return api('/debug?ws=' + enc(S.ws) + '&unit=' + enc(S.unit)).then(function (d) {
      renderDebug(d.debug);
      var st = d.debug && d.debug.status;
      if (st && st !== 'idle' && st !== 'exited' && st !== 'failed') startDebugPoll();
    }).catch(function () { renderDebug(null); });
  }

  // doDebug：与「运行」分开——调试跑的是沙箱副本，带断点、调用栈与变量。
  function doDebug() {
    if (!activeUnitOk()) return Promise.resolve();
    showPanel('debug');
    // 已经在调试或正在起：连点不该把现场冲掉，只把面板亮出来。
    if (S.dbg && ['starting', 'running', 'stopped'].indexOf(S.dbg.status) >= 0) {
      return refreshDebug();
    }
    $('dz-dbg-state').textContent = '构建调试副本…';
    // 新一轮调试从零开始看：上一轮的「清空显示」水位不该把新输出挡掉。
    S.conClear = { proc: 0, dbg: 0 };
    return flushManifest().then(function () { return flushSave(); }).then(function () {
      var op = ($('dz-op') && $('dz-op').value || 'echo').trim();
      var args = ($('dz-args') && $('dz-args').value || '').trim();
      return post('/debug', {
        ws: S.ws, unit: S.unit, breakpoints: debugBps(), op: op, args: args
      });
    }).then(function (res) {
      if (!res) return;
      if (!res.ok) {
        $('dz-dbg-state').textContent = '调试没起来';
        say(res.error || '调试没起来', true);
        return;
      }
      renderDebug(res.debug);
      startDebugPoll();
    }).catch(function (e) { say(e.message, true); });
  }

  function debugAction(name) {
    if (!S.unit) { say('先打开一个工程', true); return Promise.resolve(); }
    return post('/debug/action', { ws: S.ws, unit: S.unit, action: name }).then(function (res) {
      if (res && res.debug) renderDebug(res.debug);
      if (res && !res.ok) say(res.error || '操作没生效', true);
      if (name === 'stop') stopDebugPoll();
    }).catch(function (e) { say(e.message, true); });
  }

  // frameLoc 给出一帧的位置。DAP 在运行时内部（比如等输入）会给 path "?"，
	// 那不是源码位置，界面上不该显示成 "?:1"。
  function frameLoc(f) {
    if (!f || !f.path || f.path === '?' || f.path === '<autogenerated>') return '';
    return f.path + ':' + f.line;
  }

  function renderDebug(res) {
    S.dbg = res || null;
    var label = $('dz-dbg-state');
    if (!label) return;
    var st = (res && res.status) || 'idle';
    var texts = {
      idle: '未在调试', starting: '启动中…', running: '运行中',
      stopped: '已暂停', exited: '已退出', failed: '失败'
    };
    var cur = (res && res.frames && res.frames[0]) || null;
    var text = texts[st] || st;
    if (st === 'stopped') {
      var why = res.reason === 'breakpoint' ? '断点' : (res.reason === 'step' ? '单步' : (res.reason || '暂停'));
      var loc = frameLoc(cur);
      // 暂停常停在读入等待这类运行时内部：没有源码位置就直说，别显示成 ??:1。
      text = loc
        ? '已暂停 · ' + why + ' · ' + loc
        : '已暂停 · ' + why + ' · 停在运行时内部（等待输入），单步可回到自己的代码';
    }
    if (res && res.error && st !== 'running') text += ' · ' + res.error;
    if (res && res.phase) text = res.phase + '…';
    label.textContent = text;
    label.className = 'dz-dbg-state ' + st;
    if (st === 'failed' || st === 'exited') stopDebugPoll();

    var meta = $('dz-dbg-meta');
    if (meta) {
      var ep = (res && res.endpoint) || '—';
      var pid = (res && res.pid) || '—';
      var prog = (res && res.entry) || '—';
      var dbg = (res && res.debugger) || 'dlv dap';
      meta.innerHTML = '调试端点 <b>' + esc(ep) + '</b><br>调试器进程 ' + esc(pid) + ' · 程序 ' + esc(prog) + ' · ' + esc(dbg);
      meta.title = '调试端点 ' + ep + ' · 调试器进程 ' + pid + ' · 程序 ' + prog + ' · ' + dbg;
    }

    var btns = {
      'dz-dbg-continue': st === 'stopped',
      'dz-dbg-next': st === 'stopped',
      'dz-dbg-in': st === 'stopped',
      'dz-dbg-stepout': st === 'stopped',
      'dz-dbg-pause': st === 'running',
      'dz-dbg-stop': st === 'stopped' || st === 'running' || st === 'starting'
    };
    Object.keys(btns).forEach(function (id) {
      var b = $(id); if (b) b.disabled = !btns[id];
    });

    var stack = $('dz-dbg-stack');
    if (stack) {
      var frames = (res && res.frames) || [];
      stack.innerHTML = frames.length ? frames.map(function (f, i) {
        var where = frameLoc(f) || '运行时内部';
        return '<button type="button" class="dz-dbg-frame' + (i === 0 ? ' on' : '') + '" data-frame="' + i + '" title="' + esc(where) + '">' +
          '<b>' + esc(f.name || '（无符号）') + '</b><span>' + esc(where) + '</span></button>';
      }).join('') : '<div class="dz-empty">没有调用栈</div>';
      stack.querySelectorAll('[data-frame]').forEach(function (b) {
        b.addEventListener('click', function () {
          var f = frames[Number(b.dataset.frame)];
          if (f && f.path) jumpTo(f.path, f.line, 1);
        });
      });
    }

    var vars = $('dz-dbg-vars');
    if (vars) {
      var list = (res && res.vars) || [];
      vars.innerHTML = list.length ? list.map(function (v) {
        return '<div class="dz-var"><b title="' + esc(v.name) + '">' + esc(v.name) + '</b><span title="' + esc(v.value) + '">' + esc(v.value) + '</span>' +
          (v.type ? '<i>' + esc(v.type) + '</i>' : '') + '</div>';
      }).join('') : '<div class="dz-empty">没有变量</div>';
    }

    renderConsoles(res);

    if (st === 'stopped' && cur && frameLoc(cur)) {
      var key = cur.path + ':' + cur.line;
      if (S.dbgStopKey !== key) {
        S.dbgStopKey = key;
        jumpTo(cur.path, cur.line, 1);
      }
    } else {
      S.dbgStopKey = '';
    }
    renderGutter();
  }

  // renderConsoles 画两个控制台：插件自己的输出与调试器这一侧的输出。
  // 两者分开是因为含义不同：前者是插件打印了什么，后者是调试器做了什么决定。
  function renderConsoles(res) {
    var proc = (res && res.proc) || [];
    var dbg = (res && res.dbg) || [];
    var np = $('dz-proc-n'), nb = $('dz-dbg-n');
    if (np) np.textContent = proc.length;
    if (nb) nb.textContent = dbg.length;
    drawConsole($('dz-proc-log'), proc, S.conClear.proc, '（插件还没有输出：它打印的 stdout/stderr 会出现在这里）');
    drawConsole($('dz-dbg-log'), dbg, S.conClear.dbg, '（调试器还没有说话：起停、端点、断点校验都会记在这里）');
  }

  function drawConsole(el, lines, clearSeq, emptyText) {
    if (!el) return;
    var shown = lines.filter(function (l) { return l.seq > clearSeq; });
    if (!shown.length) {
      el.textContent = emptyText;
      return;
    }
    var nearBottom = el.scrollHeight - el.scrollTop - el.clientHeight < 40;
    el.innerHTML = shown.map(function (l) {
      var d = new Date(l.at || Date.now());
      var hh = ('0' + d.getHours()).slice(-2) + ':' + ('0' + d.getMinutes()).slice(-2) + ':' + ('0' + d.getSeconds()).slice(-2);
      return '<span class="dz-cons-line"><span class="t">' + hh + '</span>' + esc(l.text) + '</span>';
    }).join('');
    if (nearBottom) el.scrollTop = el.scrollHeight;
  }

  // ---------- 环境 ----------

  function renderEnvPanel() {
    var host = $('dz-env-panel');
    if (!host || !S.state) return;
    var i = S.state.index || {};
    var st = i.stats || {};
    var rows = [
      ['设计器版本', appVersion()],
      ['实例根', S.state.root],
      ['US 源码', S.state.us_root || '未找到'],
      ['Go 工具链', goLabel(S.state.go)],
      ['插件池', S.state.plugins_root],
      ['控制台', S.state.admin],
      ['索引', (st.types || 0) + ' 类型 / ' + (st.fields || 0) + ' 字段 / ' + (st.funcs || 0) + ' 函数'],
      ['契约包', (i.pkgs || []).join('、') || '—']
    ];
    if (i.err) rows.push(['索引错误', i.err]);
    if (S.state.boot_error) rows.push(['示例工程', S.state.boot_error]);
    host.innerHTML = rows.map(function (r) {
      return '<dt>' + esc(r[0]) + '</dt><dd>' + esc(r[1] || '—') + '</dd>';
    }).join('');
  }

  function goLabel(s) {
    if (!s) return S.state && S.state.go_error ? '不可用' : '未检测';
    var m = /go(\d+\.\d+(?:\.\d+)?)/.exec(String(s));
    return m ? 'Go ' + m[1] : String(s);
  }

  // opLabel 把协议里的内置操作名翻成界面上的中文；插件声明的操作按原名显示。
  function opLabel(o) {
    return o === 'describe' ? '说明（平台内置）' : o;
  }

  // opExample 给每个操作一份可直接发的参数样例。
  var OP_EXAMPLE = {
    'describe': '{}',
    '回显': '{"hello":"世界"}',
    '报时': '{}',
    '求和': '{"a":1,"b":2}'
  };

  function renderProbeOps() {
    var ops = ['describe'];
    var caps = [];
    if (S.manifest) {
      (S.manifest.ops || []).forEach(function (o) { if (o) ops.push(o); });
      if (S.manifest.manifest && S.manifest.manifest.capabilities) {
        S.manifest.manifest.capabilities.forEach(function (c) { if (c) caps.push(c); });
      }
    }
    caps.forEach(function (o) { if (ops.indexOf(o) < 0) ops.push(o); });
    var sel = $('dz-op');
    var prev = sel.value;
    sel.innerHTML = ops.map(function (o) {
      return '<option value="' + esc(o) + '">' + esc(opLabel(o)) + '</option>';
    }).join('');
    // 默认发一个插件真能处理的操作：有声明能力就取第一个；只有用户主动选了别的才保留。
    if (prev && prev !== 'describe' && ops.indexOf(prev) >= 0) sel.value = prev;
    else sel.value = caps.length ? caps[0] : ops[0];
    fillArgs(sel.value);
  }

  // fillArgs 换操作时顺手填一份参数样例，省得用户猜参数长什么样。
  function fillArgs(op) {
    var box = $('dz-args');
    if (!box) return;
    box.value = OP_EXAMPLE[op] || '{}';
  }

  // ---------- 平台能力 ----------

// renderCaps 每次打开都重新问平台：能力表是"这一版能给什么"，
  // 不能拿一份写死的清单糊弄插件作者。
  function renderCaps() {
    var box = $('dz-caps');
    if (!box) return;
    box.innerHTML = '<div class="dz-caps-empty">正在读取平台能力…</div>';
    fetch('/api/capabilities', { headers: { 'Accept': 'application/json' } })
      .then(function (r) { return r.json(); })
      .then(function (data) {
        var methods = (data && data.methods) || [];
        if (!methods.length) {
          box.innerHTML = '<div class="dz-caps-empty">平台没有提供可调用的方法。</div>';
          return;
        }
        var head = '<div class="dz-caps-head">共 ' + methods.length + ' 项</div>';
        var rows = methods.map(function (m) {
          return '<div class="dz-cap">' +
            '<div class="dz-cap-top"><code>' + esc(m.name) + '</code><b>' + esc(m.title) + '</b></div>' +
            '<div class="dz-cap-sum" data-raw>' + esc(m.summary) + '</div>' +
            '<div class="dz-cap-params">参数：<code data-raw>' + esc(m.params || '无') + '</code></div>' +
          '</div>';
        }).join('');
        box.innerHTML = head + rows;
      })
      .catch(function (e) {
        box.innerHTML = '<div class="dz-caps-empty">读取失败：' + esc(e.message) + '</div>';
      });
  }

  // ---------- 页签切换 ----------
  //
  // 工程配置页里三段（属性 / 调用 / 能力），底部放输出（问题 / 构建 / 运行 / 调试）。
  // 两处各自记住自己当前那一页，互不顶掉。

  var PANE_OF = {
    manifest: 'page', probe: 'page', caps: 'page',
    problems: 'bottom', build: 'bottom', run: 'bottom', debug: 'bottom'
  };
  var paneOn = { page: 'manifest', bottom: 'problems' };

  function showPanel(name) {
    var which = PANE_OF[name];
    if (!which) return;
    if (which === 'page') {
      var t = projectTab();
      if (!t) { openProjectPage(''); return; }
      paneOn.page = name;
      showProjectPage(true);
      if (S.active !== t.path) { S.active = t.path; renderTabs(); }
      syncPanes();
      return;
    }
    paneOn.bottom = name;
    syncPanes();
    // 点底部那几个页签就是把底部面板拉出来；否则点了没反应会像坏了。
    setFold('bottom', false);
  }

  // 只同步"哪一页在前"，不改变折叠状态：启动时用它把初始页签点亮。
  function syncPanes() {
    var page = paneOn.page, bottom = paneOn.bottom;
    document.querySelectorAll('#dz-pg-tabs button[data-pp]').forEach(function (b) {
      b.classList.toggle('active', b.dataset.pp === page);
    });
    document.querySelectorAll('#dz-btabs button[data-p]').forEach(function (b) {
      b.classList.toggle('active', b.dataset.p === bottom);
    });
    document.querySelectorAll('.dz-ppanel').forEach(function (p) {
      p.hidden = p.dataset.panel !== page;
    });
    document.querySelectorAll('.dz-panel').forEach(function (p) {
      p.hidden = p.dataset.panel !== bottom;
    });
  }

  // ---------- 弹窗 ----------

  function ask(title, fields) {
    return new Promise(function (resolve) {
      var modal = $('dz-modal');
      $('dz-modal-title').textContent = title;
      var body = $('dz-modal-body');
      body.innerHTML = fields.map(function (f, i) {
        if (f.type === 'select') {
          return '<div class="dz-field"><label>' + esc(f.label) + '</label><select data-f="' + esc(f.key) + '">' +
            f.options.map(function (o) {
              var val = typeof o === 'string' ? o : o.value;
              var lab = typeof o === 'string' ? o : (o.label || o.value);
              return '<option value="' + esc(val) + '"' + (f.value === val ? ' selected' : '') + '>' + esc(lab) + '</option>';
            }).join('') + '</select></div>';
        }
        return '<div class="dz-field"><label>' + esc(f.label) + '</label><input data-f="' + esc(f.key) + '" value="' + esc(f.value || '') + '" placeholder="' + esc(f.placeholder || '') + '"></div>';
      }).join('');
      modal.hidden = false;
      var first = body.querySelector('input,select');
      if (first) first.focus();

      var close = function (val) {
        modal.hidden = true;
        $('dz-modal-ok').onclick = null;
        $('dz-modal-cancel').onclick = null;
        document.removeEventListener('keydown', onKey);
        resolve(val);
      };
      var collect = function () {
        var out = {};
        body.querySelectorAll('[data-f]').forEach(function (el) { out[el.dataset.f] = el.value; });
        return out;
      };
      var onKey = function (ev) {
        if (ev.key === 'Escape') { ev.preventDefault(); close(null); }
        if (ev.key === 'Enter' && ev.target.tagName === 'INPUT') { ev.preventDefault(); close(collect()); }
      };
      document.addEventListener('keydown', onKey);
      $('dz-modal-ok').onclick = function () { close(collect()); };
      $('dz-modal-cancel').onclick = function () { close(null); };
    });
  }

  function removeFile(path) {
    ask('删除文件 ' + path, [{ key: 'ok', label: '输入文件名确认删除', placeholder: path.split('/').pop() }]).then(function (v) {
      if (!v || v.ok.trim() !== path.split('/').pop()) return;
      post('/file', { ws: S.ws, unit: S.unit, op: 'delete', path: path })
        .then(function () {
          S.tabs = S.tabs.filter(function (t) { return t.path !== path; });
          if (S.active === path) { S.active = S.tabs.length ? S.tabs[0].path : ''; if (S.active) activate(S.active); else setEditor(''); }
          renderTabs();
          return reloadTree();
        })
        .catch(function (e) { say(e.message, true); });
    });
  }

  // ---------- 按钮 ----------

  // 两栏收纳：折叠后只留 30px 竖条，标题竖排，展开恢复原宽。
  // 折叠：左树 / 底部各一个状态，收起后只剩一条边，点那条边或再点一次就展开。
  // 状态记在 localStorage，刷新后还原。
  var FOLD = {
    tree: { cls: 'tree-folded', rail: 'dz-tree-rail' },
    bottom: { cls: 'bottom-folded', rail: null }
  };

  function setFold(which, folded) {
    var f = FOLD[which], work = $('dz-work');
    if (!f || !work) return;
    work.classList.toggle(f.cls, folded);
    if (f.rail) {
      var rail = $(f.rail);
      if (rail) rail.hidden = !folded;
    }
    var btn = $(which === 'tree' ? 'dz-tree-fold' : 'dz-bottom-fold');
    if (btn) btn.setAttribute('aria-expanded', folded ? 'false' : 'true');
    saveLayout();
    if (which !== 'bottom') renderHighlight();
  }

  function isFolded(which) {
    var f = FOLD[which], work = $('dz-work');
    return !!(f && work && work.classList.contains(f.cls));
  }

  function bindFold(which) {
    var f = FOLD[which];
    var btn = $(which === 'tree' ? 'dz-tree-fold' : 'dz-bottom-fold');
    if (btn) btn.addEventListener('click', function () { setFold(which, !isFolded(which)); });
    if (f.rail) {
      var rail = $(f.rail);
      if (rail) rail.addEventListener('click', function () { setFold(which, false); });
    }
  }

  // ---------- 分栏尺寸 ----------

  var LAYOUT_KEY = 'usd.layout';

  function layoutVars(work) {
    var cs = getComputedStyle(work);
    return {
      tree: parseInt(cs.getPropertyValue('--w-tree'), 10) || 236,
      bottom: parseInt(cs.getPropertyValue('--h-bottom'), 10) || 232
    };
  }

  function saveLayout() {
    try {
      var work = $('dz-work');
      if (!work) return;
      var v = layoutVars(work);
      v.treeFolded = isFolded('tree');
      v.bottomFolded = isFolded('bottom');
      localStorage.setItem(LAYOUT_KEY, JSON.stringify(v));
    } catch (_) {}
  }

  function loadLayout() {
    var v = null;
    try { v = JSON.parse(localStorage.getItem(LAYOUT_KEY) || 'null'); } catch (_) {}
    var work = $('dz-work');
    if (!work) return;
    if (v) {
      if (v.tree) work.style.setProperty('--w-tree', v.tree + 'px');
      if (v.bottom) work.style.setProperty('--h-bottom', v.bottom + 'px');
    }
    setFold('tree', !!(v && v.treeFolded));
    // 第一次进来底部先收着：编辑区给足，需要看输出时点页签自动拉起。
    setFold('bottom', v ? !!v.bottomFolded : true);
  }

  function bindSplitters() {
    var work = $('dz-work');
    if (!work) return;
    document.querySelectorAll('.dz-vsplit, .dz-hsplit').forEach(function (bar) {
      bar.addEventListener('pointerdown', function (ev) {
        ev.preventDefault();
        var which = bar.dataset.split;
        var start = layoutVars(work);
        var x0 = ev.clientX, y0 = ev.clientY;
        var owner = bar;
        try { bar.setPointerCapture(ev.pointerId); } catch (_) {}
        bar.classList.add('dragging');
        document.body.classList.add('dz-resizing');

        function move(e) {
          if (which === 'tree') {
            var w = Math.max(150, Math.min(520, start.tree + (e.clientX - x0)));
            work.style.setProperty('--w-tree', w + 'px');
            if (isFolded('tree')) setFold('tree', false);
          } else {
            var h = Math.max(120, Math.min(window.innerHeight * 0.7, start.bottom - (e.clientY - y0)));
            work.style.setProperty('--h-bottom', h + 'px');
            if (isFolded('bottom')) setFold('bottom', false);
          }
        }
        function up() {
          owner.classList.remove('dragging');
          document.body.classList.remove('dz-resizing');
          document.removeEventListener('pointermove', move);
          document.removeEventListener('pointerup', up);
          saveLayout();
          renderHighlight();
        }
        document.addEventListener('pointermove', move);
        document.addEventListener('pointerup', up);
      });
    });
  }

  function bindUI() {
    var projMenu = $('dz-menu-proj');
    $('dz-menu-proj-btn').addEventListener('click', function (e) {
      e.stopPropagation();
      var open = !projMenu.classList.contains('open');
      projMenu.classList.toggle('open', open);
      $('dz-menu-proj-btn').setAttribute('aria-expanded', open ? 'true' : 'false');
      $('dz-menu-proj-pop').hidden = !open;
    });
    document.addEventListener('click', function (e) {
      if (!projMenu.contains(e.target)) closeProjMenu();
    });
    document.addEventListener('keydown', function (e) {
      if (e.key === 'Escape') closeProjMenu();
    });

    $('dz-proj-list').addEventListener('click', function (ev) {
      var item = ev.target.closest('button[data-key]');
      if (!item) return;
      closeProjMenu();
      openProject(item.getAttribute('data-key'));
    });

    $('dz-ws-new').addEventListener('click', function () { closeProjMenu(); newProject(); });
    $('dz-ws-open').addEventListener('click', function () { closeProjMenu(); openProjectDir(); });
    $('dz-ws-close').addEventListener('click', function () { closeProjMenu(); closeWorkspace(); });
    $('dz-start-new').addEventListener('click', newProject);
    $('dz-start-open').addEventListener('click', openProjectDir);

    $('dz-file-new').addEventListener('click', function () {
      if (!S.unit) { say('先打开一个工程', true); return; }
      ask('新建文件', [{ key: 'path', label: '相对路径', placeholder: 'internal/util.go' }]).then(function (v) {
        if (!v || !v.path.trim()) return;
        post('/file', { ws: S.ws, unit: S.unit, op: 'new', path: v.path.trim() })
          .then(function () { return reloadTree().then(function () { openFile(v.path.trim()); }); })
          .catch(function (e) { say(e.message, true); });
      });
    });

    $('dz-run').addEventListener('click', function () { doRun(false); });
    $('dz-debug').addEventListener('click', doDebug);
    $('dz-stop').addEventListener('click', stopEverything);
    $('dz-run-panel').addEventListener('click', function () { doRun(false); });
    $('dz-debug-panel').addEventListener('click', doDebug);
    $('dz-dbg-pause').addEventListener('click', function () { debugAction('pause'); });

    // 控制台页签：插件输出 / 调试器输出，切换只改可见性，不重新拉数据。
    var consTabs = $('dz-cons-tabs');
    if (consTabs) {
      consTabs.querySelectorAll('[data-con]').forEach(function (b) {
        b.addEventListener('click', function () {
          S.con = b.dataset.con;
          consTabs.querySelectorAll('[data-con]').forEach(function (x) { x.classList.toggle('on', x === b); });
          $('dz-proc-log').hidden = S.con !== 'proc';
          $('dz-dbg-log').hidden = S.con !== 'dbg';
        });
      });
      var clearBtn = $('dz-cons-clear');
      if (clearBtn) {
        clearBtn.addEventListener('click', function () {
          var cur = S.dbg || {};
          var list = S.con === 'proc' ? (cur.proc || []) : (cur.dbg || []);
          var last = list.length ? list[list.length - 1].seq : 0;
          S.conClear[S.con] = Math.max(S.conClear[S.con], last);
          renderConsoles(cur);
        });
      }
    }
    $('dz-stop-panel').addEventListener('click', stopEverything);
    $('dz-dbg-start').addEventListener('click', doDebug);
    $('dz-dbg-continue').addEventListener('click', function () { debugAction('continue'); });
    $('dz-dbg-next').addEventListener('click', function () { debugAction('next'); });
    $('dz-dbg-in').addEventListener('click', function () { debugAction('step'); });
    $('dz-dbg-stepout').addEventListener('click', function () { debugAction('out'); });
    $('dz-dbg-stop').addEventListener('click', function () { debugAction('stop'); });
    // 行号点一下就是断点：IDE 里最常用的一次点击，不该藏在菜单里。
    $('dz-gutter').addEventListener('click', function (ev) {
      var ln = ev.target.closest('.ln');
      var t = activeTab();
      if (!ln || !t) return;
      toggleBreakpoint(t.path, Number(ln.dataset.line));
    });
    $('dz-run-reload').addEventListener('click', function () {
      var f = $('dz-run-frame');
      if (f && f.src) { f.src = f.src.split('#')[0]; }
    });
    $('dz-run-open').addEventListener('click', function () {
      var u = $('dz-run-url').textContent;
      if (u) window.open(u, '_blank');
    });
    bindFold('tree');
    bindFold('bottom');
    bindSplitters();
    $('dz-issue-btn').addEventListener('click', function () { showPanel('problems'); });
    $('dz-build').addEventListener('click', doBuild);
    $('dz-publish').addEventListener('click', doPublish);
    $('dz-install').addEventListener('click', doInstall);
    $('dz-probe-run').addEventListener('click', runProbe);
    $('dz-op').addEventListener('change', function () { fillArgs(this.value); });

    // 顶栏「环境」：按需展开的详情面板，默认收起，不占编辑区。
    var envPop = $('dz-env-pop'), envToggle = $('dz-env-toggle');
    function setEnvPop(open) {
      if (!envPop || !envToggle) return;
      envPop.hidden = !open;
      envToggle.setAttribute('aria-expanded', open ? 'true' : 'false');
      envToggle.classList.toggle('on', !!open);
    }
    envToggle.addEventListener('click', function (ev) {
      ev.stopPropagation();
      setEnvPop(envPop.hidden);
    });
    $('dz-env-close').addEventListener('click', function () { setEnvPop(false); });
    document.addEventListener('click', function (ev) {
      if (envPop.hidden) return;
      if (envPop.contains(ev.target) || envToggle.contains(ev.target)) return;
      setEnvPop(false);
    });
    document.addEventListener('keydown', function (ev) {
      if (ev.key === 'Escape' && !envPop.hidden) setEnvPop(false);
    });

    document.querySelectorAll('#dz-pg-tabs button[data-pp], #dz-btabs button[data-p]').forEach(function (b) {
      b.addEventListener('click', function () {
        var name = b.dataset.pp || b.dataset.p;
        showPanel(name);
        if (name === 'manifest') renderManifest();
        if (name === 'probe') renderProbeOps();
        if (name === 'caps') renderCaps();
        if (name === 'run') refreshRun();
        if (name === 'debug') refreshDebug();
      });
    });

    window.addEventListener('resize', closeCompletion);
    // 外部工具（编辑器 / git / 脚本）改了磁盘时，切回窗口就问一句用哪份。
    window.addEventListener('focus', function () { checkDisk(); });
    document.addEventListener('visibilitychange', function () {
      if (!document.hidden) checkDisk();
    });
  }

  // ---------- 启动 ----------

  bindUI();
  bindEditor();
  loadLayout();
  syncPanes();
  // 首屏静态文案先换一遍；之后每个局部重绘都由观察器补一遍。
  T.apply(root);
  window.addEventListener('DOMContentLoaded', function () { T.apply(root); });
  if (window.MutationObserver) {
    var tick = 0;
    new MutationObserver(function () {
      if (tick) return;
      tick = window.requestAnimationFrame(function () { tick = 0; T.apply(root); });
    }).observe(root, {
      childList: true, subtree: true, characterData: true,
      attributes: true, attributeFilter: ['title', 'placeholder', 'aria-label']
    });
  }
  // 右栏开着「信息」时每两秒对一次清单的修改时间：改了磁盘就自己重读。
  setInterval(watchManifest, 2000);
  if (!$('dz-problems').innerHTML) $('dz-problems').innerHTML = '<div class="dz-empty">没有问题</div>';
  refresh(false).then(function () {
    renderProbeOps();
    if (S.state && S.state.boot_error) say('示例工程创建失败: ' + S.state.boot_error, true);
  });
})();