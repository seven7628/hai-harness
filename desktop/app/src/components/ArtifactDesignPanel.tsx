// ArtifactDesignPanel.tsx —— 设计模式「直接操作」的紧凑属性面板（Design Mode D2-A）。
//
// 位置：产物工具条与 `.browser-shot` 之间（WebTab 渲染）。原生视图的矩形由
// embedRectOf(shotRef) 量，面板占掉的高度会让视图自动下移 —— 不做覆盖式浮层
// （WebContentsView 恒合成在 DOM 之上，浮层会被画面盖住，§17.11 同一条理由）。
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

  const designOn = !!design && (design.wanted || design.enabled)
  // chip 的"内容签名"：用户每选一次（或 rebase 一次）都要重读页面的 selectionInfo。
  // 不用 chip 的 identity 判，因为它每次都是新数组；也不只看 length（换元素时长度不变）。
  const chipsSig = useMemo(() => chips.map((c) => `${c.key}@${c.version ?? 0}`).join('|'), [chips])

  useEffect(() => {
    if (!srcPath || !designOn) return
    void refresh(srcPath)
  }, [srcPath, designOn, chipsSig, viewVersion, refresh])

  const [draft, setDraft] = useState<Draft>({ text: '', styles: {} })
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
    setDraft(draftOf(info))
  }, [info, seedKey])

  // 面板的可见性只看页面自己的选区（纪律 3）。设计模式没开 / 没有单元素选区 → 不渲染。
  if (!designOn || !info) return null

  const art = artifactIdOfSrc(srcPath)
  const pinned = !!art?.version && art.version > 0
  // 钉住标签也能改（bridge 会判 base_version 是否还是 latest），但改完这条标签会切到
  // 新版本 —— 面板上说明这一点，免得用户以为"改完还在看旧版"。
  const canEdit = info.editable && !busy
  const undoDepth = history?.undo?.length ?? 0
  const redoDepth = history?.redo?.length ?? 0

  // buildOps 只把**真的改过**的字段变成 op：空输入 = "没有改动"（不是"清空这条样式"）。
  // 想撤销某条样式请用撤销按钮（它会发服务端读出的 remove 逆操作）。
  const buildOps = (): ArtifactDesignOp[] => {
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

  const commit = async () => {
    if (!canEdit) return
    const ops = buildOps()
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

  return (
    <div className="art-design-panel" role="group" aria-label={t('artifacts.design.panel.title')}>
      <div className="adp-hd">
        <span className="adp-title">{t('artifacts.design.panel.title')}</span>
        <span className="adp-tag mono" title={info.dataSrc || t('artifacts.design.panel.noSource')}>
          {info.tag}
          {info.dataSrc ? ` · ${info.dataSrc}` : ''}
        </span>
        <span style={{ flex: '1 1 auto' }} />
        <button
          className="bt-nav adp-act"
          disabled={!undoDepth || busy}
          title={t('artifacts.design.panel.undoTitle')}
          onClick={() => void undo(srcPath)}
        >
          ↺ {t('artifacts.design.panel.undo')}
          {undoDepth ? ` ${undoDepth}` : ''}
        </button>
        <button
          className="bt-nav adp-act"
          disabled={!redoDepth || busy}
          title={t('artifacts.design.panel.redoTitle')}
          onClick={() => void redo(srcPath)}
        >
          ↻ {t('artifacts.design.panel.redo')}
          {redoDepth ? ` ${redoDepth}` : ''}
        </button>
      </div>
      {!info.editable && <div className="adp-hint">{t('artifacts.design.panel.noSource')}</div>}
      {pinned && (
        <div className="adp-hint">
          {t('artifacts.design.panel.pinned').replace('{v}', String(art?.version ?? 0))}
        </div>
      )}
      <div className="adp-grid">
        <label className="adp-row adp-row-text">
          <span className="adp-label">{t('artifacts.design.panel.text')}</span>
          <textarea
            className="adp-input adp-textarea mono"
            rows={2}
            value={draft.text}
            disabled={!canEdit || !info.textEditable}
            title={info.textEditable ? t('artifacts.design.panel.hint') : t('artifacts.design.panel.textLocked')}
            onChange={(e) => setDraft((d) => ({ ...d, text: e.target.value }))}
            onBlur={() => void commit()}
            onKeyDown={onTextKey}
          />
        </label>
        {DESIGN_STYLE_PROPS.map((prop) => (
          <label className="adp-row" key={prop}>
            <span className="adp-label">{t(styleLabelKey(prop))}</span>
            <input
              className="adp-input mono"
              value={draft.styles[prop] ?? ''}
              disabled={!canEdit}
              spellCheck={false}
              placeholder={info.styles[prop] ?? ''}
              title={info.styles[prop] ? `${prop}: ${info.styles[prop]}` : prop}
              onChange={(e) => setDraft((d) => ({ ...d, styles: { ...d.styles, [prop]: e.target.value } }))}
              onBlur={() => void commit()}
              onKeyDown={(e) => {
                if (e.nativeEvent.isComposing || e.keyCode === 229) return // 输入法上屏不算回车
                if (e.key === 'Enter') {
                  e.preventDefault()
                  void commit()
                }
              }}
            />
          </label>
        ))}
      </div>
    </div>
  )
}
