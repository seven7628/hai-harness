/* 缓存命中率：唯一的实现。四个展示面都用它 —— 轮尾账（本轮）、状态栏（会话累计）、
   ctx 面板的「当前上下文 / 会话累计」两个口径。同一个词在四处各写一遍公式，迟早会出现
   「状态栏 91.2% / 轮尾账 88.7%」这种看着像 bug、其实只是分母不同的分歧。

   口径：cacheRead / input。`input` 是**总输入**，已含缓存命中与写入（core.Usage 的契约，
   Anthropic 语义在 provider 层归一；自证字段 InputSemantics）。所以：
   · 分母不是「未命中输入」—— 用 CacheMiss() 当分母会得到 100% 封顶的假象；
   · 分子只有 cacheRead：cacheWrite 是「刚写进缓存」，不是命中。

   两条防御（都是真实上游形态，不是假想）：
   1. input <= 0 → 无数据（undefined）。「没有数据」与「命中 0%」是两件事，展示层必须分开
      （状态栏以前把无数据写成 0.00%，读起来就是「缓存完全没命中」）。
   2. cacheRead > input → 夹到 100 并置 overInput：网关把 input 报成「未命中」、或计数
      漂移时会出现（core.CacheMiss 因此也有下限 0）。展示层据此说明「上游计数异常」，
      不静默 —— 一个 137.2% 的命中率比一个被夹住的 100% 更像 bug。 */
export interface CacheHit {
  /** 命中率（0..100，未四舍五入）；无数据 = undefined */
  pct?: number
  /** cacheRead 比 input 还大（上游计数异常）：pct 已夹到 100 */
  overInput: boolean
}

/** effectiveInput：总输入 token 的唯一修正口径（与 Go core.Usage.EffectiveInput /
 *  上下文洞察插件 effectiveInput 同口径）。
 *
 * core.Usage 契约里 `input` 已是总输入（含缓存命中/写入）；但历史记录在端点计数
 * 形状误判（被标成「已含缓存」而端点其实返回未命中段）时会留下 cacheRead+cacheWrite
 * > input 的不可能行。对这类行把缓存量补回，避免会话累计命中率 >100% 被夹成 100%。
 * 正常行原样返回；幂等。 */
export function effectiveInput(input?: number, cacheRead?: number, cacheWrite?: number): number {
  const inTok = Number.isFinite(input) ? Math.max(0, input as number) : 0
  const cr = Number.isFinite(cacheRead) ? Math.max(0, cacheRead as number) : 0
  const cw = Number.isFinite(cacheWrite) ? Math.max(0, cacheWrite as number) : 0
  return inTok < cr + cw ? inTok + cr + cw : inTok
}

export function cacheHit(cacheRead?: number, input?: number): CacheHit {
  const cr = Number.isFinite(cacheRead) ? Math.max(0, cacheRead as number) : 0
  const inTok = Number.isFinite(input) ? Math.max(0, input as number) : 0
  if (inTok <= 0) return { overInput: false }
  const raw = (cr / inTok) * 100
  if (raw > 100) return { pct: 100, overInput: true }
  // 浮点擦边（99.99999999）只是舍入噪音，不算异常
  return { pct: raw, overInput: false }
}

/** 当前上下文的命中率 = 最近一次**主 run** 调用的 cacheRead/input。
 *
 * 为什么不直接用会话累计值：它是「这个会话的缓存效率」，会被历史轮次（冷启动 / 过期 /
 * 子 agent 各自的冷前缀）稀释 —— 实测同一时刻：当前上下文 99.9%、会话累计 92.2%。
 * 想知道「现在这个上下文缓存还灵不灵」只有最近一轮能回答（ctx 面板的主数就是它）。
 * 子 agent 的调用有自己的上下文，不属于「当前上下文」，跳过。
 *
 * isSub 由调用方给（store 的 isSubAgentRun 需要 view，lib 不该依赖 store）。 */
export function currentContextHit(
  turns: readonly { runId?: string; cacheRead: number; input: number }[],
  isSub: (runId?: string) => boolean,
): number | undefined {
  for (let i = turns.length - 1; i >= 0; i--) {
    const t = turns[i]
    if (isSub(t.runId)) continue
    return cacheHit(t.cacheRead, t.input).pct
  }
  return undefined
}
