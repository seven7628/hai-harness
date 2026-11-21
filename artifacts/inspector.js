/* inspector.js —— 预览页内的选区 Inspector（V2 §7 / §14.2 / §14.9，P4）。
 *
 * 由预览宿主同源下发（/__inspector.js），由注入器写进 <head>：
 *   <script src="/__inspector.js?nonce=…" data-artifact="…" data-version="…" data-src-base="…">
 *
 * 三条不改的纪律：
 *  1. **引用模式默认关**（§14.9 v2.6 修正）。预览页首先是"能用的页面"：链接、按钮、
 *     表单、页面内 tab 都必须可点。只有收到 inspector_enable 才开始拦截手势。
 *  2. **不改页面样式**：高亮全部画在 Shadow DOM 覆盖层里（position:fixed + pointer-events:none），
 *     不写页面元素的 style、不加 class、不注入全局 CSS。
 *  3. **消息只走一个出口**：顶层文档有 CDP binding（window.__HAI_BINDING__）就用它，
 *     否则 window.parent.postMessage。信封固定 {v,type,seq,payload}（§7.3），只增字段。
 *
 * 手势优先级（§14.9 写死的三分支，一次拖拽绝不弹两个 chip）：
 *   mousedown → 有非折叠 Range ？ → text
 *            → 位移 > 4px ？      → 框选（完全包含 / Alt=相交，>20 拒绝）
 *            → 否则               → 单击（语义提升 → element；Shift 追加 / Alt 层叠）
 */
