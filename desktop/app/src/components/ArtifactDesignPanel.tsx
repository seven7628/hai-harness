// ArtifactDesignPanel.tsx —— 设计模式「直接操作」的属性 Inspector（Design Mode D2-A）。
//
// 位置：产物工具条与 `.browser-shot` 之间（WebTab 渲染）。原生视图的矩形由
// embedRectOf(shotRef) 量，面板占掉的高度会让视图自动下移 —— 不做覆盖式浮层
// （WebContentsView 恒合成在 DOM 之上，浮层会被画面盖住，§17.11 同一条理由）。
//
// 视觉纪律（这版重做的原因：旧版是"把 DOM 属性摊成一张调试表单"，没有层级）：
//  1. 先回答"我在改谁"：元素 glyph + tag + selector + 源码位置，一行读完；
//  2. 再分三块：文案 / 文字 / 间距与填充。每块有标题、有边界，不再用 48px 标签列；
//  3. 颜色有真实色块，字号有步进器，主操作固定在右下角，状态固定在左下角；
//  4. 面板可收起（只留身份条），把画布高度还给用户。
//
// 五条交互纪律（改之前先读）：
//  1. **不打字也能改**：这里改完就是一次落盘（bridge `artifact_cmd_design_apply`），
//     不产生聊天消息、不经过模型。
//  2. **乐观预览优先**：先让页面变（可撤销的 DOM 改动），再发桥；桥失败 → 页面还原 +
//     toast（store 的 applyArtifactDesignOps 负责，本组件只回滚草稿）。
//  3. **只在"恰好一个元素"时出现**：读模型来自页面自己的 `selectionInfo()`（不是 chip
//     列表 —— chip 是跨产物全局的，用它判会在这个标签里显示别的产物上的选区）。
//  4. **含子元素的元素不能改文案**：服务端会回 UNSUPPORTED，输入框直接禁用并说明原因
//     （让用户改完才失败是最差的一种"诚实"）。
//  5. **撤销/重做是版本而不是回滚**：每次撤销也产生一个新版本（版本号只增不减，§17.6），
//     所以按钮文案是"撤销上一步改稿"，不是"回到上一版"。

import { useEffect, useMemo, useRef, useState } from 'react'
import { useT } from '../i18n'
import { artifactIdOfSrc } from '../lib/artifactTab'
import { copyText } from '../lib/clipboard'
import { DESIGN_STYLE_PROPS, useAppStore } from '../store/useAppStore'
import type { ArtifactDesignOp, ArtifactSelectionInfo } from '../store/useAppStore'

/** 样式字段的显示名（i18n 键后缀 = 属性名，`-` 换 `_`）。 */
function styleLabelKey(prop: string): string {
  return `artifacts.design.prop.${prop.replace(/-/g, '_')}`
}

type Draft = { text: string; styles: Record<string, string> }

function draftOf(info: ArtifactSelectionInfo): Draft {
  const styles: Record<string, string> = {}
  for (const p of DESIGN_STYLE_PROPS) styles[p] = info.styles[p] ?? ''
  return { text: info.text, styles }
}

/** data-src 是 `相对路径:行[:列]`（§6.6）。只拆显示/打开源码用，不改写它。 */
function sourcePartsOf(dataSrc: string): { path: string; line: number; col: number } {
  const m = /^(.*?):(\d+)(?::(\d+))?$/.exec(String(dataSrc || '').trim())
  if (!m) return { path: String(dataSrc || '').trim(), line: 0, col: 0 }
  return { path: m[1], line: Number(m[2]) || 0, col: Number(m[3]) || 0 }
}

