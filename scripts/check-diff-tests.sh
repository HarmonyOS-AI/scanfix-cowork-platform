#!/usr/bin/env bash
# 增量测试门禁：改动业务代码必须同步带测试改动（2026-10-27 用户定）。
# 规则：① 改了非测试 .go 文件 → 必须有 *_test.go 改动；
#       ② 改了 web/js/app.js 或 web/css/ → 必须有 test/frontend_pure.test.js 或 test-report/e2e.py 改动；
#       ③ 纯文档/配置/脚本改动豁免；commit message 带 [no-test] 可紧急豁免（CI 打警告不挡）。
# 用法：scripts/check-diff-tests.sh [base_ref]（默认 origin/main 或 HEAD~1）；--worktree 查未提交的工作区（本地自查用）
set -euo pipefail
cd "$(dirname "$0")/.."

if [ "${1:-}" = "--worktree" ]; then
  # 工作区模式：未提交改动（含未跟踪）→ 跳过 commit message 豁免
  CHANGED=$( { git diff --name-only HEAD; git ls-files --others --exclude-standard; } | sort -u)
  LOG=""
else
  BASE="${1:-}"
  if [ -z "$BASE" ]; then
    if git rev-parse --verify origin/main >/dev/null 2>&1; then BASE=origin/main; else BASE=HEAD~1; fi
  fi
  # commit message 豁免（取 base..HEAD 全部提交信息）
  if git log --format=%s "$BASE"..HEAD 2>/dev/null | grep -q '\[no-test\]'; then
    echo "⚠ 提交信息含 [no-test]，增量测试门禁豁免（仅紧急情况使用）"
    exit 0
  fi
  CHANGED=$(git diff --name-only "$BASE"...HEAD 2>/dev/null || git diff --name-only "$BASE" HEAD)
fi
[ -z "$CHANGED" ] && { echo "无变更，跳过"; exit 0; }

has_go_code=0; has_go_test=0; has_web=0; has_web_test=0
while IFS= read -r f; do
  case "$f" in
    *.go)
      case "$f" in
        *_test.go) has_go_test=1 ;;
        *) has_go_code=1 ;;
      esac ;;
    web/js/*.js|web/css/*.css|web/index.html) has_web=1 ;;
    test/*.js|test-report/e2e.py) has_web_test=1 ;;
  esac
done <<< "$CHANGED"

fail=0
if [ "$has_go_code" = 1 ] && [ "$has_go_test" = 0 ]; then
  echo "✗ 改了 Go 业务代码但没有任何 *_test.go 改动"; fail=1
fi
if [ "$has_web" = 1 ] && [ "$has_web_test" = 0 ]; then
  echo "✗ 改了前端但没有 test/frontend_pure.test.js 或 test-report/e2e.py 改动"; fail=1
fi
if [ "$fail" = 1 ]; then
  echo "增量代码必须带测试（门禁：scripts/check-diff-tests.sh）；确属例外请在 commit message 加 [no-test]"
  exit 1
fi
echo "增量测试门禁通过"
