// Live widget 探针：注入 iframe 的唯一脚本（86-live-widget-v2-plan.md §3.3/§5）。
//
// 它同时是：
//   · 高度/悬停上报（沿用既有 `__htmlh` / `__htmlhover` 协议，别改形状）；
//   · 主题热更新（`__haitheme` → 改 `#hai-theme` 的 textContent，不重载）；
//   · 流式 patch 应用器（`__hai` t:"patch" → `#hai-style` + `#hai-root`）；
//   · 宿主桥 `window.hai`（sendPrompt / submitForm / openLink / download / resize / notify / setState / getState）；
//   · 错误捕获（window error / unhandledrejection → `__hai` t:"error"）；
//   · 状态/ACK 的宿主动作（`__haistate` / `__hai` t:"ack" 以 CustomEvent 暴露）。
//
// 安全：探针只做「把消息包装成 postMessage」，不做任何自动化（不自动发送、不自动跳转）。
// 所有动作都要求读者真实点击/输入触发。

import { LIVE_ACTION_TEXT_MAX, LIVE_ERROR_MAX, LIVE_STATE_MAX } from './protocol'

export interface ProbeOptions {
  /** 实例 id（`__haiact.ui_id` 必须回传本值）；流式壳里为空（动作本就被拒绝）。 */
  uiId?: string
  /** 流式壳：不报错误（半截文档的错误不是最终结果）。 */
  streaming?: boolean
}

