// 浏览器探针的**唯一**入口：把 lab/*.mjs 用了两年的那套 CDP 小 API 落到 playwright 上。
//
// 为什么要有这层壳（20-perf.md §2.3「仪器本身的三个洞」之一）：
// 42 个探针原来 import 的是某台开发机上的私有 skills 目录（`/Users/<user>/.agents/skills/
// design-taste-frontend/scripts/lib/cdp.mjs`）。换台机器整组探针 ENOENT，`passed` 列表里
// 全是「跑不了」，任何 A/B 都退化成感觉。
// devDependencies 里本来就有 playwright，所以把 API 面按**现有调用点**重实现一遍，
// 而不是去改 500 处调用（那会把「修仪器」变成「重写仪器」，顺带把读数全换掉）。
//
// 兼容面（照 lab/ 的实际用法统计出来的，别再凭印象加）：
//   Browser.launch({width,height,headless}) → b
//   b.newPage({width,height,reducedMotion}) → page
//   page.goto(url,{settleMs,waitUntil})  page.eval(fn,arg)  page.send(cdp方法,参数)
//   page.sessionId                        page.consoleErrors
//   page.wheel(deltaY,{step,pauseMs})     page.emulateMedia / keyboard / locator / on / …
//   b.on(sessionId,'Runtime.exceptionThrown',cb)   b.on('disconnected',cb)   b.close()
//
// 环境变量（都不是必需的）：
//   LAB_URL            探针自己读，这里不碰
//   LAB_CHANNEL        playwright 的 channel（如 chrome；默认用 playwright 自带 chromium）
//   LAB_CHROMIUM_PATH  直接指定浏览器可执行文件
//   LAB_HEADLESS=0     有头跑（排障用）
import { chromium } from 'playwright'

const MISSING_BROWSER = /Executable doesn't exist|does not exist|ENOENT/i

// 后台节流三件套：量 idle CPU / rAF 间隔的探针（probe-idle-raf 等）如果让 Chromium 把
// 不在前台的渲染进程降频，读数就是节流器的而不是应用的。playwright 默认不关这些。
const BASE_ARGS = [
  '--disable-background-timer-throttling',
  '--disable-renderer-backgrounding',
  '--disable-backgrounding-occluded-windows',
  '--disable-dev-shm-usage',
]

async function launchChromium({ headless, channel, executablePath, args }) {
  return chromium.launch({
    headless,
    channel,
    executablePath,
    args: [...BASE_ARGS, ...args],
  })
}

