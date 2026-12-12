#!/usr/bin/env bash
# 工具并行的统一验收脚本（2026-12）。
#
# 为什么要有它：这套判据的失效方式是**静默**的 —— 单测全绿，但真实命令命中率可以掉到
# 0.4%（第一版就是这样：92% 的命令以 `cd … &&` 开头，判据全挡）。脚本把三层绑在一起：
#   ① 判据表 + 调度语义（纯单测/引擎级，快）
#   ② 真实命令命中率（200 条脱敏样本，防「收窄成等于没上线」）
#   ③ 真 bash 墙钟冒烟（默认跳过；HAI_PARALLEL_SMOKE=1 打开）
#
# 用法：
#   tools/verify-tool-parallelism.sh              # 1 + 2
#   HAI_PARALLEL_SMOKE=1 tools/verify-tool-parallelism.sh   # 再加真机冒烟
set -euo pipefail
cd "$(dirname "$0")/.."

echo "== ① 判据表 / 引擎调度 / 三类守卫 =="
go test ./tools/ ./tools/builtin/ ./tools/builtin/codemode/ ./agents/ \
  -run 'Parallel|Resource|Guard|Hint' -count=1

echo "== ② 真实命令命中率（阈值 35%）=="
go test ./tools/builtin/ -run 'TestParallelHitRateOnRealCommands' -count=1 -v

if [ "${HAI_PARALLEL_SMOKE:-}" = "1" ]; then
  echo "== ③ 真 bash 墙钟冒烟 =="
  HAI_PARALLEL_SMOKE=1 go test ./tools/builtin/ -run 'TestManualBashParallelSmoke' -count=1 -v
else
  echo "== ③ 跳过真 bash 冒烟（设 HAI_PARALLEL_SMOKE=1 打开）=="
fi

echo "全部通过。"
