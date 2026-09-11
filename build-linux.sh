#!/usr/bin/env bash
# =============================================================================
# build-linux.sh —— macOS / Linux 版部署脚本（PowerShell 版 build-linux.ps1 的移植）
#
# 交叉编译 Linux 单文件产物（纯 Go + 内嵌前端，CGO_ENABLED=0 静态链接），
# 并可选地自动推送到云端 /opt/scanfix 并重启服务。
#
# 用法：
#   ./build-linux.sh                      # 仅本地编译，输出 scanfix-linux-x86_64
#   ./build-linux.sh --push               # 编译 + 推送二进制（覆盖 /opt/scanfix/scanfix）
#   ./build-linux.sh --push --restart     # 编译 + 推送 + 重启 systemd 服务 scanfix
#   ./build-linux.sh --arch arm64         # 改架构
#
#   # ★★★ 改数据库结构 / 批量数据变更：写迁移，不要拉推整库 ★★★
#   服务启动时会自动跑「版本化迁移」（internal/db/migrations.go），对生产活数据就地应用并登记，
#   迁移前还会自动快照。因此新需求要改 schema/回填数据时的正确姿势是：
#     1) 改 internal/db/schema.sql，让全新库直接建成最新结构；
#     2) 在 migrations.go 的 migrations 末尾追加一条幂等迁移（ALTER + 任意 DML）；
#     3) ./build-linux.sh --push --restart —— 远端重启自动应用，生产数据零覆盖。
#   部署二进制(--push)前会自动跑「迁移门禁」：只查远端 schema_migrations 台账（不拉整库），
#   预告本次重启将应用哪几条迁移并要求输入 yes 确认；自动化场景可加 --skip-migration-gate 跳过。
#   下面的 --push-db/--pull-db 仅用于「首次播种 / 灾难恢复 / 本地调试取数」，日常迭代请勿用它改结构，
#   否则会用本地旧副本覆盖生产库、丢失生产端增量。
#
#   # —— 配置 / 数据库专项推送（不编译、不动二进制）——
#   ./build-linux.sh --push-config            # 推送本地 config.json 覆盖远端
#   ./build-linux.sh --push-db                # 【仅播种/灾备】推送本地 app.db 覆盖远端（会丢生产增量！）
#   ./build-linux.sh --push-config --push-db  # 两者一起推
#
#   # —— 远端运维 / 反向拉取 ——
#   ./build-linux.sh --stop-remote            # 仅停止远端 systemd 服务
#   ./build-linux.sh --pull-db                # 【仅取数调试/存档】拉取远端库覆盖本地 data/app.db
#   ./build-linux.sh --status                 # 只查看远端服务状态（只读，最安全）
#
#   # —— TLS 自签名证书（HTTPS）——
#   ./build-linux.sh --push-config --regen-cert --restart
#       推送新 config.json（含 tls_hosts）后删除远端旧证书 ./certs/*，重启时按新
#       tls_hosts 重新签发。换机器 / 换访问 IP 时必须这样做：证书「已存在则复用」，
#       不删旧的，SAN 里不含新 IP，浏览器会报 ERR_CERT_COMMON_NAME_INVALID。
#
# 与 PowerShell 版的差异（针对本项目的实际远端环境）：
#   · 私钥权限用 chmod 600（PowerShell 版用 icacls）。
#   · 远端服务以 admin 用户运行，scp 上传的属主是 root，推送后统一 chown 对齐，
#     否则 WAL 模式会报 "readonly database"。
#   · 远端 sqlite3 为 3.26.0，不支持 VACUUM INTO（需 3.27+），故 --pull-db 统一走
#     「停服 -> 连同 -wal/-shm 拉回 -> 本地折叠」路线，不依赖远端 sqlite3 版本。
# =============================================================================

set -euo pipefail

# ---------------------------------------------------------------------------
# 参数解析
# ---------------------------------------------------------------------------
ARCH="amd64"
DO_PUSH=0
DO_RESTART=0
DO_PUSH_CONFIG=0
DO_PUSH_DB=0
DO_PULL_DB=0
DO_STOP_REMOTE=0
DO_REGEN_CERT=0
DO_STATUS=0
SKIP_GATE=0

