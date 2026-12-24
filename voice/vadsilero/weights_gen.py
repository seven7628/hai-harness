#!/usr/bin/env python3
"""把 Silero VAD v5 (16 kHz) 的官方 fp32 ONNX 导出成 model/silero_vad.bin。

用法：
    python3 voice/vadsilero/weights_gen.py silero_vad_16k_op15.onnx voice/vadsilero/model/silero_vad.bin

为什么要重导：govad 自带的 silero_vad.bin 是从 Silero 的 **half（fp16）** 模型导出的，
概率系统性偏低、onset 比官方 ONNX 慢 0–200 ms（见 docs/vad-research-2026-12.md §4.1）。
本脚本只依赖标准库（自带一个最小 protobuf 读取器），直接从官方 fp32 ONNX 的
initializer 里按 govad 的读取顺序 dump 成一段连续 little-endian float32：

    stftW 258×1×256 | conv1 W 128×129×3, B 128 | conv2 W 64×128×3, B 64 |
    conv3 W 64×64×3, B 64 | conv4 W 128×64×3, B 128 |
    lstm WIH 512×128, WHH 512×128, BIH 512, BHH 512 | final W 128, B 1

合计 309,633 个 float = 1,238,532 字节。导出后 Go 侧的推理与 onnxruntime 的
最大概率偏差 ~1e-5（voice/vadsilero 的黄金用例锁住）。
"""

import struct
import sys

# 按 Go 侧 readF32 的顺序：ONNX initializer 名 → 期望的元素个数
ORDER = [
    ("model.stft.forward_basis_buffer", 258 * 1 * 256),
    ("model.encoder.0.reparam_conv.weight", 128 * 129 * 3),
    ("model.encoder.0.reparam_conv.bias", 128),
    ("model.encoder.1.reparam_conv.weight", 64 * 128 * 3),
    ("model.encoder.1.reparam_conv.bias", 64),
    ("model.encoder.2.reparam_conv.weight", 64 * 64 * 3),
    ("model.encoder.2.reparam_conv.bias", 64),
    ("model.encoder.3.reparam_conv.weight", 128 * 64 * 3),
    ("model.encoder.3.reparam_conv.bias", 128),
    ("model.decoder.rnn.weight_ih", 512 * 128),
    ("model.decoder.rnn.weight_hh", 512 * 128),
    ("model.decoder.rnn.bias_ih", 512),
    ("model.decoder.rnn.bias_hh", 512),
    ("model.decoder.decoder.2.weight", 128),
    ("model.decoder.decoder.2.bias", 1),
]


def _varint(b, i):
    r = 0
    s = 0
    while True:
        c = b[i]
        i += 1
        r |= (c & 0x7F) << s
        if not c & 0x80:
            return r, i
        s += 7


def _fields(b):
    i = 0
    n = len(b)
    while i < n:
        key, i = _varint(b, i)
        fno, wt = key >> 3, key & 7
        if wt == 0:
            v, i = _varint(b, i)
            yield fno, wt, v
        elif wt == 2:
            ln, i = _varint(b, i)
            yield fno, wt, b[i:i + ln]
            i += ln
        elif wt == 1:
            yield fno, wt, b[i:i + 8]
            i += 8
        elif wt == 5:
            yield fno, wt, b[i:i + 4]
            i += 4
        else:
            raise ValueError("unsupported wire type %d" % wt)


def _tensor(raw):
    """解析 TensorProto：返回 (name, data_type, raw_bytes)。"""
    name = None
    dt = None
    data = None
    for fno, wt, v in _fields(raw):
        if fno == 8:
            name = v.decode()
        elif fno == 2:
            dt = v
        elif fno == 9:
            data = v
    if name is None or data is None or dt != 1:  # 1 = FLOAT
        raise ValueError("tensor %s: expected raw float32 data" % name)
    return name, data


def main():
    if len(sys.argv) != 3:
        print(__doc__)
        return 1
    src, dst = sys.argv[1], sys.argv[2]
    blob = open(src, "rb").read()
    graph = None
    for fno, wt, v in _fields(blob):
        if fno == 7:  # ModelProto.graph
            graph = v
    inits = {}
    for fno, wt, v in _fields(graph):
        if fno == 5:  # GraphProto.initializer
            name, data = _tensor(v)
            inits[name] = data
    out = bytearray()
    for name, n in ORDER:
        data = inits[name]
        if len(data) != n * 4:
            raise ValueError("%s: got %d bytes, want %d" % (name, len(data), n * 4))
        out += data
    with open(dst, "wb") as f:
        f.write(out)
    print("wrote %s: %d floats (%d bytes)" % (dst, len(out) // 4, len(out)))
    return 0


if __name__ == "__main__":
    sys.exit(main())
