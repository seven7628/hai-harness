// read-binary.test.ts — 办公文档字节通道（read-binary.ts）单测：node:test，纯 Node。
//
// 这条通路比 read-image 更值得钉：它把任意办公文件读进渲染进程，白名单一旦放宽
// （复制一份 MIME 表时顺手加了 .doc/.ppt）或大小上限忘了传，代价是内存与安全边界。
// 与 read-image 相同的路径口径（相对 .. 逃逸 / 敏感目录 / 工作区外绝对路径放行）
// 用同一组用例覆盖，证明两条通道没有各写一份漂移。
import { test, after } from 'node:test'
import assert from 'node:assert/strict'
import * as fs from 'node:fs'
import * as os from 'node:os'
import * as path from 'node:path'
import { MAX_BINARY_BYTES, binaryMimeFor, readBinaryAsDataUrl } from './read-binary.ts'

const root = fs.mkdtempSync(path.join(os.tmpdir(), 'read-binary-ws-'))
const outside = fs.mkdtempSync(path.join(os.tmpdir(), 'read-binary-out-'))
after(() => {
  fs.rmSync(root, { recursive: true, force: true })
  fs.rmSync(outside, { recursive: true, force: true })
})

function write(p: string, data: string | Buffer): string {
  fs.mkdirSync(path.dirname(p), { recursive: true })
  fs.writeFileSync(p, data)
  return p
}

// 不嗅探文件头：内容随便写，扩展名决定通道。
const DOCX = Buffer.from('PK\u0003\u0004docx')
const PPTX = Buffer.from('PK\u0003\u0004pptx')
const XLSX = Buffer.from('PK\u0003\u0004xlsx')
const docx = write(path.join(root, 'a.docx'), DOCX)
const pptx = write(path.join(root, 'a.pptx'), PPTX)
const xlsx = write(path.join(root, 'a.xlsx'), XLSX)
const legacyDoc = write(path.join(root, 'legacy.doc'), Buffer.from('OLE2'))
const txt = write(path.join(root, 'a.txt'), 'not office')
const big = write(path.join(root, 'big.xlsx'), Buffer.alloc(64, 7))
const outsidePptx = write(path.join(outside, 'out.pptx'), PPTX)
fs.mkdirSync(path.join(root, 'dir.xlsx'))

type ReadResult =
  | { ok: true; dataUrl: string; mime: string; bytes: number }
  | { ok: false; error: string }

function rejected(r: ReadResult, keyword: string, why: string): void {
  assert.equal(r.ok, false, `${why}：本应拒绝，却放行了`)
  assert.ok(!r.ok && r.error.includes(keyword), `${why}：error「${!r.ok ? r.error : ''}」不含「${keyword}」`)
}

test('① 空 path / 相对路径缺 workspace → 拒绝', () => {
  rejected(readBinaryAsDataUrl({ path: '', workspace: root }), 'path 为空', '空路径')
  rejected(readBinaryAsDataUrl({ path: 'a.docx' }), 'workspace 为空', '无 workspace')
  rejected(readBinaryAsDataUrl({ path: 'a.docx', workspace: 'ws' }), 'workspace 为空', 'workspace 非绝对路径')
})

test('② 相对路径 .. 逃逸 → 拒绝；工作区内相对路径放行', () => {
  rejected(readBinaryAsDataUrl({ path: '../x.docx', workspace: root }), '工作区外', '.. 逃逸')
  const r = readBinaryAsDataUrl({ path: 'a.docx', workspace: root })
  assert.equal(r.ok, true, r.ok ? '' : r.error)
})

test('③ 绝对路径在工作区外 → 放行（与 read-image 同一产品口径）', () => {
  const r = readBinaryAsDataUrl({ path: outsidePptx })
  assert.equal(r.ok, true, r.ok ? '' : r.error)
  assert.ok(r.ok && r.dataUrl.startsWith('data:application/vnd.openxmlformats-officedocument.presentationml.presentation;base64,'))
})

test('④ 扩展名白名单：docx/pptx/xlsx（含宏与 xls）放行；.doc/.ppt/.txt 拒绝', () => {
  for (const [p, mime] of [
    [docx, 'application/vnd.openxmlformats-officedocument.wordprocessingml.document'],
    [pptx, 'application/vnd.openxmlformats-officedocument.presentationml.presentation'],
    [xlsx, 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet'],
  ] as const) {
    const r = readBinaryAsDataUrl({ path: p })
    assert.equal(r.ok, true, r.ok ? '' : r.error)
    assert.equal(r.ok && r.mime, mime)
  }
  for (const p of ['a.docm', 'a.pptm', 'a.xlsm', 'a.xls']) {
    assert.ok(binaryMimeFor(p), `${p} 必须被白名单接受`)
  }
  rejected(readBinaryAsDataUrl({ path: legacyDoc }), '不是可读取的办公文件', '旧版 .doc（OLE2）不交给纯前端方案')
  rejected(readBinaryAsDataUrl({ path: txt }), '不是可读取的办公文件', '普通文本')
  assert.equal(binaryMimeFor('a.doc'), null)
  assert.equal(binaryMimeFor('a.ppt'), null)
})

test('⑤ 目录 / 不存在 / 敏感目录 → 拒绝，且顺序与 read-image 一致', () => {
  rejected(readBinaryAsDataUrl({ path: path.join(root, 'dir.xlsx') }), '路径是目录', '目录名带 .xlsx')
  rejected(readBinaryAsDataUrl({ path: path.join(root, 'nope.xlsx') }), '文件不存在', '不存在的文件')
  rejected(readBinaryAsDataUrl({ path: path.join(os.homedir(), '.ssh', 'a.docx') }), '受保护', '敏感目录先于存在性判定')
})

test('⑥ 超过 maxBytes → 拒绝（默认 32MiB；调用方可收紧）', () => {
  rejected(readBinaryAsDataUrl({ path: big }, { maxBytes: 32 }), '办公文件过大', '自定义上限')
  assert.ok(MAX_BINARY_BYTES >= 8 * 1024 * 1024, '上限不能小于图片通道（带图 PPT 会超 8MiB）')
})

test('⑦ 正常文件 → data URL / mime / 字节数', () => {
  const r = readBinaryAsDataUrl({ path: docx })
  assert.equal(r.ok, true, r.ok ? '' : r.error)
  assert.ok(r.ok && r.dataUrl.startsWith('data:application/vnd.openxmlformats-officedocument.wordprocessingml.document;base64,'))
  assert.equal(r.ok && r.bytes, DOCX.length)
})
