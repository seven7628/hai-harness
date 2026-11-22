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
  var DESIGN_MAX = 8; // 设计模式单次最多 8 个元素（§6.7 / §17.12）：设计改稿是"逐处精修"，
  //                     一条消息带 9 个元素时模型只能挑着改，用户看到的就是"少改了两个"
  var MAX_OUTER_HTML = 2048; // 单引用 payload ≤2KB（子预算，§6.2）
  var MAX_TEXT = 300; // 文本引用 ≤300 字
  var MAX_STYLE_VALUE = 64; // 样式值截断（§17.12）：12 个属性 × 64B 才装得进 600B 子预算
  var HOVER_MIN_INTERVAL = 16; // hover 节流 16ms（§7.2）
  var SELECTION_MIN_INTERVAL = 100; // selection_changed 节流 100ms

  // 设计模式带上的样式白名单（§17.12 的 12 个键）。
  //
  // 为什么是这批：它们是"照着眼下的样子改"所必需的最小集合 —— 字号/字重/颜色/背景
  // 决定视觉层级，margin/padding/gap 决定留白，radius/line-height/display/max-width/
  // text-align 决定盒子与排布。全量 computed style 有 300+ 项，带上它一条引用就超 4KB。
  var STYLE_KEYS = [
    'font-size', 'font-weight', 'color', 'background-color', 'margin', 'padding',
    'border-radius', 'line-height', 'display', 'gap', 'max-width', 'text-align'
  ];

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
    // 版本哈希（§6.1）：每条引用都带上，宿主据此判断"用户选的是不是当前这一版"。
    // 必须在 readOwnScript 里读 —— 只有这里 document.currentScript 才指向自己。
    if (!cfg.versionId) {
      cfg.versionId = s.dataset.versionId || '';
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
    design: false, // 设计模式（enabled 的超集：胶囊 + 样式快照 + 8 个元素上限）
    seq: 0,
    pointer: null,
    hover: null, // 当前悬停的元素
    selected: [], // 当前引用集合（元素数组）
    selectedKind: '', // element / elements / text / region
    lastHoverAt: 0,
    lastSelectionAt: 0,
    // 乐观预览的补丁（D2-A）：每条 {el, kind:'text'|'style', prop, prev, next, nodes?}。
    // 它们**不是**页面状态的一部分，而是"还没落盘的改动"，读引用时必须先还原。
    patches: [],
    pristine: false // withPristine 的重入闸（还原期间再读一次不该再还原一次）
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
        // 悬停只给一条极轻的白色引导线，不再用蓝色填充：蓝色实心框会盖住页面本身，
        // 设计模式下真正的主角是"被留出来的那块区域"，不是覆盖层。
        '.hover{position:fixed;pointer-events:none;box-sizing:border-box;',
        'outline:1px solid rgba(255,255,255,.14);outline-offset:-1px;background:transparent;border-radius:2px;z-index:3;}',
        // 选中态不再画蓝框/蓝底：边界由四周的磨砂遮罩自然形成，选区内部必须完全透明，
        // 让用户看到的是原始页面，而不是一层半透明蓝色蒙版。
        '.sel{position:fixed;pointer-events:none;box-sizing:border-box;',
        'outline:0;background:transparent;border-radius:2px;z-index:3;}',
        '.marquee{position:fixed;pointer-events:none;box-sizing:border-box;',
        'border:1px dashed #2f7bd6;background:rgba(47,123,214,.08);}',
        '.tag{position:fixed;pointer-events:none;font:11px/16px ui-monospace,SFMono-Regular,Menlo,monospace;',
        'color:#fff;background:#2f7bd6;padding:0 4px;border-radius:3px;white-space:nowrap;z-index:4;}',
        // 选区聚光（D2-B UX，参考图2）：四块遮罩把选区外压暗+毛玻璃，选区内部完全
        // 透明；**不画蓝底、不画外阴影、不画 1px 框**。边界靠 mask 的 24px 渐变羽化，
        // 而不是 box-shadow —— 阴影会在选区四周留一圈脏边，正是用户明确否掉的形态。
        '.spot{position:fixed;pointer-events:none;z-index:1;',
        'background:rgba(6,7,10,.40);',
        'backdrop-filter:blur(14px) saturate(.78) brightness(.76);',
        '-webkit-backdrop-filter:blur(14px) saturate(.78) brightness(.76);',
        'transition:none;}',
        // 四条边的羽化方向：靠近选区的一侧渐隐，远离选区的一侧保持遮罩。
        '.spot.top{-webkit-mask-image:linear-gradient(to bottom,#000 calc(100% - 24px),transparent);',
        'mask-image:linear-gradient(to bottom,#000 calc(100% - 24px),transparent);}',
        '.spot.bottom{-webkit-mask-image:linear-gradient(to top,#000 calc(100% - 24px),transparent);',
        'mask-image:linear-gradient(to top,#000 calc(100% - 24px),transparent);}',
        '.spot.left{-webkit-mask-image:linear-gradient(to right,#000 calc(100% - 24px),transparent);',
        'mask-image:linear-gradient(to right,#000 calc(100% - 24px),transparent);}',
        '.spot.right{-webkit-mask-image:linear-gradient(to left,#000 calc(100% - 24px),transparent);',
        'mask-image:linear-gradient(to left,#000 calc(100% - 24px),transparent);}',
        // 浅色画板：白色磨砂，而不是把深色页面的黑罩直接盖上去。
        '.spot.light{background:rgba(250,249,246,.34);',
        'backdrop-filter:blur(16px) saturate(.86) brightness(1.03);',
        '-webkit-backdrop-filter:blur(16px) saturate(.86) brightness(1.03);}',
        // 不支持 backdrop-filter 的宿主：用更实的底色保证"选区外变暗"仍成立，但
        // 仍然不引入蓝底/阴影。
        '@supports not ((backdrop-filter:blur(1px)) or (-webkit-backdrop-filter:blur(1px))){',
        '.spot{background:rgba(6,7,10,.62);}.spot.light{background:rgba(250,249,246,.58);}}',
        // 右键菜单：几何/字号/颜色对齐应用内 .ctx-menu（208px / 8px / 28px 行），
        // 不再是一套独立的 236px 大圆角暖色卡片；颜色由 showContextMenu 按 ink/paper 注入。
        '.hai-ctx{position:fixed;width:208px;padding:4px;box-sizing:border-box;',
        'background:var(--ctx-bg);color:var(--ctx-fg);border:1px solid var(--ctx-line);border-radius:8px;',
        'box-shadow:0 12px 32px rgba(0,0,0,.34);',
        'font:12px/1.45 var(--ctx-sans);pointer-events:auto;z-index:2147483647;',
        'animation:hai-ctx-in .1s cubic-bezier(.2,.8,.2,1);transform-origin:top left;}',
        '@keyframes hai-ctx-in{from{opacity:0;transform:translateY(-3px) scale(.985)}to{opacity:1;transform:none}}',
        '.hai-ctx-head{padding:6px 9px 7px;margin-bottom:3px;border-bottom:1px solid var(--ctx-line);',
        'color:var(--ctx-muted);font:10px/1.5 var(--ctx-mono);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;}',
        '.hai-ctx-head b{display:inline-block;max-width:100%;vertical-align:bottom;overflow:hidden;text-overflow:ellipsis;',
        'color:var(--ctx-fg);font:600 10.5px/1.4 var(--ctx-mono);}',
        '.hai-ctx-item{display:flex;align-items:center;gap:9px;width:100%;height:28px;padding:0 9px;',
        'border:0;border-radius:5px;background:transparent;color:var(--ctx-item);font:12px/1 var(--ctx-sans);',
        'text-align:left;cursor:pointer;white-space:nowrap;transition:background .1s ease,color .1s ease;}',
        '.hai-ctx-item:hover,.hai-ctx-item:focus-visible{background:var(--ctx-hover);color:var(--ctx-fg);outline:none;}',
        '.hai-ctx-item:focus-visible{box-shadow:inset 0 0 0 1px var(--ctx-accent-border);}',
        '.hai-ctx-item.primary{background:var(--ctx-accent-weak);color:var(--ctx-accent);font-weight:500;}',
        '.hai-ctx-item.primary:hover,.hai-ctx-item.primary:focus-visible{background:var(--ctx-accent-hover);color:var(--ctx-accent);}',
        '.hai-ctx-item.danger{color:var(--ctx-muted);}',
        '.hai-ctx-item.danger:hover,.hai-ctx-item.danger:focus-visible{color:var(--ctx-danger);}',
        '.hai-ctx-ico{display:grid;place-items:center;width:16px;height:16px;flex:0 0 16px;border-radius:0;',
        'background:transparent;color:var(--ctx-muted);font:500 10.5px/1 var(--ctx-mono);}',
        '.hai-ctx-item.primary .hai-ctx-ico{color:var(--ctx-accent);}',
        '.hai-ctx-key{margin-left:auto;color:var(--ctx-muted);font:9.5px var(--ctx-mono);letter-spacing:.02em;}',
        '.hai-ctx-sep{height:1px;margin:4px 6px;background:var(--ctx-line);}'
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
    // 聚光遮罩单独保留：hover 每次移动都会 clearMarks，如果连遮罩一起删，鼠标一动
    // 聚光就闪一下（而且每帧重建 5 个 fixed 层，长页面会明显掉帧）。选区真正清空时
    // 由 clearSpotlight() 明确收掉。
    for (var i = box.children.length - 1; i >= 0; i--) {
      var child = box.children[i];
      if (child.className && String(child.className).indexOf('spot') === 0) {
        continue;
      }
      box.removeChild(child);
    }
    overlay.marks = [];
  }

  function clearSpotlight() {
    if (!overlay) {
      return;
    }
    var box = overlay.box;
    for (var i = box.children.length - 1; i >= 0; i--) {
      var child = box.children[i];
      if (child.className && String(child.className).indexOf('spot') === 0) {
        box.removeChild(child);
      }
    }
  }

  function makeMark(className, rect) {
    var o = ensureOverlay();
    var el = document.createElement('div');
    el.className = className;
    el.style.left = Math.round(rect.left) + 'px';
    el.style.top = Math.round(rect.top) + 'px';
    // 标签是内容宽度，不能沿用矩形宽度：width:0 时背景只剩 8px，文字会飘在元素上。
    if (className === 'tag') {
      el.style.width = 'auto';
      el.style.height = Math.max(0, Math.round(rect.height)) + 'px';
    } else {
      el.style.width = Math.max(0, Math.round(rect.width)) + 'px';
      el.style.height = Math.max(0, Math.round(rect.height)) + 'px';
    }
    o.box.appendChild(el);
    o.marks.push(el);
    return el;
  }

  function rectOf(el) {
    var r = el.getBoundingClientRect();
    return { left: r.left, top: r.top, width: r.width, height: r.height };
  }

  // pageIsLight 读页面自己的底色，决定遮罩是"暗场压暗"还是"亮场白磨砂"。
  // 不能用应用主题：同一份 artifact 可以在 ink / paper 两种宿主主题下打开，
  // 但被压暗的是页面本身，遮罩必须跟页面走。
  function pageIsLight() {
    try {
      var bg = getComputedStyle(document.body).backgroundColor || '';
      var m = /rgba?\((\d+)[,\s]+(\d+)[,\s]+(\d+)/.exec(bg);
      if (!m) {
        return false;
      }
      var lum = (0.2126 * Number(m[1]) + 0.7152 * Number(m[2]) + 0.0722 * Number(m[3])) / 255;
      return lum > 0.55;
    } catch (e) {
      return false;
    }
  }

  // drawSpotlight 用四块 fixed 遮罩围出当前选区的并集矩形；左右两块加毛玻璃。
  // 为什么不是一块 `box-shadow: 0 0 0 9999px`：backdrop-filter 只能作用在元素自己的
  // 盒子上，一整块会把选中元素也糊掉；四块分开才能做到"左右糊、中间清楚"。
  function drawSpotlight() {
    if (!state.design || !state.selected.length || !overlay) {
      return;
    }
    var vw = window.innerWidth || 0;
    var vh = window.innerHeight || 0;
    if (!vw || !vh) {
      return;
    }
    var left = Infinity, top = Infinity, right = -Infinity, bottom = -Infinity;
    for (var i = 0; i < state.selected.length; i++) {
      var r = state.selected[i].getBoundingClientRect();
      if (!r || r.width <= 0 || r.height <= 0) {
        continue;
      }
      left = Math.min(left, r.left);
      top = Math.min(top, r.top);
      right = Math.max(right, r.right);
      bottom = Math.max(bottom, r.bottom);
    }
    if (!isFinite(left) || !isFinite(top) || right <= left || bottom <= top) {
      return;
    }
    // 夹到视口内：元素滚出一半时，遮罩不能出现负宽/负高。
    left = Math.max(0, Math.min(vw, left));
    right = Math.max(0, Math.min(vw, right));
    top = Math.max(0, Math.min(vh, top));
    bottom = Math.max(0, Math.min(vh, bottom));
    if (right <= left || bottom <= top) {
      return;
    }
    var box = overlay.box;
    var light = pageIsLight();
    if (overlay.host && overlay.host.setAttribute) {
      overlay.host.setAttribute('data-hai-page-tone', light ? 'light' : 'dark');
    }
    clearSpotlight();
    function panel(cls, x, y, w, h) {
      if (w <= 0 || h <= 0) {
        return;
      }
      var el = document.createElement('div');
      el.className = 'spot' + (cls ? ' ' + cls : '') + (light ? ' light' : '');
      el.style.left = Math.round(x) + 'px';
      el.style.top = Math.round(y) + 'px';
      el.style.width = Math.round(w) + 'px';
      el.style.height = Math.round(h) + 'px';
      box.appendChild(el);
    }
    panel('top', 0, 0, vw, top);                       // 上
    panel('bottom', 0, bottom, vw, vh - bottom);        // 下
    panel('left', 0, top, left, bottom - top);          // 左
    panel('right', right, top, vw - right, bottom - top); // 右
  }

  function drawSelection() {
    clearMarks();
    for (var i = 0; i < state.selected.length; i++) {
      makeMark('sel', rectOf(state.selected[i]));
    }
    // 不再画元素标签：面包屑（`main > h1#hero`）与宿主 Inspector 的身份条已经把
    // tag/selector/源码位置说全了；再叠一个标签会和面包屑/大标题抢同一块顶部空间。
    drawSpotlight();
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

  // —— 外发 HTML 的隐私处理（§18.4.3）——
  //
  // 两条不能含糊的边界：
  //  1. 页面里的 `<script>` / `<style>` 子树不进 payload：用户选中的是一个卡片，
  //     没有理由把整段脚本（可能含 token）发到模型上下文里；
  //  2. 表单的**当前值**不外发。DOM 序列化只带 attribute，但框架常把值写成 attribute，
  //     密码框的值尤其不能出去 —— 密码框统一换成 `•••` 并标记 `redacted`。
  // 必须在 clone 上做：改页面元素的属性会污染用户页面（本文件的第一条纪律）。
  function scrubChildClone(el) {
    var clone;
    try {
      clone = el.cloneNode(true);
    } catch (e) {
      return null; // 老引擎/异常：调用方退回 plain outerHTML（至少不崩）
    }
    var junk = clone.querySelectorAll ? clone.querySelectorAll('script, style, noscript, link[rel="stylesheet"]') : [];
    for (var i = junk.length - 1; i >= 0; i--) {
      if (junk[i].parentNode) junk[i].parentNode.removeChild(junk[i]);
    }
    var fields = clone.querySelectorAll ? clone.querySelectorAll('input, textarea, select, option') : [];
    for (var j = 0; j < fields.length; j++) {
      var f = fields[j];
      var tag = String(f.tagName || '').toUpperCase();
      if (tag === 'INPUT') {
        var type = String(f.getAttribute('type') || '').toLowerCase();
        if (type === 'password') {
          f.setAttribute('value', '•••');
        } else {
          f.removeAttribute('value');
        }
        f.removeAttribute('checked');
      } else {
        f.removeAttribute('value');
        f.removeAttribute('checked');
        f.removeAttribute('selected');
        if (tag === 'TEXTAREA') f.textContent = '';
      }
    }
    try {
      return clone.outerHTML;
    } catch (e) {
      return null;
    }
  }

  // isPasswordField 判"这条引用碰的是密码框"：元素自身是密码框，或它内部含密码框。
  // 后者不能漏 —— 用户选中的常常是整张登录卡片。
  function isPasswordField(el) {
    if (!el || !el.tagName) {
      return false;
    }
    var tag = String(el.tagName).toUpperCase();
    if (tag === 'INPUT' && String(el.getAttribute('type') || '').toLowerCase() === 'password') {
      return true;
    }
    return !!(el.querySelector && el.querySelector('input[type=password]'));
  }

  // sanitizeHTML 生成**可外发**的快照：先 scrub 再按 MAX_OUTER_HTML 截。
  function sanitizeHTML(el) {
    var raw = scrubChildClone(el);
    if (raw == null) {
      try {
        raw = String(el.outerHTML || '');
      } catch (e) {
        raw = '';
      }
    }
    return clipHTML(raw);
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
    // 乐观预览的改动（D2-A）**不能**进模型看到的引用：它是还没落盘的假象。
    // withPristine 同步还原 → 读 → 恢复，中间没有绘制，所以用户看不到闪烁。
    return withPristine(function () {
      return elementRefPristine(el, leaf);
    });
  }

  function elementRefPristine(el, leaf) {
    var pwd = isPasswordField(el);
    var text = clipText(el.textContent);
    // 密码框内的文字**一概不发**：用户可能把密码打在了非 password 的输入里，
    // 也可能是"显示密码"切换后的明文；这条引用只用来定位元素，正文没有价值。
    if (pwd) {
      text = { text: '', truncated: false };
    }
    var html = sanitizeHTML(el);
    var ref = {
      kind: 'element',
      // page 是"这份引用属于哪一页"（§6.1 / I7）。多页产物里选择器每页都会重复，
      // 少了它，去重键会把两页上的同一个位置收敛成一条 chip。
      page: cfg.srcBase || '',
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
      // 样式快照只在设计模式里带：引用模式下用户只是想"指一下这块"，多带 12 个属性
      // 只是把 4KB 预算提前花光（§6.2 的 styles 子预算 600B）。
      styles: state.design ? styleSnapshot(el) : null,
      artifactId: cfg.artifactId || '',
      version: cfg.version || 0,
      versionId: cfg.versionId || '',
      viewport: viewportOf(),
      theme: themeOf()
    };
    // 打标而不是静默清空：模型/前端知道"这里的值被刻意抹掉了"，
    // 才不会把 `•••` 当成用户真的填了三个点。（ES5 写法：本文件要能在老引擎里跑。）
    if (pwd) {
      ref.redacted = 'password';
    }
    return ref;
  }

  // ————————————————————————— 设计模式（§17.12） —————————————————————————
  //
  // 设计模式 = 引用模式 + 三件额外的事：
  //  1. 页内胶囊（aria-live，播报选中数）；
  //  2. 每条引用带 12 个白名单样式值（模型照着改，不凭空猜一套间距）；
  //  3. 元素上限从 20 降到 8（一条消息带太多元素，模型只会挑着改）。

  function viewportOf() {
    return {
      w: window.innerWidth || 0,
      h: window.innerHeight || 0,
      dpr: window.devicePixelRatio || 1
    };
  }

  function themeOf() {
    try {
      return window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
    } catch (e) {
      return 'light'; // 老引擎没有 matchMedia：按浅色报，不编造一个主题
    }
  }

  // styleSnapshot 只取白名单里的 12 项，值截到 64 字符。
  //
  // 空值不放进 payload：`gap: ""` 与"没有 gap"对模型是两种意思，而前者只是噪声。
  function styleSnapshot(el) {
    var out = {};
    var cs;
    try {
      cs = window.getComputedStyle(el);
    } catch (e) {
      return out; // 取不到样式（detached 节点）：返回空对象，不阻断引用
    }
    if (!cs) {
      return out;
    }
    for (var i = 0; i < STYLE_KEYS.length; i++) {
      var k = STYLE_KEYS[i];
      var v = cs.getPropertyValue(k);
      if (!v) {
        continue;
      }
      v = String(v).replace(/\s+/g, ' ').trim();
      if (!v) {
        continue;
      }
      out[k] = v.length > MAX_STYLE_VALUE ? v.slice(0, MAX_STYLE_VALUE) + '…' : v;
    }
    return out;
  }

  function elementLimit() {
    return state.design ? DESIGN_MAX : MAX_ELEMENTS;
  }

  // ————————————————— 乐观预览（D2-A 属性面板） —————————————————
  //
  // 属性面板的交互是"改完立刻看到，落盘在后面"：先在这份 DOM 上做一次可撤销的改动
  // （乐观预览），桥确认成功 → 新版本重载把真实结果换上来；失败 → 宿主调
  // revertPreviewOps 把页面还原并 toast。
  //
  // 三条纪律：
  //  1. **可撤销**：每条改动都记下"改之前是什么"（文本是原始子节点引用，样式是
  //     inline 的原值与优先级）。还原必须回到字节/节点级原样，不能靠 innerHTML 重建
  //     （那会丢掉页面自己的事件监听）。
  //  2. **不能进模型看到的 payload**：乐观改动是"还没落盘的假象"，带进 `<selection>`
  //     会让模型照着改一个源码里不存在的值。elementRef/selectionInfo 一律走
  //     withPristine()：临时还原 → 读 → 原样恢复（同步，中间不会有一帧绘制）。
  //  3. **退出设计模式即撤销**：页面上的改动没有落盘就不该留在页面上（用户会以为
  //     已经生效）。宿主重载页面后 patches 自然清空（新文档）。

  var INFO_KEYS = ['font-size', 'color', 'background-color', 'margin', 'padding'];
  var INFO_TEXT_MAX = 4000;

  // ——————————————— 设计令牌（P1-7 Slice 2：颜色字段旁的 token 色板） ———————————————
  //
  // 只读，不改页面。**为什么不读 design-system.json**：宿主只把摘要（token 计数）带到
  // 渲染层，名字与值都拿不到；而 `var(--x)` 到底能不能用，唯一可靠的判据是**这份文档
  // 自己解析出来的值** —— 读 CSS 自定义属性既不需要新后端，也不会给用户一个点了没反应
  // 的令牌（页面没定义这个名字 = 它本来就不该出现在色板里）。
  //
  // 只收颜色：值是 `CSS.supports('color', v)` 认得的单标量。间距/圆角/阴影也在 tokens
  // 里，但颜色字段旁的色板只该放颜色 —— 混进去的点一下就写出一个非颜色的值。
  var TOKEN_MAX = 24;
  var TOKEN_VALUE_MAX = 120;

  // 令牌名的"像不像颜色"排序：--color-* 最前，其次是常见语义名，其余按字母序。
  // 排序而不是过滤：用户的设计系统可能用 --brand-1 这种命名，色板里仍然要有它。
  function tokenRank(name) {
    var n = String(name || '').toLowerCase();
    if (n.indexOf('--color-') === 0 || n.indexOf('--colour-') === 0) {
      return 0;
    }
    if (/^--(bg|fg|text|ink|accent|border|surface|muted|primary|secondary|link|danger|warn|success|info)/.test(n)) {
      return 1;
    }
    return 2;
  }

  function looksLikeColor(v) {
    var s = String(v == null ? '' : v).trim();
    if (!s || s.indexOf('var(') === 0) {
      return false; // 别名 token（--fg: var(--brand)）：值本身不是颜色，留给计算值去解析
    }
    try {
      if (window.CSS && typeof window.CSS.supports === 'function') {
        return window.CSS.supports('color', s);
      }
    } catch (e) {
      /* 老浏览器：退化成前缀判据 */
    }
    return /^(#[0-9a-f]{3,8}|rgba?\(|hsla?\(|[a-z]+$)/i.test(s);
  }

  function designTokens() {
    var out = [];
    var seen = {};
    function consider(name, declared) {
      if (!name || name.indexOf('--') !== 0 || seen[name]) {
        return;
      }
      // declared 只用来"确认这个名字真的有声明"（并挡掉超长值）；**值本身一律取根上的
      // 计算值** —— 声明里的 var()/别名拿到别处就失效了。
      var raw = String(declared == null ? '' : declared).replace(/\s+/g, ' ').trim();
      if (!raw || raw.length > TOKEN_VALUE_MAX) {
        return;
      }
      // **只收"在根上就能求值"的令牌**：面板点一下写的是 `var(--x)`，而 var() 只在
      // 元素能继承到这个名字时才生效。只在 `.card { --x: … }` 里定义的令牌，写到别的
      // 元素上等于写了一条无效声明 —— 那正是"点了没反应"的来源，所以不进色板。
      // 求值顺带解决了别名：`:root { --fg: var(--brand) }` 只有在根上解析后才是颜色。
      var value = '';
      var roots = [document.documentElement, document.body];
      for (var r = 0; r < roots.length && !value; r++) {
        var cv = '';
        try {
          cv = String(window.getComputedStyle(roots[r]).getPropertyValue(name) || '')
            .replace(/\s+/g, ' ').trim();
        } catch (e) {
          cv = '';
        }
        if (looksLikeColor(cv)) {
          value = cv;
        }
      }
      if (!value) {
        return;
      }
      seen[name] = true;
      out.push({ name: name, value: value });
    }
    // 读一个声明块里的自定义属性。**不依赖 style.length / 索引访问**：
    //   · 现代引擎（Chromium）确实把自定义属性计入 length，但那是实现细节 ——
    //     "只有自定义属性"的声明块在别处给过 length=0，靠它就会整块漏掉；
    //   · 所以两个来源取并集：① 索引枚举（顺序稳定）；② cssText 解析（兜底）。
    // 重复的名字由 consider() 里的 seen 去重，这里不必去重。
    function collectDecl(decl) {
      if (!decl) {
        return;
      }
      var names = [];
      var i;
      var len = typeof decl.length === 'number' ? decl.length : 0;
      for (i = 0; i < len; i++) {
        names.push(decl[i]);
      }
      var text = String(decl.cssText || '');
      if (text) {
        var parts = text.split(';');
        for (i = 0; i < parts.length; i++) {
          var k = parts[i].indexOf(':');
          if (k > 0) {
            names.push(parts[i].slice(0, k).trim());
          }
        }
      }
      for (i = 0; i < names.length; i++) {
        var nm = names[i];
        if (nm && nm.indexOf('--') === 0) {
          consider(nm, decl.getPropertyValue(nm));
        }
      }
    }
    function walk(rules) {
      if (!rules || !rules.length) {
        return;
      }
      for (var i = 0; i < rules.length; i++) {
        var r = rules[i];
        // ① **先读这条规则自己的声明**。现代 Chrome 的 CSSStyleRule 也有 `cssRules`
        //    （CSS Nesting；普通样式规则上是**空** CSSRuleList，但对象 truthy），
        //    所以"有 cssRules 就只递归"会把每条普通样式规则都跳过去 ——
        //    `:root{--color-*}` 于是永远读不到（真机 [5.4] 的 [] 就是它；Chrome 探针
        //    实测：CSSStyleRule.cssRules 存在且 length=0）。
        collectDecl(r.style);
        // ② 再钻进分组规则（@media / @supports / @layer / @container）与嵌套规则
        //    （`& > x`）。两者的判据都是"**非空**的 cssRules"。
        if (r.cssRules && r.cssRules.length) {
          walk(r.cssRules);
        }
      }
    }
    var sheets = document.styleSheets || [];
    for (var s = 0; s < sheets.length; s++) {
      var rules = null;
      try {
        rules = sheets[s].cssRules; // 跨域样式表会抛：跳过，不当作"没有令牌"
      } catch (e) {
        rules = null;
      }
      walk(rules);
    }
    // 根节点的**内联**自定义属性（`<html style="--brand:#f60">` 这种写法不在样式表里）
    var roots = [document.documentElement, document.body];
    for (var n = 0; n < roots.length; n++) {
      var node = roots[n];
      var inline = node && node.style;
      if (!inline || !inline.length) {
        continue;
      }
      for (var k = 0; k < inline.length; k++) {
        var iname = inline[k];
        if (iname.indexOf('--') === 0) {
          consider(iname, inline.getPropertyValue(iname));
        }
      }
    }
    out.sort(function (a, b) {
      var ra = tokenRank(a.name);
      var rb = tokenRank(b.name);
      if (ra !== rb) {
        return ra - rb;
      }
      return a.name < b.name ? -1 : a.name > b.name ? 1 : 0;
    });
    return out.slice(0, TOKEN_MAX);
  }

  // designTokens 的自检（测试/调试用；幂等、不留痕）。
  //
  // 为什么要它：token 扫描压在两件**引擎细节**上（CSSStyleRule 有没有 cssRules、
  // 自定义属性是否被枚举），错了以后的表现只是"色板空了"—— 很难一眼看出是枚举层
  // 的问题（P1-7 真机就踩过一次：CSSStyleRule.cssRules 存在且为空，walk 直接跳过
  // r.style，返回 []）。这里在**当前这个引擎**里插一段 :root 令牌 → 立刻读回 → 删掉，
  // 所以它证明的是"这台机器上真的能读到"，而不是"代码看起来对"。
  //
  // sameTask=true 是刻意标出来的：插入与读取在同一个 task 里（不靠等一帧）。
  // 若某个引擎把样式表解析推迟到下一帧，这里会如实 ok=false —— 那就是要改成
  // "等一帧再读"的信号，而不是去改判据。
  function designTokensSelfTest() {
    var name = '--hai-selftest-token';
    var st = document.createElement('style');
    st.id = 'hai-selftest-tokens';
    st.textContent = ':root{' + name + ':#0a0b0c}';
    var out = { ok: false, found: null, count: 0, sameTask: true };
    try {
      (document.head || document.documentElement).appendChild(st);
      var list = designTokens();
      out.count = list.length;
      for (var i = 0; i < list.length; i++) {
        if (list[i].name === name) {
          out.found = list[i];
          break;
        }
      }
      out.ok = !!out.found && String(out.found.value).toLowerCase().indexOf('#0a0b0c') >= 0;
    } catch (e) {
      out.error = String(e && e.message ? e.message : e);
    } finally {
      if (st.parentNode) {
        st.parentNode.removeChild(st);
      }
    }
    return out;
  }

  function patchFor(el, kind, prop) {
    for (var i = 0; i < state.patches.length; i++) {
      var p = state.patches[i];
      if (p.el === el && p.kind === kind && p.prop === prop) {
        return p;
      }
    }
    return null;
  }

  function applyPatchRecord(rec) {
    if (rec.kind === 'text') {
      while (rec.el.firstChild) {
        rec.el.removeChild(rec.el.firstChild);
      }
      rec.el.appendChild(document.createTextNode(rec.next));
      return;
    }
    if (rec.nextRemove) {
      rec.el.style.removeProperty(rec.prop);
      return;
    }
    rec.el.style.setProperty(rec.prop, rec.next);
  }

  function revertPatchRecord(rec) {
    if (rec.kind === 'text') {
      while (rec.el.firstChild) {
        rec.el.removeChild(rec.el.firstChild);
      }
      for (var i = 0; i < rec.nodes.length; i++) {
        rec.el.appendChild(rec.nodes[i]);
      }
      return;
    }
    if (rec.prev) {
      rec.el.style.setProperty(rec.prop, rec.prev, rec.prevPriority || '');
    } else {
      rec.el.style.removeProperty(rec.prop);
    }
  }

  // elForOp 按 op 里的选择器找元素。选择器来自 selectionInfo（cssPath），宿主原样回传。
  function elForOp(op) {
    var sel = op && op.selector ? String(op.selector) : '';
    if (!sel) {
      return null;
    }
    try {
      var el = document.querySelector(sel);
      return el && el !== overlayHost() ? el : null;
    } catch (e) {
      return null;
    }
  }

  // applyPreviewOps 在页面上做一次可撤销的乐观改动；返回 {ok, count, error?}。
  //
  // 只允许在设计模式里调用：面板是设计模式的一部分，别的时候改页面等于"用户没在编辑
  // 却被改了"，而那条改动没有任何 UI 可以撤销。
  function applyPreviewOps(ops) {
    if (!state.design) {
      return { ok: false, error: 'design mode is off', count: 0 };
    }
    var list = ops && ops.length ? ops : [];
    if (!list.length) {
      return { ok: false, error: 'no ops', count: 0 };
    }
    // 先全部解析 + 校验成 (el, op)，任何一条不成立就整批不动（不留半份预览）。
    var targets = [];
    for (var i = 0; i < list.length; i++) {
      var op = list[i] || {};
      if (op.op !== 'setText' && op.op !== 'setStyle') {
        return { ok: false, error: 'unsupported op: ' + String(op.op || ''), count: 0 };
      }
      var el = elForOp(op);
      if (!el) {
        return { ok: false, error: 'target not found: ' + String(op.selector || ''), count: 0 };
      }
      if (op.op === 'setText' && el.children && el.children.length) {
        // 与服务端同一条边界（含子元素 → UNSUPPORTED）：预览不能展示一个注定失败的改动。
        return { ok: false, error: 'element has child elements', count: 0 };
      }
      targets.push({ el: el, op: op });
    }
    for (var j = 0; j < targets.length; j++) {
      var t = targets[j];
      if (t.op.op === 'setText') {
        var rec = patchFor(t.el, 'text', '');
        if (!rec) {
          var nodes = [];
          for (var k = 0; k < t.el.childNodes.length; k++) {
            nodes.push(t.el.childNodes[k]);
          }
          rec = { el: t.el, kind: 'text', prop: '', nodes: nodes, prev: t.el.textContent, next: '', nextRemove: false };
          state.patches.push(rec);
        }
        rec.next = String(t.op.text == null ? '' : t.op.text);
        applyPatchRecord(rec);
        continue;
      }
      var prop = String(t.op.prop || '').toLowerCase();
      var srec = patchFor(t.el, 'style', prop);
      if (!srec) {
        srec = {
          el: t.el,
          kind: 'style',
          prop: prop,
          prev: t.el.style.getPropertyValue(prop),
          prevPriority: t.el.style.getPropertyPriority(prop),
          next: '',
          nextRemove: false
        };
        state.patches.push(srec);
      }
      srec.nextRemove = t.op.remove === true;
      srec.next = srec.nextRemove ? '' : String(t.op.value == null ? '' : t.op.value);
      applyPatchRecord(srec);
    }
    return { ok: true, count: targets.length };
  }

  // revertPreviewOps 撤销这一批 op 在页面上留下的改动（桥失败时宿主调用）。
  //
  // 按 op 找到**当初记下的那条记录**再还原：同一属性被连续改两次时，记录里存的是
  // 最早的 inline 原值，所以还原一次就回到"用户开始编辑之前"。
  function revertPreviewOps(ops) {
    var list = ops && ops.length ? ops : [];
    for (var i = 0; i < list.length; i++) {
      var op = list[i] || {};
      var el = elForOp(op);
      if (!el) {
        continue; // 元素已经不在了（页面重载过）：无需还原
      }
      var kind = op.op === 'setText' ? 'text' : 'style';
      var prop = kind === 'text' ? '' : String(op.prop || '').toLowerCase();
      var rec = patchFor(el, kind, prop);
      if (!rec) {
        continue;
      }
      revertPatchRecord(rec);
      state.patches.splice(state.patches.indexOf(rec), 1);
    }
    return { ok: true, remaining: state.patches.length };
  }

  // clearPreviewPatches 撤销全部乐观改动（退出设计模式/宿主主动清理）。
  function clearPreviewPatches() {
    var n = state.patches.length;
    for (var i = state.patches.length - 1; i >= 0; i--) {
      revertPatchRecord(state.patches[i]);
    }
    state.patches = [];
    return { ok: true, cleared: n };
  }

  // withPristine 在"没有乐观改动"的页面上执行 fn（读引用/读样式快照用）。
  //
  // 同步还原 → 读 → 同步恢复：中间没有一帧绘制，用户看不到闪烁；而模型拿到的
  // outer_html / styles / text 一定是源码里的值（纪律 2）。
  function withPristine(fn) {
    if (!state.patches.length || state.pristine) {
      return fn();
    }
    var snapshot = state.patches.slice();
    state.pristine = true;
    for (var i = snapshot.length - 1; i >= 0; i--) {
      revertPatchRecord(snapshot[i]);
    }
    try {
      return fn();
    } finally {
      for (var j = 0; j < snapshot.length; j++) {
        applyPatchRecord(snapshot[j]);
      }
      state.pristine = false;
    }
  }

  // multiSelectionInfo 多选（≥2）的读模型（P1-7 Slice 3：批量改色/字号）。
  //
  // 形状与单元素**同族**（面板只认一份读模型，不造第二条通路）：
  //   · selector/tag/text 置空 —— 多选没有"这一个元素"，拿第一个冒充会写错元素；
  //   · styles 只留**所有选中元素都相同**的值（其余字段缺省 = 混合，面板显示占位符）；
  //   · targets 是逐元素定位（selector + data_src），批量 op 一条对一条。
  // 服务端一次 `design_apply` 收整批 op（design_patch.go 按元素分组再 splice），
  // 所以"一次提交 = 一个版本"是既有语义，不需要新命令。
  function multiSelectionInfo() {
    return withPristine(function () {
      var els = state.selected;
      var targets = [];
      var common = null;
      var allEditable = true;
      for (var i = 0; i < els.length; i++) {
        var el = els[i];
        var snap = styleSnapshot(el);
        var mine = {};
        for (var k = 0; k < INFO_KEYS.length; k++) {
          if (snap[INFO_KEYS[k]]) {
            mine[INFO_KEYS[k]] = snap[INFO_KEYS[k]];
          }
        }
        if (common === null) {
          common = mine;
        } else {
          for (var key in common) {
            if (Object.prototype.hasOwnProperty.call(common, key) && common[key] !== mine[key]) {
              delete common[key];
            }
          }
        }
        var src = el.getAttribute ? el.getAttribute('data-src') || '' : '';
        if (!src) {
          allEditable = false;
        }
        var txt = String(el.textContent == null ? '' : el.textContent);
        targets.push({
          selector: cssPath(el),
          dataSrc: src,
          tag: (el.tagName || '').toLowerCase(),
          text: txt.length > 120 ? txt.slice(0, 120) : txt,
          // 批量改文案**不做**：每个元素的文案不一样，"改成一个值"不是用户的意思。
          // 保留这个字段是为了让面板用同一份判据禁用（见组件里的 multi 分支）。
          textEditable: false,
          editable: !!src
        });
      }
      return {
        selector: '',
        dataSrc: '',
        tag: '',
        text: '',
        textEditable: false,
        styles: common || {},
        inline: '',
        editable: allEditable,
        patched: state.patches.length,
        artifactId: cfg.artifactId || '',
        version: cfg.version || 0,
        count: targets.length,
        targets: targets,
        tokens: designTokens()
      };
    });
  }

  // selectionInfo 属性面板的读模型（只读）。null = 当前不是"可编辑的选区"。
  // 单元素返回逐字段读模型；多选返回 multiSelectionInfo()（count ≥ 2）。
  function selectionInfo() {
    if (!state.design) {
      return null;
    }
    if (state.selected.length > 1 && state.selectedKind === 'elements') {
      return multiSelectionInfo();
    }
    // 单选：kind 为 'elements' 也可能只剩 1 个（Shift 从空选区开始点一次）—— 那在语义上
    // 就是单选，面板不该消失。'text' 选区不显示属性面板（用户改的是文字片段，不是元素）。
    if (state.selected.length !== 1 || (state.selectedKind !== 'element' && state.selectedKind !== 'elements')) {
      return null;
    }
    var el = state.selected[0];
    return withPristine(function () {
      var snap = styleSnapshot(el);
      var styles = {};
      for (var i = 0; i < INFO_KEYS.length; i++) {
        if (snap[INFO_KEYS[i]]) {
          styles[INFO_KEYS[i]] = snap[INFO_KEYS[i]];
        }
      }
      var text = String(el.textContent == null ? '' : el.textContent);
      if (text.length > INFO_TEXT_MAX) {
        text = text.slice(0, INFO_TEXT_MAX);
      }
      return {
        selector: cssPath(el),
        dataSrc: el.getAttribute ? el.getAttribute('data-src') || '' : '',
        tag: (el.tagName || '').toLowerCase(),
        text: text,
        // textEditable：含子元素的元素不能改文案（服务端 UNSUPPORTED，见 design_patch.go
        // 文件头第 4 条）。面板据此禁用输入框并说明原因，而不是让用户改完才失败。
        textEditable: !(el.children && el.children.length),
        styles: styles,
        inline: el.getAttribute ? el.getAttribute('style') || '' : '',
        editable: !!(el.getAttribute && el.getAttribute('data-src')),
        patched: state.patches.length,
        artifactId: cfg.artifactId || '',
        version: cfg.version || 0,
        // count=1 + targets：与多选共用同一份读模型（面板只判 count，不分叉）。
        count: 1,
        targets: [{
          selector: cssPath(el),
          dataSrc: el.getAttribute ? el.getAttribute('data-src') || '' : '',
          tag: (el.tagName || '').toLowerCase(),
          textEditable: !(el.children && el.children.length),
          editable: !!(el.getAttribute && el.getAttribute('data-src'))
        }],
        tokens: designTokens()
      };
    });
  }

  function pillEl() {
    var ov = ensureOverlay();
    var root = ov.root || ov.host; // 旧 WebView 没有 shadow root：退化成 light DOM
    var el = root.querySelector ? root.querySelector('#hai-design-pill') : null;
    if (!el) {
      el = document.createElement('div');
      el.id = 'hai-design-pill';
      el.setAttribute('aria-live', 'polite');
      el.style.cssText = 'position:fixed;left:50%;bottom:16px;transform:translateX(-50%);' +
        'background:#111;color:#fff;font:12px/1.6 system-ui,-apple-system,sans-serif;' +
        'padding:6px 12px;border-radius:999px;z-index:2147483647;pointer-events:none;white-space:nowrap';
      root.appendChild(el);
    }
    return el;
  }

  function selectionLabel() {
    if (!state.selected.length) {
      return '';
    }
    var el = state.selected[0];
    var tag = (el.tagName || '').toLowerCase();
    var t = clipText(el.textContent).text.slice(0, 24);
    return t ? tag + ' · ' + t : tag;
  }

  // 面包屑：从根到当前元素的一条短路径（最多 4 层 + …）。用标签/ID/首个 class，
  // 不放文本 —— 胶囊还要显示"已选 N 个"，再塞整段文本会把它撑成一条横幅。
  function crumbOf(el) {
    var tag = (el.tagName || '').toLowerCase();
    if (el.id) {
      return tag + '#' + el.id;
    }
    var cls = el.classList && el.classList.length ? el.classList[0] : '';
    return cls ? tag + '.' + cls : tag;
  }

  function breadcrumbChain(el) {
    var chain = [];
    var cur = el;
    var n = 0;
    while (cur && cur.nodeType === 1 && cur !== document.body && cur !== document.documentElement && n < 4) {
      chain.unshift(cur);
      cur = cur.parentElement;
      n++;
    }
    if (cur && cur.nodeType === 1 && cur !== document.body && cur !== document.documentElement) {
      chain.unshift(null); // 被截断的祖先用 … 表示
    }
    return chain;
  }

  function breadcrumbOf(el) {
    var chain = breadcrumbChain(el);
    var parts = [];
    for (var i = 0; i < chain.length; i++) {
      parts.push(chain[i] ? crumbOf(chain[i]) : '…');
    }
    return parts.join(' › ');
  }

  // 左上角面包屑（§5.3）：每一段可点，点祖先 = 选中它。放在 Shadow DOM 里，
  // 不污染页面；宿主 pointer-events:none，只有这条自己开 auto。
  function crumbEl() {
    var ov = ensureOverlay();
    var root = ov.root || ov.host;
    var el = root.querySelector ? root.querySelector('#hai-design-crumb') : null;
    if (!el) {
      el = document.createElement('div');
      el.id = 'hai-design-crumb';
      el.style.cssText = 'position:fixed;left:12px;top:12px;max-width:calc(100vw - 24px);' +
        'background:rgba(17,17,17,.92);color:#fff;font:11px/1.6 system-ui,-apple-system,sans-serif;' +
        'padding:4px 8px;border-radius:6px;z-index:2147483646;pointer-events:auto;' +
        'white-space:nowrap;overflow:hidden;text-overflow:ellipsis;display:none';
      root.appendChild(el);
    }
    return el;
  }

  function hideCrumb() {
    if (!overlay) {
      return;
    }
    var root = overlay.root || overlay.host;
    var el = root.querySelector ? root.querySelector('#hai-design-crumb') : null;
    if (el) {
      el.style.display = 'none';
    }
  }

  function renderCrumb() {
    if (!state.design || state.selected.length !== 1 || state.selectedKind !== 'element') {
      hideCrumb();
      return;
    }
    var el = crumbEl();
    el.textContent = '';
    var chain = breadcrumbChain(state.selected[0]);
    for (var i = 0; i < chain.length; i++) {
      if (i > 0) {
        var sep = document.createElement('span');
        sep.textContent = ' › ';
        sep.style.cssText = 'color:#8b949e';
        el.appendChild(sep);
      }
      if (!chain[i]) {
        var more = document.createElement('span');
        more.textContent = '…';
        more.style.cssText = 'color:#8b949e';
        el.appendChild(more);
        continue;
      }
      var seg = document.createElement('span');
      var isLast = i === chain.length - 1;
      seg.setAttribute('data-crumb', String(i));
      seg.textContent = crumbOf(chain[i]);
      seg.style.cssText = isLast
        ? 'color:#fff;font-weight:600'
        : 'color:#9ecbff;cursor:pointer;text-decoration:underline dotted';
      if (!isLast) {
        seg.addEventListener('click', (function (target) {
          return function (ev) {
            ev.preventDefault();
            ev.stopPropagation();
            selectElement(target, 'breadcrumb');
          };
        })(chain[i]));
      }
      el.appendChild(seg);
    }
    el.style.display = 'block';
  }

  // showPill 每次都重写文案：胶囊是"当前选区"的回显，不是一条只播报一次的通知。
  function showPill() {
    if (!state.design) {
      return;
    }
    var el = pillEl();
    if (state.selected.length) {
      var label = selectionLabel();
      el.textContent = '设计模式 · 已选 ' + state.selected.length + ' 个' +
        (label ? '（' + label + '）' : '') + ' · ↑↓ 层级 · Esc 清空';
    } else {
      el.textContent = '设计模式 · 点击选择元素 · Esc 退出';
    }
    el.style.display = 'block';
    renderCrumb();
  }

  function hidePill() {
    hideCrumb();
    if (!overlay) {
      return;
    }
    var root = overlay.root || overlay.host;
    var el = root.querySelector ? root.querySelector('#hai-design-pill') : null;
    if (el) {
      el.style.display = 'none';
    }
  }

  // —— 右键操作栏（D2-B / UX）——
  //
  // 为什么菜单画在页面内而不是宿主 DOM：WebContentsView 恒合成在宿主 DOM 之上，宿主
  // 的浮层会被预览画面盖住；而菜单必须贴着鼠标出现。放在 Inspector 的 closed shadow
  // 里既不会被页面样式影响，也不需要把 DOM 结构暴露给页面。
  function currentMenu() {
    if (!overlay) {
      return null;
    }
    var root = overlay.root || overlay.host;
    return root.querySelector ? root.querySelector('#hai-design-menu') : null;
  }

  function hideContextMenu() {
    var el = currentMenu();
    if (!el) {
      return false;
    }
    el.remove();
    return true;
  }

  function onMenuKeyDown(ev) {
    var menu = currentMenu();
    if (!menu) {
      return;
    }
    var items = [];
    var all = menu.querySelectorAll('.hai-ctx-item');
    for (var i = 0; i < all.length; i++) {
      items.push(all[i]);
    }
    if (!items.length) {
      return;
    }
    // closed shadow 的 document.activeElement 会被重定向成 host；要从菜单所在的
    // shadow root 读真正的焦点项，否则 ↓ 每次都只回到第一项。
    var root = menu.getRootNode ? menu.getRootNode() : null;
    var active = root && root.activeElement ? root.activeElement : document.activeElement;
    var at = items.indexOf(active);
    if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
      ev.preventDefault();
      ev.stopPropagation();
      var step = ev.key === 'ArrowDown' ? 1 : -1;
      var next = at < 0 ? 0 : (at + step + items.length) % items.length;
      items[next].focus();
      return;
    }
    if (ev.key === 'Home' || ev.key === 'End') {
      ev.preventDefault();
      ev.stopPropagation();
      items[ev.key === 'Home' ? 0 : items.length - 1].focus();
      return;
    }
    if (ev.key === 'Escape') {
      ev.preventDefault();
      ev.stopPropagation();
      hideContextMenu();
    }
  }

  function ctxButton(menu, label, action, opts) {
    var b = document.createElement('button');
    b.type = 'button';
    b.className = 'hai-ctx-item' + (opts && opts.primary ? ' primary' : '') + (opts && opts.danger ? ' danger' : '');
    b.setAttribute('role', 'menuitem');
    if (opts && opts.icon) {
      var ico = document.createElement('span');
      ico.className = 'hai-ctx-ico';
      ico.textContent = opts.icon;
      b.appendChild(ico);
    }
    var txt = document.createElement('span');
    txt.textContent = label;
    b.appendChild(txt);
    if (opts && opts.key) {
      var k = document.createElement('span');
      k.className = 'hai-ctx-key';
      k.textContent = opts.key;
      b.appendChild(k);
    }
    b.addEventListener('click', function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      if (action === 'parent') {
        var parent = navParent(menu.__el);
        if (parent) {
          hideContextMenu();
          selectElement(parent, 'context-parent');
        }
        return;
      }
      var payload = basePayload();
      payload.action = action;
      payload.selector = cssPath(menu.__el);
      payload.dataSrc = menu.__el.getAttribute ? menu.__el.getAttribute('data-src') || '' : '';
      payload.tag = (menu.__el.tagName || '').toLowerCase();
      send('context_action', payload);
      hideContextMenu();
    });
    menu.appendChild(b);
    return b;
  }

  function showContextMenu(x, y, el) {
    hideContextMenu();
    var ov = ensureOverlay();
    var root = ov.root || ov.host;
    var menu = document.createElement('div');
    menu.id = 'hai-design-menu';
    menu.className = 'hai-ctx';
    menu.setAttribute('role', 'menu');
    menu.setAttribute('aria-label', '元素操作');
    menu.__el = el;
    // 颜色直接对应用户当前主题的 ink/paper 令牌（--paper-3 / --ink / --ink-line-2 /
    // --cinnabar-2），不是另造一套暖色。themeOf() 读的是 prefers-color-scheme；主进程
    // 用 nativeTheme.themeSource 把应用主题同步给它，所以切亮/切暗菜单会一起变。
    var dark = themeOf() === 'dark';
    menu.style.setProperty('--ctx-bg', dark ? '#2e2622' : '#f5f2f0');
    menu.style.setProperty('--ctx-fg', dark ? '#f0e9e4' : '#1b1917');
    menu.style.setProperty('--ctx-item', dark ? '#ada19a' : '#5e5955');
    menu.style.setProperty('--ctx-muted', dark ? '#ada19a' : '#5e5955');
    menu.style.setProperty('--ctx-line', dark ? '#42382f' : '#d9d2cc');
    menu.style.setProperty('--ctx-hover', dark ? '#231d1a' : '#eae5e1');
    menu.style.setProperty('--ctx-accent', dark ? '#e68c74' : '#9e2c22');
    menu.style.setProperty('--ctx-accent-weak', dark ? 'rgba(217,122,102,.14)' : 'rgba(178,58,44,.09)');
    menu.style.setProperty('--ctx-accent-hover', dark ? 'rgba(217,122,102,.22)' : 'rgba(178,58,44,.14)');
    menu.style.setProperty('--ctx-accent-border', dark ? 'rgba(217,122,102,.45)' : 'rgba(178,58,44,.42)');
    menu.style.setProperty('--ctx-danger', dark ? '#e4746a' : '#c0392b');
    menu.style.setProperty('--ctx-sans', '-apple-system, BlinkMacSystemFont, "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", sans-serif');
    menu.style.setProperty('--ctx-mono', 'ui-monospace, "SF Mono", Menlo, Consolas, monospace');

    var head = document.createElement('div');
    head.className = 'hai-ctx-head';
    var strong = document.createElement('b');
    strong.textContent = (el.tagName || '').toLowerCase() + (el.id ? '#' + el.id : '');
    head.appendChild(strong);
    var src = el.getAttribute ? el.getAttribute('data-src') || '' : '';
    if (src) head.appendChild(document.createTextNode('  ' + src));
    menu.appendChild(head);

    ctxButton(menu, '引用到会话', 'reference', { primary: true, icon: '↗', key: '⌘↵' });
    var sep1 = document.createElement('div'); sep1.className = 'hai-ctx-sep'; menu.appendChild(sep1);
    ctxButton(menu, '改文案', 'focus_text', { icon: 'T' });
    ctxButton(menu, '改颜色', 'focus_color', { icon: '◐' });
    ctxButton(menu, '改字号', 'focus_font-size', { icon: 'Aa' });
    ctxButton(menu, '选中父级', 'parent', { icon: '↑', key: '↑' });
    var sep2 = document.createElement('div'); sep2.className = 'hai-ctx-sep'; menu.appendChild(sep2);
    ctxButton(menu, '复制选择器', 'copy_selector', { icon: '⧉' });
    ctxButton(menu, '在源码中打开', 'open_source', { icon: '</>' });
    var sep3 = document.createElement('div'); sep3.className = 'hai-ctx-sep'; menu.appendChild(sep3);
    ctxButton(menu, '退出设计模式', 'exit_design', { icon: '×', key: 'Esc', danger: true });

    root.appendChild(menu);
    var r = menu.getBoundingClientRect();
    var left = Math.max(8, Math.min(x, (window.innerWidth || 0) - r.width - 8));
    var top = Math.max(8, Math.min(y, (window.innerHeight || 0) - r.height - 8));
    menu.style.left = Math.round(left) + 'px';
    menu.style.top = Math.round(top) + 'px';
    menu.addEventListener('keydown', onMenuKeyDown);
    var first = menu.querySelector('.hai-ctx-item');
    if (first) first.focus();
  }

  function onContextMenu(ev) {
    if (!state.enabled || !state.design) {
      return;
    }
    if (overlay && overlay.host &&
        ((ev.composedPath && ev.composedPath().indexOf(overlay.host) >= 0) || ev.target === overlay.host)) {
      return;
    }
    var el = hitTarget(ev);
    if (!el) {
      return;
    }
    ev.preventDefault();
    ev.stopPropagation();
    selectElement(el, 'context');
    showContextMenu(ev.clientX, ev.clientY, el);
  }

  // —— 开关的**唯一出口**（宿主消息与 `__HAI_INSPECTOR__` 句柄共用）——
  //
  // 为什么句柄也必须发事件：前端 store 的 `enabled` **只认** `inspector_enabled`
  // （§5.1 不变式 1：发过命令不算启用）。句柄若只改 state，按钮会在超时后被误判成
  // blocked，而页面其实早就进设计模式了 —— 状态与事件不能有第二条路径。
  //
  // 每条路径**各发一次**（setDesign(true) 内部走 enableRef 但不再重复发）：
  // 同一件事发两遍会让前端的 busy 指示多闪一下，也让 consumed 类事件难对齐。

  function enableRef() {
    setEnabled(true);
    send('inspector_enabled', basePayload());
  }

  function disableRef() {
    // 关引用模式 = 设计模式也一起关：design 是 enabled 的超集，留着 design=true
    // 会出现"点选不生效但胶囊还在"的半开状态。
    state.design = false;
    hidePill();
    clearSpotlight();
    // 还没落盘的乐观预览一起撤销：用户退出了设计模式，页面上的改动没有任何入口
    // 再提交，留着它就是在骗用户"已经改了"（落盘成功的那些会被新版本重载换掉）。
    clearPreviewPatches();
    // 设计模式关掉 = 回到"能点的预览"（§5.5）。手势拦截必须一起撤掉，否则用户
    // 以为退出了设计模式，点链接却仍然不跳转（setEnabled 自己会清高亮）。
    setEnabled(false);
    send('design_disabled', basePayload());
    send('inspector_disabled', basePayload());
  }

  function setDesign(on) {
    if (!on) {
      disableRef();
      return;
    }
    state.design = true; // 设计模式隐含"引用模式打开"：手势、高亮、上报都复用引用模式
    enableRef();
    showPill();
  }

  // selectBySelector 给宿主/前端一个"按选择器点亮"的入口（截图核验、测试、重放）。
  //
  // 命中后走与单击同一条上报路径（reportSelection），不另造消息：否则去重键、
  // 节流、8 个上限会各有一套行为。
  //
  // silent=true：只改页面上的选中态（rebase 用）。发布/重载后前端会把 chip 按选择器
  // 重新点亮，那**不是**一次新的用户选择 —— 再 reportSelection 一次等于把前端刚恢复
  // 的 chip 全量覆盖掉（用户看到自己的选区被"重新选中"成一条）。
  function selectBySelector(sel, silent) {
    var el = null;
    try {
      el = document.querySelector(String(sel || ''));
    } catch (e) {
      return false; // 非法选择器：宿主传坏了，不抛到页面上
    }
    if (!el || el === overlayHost()) {
      return false;
    }
    state.selected = [el];
    state.selectedKind = 'element';
    drawSelection();
    showPill();
    if (silent) {
      return true;
    }
    reportSelection('element', [elementRef(el, el)], { count: 1, bySelector: String(sel) });
    return true;
  }

  // selectBySelectors 一次点亮多条（rebase 恢复多选）：逐条 selectBySelector 会把
  // 前一条的高亮覆盖掉，最后只剩一个元素亮着 —— 用户看到 chip 有 3 个、页面只亮 1 个。
  // 返回与 list 等长的命中数组，宿主据此标出"这一版里确实没有"的 chip。
  function selectBySelectors(list, silent) {
    var els = [];
    var hits = [];
    var arr = list && list.length ? list : [];
    for (var i = 0; i < arr.length; i++) {
      var el = null;
      try {
        el = document.querySelector(String(arr[i] || ''));
      } catch (e) {
        el = null;
      }
      if (!el || el === overlayHost()) {
        hits.push(false);
        continue;
      }
      hits.push(true);
      if (els.indexOf(el) === -1) {
        els.push(el);
      }
    }
    state.selected = els;
    state.selectedKind = els.length > 1 ? 'elements' : (els.length ? 'element' : '');
    if (els.length) {
      drawSelection();
      showPill();
      if (!silent) {
        var refs = [];
        for (var j = 0; j < els.length; j++) {
          refs.push(elementRef(els[j], els[j]));
        }
        reportSelection(els.length > 1 ? 'elements' : 'element', refs, { count: refs.length, bySelector: true });
      }
    } else {
      clearMarks();
      hideCrumb();
      showPill();
    }
    return hits;
  }

  function reportSelection(kind, refs, extra) {
    // 设计模式的上限是 8（§6.7）。超了**拒绝**而不是截断：截断后的引用与用户看到的
    // 高亮不一致，比拒绝更糟（与框选上限同一条纪律，§14.9）。
    if (state.design && refs.length > DESIGN_MAX) {
      send('selection_rejected', {
        reason: 'too_many',
        count: refs.length,
        limit: DESIGN_MAX,
        artifactId: cfg.artifactId || '',
        version: cfg.version || 0
      });
      return;
    }
    var now = Date.now();
    if (kind !== 'element' && kind !== 'text' && now - state.lastSelectionAt < SELECTION_MIN_INTERVAL) {
      return; // 节流：框选过程里的连续更新不需要每帧上报
    }
    state.lastSelectionAt = now;
    state.selectedKind = kind;
    var payload = basePayload();
    payload.versionId = cfg.versionId || '';
    payload.page = cfg.srcBase || ''; // 文档自己的路径（§6.1）：多页产物里"这一批引用属于哪一页"
    payload.kind = kind;
    payload.refs = refs;
    // viewport/theme 放在 payload 顶层：同一批 refs 一定来自同一次渲染，逐条重复
    // 只是多花 8×60B；但模型要判断"移动端宽度还是桌面宽度下看到的"必须能一眼拿到。
    payload.viewport = viewportOf();
    payload.theme = themeOf();
    if (extra) {
      for (var k in extra) {
        if (Object.prototype.hasOwnProperty.call(extra, k)) {
          payload[k] = extra[k];
        }
      }
    }
    send('selection_changed', payload);
    showPill(); // 胶囊是选区的回显：每次上报后都要跟着变（设计模式外是空操作）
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
    // 覆盖层自己的控件（面包屑）：不要 preventDefault，否则段上的 click 可能收不到。
    if (overlay && overlay.host &&
        ((ev.composedPath && ev.composedPath().indexOf(overlay.host) >= 0) || ev.target === overlay.host)) {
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

  // ↑/↓ 在当前选区的层级里移动（设计模式）：↑ 父级、↓ 第一个可见子元素。
  // 只处理"单选一个元素"——多选/文本/框选没有唯一的层级路径，硬猜只会让用户
  // 看到高亮跳到别处。命中后走与单击同一条 reportSelection，chip 才能同步。
  function navParent(el) {
    var cur = el.parentElement;
    while (cur && cur.nodeType === 1) {
      if (cur === document.body || cur === document.documentElement || cur === overlayHost()) {
        return null;
      }
      if (visible(cur)) {
        return cur;
      }
      cur = cur.parentElement;
    }
    return null;
  }

  function navChild(el) {
    var kids = el.children || [];
    for (var i = 0; i < kids.length; i++) {
      if (visible(kids[i])) {
        return kids[i];
      }
    }
    return null;
  }

  function selectElement(el, via) {
    if (!el || el === overlayHost()) {
      return;
    }
    state.selected = [el];
    state.selectedKind = 'element';
    drawSelection();
    reportSelection('element', [elementRef(el, el)], { count: 1, via: via || 'select' });
  }

  function moveSelection(dir) {
    if (!state.design || state.selected.length !== 1 || state.selectedKind !== 'element') {
      return false;
    }
    var cur = state.selected[0];
    var next = dir === 'up' ? navParent(cur) : navChild(cur);
    if (!next) {
      return false;
    }
    selectElement(next, 'arrow');
    return true;
  }

  function onKeyDown(ev) {
    if (!state.enabled) {
      return;
    }
    // 菜单自己处理方向键/Esc：document capture 先到，不 return 会把 ↓ 当成"选子级"。
    // closed shadow 里的 target 到 document 时被重定向成 host，必须看 composedPath。
    var menu = currentMenu();
    var menuPath = menu && ev.composedPath ? ev.composedPath() : [];
    var inMenu = !!(menu && (menuPath.indexOf(menu) >= 0 || document.activeElement === overlayHost()));
    if (inMenu) {
      return;
    }
    if (menu && ev.key === 'Escape') {
      ev.preventDefault();
      ev.stopPropagation();
      hideContextMenu();
      return;
    }
    if (state.design && (ev.key === 'ArrowUp' || ev.key === 'ArrowDown')) {
      if (moveSelection(ev.key === 'ArrowUp' ? 'up' : 'down')) {
        ev.preventDefault();
        ev.stopPropagation();
      }
      return;
    }
    if (ev.key === 'Escape') {
      // §5.4：有选区先清空，没有选区才退出设计模式 —— 一次 Esc 不该同时丢掉两样东西。
      if (state.design && state.selected.length) {
        clearSelection();
        return;
      }
      if (state.design) {
        setDesign(false);
        send('design_disabled', basePayload());
        send('inspector_disabled', basePayload());
        return;
      }
      clearSelection();
      setEnabled(false);
      send('inspector_disabled', basePayload());
      return;
    }
    if (ev.key === 'Enter' && state.design) {
      // 设计模式里 Enter 是"说到输入框去"，不是"点页面上的按钮"（§5.4）。
      // preventDefault：否则页面里的 form/button 会先吃掉这次回车（提交/弹窗）。
      ev.preventDefault();
      var payload = basePayload();
      payload.kind = state.selectedKind || '';
      payload.count = state.selected.length;
      send('design_focus_composer', payload);
    }
  }

  // 引用模式下点链接不该跳走：捕获阶段吞掉 click（mousedown 已经把意图拿走了）。
  function onClick(ev) {
    if (!state.enabled) {
      return;
    }
    // 覆盖层自己的点击（面包屑祖先段）不能被当成"点页面"吞掉：事件从 closed
    // shadow root 重定向到 host，先放行，段上的 click 处理器才能跑。
    if (overlay && overlay.host &&
        ((ev.composedPath && ev.composedPath().indexOf(overlay.host) >= 0) || ev.target === overlay.host)) {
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
      // 文本引用也要带 page/versionId：去重键含 page（§6.9），少了它，两页上的
      // 同名段落会收敛成一条 chip。
      page: cfg.srcBase || '',
      versionId: cfg.versionId || '',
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
    if (leaves.length > elementLimit()) {
      // 超出**拒绝**而不是截断：截断后的引用于用户看到的高亮不一致，比拒绝更糟（§14.9）。
      send('selection_rejected', {
        reason: 'too_many',
        count: leaves.length,
        limit: elementLimit(),
        artifactId: cfg.artifactId || '',
        version: cfg.version || 0
      });
      return;
    }
    if (leaves.length === 0) {
      // 无 DOM 可引用（canvas / 跨域 iframe / closed shadow）→ 区域引用（§14.9 第 5 条）。
      clearMarks();
      clearSpotlight();
      makeMark('marquee', rect);
      state.selected = [];
      var regionRef = {
        kind: 'region',
        page: cfg.srcBase || '',
        versionId: cfg.versionId || '',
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
      // 追加（引用模式 ≤20；设计模式 ≤8 —— 选择时按上限拒绝，发送时才按 8 替换，
      // 两者不是同一层）
      if (state.selected.indexOf(target) === -1) {
        if (state.selected.length >= elementLimit()) {
          send('selection_rejected', {
            reason: 'too_many',
            count: state.selected.length + 1,
            limit: elementLimit(),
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
    hideCrumb();
    clearMarks();
    clearSpotlight();
    // 清空也是一次"选区变化"（kind:'none' + 空 refs），不另造一个只在页面侧存在的
    // 消息类型：宿主/前端只需要认识 selection_changed 一条。
    var payload = basePayload();
    payload.kind = 'none';
    payload.refs = [];
    send('selection_changed', payload);
    showPill(); // 设计模式下胶囊回到"点击选择元素"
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

  // 点菜单外任意位置：先收菜单，再让这次点击照常选元素。用 pointerdown 而不是
  // mousedown：触控板/笔也走同一条，且早于页面自己的 mousedown 处理器。
  function onDocPointerDown(ev) {
    var menu = currentMenu();
    if (!menu) {
      return;
    }
    var path = ev.composedPath ? ev.composedPath() : [];
    if (path.indexOf(menu) >= 0) {
      return;
    }
    // closed shadow 在部分 Chromium 版本上会把 composedPath 截到 host：坐标兜底，
    // 否则点菜单项会先被这里收掉，菜单看起来"点了没反应"。
    var r = menu.getBoundingClientRect();
    if (ev.clientX >= r.left && ev.clientX <= r.right && ev.clientY >= r.top && ev.clientY <= r.bottom) {
      return;
    }
    hideContextMenu();
  }

  var passive = { capture: true, passive: false };
  document.addEventListener('contextmenu', onContextMenu, true);
  document.addEventListener('pointerdown', onDocPointerDown, true);
  document.addEventListener('mousedown', onMouseDown, passive);
  document.addEventListener('mousemove', onMouseMove, passive);
  document.addEventListener('mouseup', onMouseUp, passive);
  document.addEventListener('click', onClick, true);
  document.addEventListener('dragstart', onDragStart, true);
  document.addEventListener('keydown', onKeyDown, true);
  // 滚动/改窗口大小时菜单的坐标就失效了：收起比让它飘在错的位置好。
  window.addEventListener('scroll', hideContextMenu, true);
  window.addEventListener('resize', hideContextMenu);
  // 选区/聚光层是 fixed 的，但元素矩形会随滚动/布局变化。不重画就会看到
  // “框留在原地、内容已经滚走”。滚动事件用 rAF 合并：一次滚动只画一帧，
  // 捕获阶段覆盖页面内部滚动容器；resize 同样重画。
  var redrawRaf = 0;
  function scheduleSelectionRedraw() {
    if (redrawRaf) {
      return;
    }
    redrawRaf = window.requestAnimationFrame(function () {
      redrawRaf = 0;
      if (state.design && state.selected.length) {
        drawSelection();
      }
    });
  }
  window.addEventListener('scroll', scheduleSelectionRedraw, true);
  window.addEventListener('resize', scheduleSelectionRedraw);

  window.addEventListener('message', function (ev) {
    var d = ev.data;
    if (!d || typeof d !== 'object' || typeof d.type !== 'string') {
      return;
    }
    switch (d.type) {
      case 'inspector_enable':
        enableRef();
        break;
      case 'inspector_disable':
        disableRef();
        break;
      case 'design_enable':
        // 设计模式隐含"引用模式打开"：宿主只需要发一条 design_enable。
        setDesign(true);
        break;
      case 'design_disable':
        setDesign(false);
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
      enableRef();
    },
    disable: function () {
      disableRef();
    },
    isEnabled: function () {
      return state.enabled;
    },
    // 设计模式三个入口：设计态/查态/按选择器点亮（宿主与测试都用它们，省一次
    // postMessage 往返；行为与对应消息完全一致，不另造路径）。
    setDesign: function (on) {
      setDesign(on);
    },
    isDesign: function () {
      return state.design;
    },
    // 测试/宿主可读的当前面包屑（只读；不参与状态机）。
    breadcrumb: function () {
      return state.selected.length ? breadcrumbOf(state.selected[0]) : '';
    },
    // 当前高亮数量（测试/宿主只读）：多选恢复要证明"亮着的不止最后一个"。
    selectedCount: function () {
      return state.selected.length;
    },
    // 聚光层只读探针（测试用）：overlay 在 closed shadow 里，外部 query 不到；
    // 返回 spots/glow/首个遮罩 top/选区背景，专门钉"四块遮罩、无阴影、无蓝底、跟随滚动"。
    overlayInfo: function () {
      if (!overlay) {
        return { spots: 0, glow: 0, firstTop: null, selBg: '' };
      }
      var kids = overlay.box.children || [];
      var spots = [];
      var glow = 0;
      var sel = null;
      for (var i = 0; i < kids.length; i++) {
        var c = kids[i];
        var cls = String(c.className || '');
        if (cls.indexOf('spot-glow') === 0) glow++;
        else if (cls.indexOf('spot') === 0) spots.push(c);
        if (!sel && cls.indexOf('sel') === 0) sel = c;
      }
      var first = spots.length ? spots[0].getBoundingClientRect() : null;
      return {
        spots: spots.length,
        glow: glow,
        firstTop: first ? first.top : null,
        selBg: sel ? window.getComputedStyle(sel).backgroundColor : '',
      };
    },
    // 面包屑的屏幕矩形（测试/宿主只读）：段在 closed shadow 里，外部无法 query，
    // 真鼠标点击验证需要这块坐标。
    crumbBox: function () {
      if (!state.design || state.selected.length !== 1 || state.selectedKind !== 'element') {
        return null;
      }
      var r = crumbEl().getBoundingClientRect();
      return { x: r.left, y: r.top, width: r.width, height: r.height };
    },
    // 每段面包屑的矩形（测试/宿主只读）：真鼠标点祖先段用，不靠猜 padding。
    crumbSegments: function () {
      if (!state.design || state.selected.length !== 1 || state.selectedKind !== 'element') {
        return [];
      }
      var root = crumbEl();
      var nodes = root.querySelectorAll ? root.querySelectorAll('[data-crumb]') : [];
      var out = [];
      for (var i = 0; i < nodes.length; i++) {
        var r = nodes[i].getBoundingClientRect();
        out.push({ index: Number(nodes[i].getAttribute('data-crumb')), text: nodes[i].textContent, x: r.left, y: r.top, width: r.width, height: r.height });
      }
      return out;
    },
    // 右键菜单的只读快照（测试/宿主）：菜单在 closed shadow 里，外部拿不到 DOM；
    // 真鼠标点击菜单项需要每项的屏幕矩形，和 crumbSegments 同一处置。
    menuSnapshot: function () {
      var menu = currentMenu();
      if (!menu) {
        return null;
      }
      var r = menu.getBoundingClientRect();
      var nodes = menu.querySelectorAll('.hai-ctx-item');
      var items = [];
      for (var i = 0; i < nodes.length; i++) {
        var b = nodes[i].getBoundingClientRect();
        items.push({
          label: String(nodes[i].textContent || '').trim(),
          primary: nodes[i].className.indexOf('primary') >= 0,
          x: b.left,
          y: b.top,
          width: b.width,
          height: b.height
        });
      }
      var root = menu.getRootNode ? menu.getRootNode() : null;
      var active = root && root.activeElement ? root.activeElement : document.activeElement;
      return {
        x: r.left, y: r.top, width: r.width, height: r.height, items: items,
        active: active && active.textContent ? String(active.textContent).trim() : ''
      };
    },
    selectBySelector: selectBySelector,
    selectBySelectors: selectBySelectors,
    // D2-A 属性面板的三个入口（只读 / 乐观改动 / 撤销）：
    //   selectionInfo  → {selector, dataSrc, tag, text, styles, tokens, …} 或 null
    //                    （多选时 count≥2 + targets[]，selector/tag/text 为空）
    //   applyPreviewOps → 可撤销的 DOM 改动（**不进**引用 payload）
    //   revertPreviewOps → 桥失败时还原
    // clearPreviewPatches 供宿主在退出/重载前主动清理（幂等）。
    selectionInfo: selectionInfo,
    // 设计系统的颜色令牌（只读）：面板的 token 色板与调试/测试共用同一个出口。
    designTokens: designTokens,
    // token 扫描的自检（测试用）：在当前引擎里插一段 :root 令牌 → 立刻读回 → 删除。
    selfTest: designTokensSelfTest,
    applyPreviewOps: applyPreviewOps,
    revertPreviewOps: revertPreviewOps,
    clearPreviewPatches: clearPreviewPatches,
    patchedCount: function () {
      return state.patches.length;
    },
    clear: clearSelection,
    artifact: cfg,
    version: PROTOCOL_VERSION
  };

  // 装好就握一次手：宿主据此知道"注入生效了"（而不是被页面 CSP 拦了）。
  send('inspector_ready', basePayload());
})();
