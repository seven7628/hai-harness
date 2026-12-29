#!/usr/bin/env node
// Real-bridge e2e for the ACP adapter (`hai-acp` + `hai-bridge`).
//
// What it does:
//   1. Locate or build hai-bridge / hai-acp / hai-exec (prefer env HAI_BRIDGE_BIN /
//      HAI_ACP_BIN; otherwise `go build -o <tmp>` from the repo root).
//   2. Create an isolated temp HOME + temp workspace (provider keys stripped from
//      the child env so the prompt path is expected to fail auth cleanly).
//   3. Speak ACP v1 over stdio: initialize → session/new (mcpServers rejection,
//      modes) → session/list → set_mode (valid + invalid) → set_title →
//      session/prompt (must settle with a structured error, never hang) →
//      session/load (replay before result) → session/resume → clean shutdown.
//   4. Check `hai-exec --version`.
//
// Env:
//   HAI_BRIDGE_BIN / HAI_ACP_BIN / HAI_EXEC_BIN   use existing binaries (no go build)
//   KEEP_ACP_E2E=1                                 keep temp dirs for debugging
//
// Exit 0 + prints ACP_E2E_PASS on success; non-zero with failing assertions otherwise.
import { spawn, spawnSync } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const APP_DIR = path.resolve(__dirname, '..')
const REPO = path.resolve(APP_DIR, '../..')

let pass = 0
let failCount = 0
const log = (...a) => console.log('[e2e-acp]', ...a)
function ok(label) {
  pass++
  console.log(`  ✅ ${label}`)
}
function bad(msg) {
  failCount++
  console.error(`  ❌ ${msg}`)
}
function check(cond, label, detail = '') {
  if (cond) ok(label)
  else bad(detail ? `${label}: ${detail}` : label)
  return !!cond
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms))

function buildBinary(out, pkg) {
  const res = spawnSync('go', ['build', '-o', out, pkg], { cwd: REPO, encoding: 'utf8' })
  if (res.status !== 0) {
    throw new Error(`go build ${pkg} failed (exit ${res.status}):\n${res.stderr || res.stdout}`)
  }
}

function stripProviderEnv(env) {
  const out = {}
  for (const [k, v] of Object.entries(env)) {
    if (/^(HAI_|GO_CODE_)/.test(k)) continue
    if (/(_API_KEY|_TOKEN|_SECRET)$/i.test(k)) continue
    // Common provider env vars that don't end in _API_KEY
    if (/^(ANTHROPIC_|OPENAI_|DEEPSEEK_|DASHSCOPE_|GEMINI_|GOOGLE_|OPENROUTER_|OLLAMA_)/.test(k)) continue
    out[k] = v
  }
  return out
}

class ACPClient {
  constructor(child) {
    this.child = child
    this.nextID = 0
    this.buf = ''
    this.pending = new Map()
    this.notifications = [] // {seq, method, params}
    this.waiters = []
    this.serverRequests = []
    this.seq = 0
    this.protocolErrors = []

    child.stdout.setEncoding('utf8')
    child.stdout.on('data', (chunk) => {
      this.buf += chunk
      let idx
      while ((idx = this.buf.indexOf('\n')) >= 0) {
        const line = this.buf.slice(0, idx).replace(/\r$/, '')
        this.buf = this.buf.slice(idx + 1)
        if (!line.trim()) continue
        this.handleLine(line)
      }
    })
    child.stderr.setEncoding('utf8')
    child.stderr.on('data', (chunk) => {
      this.stderrBuf = (this.stderrBuf || '') + chunk
    })
  }

  handleLine(line) {
    this.seq++
    let msg
    try {
      msg = JSON.parse(line)
    } catch (err) {
      this.protocolErrors.push(`non-JSON stdout line: ${line.slice(0, 200)} (${err.message})`)
      return
    }
    if (typeof msg !== 'object' || msg === null) {
      this.protocolErrors.push(`stdout JSON is not an object: ${line.slice(0, 200)}`)
      return
    }
    if (msg.jsonrpc !== '2.0') {
      this.protocolErrors.push(`jsonrpc != 2.0: ${line.slice(0, 200)}`)
    }
    if (msg.method && msg.id !== undefined) {
      // Server → client request. Answer so nothing ever hangs.
      this.serverRequests.push(msg)
      if (msg.method === 'session/request_permission') {
        this.write({ jsonrpc: '2.0', id: msg.id, result: { outcome: { outcome: 'cancelled' } } })
      } else if (msg.method === 'elicitation/create') {
        this.write({ jsonrpc: '2.0', id: msg.id, result: { action: 'cancel' } })
      } else {
        this.write({ jsonrpc: '2.0', id: msg.id, error: { code: -32601, message: 'not supported in e2e client' } })
      }
      return
    }
    if (msg.method) {
      const n = { seq: this.seq, method: msg.method, params: msg.params }
      this.notifications.push(n)
      this.pumpWaiters()
      return
    }
    if (msg.id !== undefined) {
      const key = String(msg.id)
      const p = this.pending.get(key)
      if (!p) return
      this.pending.delete(key)
      clearTimeout(p.timer)
      p.resolve({ msg, seq: this.seq })
    }
  }