export const Browser = {
  /**
   * 起一个 Chromium。返回的壳对象只保证上面的兼容面；要原始 playwright 对象拿 `.browser`。
   */
  async launch({ width = 1280, height = 900, headless = true, channel, executablePath, args = [] } = {}) {
    const opts = {
      // LAB_HEADLESS=0 只影响默认值，显式参数优先
      headless: process.env.LAB_HEADLESS === '0' ? false : headless,
      channel: channel ?? process.env.LAB_CHANNEL ?? undefined,
      executablePath: executablePath ?? process.env.LAB_CHROMIUM_PATH ?? undefined,
      args,
    }
    let browser
    try {
      browser = await launchChromium(opts)
    } catch (err) {
      // 本机没装 playwright 的浏览器是**常见**状态（CI 里靠 `npx playwright install`）。
      // 系统装了 Chrome 就直接借它，并且明说借了谁 —— 静默换浏览器会让读数无法比较。
      if (opts.channel || opts.executablePath || !MISSING_BROWSER.test(String(err?.message))) throw err
      process.stderr.write('[browser] playwright 自带 chromium 不可用，回退到系统 Chrome（channel=chrome）\n')
      try {
        browser = await launchChromium({ ...opts, channel: 'chrome' })
      } catch {
        throw new Error(
          'Browser.launch 失败：playwright 的 chromium 与系统 Chrome 都起不来。\n' +
            '  装浏览器：npx playwright install chromium\n' +
            '  或用系统 Chrome：LAB_CHANNEL=chrome node lab/xxx.mjs\n' +
            `  原始错误：${String(err?.message ?? err).split('\n')[0]}`,
        )
      }
    }

    const viewport = { width, height }
    const pages = new Map() // sessionId → session 状态（CDP 会话 + 事件回调）
    let seq = 0

    const shell = {
      browser,
      viewport,

      async newPage(pageOpts = {}) {
        const w = pageOpts.width ?? viewport.width
        const h = pageOpts.height ?? viewport.height
        const context = await browser.newContext({
          viewport: { width: w, height: h },
          deviceScaleFactor: pageOpts.deviceScaleFactor ?? 1,
          reducedMotion: pageOpts.reducedMotion ? 'reduce' : 'no-preference',
          ...(pageOpts.colorScheme ? { colorScheme: pageOpts.colorScheme } : {}),
        })
        const page = await context.newPage()
        const sessionId = `page-${++seq}`
        const consoleErrors = []

        // playwright 的 pageerror 是「未捕获异常」；console.error 是显式打出来的错误。
        // 老 cdp.mjs 的 consoleErrors 两者都收（外加 Runtime.exceptionThrown），
        // 探针用 `page.consoleErrors?.length` 判「页面有没有炸」，所以保持同一口径。
        page.on('pageerror', (err) => consoleErrors.push(String(err?.message ?? err)))
        page.on('console', (msg) => {
          if (msg.type() === 'error') consoleErrors.push(msg.text())
        })

        const state = {
          page,
          context,
          consoleErrors,
          cdp: null, // Promise<CDPSession>，首次 send/on 时创建
          enabled: new Set(), // 已发过 <Domain>.enable 的域
          handlers: new Map(), // method → Set<cb>
        }
        pages.set(sessionId, state)

        state.ensureCdp = () => {
          if (!state.cdp) state.cdp = context.newCDPSession(page)
          return state.cdp
        }
        state.enableDomainOnce = async (session, domain) => {
          if (state.enabled.has(domain)) return
          state.enabled.add(domain)
          // 不是每个域都有 enable（Emulation/Input 就没有），失败不影响注册本身
          try {
            await session.send(`${domain}.enable`)
          } catch { /* 该域无需 enable */ }
        }

        const api = {
          sessionId,
          consoleErrors,
          page,
          context,

          async goto(url, { settleMs = 0, waitUntil = 'domcontentloaded', timeout = 30_000 } = {}) {
            try {
              await page.goto(url, { waitUntil, timeout })
            } catch (err) {
              // dev server 首帧偶发等不到 domcontentloaded（HMR 重连/字体阻塞）时不要直接炸：
              // 探针下一行永远是「轮询 __store 就绪」，把判断权交给它，比一个 goto 超时有用。
              if (!/Timeout/i.test(String(err?.message))) throw err
              process.stderr.write(`[browser] goto 等待 ${waitUntil} 超时，继续（探针会自己轮询就绪）\n`)
            }
            if (settleMs > 0) await page.waitForTimeout(settleMs)
            return page.url()
          },

          /** = page.evaluate。名字沿用老 cdp.mjs 的 eval，500 处调用不用动。 */
          async eval(fn, arg) {
            return arg === undefined ? page.evaluate(fn) : page.evaluate(fn, arg)
          },

          /** 直通 CDP（Performance/Profiler/Input/Emulation…）。首次调用才建 session。 */
          async send(method, params) {
            const session = await state.ensureCdp()
            return session.send(method, params)
          },

          /**
           * 老 cdp.mjs 的滚轮助手：分步滚动（step 像素一轮，pauseMs 间隔），
           * 让滚动动画/interaction-driven 的代码有机会跑完 —— 一次到底会和真实用户不同。
           */
          async wheel(deltaY, { step = 120, pauseMs = 16, x, y } = {}) {
            const vp = page.viewportSize() ?? { width: w, height: h }
            await page.mouse.move(x ?? Math.round(vp.width / 2), y ?? Math.round(vp.height / 2))
            const dir = Math.sign(deltaY) || 1
            const magnitude = Math.max(1, Math.abs(step))
            let left = Math.abs(deltaY)
            while (left > 0) {
              const d = Math.min(magnitude, left)
              await page.mouse.wheel(0, dir * d)
              left -= d
              if (left > 0 && pauseMs > 0) await page.waitForTimeout(pauseMs)
            }
          },

          async close() {
            pages.delete(sessionId)
            try {
              await context.close()
            } catch { /* 已关闭 */ }
          },
        }

        // 其余方法直通 playwright 的 Page（keyboard/locator/on/waitForFunction/screenshot/
        // waitForTimeout/emulateMedia/…）：绑到 page 上，避免 this 丢失。
        return new Proxy(api, {
          get(target, prop, receiver) {
            if (prop in target || typeof prop === 'symbol') return Reflect.get(target, prop, receiver)
            const value = page[prop]
            return typeof value === 'function' ? value.bind(page) : value
          },
          has(target, prop) {
            return prop in target || prop in page
          },
        })
      },

      /**
       * 两种调用形状都要兼容：
       *   b.on(page.sessionId, 'Runtime.exceptionThrown', cb)  → 给该页的 CDP 会话注册
       *   b.on('disconnected', cb)                              → 直通 playwright Browser 事件
       */
      on(a, b, c) {
        if (typeof b === 'string' && pages.has(a)) {
          const state = pages.get(a)
          let set = state.handlers.get(b)
          if (!set) {
            set = new Set()
            state.handlers.set(b, set)
            const domain = b.split('.')[0]
            void (async () => {
              try {
                const session = await state.ensureCdp()
                await state.enableDomainOnce(session, domain)
                // 一个 CDP 方法只挂一个转发器：注册之后再 .on(...) 的回调也要能收到
                //（探针习惯「先 b.on(sid, method, cb)，再在流程中追加」）。
                session.on(b, (payload) => {
                  for (const handler of set) {
                    try {
                      handler(payload)
                    } catch (err) {
                      process.stderr.write(`[browser] 事件回调抛异常 ${b}: ${String(err?.message ?? err)}\n`)
                    }
                  }
                })
              } catch (err) {
                // 注册失败必须说出来：老实现静默丢监听时，探针会"全绿"，这是最坏的失败形态。
                process.stderr.write(`[browser] CDP 事件注册失败 ${a} ${b}: ${String(err?.message ?? err)}\n`)
              }
            })()
          }
          set.add(c)
          return shell
        }
        return browser.on(a, b)
      },

      off(a, b, c) {
        const state = pages.get(a)
        if (state && typeof b === 'string' && state.handlers.has(b)) {
          state.handlers.get(b).delete(c)
          return shell
        }
        return browser.off(a, b)
      },

      async close() {
        pages.clear()
        try {
          await browser.close()
        } catch { /* 已关闭 */ }
      },
    }

    return shell
  },
}

export default Browser