# 服务器连接信息（可按需覆盖，也可用下方同名环境变量）
# 2026-09-03 起生产已迁移新服务器 203.0.113.10，老机 203.0.113.11 停用（见 .codebuddy/scanfix/sshconfig/SSH连接排查与部署.md）
SERVER="${SERVER:-203.0.113.10}"
USER="${DEPLOY_USER:-root}"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
KEY="${DEPLOY_KEY:-$SCRIPT_DIR/.codebuddy/scanfix/sshconfig/deploy-key.pem}"
REMOTE_DIR="${REMOTE_DIR:-/opt/scanfix}"
REMOTE_BIN="${REMOTE_BIN:-scanfix}"
SERVICE="${SERVICE:-scanfix}"

# 本地源 / 远端目标
LOCAL_CONFIG="${LOCAL_CONFIG:-$SCRIPT_DIR/.codebuddy/scanfix/config.json}"
REMOTE_CONFIG="$REMOTE_DIR/config.json"
LOCAL_DB="${LOCAL_DB:-$SCRIPT_DIR/data/app.db}"
REMOTE_DB="$REMOTE_DIR/data/app.db"
REMOTE_CERT_DIR="$REMOTE_DIR/certs"

usage() {
    sed -n '3,47p' "${BASH_SOURCE[0]}" | sed 's/^# \{0,1\}//'
    exit 0
}

while [[ $# -gt 0 ]]; do
    case "$1" in
        --arch)               ARCH="$2"; shift 2 ;;
        --push)               DO_PUSH=1; shift ;;
        --restart)            DO_RESTART=1; shift ;;
        --push-config)        DO_PUSH_CONFIG=1; shift ;;
        --push-db)            DO_PUSH_DB=1; shift ;;
        --pull-db)            DO_PULL_DB=1; shift ;;
        --stop-remote)        DO_STOP_REMOTE=1; shift ;;
        --regen-cert)         DO_REGEN_CERT=1; shift ;;
        --status)             DO_STATUS=1; shift ;;
        --skip-migration-gate) SKIP_GATE=1; shift ;;
        -h|--help)            usage ;;
        *) echo "未知参数: $1（用 --help 查看用法）" >&2; exit 1 ;;
    esac
done

# ---------------------------------------------------------------------------
# 输出辅助
# ---------------------------------------------------------------------------
if [[ -t 1 ]]; then
    C_CYAN=$'\033[36m'; C_GREEN=$'\033[32m'; C_YELLOW=$'\033[33m'
    C_RED=$'\033[31m';   C_OFF=$'\033[0m'
else
    C_CYAN=""; C_GREEN=""; C_YELLOW=""; C_RED=""; C_OFF=""
fi
info()  { echo "${C_CYAN}==> $*${C_OFF}"; }
ok()    { echo "${C_GREEN}==> $*${C_OFF}"; }
warn()  { echo "${C_YELLOW}!! $*${C_OFF}"; }
err()   { echo "${C_RED}!! $*${C_OFF}" >&2; }
die()   { err "$*"; exit 1; }

confirm() {
    # $1 = 提示语；返回 0 表示确认
    local ans
    printf '%s' "$1"
    read -r ans
    [[ "$ans" == "yes" ]]
}

humansize() {
    # $1 = 文件路径，输出 "x.xx MB"
    local bytes
    bytes=$(wc -c < "$1" | tr -d ' ')
    awk -v b="$bytes" 'BEGIN { printf "%.2f MB", b / 1048576 }'
}

# ---------------------------------------------------------------------------
# 远端操作开关汇总
# ---------------------------------------------------------------------------
REMOTE_ONLY=$(( DO_PUSH_CONFIG | DO_PUSH_DB | DO_PULL_DB | DO_STOP_REMOTE | DO_REGEN_CERT | DO_STATUS ))
# --restart 在纯代码场景下隐含 --push（与 PowerShell 版一致）
if [[ $DO_RESTART -eq 1 && $REMOTE_ONLY -eq 0 ]]; then DO_PUSH=1; fi
# 需要编译二进制：显式 --push，或没指定任何远端专项操作（默认纯编译）
if [[ $DO_PUSH -eq 1 || $REMOTE_ONLY -eq 0 ]]; then NEED_BINARY=1; else NEED_BINARY=0; fi
ANY_REMOTE=$(( DO_PUSH | DO_PUSH_CONFIG | DO_PUSH_DB | DO_PULL_DB | DO_STOP_REMOTE | DO_REGEN_CERT | DO_RESTART | DO_STATUS ))

