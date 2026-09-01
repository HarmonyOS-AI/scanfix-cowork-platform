#!/usr/bin/env bash
# seed-demo.sh — 向本地库注入演示数据（scripts/seed-demo.sql，幂等可重复执行）。
# 用法：./scripts/seed-demo.sh [db路径]   默认 ./data/app.db
set -e
cd "$(dirname "$0")/.."
DB="${1:-./data/app.db}"
if [ ! -f "$DB" ]; then
  echo "数据库不存在：$DB（先启动一次服务建库）" >&2
  exit 1
fi
sqlite3 "$DB" < scripts/seed-demo.sql
echo "演示数据已注入 $DB"
echo "  库 2 / 批次 3 / 白盒问题 6 / Demo 2 / 黑盒 3 / 灰盒 2 / 修复组 2 / 测试集 2 / PR 1"
