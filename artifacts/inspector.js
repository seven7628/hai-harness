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
    pristine: false, // withPristine 的重入闸（还原期间再读一次不该再还原一次）
    // 当前工具（工具条）：select = 点选；hand = 暂停点选，把页面还给用户（滚动/点链接）；
    // text = 点选 + 请求宿主展开属性并聚焦文案。note/frame/arrow 这类画布工具不属于
    // Design Mode，故意不在这里留位置（渲染一个点了没用的按钮比不渲染更糟）。
    tool: 'select'
  };

  // ——————————————— 设计模式浮层的色板与几何（唯一来源） ———————————————
  //
  // 色值 = 应用自己的黑曜石令牌（不是另造一套）。**浮层靠"明度阶梯 + 边线 + 顶部高光 +
  // 阴影 + 玻璃"分层，不靠色相偏移**：褐/橙那类暖色和黑曜石主题是冲突的，一眼就能看出
  // "这是另一个软件"。所以这里没有任何色相偏移 —— 深色是近黑底 + 冷蓝强调，浅色是同一
  // 套关系的纸感版本；三块表面（工具条 / 菜单 / 输入框）只差在明度与边线强度上。
  //
  // 放在 JS 而不是样式表：两条主题共用一组 --hx-* 变量名，applyPalette() 一次注入，
  // 换主题不需要重建 DOM。
  var PALETTE_DARK = {
    // 菜单/卡片（更实，保证文字可读）
    bg: '#121216',
    // 工具条/胶囊（更透，常驻在作品上）
    tb: 'rgba(10,10,13,.82)',
    // 输入框底（比菜单再亮一档，输入区要能看出边界）
    field: '#101015',
    // 工具条边线（细、低对比）
    line: 'rgba(255,255,255,.10)',
    // 菜单/卡片边线（比工具条强一档）
    'line-2': 'rgba(255,255,255,.12)',
    // 顶部 1px 高光：黑曜石"有厚度"的关键，没有它整块会显得是贴纸
    hl: 'rgba(255,255,255,.06)',
    fg: '#f2f2f3',
    muted: '#9a9aa1',
    accent: '#8aa0ff',
    'accent-solid': '#4a5fd0',
    // 强调实底上的文字必须是白的：原来的 #0a0a0c 压 #4a5fd0 只有 ≈3.6:1（低于 AA 4.5:1），
    // 而 Ask Agent 是 12px/600 的标签，不算"大字号"。白字约 ≈5.5:1。
    'accent-fg': '#ffffff',
    'accent-bg': 'rgba(138,160,255,.14)',
    'accent-line': 'rgba(138,160,255,.45)',
    'accent-hover': 'rgba(138,160,255,.24)',
    hover: 'rgba(255,255,255,.06)',
    danger: '#ff7386',
    shadow: '0 18px 48px rgba(0,0,0,.55), 0 2px 8px rgba(0,0,0,.45)',
    // 工具条阴影：与宿主 `.hai-toolbar` 同配方（0 8px 22px），深色下 alpha 给足。
    'tb-shadow': '0 8px 22px rgba(0,0,0,.28)'
  };
  var PALETTE_LIGHT = {
    bg: '#ffffff',
    tb: 'rgba(251,250,249,.92)',
    field: '#f0efec',
    line: '#e4e2de',
    'line-2': '#e4e2de',
    hl: 'rgba(255,255,255,.7)',
    fg: '#131316',
    muted: '#6b6b73',
    accent: '#3b5bdb',
    'accent-solid': '#3b5bdb',
    'accent-fg': '#ffffff',
    'accent-bg': 'rgba(59,91,219,.10)',
    'accent-line': 'rgba(59,91,219,.35)',
    'accent-hover': 'rgba(59,91,219,.18)',
    hover: 'rgba(59,91,219,.09)',
    danger: '#dc3552',
    shadow: '0 18px 48px rgba(19,19,22,.14), 0 2px 8px rgba(19,19,22,.10)',
    'tb-shadow': '0 8px 22px rgba(19,19,22,.14)'
  };
  var TB_BOTTOM = 18; // 距视口底部（参考图：16–20px）
  // 紧凑悬浮条：24px 按钮 + 4px 上下内边距 + 1px 边线 = 34px，与宿主 `.hai-toolbar`
  // （Board 选区条那一套）同高。状态胶囊靠它算「工具条上方」的落点。
  var TB_HEIGHT = 34;

  // 视口尺寸：position:fixed 的百分比与"夹在视口内"都该按初始包含块算，也就是
  // clientWidth/clientHeight（不含经典滚动条）。用 innerWidth 会让右下角的浮层
  // 压到滚动条底下。没有 documentElement 的极端情况退回 innerWidth。
  function viewportSize() {
    var de = document.documentElement;
    return {
      w: (de && de.clientWidth) || window.innerWidth || 0,
      h: (de && de.clientHeight) || window.innerHeight || 0
    };
  }

  // applyPalette 把一组 --hx-* 变量写到元素上。工具条 / 菜单 / composer 共用同一份
  // 色板，所以"菜单改了颜色、工具条没跟上"这种漂移不会发生。
  function applyPalette(el, dark) {
    var v = dark ? PALETTE_DARK : PALETTE_LIGHT;
    for (var k in v) {
      if (Object.prototype.hasOwnProperty.call(v, k)) {
        el.style.setProperty('--hx-' + k, v[k]);
      }
    }
    el.style.setProperty('--hx-sans', '-apple-system, BlinkMacSystemFont, "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei", sans-serif');
    el.style.setProperty('--hx-mono', 'ui-monospace, "SF Mono", Menlo, Consolas, monospace');
    el.setAttribute('data-hai-tone', dark ? 'dark' : 'light');
  }

  // 图标一律用内联 SVG（1.35px 描边、16px 网格）：字形图标（↗ ◐ ⧉）在不同系统上
  // 字重/基线都不一样，而且没有"看起来像工具"的语义。SVG 也不参与 textContent，
  // 菜单项的可读文案因此保持干净（menuSnapshot 的 label 就是纯文案）。
  var ICONS = {
    pointer: 'M4.4 2.6l7.2 5.4-3.3.4 1.7 3.3-1.5.8-1.7-3.4-2.4 2.1z',
    // 抓手/平移：四向箭头比"三根手指"更能让人一眼读出"拖动页面"（16px 下手指细节会糊）。
    hand: 'M8 2.8v10.4M2.8 8h10.4M6.4 4.4L8 2.8l1.6 1.6M6.4 11.6L8 13.2l1.6-1.6M4.4 6.4L2.8 8l1.6 1.6M11.6 6.4L13.2 8l-1.6 1.6',
    text: 'M4.2 3.9h7.6M8 3.9v8.2M6.3 12.1h3.4',
    comment: 'M3.6 3.8h8.8v6H7.9L5.2 12v-2.2H3.6z',
    more: 'M3.6 8h.01M8 8h.01M12.4 8h.01',
    // 星形以 viewBox 中心 8,8 对称；旧路径中心在 y=7，视觉上会"浮"在文字上方。
    spark: 'M8 2.4l1.3 4.3 4.3 1.3-4.3 1.3L8 13.6l-1.3-4.3L2.4 8l4.3-1.3z',
    reference: 'M4.6 11.4L11.4 4.6M6 4.6h5.4V10',
    color: 'M8 3.2l3.1 3.5a3.1 3.1 0 11-6.2 0z',
    parent: 'M8 12.6V4.2M4.6 7.6L8 4.2l3.4 3.4',
    copy: 'M5.8 5.8h6.4v6.4H5.8zM4 10.2V4.4a1 1 0 011-1h5.8',
    source: 'M5.8 5.2L3 8l2.8 2.8M10.2 5.2L13 8l-2.8 2.8',
    reload: 'M12.4 8a4.4 4.4 0 11-1.6-3.4M12.6 3.2v3h-3',
    exit: 'M3.8 3.8l8.4 8.4M12.2 3.8l-8.4 8.4'
  };

  function iconSvg(name) {
    var svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    svg.setAttribute('viewBox', '0 0 16 16');
    svg.setAttribute('fill', 'none');
    svg.setAttribute('stroke', 'currentColor');
    svg.setAttribute('stroke-width', '1.35');
    svg.setAttribute('stroke-linecap', 'round');
    svg.setAttribute('stroke-linejoin', 'round');
    svg.setAttribute('aria-hidden', 'true');
    svg.setAttribute('focusable', 'false');
    // 实心图标（指针/星星/三个点）要 fill，其余是描边；分开写比给每个 path 加属性短。
    var solid = name === 'spark';
    if (solid) {
      svg.setAttribute('fill', 'currentColor');
      svg.setAttribute('stroke', 'none');
    }
    var d = ICONS[name] || '';
    var path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
    path.setAttribute('d', d);
    if (name === 'more') {
      // 三个点用 2px 圆头线段画出来（stroke-width 1.35 的点几乎看不见）。
      svg.setAttribute('stroke-width', '2.4');
    }
    svg.appendChild(path);
    return svg;
  }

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
        // 选中态 = **只在选区内部**画一层极淡的蓝 + 1.5px 描边 + 呼吸灯。
        //
        // 为什么不再有外部遮罩：四块磨砂遮罩会把选区**旁边**的内容也糊掉（截图里右侧
        // 整块发灰），用户明确否掉了。现在外部页面完全不动 —— 不 blur、不 dim、不压暗；
        // 边界只由这条描边表达，"正在编辑哪一块"由呼吸灯提示。
        '.sel{position:fixed;pointer-events:none;box-sizing:border-box;',
        'background:rgba(138,160,255,.10);border:1.5px solid rgba(138,160,255,.85);',
        'box-shadow:inset 0 0 0 1px rgba(138,160,255,.25);border-radius:4px;z-index:3;',
        'animation:hai-breathe 2.4s ease-in-out infinite;}',
        '@keyframes hai-breathe{',
        '0%,100%{background:rgba(138,160,255,.06);box-shadow:inset 0 0 0 1px rgba(138,160,255,.35);}',
        '50%{background:rgba(138,160,255,.14);box-shadow:inset 0 0 0 1px rgba(138,160,255,.65);}}',
        // 减少动态偏好：呼吸灯关掉，静态高亮仍然在（信息不丢）。
        '@media (prefers-reduced-motion:reduce){.sel{animation:none;}}',
        '.marquee{position:fixed;pointer-events:none;box-sizing:border-box;',
        'border:1px dashed #2f7bd6;background:rgba(47,123,214,.08);}',
        '.tag{position:fixed;pointer-events:none;font:11px/16px ui-monospace,SFMono-Regular,Menlo,monospace;',
        'color:#fff;background:#2f7bd6;padding:0 4px;border-radius:3px;white-space:nowrap;z-index:4;}',
        // 外部遮罩（.spot 四块）已删除：clearSpotlight() 仍会清掉旧版本留下的节点，
        // 但新代码不再创建任何外部遮罩。
        // —— 设计模式的两块页面内浮层（工具条 / 右键菜单）——
        //
        // 色值全部走 --hx-* 变量（applyPalette() 按深/浅主题注入），换主题不改样式表。
        // 两条铁律：① 用**应用自己的黑曜石令牌**，不另造色；② 不出现暖棕/橙——
        // 浮层属于编辑器，颜色必须和宿主同一套，混搭会让人以为这是另一个软件。
        // 几何 = **宿主那套悬浮工具条的同一份配方**（desktop/app/src/components/toolbar.css，
        // 基准是 Board 选区条 `.board-selbar`）：4px 6px 4px 10px 内边距、6px 间距、
        // 10px 容器圆角、7px 按钮圆角、0 8px 22px 阴影、left:50% + translateX(-50%) 居中。
        // 这里拿不到宿主样式表（预览页的 Shadow DOM），所以是**镜像**，改一边要同步另一边。
        '.hai-tb{position:fixed;left:50%;transform:translateX(-50%);box-sizing:border-box;',
        'display:flex;flex-wrap:wrap;align-items:center;gap:6px;row-gap:4px;',
        'padding:4px 6px 4px 10px;',
        // 窄视口护栏：条本身绝不超过视口（居中 + translateX(-50%) 时，一旦超宽会
        // 左右各溢出一半，右侧的 Ask Agent 就只剩 "As"）。
        'max-width:calc(100vw - 24px);',
        'background:var(--hx-tb);border:1px solid var(--hx-line);border-radius:10px;',
        // 阴影配方与宿主一致（0 8px 22px），alpha 按主题调：深色压在亮页面上要更实才看得出
        // 分层，浅色照抄 .18 会脏。顶部 1px 高光（inset）保留 —— 黑曜石"有厚度"的关键。
        'box-shadow:var(--hx-tb-shadow),inset 0 1px 0 var(--hx-hl);',
        // 玻璃只在**这一侧**有意义：工具条浮在别人的页面上，底下的内容要透出来一点。
        'backdrop-filter:blur(16px) saturate(1.15);',
        '-webkit-backdrop-filter:blur(16px) saturate(1.15);',
        'font:11px/1.2 var(--hx-sans);color:var(--hx-fg);pointer-events:auto;z-index:2147483000;',
        // 入场只淡入、**不做位移动画**：工具条的 rect 是测试/宿主读的几何（距底 18px、
        // 按钮可点区域），translateY 会让头 160ms 内的测量值偏 6px —— 视觉上几乎看不出，
        // 却足以让"底部间距"这条断言变成抽奖。
        'animation:hai-tb-in .14s ease-out;}',
        '@keyframes hai-tb-in{from{opacity:0}to{opacity:1}}',
        // flex:0 0 26px —— 图标按钮不参与收缩（收缩会把图标挤成一条缝，看起来像坏图）。
        // 26×24 / 7px 圆角 = 宿主 `.hai-toolbar-icon` 的同一尺寸。
        '.hai-tb-btn{display:grid;place-items:center;flex:0 0 26px;width:26px;height:24px;padding:0;',
        'border:1px solid transparent;border-radius:7px;',
        'background:transparent;color:var(--hx-fg);cursor:pointer;',
        'transition:background .12s ease,border-color .12s ease,color .12s ease;}',
        '.hai-tb-btn:hover{background:var(--hx-hover);border-color:var(--hx-accent-line);}',
        '.hai-tb-btn:focus-visible{outline:none;box-shadow:inset 0 0 0 1px var(--hx-accent);color:var(--hx-fg);}',
        '.hai-tb-btn.on{background:var(--hx-accent-bg);color:var(--hx-accent);',
        'border-color:var(--hx-accent-line);}',
        '.hai-tb-btn:disabled{opacity:.36;cursor:default;}',
        '.hai-tb-btn:disabled:hover{background:transparent;border-color:transparent;}',
        '.hai-tb-btn svg{width:16px;height:16px;display:block;}',
        '.hai-tb-sep{width:1px;height:18px;margin:0 2px;background:var(--hx-line);flex:0 0 1px;}',
        // 带文字的按钮（Ask Agent）允许**收缩自己的文案**（ellipsis），但不许把图标/文字
        // 挤没；窄视口下还会由 syncToolbarDensity() 换成短标签（Ask）。它和图标键是
        // **同一套皮肤**，只是内容多了文字 —— 不是另一套“主按钮”。
        //
        // width:auto + min-width 是必须的：这个按钮同时带着 .hai-tb-btn（26px 方形图标键），
        // 不覆盖 width 就会被钉死成 26px —— 文案被 overflow:hidden 裁成 0 宽，只剩图标
        // （真机截图里 Ask Agent 只剩 "As" 就是这么来的）。
        '.hai-tb-text{display:flex;align-items:center;gap:4px;flex:0 1 auto;width:auto;min-width:48px;',
        'height:24px;padding:0 9px;margin-left:0;',
        'border:1px solid transparent;border-radius:7px;background:transparent;color:var(--hx-fg);',
        'font:11px/1 var(--hx-sans);cursor:pointer;white-space:nowrap;',
        'transition:background .12s ease,border-color .12s ease,color .12s ease;}',
        '.hai-tb-text:hover{background:var(--hx-hover);border-color:var(--hx-accent-line);}',
        '.hai-tb-text:focus-visible{outline:none;box-shadow:inset 0 0 0 1px var(--hx-accent);color:var(--hx-fg);}',
        // 图标盒统一 16×16（含带文字的 Ask Agent 的星号）：14 vs 16 混用会让一排图标
        // 看起来"一个大一个小" —— 用户最早报的就是"图标视觉大小不一致"。
        '.hai-tb-text svg{width:16px;height:16px;flex:0 0 16px;display:block;}',
        // line-height:1 + flex 居中：文字**盒**与 16px 图标盒同轴，星号与文字中心差 ≤1px。
        '.hai-tb-text span{overflow:hidden;text-overflow:ellipsis;white-space:nowrap;min-width:0;line-height:1;}',
        // 状态胶囊（工具条上方）：工具条左侧/上方显示「设计模式 · 已选 N 个 (tag#id)」。
        // 它同时是"打开属性面板"的入口（点一下 = design_action properties）。
        '.hai-pill{position:fixed;left:50%;transform:translateX(-50%);display:flex;align-items:center;gap:7px;',
        'box-sizing:border-box;max-width:min(560px,calc(100vw - 32px));height:26px;padding:0 11px;',
        'background:var(--hx-tb);border:1px solid var(--hx-line);border-radius:999px;color:var(--hx-fg);',
        'font:11.5px/1 var(--hx-sans);white-space:nowrap;',
        'box-shadow:var(--hx-shadow),inset 0 1px 0 var(--hx-hl);',
        'backdrop-filter:blur(14px);-webkit-backdrop-filter:blur(14px);pointer-events:auto;z-index:2147483001;}',
        '.hai-pill[data-has-target="1"]{cursor:pointer;}',
        '.hai-pill[data-has-target="1"]:hover{border-color:var(--hx-accent);}',
        '.hai-pill:focus-visible{outline:none;border-color:var(--hx-accent);}',
        '.hai-pill-dot{width:6px;height:6px;border-radius:50%;background:var(--hx-accent);flex:0 0 6px;}',
        '.hai-pill-txt{overflow:hidden;text-overflow:ellipsis;}',
        // 右键菜单：黑曜石卡片（240px / 14px 圆角 / 32px 行），图标 + 文案 + 快捷键。
        '.hai-ctx{position:fixed;width:240px;padding:6px;box-sizing:border-box;',
        'background:var(--hx-bg);color:var(--hx-fg);border:1px solid var(--hx-line-2);border-radius:14px;',
        'box-shadow:var(--hx-shadow);',
        'font:12px/1.45 var(--hx-sans);pointer-events:auto;z-index:2147483647;',
        'animation:hai-ctx-in .12s cubic-bezier(.2,.8,.2,1);transform-origin:top left;}',
        '@keyframes hai-ctx-in{from{opacity:0;transform:translateY(-4px) scale(.98)}to{opacity:1;transform:none}}',
        '.hai-ctx-head{padding:5px 9px 8px;margin-bottom:5px;border-bottom:1px solid var(--hx-line);',
        'color:var(--hx-muted);font:10px/1.5 var(--hx-mono);white-space:nowrap;overflow:hidden;text-overflow:ellipsis;}',
        '.hai-ctx-head b{display:inline-block;max-width:100%;vertical-align:bottom;overflow:hidden;',
        'text-overflow:ellipsis;color:var(--hx-fg);font:600 11px/1.4 var(--hx-mono);}',
        '.hai-ctx-item{display:flex;align-items:center;gap:10px;width:100%;height:32px;padding:0 9px;',
        'box-sizing:border-box;border:0;border-radius:9px;background:transparent;color:var(--hx-fg);',
        'font:12px/1 var(--hx-sans);text-align:left;cursor:pointer;white-space:nowrap;',
        'transition:background .1s ease,color .1s ease;}',
        '.hai-ctx-item:hover,.hai-ctx-item:focus-visible{background:var(--hx-hover);color:var(--hx-fg);outline:none;}',
        '.hai-ctx-item:focus-visible{box-shadow:inset 0 0 0 1px var(--hx-accent);}',
        '.hai-ctx-item.primary{background:var(--hx-accent-bg);color:var(--hx-accent);font-weight:600;',
        'box-shadow:inset 0 0 0 1px var(--hx-accent-line);}',
        '.hai-ctx-item.primary:hover,.hai-ctx-item.primary:focus-visible{background:var(--hx-accent-hover);}',
        '.hai-ctx-item:disabled{opacity:.4;cursor:default;}',
        '.hai-ctx-item:disabled:hover{background:transparent;color:var(--hx-fg);}',
        '.hai-ctx-item.danger{color:var(--hx-muted);}',
        '.hai-ctx-item.danger:hover,.hai-ctx-item.danger:focus-visible{color:var(--hx-danger);}',
        '.hai-ctx-ico{display:grid;place-items:center;width:16px;height:16px;flex:0 0 16px;',
        'background:transparent;color:var(--hx-muted);font:600 10px/1 var(--hx-mono);}',
        '.hai-ctx-ico svg{width:15px;height:15px;display:block;}',
        '.hai-ctx-item.primary .hai-ctx-ico{color:var(--hx-accent);}',
        '.hai-ctx-item.danger:hover .hai-ctx-ico{color:var(--hx-danger);}',
        '.hai-ctx-key{margin-left:auto;color:var(--hx-muted);font:9.5px var(--hx-mono);letter-spacing:.02em;}',
        '.hai-ctx-sep{height:1px;margin:5px 7px;background:var(--hx-line-2);opacity:.9;}',
        '.hai-more{width:196px;}',
        // 评论 / Ask composer：一个小卡片，贴在工具条上方（两个入口共用一个几何，见 placePageComposer）。
        '.hai-pop{position:fixed;width:300px;padding:8px;box-sizing:border-box;background:var(--hx-bg);',
        'color:var(--hx-fg);border:1px solid var(--hx-line-2);border-radius:14px;box-shadow:var(--hx-shadow);',
        'font:12px/1.45 var(--hx-sans);pointer-events:auto;z-index:2147483646;',
        'animation:hai-ctx-in .12s cubic-bezier(.2,.8,.2,1);}',
        // Ask 的正文通常比一条评论长（"把三张卡片排成一行，标题改成…"），给宽一点。
        '.hai-ask{width:320px;}',
        '.hai-pop-head{padding:2px 4px 8px;color:var(--hx-muted);font:10px/1.4 var(--hx-mono);',
        'white-space:nowrap;overflow:hidden;text-overflow:ellipsis;}',
        '.hai-pop-head b{color:var(--hx-fg);font:600 11px/1.4 var(--hx-mono);}',
        '.hai-pop-ta{display:block;width:100%;box-sizing:border-box;height:72px;max-height:160px;resize:none;',
        'padding:8px 9px;border:1px solid var(--hx-line-2);border-radius:9px;background:var(--hx-field);',
        'color:var(--hx-fg);font:12px/1.5 var(--hx-sans);outline:none;}',
        '.hai-pop-ta::placeholder{color:var(--hx-muted);}',
        '.hai-pop-ta:focus{border-color:var(--hx-accent);}',
        '.hai-pop-foot{display:flex;align-items:center;gap:6px;padding-top:8px;}',
        '.hai-pop-hint{flex:1;color:var(--hx-muted);font:9.5px/1.3 var(--hx-mono);',
        'white-space:nowrap;overflow:hidden;text-overflow:ellipsis;}',
        '.hai-btn{height:26px;padding:0 11px;border:1px solid var(--hx-line);border-radius:8px;background:transparent;',
        'color:var(--hx-fg);font:600 11.5px/1 var(--hx-sans);cursor:pointer;',
        'transition:background .1s ease,filter .1s ease;}',
        '.hai-btn:hover{background:var(--hx-hover);}',
        '.hai-btn:focus-visible{outline:none;box-shadow:inset 0 0 0 1px var(--hx-accent);}',
        '.hai-btn.primary{background:var(--hx-accent-solid);border-color:transparent;color:var(--hx-accent-fg);}',
        '.hai-btn.primary:hover{filter:brightness(1.06);}',
        '.hai-btn:disabled{opacity:.42;cursor:default;pointer-events:none;}'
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

  // 外部聚光/磨砂遮罩已经整体删除（用户否决：它会把选区旁边的内容也糊掉）。
  // 选中的视觉只剩 drawSelection() 里那个 .sel（内部半透明蓝 + 1.5px 描边 + 呼吸灯）。
  // clearSpotlight() 保留：它只负责清掉旧版本可能留下的 .spot* 节点。

  function setMarkRect(el, rect) {
    el.style.left = Math.round(rect.left) + 'px';
    el.style.top = Math.round(rect.top) + 'px';
    el.style.width = Math.max(0, Math.round(rect.width)) + 'px';
    el.style.height = Math.max(0, Math.round(rect.height)) + 'px';
  }

  // 只丢掉某一类标记（不动别的层）：hover 每帧都在变，不能顺手把选中层也重建。
  function dropMarks(className) {
    if (!overlay) {
      return;
    }
    for (var i = overlay.marks.length - 1; i >= 0; i--) {
      var m = overlay.marks[i];
      if (String(m.className || '') !== className) {
        continue;
      }
      if (m.parentNode) {
        m.parentNode.removeChild(m);
      }
      overlay.marks.splice(i, 1);
    }
  }

  // 选中层：数量变了才重建，否则原地复用。
  // 为什么：`.sel` 上有 2.4s 的呼吸动画，元素重新插入会让动画从头播 —— 滚动时每帧
  // 重建 = 呼吸灯永远停在第一帧，看起来像"根本没动"。
  function ensureSelMarks() {
    var o = ensureOverlay();
    var sels = [];
    for (var i = 0; i < o.marks.length; i++) {
      if (String(o.marks[i].className || '') === 'sel') {
        sels.push(o.marks[i]);
      }
    }
    if (sels.length !== state.selected.length) {
      dropMarks('sel');
      sels = [];
      for (var j = 0; j < state.selected.length; j++) {
        sels.push(makeMark('sel', rectOf(state.selected[j])));
      }
    }
    return sels;
  }

  function drawSelection() {
    dropMarks('hover');
    dropMarks('marquee');
    var sels = ensureSelMarks();
    for (var k = 0; k < sels.length; k++) {
      setMarkRect(sels[k], rectOf(state.selected[k]));
    }
    // 这里**不再**调用 drawSpotlight()：外部一个像素都不动。
    // 也不再画元素标签：身份信息由底部状态胶囊（设计模式 · 已选 N 个 (tag#id)）说清。
  }

  function drawHover(el) {
    // 只重画 hover 这一层；选中层原地不动（否则鼠标一动呼吸灯就重启一次）。
    dropMarks('hover');
    if (el) {
      makeMark('hover', rectOf(el));
    }
    ensureSelMarks(); // 拖拽的 clearMarks 可能把选中层清掉过：数量不匹配时补回来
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

  // ——————————————— design_action：工具条/菜单 → 宿主的唯一上行通道 ———————————————
  //
  // 与 context_action 的分工（产品边界，别混）：
  //   · context_action = **元素级动作**，右键菜单的既有契约（reference / focus_text /
  //     focus_color / focus_font-size / parent / copy_selector / open_source），一个名字
  //     都不能改。
  //   · design_action = **模式与全局入口**：select | hand | text | comment | ask |
  //     properties | reload | exit。其中 comment 是 design4 的 comment 模式（一条带选区的
  //     prompt），properties 由状态胶囊触发，exit 由工具条右侧的「退出设计」触发
  //     （右键菜单里没有退出；页面只发意图，真正的退出由宿主做）。
  // 两者都只描述"用户点了什么 + 当前选区是谁"，副作用（剪贴板、打开源码、重载、展开
  // 属性面板、退出设计、发对话）全在宿主做 —— 页面拿不到这些能力，也不该拿。
  //
  // 每条都带 tool / phase / count：宿主可以只看 tool 镜像工具状态，也可以按 phase 区分
  // "用户切了工具"（phase:tool）与"用户用这个工具点了元素"（phase:element）。
  function designTargetInfo() {
    var el = state.selected.length ? state.selected[0] : null;
    var selectors = [];
    for (var i = 0; i < state.selected.length; i++) {
      selectors.push(cssPath(state.selected[i]));
    }
    var text = '';
    if (el) {
      try {
        text = clipText(el.textContent).text.slice(0, 80);
      } catch (e) {
        text = '';
      }
    }
    return {
      selector: el ? cssPath(el) : '',
      tag: el ? (el.tagName || '').toLowerCase() : '',
      dataSrc: el && el.getAttribute ? el.getAttribute('data-src') || '' : '',
      text: text,
      count: state.selected.length,
      selectors: selectors,
      kind: state.selectedKind || ''
    };
  }

  function sendDesignAction(action, extra) {
    var payload = basePayload();
    payload.action = action;
    payload.tool = state.tool;
    var info = designTargetInfo();
    for (var k in info) {
      if (Object.prototype.hasOwnProperty.call(info, k)) {
        payload[k] = info[k];
      }
    }
    if (extra) {
      for (var e in extra) {
        if (Object.prototype.hasOwnProperty.call(extra, e)) {
          payload[e] = extra[e];
        }
      }
    }
    send('design_action', payload);
    return payload;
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

  // —— 设计模式的状态胶囊（工具条上方）——
  //
  // 它是"当前选区"的回显（不是一条只播报一次的通知），也是属性面板的入口：
  // 点一下 = design_action properties（宿主展开属性面板并聚焦）。
  function pillEl() {
    var ov = ensureOverlay();
    var root = ov.root || ov.host; // 旧 WebView 没有 shadow root：退化成 light DOM
    var el = root.querySelector ? root.querySelector('#hai-design-pill') : null;
    if (!el) {
      el = document.createElement('button');
      el.type = 'button';
      el.id = 'hai-design-pill';
      // 保留 .hai-design-pill 这个类名：页面侧/测试里可能按它找胶囊（id 一样好用，
      // 但类名不花任何代价，能留就留）。
      el.className = 'hai-pill hai-design-pill';
      el.setAttribute('aria-live', 'polite');
      el.style.cssText = 'position:fixed;left:50%;bottom:' + (TB_BOTTOM + TB_HEIGHT + 10) + 'px;' +
        'transform:translateX(-50%);display:none;';
      applyPalette(el, themeOf() === 'dark');
      var dot = document.createElement('span');
      dot.className = 'hai-pill-dot';
      dot.setAttribute('aria-hidden', 'true');
      var txt = document.createElement('span');
      txt.className = 'hai-pill-txt';
      el.appendChild(dot);
      el.appendChild(txt);
      el.addEventListener('click', function (ev) {
        ev.preventDefault();
        ev.stopPropagation();
        // 没有选区时点它没有意义：宁可什么都不发，也不发一条"空属性"给宿主。
        if (!state.selected.length) {
          return;
        }
        sendDesignAction('properties', { phase: 'pill' });
      });
      root.appendChild(el);
    }
    return el;
  }

  // 状态文案（参考图的格式）：设计模式 · 已选 N 个 (tag#id)
  function statusText() {
    if (!state.selected.length) {
      return '设计模式 · 点击选择元素';
    }
    if (state.selected.length === 1) {
      return '设计模式 · 已选 1 个 (' + crumbOf(state.selected[0]) + ')';
    }
    return '设计模式 · 已选 ' + state.selected.length + ' 个';
  }

  // —— 设计模式工具条（页面内悬浮，不是宿主底部 dock）——
  //
  // 为什么画在页面里：WebContentsView 恒合成在宿主 DOM 之上，宿主画的浮层会被预览
  // 画面盖住。工具条必须"贴着被编辑的页面"，所以它只能是页面内的元素 —— 这也正好
  // 让它天然浮在内容之上、又不占页面布局。
  //
  // 只有工具条自己开 pointer-events:auto（宿主 div 是 none），条外一个像素都不挡。
  //
  // 工具集刻意只有三件：select / hand / text。note / frame / arrow 这类画布工具属于
  // 设计工具，不属于 Design Mode（它改的是**已有页面**的文案与样式），渲染出来只会是
  // 假入口 —— 点了没反应比没有更糟。

  function currentToolbar() {
    if (!overlay) {
      return null;
    }
    var root = overlay.root || overlay.host;
    return root.querySelector ? root.querySelector('#hai-design-toolbar') : null;
  }

  function tbSep() {
    var s = document.createElement('span');
    s.className = 'hai-tb-sep';
    s.setAttribute('aria-hidden', 'true');
    return s;
  }

  function tbButton(toolbar, kind, id, opts) {
    var b = document.createElement('button');
    b.type = 'button';
    var o = opts || {};
    b.className = 'hai-tb-btn' + (o.text ? ' hai-tb-text' : '');
    b.setAttribute('data-hai-' + kind, id);
    b.setAttribute('title', o.title || id);
    b.setAttribute('data-hai-title', o.title || id);
    b.setAttribute('aria-label', o.title || id);
    if (kind === 'tool') {
      b.setAttribute('aria-pressed', 'false');
    }
    if (o.icon) {
      b.appendChild(iconSvg(o.icon));
    }
    if (o.text) {
      var t = document.createElement('span');
      t.textContent = o.text;
      b.appendChild(t);
    }
    toolbar.appendChild(b);
    return b;
  }

  function toolbarEl() {
    var ov = ensureOverlay();
    var root = ov.root || ov.host;
    var el = root.querySelector ? root.querySelector('#hai-design-toolbar') : null;
    if (el) {
      return el;
    }
    el = document.createElement('div');
    el.id = 'hai-design-toolbar';
    el.className = 'hai-tb hai-design-toolbar';
    el.setAttribute('role', 'toolbar');
    el.setAttribute('aria-label', '设计工具');
    el.style.cssText = 'bottom:' + TB_BOTTOM + 'px;display:none;';
    applyPalette(el, themeOf() === 'dark');
    tbButton(el, 'tool', 'select', { icon: 'pointer', title: '选择 (V)' });
    tbButton(el, 'tool', 'hand', { icon: 'hand', title: '抓手 (H)：暂停点选，页面可以正常滚动' });
    tbButton(el, 'tool', 'text', { icon: 'text', title: '文本 (T)：点元素改文案' });
    el.appendChild(tbSep());
    // 评论 = design4 的 comment 模式：选一个区域 → 写一句 → 交给宿主走 Ask 同一条链路。
    // 工具条只做"模式与全局入口"，元素级编辑（改文案/改颜色/改字号）只在右键菜单里。
    tbButton(el, 'act', 'comment', { icon: 'comment', title: '评论：对当前选区写一条评论' });
    tbButton(el, 'act', 'more', { icon: 'more', title: '更多' });
    el.appendChild(tbSep());
    tbButton(el, 'act', 'ask-agent', { icon: 'spark', text: 'Ask Agent', title: 'Ask Agent：带着当前选区提问' });
    el.appendChild(tbSep());
    // 退出设计是**唯一**常驻 chrome 里的退出入口（右键菜单里没有退出）。
    // 页面只发 design_action exit，真正的退出由宿主做（它才知道 wanted/enabled 的账）。
    tbButton(el, 'act', 'exit', { icon: 'exit', title: '退出设计模式 (Esc)' });
    el.addEventListener('click', onToolbarClick);
    root.appendChild(el);
    return el;
  }

  // 窄视口密度：<900px 时 Ask Agent 收成「图标 + Ask」。
  //
  // 为什么按视口宽度而不是"量一次有没有溢出"：溢出判据要先布局再改文案，会闪一帧；
  // 而 800–900px 是必须完整显示的现实区间（截图验收就是 877px）。title/aria-label
  // 始终是完整的 "Ask Agent：…"，短标签只影响视觉，不丢语义。
  function syncToolbarDensity() {
    var tb = currentToolbar();
    if (!tb) {
      return;
    }
    var compact = viewportSize().w < 900;
    tb.setAttribute('data-compact', compact ? '1' : '0');
    var label = tb.querySelector ? tb.querySelector('.hai-tb-text span') : null;
    if (label) {
      var want = compact ? 'Ask' : 'Ask Agent';
      if (label.textContent !== want) {
        label.textContent = want;
      }
    }
  }

  function showToolbar() {
    if (!state.design) {
      return;
    }
    var tb = toolbarEl();
    applyToolState(tb);
    syncToolbarTargets();
    syncToolbarDensity();
    tb.style.display = 'flex';
  }

  function hideToolbar() {
    hideMoreMenu();
    hidePageComposer();
    var tb = currentToolbar();
    if (tb) {
      tb.style.display = 'none';
    }
  }

  // 依赖选区的入口（目前只有「评论」）在没有选区时禁用：按钮在那儿却点了没反应，
  // 比不渲染更像假按钮。Ask Agent 不禁用 —— 不带选区提问是合法用法。
  function syncToolbarTargets() {
    var tb = currentToolbar();
    if (!tb || !tb.querySelector) {
      return;
    }
    var has = state.selected.length > 0;
    var names = ['comment'];
    for (var i = 0; i < names.length; i++) {
      var b = tb.querySelector('[data-hai-act="' + names[i] + '"]');
      if (!b) {
        continue;
      }
      b.disabled = !has;
      b.setAttribute('aria-disabled', has ? 'false' : 'true');
      var base = b.getAttribute('data-hai-title') || b.getAttribute('title') || '';
      b.title = has ? base : '先选一个元素';
    }
  }

  function applyToolState(tb) {
    var btns = tb.querySelectorAll ? tb.querySelectorAll('[data-hai-tool]') : [];
    for (var i = 0; i < btns.length; i++) {
      var on = btns[i].getAttribute('data-hai-tool') === state.tool;
      btns[i].setAttribute('aria-pressed', on ? 'true' : 'false');
      if (on) {
        btns[i].classList.add('on');
      } else {
        btns[i].classList.remove('on');
      }
    }
  }

  // setTool 是工具切换的**唯一出口**：工具条按钮、快捷键 V/H/T、
  // `__HAI_INSPECTOR__.setTool`（宿主/测试）都走它。
  //
  // silent=true 只改页面侧状态、不发消息（退出设计时复位用：那时宿主已经在关了）。
  function setTool(tool, silent) {
    var t = tool === 'hand' || tool === 'text' ? tool : 'select';
    var changed = state.tool !== t;
    state.tool = t;
    applyCursor();
    hideMoreMenu();
    hidePageComposer();
    var tb = currentToolbar();
    if (tb) {
      applyToolState(tb);
    }
    if (changed && !silent) {
      // 工具切换也是一条 design_action（action = select|hand|text, phase = tool）：
      // 宿主据此镜像状态（比如暂时收起自己的点选光标）。工具本身的行为在页面侧已经
      // 生效，所以宿主不回执也不影响可用性。
      sendDesignAction(t, { phase: 'tool' });
    }
    return t;
  }

  // 光标是工具的唯一"页面侧可见副作用"：抓手必须让页面看起来是能抓的，
  // 文本工具必须是 I 型（点下去之前用户就得知道会发生什么）。
  function applyCursor() {
    if (!state.enabled) {
      return;
    }
    var c = state.tool === 'hand' ? 'grab' : state.tool === 'text' ? 'text' : 'crosshair';
    try {
      document.documentElement.style.cursor = c;
    } catch (e) {
      /* 忽略 */
    }
  }

  function onToolbarClick(ev) {
    var t = ev.target;
    // 点在 SVG / path 上：一路往上找到按钮（shadow 内部的 parentNode 链）。
    while (t && t !== ev.currentTarget &&
      !(t.getAttribute && (t.getAttribute('data-hai-tool') || t.getAttribute('data-hai-act')))) {
      t = t.parentNode;
    }
    if (!t || !t.getAttribute) {
      return;
    }
    var tool = t.getAttribute('data-hai-tool');
    if (tool) {
      ev.preventDefault();
      setTool(tool);
      return;
    }
    var act = t.getAttribute('data-hai-act');
    if (!act) {
      return;
    }
    ev.preventDefault();
    // 评论 / Ask Agent 都是"页面内 composer"：再点一次 = 收起（和 more 一样是开关）；
    // 另一个 composer 开着时切过来 —— 同一块屏幕、同一个底部锚点，一次只开一张。
    // 两者都不在**打开**时发消息：打开是纯页面侧的事，点了「发送」才上行一条
    // design_action（comment / ask），宿主那条链路不需要区分"打开"和"输入"。
    if (act === 'comment' || act === 'ask-agent') {
      var want = act === 'comment' ? 'comment' : 'ask';
      var open = currentPopover();
      var wasOpen = !!open && composerKind(open) === want;
      hidePageComposer();
      if (!wasOpen) {
        if (want === 'comment') {
          openCommentComposer();
        } else {
          openAskComposer();
        }
      }
      return;
    }
    hidePageComposer();
    if (act === 'more') {
      toggleMoreMenu();
      return;
    }
    hideMoreMenu();
    if (act === 'exit') {
      // 不在这里 setDesign(false)：退出是宿主的决定（它要清 wanted/关面板/可能还要
      // 处理未落盘草稿）。页面擅自退出会让宿主状态与页面分叉。
      sendDesignAction('exit', { phase: 'button' });
      return;
    }
  }

  // —— 工具条的「更多…」——
  //
  // 这里只放**全局**动作（重载 / 清空选区）：元素级动作（复制选择器 / 打开源码）
  // 在右键菜单里，退出设计在宿主 dock 的状态条上 —— 两处都不在这里重复。
  // 菜单复用右键菜单的同一套样式，位置贴着 more 按钮往上弹（工具条在底部）。
  function currentMoreMenu() {
    if (!overlay) {
      return null;
    }
    var root = overlay.root || overlay.host;
    return root.querySelector ? root.querySelector('#hai-design-more') : null;
  }

  function hideMoreMenu() {
    var el = currentMoreMenu();
    if (!el) {
      return false;
    }
    if (el.parentNode) {
      el.parentNode.removeChild(el);
    }
    return true;
  }

  function toggleMoreMenu() {
    if (currentMoreMenu()) {
      hideMoreMenu();
      return;
    }
    showMoreMenu();
  }

  function onMorePick(action) {
    hideMoreMenu();
    if (action === 'clear') {
      // 纯页面侧动作（清空选区 → selection_changed kind:none，宿主已认识），
      // 不需要再发一条 design_action 让宿主猜。
      clearSelection();
      return;
    }
    sendDesignAction(action, { phase: 'more' });
  }

  function showMoreMenu() {
    hideMoreMenu();
    hidePageComposer();
    var tb = currentToolbar();
    if (!tb) {
      return;
    }
    var ov = ensureOverlay();
    var root = ov.root || ov.host;
    var menu = document.createElement('div');
    menu.id = 'hai-design-more';
    menu.className = 'hai-ctx hai-more hai-ctx-obsidian';
    menu.setAttribute('role', 'menu');
    menu.setAttribute('aria-label', '更多');
    applyPalette(menu, themeOf() === 'dark');
    // 只放**全局**动作：元素级的复制选择器/在源代码中打开属于右键菜单，
    // 退出设计属于宿主 dock 的状态条（唯一出口）—— 两处都不在这里重复。
    ctxButton(menu, '重新加载', 'reload', { icon: 'reload', key: '⌘R', pick: onMorePick });
    ctxButton(menu, '清空选区', 'clear', { icon: 'exit', key: 'Esc', pick: onMorePick, disabled: !state.selected.length });
    menu.addEventListener('keydown', onMenuKeyDown);
    root.appendChild(menu);
    // 位置：以 more 按钮为锚，先量再摆（菜单宽度是固定的，但视口可能很窄）。
    var btn = tb.querySelector ? tb.querySelector('[data-hai-act="more"]') : null;
    var anchor = (btn || tb).getBoundingClientRect();
    var r = menu.getBoundingClientRect();
    var vp = viewportSize();
    var left = anchor.left + anchor.width / 2 - r.width / 2;
    left = Math.max(8, Math.min(left, vp.w - r.width - 8));
    var top = anchor.top - r.height - 8;
    if (top < 8) {
      top = Math.min(vp.h - r.height - 8, anchor.bottom + 8);
    }
    menu.style.left = Math.round(left) + 'px';
    menu.style.top = Math.round(Math.max(8, top)) + 'px';
    var first = menu.querySelector ? menu.querySelector('.hai-ctx-item') : null;
    if (first) {
      first.focus();
    }
  }

// —— 页面内 composer（评论 / Ask Agent）——
  //
  // 两个入口共用**同一张浮层与同一套几何**，只差文案与上行 action：
  //   · 评论    → design_action comment（正文 + 选区身份），宿主自动提交一条带选区的请求；
  //   · Ask     → design_action ask（phase:composer），宿主把它交给 Ask 管线**隐藏提交**
  //               （不再把宿主的 BoardAsk 顶栏拉到页面顶部 —— 输入框和选区必须贴在一起）。
  // 为什么 Ask 也在页面里打字：用户的眼睛（和选区）都在这个浮层旁边；输入框跑到宿主右栏的
  // 顶部，等于"在屏幕另一头打字改这一块"。
  //
  // 浮层的定位规则只有一条：**贴在触发按钮正上方**，不压工具条、不压状态胶囊，
  // 夹在视口内 —— 工具条在页面底部，往下弹一定出屏。
  var COMPOSERS = {
    comment: {
      id: 'hai-design-comment',
      cls: 'hai-comment',
      action: 'comment',
      anchor: 'comment',
      aria: '评论',
      label: '评论内容',
      placeholder: '说这条评论：要改什么？（⌘↵ 发送）',
      needsTarget: true
    },
    ask: {
      id: 'hai-design-ask',
      cls: 'hai-ask',
      action: 'ask',
      anchor: 'ask-agent',
      aria: '让 Agent 改这块页面',
      label: '给 Agent 的要求',
      placeholder: '让 Agent 改这块页面…（⌘↵ 发送）',
      needsTarget: false // 没选区提问是合法用法：整块页面
    }
  };

  function composerConfig(kind) {
    return COMPOSERS[kind === 'ask' ? 'ask' : 'comment'];
  }

  function currentPopover() {
    if (!overlay) {
      return null;
    }
    var root = overlay.root || overlay.host;
    return root.querySelector ? root.querySelector('#hai-design-comment, #hai-design-ask') : null;
  }

  function composerKind(pop) {
    return pop && pop.id === 'hai-design-ask' ? 'ask' : 'comment';
  }

  function hidePageComposer() {
    var pop = currentPopover();
    if (!pop) {
      return false;
    }
    if (pop.parentNode) {
      pop.parentNode.removeChild(pop);
    }
    return true;
  }

  // 顶部那一行就是"这次改动作用在哪儿"：有选区 = 已选 N 个 · 标签/选择器，
  // 没有 = 未选中 · 整块页面。它与胶囊同一套措辞（N 个），用户不用学第二种说法。
  function composerHead(kind) {
    var n = state.selected.length;
    var head = document.createElement('div');
    head.className = 'hai-pop-head';
    var strong = document.createElement('b');
    strong.textContent = kind === 'ask' ? (n ? '已选 ' + n + ' 个' : '未选中') : '评论';
    var where = document.createElement('span');
    var crumb = n ? crumbOf(state.selected[0]) : '整块页面';
    where.textContent = ' · ' + crumb;
    head.appendChild(strong);
    head.appendChild(where);
    return head;
  }

  function openPageComposer(kind) {
    var cc = composerConfig(kind);
    if (cc.needsTarget && !state.selected.length) {
      return false; // 没有选区就没有评论对象（按钮此时也是 disabled）
    }
    var existing = currentPopover();
    if (existing) {
      if (composerKind(existing) === kind) {
        var ta0 = existing.querySelector ? existing.querySelector('.hai-pop-ta') : null;
        if (ta0) {
          ta0.focus();
        }
        return true;
      }
      hidePageComposer(); // 另一个 composer 开着：一次只开一张（同一块屏幕，同一个底部锚点）
    }
    var tb = currentToolbar();
    if (!tb) {
      return false;
    }
    var ov = ensureOverlay();
    var root = ov.root || ov.host;
    hideMoreMenu();
    var pop = document.createElement('div');
    pop.id = cc.id;
    pop.className = 'hai-pop ' + cc.cls;
    pop.setAttribute('role', 'dialog');
    pop.setAttribute('aria-label', cc.aria);
    applyPalette(pop, themeOf() === 'dark');
    pop.appendChild(composerHead(kind));

    var ta = document.createElement('textarea');
    ta.className = 'hai-pop-ta';
    ta.setAttribute('aria-label', cc.label);
    ta.setAttribute('placeholder', cc.placeholder);
    pop.appendChild(ta);

    var foot = document.createElement('div');
    foot.className = 'hai-pop-foot';
    var hint = document.createElement('span');
    hint.className = 'hai-pop-hint';
    hint.textContent = '⌘↵ 发送 · Esc 取消';
    var cancel = document.createElement('button');
    cancel.type = 'button';
    cancel.className = 'hai-btn';
    cancel.setAttribute('data-hai-pop', 'cancel');
    cancel.textContent = '取消';
    var sendBtn = document.createElement('button');
    sendBtn.type = 'button';
    sendBtn.className = 'hai-btn primary';
    sendBtn.setAttribute('data-hai-pop', 'send');
    sendBtn.textContent = '发送';
    sendBtn.disabled = true; // 空内容不发：发送键从"不可用"开始，输入后才亮
    foot.appendChild(hint);
    foot.appendChild(cancel);
    foot.appendChild(sendBtn);
    pop.appendChild(foot);

    function sync() {
      sendBtn.disabled = String(ta.value || '').trim().length === 0;
    }
    function submit() {
      var text = String(ta.value || '').trim();
      if (!text) {
        return;
      }
      var info = designTargetInfo();
      if (kind === 'ask') {
        // Ask 的 payload 就是一条 prompt：正文 + 这次作用在哪个产物的哪一版 + 选区身份。
        // selector/tag/count/dataSrc 显式带上（sendDesignAction 也会填，但这两个入口共用
        // 一份契约，测试直接读 payload 就知道"宿主拿到了什么"）。
        sendDesignAction('ask', {
          text: text,
          phase: 'composer',
          elementText: info.text,
          selector: info.selector,
          tag: info.tag,
          count: info.count,
          dataSrc: info.dataSrc,
          artifactId: cfg.artifactId || '',
          version: cfg.version || 0
        });
      } else {
        // 评论：正文 + 当前选区身份。elementText 单独带上（不覆盖 text）。
        sendDesignAction('comment', { text: text, elementText: info.text, phase: 'composer' });
      }
      hidePageComposer();
    }
    ta.addEventListener('input', sync);
    ta.addEventListener('keydown', function (ev) {
      // 输入框里的按键属于输入框：别让页面的 V/H/T、↑↓ 快捷键看到。
      ev.stopPropagation();
      if (ev.key === 'Enter' && (ev.metaKey || ev.ctrlKey)) {
        ev.preventDefault();
        submit();
        return;
      }
      if (ev.key === 'Escape') {
        ev.preventDefault();
        hidePageComposer();
      }
    });
    cancel.addEventListener('click', function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      hidePageComposer();
    });
    sendBtn.addEventListener('click', function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      submit();
    });
    pop.addEventListener('keydown', function (ev) {
      if (ev.key === 'Escape') {
        ev.preventDefault();
        ev.stopPropagation();
        hidePageComposer();
      }
    });

    root.appendChild(pop);
    var btn = tb.querySelector ? tb.querySelector('[data-hai-act="' + cc.anchor + '"]') : null;
    placePageComposer(pop, (btn || tb).getBoundingClientRect(), root);
    ta.focus();
    return true;
  }

  // composer 的几何（两个入口共用，行为与评论 composer 原先的内联版本一致）：
  //   ① 水平以触发按钮中心对齐，再夹进视口；
  //   ② 垂直贴在按钮**上方**（工具条在底部，往下弹一定出屏）；
  //   ③ 不许压住状态胶囊：胶囊是"当前选了什么"的唯一回显，而 .hai-pop 的
  //      z-index(2147483646) > 胶囊(2147483001) —— 不抬就必然盖住。抬到胶囊之上，
  //      空间不够时内部滚动，而不是顶出屏幕。
  function placePageComposer(pop, anchorRect, root) {
    var r = pop.getBoundingClientRect();
    var vp = viewportSize();
    var left = anchorRect.left + anchorRect.width / 2 - r.width / 2;
    left = Math.max(8, Math.min(left, vp.w - r.width - 8));
    var pill = root.querySelector ? root.querySelector('#hai-design-pill') : null;
    var pillTop = pill && pill.style.display !== 'none' ? pill.getBoundingClientRect().top : vp.h;
    var top = anchorRect.top - r.height - 8;
    if (top + r.height > pillTop - 8) {
      top = pillTop - 8 - r.height; // 抬到胶囊之上
    }
    pop.style.maxHeight = Math.round(Math.max(120, pillTop - 16 - 8)) + 'px';
    pop.style.overflowY = 'auto';
    if (top < 8) {
      // 抬升后仍然出屏（面板很矮 / 胶囊很高）：退回"贴按钮下方"，但要再夹一次胶囊。
      top = Math.min(vp.h - r.height - 8, anchorRect.bottom + 8);
      if (top + r.height > pillTop - 8) {
        top = pillTop - 8 - r.height;
      }
    }
    pop.style.left = Math.round(left) + 'px';
    pop.style.top = Math.round(Math.max(8, top)) + 'px';
    return { x: pop.getBoundingClientRect().left, y: pop.getBoundingClientRect().top };
  }

  function openCommentComposer() {
    return openPageComposer('comment');
  }

  function openAskComposer() {
    return openPageComposer('ask');
  }

  // showPill 每次都重写文案：胶囊是"当前选区"的回显，不是一条只播报一次的通知。
  function showPill() {
    if (!state.design) {
      return;
    }
    showToolbar(); // 胶囊和工具条同生同死：任何"该显示胶囊"的路径都该有工具条
    var el = pillEl();
    var txt = el.querySelector ? el.querySelector('.hai-pill-txt') : null;
    var text = statusText();
    if (txt) {
      txt.textContent = text;
    } else {
      el.textContent = text;
    }
    el.setAttribute('data-has-target', state.selected.length ? '1' : '0');
    syncToolbarTargets();
    el.setAttribute('aria-label', state.selected.length ? text + '，打开属性面板' : text);
    el.style.display = 'flex';
  }

  function hidePill() {
    hideToolbar();
    if (!overlay) {
      return;
    }
    var root = overlay.root || overlay.host;
    var el = root.querySelector ? root.querySelector('#hai-design-pill') : null;
    if (el) {
      el.style.display = 'none';
    }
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

  // 页面内面包屑（#hai-design-crumb）已删除：Design Mode 只保留底部悬浮工具条，
  // 不再有第二个常驻 chrome。层级的只读字符串仍由 breadcrumbOf() 提供（宿主/测试用），
  // 但不再渲染成 DOM —— 点祖先改用右键菜单的「选中父级」。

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

  // 两个菜单（右键菜单 / 工具条的「更多…」）共用这一套键盘处理：
  // ↑↓ 在项之间移动、Home/End 到首尾、Enter/Space 由原生 button 触发 click、
  // Esc 收起。菜单自己可能是那个菜单，所以用 currentTarget 而不是按 id 去找。
  function menuItems(menu) {
    var out = [];
    var all = menu.querySelectorAll ? menu.querySelectorAll('.hai-ctx-item') : [];
    for (var i = 0; i < all.length; i++) {
      out.push(all[i]);
    }
    return out;
  }

  // 当前焦点项的下标。closed shadow 的 document.activeElement 会被重定向成 host，
  // 所以要从菜单所在的 shadow root 读；读不到就退回上一次记住的下标（键盘激活必须
  // 有一个确定的 focusIndex，不能"看起来在哪儿就在哪儿"）。
  function menuFocusIndex(menu, items) {
    var root = menu.getRootNode ? menu.getRootNode() : null;
    var active = root && root.activeElement ? root.activeElement : null;
    var at = items.indexOf(active);
    if (at >= 0) {
      return at;
    }
    var last = typeof menu.__haiIndex === 'number' ? menu.__haiIndex : 0;
    return Math.max(0, Math.min(last, items.length - 1));
  }

  function focusMenuItem(menu, items, idx) {
    if (!items.length) {
      return;
    }
    var n = ((idx % items.length) + items.length) % items.length;
    menu.__haiIndex = n;
    items[n].focus();
  }

  // 键盘激活：**不依赖原生按钮的 Enter/Space 默认动作**。
  //
  // 为什么：真机（Electron + webContents.sendInputEvent）上 Enter 不会产生原生 click，
  // 菜单看起来"按了没反应"；而且各引擎的原生时机还不一样（Enter 在 keydown、Space 在
  // keyup）。所以这里自己取 focusIndex → 调该项的 click()（与鼠标点击走**同一条**处理器）。
  //
  // 防重：合成 click 之后打一个时间戳，ctxButton 的 click 处理器会丢掉紧随其后的原生
  // click —— 否则一次 Enter 会跑两遍（真机/真浏览器都可能）。
  function activateMenuItem(menu, items) {
    var idx = menuFocusIndex(menu, items);
    var item = items[idx];
    if (!item || item.disabled) {
      return false;
    }
    menu.__haiIndex = idx;
    // 先把上一枚时间戳清掉：这一次合成的 click 绝不能被"上一次键盘激活"的戳挡掉。
    menu.__haiKeyAt = 0;
    item.click();
    menu.__haiKeyAt = Date.now(); // 在 click() 之后打戳：挡住浏览器随后补发的原生 click
    return true;
  }

  function onMenuKeyDown(ev) {
    var menu = ev.currentTarget;
    if (!menu || !menu.querySelectorAll) {
      return;
    }
    var items = menuItems(menu);
    if (!items.length) {
      return;
    }
    var at = menuFocusIndex(menu, items);
    if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
      ev.preventDefault();
      ev.stopPropagation();
      focusMenuItem(menu, items, at + (ev.key === 'ArrowDown' ? 1 : -1));
      return;
    }
    if (ev.key === 'Home' || ev.key === 'End') {
      ev.preventDefault();
      ev.stopPropagation();
      focusMenuItem(menu, items, ev.key === 'Home' ? 0 : items.length - 1);
      return;
    }
    if (ev.key === 'Enter' || ev.key === ' ' || ev.key === 'Spacebar') {
      ev.preventDefault();
      ev.stopPropagation();
      activateMenuItem(menu, items);
      return;
    }
    if (ev.key === 'Escape') {
      ev.preventDefault();
      ev.stopPropagation();
      if (menu.id === 'hai-design-more') {
        hideMoreMenu();
      } else {
        hideContextMenu();
      }
    }
  }

  function ctxSep() {
    var s = document.createElement('div');
    s.className = 'hai-ctx-sep';
    s.setAttribute('role', 'separator');
    return s;
  }

  // ctxButton 同时服务右键菜单与「更多…」：
  //   · 右键菜单：点击 → send('context_action', {action, selector, dataSrc, tag})，
  //     action 名沿用既有契约（reference / focus_text / focus_color / focus_font-size /
  //     parent / copy_selector / open_source / exit_design），宿主已按这套分派；
  //   · 「更多…」：传 opts.pick，自己决定发什么（这里发 design_action）。
  function ctxButton(menu, label, action, opts) {
    var o = opts || {};
    var b = document.createElement('button');
    b.type = 'button';
    b.className = 'hai-ctx-item' + (o.primary ? ' primary' : '') + (o.danger ? ' danger' : '');
    if (o.disabled) {
      b.disabled = true;
      b.setAttribute('aria-disabled', 'true');
    }
    b.setAttribute('role', 'menuitem');
    b.setAttribute('data-hai-action', action);
    // 文字图标（Aa / T）与 SVG 图标走同一个格子：**条件必须覆盖 iconText**，
    // 否则只传 iconText 的行会整格没有图标（真机截图里「改字号」就是这么空掉的）。
    if (o.icon || o.iconText) {
      var ico = document.createElement('span');
      ico.className = 'hai-ctx-ico';
      if (o.iconText) {
        ico.classList.add('txt');
        ico.textContent = o.iconText;
      } else {
        ico.appendChild(iconSvg(o.icon));
      }
      b.appendChild(ico);
    }
    var txt = document.createElement('span');
    txt.textContent = label;
    b.appendChild(txt);
    if (o.key) {
      var k = document.createElement('span');
      k.className = 'hai-ctx-key';
      k.textContent = o.key;
      b.appendChild(k);
    }
    b.addEventListener('click', function (ev) {
      ev.preventDefault();
      ev.stopPropagation();
      // 键盘激活已经跑过这一项：浏览器若再补一条原生 click（Enter/Space 的默认动作），
      // 丢掉它 —— 否则一次 Enter 会执行两遍。合成的那次 click 发生在打戳**之前**，
      // 所以不会被这里挡住（见 activateMenuItem）。
      if (menu.__haiKeyAt && Date.now() - menu.__haiKeyAt < 200) {
        return;
      }
      if (o.pick) {
        o.pick(action);
        return;
      }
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
    hideMoreMenu(); // 同一时刻只允许一个菜单
    var ov = ensureOverlay();
    var root = ov.root || ov.host;
    var menu = document.createElement('div');
    menu.id = 'hai-design-menu';
    menu.className = 'hai-ctx hai-ctx-obsidian';
    menu.setAttribute('role', 'menu');
    menu.setAttribute('aria-label', '元素操作');
    menu.__el = el;
    // 黑曜石色板（深色）：底 #0a0a0d、边 #22222a、正文 #f2f2f3、次要 #9a9aa1、
    // 强调 #8aa0ff。浅色是同一套关系的纸感版本。themeOf() 读 prefers-color-scheme，
    // 主进程用 nativeTheme.themeSource 同步，所以切亮/切暗菜单会一起变。
    applyPalette(menu, themeOf() === 'dark');

    var head = document.createElement('div');
    head.className = 'hai-ctx-head';
    var strong = document.createElement('b');
    strong.textContent = (el.tagName || '').toLowerCase() + (el.id ? '#' + el.id : '');
    head.appendChild(strong);
    var src = el.getAttribute ? el.getAttribute('data-src') || '' : '';
    if (src) head.appendChild(document.createTextNode('  ' + src));
    menu.appendChild(head);

    ctxButton(menu, '引用到会话', 'reference', { primary: true, icon: 'reference', key: '⌘↵' });
    menu.appendChild(ctxSep());
    ctxButton(menu, '改文案', 'focus_text', { icon: 'text', key: '↵' });
    ctxButton(menu, '改颜色', 'focus_color', { icon: 'color' });
    ctxButton(menu, '改字号', 'focus_font-size', { iconText: 'Aa' });
    ctxButton(menu, '选中父级', 'parent', { icon: 'parent', key: '↑' });
    menu.appendChild(ctxSep());
    ctxButton(menu, '复制选择器', 'copy_selector', { icon: 'copy', key: '⌘C' });
    ctxButton(menu, '在源码中打开', 'open_source', { icon: 'source' });
    // 这里**没有**「退出设计模式」：退出只有宿主 dock 状态条一个出口（产品边界）。
    // 元素级动作（引用/改文案/改颜色/改字号/选中父级/复制选择器/打开源码）才是这张
    // 菜单的全部内容。

    root.appendChild(menu);
    var r = menu.getBoundingClientRect();
    // 夹在视口内：右下角右键时菜单不能有一半出屏（x/y 是鼠标位置，不是左上角）。
    var vp = viewportSize();
    var left = Math.max(8, Math.min(x, vp.w - r.width - 8));
    var top = Math.max(8, Math.min(y, vp.h - r.height - 8));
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
    // 抓手工具把右键还给页面（与左键一致：暂停点选 = 什么都不拦）。
    if (state.tool === 'hand') {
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
    hidePill(); // 胶囊 + 工具条 + 「更多…」一起收
    // 工具复位成 select（silent：宿主已经在关了，不必再回一条 design_action）。
    // 下次进设计模式从"点选"开始 —— 用户不该继承上次的抓手/文本工具。
    setTool('select', true);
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
    // 覆盖层自己的控件（面包屑/工具条）：不要 preventDefault，否则控件上的 click 可能收不到。
    if (overlay && overlay.host &&
        ((ev.composedPath && ev.composedPath().indexOf(overlay.host) >= 0) || ev.target === overlay.host)) {
      return;
    }
    // 抓手工具：**什么都不拦**。用户明确说了"我现在不想选元素，我想滚页面/点链接"，
    // 这时候再 preventDefault 就是在跟用户作对。不设 state.pointer，mouseup 也就
    // 不会走 handleClick（那条路只在有 pointer 时才触发）。
    if (state.tool === 'hand') {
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
    // 抓手工具：不做 hover 高亮，也不往宿主发 hover（页面在"暂停点选"里应该安静）。
    if (state.tool === 'hand') {
      return;
    }
    // 指针在浮层自己身上（工具条 / 胶囊 / composer / 菜单）：不把"浮层下面的页面元素"
    // 当成 hover 目标。否则鼠标划过工具条会一路给宿主发 hover，高亮还在浮层背后闪。
    if (overlay && overlay.host && ev.composedPath && ev.composedPath().indexOf(overlay.host) >= 0) {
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

  // 工具快捷键的护栏：在输入框/可编辑区里，V/H/T 是文字，不是工具切换。
  // 用 composedPath 的第一段取真实目标：页面组件库常把 <input> 藏在 shadow 里，
  // 到 document 时 ev.target 已经被重定向成宿主元素了。
  function isEditableTarget(ev) {
    var t = ev && ev.composedPath ? ev.composedPath()[0] || ev.target : ev && ev.target;
    if (editableNode(t)) {
      return true;
    }
    // closed shadow：事件路径在 document 这侧被截到 host，只能问 shadow root 的焦点。
    var sr = overlay && overlay.root;
    return !!(sr && sr.activeElement && editableNode(sr.activeElement));
  }

  function editableNode(t) {
    if (!t || !t.tagName) {
      return false;
    }
    var tag = String(t.tagName).toUpperCase();
    return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || t.isContentEditable === true;
  }

  function onKeyDown(ev) {
    if (!state.enabled) {
      return;
    }
    // 菜单自己处理方向键/Esc：document capture 先到，不 return 会把 ↓ 当成"选子级"。
    // closed shadow 里的 target 到 document 时被重定向成 host（composedPath 也被截断），
    // 所以两条判据都要：路径里有菜单，或者焦点被重定向到了我们的 host。
    var menu = currentMenu() || currentMoreMenu();
    var menuPath = menu && ev.composedPath ? ev.composedPath() : [];
    var inMenu = !!(menu && (menuPath.indexOf(menu) >= 0 || document.activeElement === overlayHost()));
    if (inMenu) {
      return;
    }
    if (menu && ev.key === 'Escape') {
      ev.preventDefault();
      ev.stopPropagation();
      if (menu.id === 'hai-design-more') {
        hideMoreMenu();
      } else {
        hideContextMenu();
      }
      return;
    }
    // 焦点在工具条/胶囊/评论输入框上（同样被重定向到 host）。
    var ovRoot = overlay && overlay.root;
    var ovFocus = ovRoot && ovRoot.activeElement ? ovRoot.activeElement : null;
    if (ovFocus) {
      var fTag = String(ovFocus.tagName || '').toUpperCase();
      // 输入框在打字：方向键/空格/字母都属于它（Esc 由 composer 自己处理）。
      if (fTag === 'INPUT' || fTag === 'TEXTAREA' || fTag === 'SELECT' || ovFocus.isContentEditable) {
        return;
      }
    }
    if (document.activeElement && document.activeElement === overlayHost()) {
      if (ev.key === 'ArrowLeft' || ev.key === 'ArrowRight') {
        var tb = currentToolbar();
        var btns = tb && tb.querySelectorAll ? tb.querySelectorAll('[data-hai-tool],[data-hai-act]') : [];
        var list = [];
        for (var i = 0; i < btns.length; i++) {
          list.push(btns[i]);
        }
        if (list.length) {
          ev.preventDefault();
          ev.stopPropagation();
          var root = tb.getRootNode ? tb.getRootNode() : null;
          var cur = root && root.activeElement ? root.activeElement : null;
          var at = list.indexOf(cur);
          var step = ev.key === 'ArrowRight' ? 1 : -1;
          var next = at < 0 ? 0 : (at + step + list.length) % list.length;
          list[next].focus();
        }
        return;
      }
      if (ev.key === 'Escape') {
        ev.preventDefault();
        ev.stopPropagation();
        hideMoreMenu();
        if (document.activeElement && document.activeElement.blur) {
          document.activeElement.blur();
        }
        return;
      }
    }
    // 工具快捷键 V / H / T（工具条按钮的 title 里写着，就必须真的能用）。
    // 输入框/可编辑区里的按键一律不抢：那是用户在打字，不是在选工具。
    if (state.design && !ev.metaKey && !ev.ctrlKey && !ev.altKey) {
      var key = String(ev.key || '').toLowerCase();
      if ((key === 'v' || key === 'h' || key === 't') && !isEditableTarget(ev)) {
        ev.preventDefault();
        ev.stopPropagation();
        setTool(key === 'v' ? 'select' : key);
        return;
      }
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
    // 覆盖层自己的点击（面包屑祖先段/工具条按钮）不能被当成"点页面"吞掉：事件从
    // closed shadow root 重定向到 host，先放行，控件上的 click 处理器才能跑。
    if (overlay && overlay.host &&
        ((ev.composedPath && ev.composedPath().indexOf(overlay.host) >= 0) || ev.target === overlay.host)) {
      return;
    }
    // 抓手工具：页面要能正常点（链接、按钮、表单）。这是它存在的理由。
    if (state.tool === 'hand') {
      return;
    }
    ev.preventDefault();
    ev.stopPropagation();
  }

  function onDragStart(ev) {
    // 抓手模式下页面自己的拖拽（比如地图、拖拽排序）必须还能用。
    if (state.enabled && state.tool !== 'hand') {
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
    // 抓手工具绝不选元素（唯一入口的兜底：即使 mousedown 发生在切工具之前，
    // mouseup 也不能把页面点成选区）。
    if (state.tool === 'hand') {
      return;
    }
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
    // 文本工具：选完立刻请宿主展开属性面板并聚焦文案（design_action text）。
    // 仍然照常选中元素 —— 用户看到的选区/面包屑/胶囊与选择工具完全一致，
    // 区别只在"顺手把改文案的入口打开"。
    if (state.tool === 'text' && !alt) {
      sendDesignAction('text', {
        phase: 'element',
        textEditable: !!(target.children && target.children.length === 0)
      });
    }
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
      // 光标由当前工具决定（crosshair / grab / text），不在这里写死。
      applyCursor();
    }
  }

  function clearSelection() {
    state.selected = [];
    state.selectedKind = '';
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
    // 「更多…」与右键菜单一样：点外面就收。但**工具条自己不算外面** ——
    // 否则再点一次 more 会先被这里收掉、click 又把它打开，菜单永远关不上。
    var more = currentMoreMenu();
    if (more) {
      var mpath = ev.composedPath ? ev.composedPath() : [];
      var mr = more.getBoundingClientRect();
      var tb = currentToolbar();
      var tr = tb ? tb.getBoundingClientRect() : null;
      var insideMenu = mpath.indexOf(more) >= 0 ||
        (ev.clientX >= mr.left && ev.clientX <= mr.right && ev.clientY >= mr.top && ev.clientY <= mr.bottom);
      var inBar = (tr && ev.clientX >= tr.left && ev.clientX <= tr.right &&
        ev.clientY >= tr.top && ev.clientY <= tr.bottom) || (tb && mpath.indexOf(tb) >= 0);
      if (!insideMenu && !inBar) {
        hideMoreMenu();
      }
    }
    var pop = currentPopover();
    if (pop) {
      var ppath = ev.composedPath ? ev.composedPath() : [];
      var pr = pop.getBoundingClientRect();
      var popTb = currentToolbar();
      var popTr = popTb ? popTb.getBoundingClientRect() : null;
      var insidePop = ppath.indexOf(pop) >= 0 ||
        (ev.clientX >= pr.left && ev.clientX <= pr.right && ev.clientY >= pr.top && ev.clientY <= pr.bottom);
      var popInBar = (popTr && ev.clientX >= popTr.left && ev.clientX <= popTr.right &&
        ev.clientY >= popTr.top && ev.clientY <= popTr.bottom) || (popTb && ppath.indexOf(popTb) >= 0);
      if (!insidePop && !popInBar) {
        hidePageComposer();
      }
    }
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
  window.addEventListener('scroll', function () { hideMoreMenu(); hideContextMenu(); }, true);
  window.addEventListener('resize', function () {
    hideMoreMenu();
    hideContextMenu();
    syncToolbarDensity(); // 窄了就把 Ask Agent 收成 Ask（工具条不能因为文案溢出视口）
  });
  // 系统主题切换：工具条/胶囊是常驻元素，不会重建，得主动重刷色板（菜单每次新建，
  // 天然跟着走）。没有 matchMedia 的引擎就只是不跟着变，不影响功能。
  try {
    var toneMq = window.matchMedia ? window.matchMedia('(prefers-color-scheme: dark)') : null;
    if (toneMq) {
      var onTone = function () {
        var dark = themeOf() === 'dark';
        var tb = currentToolbar();
        if (tb) {
          applyPalette(tb, dark);
        }
        var p = overlay && (overlay.root || overlay.host).querySelector
          ? (overlay.root || overlay.host).querySelector('#hai-design-pill')
          : null;
        if (p) {
          applyPalette(p, dark);
        }
      };
      if (toneMq.addEventListener) {
        toneMq.addEventListener('change', onTone);
      } else if (toneMq.addListener) {
        toneMq.addListener(onTone);
      }
    }
  } catch (e) {
    /* 忽略：主题切换不是功能 */
  }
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

  // 把一条浮层的"看起来是什么"读成数据：e2e 断言颜色/圆角/高度时不能靠截图，
  // 得读 computed style（#0a0a0d 在 computed 里是 rgb(10, 10, 13)）。
  function styleBox(el) {
    var cs = window.getComputedStyle ? window.getComputedStyle(el) : null;
    if (!cs) {
      return {};
    }
    return {
      background: cs.backgroundColor,
      color: cs.color,
      borderColor: cs.borderTopColor,
      borderWidth: cs.borderTopWidth,
      radius: cs.borderTopLeftRadius,
      boxShadow: cs.boxShadow,
      backdropFilter: cs.backdropFilter || cs.webkitBackdropFilter || '',
      zIndex: cs.zIndex,
      pointerEvents: cs.pointerEvents,
      position: cs.position
    };
  }

  // 工具条快照（测试/宿主只读）。buttons 按 DOM 顺序给出每个可点控件的 id 与矩形，
  // 真鼠标点击就靠这些坐标；tool/active 是"点了之后状态有没有变"的判据。
  function toolbarSnapshot() {
    var tb = currentToolbar();
    if (!tb || tb.style.display === 'none') {
      return null;
    }
    var r = tb.getBoundingClientRect();
    var nodes = tb.querySelectorAll ? tb.querySelectorAll('[data-hai-tool],[data-hai-act]') : [];
    var buttons = [];
    for (var i = 0; i < nodes.length; i++) {
      var b = nodes[i].getBoundingClientRect();
      var tool = nodes[i].getAttribute('data-hai-tool');
      var bcs = window.getComputedStyle ? window.getComputedStyle(nodes[i]) : null;
      var sp = nodes[i].querySelector ? nodes[i].querySelector('span') : null;
      buttons.push({
        id: tool || nodes[i].getAttribute('data-hai-act'),
        kind: tool ? 'tool' : 'action',
        label: String(nodes[i].textContent || '').trim(),
        title: nodes[i].getAttribute('title') || '',
        active: nodes[i].getAttribute('aria-pressed') === 'true',
        disabled: nodes[i].disabled === true,
        primary: false, // 工具栏里没有“主按钮”：Ask 与其它键同一皮肤，只多文字。
        background: bcs ? bcs.backgroundColor : '',
        color: bcs ? bcs.color : '',
        // 文案实际渲染宽度：带文字的按钮被压成 26px 时这里会是 0（只剩图标），
        // 比"看截图"更早发现"Ask Agent 只剩 As"这类回归。
        labelWidth: sp ? sp.getBoundingClientRect().width : 0,
        // 图标几何（e2e 用来钉"所有 SVG 都是 16×16、在按钮里上下居中、星号与文字同轴"）：
        //   svg  = SVG 元素盒（CSS 16×16，落在 26×24 的按钮盒里应上下各余 4px）
        //   text = 文字 span 盒（line-height:1 → 盒中心 == 文字中心）
        svg: (function () {
          var ic = nodes[i].querySelector ? nodes[i].querySelector('svg') : null;
          if (!ic) return null;
          var ir = ic.getBoundingClientRect();
          return {
            x: ir.left,
            y: ir.top,
            width: ir.width,
            height: ir.height,
            box: ic.getAttribute('viewBox') || '',
            fill: ic.getAttribute('fill') || ''
          };
        })(),
        text: (function () {
          if (!sp) return null;
          var sr = sp.getBoundingClientRect();
          return { x: sr.left, y: sr.top, width: sr.width, height: sr.height };
        })(),
        x: b.left,
        y: b.top,
        width: b.width,
        height: b.height
      });
    }
    var pill = pillEl();
    var pr = pill.getBoundingClientRect();
    var pillTxt = pill.querySelector ? pill.querySelector('.hai-pill-txt') : null;
    // 量法摊开给测试看：position:fixed 的 bottom 是按**初始包含块**（clientWidth/
    // clientHeight，不含滚动条）解析的，不是 innerHeight。两个都给，出问题一眼能看出
    // 是"CSS 没生效"还是"量错了视口"。
    var de = document.documentElement;
    var innerH = window.innerHeight || 0;
    var clientH = (de && de.clientHeight) || innerH;
    var cs = window.getComputedStyle ? window.getComputedStyle(tb) : null;
    return {
      x: r.left,
      y: r.top,
      width: r.width,
      height: r.height,
      right: r.right,
      rectTop: r.top,
      rectBottom: r.bottom,
      innerWidth: window.innerWidth || 0,
      clientWidth: (de && de.clientWidth) || window.innerWidth || 0,
      compact: tb.getAttribute('data-compact') === '1',
      innerHeight: innerH,
      clientHeight: clientH,
      visualViewportHeight: window.visualViewport ? window.visualViewport.height : 0,
      cssBottom: cs ? cs.bottom : '',
      cssHeight: cs ? cs.height : '',
      bottomGap: Math.round(clientH - r.bottom),
      bottomGapInner: Math.round(innerH - r.bottom),
      tool: state.tool,
      separators: tb.querySelectorAll ? tb.querySelectorAll('.hai-tb-sep').length : 0,
      buttons: buttons,
      pill: {
        text: String((pillTxt ? pillTxt.textContent : pill.textContent) || '').trim(),
        x: pr.left,
        y: pr.top,
        width: pr.width,
        height: pr.height,
        visible: pill.style.display !== 'none'
      },
      style: styleBox(tb)
    };
  }

  // 评论 composer 的只读快照（测试/宿主只读）：textarea 与两个按钮的矩形 + 当前草稿。
  // 与 menuSnapshot 同一处置 —— 卡片在 closed shadow 里，真鼠标/真打字需要坐标。
  function popoverSnapshot() {
    var pop = currentPopover();
    if (!pop) {
      return null;
    }
    var r = pop.getBoundingClientRect();
    var ta = pop.querySelector ? pop.querySelector('.hai-pop-ta') : null;
    var tr = ta ? ta.getBoundingClientRect() : null;
    var nodes = pop.querySelectorAll ? pop.querySelectorAll('[data-hai-pop]') : [];
    var buttons = [];
    for (var i = 0; i < nodes.length; i++) {
      var b = nodes[i].getBoundingClientRect();
      buttons.push({
        id: nodes[i].getAttribute('data-hai-pop'),
        label: String(nodes[i].textContent || '').trim(),
        disabled: nodes[i].disabled === true,
        x: b.left,
        y: b.top,
        width: b.width,
        height: b.height
      });
    }
    var head = pop.querySelector ? pop.querySelector('.hai-pop-head') : null;
    return {
      kind: composerKind(pop),
      id: pop.id || '',
      x: r.left,
      y: r.top,
      width: r.width,
      height: r.height,
      head: head ? String(head.textContent || '').trim() : '',
      textarea: tr ? { x: tr.left, y: tr.top, width: tr.width, height: tr.height } : null,
      value: ta ? String(ta.value || '') : '',
      placeholder: ta ? String(ta.getAttribute('placeholder') || '') : '',
      buttons: buttons,
      style: styleBox(pop)
    };
  }

  // 「更多…」快照：与 menuSnapshot 同形状（items/active/坐标），只是没有 head。
  function moreSnapshot() {
    var menu = currentMoreMenu();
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
        action: nodes[i].getAttribute('data-hai-action') || '',
        disabled: nodes[i].disabled === true,
        icon: !!nodes[i].querySelector('.hai-ctx-ico'),
        x: b.left,
        y: b.top,
        width: b.width,
        height: b.height
      });
    }
    return { x: r.left, y: r.top, width: r.width, height: r.height, items: items };
  }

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
    // 选区视觉的只读探针（测试用）：overlay 在 closed shadow 里，外部 query 不到。
    //
    // 现在的形态是**只在选区内部**画：半透明蓝底 + 1.5px 描边 + 呼吸灯；外部没有任何
    // 遮罩。所以 spots 恒为 0 —— 保留这个字段（连同 glow/firstTop）是为了让老断言/老
    // 宿主读到的仍然是 0/null，而不是 undefined。
    overlayInfo: function () {
      var info = {
        spots: 0, // 外部遮罩已删除：恒 0
        glow: 0, // 旧字段（spot-glow 阴影层）：恒 0
        firstTop: null, // 旧字段（首个遮罩的 top）：没有遮罩就是 null
        selBg: '',
        selBorder: '',
        selBorderWidth: '',
        selAnimation: '',
        selCount: 0,
        selTop: null,
        selRect: null
      };
      if (!overlay) {
        return info;
      }
      var kids = overlay.box.children || [];
      var sel = null;
      for (var i = 0; i < kids.length; i++) {
        if (String(kids[i].className || '').indexOf('sel') === 0) {
          info.selCount++;
          if (!sel) {
            sel = kids[i];
          }
        }
      }
      if (!sel) {
        return info;
      }
      var cs = window.getComputedStyle ? window.getComputedStyle(sel) : null;
      var r = sel.getBoundingClientRect();
      info.selBg = cs ? cs.backgroundColor : '';
      info.selBorder = cs ? cs.borderTopColor : '';
      info.selBorderWidth = cs ? cs.borderTopWidth : '';
      info.selAnimation = cs ? (cs.animationName || '') + ' ' + (cs.animationDuration || '') : '';
      info.selTop = r.top;
      info.selRect = { x: r.left, y: r.top, width: r.width, height: r.height };
      return info;
    },
    // 面包屑 DOM 已删除（页面内只保留底部工具条）：两个探针保留形状、恒返回空，
    // 老调用方不会因为 null.querySelector 抛错。层级的字符串看 breadcrumb()。
    crumbBox: function () {
      return null;
    },
    crumbSegments: function () {
      return [];
    },
    // 右键菜单的只读快照（测试/宿主）：菜单在 closed shadow 里，外部拿不到 DOM；
    // 真鼠标点击菜单项需要每项的屏幕矩形，和 crumbSegments 同一处置。
    //
    // 除了几何，还带 cls/tone/style：e2e 要断言"菜单是黑曜石色"不能只看截图，
    // 读 computed style 才是真的（背景 #0a0a0d → rgb(10, 10, 13)）。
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
        var ics = window.getComputedStyle ? window.getComputedStyle(nodes[i]) : null;
        items.push({
          label: String(nodes[i].textContent || '').trim(),
          action: nodes[i].getAttribute('data-hai-action') || '',
          primary: nodes[i].className.indexOf('primary') >= 0,
          danger: nodes[i].className.indexOf('danger') >= 0,
          disabled: nodes[i].disabled === true,
          color: ics ? ics.color : '',
          // 每一行都必须有图标（SVG 或文字图标 Aa）：空图标格是截图验收能直接看出来的缺陷。
          icon: !!nodes[i].querySelector('.hai-ctx-ico'),
          iconKind: (function () {
            var ic = nodes[i].querySelector ? nodes[i].querySelector('.hai-ctx-ico') : null;
            if (!ic) return '';
            return ic.querySelector('svg') ? 'svg' : String(ic.textContent || '').trim() ? 'text' : 'empty';
          })(),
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
        active: active && active.textContent ? String(active.textContent).trim() : '',
        cls: String(menu.className || ''),
        tone: menu.getAttribute('data-hai-tone') || '',
        separators: menu.querySelectorAll('.hai-ctx-sep').length,
        style: styleBox(menu)
      };
    },
    // 工具条的只读快照（测试/宿主）：与 menuSnapshot 同一处置 —— 条在 closed shadow
    // 里，真鼠标点击每个按钮需要屏幕矩形。
    toolbarSnapshot: toolbarSnapshot,
    // 工具切换的唯一入口（宿主/测试）：返回生效后的工具名。
    setTool: function (tool) {
      return setTool(tool);
    },
    getTool: function () {
      return state.tool;
    },
    // 「更多…」的只读快照：打开时才有内容，测试据此点它的项。
    moreSnapshot: moreSnapshot,
    // 评论 composer 的只读快照（打开时才有内容）。
    popoverSnapshot: popoverSnapshot,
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