# ---------------------------------------------------------------------------
# 1) 编译
# ---------------------------------------------------------------------------
SUFFIX="x86_64"; [[ "$ARCH" == "arm64" ]] && SUFFIX="arm64"
OUTPUT="scanfix-linux-$SUFFIX"

if [[ $NEED_BINARY -eq 1 ]]; then
    info "编译 linux/$ARCH -> $OUTPUT"
    CGO_ENABLED=0 GOOS=linux GOARCH="$ARCH" \
        go build -trimpath -ldflags '-s -w' -o "$OUTPUT" ./cmd/server \
        || die "go build 失败"
    ok "编译成功: $OUTPUT ($(humansize "$OUTPUT"))"
fi

[[ $ANY_REMOTE -eq 0 ]] && exit 0

# ---------------------------------------------------------------------------
# 2) 远端连接准备（SSH 工具 + 私钥权限）
# ---------------------------------------------------------------------------
for cmd in ssh scp; do
    command -v "$cmd" >/dev/null 2>&1 || die "找不到 $cmd"
done
[[ -f "$KEY" ]] || die "SSH 私钥不存在: $KEY"

# OpenSSH 要求私钥仅当前用户可读，否则拒绝使用（对应 PowerShell 版的 icacls）
info "校正私钥权限: $KEY"
chmod 600 "$KEY"

REMOTE="$USER@$SERVER"
SSH_OPTS=(-i "$KEY" -o StrictHostKeyChecking=accept-new -o ConnectTimeout=15)
# ssh -n：阻断 stdin 继承。否则前面的 ssh/scp 会偷吃管道输入（如 printf 'yes\n' | script），
# 导致后面 confirm 的 read 读到空值而误判为取消。
SSH_CMD=(ssh -n "${SSH_OPTS[@]}" "$REMOTE")
SCP_CMD=(scp "${SSH_OPTS[@]}")

# 远端服务以 admin 运行，scp 上来的文件属主是 root，需校正，否则 WAL 报 readonly database
fix_owner() {
    # $1 = 远端文件路径；参考同目录属主
    local p="$1" parent
    parent=$(dirname "$p")
    "${SSH_CMD[@]}" "chown --reference='$parent' '$p' 2>/dev/null || chown admin:admin '$p'" >/dev/null 2>&1 || true
}

# ---------------------------------------------------------------------------
# 只读查看远端服务状态
# ---------------------------------------------------------------------------
if [[ $DO_STATUS -eq 1 ]]; then
    info "查看远端服务状态 $SERVICE @ $REMOTE"
    "${SSH_CMD[@]}" "systemctl --no-pager -l status '$SERVICE' | head -n 12; echo '--- 部署目录 ---'; ls -la '$REMOTE_DIR/'"
    exit 0
fi

# ---------------------------------------------------------------------------
# 工具函数：推送单个文件到远端（备份远端现有版本 + 二次确认 + 原子替换）
# ---------------------------------------------------------------------------
sync_file_to_remote() {
    local label="$1" local_path="$2" remote_path="$3" backup_prefix="$4"
    [[ -f "$local_path" ]] || die "[$label] 本地文件不存在: $local_path"

    local ext="${remote_path##*.}"; [[ "$ext" == "$remote_path" ]] && ext=""
    [[ -n "$ext" ]] && ext=".$ext"
    local ts backup_dir backup_path remote_parent
    ts=$(date +%Y%m%d-%H%M%S)
    backup_dir="$SCRIPT_DIR/backups/remote-pull"
    backup_path="$backup_dir/$backup_prefix-$ts$ext"
    remote_parent=$(dirname "$remote_path")

    echo
    info "[$label] 准备推送"
    echo "    本地源 : $local_path"
    echo "    远端目标: $REMOTE:$remote_path"

    mkdir -p "$backup_dir"
    if "${SSH_CMD[@]}" "test -f '$remote_path'" >/dev/null 2>&1; then
        info "[$label] 备份远端现有文件 -> $backup_path"
        "${SCP_CMD[@]}" "$REMOTE:$remote_path" "$backup_path" || die "[$label] 远端备份拉取失败"
        ok "[$label] 已备份: $backup_path ($(humansize "$backup_path"))"
    else
        warn "[$label] 远端尚无该文件，跳过备份（将首次创建）"
    fi

    echo
    warn "即将用本地文件覆盖远端：$REMOTE:$remote_path"
    if ! confirm "请输入 yes 确认推送 [$label]（其它任意输入取消）: "; then
        warn "[$label] 已取消，未做任何改动"
        return 0
    fi

    local tmp="$remote_path.new"
    "${SSH_CMD[@]}" "mkdir -p '$remote_parent'" || die "[$label] 远端建目录失败"
    "${SCP_CMD[@]}" "$local_path" "$REMOTE:$tmp" || die "[$label] 上传失败"
    "${SSH_CMD[@]}" "mv -f '$tmp' '$remote_path'" || die "[$label] 远端替换失败"
    fix_owner "$remote_path"
    ok "[$label] 已推送到 $REMOTE:$remote_path"
}