  pumpWaiters() {
    for (let i = 0; i < this.waiters.length; i++) {
      const w = this.waiters[i]
      const idx = this.notifications.findIndex(w.pred)
      if (idx >= 0) {
        const [n] = this.notifications.splice(idx, 1)
        this.waiters.splice(i, 1)
        clearTimeout(w.timer)
        w.resolve(n)
        i--
      }
    }
  }

  write(obj) {
    this.child.stdin.write(JSON.stringify(obj) + '\n')
  }

  request(method, params, timeoutMs = 10000) {
    const id = ++this.nextID
    const key = String(id)
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(key)
        reject(new Error(`${method} timed out after ${timeoutMs}ms`))
      }, timeoutMs)
      this.pending.set(key, { resolve, reject, timer })
      const msg = { jsonrpc: '2.0', id, method }
      if (params !== undefined) msg.params = params
      this.write(msg)
    })
  }

  notify(method, params) {
    const msg = { jsonrpc: '2.0', method }
    if (params !== undefined) msg.params = params
    this.write(msg)
  }

  waitNotification(pred, timeoutMs = 5000) {
    const idx = this.notifications.findIndex(pred)
    if (idx >= 0) {
      const [n] = this.notifications.splice(idx, 1)
      return Promise.resolve(n)
    }
    return new Promise((resolve, reject) => {
      const w = { pred, resolve, timer: null }
      w.timer = setTimeout(() => {
        const i = this.waiters.indexOf(w)
        if (i >= 0) this.waiters.splice(i, 1)
        reject(new Error(`timed out waiting for notification after ${timeoutMs}ms`))
      }, timeoutMs)
      this.waiters.push(w)
    })
  }
}

function isErrorResponse(r) {
  return !!(r && r.msg && r.msg.error)
}

