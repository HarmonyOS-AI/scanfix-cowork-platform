#!/usr/bin/env bash
# 覆盖率棘轮：Go 全仓总语句覆盖率不许低于基线（test/coverage-baseline.txt）。
# 基线只升不降——覆盖率提升后手动更新基线文件一并提交；回退则 CI 红。
set -euo pipefail
cd "$(dirname "$0")/.."
COVER_OUT="${COVER_OUT:-/tmp/scanfix-cover.out}"
go test -race -coverprofile="$COVER_OUT" ./... > /dev/null
total=$(go tool cover -func="$COVER_OUT" | awk '/^total:/ {print $NF}' | tr -d '%')
base=$(cat test/coverage-baseline.txt | tr -d '[:space:]')
awk -v t="$total" -v b="$base" 'BEGIN{
  printf "总语句覆盖率 %.1f%%（基线 %.1f%%）\n", t, b;
  if (t+0 < b+0) { print "覆盖率回退，CI 不通过"; exit 1 }
}'