# ---------------------------------------------------------------------------
# 工具函数：推送本地数据库到远端（整库覆盖，仅播种/灾备）
# ---------------------------------------------------------------------------
sync_db_to_remote() {
    local local_path="$1" remote_path="$2"
    [[ -f "$local_path" ]] || die "[db] 本地数据库不存在: $local_path"
    command -v sqlite3 >/dev/null 2>&1 || die "[db] 找不到本地 sqlite3（推送需要它折叠 WAL）"

    local ts backup_dir snapshot remote_backup remote_parent
    ts=$(date +%Y%m%d-%H%M%S)
    backup_dir="$SCRIPT_DIR/backups/remote-pull"
    snapshot="$backup_dir/app-local-$ts.db"
    remote_backup="$backup_dir/app-remote-$ts.db"
    remote_parent=$(dirname "$remote_path")
    mkdir -p "$backup_dir"

    # 1) 本地 VACUUM INTO 折叠 WAL 导出干净快照（不动原库）
    echo
    info "[db] 本地导出干净快照（VACUUM INTO，折叠 WAL，不动原库）"
    rm -f "$snapshot"
    sqlite3 "$local_path" "VACUUM INTO '$snapshot';" || die "[db] 本地 VACUUM INTO 失败（需 sqlite3 >= 3.27）"
    local local_issues
    local_issues=$(sqlite3 "$snapshot" "SELECT count(*) FROM issues WHERE deleted_at IS NULL;" 2>/dev/null | tr -d ' ' || echo '?')
    ok "[db] 快照就绪: $snapshot ($(humansize "$snapshot")，活跃问题数=$local_issues)"

    echo
    info "[db] 准备推送"
    echo "    本地源 : $snapshot  (由 $local_path 折叠 WAL 导出)"
    echo "    远端目标: $REMOTE:$remote_path"
    echo "    流程   : 停服务 -> 备份远端库 -> 清残留 wal/shm -> 覆盖 -> 启服务"

    echo
    err "推送数据库会【停止远端服务】并用本地快照【整库覆盖】远端库，期间服务不可用。"
    err "这会丢失远端在你上次拉库之后产生的所有增量！仅用于首次播种/灾难恢复。"
    err "若只是改表结构/回填数据，请改用「代码迁移 + --push --restart」，不要走这里。"
    if ! confirm "请输入 yes 确认推送 [db]（其它任意输入取消）: "; then
        warn "[db] 已取消，未做任何改动"
        return 0
    fi

    # 2) 停远端服务（干净关闭会 checkpoint）
    info "[db] 停止远端服务 $SERVICE"
    "${SSH_CMD[@]}" "systemctl stop '$SERVICE' 2>/dev/null || true"

    # 停服后任一步失败都要尽力把服务拉起来，避免远端长时间停机
    restart_remote_service() {
        warn "[db] 流程中断，尝试重启远端服务 $SERVICE"
        "${SSH_CMD[@]}" "systemctl start '$SERVICE' 2>/dev/null || true" >/dev/null 2>&1 || true
    }

    # 3) 备份远端现有库（连同 -wal/-shm 兜底）
    if "${SSH_CMD[@]}" "test -f '$remote_path'" >/dev/null 2>&1; then
        info "[db] 备份远端现有库 -> $remote_backup"
        "${SCP_CMD[@]}" "$REMOTE:$remote_path" "$remote_backup" || { restart_remote_service; die "[db] 远端备份拉取失败（已尝试重启服务）"; }
        for side in -wal -shm; do
            if "${SSH_CMD[@]}" "test -f '$remote_path$side'" >/dev/null 2>&1; then
                warn "[db] 远端存在 $side，一并备份（防漏 WAL 增量）"
                "${SCP_CMD[@]}" "$REMOTE:$remote_path$side" "$remote_backup$side" || true
            fi
        done
        local remote_issues
        remote_issues=$(sqlite3 "$remote_backup" "PRAGMA wal_checkpoint(TRUNCATE); SELECT count(*) FROM issues WHERE deleted_at IS NULL;" 2>/dev/null | tail -n1 | tr -d ' ' || echo '?')
        ok "[db] 已备份远端库: $remote_backup ($(humansize "$remote_backup")，活跃问题数=$remote_issues)"
        echo "    覆盖前: 远端=$remote_issues  ->  覆盖后: 本地=$local_issues"
    else
        warn "[db] 远端尚无该库，跳过备份（将首次创建）"
    fi

    # 4) 清远端残留 wal/shm
    "${SSH_CMD[@]}" "rm -f '$remote_path-wal' '$remote_path-shm'" || { restart_remote_service; die "[db] 清远端残留 wal/shm 失败（已尝试重启服务）"; }

    # 5) 推送快照：.new -> 原子 mv
    local tmp="$remote_path.new"
    "${SSH_CMD[@]}" "mkdir -p '$remote_parent'" || { restart_remote_service; die "[db] 远端建目录失败（已尝试重启服务）"; }
    info "[db] 上传快照 -> $REMOTE:$tmp"
    "${SCP_CMD[@]}" "$snapshot" "$REMOTE:$tmp" || { restart_remote_service; die "[db] 上传失败（已尝试重启服务）"; }
    "${SSH_CMD[@]}" "mv -f '$tmp' '$remote_path'" || { restart_remote_service; die "[db] 远端替换失败（已尝试重启服务）"; }
    # 属主对齐服务用户 + 权限 664，否则 WAL 模式报 readonly database
    "${SSH_CMD[@]}" "chmod 664 '$remote_path'" || { restart_remote_service; die "[db] 远端权限校正失败（已尝试重启服务）"; }
    fix_owner "$remote_path"

    # 6) 启动远端服务
    info "[db] 启动远端服务 $SERVICE"
    "${SSH_CMD[@]}" "if systemctl list-unit-files 2>/dev/null | grep -q '^$SERVICE'; then systemctl start '$SERVICE' && systemctl --no-pager -l status '$SERVICE' | head -n 5; else echo '服务 $SERVICE 未安装，跳过启动'; fi" \
        || die "[db] 启动服务失败"
    ok "[db] 完成：远端库已更新（活跃问题数=$local_issues）"
}

