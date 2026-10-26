#!/usr/bin/env bash
# 分支（条件）覆盖率棘轮：gobco 逐包跑（gobco 不支持 ./... 展开），
# 聚合「条件的真假两侧都被执行过」的占比，不许低于基线（test/branch-coverage-baseline.txt，只升不降）。
# 比语句覆盖更严格：一个 if 只走过 true 分支也算没覆盖。
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
i=0
for pkg in $(go list ./... | sed 's|^scanfix|.|'); do
  # 无 Go 文件/无条件分支的包 gobco 报 nothing to instrument，正常跳过
  if go run github.com/rillig/gobco@latest -stats "$tmp/$i.json" "$pkg" >/dev/null 2>&1; then
    i=$((i+1))
  fi
done
python3 - "$tmp" <<'PYEOF'
import json, sys, glob, os
tot = cov = 0
per_pkg = {}
for f in glob.glob(os.path.join(sys.argv[1], '*.json')):
    for c in json.load(open(f)):
        tot += 1
        hit = c['TrueCount'] > 0 and c['FalseCount'] > 0
        cov += hit
        pkg = c['Start'].split('/')[1] if '/' in c['Start'] else c['Start']
        t, h = per_pkg.get(pkg, (0, 0))
        per_pkg[pkg] = (t + 1, h + hit)
if tot == 0:
    print('无任何条件点被统计（gobco 全部失败？）', file=sys.stderr)
    sys.exit(1)
base = float(open('test/branch-coverage-baseline.txt').read().strip())
pct = cov * 100.0 / tot
print(f'分支（条件双侧）覆盖率 {pct:.1f}%（基线 {base:.1f}%）')
for pkg, (t, h) in sorted(per_pkg.items(), key=lambda kv: kv[1][1] / kv[1][0]):
    print(f'  {pkg:30s} {h*100.0/t:5.1f}%  ({h}/{t})')
if pct < base:
    print('分支覆盖率回退，不通过', file=sys.stderr)
    sys.exit(1)
PYEOF
