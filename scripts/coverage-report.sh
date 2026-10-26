#!/usr/bin/env bash
# 本地覆盖率报告：语句覆盖 HTML（浏览器打开，逐行高亮）+ 终端按函数汇总。
# 用法：./scripts/coverage-report.sh [输出.html]（默认 /tmp/scanfix-coverage.html）
set -euo pipefail
cd "$(dirname "$0")/.."
OUT="${1:-/tmp/scanfix-coverage.html}"
COVER_OUT="${COVER_OUT:-/tmp/scanfix-cover.out}"
go test -coverprofile="$COVER_OUT" ./... > /dev/null
go tool cover -html="$COVER_OUT" -o "$OUT"
echo "HTML 报告: $OUT"
go tool cover -func="$COVER_OUT" | tail -1
