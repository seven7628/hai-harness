// 音色预设下拉（设置弹窗 + 桌宠设置面板共用）单测。
import test from 'node:test'
import assert from 'node:assert/strict'
import {
  ASR_PROVIDERS,
  MLX_TTS_VOICES,
  TTS_PROVIDERS,
  defaultTtsVoice,
  isAliyunProvider,
  isMLXAudioProvider,
  mlxVoiceLabelKey,
  ttsVoiceLabel,
  ttsVoiceOptions,
} from './ttsVoices'

test('供应商列表包含 mlx_audio，且别名归一', () => {
  assert.ok(TTS_PROVIDERS.includes('mlx_audio'))
  assert.ok(ASR_PROVIDERS.includes('mlx_audio'))
  for (const alias of ['mlx', 'mlx-audio', 'mlx_audio', 'local_mlx', 'MLX_AUDIO']) {
    assert.equal(isMLXAudioProvider(alias), true, alias)
    assert.equal(isAliyunProvider(alias), false, alias)
  }
  assert.equal(isAliyunProvider('aliyun'), true)
  assert.equal(isMLXAudioProvider('aliyun_dashscope'), false)
  assert.equal(isMLXAudioProvider('fake'), false)
})

test('mlx_audio 音色下拉 = 9 个 Qwen3-TTS 预设（Vivian 首位）', () => {
  const opts = ttsVoiceOptions('mlx_audio')
  assert.equal(opts.length, MLX_TTS_VOICES.length)
  assert.equal(opts.length, 9)
  assert.equal(opts[0].id, 'Vivian')
  const ids = opts.map((o) => o.id)
  for (const id of ['Vivian', 'Serena', 'Uncle_Fu', 'Dylan', 'Eric', 'Ryan', 'Aiden', 'Ono_Anna', 'Sohee']) {
    assert.ok(ids.includes(id), id)
  }
})

test('aliyun_dashscope 音色下拉 = 6 个百炼预设', () => {
  const ids = ttsVoiceOptions('aliyun_dashscope').map((o) => o.id)
  assert.deepEqual(ids, ['Cherry', 'Ethan', 'Nofish', 'Chelsie', 'Serena', 'Dylan'])
})

test('当前音色不在预设里时保留为第一项（不丢已存值）', () => {
  const opts = ttsVoiceOptions('mlx_audio', 'Cherry')
  assert.equal(opts[0].id, 'Cherry')
  assert.equal(opts.length, MLX_TTS_VOICES.length + 1)
  // 已在预设里时不重复
  assert.equal(ttsVoiceOptions('mlx_audio', 'Serena').length, MLX_TTS_VOICES.length)
  // fake / 未知供应商没有预设 → 保持自由输入
  assert.deepEqual(ttsVoiceOptions('fake'), [])
  assert.deepEqual(ttsVoiceOptions('fake', 'whatever'), [])
})

test('默认音色：mlx_audio → Vivian；其它 → Cherry', () => {
  assert.equal(defaultTtsVoice('mlx_audio'), 'Vivian')
  assert.equal(defaultTtsVoice('MLX-AUDIO'), 'Vivian')
  assert.equal(defaultTtsVoice('aliyun_dashscope'), 'Cherry')
  assert.equal(defaultTtsVoice('fake'), 'Cherry')
  assert.equal(defaultTtsVoice(''), 'Cherry')
})

test('音色标签：mlx 预设走 i18n，未知/非 mlx 回落 id', () => {
  const fakeT = (key: string): string => (key === 'voice.mlx.Vivian' ? 'Vivian（中文 · 女声）' : key)
  assert.equal(ttsVoiceLabel('mlx_audio', 'Vivian', fakeT), 'Vivian（中文 · 女声）')
  // 无翻译时 t() 返回 key → 回落 id
  assert.equal(ttsVoiceLabel('mlx_audio', 'Serena', fakeT), 'Serena')
  // 不在预设里的已存值：无 i18n key
  assert.equal(mlxVoiceLabelKey('mlx_audio', 'Cherry'), null)
  assert.equal(ttsVoiceLabel('mlx_audio', 'Cherry', fakeT), 'Cherry')
  // 非 mlx 供应商一律显示 id
  assert.equal(mlxVoiceLabelKey('aliyun_dashscope', 'Serena'), null)
  assert.equal(ttsVoiceLabel('aliyun_dashscope', 'Serena', fakeT), 'Serena')
})
