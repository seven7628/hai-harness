import { memo, useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import type { MsgBlock } from '../../../store/useAppStore'
import { FoldIcon } from '../FoldIcon'
import { batchRunningLine, batchStatus } from './batch'
import { RichStats } from './RichStats'
import './batch.css'

type Tool = Extract<MsgBlock, { kind: 'tool' }>

/* 一组调用折成一行 —— 设计 .cy-act（ui.js:2373）：
     「Globbed 模式 · 202 files · 277 ms」+ 右端一个折角
   语法是「动词 · 对象 · 这个动词数的那个量 · 耗时」，量由 batchLine 从真实调用里算，
   这里只负责**它是个可开合的行**：设计给 .cy-act 的是 role=button / tabindex / aria-expanded，
   点开才出现这一组逐条的行（.cy-rows.collapse）。

   规格（2026-10）给这条行加了两件事：
     ① 执行期间说清进度 —— 「3 tool calls · 1 completed · 2 running · 12 s」，
        而不是一句静态的 Read/Globbed（数字全部来自真实 status，见 batch.ts）；
     ② 全部结束自动收缩 —— 但失败必须在收缩态看得见，所以失败调用各占一行摘要。
   默认展开、用户手动点过之后就不再自动开合（尊重用户的选择）。 */
export const BatchGroup = memo(function BatchGroup({ line, calls, children }: { line: string; calls?: Tool[]; children: ReactNode }) {
  const [open, setOpen] = useState(true)
  // 用户手动点过 → 后续状态变化不再自动开合（规格：可手动展开/收缩）
  const touchedRef = useRef(false)
  const running = calls && calls.length ? batchStatus(calls) : null
  const head = running && !running.settled ? batchRunningLine(calls!) : line
  const failed = calls ? calls.filter((c) => c.isError) : []

  // 从「还在跑」变成「全结束」的那一下自动收起；只做一次，且不覆盖用户手动操作
  useEffect(() => {
    if (!running || !running.settled || touchedRef.current) return
    setOpen(false)
  }, [running, running?.settled])

  const toggle = () => {
    touchedRef.current = true
    setOpen((v) => !v)
  }

  /* 含 `render_ui` 的批次**不画折叠壳**（审计 50-audit F1，挡用级）：
     render_ui 的产物是一块**界面**（内容），不是「过程」的噪声 —— 把它折进「1 call · 1ms」
     这一行等于让新能力在真机皮肤下默认不存在。实测（e2e:skin-blocks，真皮肤 +
     `grid-template-rows: 0fr`）：折叠态块树第一屏可见高度 **0px**，点开才 262.7px。
     做法是让这一批**没有可收缩的容器**：子节点直接铺在转录里（与旁白同级），
     而不是给 BatchGroup 加一条「永不自动收起」的通用例外（那会让「组头」和实际行为不一致，
     也让 reader 关掉之后再也分不清哪一批是特殊的）。 */
  if (calls?.some((c) => c.name === 'render_ui')) return <>{children}</>

  return (
    <>
      <button
        type="button"
        className="rt-batch"
        aria-expanded={open}
        data-failed={failed.length ? '1' : undefined}
        onClick={toggle}
        onKeyDown={(e) => {
          if (e.key !== 'Enter' && e.key !== ' ') return
          e.preventDefault()
          toggle()
        }}
      >
        <span className="rt-batch-t"><RichStats text={head} /></span>
        {failed.length ? <span className="rt-batch-x" aria-label={`${failed.length} failed`}>✗ {failed.length}</span> : null}
        <FoldIcon open={open} />
      </button>
      <div className={'rt-collapse' + (open ? ' open' : '')}>
        <div>{children}</div>
      </div>
      {/* 失败不再另起一份摘要（2026-10 用户口径）：每条失败调用**自己**那行就带着
          「✗ 原因」（ToolRow 的 .tool-err，原因走 lib/failureLine.ts）。组头已经有
          「✗ N」说明这一组里有几处失败，再抄一遍原因行只是重复，还会在展开态和行内
          那行并排出现（用户截图里就是这么读成"两条失败"的）。 */}
    </>
  )
})
