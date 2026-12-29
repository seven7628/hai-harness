// Automated tests for the @hai/cli wrapper — no network, stub binaries only.
// Run with: node --test packaging/npm/test/hai-test.mjs
import test from 'node:test'
import assert from 'node:assert/strict'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const WRAPPER = path.resolve(__dirname, '..', 'bin', 'hai.js')
const PKG = JSON.parse(fs.readFileSync(path.resolve(__dirname, '..', 'package.json'), 'utf8'))

const cleanEnv = { ...process.env }
for (const k of ['HAI_CLI_BIN_DIR', 'HAI_BRIDGE_BIN']) delete cleanEnv[k]

function tmpDir(prefix) {
  return fs.mkdtempSync(path.join(os.tmpdir(), prefix))
}

function writeStub(dir, name) {
  const file = path.join(dir, name)
  fs.writeFileSync(
    file,
    '#!/bin/sh\n' +
      'for a in "$@"; do printf \'ARG:%s\\n\' "$a"; done\n' +
      'printf \'BRIDGE:%s\\n\' "${HAI_BRIDGE_BIN:-}"\n' +
      'printf \'SELF:%s\\n\' "$0"\n' +
      'exit "${STUB_EXIT:-0}"\n',
    { mode: 0o755 },
  )
  fs.chmodSync(file, 0o755)
  return file
}

function makeBinDir(names) {
  const dir = tmpDir('hai-cli-bin-')
  for (const name of names) writeStub(dir, name)
  return dir
}

function runWrapper(args, env = {}) {
  return spawnSync(process.execPath, [WRAPPER, ...args], {
    env: { ...cleanEnv, ...env },
    encoding: 'utf8',
  })
}

test('--version prints wrapper version without binaries', () => {
  const r = runWrapper(['--version'])
  assert.equal(r.status, 0)
  assert.equal(r.stdout, `hai ${PKG.version}\n`)
})

test('no subcommand defaults to acp and sets HAI_BRIDGE_BIN', () => {
  const dir = makeBinDir(['hai-acp', 'hai-exec', 'hai-bridge'])
  const r = runWrapper(['--debug'], { HAI_CLI_BIN_DIR: dir })
  assert.equal(r.status, 0, r.stderr)
  assert.match(r.stdout, /ARG:--debug/)
  assert.match(r.stdout, new RegExp(`BRIDGE:${dir}/hai-bridge`))
  assert.match(r.stdout, new RegExp(`SELF:${dir}/hai-acp`))
})

test('acp subcommand passes arguments to hai-acp', () => {
  const dir = makeBinDir(['hai-acp', 'hai-exec', 'hai-bridge'])
  const r = runWrapper(['acp', '--bridge', '/tmp/custom-bridge'], { HAI_CLI_BIN_DIR: dir })
  assert.equal(r.status, 0, r.stderr)
  assert.match(r.stdout, /ARG:--bridge/)
  assert.match(r.stdout, /ARG:\/tmp\/custom-bridge/)
  assert.match(r.stdout, new RegExp(`SELF:${dir}/hai-acp`))
})

test('exec subcommand routes to hai-exec and does not treat prompt "--version" as wrapper version', () => {
  const dir = makeBinDir(['hai-acp', 'hai-exec', 'hai-bridge'])
  const r = runWrapper(['exec', '-p', '--version', '--output-format', 'json'], { HAI_CLI_BIN_DIR: dir })
  assert.equal(r.status, 0, r.stderr)
  assert.doesNotMatch(r.stdout, new RegExp(`^hai ${PKG.version.replace(/\./g, '\\.')}$`, 'm'))
  assert.match(r.stdout, /ARG:-p/)
  assert.match(r.stdout, /ARG:--version/)
  assert.match(r.stdout, /ARG:--output-format/)
  assert.match(r.stdout, /ARG:json/)
  assert.match(r.stdout, new RegExp(`SELF:${dir}/hai-exec`))
})

test('unknown subcommand fails with clear message', () => {
  const dir = makeBinDir(['hai-acp', 'hai-exec', 'hai-bridge'])
  const r = runWrapper(['frobnicate'], { HAI_CLI_BIN_DIR: dir })
  assert.equal(r.status, 1)
  assert.match(r.stderr, /unknown subcommand "frobnicate"/)
})

test('missing local binaries produce actionable errors', () => {
  const onlyBridge = makeBinDir(['hai-bridge'])
  const rAcp = runWrapper(['acp'], { HAI_CLI_BIN_DIR: onlyBridge })
  assert.equal(rAcp.status, 1)
  assert.match(rAcp.stderr, /missing hai-acp/)

  const rExec = runWrapper(['exec'], { HAI_CLI_BIN_DIR: onlyBridge })
  assert.equal(rExec.status, 1)
  assert.match(rExec.stderr, /missing hai-exec/)

  const onlyAcp = makeBinDir(['hai-acp'])
  const rNoBridge = runWrapper(['acp'], { HAI_CLI_BIN_DIR: onlyAcp })
  assert.equal(rNoBridge.status, 1)
  assert.match(rNoBridge.stderr, /missing hai-bridge/)
})

test('HAI_BRIDGE_BIN overrides the bridge passed to the child', () => {
  const dir = makeBinDir(['hai-acp'])
  const custom = path.join(tmpDir('hai-cli-bridge-'), 'my-bridge')
  fs.writeFileSync(custom, '#!/bin/sh\nexit 0\n', { mode: 0o755 })
  const r = runWrapper(['acp'], { HAI_CLI_BIN_DIR: dir, HAI_BRIDGE_BIN: custom })
  assert.equal(r.status, 0, r.stderr)
  assert.match(r.stdout, new RegExp(`BRIDGE:${custom}`))
})

test('HAI_CLI_BIN_DIR requires all needed binaries unless HAI_BRIDGE_BIN is set', () => {
  const dir = makeBinDir(['hai-acp'])
  const badBridge = path.join(tmpDir('hai-cli-badbridge-'), 'nope')
  const r = runWrapper(['acp'], { HAI_CLI_BIN_DIR: dir, HAI_BRIDGE_BIN: badBridge })
  assert.equal(r.status, 1)
  assert.match(r.stderr, /HAI_BRIDGE_BIN=.*is not a file/)
})

test('invoked as hai-exec symlink routes to exec subcommand', { skip: process.platform === 'win32' }, () => {
  const dir = makeBinDir(['hai-acp', 'hai-exec', 'hai-bridge'])
  const link = path.join(tmpDir('hai-cli-link-'), 'hai-exec')
  fs.symlinkSync(WRAPPER, link)
  const r = spawnSync(link, ['-p', 'hi'], {
    env: { ...cleanEnv, HAI_CLI_BIN_DIR: dir },
    encoding: 'utf8',
  })
  assert.equal(r.status, 0, r.stderr || String(r.error))
  assert.match(r.stdout, /ARG:-p/)
  assert.match(r.stdout, /ARG:hi/)
  assert.match(r.stdout, new RegExp(`SELF:${dir}/hai-exec`))
})

test('platform guard rejects non-macOS only on non-darwin', { skip: process.platform === 'darwin' }, () => {
  const dir = makeBinDir(['hai-acp', 'hai-bridge'])
  const r = runWrapper(['acp'], { HAI_CLI_BIN_DIR: dir })
  assert.equal(r.status, 1)
  assert.match(r.stderr, /only supports macOS/)
})