async function main() {
  const tmpRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'hai-acp-e2e-'))
  const keep = process.env.KEEP_ACP_E2E === '1'
  let proc = null
  try {
    const binDir = path.join(tmpRoot, 'bin')
    const home = path.join(tmpRoot, 'home')
    const workspace = path.join(tmpRoot, 'workspace')
    const childTmp = path.join(tmpRoot, 'tmp')
    for (const d of [binDir, home, workspace, childTmp]) fs.mkdirSync(d, { recursive: true })

    let bridgeBin = process.env.HAI_BRIDGE_BIN || ''
    let acpBin = process.env.HAI_ACP_BIN || ''
    let execBin = process.env.HAI_EXEC_BIN || ''
    if (!bridgeBin) {
      bridgeBin = path.join(binDir, 'hai-bridge')
      log('building hai-bridge…')
      buildBinary(bridgeBin, './desktop/bridge')
    }
    if (!acpBin) {
      acpBin = path.join(binDir, 'hai-acp')
      log('building hai-acp…')
      buildBinary(acpBin, './desktop/acp/cmd/hai-acp')
    }
    if (!execBin) {
      execBin = path.join(binDir, 'hai-exec')
      log('building hai-exec…')
      buildBinary(execBin, './desktop/acp/cmd/hai-exec')
    }
    check(fs.existsSync(bridgeBin), 'hai-bridge binary ready', bridgeBin)
    check(fs.existsSync(acpBin), 'hai-acp binary ready', acpBin)
    check(fs.existsSync(execBin), 'hai-exec binary ready', execBin)
    if (failCount > 0) throw new Error('binary setup failed')

    // hai-exec --version (small smoke)
    const ver = spawnSync(execBin, ['--version'], { encoding: 'utf8' })
    check(
      ver.status === 0 && /^hai-exec \S+/.test(ver.stdout || ''),
      'hai-exec --version prints version',
      `status=${ver.status} stdout=${JSON.stringify(ver.stdout)} stderr=${JSON.stringify(ver.stderr)}`,
    )

    const env = stripProviderEnv(process.env)
    env.HOME = home
    env.TMPDIR = childTmp
    env.HAI_BRIDGE_BIN = bridgeBin
    // Isolated temp HOME has no keys.json. Point the active provider at a closed
    // loopback port so the prompt fails fast and deterministically (structured
    // provider error) without ever touching the network.
    fs.mkdirSync(path.join(home, '.go-code'), { recursive: true })
    fs.writeFileSync(
      path.join(home, '.go-code', 'settings.json'),
      JSON.stringify({
        provider: {
          active: 'deepseek',
          deepseek: { base_url: 'http://127.0.0.1:1/v1' },
        },
      }),
    )

    // Spawn from the temp workspace: hai-bridge resolves a project `.env` relative
    // to its cwd (resolveToken), so running from the repo root would leak the
    // developer's real API token into the "isolated" temp HOME test.
    proc = spawn(acpBin, [], { env, cwd: workspace, stdio: ['pipe', 'pipe', 'pipe'] })
    let exited = null
    proc.on('exit', (code, signal) => {
      exited = { code, signal }
    })
    const client = new ACPClient(proc)

    // 1. initialize
    const init = await client.request('initialize', {
      protocolVersion: 1,
      clientCapabilities: {
        fs: { readTextFile: false, writeTextFile: false },
        terminal: false,
        session: { compaction: {} },
        elicitation: { form: {} },
      },
      clientInfo: { name: 'verify-acp-e2e', version: '1.0' },
    })
    check(!isErrorResponse(init), 'initialize succeeds', JSON.stringify(init.msg))
    const initRes = init.msg.result || {}
    check(initRes.protocolVersion === 1, 'initialize protocolVersion == 1', JSON.stringify(initRes.protocolVersion))
    const caps = initRes.agentCapabilities || {}
    check(caps.loadSession === true, 'agentCapabilities.loadSession true')
    check(
      caps.promptCapabilities && caps.promptCapabilities.image === true &&
        caps.promptCapabilities.audio === false && caps.promptCapabilities.embeddedContext === false,
      'promptCapabilities image=true audio=false embeddedContext=false',
      JSON.stringify(caps.promptCapabilities),
    )
    const scaps = caps.sessionCapabilities || {}
    check(!!scaps.list && typeof scaps.list === 'object', 'sessionCapabilities.list advertised')
    check(!!scaps.title && typeof scaps.title === 'object', 'sessionCapabilities.title advertised')
    check(!!scaps.resume && typeof scaps.resume === 'object', 'sessionCapabilities.resume advertised')
    check(Array.isArray(initRes.authMethods) && initRes.authMethods.length === 0, 'authMethods empty array')
    check(
      initRes.agentInfo && initRes.agentInfo.name === 'hai-harness' && typeof initRes.agentInfo.version === 'string',
      'agentInfo has name + version',
      JSON.stringify(initRes.agentInfo),
    )

    // 2. session/new
    const newRes = await client.request('session/new', { cwd: workspace, mcpServers: [] })
    check(!isErrorResponse(newRes), 'session/new succeeds', JSON.stringify(newRes.msg))
    const sid = (newRes.msg.result || {}).sessionId
    check(typeof sid === 'string' && /^[0-9a-f]{32}$/.test(sid), 'sessionId is 32 hex chars', String(sid))
    const modes = (newRes.msg.result || {}).modes || {}
    check(modes.currentModeId === 'auto', 'session/new modes.currentModeId == auto', JSON.stringify(modes))
    const modeIds = (modes.availableModes || []).map((m) => m.id)
    check(
      modeIds.join(',') === 'hitl,auto,full-access',
      'session/new availableModes hitl,auto,full-access',
      JSON.stringify(modeIds),
    )
    const cmds = await client.waitNotification(
      (n) => n.method === 'session/update' && n.params?.sessionId === sid &&
        n.params?.update?.sessionUpdate === 'available_commands_update',
      5000,
    )
    const cmdNames = (cmds.params.update.availableCommands || []).map((c) => c.name)
    check(
      cmdNames.includes('compact') && cmdNames.includes('summary') && cmdNames.includes('clear'),
      'available_commands_update lists compact/summary/clear',
      JSON.stringify(cmdNames),
    )

    // 3. session/new with non-empty mcpServers must be rejected
    const mcpRes = await client.request('session/new', {
      cwd: workspace,
      mcpServers: [{ name: 'fs', command: 'mcp-fs', args: [], env: [] }],
    })
    check(isErrorResponse(mcpRes), 'session/new rejects non-empty mcpServers')
    check(
      mcpRes.msg?.error?.code === -32602 && mcpRes.msg?.error?.data?.code === 'mcp_servers_unsupported',
      'mcpServers error is -32602 mcp_servers_unsupported',
      JSON.stringify(mcpRes.msg?.error),
    )

    // 4. session/list includes the session
    const listRes = await client.request('session/list', { cwd: workspace })
    check(!isErrorResponse(listRes), 'session/list succeeds', JSON.stringify(listRes.msg))
    const listed = (listRes.msg.result || {}).sessions || []
    const found = listed.find((s) => s.sessionId === sid)
    const realWs = fs.realpathSync(workspace)
    check(!!found, 'session/list includes created session', JSON.stringify(listed))
    check(found && found.cwd === realWs, 'session/list cwd is normalized absolute path', `${found?.cwd} vs ${realWs}`)

    // 5. session/set_mode valid + invalid
    const setModeRes = await client.request('session/set_mode', { sessionId: sid, modeId: 'full-access' })
    check(!isErrorResponse(setModeRes), 'session/set_mode full-access succeeds', JSON.stringify(setModeRes.msg))
    const modeUpd = await client.waitNotification(
      (n) => n.method === 'session/update' && n.params?.sessionId === sid &&
        n.params?.update?.sessionUpdate === 'current_mode_update' &&
        n.params?.update?.currentModeId === 'full-access',
      5000,
    )
    check(!!modeUpd, 'current_mode_update emitted for full-access')
    const badModeRes = await client.request('session/set_mode', { sessionId: sid, modeId: 'not-a-mode' })
    check(isErrorResponse(badModeRes), 'session/set_mode rejects invalid mode')
    check(
      badModeRes.msg?.error?.code === -32602 && badModeRes.msg?.error?.data?.code === 'invalid_mode',
      'invalid mode error is -32602 invalid_mode',
      JSON.stringify(badModeRes.msg?.error),
    )
    // switch back to auto (keeps approvals/sandbox defaults for the prompt below)
    const backMode = await client.request('session/set_mode', { sessionId: sid, modeId: 'auto' })
    check(!isErrorResponse(backMode), 'session/set_mode auto succeeds')
    await client.waitNotification(
      (n) => n.method === 'session/update' && n.params?.sessionId === sid &&
        n.params?.update?.sessionUpdate === 'current_mode_update' &&
        n.params?.update?.currentModeId === 'auto',
      5000,
    )

    // 6. session/set_title + list reflects it
    const titleRes = await client.request('session/set_title', { sessionId: sid, title: 'ACP E2E Title' })
    check(!isErrorResponse(titleRes), 'session/set_title succeeds', JSON.stringify(titleRes.msg))
    check(titleRes.msg?.result?.title === 'ACP E2E Title', 'session/set_title result echoes title', JSON.stringify(titleRes.msg?.result))
    const titleUpd = await client.waitNotification(
      (n) => n.method === 'session/update' && n.params?.sessionId === sid &&
        n.params?.update?.sessionUpdate === 'session_info_update' &&
        n.params?.update?.title === 'ACP E2E Title',
      5000,
    )
    check(!!titleUpd, 'session_info_update emitted after set_title')
    const listAfterTitle = await client.request('session/list', { cwd: workspace })
    const titled = ((listAfterTitle.msg.result || {}).sessions || []).find((s) => s.sessionId === sid)
    check(titled && titled.title === 'ACP E2E Title', 'session/list shows new title', JSON.stringify(titled))

    // 7. session/prompt — isolated HOME has no provider: must settle, never hang.
    const promptText = 'Reply with the single word: pong'
    let promptOutcome = null
    try {
      promptOutcome = await client.request(
        'session/prompt',
        { sessionId: sid, prompt: [{ type: 'text', text: promptText }] },
        30000,
      )
    } catch (err) {
      bad(`session/prompt did not settle: ${err.message}`)
    }
    if (promptOutcome) {
      if (isErrorResponse(promptOutcome)) {
        const e = promptOutcome.msg.error
        check(
          typeof e.code === 'number' && typeof e.message === 'string' && e.message.length > 0,
          'session/prompt settled with structured JSON-RPC error (no provider in temp HOME)',
          JSON.stringify(e),
        )
        log(`prompt error code=${e.code} data.code=${e.data?.code || ''} message=${e.message}`)
      } else {
        const sr = promptOutcome.msg?.result?.stopReason
        check(typeof sr === 'string' && sr.length > 0, 'session/prompt settled with stopReason', JSON.stringify(promptOutcome.msg))
        log('prompt succeeded (provider appears configured in env)')
      }
      // If a server request arrived during the prompt, it was auto-answered.
      check(client.serverRequests.length === 0, 'no unexpected client requests during auth-failing prompt', JSON.stringify(client.serverRequests))
    }

    // 8. session/load — replay must arrive before the load response.
    const loadBeforeSeq = client.seq
    const loadRes = await client.request('session/load', { cwd: workspace, sessionId: sid, mcpServers: [] })
    check(!isErrorResponse(loadRes), 'session/load succeeds', JSON.stringify(loadRes.msg))
    check(!!loadRes.msg?.result?.modes, 'session/load returns modes', JSON.stringify(loadRes.msg?.result))
    const replayUpdates = client.notifications
      .filter((n) => n.seq > loadBeforeSeq && n.seq < loadRes.seq)
      .filter((n) => n.method === 'session/update' && n.params?.sessionId === sid)
      .map((n) => n.params.update)
    check(
      replayUpdates.length >= 1,
      'session/load replays history updates before result',
      `replayed=${replayUpdates.length}`,
    )
    if (replayUpdates.length > 0) {
      const hasUserChunk = replayUpdates.some(
        (u) => u.sessionUpdate === 'user_message_chunk' && u.content?.type === 'text' && String(u.content?.text || '').includes('pong'),
      )
      check(hasUserChunk, 'session/load replay includes the user prompt chunk', JSON.stringify(replayUpdates.slice(0, 4)))
    }
    // available_commands_update follows the load result
    const loadCmds = await client.waitNotification(
      (n) => n.method === 'session/update' && n.params?.sessionId === sid &&
        n.params?.update?.sessionUpdate === 'available_commands_update',
      5000,
    )
    check(!!loadCmds, 'available_commands_update emitted after session/load')

    // 8b. session/resume (no history replay) + unknown resume error
    const resumeBeforeSeq = client.seq
    const resumeRes = await client.request('session/resume', { cwd: workspace, sessionId: sid, mcpServers: [] })
    check(!isErrorResponse(resumeRes), 'session/resume succeeds', JSON.stringify(resumeRes.msg))
    const replayDuringResume = client.notifications
      .filter((n) => n.seq > resumeBeforeSeq && n.seq < resumeRes.seq)
      .filter((n) => n.method === 'session/update' && n.params?.sessionId === sid)
      .filter((n) => n.params?.update?.sessionUpdate !== 'available_commands_update')
    check(replayDuringResume.length === 0, 'session/resume does not replay history', JSON.stringify(replayDuringResume))
    const resumeUnknown = await client.request('session/resume', {
      cwd: workspace,
      sessionId: 'ffffffffffffffffffffffffffffffff',
      mcpServers: [],
    })
    check(isErrorResponse(resumeUnknown), 'session/resume unknown session returns error')
    check(
      resumeUnknown.msg?.error?.code === -32002 && resumeUnknown.msg?.error?.data?.code === 'unknown_session',
      'unknown resume error is -32002 unknown_session',
      JSON.stringify(resumeUnknown.msg?.error),
    )

    // 9. clean shutdown on stdin EOF
    proc.stdin.end()
    const deadline = Date.now() + 12000
    while (!exited && Date.now() < deadline) await sleep(50)
    if (!exited) {
      bad('hai-acp did not exit after stdin EOF; killing')
      proc.kill('SIGKILL')
    } else {
      check(exited.code === 0, 'hai-acp exits 0 after stdin EOF', JSON.stringify(exited))
    }

    check(client.protocolErrors.length === 0, 'stdout is protocol-only (every line valid JSON-RPC)', client.protocolErrors.join('; '))
    check(client.pending.size === 0, 'no unresolved ACP requests at shutdown', JSON.stringify([...client.pending.keys()]))
  } catch (err) {
    bad(`unexpected error: ${err && err.stack ? err.stack : err}`)
    if (proc && proc.exitCode === null) proc.kill('SIGKILL')
  } finally {
    if (!keep) {
      try { fs.rmSync(tmpRoot, { recursive: true, force: true }) } catch { /* best-effort */ }
    } else {
      log(`kept temp dir: ${tmpRoot}`)
    }
  }

  if (failCount > 0) {
    console.error(`[e2e-acp] FAIL (${pass} passed, ${failCount} failed)`)
    process.exit(1)
  }
  console.log(`[e2e-acp] ${pass} checks passed`)
  console.log('ACP_E2E_PASS')
}

main().catch((err) => {
  console.error('[e2e-acp] fatal:', err && err.stack ? err.stack : err)
  process.exit(1)
})
