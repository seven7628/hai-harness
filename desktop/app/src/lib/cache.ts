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

export function cacheHit(cacheRead?: number, input?: number): CacheHit {
  const cr = Number.isFinite(cacheRead) ? Math.max(0, cacheRead as number) : 0
  const inTok = Number.isFinite(input) ? Math.max(0, input as number) : 0
  if (inTok <= 0) return { overInput: false }
  const raw = (cr / inTok) * 100
  if (raw > 100) return { pct: 100, overInput: true }
  // 浮点擦边（99.99999999）只是舍入噪音，不算异常
  return { pct: raw, overInput: false }
}