# ---------------------------------------------------------------------------
# 工具函数：从远端拉库覆盖本地
#   注意：远端 sqlite3 为 3.26.0，不支持 VACUUM INTO，故统一走
#   「停服 -> 连同 -wal/-shm 拉回 -> 本地折叠」路线，不依赖远端版本。
# ---------------------------------------------------------------------------
pull_db_from_remote() {
    local remote_path="$1" local_path="$2" start_after="$3"
    command -v sqlite3 >/dev/null 2>&1 || die "[pull-db] 找不到本地 sqlite3（拉取需要它折叠 WAL）"

    local ts backup_dir clean_local local_parent tail_msg
    ts=$(date +%Y%m%d-%H%M%S)
    backup_dir="$SCRIPT_DIR/backups/remote-pull"
    clean_local="$backup_dir/app-remote-pull-$ts.db"
    local_parent=$(dirname "$local_path")
    [[ "$start_after" == "1" ]] && tail_msg=" -> 启远端服务" || tail_msg=" -> 远端保持停止"
    mkdir -p "$backup_dir"

    # 覆盖前统计本地活跃问题数，便于事后核对
    local before_local='?'
    [[ -f "$local_path" ]] && before_local=$(sqlite3 "$local_path" "SELECT count(*) FROM issues WHERE deleted_at IS NULL;" 2>/dev/null | tr -d ' ' || echo '?')

    echo
    info "[pull-db] 准备从远端拉取数据库覆盖本地"
    echo "    远端源 : $REMOTE:$remote_path"
    echo "    本地目标: $local_path"
    echo "    流程   : 停远端服务 -> 连同 wal/shm 拉回 -> 本地折叠 -> 备份本地 -> 覆盖本地 -> 清本地 wal/shm$tail_msg"

    echo
    warn "拉取数据库会【停止远端服务】并用远端库覆盖【本地】库；本地现有数据会先备份再替换。"
    if ! confirm "请输入 yes 确认拉取 [pull-db]（其它任意输入取消）: "; then
        warn "[pull-db] 已取消，未做任何改动"
        return 0
    fi

    # 1) 停远端服务
    info "[pull-db] 停止远端服务 $SERVICE"
    "${SSH_CMD[@]}" "systemctl stop '$SERVICE' 2>/dev/null || true"

    restore_remote_service() {
        [[ "$start_after" == "1" ]] && "${SSH_CMD[@]}" "systemctl start '$SERVICE' 2>/dev/null || true"
        return 0
    }

    # 2) 确认远端库存在
    if ! "${SSH_CMD[@]}" "test -f '$remote_path'" >/dev/null 2>&1; then
        restore_remote_service
        die "[pull-db] 远端数据库不存在: $remote_path（已尝试恢复服务）"
    fi

    # 3) 连同 -wal/-shm 拉回，本地折叠
    info "[pull-db] 停服后连同 wal/shm 一起拉回，本地折叠"
    rm -f "$clean_local"
    "${SCP_CMD[@]}" "$REMOTE:$remote_path" "$clean_local" || { restore_remote_service; die "[pull-db] 主库拉取失败"; }
    for side in -wal -shm; do
        if "${SSH_CMD[@]}" "test -f '$remote_path$side'" >/dev/null 2>&1; then
            warn "[pull-db] 远端存在 $side，一并拉回（防漏 WAL 增量）"
            "${SCP_CMD[@]}" "$REMOTE:$remote_path$side" "$clean_local$side" || true
        fi
    done
    info "[pull-db] 本地折叠 WAL (wal_checkpoint TRUNCATE)"
    sqlite3 "$clean_local" "PRAGMA wal_checkpoint(TRUNCATE);" >/dev/null 2>&1 || { restore_remote_service; die "[pull-db] 本地折叠 WAL 失败"; }
    rm -f "$clean_local-wal" "$clean_local-shm"

    # 4) 远端库未被改动，可尽早恢复服务，减少停机
    if [[ "$start_after" == "1" ]]; then
        info "[pull-db] 启动远端服务 $SERVICE"
        "${SSH_CMD[@]}" "if systemctl list-unit-files 2>/dev/null | grep -q '^$SERVICE'; then systemctl start '$SERVICE' && systemctl --no-pager -l status '$SERVICE' | head -n 5; else echo '服务 $SERVICE 未安装，跳过启动'; fi"
    else
        warn "[pull-db] 按要求远端服务保持停止（未启动）"
    fi

    # 5) 校验拉回的快照可读（损坏则不覆盖本地）
    local pulled_issues
    pulled_issues=$(sqlite3 "$clean_local" "SELECT count(*) FROM issues WHERE deleted_at IS NULL;" 2>/dev/null | tr -d ' ' || true)
    [[ -n "$pulled_issues" ]] || die "[pull-db] 拉回的快照无法读取，疑似损坏，未覆盖本地（备份在 $clean_local）"
    ok "[pull-db] 快照就绪: $clean_local ($(humansize "$clean_local")，活跃问题数=$pulled_issues)"

    # 6) 备份本地现有库，再用快照覆盖
    if [[ -f "$local_path" ]]; then
        local local_backup="$backup_dir/app-local-before-pull-$ts.db"
        cp -f "$local_path" "$local_backup"
        for side in -wal -shm; do
            [[ -f "$local_path$side" ]] && cp -f "$local_path$side" "$local_backup$side"
        done
        ok "[pull-db] 已备份本地原库 -> $local_backup（活跃问题数=$before_local）"
    else
        warn "[pull-db] 本地尚无库，跳过备份（将首次创建）"
    fi

    mkdir -p "$local_parent"
    cp -f "$clean_local" "$local_path"
    rm -f "$local_path-wal" "$local_path-shm"

    ok "[pull-db] 完成：本地库已被远端覆盖"
    echo "    覆盖前: 本地=$before_local  ->  覆盖后: 本地=$pulled_issues（来自远端）"
}