/** 只把能安全交给 CSS background 的值放进色块；用户输入非法值时不把整块染黑。 */
function safeColor(value: string): string {
  const v = String(value || '').trim()
  if (!v) return 'transparent'
  if (/^(#[0-9a-f]{3,8}|rgba?\([^)]*\)|hsla?\([^)]*\)|[a-z]+)$/i.test(v)) return v
  return 'transparent'
}

function isTransparent(value: string): boolean {
  const v = String(value || '').replace(/\s+/g, '').toLowerCase()
  return !v || v === 'transparent' || v === 'rgba(0,0,0,0)' || v === '#00000000'
}

/**
 * 草稿 → ops：只把**真的改过**的字段变成 op（空输入 = "没有改动"，不是"清空这条样式"）。
 *
 * 提到模块级（D3-A Slice 6a）是为了让"有没有未应用的草稿"能在组件的 early return
 * **之前**算出来 —— 工具条上的画板切换要靠它决定是否禁用（切板 = 导航预览页，
 * 草稿会被新页面的选区重新播种，用户刚打的字就没了）。
 */
function opsOf(info: ArtifactSelectionInfo, draft: Draft): ArtifactDesignOp[] {
  const ops: ArtifactDesignOp[] = []
  const base = {
    ...(info.selector ? { selector: info.selector } : {}),
    ...(info.dataSrc ? { data_src: info.dataSrc } : {}),
    ...(info.tag ? { tag: info.tag } : {}),
  }
  if (info.textEditable && draft.text !== info.text) {
    ops.push({ op: 'setText', ...base, text: draft.text })
  }
  for (const prop of DESIGN_STYLE_PROPS) {
    const next = (draft.styles[prop] ?? '').trim()
    if (!next) continue
    if (next === (info.styles[prop] ?? '').trim()) continue
    ops.push({ op: 'setStyle', ...base, prop, value: next })
  }
  return ops
}

export function ArtifactDesignPanel({ srcPath }: { srcPath: string }) {
  const t = useT()
  const design = useAppStore((s) => s.artifactDesign[srcPath])
  const info = useAppStore((s) => s.artifactSelectionInfo[srcPath])
  const busy = useAppStore((s) => s.artifactDesignBusy[srcPath] === true)
  const history = useAppStore((s) => s.artifactDesignHistory[srcPath])
  const chips = useAppStore((s) => s.artifactChips)
  const viewVersion = useAppStore((s) => s.artifactViewMeta[srcPath]?.version ?? 0)
  const refresh = useAppStore((s) => s.refreshDesignSelection)
  const applyOps = useAppStore((s) => s.applyArtifactDesignOps)
  const undo = useAppStore((s) => s.undoArtifactDesign)
  const redo = useAppStore((s) => s.redoArtifactDesign)
  const focusReq = useAppStore((s) => s.artifactDesignFocus[srcPath])
  const openFile = useAppStore((s) => s.openFile)
  const workspace = useAppStore((s) => s.workspace)
  const showToast = useAppStore((s) => s.showToast)

  const designOn = !!design && (design.wanted || design.enabled)
  // chip 的"内容签名"：用户每选一次（或 rebase 一次）都要重读页面的 selectionInfo。
  // 不用 chip 的 identity 判，因为它每次都是新数组；也不只看 length（换元素时长度不变）。
  const chipsSig = useMemo(() => chips.map((c) => `${c.key}@${c.version ?? 0}`).join('|'), [chips])

  useEffect(() => {
    if (!srcPath || !designOn) return
    void refresh(srcPath)
  }, [srcPath, designOn, chipsSig, viewVersion, refresh])

  const [draft, setDraft] = useState<Draft>({ text: '', styles: {} })
  const [collapsed, setCollapsed] = useState(false)
  const rootRef = useRef<HTMLDivElement>(null)
  // 上一次已经提交过的 op 签名：Enter 应用后紧接着失焦会再走一次 commit，而那时
  // info 还是旧的（新版本还没重载完），buildOps 会算出同一批 op —— 不拦就会白发一次
  // 请求（并弹一句"内容没有变化"的 toast）。必须放在任何 early return 之前（hooks 顺序）。
  const lastSentRef = useRef('')
  // 重新播种的判据：**哪个元素**（selector）+ **哪一版**。同一元素同一版内用户打字
  // 不能被一次无关的 selectionInfo 刷新清掉；换了元素/换了版本才该覆盖草稿。
  const seedKey = info ? `${info.selector}@${info.version}` : ''
  const seededRef = useRef('')
  useEffect(() => {
    if (!info) {
      seededRef.current = ''
      return
    }
    if (seededRef.current === seedKey) return
    seededRef.current = seedKey
    // 新元素/新版本 = 上一轮提交的签名失效：否则用户改回同一个值再改一次会被
    // `lastSentRef` 当成重复请求吞掉。
    lastSentRef.current = ''
    setDraft(draftOf(info))
  }, [info, seedKey])

  // 右键菜单「改文案 / 改颜色 / 改字号」：滚进视野并聚焦对应输入框。
  // 用 data-adp-field 查询而不是给每个字段建 ref：字段是数据驱动的，加一条样式
  // 不需要再改一次聚焦表。nonce 让"同一项点两次"也能重新选中。
  useEffect(() => {
    if (!focusReq) return
    setCollapsed(false)
    const root = rootRef.current
    if (!root) return
    const el = root.querySelector(`[data-adp-field="${focusReq.field}"]`) as HTMLInputElement | HTMLTextAreaElement | null
    if (!el) return
    el.focus()
    if (typeof el.select === 'function') el.select()
  }, [focusReq])

  // 未应用的草稿项数发布给 store（D3-A Slice 6a）：工具条上的画板切换读它来禁用切换。
  // 切画板 = 导航预览页 → 选区重新播种 → 草稿被覆盖；挡住那一次点击比静默吞掉输入好。
  // 卸载/收起时归零（否则这条 srcPath 会永远显示"有未保存改动"，切换器再也点不动）。
  const pendingCount = designOn && info ? opsOf(info, draft).length : 0
  const setDesignDirty = useAppStore((s) => s.setArtifactDesignDirty)
  useEffect(() => {
    setDesignDirty(srcPath, pendingCount)
    return () => setDesignDirty(srcPath, 0)
  }, [srcPath, pendingCount, setDesignDirty])

  // 面板的可见性只看页面自己的选区（纪律 3）。设计模式没开 / 没有单元素选区 → 不渲染。
  if (!designOn || !info) return null

  const art = artifactIdOfSrc(srcPath)
  const pinned = !!art?.version && art.version > 0
  const source = sourcePartsOf(info.dataSrc)
  // 钉住标签也能改（bridge 会判 base_version 是否还是 latest），但改完这条标签会切到
  // 新版本 —— 面板上说明这一点，免得用户以为"改完还在看旧版"。
  const canEdit = info.editable && !busy
  const undoDepth = history?.undo?.length ?? 0
  const redoDepth = history?.redo?.length ?? 0

  // 想撤销某条样式请用撤销按钮（它会发服务端读出的 remove 逆操作）。
  const pending = opsOf(info, draft)
  const dirty = pending.length > 0

  const commit = async () => {
    if (!canEdit) return
    const ops = opsOf(info, draft)
    if (!ops.length) return
    const sig = JSON.stringify(ops)
    if (sig === lastSentRef.current) return
    lastSentRef.current = sig
    const r = await applyOps(srcPath, ops)
    // 失败：页面已经被 store 还原了，草稿也要跟着回去（否则面板显示的是一个
    // 并不存在的状态，用户再点一次还会发同样的 op）。同时放开签名闸，允许重试。
    if (!r.ok && info) {
      lastSentRef.current = ''
      setDraft(draftOf(info))
    }
  }

  const onTextKey = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    // 多行字段：Enter 是换行，Cmd/Ctrl+Enter 才是"应用"（与单行字段的 Enter 对齐）。
    if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) {
      e.preventDefault()
      void commit()
    }
  }

  const onStyleKey = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.nativeEvent.isComposing || e.keyCode === 229) return // 输入法上屏不算回车
    if (e.key === 'Enter') {
      e.preventDefault()
      void commit()
    }
  }

  const setStyle = (prop: string, value: string) =>
    setDraft((d) => ({ ...d, styles: { ...d.styles, [prop]: value } }))

  // 字号步进：只处理 `数字 + 可选单位`；`calc()`/`clamp()` 这类复杂值原样保留，
  // 不硬拆（拆错会把用户的 CSS 改坏）。
  const stepFont = (delta: number) => {
    const raw = String(draft.styles['font-size'] ?? '').trim()
    const m = /^(-?\d+(?:\.\d+)?)\s*(px|rem|em|%)?$/.exec(raw)
    if (!m) return
    const unit = m[2] || 'px'
    const next = Math.max(0, Math.min(240, Number(m[1]) + delta))
    setStyle('font-size', `${Number(next.toFixed(2))}${unit}`)
  }

  const copySelector = async () => {
    if (!info.selector) {
      showToast(t('artifacts.design.context.noSelector'), 'error')
      return
    }
    const ok = await copyText(info.selector)
    showToast(
      ok
        ? t('artifacts.design.context.selectorCopied').replace('{selector}', info.selector)
        : t('artifacts.design.context.copyFailed'),
      ok ? 'ok' : 'error',
    )
  }

  const openSource = () => {
    const ws = String(workspace ?? '').replace(/\\/g, '/').replace(/\/$/, '')
    if (!source.path || !ws) {
      showToast(t('artifacts.design.context.noSource'), 'error')
      return
    }
    const abs = source.path.startsWith('/') ? source.path : `${ws}/${source.path}`
    openFile(abs, undefined, 'source', source.line || undefined)
  }

  const sourceLabel = source.path || t('artifacts.design.panel.sourceMissing')
  const sourcePos = source.line ? `:${source.line}${source.col ? `:${source.col}` : ''}` : ''

  return (
    <div
      ref={rootRef}
      className={`art-design-panel${collapsed ? ' collapsed' : ''}${busy ? ' busy' : ''}`}
      role="region"
      aria-label={t('artifacts.design.panel.title')}
    >
      <div className="adp-head">
        <div className="adp-id">
          <span className="adp-glyph" aria-hidden="true">&lt;/&gt;</span>
          <div className="adp-id-body">
            <div className="adp-id-line">
              <span className="adp-tag mono">{info.tag}</span>
              <span className="adp-selector mono" title={info.selector}>{info.selector || '—'}</span>
              <span className="adp-ver mono">v{info.version}</span>
            </div>
            <button
              type="button"
              className={`adp-source${source.path ? '' : ' missing'}`}
              title={source.path ? t('artifacts.design.panel.openSource') : t('artifacts.design.panel.noSource')}
              disabled={!source.path}
              onClick={openSource}
            >
              <span className="adp-source-dot" aria-hidden="true" />
              <span className="adp-source-path mono">{sourceLabel}</span>
              {sourcePos && <span className="adp-source-pos mono">{sourcePos}</span>}
            </button>
          </div>
        </div>
        <div className="adp-head-actions">
          <button type="button" className="adp-icon-btn" title={t('artifacts.design.panel.copySelector')} aria-label={t('artifacts.design.panel.copySelector')} onClick={() => void copySelector()}>
            <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><rect x="5" y="5" width="8" height="8" rx="1.6" fill="none" stroke="currentColor" strokeWidth="1.2" /><path d="M11 5V3.6A1.6 1.6 0 0 0 9.4 2H3.6A1.6 1.6 0 0 0 2 3.6v5.8A1.6 1.6 0 0 0 3.6 11H5" fill="none" stroke="currentColor" strokeWidth="1.2" /></svg>
          </button>
          <button type="button" className="adp-icon-btn" title={t('artifacts.design.panel.openSource')} aria-label={t('artifacts.design.panel.openSource')} disabled={!source.path} onClick={openSource}>
            <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M6 4 2.8 8 6 12M10 4l3.2 4L10 12" fill="none" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" strokeLinejoin="round" /></svg>
          </button>
          <span className="adp-vline" aria-hidden="true" />
          <button type="button" className="adp-icon-btn" title={t('artifacts.design.panel.undoTitle')} aria-label={t('artifacts.design.panel.undo')} data-adp-action="undo" disabled={!undoDepth || busy} onClick={() => void undo(srcPath)}>
            <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="M5.5 3.5 2.8 6.2l2.7 2.7" fill="none" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" strokeLinejoin="round" /><path d="M2.9 6.2h5.3a4 4 0 0 1 0 8H6" fill="none" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" /></svg>
            {undoDepth > 0 && <span className="adp-count">{undoDepth}</span>}
          </button>
          <button type="button" className="adp-icon-btn" title={t('artifacts.design.panel.redoTitle')} aria-label={t('artifacts.design.panel.redo')} data-adp-action="redo" disabled={!redoDepth || busy} onClick={() => void redo(srcPath)}>
            <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="m10.5 3.5 2.7 2.7-2.7 2.7" fill="none" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" strokeLinejoin="round" /><path d="M13.1 6.2H7.8a4 4 0 0 0 0 8H10" fill="none" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round" /></svg>
            {redoDepth > 0 && <span className="adp-count">{redoDepth}</span>}
          </button>
          <span className="adp-vline" aria-hidden="true" />
          <button
            type="button"
            className={`adp-icon-btn adp-collapse${collapsed ? ' is-collapsed' : ''}`}
            title={collapsed ? t('artifacts.design.panel.expand') : t('artifacts.design.panel.collapse')}
            aria-label={collapsed ? t('artifacts.design.panel.expand') : t('artifacts.design.panel.collapse')}
            aria-expanded={!collapsed}
            onClick={() => setCollapsed((v) => !v)}
          >
            <svg viewBox="0 0 16 16" width="14" height="14" aria-hidden="true"><path d="m4 6 4 4 4-4" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" strokeLinejoin="round" /></svg>
          </button>
        </div>
      </div>

      {!collapsed && (
        <>
          {(!info.editable || pinned) && (
            <div className={`adp-note${!info.editable ? ' warn' : ''}`}>
              <span className="adp-note-dot" aria-hidden="true" />
              {!info.editable
                ? t('artifacts.design.panel.noSource')
                : t('artifacts.design.panel.pinned').replace('{v}', String(art?.version ?? 0))}
            </div>
          )}

          <div className="adp-body">
            <section className="adp-card adp-card-content">
              <header className="adp-card-head">
                <span>{t('artifacts.design.panel.content')}</span>
                <span className="adp-card-meta mono">{t('artifacts.design.panel.chars').replace('{n}', String(draft.text.length))}</span>
              </header>
              <textarea
                className="adp-textarea mono"
                data-adp-field="text"
                rows={3}
                value={draft.text}
                disabled={!canEdit || !info.textEditable}
                title={info.textEditable ? t('artifacts.design.panel.hint') : t('artifacts.design.panel.textLocked')}
                onChange={(e) => setDraft((d) => ({ ...d, text: e.target.value }))}
                onBlur={() => void commit()}
                onKeyDown={onTextKey}
              />
              <div className="adp-card-foot">
                <span>{info.textEditable ? t('artifacts.design.panel.autoSave') : t('artifacts.design.panel.textLocked')}</span>
                <kbd>⌘↵</kbd>
              </div>
            </section>

            <section className="adp-card">
              <header className="adp-card-head">
                <span>{t('artifacts.design.panel.type')}</span>
                <span className="adp-card-meta mono">type</span>
              </header>
              <label className="adp-field">
                <span className="adp-label">{t(styleLabelKey('font-size'))}</span>
                <div className="adp-stepper">
                  <button type="button" className="adp-step" disabled={!canEdit} aria-label="−" onClick={() => stepFont(-1)}>−</button>
                  <input
                    className="adp-input mono"
                    data-adp-field="font-size"
                    value={draft.styles['font-size'] ?? ''}
                    disabled={!canEdit}
                    spellCheck={false}
                    placeholder={info.styles['font-size'] ?? ''}
                    title={`font-size: ${info.styles['font-size'] ?? ''}`}
                    onChange={(e) => setStyle('font-size', e.target.value)}
                    onBlur={() => void commit()}
                    onKeyDown={onStyleKey}
                  />
                  <button type="button" className="adp-step" disabled={!canEdit} aria-label="+" onClick={() => stepFont(1)}>+</button>
                </div>
              </label>
              <label className="adp-field">
                <span className="adp-label">{t(styleLabelKey('color'))}</span>
                <div className="adp-color">
                  <span className={`adp-swatch${isTransparent(draft.styles.color) ? ' transparent' : ''}`} style={isTransparent(draft.styles.color) ? undefined : { background: safeColor(draft.styles.color) }} aria-hidden="true" />
                  <input
                    className="adp-input mono"
                    data-adp-field="color"
                    value={draft.styles.color ?? ''}
                    disabled={!canEdit}
                    spellCheck={false}
                    placeholder={info.styles.color ?? ''}
                    title={`color: ${info.styles.color ?? ''}`}
                    onChange={(e) => setStyle('color', e.target.value)}
                    onBlur={() => void commit()}
                    onKeyDown={onStyleKey}
                  />
                </div>
              </label>
            </section>

            <section className="adp-card">
              <header className="adp-card-head">
                <span>{t('artifacts.design.panel.spacing')}</span>
                <span className="adp-card-meta mono">box</span>
              </header>
              <label className="adp-field">
                <span className="adp-label">{t(styleLabelKey('background-color'))}</span>
                <div className="adp-color">
                  <span className={`adp-swatch${isTransparent(draft.styles['background-color']) ? ' transparent' : ''}`} style={isTransparent(draft.styles['background-color']) ? undefined : { background: safeColor(draft.styles['background-color']) }} aria-hidden="true" />
                  <input
                    className="adp-input mono"
                    data-adp-field="background-color"
                    value={draft.styles['background-color'] ?? ''}
                    disabled={!canEdit}
                    spellCheck={false}
                    placeholder={info.styles['background-color'] ?? ''}
                    title={`background-color: ${info.styles['background-color'] ?? ''}`}
                    onChange={(e) => setStyle('background-color', e.target.value)}
                    onBlur={() => void commit()}
                    onKeyDown={onStyleKey}
                  />
                </div>
              </label>
              <div className="adp-pair">
                <label className="adp-field">
                  <span className="adp-label">{t(styleLabelKey('margin'))}</span>
                  <input
                    className="adp-input mono"
                    data-adp-field="margin"
                    value={draft.styles.margin ?? ''}
                    disabled={!canEdit}
                    spellCheck={false}
                    placeholder={info.styles.margin ?? ''}
                    title={`margin: ${info.styles.margin ?? ''}`}
                    onChange={(e) => setStyle('margin', e.target.value)}
                    onBlur={() => void commit()}
                    onKeyDown={onStyleKey}
                  />
                </label>
                <label className="adp-field">
                  <span className="adp-label">{t(styleLabelKey('padding'))}</span>
                  <input
                    className="adp-input mono"
                    data-adp-field="padding"
                    value={draft.styles.padding ?? ''}
                    disabled={!canEdit}
                    spellCheck={false}
                    placeholder={info.styles.padding ?? ''}
                    title={`padding: ${info.styles.padding ?? ''}`}
                    onChange={(e) => setStyle('padding', e.target.value)}
                    onBlur={() => void commit()}
                    onKeyDown={onStyleKey}
                  />
                </label>
              </div>
            </section>
          </div>

          <footer className="adp-foot">
            <span className={`adp-status${dirty ? ' dirty' : ''}`}>
              <span className="adp-status-dot" aria-hidden="true" />
              {dirty ? t('artifacts.design.panel.dirty').replace('{n}', String(pending.length)) : t('artifacts.design.panel.clean')}
            </span>
            <span className="adp-foot-hint">{t('artifacts.design.panel.sourceHint')}</span>
            <button type="button" className="adp-apply" disabled={!dirty || !canEdit} onClick={() => void commit()}>
              {busy ? <span className="adp-spinner" aria-hidden="true" /> : null}
              {t('artifacts.design.panel.apply')}
            </button>
          </footer>
        </>
      )}
    </div>
  )
}