(function () {
  'use strict';

  if (window.__HAI_INSPECTOR_INSTALLED__) {
    return; // 同一页面被注入两次（例如宿主重复注入）时只装一次
  }
  window.__HAI_INSPECTOR_INSTALLED__ = true;

  var PROTOCOL_VERSION = 1;
  var DRAG_THRESHOLD = 4; // px：小于它算单击（手抖不算拖拽）
  var MAX_ELEMENTS = 20; // 选择时上限：超出**拒绝**并提示（不静默截断，§14.9）
  var MAX_OUTER_HTML = 2048; // 单引用 payload ≤2KB
  var MAX_TEXT = 300; // 文本引用 ≤300 字
  var HOVER_MIN_INTERVAL = 16; // hover 节流 16ms（§7.2）
  var SELECTION_MIN_INTERVAL = 100; // selection_changed 节流 100ms

  // ——————————————————————— 配置（宿主注入的属性 → window.__HAI_ARTIFACT__） ———————————————————————

  var cfg = window.__HAI_ARTIFACT__ || {};
  (function readOwnScript() {
    // 宿主不在页面里写内联脚本（页面可能自带 CSP），所以身份全部来自自己的 script 标签。
    var s = document.currentScript;
    if (!s || !s.dataset) {
      return;
    }
    if (!cfg.artifactId) {
      cfg.artifactId = s.dataset.artifact || '';
    }
    if (!cfg.version) {
      cfg.version = parseInt(s.dataset.version || '0', 10) || 0;
    }
    if (!cfg.srcBase) {
      cfg.srcBase = s.dataset.srcBase || '';
    }
    if (!cfg.nonce) {
      try {
        cfg.nonce = new URL(s.src, location.href).searchParams.get('nonce') || '';
      } catch (e) {
        cfg.nonce = ''; // 老引擎没有 URL 构造器：nonce 只用于握手比对，缺了不影响选区
      }
    }
  })();
  window.__HAI_ARTIFACT__ = cfg;

  // ——————————————————————————————— 状态 ———————————————————————————————

  var state = {
    enabled: false, // 引用模式（不持久化：切标签/刷新回到可交互）
    seq: 0,
    pointer: null,
    hover: null, // 当前悬停的元素
    selected: [], // 当前引用集合（元素数组）
    selectedKind: '', // element / elements / text / region
    lastHoverAt: 0,
    lastSelectionAt: 0
  };

  // ————————————————————— 覆盖层（Shadow DOM，不碰页面样式） —————————————————————
  //
  // 为什么必须 shadow：页面的 `div { border: … }` 之类的全局规则会把覆盖层画歪；
  // 用 closed shadow root 还能让页面脚本查不到它（既不被选中，也不会被误删）。

  var overlay = null;

  function ensureOverlay() {
    if (overlay) {
      return overlay;
    }
    var host = document.createElement('div');
    host.setAttribute('data-hai-inspector-overlay', '');
    // 宿主 div 本身也不能被选中或影响布局。
    host.style.cssText = 'all:initial;position:fixed;left:0;top:0;width:0;height:0;pointer-events:none;z-index:2147483647;';
    var root;
    try {
      root = host.attachShadow ? host.attachShadow({ mode: 'closed' }) : null;
    } catch (e) {
      root = null; // 极端环境（旧 WebView）退化成 light DOM：样式已用内联，不会污染页面
    }
    var box = document.createElement('div');
    box.style.cssText = 'position:fixed;left:0;top:0;width:0;height:0;pointer-events:none;';
    if (root) {
      var style = document.createElement('style');
      style.textContent = [
        '.hover{position:fixed;pointer-events:none;box-sizing:border-box;',
        'outline:1px solid #4c9ffe;outline-offset:-1px;background:rgba(76,159,254,.10);border-radius:2px;}',
        '.sel{position:fixed;pointer-events:none;box-sizing:border-box;',
        'outline:1px solid #2f7bd6;outline-offset:-1px;background:rgba(47,123,214,.14);border-radius:2px;}',
        '.marquee{position:fixed;pointer-events:none;box-sizing:border-box;',
        'border:1px dashed #2f7bd6;background:rgba(47,123,214,.08);}',
        '.tag{position:fixed;pointer-events:none;font:11px/16px ui-monospace,SFMono-Regular,Menlo,monospace;',
        'color:#fff;background:#2f7bd6;padding:0 4px;border-radius:3px;white-space:nowrap;}'
      ].join('');
      root.appendChild(style);
      root.appendChild(box);
    } else {
      box.appendChild(document.createElement('div'));
    }
    document.documentElement.appendChild(host);
    overlay = { host: host, root: root, box: box, marks: [] };
    return overlay;
  }

  function clearMarks() {
    if (!overlay) {
      return;
    }
    var box = overlay.box;
    while (box.firstChild) {
      box.removeChild(box.firstChild);
    }
    overlay.marks = [];
  }

  function makeMark(className, rect) {
    var o = ensureOverlay();
    var el = document.createElement('div');
    el.className = className;
    el.style.left = Math.round(rect.left) + 'px';
    el.style.top = Math.round(rect.top) + 'px';
    el.style.width = Math.max(0, Math.round(rect.width)) + 'px';
    el.style.height = Math.max(0, Math.round(rect.height)) + 'px';
    o.box.appendChild(el);
    o.marks.push(el);
    return el;
  }

  function labelFor(el) {
    var stamp = el.getAttribute && el.getAttribute('data-src');
    var tag = (el.tagName || '').toLowerCase();
    return stamp ? tag + ' · ' + stamp : tag;
  }

  function rectOf(el) {
    var r = el.getBoundingClientRect();
    return { left: r.left, top: r.top, width: r.width, height: r.height };
  }

  function drawSelection() {
    clearMarks();
    for (var i = 0; i < state.selected.length; i++) {
      makeMark('sel', rectOf(state.selected[i]));
    }
    if (state.selected.length === 1) {
      var r = state.selected[0].getBoundingClientRect();
      var tag = makeMark('tag', { left: r.left, top: Math.max(0, r.top - 18), width: 0, height: 18 });
      tag.textContent = labelFor(state.selected[0]);
    }
  }

  function drawHover(el) {
    clearMarks();
    if (el) {
      makeMark('hover', rectOf(el));
    }
    for (var i = 0; i < state.selected.length; i++) {
      makeMark('sel', rectOf(state.selected[i]));
    }
  }

  // ————————————————————————— 上报（唯一出口） —————————————————————————

  function send(type, payload) {
    var msg = { v: PROTOCOL_VERSION, type: type, seq: ++state.seq, payload: payload || {} };
    var json;
    try {
      json = JSON.stringify(msg);
    } catch (e) {
      return; // 循环引用之类：宁可丢一条消息，也不要让页面抛异常
    }
    // ⓪ 同源 HTTP 上报（S1 的默认通道）：宿主是本地预览服务，页面与它同源。
    //
    // 为什么不让宿主用 CDP binding 就够了：binding 要在视图上 `exposeBinding`，而我们的
    // WebContentsView 是通用池（同一套代码也承载 file:// 预览/外部页面）；HTTP 上报只依赖
    // "这一页是预览宿主发的"，没有额外装配。凭据就是这条文档路径的视图 Cookie。
    // 复用 location.pathname（**文档自己的**已验签路径）+ 专用请求头，不新开路由。
    if (typeof fetch === 'function' && window.location && window.location.protocol === 'http:') {
      try {
        fetch(window.location.pathname, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json', 'X-Hai-Selection': '1' },
          body: json,
          // keepalive：用户点完就切标签/关面板时，这条消息仍要发出去。
          keepalive: true
        }).catch(function () {
          /* 宿主不在（页面被另存后本地打开）→ 静默丢弃，不打扰页面 */
        });
        return;
      } catch (e) {
        /* fetch 被 CSP/沙箱拦 → 落到下面的 binding/postMessage */
      }
    }
    // ① 顶层文档 + CDP binding：CDP 的 exposeBinding 只在主帧上，这条路最省一次序列化往返。
    if (typeof window.__HAI_BINDING__ === 'function') {
      try {
        window.__HAI_BINDING__(json);
        return;
      } catch (e) {
        /* binding 抛错（宿主已断开）→ 退到 postMessage */
      }
    }
    // ② 其余情况：交给父窗口（隔离视图里的 iframe）。
    try {
      window.parent.postMessage(msg, '*');
    } catch (e) {
      /* 没有父窗口可发（顶层且无 binding）：消息丢弃，宿主下次 enable 会重新握手 */
    }
  }

  function basePayload() {
    return {
      artifactId: cfg.artifactId || '',
      version: cfg.version || 0,
      srcBase: cfg.srcBase || '',
      nonce: cfg.nonce || ''
    };
  }

  function clipText(s) {
    var t = String(s || '')
      .replace(/\s+/g, ' ')
      .trim();
    if (t.length > MAX_TEXT) {
      return { text: t.slice(0, MAX_TEXT), truncated: true };
    }
    return { text: t, truncated: false };
  }

  function clipHTML(s) {
    var t = String(s || '');
    if (t.length > MAX_OUTER_HTML) {
      return { html: t.slice(0, MAX_OUTER_HTML), truncated: true };
    }
    return { html: t, truncated: false };
  }

  // ————————————————————— 语义提升（§14.2，不改变原始命中点） —————————————————————
  //
  // 用户点的是 `<span>` 里的文字，想引用的通常是它所在的那张卡片。规则：
  // 在 div/span 且"没有背景、没有内边距、没有 data-component"时上溯一层；
  // 遇到 button/li/a/[data-component] 或带背景/内边距的容器就停。

  var STOP_TAGS = {
    BUTTON: 1, LI: 1, A: 1, INPUT: 1, TEXTAREA: 1, SELECT: 1, LABEL: 1,
    IMG: 1, SVG: 1, CANVAS: 1, VIDEO: 1, IFRAME: 1, TABLE: 1, TR: 1, TD: 1,
    H1: 1, H2: 1, H3: 1, H4: 1, H5: 1, H6: 1, P: 1, CODE: 1, PRE: 1
  };

  function hasVisual(style) {
    if (!style) {
      return false;
    }
    var bg = style.backgroundColor || '';
    if (bg && bg !== 'transparent' && bg !== 'rgba(0, 0, 0, 0)') {
      return true;
    }
    if (style.backgroundImage && style.backgroundImage !== 'none') {
      return true;
    }
    if (style.borderTopWidth && parseFloat(style.borderTopWidth) > 0) {
      return true;
    }
    var pads = ['paddingTop', 'paddingRight', 'paddingBottom', 'paddingLeft'];
    for (var i = 0; i < pads.length; i++) {
      if (parseFloat(style[pads[i]] || '0') > 0) {
        return true;
      }
    }
    return false;
  }

  function isLayoutWrapper(el) {
    if (!el || el.nodeType !== 1) {
      return false;
    }
    var tag = el.tagName;
    if (tag !== 'DIV' && tag !== 'SPAN') {
      return false; // 只对 div/span 做"纯布局包装"跳过（§14.2 的默认口径）
    }
    if (el.hasAttribute('data-component') || el.hasAttribute('data-src')) {
      return false;
    }
    try {
      return !hasVisual(getComputedStyle(el));
    } catch (e) {
      return false;
    }
  }

  function promote(el) {
    var cur = el;
    var guard = 0;
    while (cur && guard++ < 8) {
      if (STOP_TAGS[cur.tagName] || cur.hasAttribute('data-component')) {
        break;
      }
      if (!isLayoutWrapper(cur)) {
        break;
      }
      var up = cur.parentElement;
      // 上溯到 body/html 就停：提升的终点是"内容块"，把整页当成引用没有意义。
      if (!up || up === document.body || up === document.documentElement) {
        break;
      }
      cur = up;
    }
    return cur || el;
  }

  // ————————————————————————— 选择器与引用 —————————————————————————

  function cssPath(el) {
    if (!el || el.nodeType !== 1) {
      return '';
    }
    if (el.id) {
      return '#' + cssEscape(el.id);
    }
    var parts = [];
    var cur = el;
    while (cur && cur.nodeType === 1 && cur !== document.documentElement && parts.length < 6) {
      var seg = cur.tagName.toLowerCase();
      var parent = cur.parentElement;
      if (parent) {
        var same = 0;
        var idx = 0;
        for (var i = 0; i < parent.children.length; i++) {
          var child = parent.children[i];
          if (child.tagName === cur.tagName) {
            same++;
            if (child === cur) {
              idx = same;
            }
          }
        }
        if (same > 1) {
          seg += ':nth-of-type(' + idx + ')';
        }
      }
      parts.unshift(seg);
      if (cur.id) {
        parts[0] = '#' + cssEscape(cur.id);
        break;
      }
      cur = cur.parentElement;
    }
    return parts.join(' > ');
  }

  function cssEscape(s) {
    if (window.CSS && CSS.escape) {
      return CSS.escape(s);
    }
    return String(s).replace(/[^a-zA-Z0-9_-]/g, '\\$&');
  }

  function elementRef(el, leaf) {
    var text = clipText(el.textContent);
    var html = clipHTML(el.outerHTML);
    return {
      kind: 'element',
      selector: cssPath(el),
      tag: (el.tagName || '').toLowerCase(),
      dataSrc: el.getAttribute ? el.getAttribute('data-src') || '' : '',
      dataNid: el.getAttribute ? el.getAttribute('data-nid') || '' : '',
      text: text.text,
      textTruncated: text.truncated,
      outerHtml: html.html,
      htmlTruncated: html.truncated,
      rect: rectOf(el),
      leafSelector: leaf && leaf !== el ? cssPath(leaf) : '',
      artifactId: cfg.artifactId || '',
      version: cfg.version || 0
    };
  }

  function reportSelection(kind, refs, extra) {
    var now = Date.now();
    if (kind !== 'element' && kind !== 'text' && now - state.lastSelectionAt < SELECTION_MIN_INTERVAL) {
      return; // 节流：框选过程里的连续更新不需要每帧上报
    }
    state.lastSelectionAt = now;
    state.selectedKind = kind;
    var payload = basePayload();
    payload.kind = kind;
    payload.refs = refs;
    if (extra) {
      for (var k in extra) {
        if (Object.prototype.hasOwnProperty.call(extra, k)) {
          payload[k] = extra[k];
        }
      }
    }
    send('selection_changed', payload);
  }

  // ————————————————————————— 手势 —————————————————————————

  function currentRange() {
    try {
      var sel = window.getSelection();
      if (!sel || sel.rangeCount === 0 || sel.isCollapsed) {
        return null;
      }
      var range = sel.getRangeAt(0);
      if (!range || range.collapsed) {
        return null;
      }
      return range;
    } catch (e) {
      return null;
    }
  }

  // 可滚动容器上的拖拽优先让页面滚动（§14.9）——否则"框选"会把长列表彻底锁死。
  function scrollableAncestor(el) {
    var cur = el;
    while (cur && cur.nodeType === 1) {
      try {
        var cs = getComputedStyle(cur);
        var oy = cs.overflowY;
        if ((oy === 'auto' || oy === 'scroll') && cur.scrollHeight > cur.clientHeight + 4) {
          return cur;
        }
      } catch (e) {
        return null;
      }
      cur = cur.parentElement;
    }
    return null;
  }

  function hitTarget(ev) {
    var el = ev.target;
    if (!el || el.nodeType !== 1 || el === overlayHost()) {
      return null;
    }
    return el;
  }

  function overlayHost() {
    return overlay ? overlay.host : null;
  }

  function onMouseDown(ev) {
    if (!state.enabled || ev.button !== 0) {
      return;
    }
    var range = currentRange();
    if (range) {
      // 分支 1：已有非折叠 Range → 文本选区。此路径绝不触发框选/单击。
      state.pointer = { mode: 'text', x: ev.clientX, y: ev.clientY };
      return;
    }
    var el = hitTarget(ev);
    var mode = 'click';
    if (!ev.altKey && scrollableAncestor(el)) {
      mode = 'native'; // 让页面自己滚动，不拦截
    }
    state.pointer = {
      mode: mode,
      x: ev.clientX,
      y: ev.clientY,
      moved: false,
      target: el,
      alt: !!ev.altKey,
      shift: !!ev.shiftKey
    };
    if (mode !== 'native') {
      // 拦住原生文本选择/图片拖拽：引用模式下的拖拽属于框选。
      ev.preventDefault();
      if (window.getSelection) {
        // 不主动清空用户可能正在看的选区（只在本分支里没有 Range 才会到这）
        try {
          window.getSelection().removeAllRanges();
        } catch (e) {
          /* 忽略 */
        }
      }
    }
  }

  function onMouseMove(ev) {
    if (!state.enabled) {
      return;
    }
    var p = state.pointer;
    if (p && p.mode !== 'native' && p.mode !== 'text') {
      if (!p.moved && Math.abs(ev.clientX - p.x) + Math.abs(ev.clientY - p.y) > DRAG_THRESHOLD) {
        p.moved = true;
        p.mode = 'drag';
      }
      if (p.moved) {
        ev.preventDefault();
        clearMarks();
        var rect = dragRect(p, ev);
        makeMark('marquee', { left: rect.left, top: rect.top, width: rect.width, height: rect.height });
        return;
      }
    }
    // hover 高亮（节流 16ms）
    var now = Date.now();
    if (now - state.lastHoverAt < HOVER_MIN_INTERVAL) {
      return;
    }
    state.lastHoverAt = now;
    var el = hitTarget(ev);
    if (el && el !== state.hover) {
      state.hover = el;
      drawHover(promote(el));
      var r = rectOf(el);
      var payload = basePayload();
      payload.selector = cssPath(el);
      payload.tag = (el.tagName || '').toLowerCase();
      payload.rect = r;
      send('hover', payload);
    }
  }

  function dragRect(p, ev) {
    var left = Math.min(p.x, ev.clientX);
    var top = Math.min(p.y, ev.clientY);
    return {
      left: left,
      top: top,
      width: Math.abs(ev.clientX - p.x),
      height: Math.abs(ev.clientY - p.y),
      right: Math.max(p.x, ev.clientX),
      bottom: Math.max(p.y, ev.clientY)
    };
  }

  function onMouseUp(ev) {
    if (!state.enabled) {
      return;
    }
    var p = state.pointer;
    state.pointer = null;
    if (!p) {
      return;
    }
    if (p.mode === 'text') {
      handleText();
      return;
    }
    if (p.mode === 'native') {
      return;
    }
    if (p.mode === 'drag') {
      ev.preventDefault();
      handleRegion(dragRect(p, ev), p.alt);
      return;
    }
    var el = hitTarget(ev) || p.target;
    if (!el) {
      return;
    }
    handleClick(el, p.shift || ev.shiftKey, p.alt || ev.altKey);
  }

  function onKeyDown(ev) {
    if (!state.enabled) {
      return;
    }
    if (ev.key === 'Escape') {
      clearSelection();
      setEnabled(false);
      send('inspector_disabled', basePayload());
    }
  }

  // 引用模式下点链接不该跳走：捕获阶段吞掉 click（mousedown 已经把意图拿走了）。
  function onClick(ev) {
    if (!state.enabled) {
      return;
    }
    ev.preventDefault();
    ev.stopPropagation();
  }

  function onDragStart(ev) {
    if (state.enabled) {
      ev.preventDefault();
    }
  }

  // ————————————————————————— 三个手势分支的实现 —————————————————————————

  function handleText() {
    var sel = window.getSelection();
    if (!sel || sel.rangeCount === 0) {
      return;
    }
    var range = sel.getRangeAt(0);
    var text = String(range.toString() || '');
    if (!text.trim()) {
      return;
    }
    var node = range.startContainer;
    var el = node && node.nodeType === 1 ? node : node && node.parentElement;
    var clipped = clipText(text);
    var ref = {
      kind: 'text',
      selector: el ? cssPath(el) : '',
      tag: el ? (el.tagName || '').toLowerCase() : '',
      dataSrc: el && el.getAttribute ? el.getAttribute('data-src') || '' : '',
      text: clipped.text,
      textTruncated: clipped.truncated,
      range: { start: range.startOffset, end: range.endOffset },
      rect: el ? rectOf(el) : { left: 0, top: 0, width: 0, height: 0 },
      artifactId: cfg.artifactId || '',
      version: cfg.version || 0
    };
    state.selected = el ? [el] : [];
    drawSelection();
    reportSelection('text', [ref], { text: clipped.text, textTruncated: clipped.truncated });
  }

  function visible(el) {
    if (!el || el.nodeType !== 1) {
      return false;
    }
    if (el === overlayHost() || el === document.documentElement || el === document.body) {
      return false;
    }
    var r = el.getBoundingClientRect();
    if (r.width <= 0 || r.height <= 0) {
      return false;
    }
    try {
      var cs = getComputedStyle(el);
      if (cs.visibility === 'hidden' || cs.display === 'none') {
        return false;
      }
    } catch (e) {
      return false;
    }
    return true;
  }

  function hitsInRect(rect, intersect) {
    var all = document.body ? document.body.getElementsByTagName('*') : [];
    var out = [];
    for (var i = 0; i < all.length; i++) {
      var el = all[i];
      if (!visible(el)) {
        continue;
      }
      var r = el.getBoundingClientRect();
      var inside = intersect
        ? !(r.right < rect.left || r.left > rect.right || r.bottom < rect.top || r.top > rect.bottom)
        : r.left >= rect.left && r.right <= rect.right && r.top >= rect.top && r.bottom <= rect.bottom;
      if (inside) {
        out.push(el);
        // 早退：命中的元素远多于上限时，后面只会得出同一个"拒绝"结论，
        // 没必要把整页（可能几万个节点）量一遍布局。
        if (out.length > MAX_ELEMENTS * 20) {
          break;
        }
      }
    }
    return out;
  }

  function dropAncestors(els) {
    var set = [];
    for (var i = 0; i < els.length; i++) {
      var el = els[i];
      var isAncestor = false;
      for (var j = 0; j < els.length; j++) {
        if (i !== j && el !== els[j] && el.contains(els[j])) {
          isAncestor = true;
          break;
        }
      }
      if (!isAncestor) {
        set.push(el);
      }
    }
    return set;
  }

  function handleRegion(rect, intersect) {
    if (rect.width <= 0 || rect.height <= 0) {
      return;
    }
    var hits = hitsInRect(rect, intersect);
    var leaves = dropAncestors(hits);
    if (leaves.length > MAX_ELEMENTS) {
      // 超出**拒绝**而不是截断：截断后的引用于用户看到的高亮不一致，比拒绝更糟（§14.9）。
      send('selection_rejected', {
        reason: 'too_many',
        count: leaves.length,
        limit: MAX_ELEMENTS,
        artifactId: cfg.artifactId || '',
        version: cfg.version || 0
      });
      return;
    }
    if (leaves.length === 0) {
      // 无 DOM 可引用（canvas / 跨域 iframe / closed shadow）→ 区域引用（§14.9 第 5 条）。
      clearMarks();
      makeMark('marquee', rect);
      state.selected = [];
      var regionRef = {
        kind: 'region',
        rect: { left: rect.left, top: rect.top, width: rect.width, height: rect.height },
        selector: '',
        artifactId: cfg.artifactId || '',
        version: cfg.version || 0
      };
      reportSelection('region', [regionRef], {});
      return;
    }
    state.selected = leaves;
    drawSelection();
    var refs = [];
    for (var i = 0; i < leaves.length; i++) {
      refs.push(elementRef(leaves[i], leaves[i]));
    }
    reportSelection('elements', refs, {
      mode: intersect ? 'intersect' : 'contain',
      count: refs.length
    });
  }

  function handleClick(el, shift, alt) {
    var target = alt ? scopeCycle(el) : promote(el);
    if (!target) {
      return;
    }
    if (shift) {
      // 追加（≤20：选择时按 20 拒绝，发送时才按 8 替换，两者不是同一层）
      if (state.selected.indexOf(target) === -1) {
        if (state.selected.length >= MAX_ELEMENTS) {
          send('selection_rejected', {
            reason: 'too_many',
            count: state.selected.length + 1,
            limit: MAX_ELEMENTS,
            artifactId: cfg.artifactId || '',
            version: cfg.version || 0
          });
          return;
        }
        state.selected = state.selected.concat([target]);
      }
      state.selectedKind = 'elements';
    } else {
      state.selected = [target];
      state.selectedKind = 'element';
    }
    drawSelection();
    var refs = [];
    for (var i = 0; i < state.selected.length; i++) {
      refs.push(elementRef(state.selected[i], state.selected[i]));
    }
    reportSelection(state.selected.length > 1 ? 'elements' : 'element', refs, {
      count: refs.length,
      stack: alt
    });
  }

  // Alt+单击：同一点上轮换层叠节点（§14.9 第 3 条）。每点一次取下一层。
  var stackCursor = 0;
  function scopeCycle(el) {
    var stack = [];
    try {
      stack = document.elementsFromPoint(
        el.getBoundingClientRect().left + 1,
        el.getBoundingClientRect().top + 1
      ) || [];
    } catch (e) {
      stack = [];
    }
    stack = stack.filter(function (e) {
      return e !== overlayHost() && visible(e);
    });
    if (stack.length === 0) {
      return el;
    }
    stackCursor = (stackCursor + 1) % stack.length;
    return stack[stackCursor];
  }

  // ————————————————————————— 模式开关 —————————————————————————

  function setEnabled(on) {
    if (state.enabled === on) {
      return;
    }
    state.enabled = on;
    if (!on) {
      state.pointer = null;
      state.hover = null;
      clearMarks();
      try {
        document.documentElement.style.cursor = '';
      } catch (e) {
        /* 忽略 */
      }
    } else {
      ensureOverlay();
      try {
        document.documentElement.style.cursor = 'crosshair';
      } catch (e) {
        /* 忽略 */
      }
    }
  }

  function clearSelection() {
    state.selected = [];
    state.selectedKind = '';
    clearMarks();
    // 清空也是一次"选区变化"（kind:'none' + 空 refs），不另造一个只在页面侧存在的
    // 消息类型：宿主/前端只需要认识 selection_changed 一条。
    var payload = basePayload();
    payload.kind = 'none';
    payload.refs = [];
    send('selection_changed', payload);
  }

  // ————————————————————————— 事件接线 —————————————————————————
  //
  // 全部挂在 capture 阶段，但**只在 enabled 时**做拦截：引用模式关掉之后页面必须
  // 完全回到"能点的样子"（这也是不用 `pointer-events` 覆盖层的原因）。

  // 运行时报错上报（§15 自检的采集端）：与选区同一条 send() 通道、同一个请求头，
  // 所以鉴权与节流策略天然一致。**只报错不接管**：不 preventDefault、不改页面行为。
  window.addEventListener('error', function (e) {
    try {
      send('runtime_error', {
        artifactId: cfg.artifactId || '',
        version: cfg.version || 0,
        kind: 'error',
        message: String((e && e.message) || 'script error'),
        source: String((e && e.filename) || ''),
        line: Number((e && e.lineno) || 0),
        column: Number((e && e.colno) || 0)
      });
    } catch (_) { /* 上报失败不能影响页面自己的报错处理 */ }
  }, true);
  window.addEventListener('unhandledrejection', function (e) {
    try {
      var r = e && e.reason;
      send('runtime_error', {
        artifactId: cfg.artifactId || '',
        version: cfg.version || 0,
        kind: 'unhandledrejection',
        message: String((r && (r.message || r)) || 'unhandled rejection')
      });
    } catch (_) { /* 同上 */ }
  });

  var passive = { capture: true, passive: false };
  document.addEventListener('mousedown', onMouseDown, passive);
  document.addEventListener('mousemove', onMouseMove, passive);
  document.addEventListener('mouseup', onMouseUp, passive);
  document.addEventListener('click', onClick, true);
  document.addEventListener('dragstart', onDragStart, true);
  document.addEventListener('keydown', onKeyDown, true);

  window.addEventListener('message', function (ev) {
    var d = ev.data;
    if (!d || typeof d !== 'object' || typeof d.type !== 'string') {
      return;
    }
    switch (d.type) {
      case 'inspector_enable':
        setEnabled(true);
        send('inspector_enabled', basePayload());
        break;
      case 'inspector_disable':
        setEnabled(false);
        send('inspector_disabled', basePayload());
        break;
      case 'highlight':
        drawSelection();
        break;
      case 'clear':
        clearSelection();
        break;
      default:
        break; // 未知 type 静默忽略（§7.3，便于灰度）
    }
  });

  // 给宿主/前端一个直接可用的句柄（省一次 postMessage 往返，也方便本地调试）。
  window.__HAI_INSPECTOR__ = {
    enable: function () {
      setEnabled(true);
    },
    disable: function () {
      setEnabled(false);
    },
    isEnabled: function () {
      return state.enabled;
    },
    clear: clearSelection,
    artifact: cfg,
    version: PROTOCOL_VERSION
  };

  // 装好就握一次手：宿主据此知道"注入生效了"（而不是被页面 CSP 拦了）。
  send('inspector_ready', basePayload());
})();