# ---------------------------------------------------------------------------
# 工具函数：数据库迁移门禁（部署新二进制前的预检）
#   只查远端极小的 schema_migrations 台账（不拉整库），与本地 migrations.go 做差集。
# ---------------------------------------------------------------------------
assert_migration_gate() {
    local remote_db_path="$1"
    local mig_file="$SCRIPT_DIR/internal/db/migrations.go"
    [[ -f "$mig_file" ]] || { warn "[迁移门禁] 找不到 $mig_file，跳过预检"; return 0; }

    local local_ids
    local_ids=$(grep -o 'ID:[[:space:]]*"[^"]*"' "$mig_file" | sed 's/ID:[[:space:]]*"//;s/"//')
    [[ -n "$local_ids" ]] || { warn "[迁移门禁] 未从 migrations.go 解析到迁移 ID，跳过预检"; return 0; }

    local probe out
    probe="if ! command -v sqlite3 >/dev/null 2>&1; then echo __NO_SQLITE3__; "
    probe+="elif [ ! -f '$remote_db_path' ]; then echo __NO_DB__; "
    probe+="else sqlite3 '$remote_db_path' 'SELECT id FROM schema_migrations;' 2>/dev/null || echo __NO_TABLE__; fi"
    out=$("${SSH_CMD[@]}" "$probe" 2>/dev/null | tr -d '\r' | grep -v '^$' || true)

    echo
    info "[迁移门禁] 本地迁移共 $(echo "$local_ids" | wc -l | tr -d ' ') 条: $(echo "$local_ids" | tr '\n' ' ')"
    info "[迁移门禁] 远端已应用: $(echo "$out" | tr '\n' ' ')"

    local applied=""
    case "$out" in
        *__NO_SQLITE3__*)
            warn "[迁移门禁] 远端无 sqlite3，无法读取已应用台账。新二进制重启时仍会按台账幂等应用；"
            warn "   此处无法预告将应用哪些，但迁移前会自动快照可回滚。"
            ;;
        *__NO_DB__*)
            warn "[迁移门禁] 远端尚无数据库，将首次创建并应用【全部】迁移。"
            applied=""
            ;;
        *__NO_TABLE__*)
            warn "[迁移门禁] 远端库尚无迁移台账（旧版二进制），本次将建台账并按需应用。"
            applied=""
            ;;
        *)
            applied="$out"
            ;;
    esac

    local pending=""
    if [[ "$out" != *__NO_SQLITE3__* ]]; then
        while IFS= read -r id; do
            [[ -z "$id" ]] && continue
            if ! echo "$applied" | grep -qx "$id"; then
                pending+="$id"$'\n'
            fi
        done <<< "$local_ids"

        if [[ -z "$pending" ]]; then
            ok "[迁移门禁] 无待应用迁移，本次部署不改动表结构/数据。"
            return 0
        fi
        warn "[迁移门禁] 本次部署【将应用】以下迁移（重启时对生产活数据就地执行，迁移前自动快照）:"
        echo "$pending" | while IFS= read -r p; do
            # 注意不能用 [[ -n "$p" ]] && echo：pending 尾部换行经 echo 再追加换行会产生空行，
            # 空行时 && 短路使整行返回 1，set -e 会静默杀掉脚本（连确认提示都走不到）
            [[ -n "$p" ]] || continue
            echo "     - $p"
        done
    fi

    if ! confirm "请输入 yes 确认继续部署（其它任意输入取消；跳过预检加 --skip-migration-gate）: "; then
        die "[迁移门禁] 已取消部署（未推送二进制、未重启）"
    fi
}

