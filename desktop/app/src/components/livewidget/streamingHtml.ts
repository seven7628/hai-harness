// 流式期的 partial HTML 解析与清洗（86-live-widget-v2-plan.md §3.4）。
//
// 核心安全不变式：**流式期绝不执行模型写的任何脚本**。
// 做法：用 `DOMParser` 解析 partial（惰性文档，不执行脚本、不加载资源）→ 抽 `<style>`
// → 剥掉 script/iframe/… 与 `on*` / `javascript:` / 远程 src → 把 body.innerHTML 作为
// patch 发给 shell iframe（root 是 inert 的，且 innerHTML 插入的 script 本就不执行）。
//
// settle 后的最终文档**不走这里**（模型脚本要执行，见 doc.ts 的 buildFinalDoc）。

import { liveWidgetMeta } from './identity'
import { LIVE_HTML_MAX_BYTES, utf8Bytes } from './protocol'

export interface LivePartial {
  style: string
  html: string
  title?: string
  id?: string
  tooLarge?: boolean
}

function withDoctype(code: string): string {
  return /^\s*<!doctype/i.test(code) ? code : `<!doctype html>\n${code}`
}

const STRIP_TAGS = 'script, iframe, object, embed, link, base, meta[http-equiv], template'
const RESOURCE_ATTRS = ['src', 'srcset', 'poster', 'background']

export function parseLivePartial(code: string): LivePartial {
  const src = typeof code === 'string' ? code : ''
  if (utf8Bytes(src) > LIVE_HTML_MAX_BYTES) return { style: '', html: '', tooLarge: true }
  const meta = liveWidgetMeta(src)
  if (typeof DOMParser === 'undefined') {
    // 非浏览器环境（SSR / 单测）：不做 DOM 解析，返回空（只用于渲染路径，不会走到这）。
    return { style: '', html: '', ...meta }
  }
  let doc: Document
  try {
    doc = new DOMParser().parseFromString(withDoctype(src), 'text/html')
  } catch {
    return { style: '', html: '', ...meta }
  }
  const styles: string[] = []
  try {
    for (const el of Array.from(doc.querySelectorAll('style'))) {
      styles.push(el.textContent ?? '')
      el.remove()
    }
    for (const el of Array.from(doc.querySelectorAll(STRIP_TAGS))) el.remove()
    for (const el of Array.from(doc.querySelectorAll('*'))) {
      for (const attr of Array.from(el.attributes)) {
        const name = attr.name.toLowerCase()
        if (name.startsWith('on')) {
          el.removeAttribute(attr.name)
          continue
        }
        if ((name === 'href' || name === 'action' || name === 'formaction') && /^\s*javascript:/i.test(attr.value)) {
          el.removeAttribute(attr.name)
          continue
        }
        if (RESOURCE_ATTRS.includes(name) && /^\s*(https?:)?\/\//i.test(attr.value)) {
          el.removeAttribute(attr.name)
        }
      }
    }
  } catch {
    return { style: '', html: '', ...meta }
  }
  return { style: styles.join('\n'), html: doc.body ? doc.body.innerHTML : '', ...meta }
}
