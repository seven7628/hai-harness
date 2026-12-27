// Live widget 的宿主基础样式（`#hai-base`，86-live-widget-v2-plan.md §4.4/§4.5）。
//
// 纪律：
//   · 全部走 var(--token)（token 由 tokenBridge 的 `#hai-theme` 注入），**不写死 hex**；
//   · 只做 reset + 排版 + 元素级控件默认 + 少量 `.hai-*` 语义类；
//   · 模型自己的 <style> 排在它后面 → 天然可覆盖；
//   · 字阶 / 圆角 / 卡配方与 `render_ui` 块（blocks.css）同源：12 / 13.5 / 14.5 / 16 / 21，
//     圆角 8 / 10 / 12，卡 padding 14/16，内块 8/12。

export const BASE_CSS = `
*,*::before,*::after{box-sizing:border-box}
html,body{margin:0;padding:0}
body{
  margin:0;padding:12px;
  background:var(--hai-bg,var(--paper,transparent));
  color:var(--ink,inherit);
  font-family:var(--font-ui,system-ui,-apple-system,"PingFang SC",sans-serif);
  font-size:13.5px;line-height:1.55;
  -webkit-font-smoothing:antialiased;
  overflow-wrap:anywhere;
}
h1{font-size:21px;font-weight:600;line-height:1.3;margin:0 0 10px}
h2{font-size:16px;font-weight:600;line-height:1.35;margin:16px 0 8px}
h3{font-size:14.5px;font-weight:600;line-height:1.4;margin:14px 0 6px}
h4,h5,h6{font-size:13.5px;font-weight:600;line-height:1.4;margin:12px 0 6px}
p{margin:0 0 8px}
small{font-size:12px;color:var(--ink-2,inherit)}
a{color:var(--cinnabar-2,var(--hai-accent,inherit));text-decoration:underline;text-underline-offset:2px}
a:hover{color:var(--cinnabar,inherit)}
code,pre,kbd,samp{font-family:var(--font-mono,"SF Mono",Menlo,monospace)}
code{background:var(--code-bg,var(--paper-3,transparent));border-radius:var(--r-sm,8px);padding:1px 4px;font-size:12px}
pre{background:var(--code-bg,var(--paper-3,transparent));border-radius:var(--r-sm,8px);padding:10px 12px;overflow:auto;margin:0 0 10px}
pre code{background:transparent;padding:0;font-size:12px}
table{border-collapse:collapse;width:100%}
th,td{border:1px solid var(--ink-line,var(--hai-line,currentColor));padding:6px 10px;text-align:left}
th{font-weight:600;color:var(--ink-2,inherit)}
blockquote{margin:0 0 10px;padding:2px 0 2px 12px;border-left:3px solid var(--ink-line-2,var(--ink-line,currentColor));color:var(--ink-2,inherit)}
img,svg,canvas,video{max-width:100%}
button,input,select,textarea{font:inherit;color:inherit}
button{
  background:var(--paper-2,var(--hai-surface,transparent));
  color:var(--ink,inherit);
  border:1px solid var(--ink-line-2,var(--ink-line,currentColor));
  border-radius:var(--r-sm,8px);
  padding:6px 12px;
  cursor:pointer;
  transition:background-color 140ms var(--ease,ease);
}
button:hover{background:var(--paper-3,var(--paper-2,transparent))}
button:disabled{opacity:.55;cursor:not-allowed}
input,select,textarea{
  background:var(--paper-2,var(--hai-surface,transparent));
  color:var(--ink,inherit);
  border:1px solid var(--ink-line-2,var(--ink-line,currentColor));
  border-radius:var(--r-sm,8px);
  padding:6px 8px;
}
textarea{resize:vertical;min-height:58px;line-height:1.5}
input::placeholder,textarea::placeholder{color:var(--ink-3,var(--ink-2,currentColor))}
input:disabled,select:disabled,textarea:disabled,button:disabled{
  background:var(--paper-3,var(--paper-2,transparent));color:var(--ink-3,currentColor);cursor:not-allowed
}
input[type=checkbox],input[type=radio]{
  accent-color:var(--accent-solid,var(--cinnabar-2,currentColor));
  width:15px;height:15px;margin:0;padding:0;background:none;border:0;flex:0 0 auto
}
input[type=range]{accent-color:var(--accent-solid,var(--cinnabar-2,currentColor));padding:0;background:transparent;border:0}
fieldset{border:0;margin:0;padding:0;min-width:0}
legend{padding:0}
:focus-visible{outline:2px solid var(--focus-ring,var(--indigo,currentColor));outline-offset:2px}
::selection{background:var(--accent-weak,transparent)}
*{scrollbar-width:thin;scrollbar-color:var(--ink-line-2,currentColor) transparent}

.hai-muted{color:var(--ink-2,inherit)}
.hai-mono{font-family:var(--font-mono,"SF Mono",Menlo,monospace)}
.hai-num{font-variant-numeric:tabular-nums}
.hai-card{
  background:var(--card-2,var(--paper-2,var(--hai-surface,transparent)));
  border:1px solid var(--ink-line,var(--hai-line,currentColor));
  border-radius:var(--r-md,12px);
  box-shadow:var(--shadow-card,none);
  padding:14px 16px;
}
.hai-card-inner{
  border-radius:var(--r-sm,8px);
  padding:8px 12px;
  background:var(--paper-2,var(--hai-surface,transparent));
}
.hai-btn{
  background:transparent;
  border:1px solid var(--ink-line-2,var(--ink-line,currentColor));
  border-radius:var(--r-sm,8px);
  padding:6px 12px;
  cursor:pointer;
}
.hai-btn-primary{
  background:var(--accent-solid,var(--cinnabar-2,var(--hai-accent,currentColor)));
  border:1px solid var(--accent-solid,var(--cinnabar-2,var(--hai-accent,currentColor)));
  color:white;
  border-radius:var(--r-sm,8px);
  padding:6px 12px;
  cursor:pointer;
}
.hai-btn-primary:hover{background:var(--accent-hover,var(--accent-solid,var(--cinnabar-2,currentColor)))}
.hai-badge{
  display:inline-flex;align-items:center;gap:4px;
  padding:1px 8px;border-radius:999px;
  background:var(--paper-3,var(--hai-surface,transparent));
  color:var(--ink-2,inherit);
  font-size:12px;
}
.hai-badge::before{content:'';width:6px;height:6px;border-radius:50%;background:currentColor}
.hai-alert{
  padding:8px 12px;border-left:3px solid var(--crimson,var(--error,currentColor));
  background:color-mix(in srgb,var(--crimson,var(--error,currentColor)) 8%,transparent);
  border-radius:0 var(--r-sm,8px) var(--r-sm,8px) 0;
  margin:0 0 10px;
}
.hai-row{display:flex;gap:12px;flex-wrap:wrap}
.hai-grid{display:grid;gap:12px}
/* forms: every native control is styled above; these compose them */
.hai-form{display:grid;gap:12px;margin:0}
.hai-form-row{display:grid;gap:10px;grid-template-columns:repeat(auto-fit,minmax(140px,1fr))}
.hai-field{display:grid;gap:4px;min-width:0}
.hai-label{font-size:12px;font-weight:500;color:var(--ink-2,inherit)}
.hai-help{font-size:11.5px;color:var(--ink-3,var(--ink-2,inherit))}
.hai-error{font-size:11.5px;color:var(--crimson,currentColor);margin:0}
.hai-check{display:flex;align-items:center;gap:8px;font-size:13px;cursor:pointer}
.hai-switch{
  appearance:none;-webkit-appearance:none;position:relative;width:34px;height:20px;border-radius:99px;
  background:var(--paper-3,var(--paper-2,transparent));border:1px solid var(--ink-line-2,currentColor);
  cursor:pointer;padding:0;transition:background-color 140ms var(--ease,ease)
}
.hai-switch::after{
  content:'';position:absolute;top:2px;left:2px;width:14px;height:14px;border-radius:50%;
  background:var(--ink-2,currentColor);transition:transform 140ms var(--ease,ease)
}
.hai-switch:checked{background:var(--accent-solid,var(--cinnabar-2,currentColor));border-color:var(--accent-solid,var(--cinnabar-2,currentColor))}
.hai-switch:checked::after{transform:translateX(14px);background:white}
.hai-form-actions{display:flex;gap:8px;justify-content:flex-end;flex-wrap:wrap}
`.trim()