# ---------------------------------------------------------------------------
# 3) 推送二进制到服务器
# ---------------------------------------------------------------------------
if [[ $DO_PUSH -eq 1 ]]; then
    [[ $SKIP_GATE -eq 1 ]] || assert_migration_gate "$REMOTE_DB"

    local_tmp="$REMOTE_DIR/$REMOTE_BIN.new"
    info "上传 $OUTPUT -> $REMOTE:$local_tmp"
    "${SSH_CMD[@]}" "mkdir -p '$REMOTE_DIR'" || die "ssh mkdir 失败"
    "${SCP_CMD[@]}" "$OUTPUT" "$REMOTE:$local_tmp" || die "scp 上传失败"

    # 原子替换：rename 不影响正在运行的旧进程（旧 inode 仍在跑），避免 text file busy
    info "原子替换 -> $REMOTE_DIR/$REMOTE_BIN"
    "${SSH_CMD[@]}" "chmod +x '$local_tmp' && mv -f '$local_tmp' '$REMOTE_DIR/$REMOTE_BIN'" || die "远端替换失败"
    fix_owner "$REMOTE_DIR/$REMOTE_BIN"
    ok "已部署到 $REMOTE:$REMOTE_DIR/$REMOTE_BIN"
fi

# ---------------------------------------------------------------------------
# 4) 推送配置 / 数据库，或拉取数据库
# ---------------------------------------------------------------------------
[[ $DO_PUSH_CONFIG -eq 1 ]] && sync_file_to_remote 'config' "$LOCAL_CONFIG" "$REMOTE_CONFIG" 'config'
[[ $DO_PUSH_DB     -eq 1 ]] && sync_db_to_remote "$LOCAL_DB" "$REMOTE_DB"
if [[ $DO_PULL_DB -eq 1 ]]; then
    if [[ $DO_STOP_REMOTE -eq 1 ]]; then
        pull_db_from_remote "$REMOTE_DB" "$LOCAL_DB" 0
    else
        pull_db_from_remote "$REMOTE_DB" "$LOCAL_DB" 1
    fi
