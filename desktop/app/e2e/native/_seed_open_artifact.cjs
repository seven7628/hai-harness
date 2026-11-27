// P0 native e2e 的 OA home fixture：records + root + history + thumbnail。
// 不启动真 OA；扫描/卡片/打开路径用它。
const fs = require('node:fs')
const path = require('node:path')

// 1×1 PNG；扩展名 .jpg 只是为了走 thumbnail 文件规则，Chromium 会按内容渲染。
const ONE_PX_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAusB9Y9Zl1sAAAAASUVORK5CYII=',
  'base64',
)

function seedOpenArtifact(home, opts = {}) {
  const id = opts.id || 'art_demodeck01'
  const title = opts.title || 'Demo deck'
  const type = opts.type || 'slides'
  const project = opts.project || path.join(home, 'demo-project')
  const root = opts.root || path.join(home, 'roots', 'demo')
  const next = opts.next || 8

  fs.mkdirSync(path.join(home, 'artifacts'), { recursive: true })
  fs.mkdirSync(path.join(home, 'thumbnails'), { recursive: true })
  fs.mkdirSync(path.join(root, 'project'), { recursive: true })
  fs.mkdirSync(path.join(root, 'history'), { recursive: true })
  fs.mkdirSync(project, { recursive: true })

  fs.writeFileSync(
    path.join(root, '.artifact.json'),
    JSON.stringify({ type, id, release: '0.17.0' }, null, 2),
  )
  fs.writeFileSync(
    path.join(root, 'project', 'deck.json'),
    JSON.stringify({ title, slides: [] }, null, 2),
  )
  fs.writeFileSync(
    path.join(root, 'history', 'index.json'),
    JSON.stringify({ format: 1, next, base: {}, versions: [], notices: [] }, null, 2),
  )

  const now = new Date().toISOString()
  const record = {
    id,
    root,
    type,
    title,
    project,
    createdAt: '2026-11-20T10:00:00.000Z',
    updatedAt: now,
    contentAt: now,
    owner: null,
  }
  fs.writeFileSync(path.join(home, 'artifacts', `${id}.json`), JSON.stringify(record, null, 2))
  fs.writeFileSync(path.join(home, 'thumbnails', `${id}.jpg`), ONE_PX_PNG)

  return { id, root, key: `open-artifact://artifact/${id}`, project }
}

module.exports = { seedOpenArtifact }