export function buildProbeScript(opts: ProbeOptions = {}): string {
  const uiId = JSON.stringify(opts.uiId ?? '')
  const streaming = opts.streaming ? 'true' : 'false'
  const js = `(function(){
var UID=${uiId}, STREAMING=${streaming};
var n=0;
function h(){
  // 必须量 body.scrollHeight（不是 documentElement.scrollHeight）：后者在 body 内容矮于
  // iframe 视口时会被视口高度撑开（默认 240 → 恒报 240 → 宿主设高 242 → 再报 242 …
  // 每 200ms 涨 2px 的失控循环，e2e:html-preview 的滚动断言就是这样被抓到的）。
  // body 缺失（极少见：无 body 的怪文档）才退回 documentElement。
  var v=0;
  try{ v=(document.body&&document.body.scrollHeight)||0 }catch(e){}
  if(!v){ try{ v=(document.documentElement&&document.documentElement.scrollHeight)||0 }catch(e){} }
  if(v>0){try{parent.postMessage({__htmlh:v},'*')}catch(e){}}
  if(++n<12)setTimeout(h,200);
}
try{h()}catch(e){}
document.addEventListener('DOMContentLoaded',h);
window.addEventListener('load',function(){h();setTimeout(h,100);setTimeout(h,400)});
try{
  if(window.ResizeObserver){
    var ro=new ResizeObserver(h);
    window.addEventListener('load',function(){try{ro.observe(document.body)}catch(e){}});
  }
}catch(e){}
var ht=0;
function hv(){
  var t=Date.now(); if(t-ht<150)return; ht=t;
  try{parent.postMessage({__htmlhover:1},'*')}catch(e){}
}
window.addEventListener('mousemove',hv,true);
window.addEventListener('mouseover',hv,true);
// ── 错误捕获（settle 后才上报；宿主只在非流式时展示）──
var seenErr={}, errCount=0;
function reportErr(msg){
  if(STREAMING) return;
  if(typeof msg!=='string') return;
  msg=msg.trim();
  if(!msg) return;
  if(msg.length>${LIVE_ERROR_MAX}) msg=msg.slice(0,${LIVE_ERROR_MAX});
  if(seenErr[msg]) return;
  if(errCount>=5) return;
  seenErr[msg]=1; errCount++;
  try{parent.postMessage({__hai:1,t:'error',message:msg},'*')}catch(e){}
}
window.addEventListener('error',function(e){
  try{
    if(e&&typeof e.message==='string'&&e.message){reportErr(e.message);return}
    var tg=e&&e.target&&e.target.tagName;
    if(tg&&String(tg).toLowerCase()!=='script'){reportErr('资源加载失败: '+String(tg).toLowerCase())}
  }catch(_){}
},true);
window.addEventListener('unhandledrejection',function(e){
  try{
    var r=e&&e.reason;
    reportErr(r&&r.message?r.message:String(r||'Unhandled rejection'));
  }catch(_){}
});
// ── 状态（会话内；不是 localStorage）──
var state={};
try{ if(window.__haiState&&typeof window.__haiState==='object') state=window.__haiState }catch(e){}
function cloneState(){try{return JSON.parse(JSON.stringify(state))}catch(e){return {}}}
function dispatch(name,detail){try{window.dispatchEvent(new CustomEvent(name,{detail:detail}))}catch(e){}}
// ── 动作出口 ──
var seq=0;
function nextId(){seq++;return 'a-'+seq+'-'+Math.random().toString(36).slice(2,8)}
function postAction(action,payload,text,id){
  var msg={__haiact:1,ui_id:UID,id:id||nextId(),action:action};
  if(typeof text==='string') msg.text=text.slice(0,${LIVE_ACTION_TEXT_MAX});
  if(payload!==undefined) msg.payload=payload;
  try{
    if(parent&&parent!==window){parent.postMessage(msg,'*');return msg.id}
  }catch(e){}
  return '';
}
function blobToDataUrl(blob){
  return new Promise(function(res,rej){
    try{
      var fr=new FileReader();
      fr.onload=function(){res(String(fr.result||''))};
      fr.onerror=function(){rej(new Error('read failed'))};
      fr.readAsDataURL(blob);
    }catch(e){rej(e)}
  });
}
function stripDataUrl(u){var i=String(u).indexOf(',');return i>=0?String(u).slice(i+1):''}
var hai={
  sendPrompt:function(text,opts){
    opts=opts||{};
    if(typeof text!=='string'||!text.trim()) return false;
    return !!postAction('prompt',opts.data,text,opts.id);
  },
  submitForm:function(values,opts){
    opts=opts||{};
    if(!values||typeof values!=='object'||Array.isArray(values)) return false;
    var label=(typeof opts.label==='string'&&opts.label.trim())?opts.label:'提交表单';
    return !!postAction('submit',values,label,opts.id);
  },
  openLink:function(url){
    if(typeof url!=='string'||!/^https?:\\/\\//i.test(url.trim())) return false;
    return !!postAction('link',{url:url.trim()},'',null);
  },
  download:function(name,data,opts){
    opts=opts||{};
    var n=(typeof name==='string'&&name)?name:'download';
    var mime=(typeof opts.mime==='string'&&opts.mime)?opts.mime:'application/octet-stream';
    try{
      if(typeof data==='string'){
        return Promise.resolve(!!postAction('download',{name:n,mime:mime,dataBase64:btoa(unescape(encodeURIComponent(data)))},'',opts.id));
      }
      if(data&&typeof data.arrayBuffer==='function'){
        var blob=data;
        return blobToDataUrl(blob).then(function(u){
          return !!postAction('download',{name:n,mime:mime,dataBase64:stripDataUrl(u)},'',opts.id);
        });
      }
      if(data&&data.byteLength!==undefined){
        var b2=new Blob([data],{type:mime});
        return blobToDataUrl(b2).then(function(u){
          return !!postAction('download',{name:n,mime:mime,dataBase64:stripDataUrl(u)},'',opts.id);
        });
      }
    }catch(e){}
    return Promise.resolve(false);
  },
  resize:function(height){
    var vh=typeof height==='number'?height:0;
    if(!(vh>0&&vh<=4000)) return false;
    try{parent.postMessage({__hai:1,t:'resize',height:vh},'*')}catch(e){return false}
    return true;
  },
  notify:function(text,level){
    if(typeof text!=='string'||!text.trim()) return false;
    return !!postAction('notify',{text:text.trim().slice(0,300),level:typeof level==='string'?level:'info'},'',null);
  },
  setState:function(values){
    if(!values||typeof values!=='object'||Array.isArray(values)) return false;
    try{
      var s=JSON.stringify(values);
      if(s.length>${LIVE_STATE_MAX}) return false;
      var next=cloneState();
      for(var k in values){if(Object.prototype.hasOwnProperty.call(values,k)) next[k]=values[k]}
      state=next;
    }catch(e){return false}
    try{parent.postMessage({__hai:1,t:'state',values:state},'*')}catch(e){}
    return true;
  },
  getState:function(){return cloneState()}
};
try{Object.defineProperty(window,'hai',{value:hai,writable:false,configurable:false})}catch(e){try{window.hai=hai}catch(e2){}}
window.addEventListener('message',function(e){
  if(e.source!==parent) return;
  var d=e.data;
  if(!d||typeof d!=='object') return;
  if(d.__haitheme===1){
    try{
      if(d.colorScheme) document.documentElement.style.colorScheme=d.colorScheme;
      var vars=d.vars||{};
      var el=document.getElementById('hai-theme-vars')||document.getElementById('hai-theme');
      if(el){
        var css=':root{';
        if(d.colorScheme) css+='color-scheme:'+d.colorScheme+';';
        for(var k in vars){ if(/^--[a-z0-9-]+$/i.test(k)) css+=k+':'+String(vars[k]).replace(/[;{}]/g,'')+';' }
        css+='}';
        el.textContent=css;
      } else {
        for(var k2 in vars){try{document.documentElement.style.setProperty(k2,vars[k2])}catch(e2){}}
      }
      try{h()}catch(e3){}
    }catch(e4){}
    return;
  }
  if(d.__haistate===1){
    try{
      if(d.values&&typeof d.values==='object') state=d.values;
    }catch(e){}
    dispatch('hai:state',{values:cloneState(),answered:!!d.answered});
    return;
  }
  if(d.__hai===1){
    var t=d.t;
    if(t==='patch'){
      try{
        var st=document.getElementById('hai-style');
        if(st) st.textContent=typeof d.style==='string'?d.style:'';
        var root=document.getElementById('hai-root');
        if(root&&typeof d.html==='string') root.innerHTML=d.html;
        try{h()}catch(e){}
      }catch(e){}
      return;
    }
    if(t==='scroll'){try{window.scrollTo(0,Number(d.y)||0)}catch(e){}return}
    if(t==='ack'){dispatch('hai:ack',{id:d.id,status:d.status});return}
    return;
  }
},false);
try{parent.postMessage({__hai:1,t:'ready'},'*')}catch(e){}
})();`
  return `<script>${js}</script>`
}