fi
# 仅停远端服务（若同时 --pull-db，停止已在拉取流程内处理）
if [[ $DO_STOP_REMOTE -eq 1 && $DO_PULL_DB -eq 0 ]]; then
    echo
    info "[stop] 准备停止远端服务 $SERVICE @ $REMOTE"
    if confirm "请输入 yes 确认停止远端服务（其它任意输入取消）: "; then
        "${SSH_CMD[@]}" "if systemctl list-unit-files 2>/dev/null | grep -q '^$SERVICE'; then systemctl stop '$SERVICE'; systemctl --no-pager -l status '$SERVICE' | head -n 5 || true; else echo '服务 $SERVICE 未安装'; fi"
        ok "[stop] 已停止远端服务 $SERVICE（如需启动用 --restart）"
    else
        warn "[stop] 已取消，未做任何改动"
    fi
fi

# ---------------------------------------------------------------------------
# 4.5) 删除远端旧 TLS 证书，让服务下次启动按新 tls_hosts 重新签发
# ---------------------------------------------------------------------------
if [[ $DO_REGEN_CERT -eq 1 ]]; then
    echo
    info "[cert] 删除远端旧证书 -> $REMOTE:$REMOTE_CERT_DIR/{server.crt,server.key,*.crt,*.key}"
    "${SSH_CMD[@]}" "rm -f '$REMOTE_CERT_DIR/server.crt' '$REMOTE_CERT_DIR/server.key' '$REMOTE_CERT_DIR'/*.crt '$REMOTE_CERT_DIR'/*.key 2>/dev/null; true" \
        || die "[cert] 删除远端证书失败"
    ok "[cert] 已删除，服务下次启动将按 tls_hosts 重新签发"
    [[ $DO_RESTART -eq 0 ]] && warn "[cert] 未指定 --restart：运行中的服务仍用旧证书，需重启后才会重签。"
fi

# ---------------------------------------------------------------------------
# 5) 重启服务
# ---------------------------------------------------------------------------
if [[ $DO_RESTART -eq 1 ]]; then
    info "重启服务 $SERVICE"
    "${SSH_CMD[@]}" "if systemctl list-unit-files 2>/dev/null | grep -q '^$SERVICE'; then systemctl restart '$SERVICE' && systemctl --no-pager -l status '$SERVICE' | head -n 5; else echo '服务 $SERVICE 未安装，跳过（参考 deploy/systemd/）'; fi" \
        || die "重启服务失败"
    ok "重启完成"
fi
