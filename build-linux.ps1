# 交叉编译 Linux 单文件产物（纯 Go + 内嵌前端，CGO_ENABLED=0 静态链接），
# 并可选地自动推送到云端 /opt/scanfix 并重启服务。
#
# 用法：
#   .\build-linux.ps1                 # 仅本地编译，输出 scanfix-linux-x86_64
#   .\build-linux.ps1 -Push           # 编译 + 推送二进制（覆盖 /opt/scanfix/scanfix）
#   .\build-linux.ps1 -Push -Restart  # 编译 + 推送 + 重启 systemd 服务 scanfix
#   .\build-linux.ps1 -Arch arm64     # 改架构
#
#   # ★★★ 改数据库结构 / 批量数据变更：写迁移，不要拉推整库 ★★★
#   服务启动时会自动跑「版本化迁移」（internal/db/migrations.go），对生产活数据就地应用并登记，
#   迁移前还会自动快照。因此新需求要改 schema/回填数据时的正确姿势是：
#     1) 改 internal/db/schema.sql，让全新库直接建成最新结构；
#     2) 在 migrations.go 的 migrations 末尾追加一条幂等迁移（ALTER + 任意 DML）；
#     3) .\build-linux.ps1 -Push -Restart —— 远端重启自动应用，生产数据零覆盖。
#   部署二进制(-Push)前会自动跑「迁移门禁」：只查远端 schema_migrations 台账（不拉整库），
#   预告本次重启将应用哪几条迁移并要求输入 yes 确认；自动化场景可加 -SkipMigrationGate 跳过。
#   下面的 -PushDB/-PullDB 仅用于「首次播种 / 灾难恢复 / 本地调试取数」，日常迭代请勿用它改结构，
#   否则会用本地旧副本覆盖生产库、丢失生产端增量。
#
#   # —— 配置 / 数据库专项推送（不编译、不动二进制）——
#   .\build-linux.ps1 -PushConfig            # 推送本地 config.json 覆盖远端
#   .\build-linux.ps1 -PushDB                # 【仅播种/灾备】推送本地 app.db 覆盖远端（会丢生产增量！日常改结构请用迁移）
#   .\build-linux.ps1 -PushConfig -PushDB    # 两者一起推
#
#   # —— 远端运维 / 反向拉取 ——
#   .\build-linux.ps1 -StopRemote            # 仅停止远端 systemd 服务（用 -Restart 再起）
#   .\build-linux.ps1 -PullDB                # 【仅取数调试/存档】拉取远端库覆盖本地 data/app.db（拉完自动重启远端服务）
#   .\build-linux.ps1 -PullDB -StopRemote    # 拉取后让远端服务保持停止（不自动重启）
# -PullDB 是 -PushDB 的反向操作，同样按 WAL 模式特性做健壮处理：
#   · 先停远端服务（干净关闭会 checkpoint 折叠 WAL），保证快照一致；
#   · 远端有 sqlite3 则 VACUUM INTO 导出干净单文件再拉（彻底折叠 WAL，无 wal/shm 残留）；
#     远端无 sqlite3 则连同 -wal/-shm 一起拉回，本地用 sqlite3 折叠（本地需装 sqlite3）；
#   · 覆盖本地前先把本地原库连同残留 -wal/-shm 一起备份到 backups\remote-pull\；
#   · 覆盖后清掉本地 -wal/-shm，避免旧 WAL 与新主库拼接错乱；
#   · 默认拉完即重启远端服务（拉取不改远端库，可尽早恢复）；叠加 -StopRemote 则保持停止。
#
#   # —— TLS 自签名证书（HTTPS）——
#   .\build-linux.ps1 -PushConfig -RegenCert -Restart
#       推送新 config.json（含 tls_hosts）后删除远端旧证书 ./certs/*，重启时按新
#       tls_hosts 重新签发。换机器 / 换访问 IP 时必须这样做：证书「已存在则复用」，
#       不删旧的，SAN 里不含新 IP，浏览器会报 ERR_CERT_COMMON_NAME_INVALID。
#       证书在服务启动时生成，故 -RegenCert 应与 -Restart 同用才会立刻重签。
# 两个开关共同点：① 先把远端现有文件拉到本地 backups\remote-pull\ 做带时间戳的备份；
#                ② 要求手动输入 yes 二次确认；③ 通过 .new + 原子 mv 覆盖远端。
# -PushDB 额外做（因为是 WAL 模式的 SQLite，只拷 .db 会漏掉 WAL 里的增量）：
#   · 本地先 VACUUM INTO 折叠 WAL 导出干净快照再推（不动本地原库，需本地装 sqlite3）；
#   · 远端先停服务再备份/覆盖，备份时连同残留的 -wal/-shm 一起拉，最后清残留并启服务；
#   · 因此 -PushDB 自带服务停启，无需再叠加 -Restart。
#
# 环境变量仅在本次编译期间临时设置，结束后自动还原，不污染当前会话。

param(
    [ValidateSet('amd64', 'arm64')]
    [string]$Arch = 'amd64',

    [switch]$Push,      # 编译后推送二进制到服务器
    [switch]$Restart,   # 推送后重启 systemd 服务（二进制模式下隐含 -Push）

    [switch]$PushConfig, # 推送本地配置文件覆盖远端（独立操作，跳过编译）
    [switch]$PushDB,     # 推送本地数据库覆盖远端（独立操作，跳过编译）
    [switch]$PullDB,     # 拉取远端数据库覆盖本地（独立操作，跳过编译）
    [switch]$StopRemote, # 仅停止远端 systemd 服务（独立操作，跳过编译）
    [switch]$RegenCert,  # 删除远端旧 TLS 证书（./certs/*），重启时按新 tls_hosts 重签
    [switch]$SkipMigrationGate, # 跳过部署前的「数据库迁移门禁」预检（自动化/CI 场景）

    # —— 服务器连接信息（可按需覆盖）——
    [string]$Server    = '203.0.113.11',
    [string]$User      = 'root',
    [string]$Key       = "$PSScriptRoot\sshconfig\deploy-key.pem",
    [string]$RemoteDir = '/opt/scanfix',
    [string]$RemoteBin = 'scanfix',          # systemd 单元 ExecStart 用的就是这个名字
    [string]$Service   = 'scanfix', # systemd 服务名

    # —— 配置 / 数据库的本地源与远端目标（默认即生产路径，一般无需改）——
    [string]$LocalConfig  = "$PSScriptRoot\config.json",
    [string]$RemoteConfig = "$RemoteDir/config.json",
    [string]$LocalDB      = "$PSScriptRoot\data\app.db",
    [string]$RemoteDB     = "$RemoteDir/data/app.db",

    # —— TLS 证书远端目录（与 config 里 tls_cert/tls_key 默认值一致，一般无需改）——
    [string]$RemoteCertDir = "$RemoteDir/certs"
)

$ErrorActionPreference = 'Stop'
Set-Location -Path $PSScriptRoot

# Restart 默认隐含二进制推送；但若本次是 config/db/证书 等远端专项操作，则 Restart 仅表示
# “操作完成后重启服务”，不强制重新编译并替换二进制。
$remoteOnly = $PushConfig -or $PushDB -or $PullDB -or $StopRemote -or $RegenCert
if ($Restart -and -not $remoteOnly) { $Push = $true }

# 需要编译二进制：显式 -Push，或既没指定专项操作也没别的（默认纯编译）。
$needBinary = $Push -or (-not $remoteOnly)

# ---------------------------------------------------------------------------
# 工具函数：把一个本地文件推送到远端（先备份远端现有版本 + 二次确认 + 原子替换）
#   依赖脚本作用域里已就绪的 $remote / $sshOpts。
# ---------------------------------------------------------------------------
function Sync-FileToRemote {
    param(
        [string]$Label,       # 显示用标签：config / db
        [string]$LocalPath,   # 本地源（推上去的内容）
        [string]$RemotePath,  # 远端目标（会被覆盖）
        [string]$BackupName   # 本地备份文件名前缀
    )

    if (-not (Test-Path $LocalPath)) { throw "[$Label] 本地文件不存在: $LocalPath" }

    $ext         = [System.IO.Path]::GetExtension($RemotePath)
    $ts          = Get-Date -Format 'yyyyMMdd-HHmmss'
    $backupDir   = Join-Path $PSScriptRoot 'backups\remote-pull'
    $backupPath  = Join-Path $backupDir "$BackupName-$ts$ext"
    $remoteParent = $RemotePath -replace '/[^/]+$', ''

    Write-Host ""
    Write-Host "==> [$Label] 准备推送" -ForegroundColor Cyan
    Write-Host "    本地源 : $LocalPath"
    Write-Host "    远端目标: ${remote}:$RemotePath"

    # 1) 先从远端拉取当前版本做备份（远端可能尚无该文件）
    New-Item -ItemType Directory -Force -Path $backupDir | Out-Null
    $exists = (ssh @sshOpts $remote "test -f '$RemotePath' && echo yes || echo no").Trim()
    if ($exists -eq 'yes') {
        Write-Host "==> [$Label] 备份远端现有文件 -> $backupPath" -ForegroundColor Cyan
        scp @sshOpts "${remote}:$RemotePath" $backupPath
        if ($LASTEXITCODE -ne 0) { throw "[$Label] 远端备份拉取失败 (exit $LASTEXITCODE)" }
        $bsize = '{0:N2} MB' -f ((Get-Item $backupPath).Length / 1MB)
        Write-Host "==> [$Label] 已备份: $backupPath ($bsize)" -ForegroundColor Green
    }
    else {
        Write-Host "==> [$Label] 远端尚无该文件，跳过备份（将首次创建）" -ForegroundColor Yellow
    }

    # 2) 二次确认
    Write-Host ""
    Write-Host "!! 即将用本地文件覆盖远端：${remote}:$RemotePath" -ForegroundColor Yellow
    $ans = Read-Host "请输入 yes 确认推送 [$Label]（其它任意输入取消）"
    if ($ans -ne 'yes') {
        Write-Host "==> [$Label] 已取消，未做任何改动" -ForegroundColor Yellow
        return
    }

    # 3) 推送：先传到 .new，再原子 mv 覆盖（同分区 rename 原子，避免半截文件）
    $tmp = "$RemotePath.new"
    ssh @sshOpts $remote "mkdir -p '$remoteParent'"
    if ($LASTEXITCODE -ne 0) { throw "[$Label] 远端建目录失败 (exit $LASTEXITCODE)" }
    scp @sshOpts $LocalPath "${remote}:$tmp"
    if ($LASTEXITCODE -ne 0) { throw "[$Label] 上传失败 (exit $LASTEXITCODE)" }
    ssh @sshOpts $remote "mv -f '$tmp' '$RemotePath'"
    if ($LASTEXITCODE -ne 0) { throw "[$Label] 远端替换失败 (exit $LASTEXITCODE)" }
    Write-Host "==> [$Label] 已推送到 ${remote}:$RemotePath" -ForegroundColor Green
}

# ---------------------------------------------------------------------------
# 工具函数：把本地数据库推送到远端（数据库专用，比普通文件多几步）
#   ① 本地 VACUUM INTO 折叠 WAL 导出干净单文件快照（不动原库）——
#      否则 WAL 里未 checkpoint 的写入会被漏掉，远端问题数会少。
#   ② 远端先停服务（干净关闭会 checkpoint，备份才完整）。
#   ③ 备份远端现有库 + 清掉残留 -wal/-shm（防旧 WAL 与新主库拼接错乱）。
#   ④ .new + 原子 mv 覆盖，再启动服务。
#   依赖脚本作用域里已就绪的 $remote / $sshOpts / $Service。
# ---------------------------------------------------------------------------
function Sync-DbToRemote {
    param(
        [string]$LocalPath,   # 本地数据库（原库，不会被改动）
        [string]$RemotePath   # 远端目标库
    )

    if (-not (Test-Path $LocalPath)) { throw "[db] 本地数据库不存在: $LocalPath" }
    if (-not (Get-Command sqlite3 -ErrorAction SilentlyContinue)) {
        throw "[db] 找不到 sqlite3，请确认已安装并加入 PATH（推送需要它折叠 WAL）"
    }

    $ts           = Get-Date -Format 'yyyyMMdd-HHmmss'
    $backupDir    = Join-Path $PSScriptRoot 'backups\remote-pull'
    New-Item -ItemType Directory -Force -Path $backupDir | Out-Null
    $snapshot     = Join-Path $backupDir "app-local-$ts.db"     # 待推送的干净快照
    $remoteBackup = Join-Path $backupDir "app-remote-$ts.db"    # 远端现有库的备份
    $remoteParent = $RemotePath -replace '/[^/]+$', ''

    # 1) 本地：VACUUM INTO 折叠 WAL，导出干净单文件快照（目标须不存在，带时间戳保证唯一）
    Write-Host ""
    Write-Host "==> [db] 本地导出干净快照（VACUUM INTO，折叠 WAL，不动原库）" -ForegroundColor Cyan
    sqlite3 $LocalPath "VACUUM INTO '$($snapshot -replace '\\', '/')'"
    if ($LASTEXITCODE -ne 0) { throw "[db] 本地 VACUUM INTO 失败 (exit $LASTEXITCODE)" }
    $localIssues = (sqlite3 $snapshot "SELECT count(*) FROM issues WHERE deleted_at IS NULL;").Trim()
    $snapSize    = '{0:N2} MB' -f ((Get-Item $snapshot).Length / 1MB)
    Write-Host "==> [db] 快照就绪: $snapshot ($snapSize，活跃问题数=$localIssues)" -ForegroundColor Green

    Write-Host ""
    Write-Host "==> [db] 准备推送" -ForegroundColor Cyan
    Write-Host "    本地源 : $snapshot  (由 $LocalPath 折叠 WAL 导出)"
    Write-Host "    远端目标: ${remote}:$RemotePath"
    Write-Host "    流程   : 停服务 -> 备份远端库 -> 清残留 wal/shm -> 覆盖 -> 启服务"

    # 2) 二次确认（会短暂停服）
    Write-Host ""
    Write-Host "!! 推送数据库会【停止远端服务】并用本地快照【整库覆盖】远端库，期间服务不可用。" -ForegroundColor Yellow
    Write-Host "!! 这会丢失远端在你上次拉库之后产生的所有增量！仅用于首次播种/灾难恢复。" -ForegroundColor Red
    Write-Host "!! 若只是改表结构/回填数据，请改用「代码迁移 + -Push -Restart」，不要走这里。" -ForegroundColor Red
    $ans = Read-Host "请输入 yes 确认推送 [db]（其它任意输入取消）"
    if ($ans -ne 'yes') {
        Write-Host "==> [db] 已取消，未做任何改动" -ForegroundColor Yellow
        return
    }

    # 3) 停远端服务：干净关闭会让运行中的进程 checkpoint 并释放 wal/shm，备份才完整
    Write-Host "==> [db] 停止远端服务 $Service" -ForegroundColor Cyan
    ssh @sshOpts $remote "systemctl stop '$Service' 2>/dev/null || true"

    # 4) 备份远端现有库（远端可能尚无该文件）
    $exists = (ssh @sshOpts $remote "test -f '$RemotePath' && echo yes || echo no").Trim()
    if ($exists -eq 'yes') {
        # 停服后再 checkpoint 一次兜底（远端有 sqlite3 才做），把 WAL 折进主库
        ssh @sshOpts $remote "command -v sqlite3 >/dev/null 2>&1 && sqlite3 '$RemotePath' 'PRAGMA wal_checkpoint(TRUNCATE);' >/dev/null 2>&1 || true"
        Write-Host "==> [db] 备份远端现有库 -> $remoteBackup" -ForegroundColor Cyan
        scp @sshOpts "${remote}:$RemotePath" $remoteBackup
        if ($LASTEXITCODE -ne 0) { throw "[db] 远端备份拉取失败 (exit $LASTEXITCODE)" }
        # 兜底：若 checkpoint 没生效（远端无 sqlite3 / 上次非干净退出），-wal/-shm 里可能仍有数据。
        # 按配套命名一起拉下来，保证备份是“可直接打开的完整库”，不丢 WAL 增量。
        foreach ($side in @('-wal', '-shm')) {
            $hasSide = (ssh @sshOpts $remote "test -f '$RemotePath$side' && echo yes || echo no").Trim()
            if ($hasSide -eq 'yes') {
                Write-Host "==> [db] 远端存在 $side，一并备份（防漏 WAL 增量）" -ForegroundColor Yellow
                scp @sshOpts "${remote}:$RemotePath$side" "$remoteBackup$side"
                if ($LASTEXITCODE -ne 0) { throw "[db] 远端 $side 备份拉取失败 (exit $LASTEXITCODE)" }
            }
        }
        $remoteIssues = '?'
        try { $remoteIssues = (sqlite3 $remoteBackup "SELECT count(*) FROM issues WHERE deleted_at IS NULL;").Trim() } catch {}
        $rbSize = '{0:N2} MB' -f ((Get-Item $remoteBackup).Length / 1MB)
        Write-Host "==> [db] 已备份远端库: $remoteBackup ($rbSize，活跃问题数=$remoteIssues)" -ForegroundColor Green
        Write-Host "    覆盖前: 远端=$remoteIssues  ->  覆盖后: 本地=$localIssues" -ForegroundColor Green
    }
    else {
        Write-Host "==> [db] 远端尚无该库，跳过备份（将首次创建）" -ForegroundColor Yellow
    }

    # 5) 清掉远端残留 wal/shm，避免旧 WAL 与新主库拼接导致数据错乱/损坏
    ssh @sshOpts $remote "rm -f '$RemotePath-wal' '$RemotePath-shm'"

    # 6) 推送快照：.new -> 原子 mv
    $tmp = "$RemotePath.new"
    ssh @sshOpts $remote "mkdir -p '$remoteParent'"
    if ($LASTEXITCODE -ne 0) { throw "[db] 远端建目录失败 (exit $LASTEXITCODE)" }
    Write-Host "==> [db] 上传快照 -> ${remote}:$tmp" -ForegroundColor Cyan
    scp @sshOpts $snapshot "${remote}:$tmp"
    if ($LASTEXITCODE -ne 0) { throw "[db] 上传失败 (exit $LASTEXITCODE)" }
    ssh @sshOpts $remote "mv -f '$tmp' '$RemotePath'"
    if ($LASTEXITCODE -ne 0) { throw "[db] 远端替换失败 (exit $LASTEXITCODE)" }

    # scp 上来的文件属主是登录用户(root)，但服务以普通用户(如 admin)运行；
    # 属主不对会让 WAL 模式报 "readonly database"。把库的属主对齐到 data 目录、权限 664。
    ssh @sshOpts $remote "chown --reference='$remoteParent' '$RemotePath' && chmod 664 '$RemotePath'"
    if ($LASTEXITCODE -ne 0) { throw "[db] 远端属主/权限校正失败 (exit $LASTEXITCODE)" }

    # 7) 启动远端服务
    Write-Host "==> [db] 启动远端服务 $Service" -ForegroundColor Cyan
    $startCmd = "if systemctl list-unit-files | grep -q '^$Service'; then systemctl start '$Service' && systemctl --no-pager -l status '$Service' | head -n 5; else echo '服务 $Service 未安装，跳过启动（参考 deploy/systemd/）'; fi"
    ssh @sshOpts $remote $startCmd
    if ($LASTEXITCODE -ne 0) { throw "[db] 启动服务失败 (exit $LASTEXITCODE)" }

    Write-Host "==> [db] 完成：远端库已更新（活跃问题数=$localIssues）" -ForegroundColor Green
}

# ---------------------------------------------------------------------------
# 工具函数：把远端数据库拉回覆盖本地（-PushDB 的反向操作）
#   ① 停远端服务（干净关闭会 checkpoint，快照才一致完整）。
#   ② 远端有 sqlite3 -> VACUUM INTO 导出干净单文件再拉（彻底折叠 WAL，无 wal/shm 残留）；
#      远端无 sqlite3 -> 连同 -wal/-shm 一起拉回，本地用 sqlite3 折叠成干净单文件。
#   ③ 覆盖本地前，把本地原库连同残留 -wal/-shm 一起备份。
#   ④ 覆盖后清掉本地 -wal/-shm，防旧 WAL 与新主库拼接错乱。
#   ⑤ 默认拉完即重启远端服务（拉取不改远端库），$StartAfter=$false 则保持停止。
#   依赖脚本作用域里已就绪的 $remote / $sshOpts / $Service。
# ---------------------------------------------------------------------------
function Pull-DbFromRemote {
    param(
        [string]$RemotePath,  # 远端数据库（源，不会被改动）
        [string]$LocalPath,   # 本地目标库（会被覆盖）
        [bool]$StartAfter     # 拉取完成后是否重新启动远端服务
    )

    if (-not (Get-Command sqlite3 -ErrorAction SilentlyContinue)) {
        throw "[pull-db] 找不到 sqlite3，请确认已安装并加入 PATH（拉取需要它折叠 WAL / 统计）"
    }

    $ts           = Get-Date -Format 'yyyyMMdd-HHmmss'
    $backupDir    = Join-Path $PSScriptRoot 'backups\remote-pull'
    New-Item -ItemType Directory -Force -Path $backupDir | Out-Null
    $cleanLocal   = Join-Path $backupDir "app-remote-pull-$ts.db"  # 从远端拉来的干净快照（将成为新本地库）
    $localParent  = Split-Path -Parent $LocalPath
    $tailMsg      = if ($StartAfter) { ' -> 启远端服务' } else { ' -> 远端保持停止' }

    Write-Host ""
    Write-Host "==> [pull-db] 准备从远端拉取数据库覆盖本地" -ForegroundColor Cyan
    Write-Host "    远端源 : ${remote}:$RemotePath"
    Write-Host "    本地目标: $LocalPath"
    Write-Host "    流程   : 停远端服务 -> 连同 wal/shm 拉回 -> 本地折叠 -> 备份本地 -> 覆盖本地 -> 清本地 wal/shm$tailMsg"

    # 统计当前本地活跃问题数（覆盖前），便于事后核对
    $beforeLocal = '?'
    if (Test-Path $LocalPath) {
        try { $beforeLocal = (sqlite3 $LocalPath "SELECT count(*) FROM issues WHERE deleted_at IS NULL;").Trim() } catch {}
    }

    # 二次确认（会短暂停服 + 覆盖本地）
    Write-Host ""
    Write-Host "!! 拉取数据库会【停止远端服务】并用远端库覆盖【本地】库；本地现有数据会先备份再替换。" -ForegroundColor Yellow
    $ans = Read-Host "请输入 yes 确认拉取 [pull-db]（其它任意输入取消）"
    if ($ans -ne 'yes') {
        Write-Host "==> [pull-db] 已取消，未做任何改动" -ForegroundColor Yellow
        return
    }

    # 1) 停远端服务：干净关闭会 checkpoint 并释放 wal/shm，快照才完整一致
    Write-Host "==> [pull-db] 停止远端服务 $Service" -ForegroundColor Cyan
    ssh @sshOpts $remote "systemctl stop '$Service' 2>/dev/null || true"

    # 出错时统一在这里尝试恢复远端服务再抛出，避免远端被晾在停止状态
    function Restore-RemoteService {
        if ($StartAfter) { ssh @sshOpts $remote "systemctl start '$Service' 2>/dev/null || true" }
    }

    # 2) 确认远端库存在
    $exists = (ssh @sshOpts $remote "test -f '$RemotePath' && echo yes || echo no").Trim()
    if ($exists -ne 'yes') {
        Restore-RemoteService
        throw "[pull-db] 远端数据库不存在: $RemotePath（已尝试恢复服务）"
    }

    # 3) 停服后连同 -wal/-shm 一起拉回，再在本地折叠 WAL。
    #    不依赖远端 sqlite3（有的服务器 sqlite3 太老不支持 VACUUM INTO），统一走这条。
    Write-Host "==> [pull-db] 停服后连同 wal/shm 一起拉回，本地折叠" -ForegroundColor Cyan
    scp @sshOpts "${remote}:$RemotePath" $cleanLocal
    if ($LASTEXITCODE -ne 0) { Restore-RemoteService; throw "[pull-db] 主库拉取失败 (exit $LASTEXITCODE)" }
    foreach ($side in @('-wal', '-shm')) {
        $hasSide = (ssh @sshOpts $remote "test -f '$RemotePath$side' && echo yes || echo no").Trim()
        if ($hasSide -eq 'yes') {
            Write-Host "==> [pull-db] 远端存在 $side，一并拉回（防漏 WAL 增量）" -ForegroundColor Yellow
            scp @sshOpts "${remote}:$RemotePath$side" "$cleanLocal$side"
            if ($LASTEXITCODE -ne 0) { Restore-RemoteService; throw "[pull-db] $side 拉取失败 (exit $LASTEXITCODE)" }
        }
    }
    # 本地折叠 WAL 进主库，再删临时 wal/shm，得到干净单文件
    Write-Host "==> [pull-db] 本地折叠 WAL (wal_checkpoint TRUNCATE)" -ForegroundColor Cyan
    sqlite3 $cleanLocal "PRAGMA wal_checkpoint(TRUNCATE);" | Out-Null
    if ($LASTEXITCODE -ne 0) { Restore-RemoteService; throw "[pull-db] 本地折叠 WAL 失败 (exit $LASTEXITCODE)" }
    Remove-Item -Force "$cleanLocal-wal", "$cleanLocal-shm" -ErrorAction SilentlyContinue

    # 4) 远端库未被改动，可尽早恢复服务，减少停机
    if ($StartAfter) {
        Write-Host "==> [pull-db] 启动远端服务 $Service" -ForegroundColor Cyan
        $startCmd = "if systemctl list-unit-files | grep -q '^$Service'; then systemctl start '$Service' && systemctl --no-pager -l status '$Service' | head -n 5; else echo '服务 $Service 未安装，跳过启动'; fi"
        ssh @sshOpts $remote $startCmd
    }
    else {
        Write-Host "==> [pull-db] 按要求远端服务保持停止（未启动）" -ForegroundColor Yellow
    }

    # 5) 校验拉回的快照可读并统计（损坏则不覆盖本地）
    $pulledIssues = (sqlite3 $cleanLocal "SELECT count(*) FROM issues WHERE deleted_at IS NULL;").Trim()
    if ($LASTEXITCODE -ne 0) { throw "[pull-db] 拉回的快照无法读取，疑似损坏，未覆盖本地（远端原库未动，备份在 $cleanLocal）" }
    $snapSize = '{0:N2} MB' -f ((Get-Item $cleanLocal).Length / 1MB)
    Write-Host "==> [pull-db] 快照就绪: $cleanLocal ($snapSize，活跃问题数=$pulledIssues)" -ForegroundColor Green

    # 6) 备份本地现有库（连同残留 wal/shm），再用快照覆盖
    if (Test-Path $LocalPath) {
        $localBackup = Join-Path $backupDir "app-local-before-pull-$ts.db"
        Copy-Item -Force $LocalPath $localBackup
        foreach ($side in @('-wal', '-shm')) {
            if (Test-Path "$LocalPath$side") { Copy-Item -Force "$LocalPath$side" "$localBackup$side" }
        }
        Write-Host "==> [pull-db] 已备份本地原库 -> $localBackup（活跃问题数=$beforeLocal）" -ForegroundColor Green
    }
    else {
        Write-Host "==> [pull-db] 本地尚无库，跳过备份（将首次创建）" -ForegroundColor Yellow
    }

    # 7) 覆盖本地：确保目录在 -> 复制快照到目标（保留 backups 里的快照副本）-> 清本地 wal/shm
    if ($localParent -and -not (Test-Path $localParent)) {
        New-Item -ItemType Directory -Force -Path $localParent | Out-Null
    }
    Copy-Item -Force $cleanLocal $LocalPath
    Remove-Item -Force "$LocalPath-wal", "$LocalPath-shm" -ErrorAction SilentlyContinue

    Write-Host "==> [pull-db] 完成：本地库已被远端覆盖" -ForegroundColor Green
    Write-Host "    覆盖前: 本地=$beforeLocal  ->  覆盖后: 本地=$pulledIssues（来自远端）" -ForegroundColor Green
}

# ---------------------------------------------------------------------------
# 工具函数：数据库迁移门禁（部署新二进制前的预检）
#   目的：部署二进制前，先告诉你「本次重启会对生产库应用哪几条迁移」，避免不知情地改动生产表结构/数据。
#   做法：只查远端极小的 schema_migrations 台账（不拉整库！），与本地 migrations.go 的迁移列表做差集。
#   降级：远端无 sqlite3 / 无库 / 无台账（旧版二进制首装）时给出相应提示，仍要求确认。
#   迁移本身是幂等且迁移前自动快照的，此门禁是「知情 + 二次确认」，不改变迁移行为。
#   依赖脚本作用域里已就绪的 $remote / $sshOpts。可用 -SkipMigrationGate 跳过。
# ---------------------------------------------------------------------------
function Assert-MigrationGate {
    param([string]$RemoteDbPath)

    $migFile = Join-Path $PSScriptRoot 'internal\db\migrations.go'
    if (-not (Test-Path $migFile)) {
        Write-Host "!! [迁移门禁] 找不到 $migFile，跳过预检" -ForegroundColor Yellow
        return
    }
    # 本地迁移 ID（按在 migrations.go 中出现的先后顺序）
    $localIds = @(Select-String -Path $migFile -Pattern 'ID:\s*"([^"]+)"' -AllMatches |
        ForEach-Object { $_.Matches } | ForEach-Object { $_.Groups[1].Value })
    if ($localIds.Count -eq 0) {
        Write-Host "!! [迁移门禁] 未从 migrations.go 解析到迁移 ID，跳过预检" -ForegroundColor Yellow
        return
    }

    # 远端已应用 ID：只读 schema_migrations 台账（几行字），不触碰业务数据、不拉整库
    $probe = "if ! command -v sqlite3 >/dev/null 2>&1; then echo __NO_SQLITE3__; " +
             "elif [ ! -f '$RemoteDbPath' ]; then echo __NO_DB__; " +
             "else sqlite3 '$RemoteDbPath' 'SELECT id FROM schema_migrations;' 2>/dev/null || echo __NO_TABLE__; fi"
    $out   = ssh @sshOpts $remote $probe
    $lines = @($out | ForEach-Object { "$_".Trim() } | Where-Object { $_ -ne '' })

    Write-Host ""
    Write-Host "==> [迁移门禁] 本地迁移共 $($localIds.Count) 条: $($localIds -join ', ')" -ForegroundColor Cyan

    $applied = $null
    if ($lines -contains '__NO_SQLITE3__') {
        Write-Host "!! [迁移门禁] 远端无 sqlite3，无法读取已应用台账。新二进制重启时仍会按台账幂等应用；" -ForegroundColor Yellow
        Write-Host "   此处无法预告将应用哪些，但迁移前会自动快照可回滚。" -ForegroundColor Yellow
    }
    elseif ($lines -contains '__NO_DB__') {
        Write-Host "==> [迁移门禁] 远端尚无数据库，将首次创建并应用【全部】迁移。" -ForegroundColor Yellow
        $applied = @()
    }
    elseif ($lines -contains '__NO_TABLE__') {
        Write-Host "==> [迁移门禁] 远端库尚无迁移台账（旧版二进制），本次将建台账并按需应用。" -ForegroundColor Yellow
        $applied = @()
    }
    else {
        $applied = $lines
        Write-Host "==> [迁移门禁] 远端已应用 $($applied.Count) 条: $($applied -join ', ')" -ForegroundColor Cyan
    }

    if ($null -ne $applied) {
        $pending = @($localIds | Where-Object { $applied -notcontains $_ })
        if ($pending.Count -eq 0) {
            Write-Host "==> [迁移门禁] 无待应用迁移，本次部署不改动表结构/数据。" -ForegroundColor Green
            return
        }
        Write-Host "!! [迁移门禁] 本次部署【将应用】以下迁移（重启时对生产活数据就地执行，迁移前自动快照）:" -ForegroundColor Yellow
        foreach ($p in $pending) { Write-Host "     - $p" -ForegroundColor Yellow }
    }

    $ans = Read-Host "请输入 yes 确认继续部署（其它任意输入取消；如需跳过本预检可加 -SkipMigrationGate）"
    if ($ans -ne 'yes') { throw "[迁移门禁] 已取消部署（未推送二进制、未重启）" }
}

# ---------------------------------------------------------------------------
# 1) 编译
# ---------------------------------------------------------------------------
$suffix = if ($Arch -eq 'amd64') { 'x86_64' } else { $Arch }
$output = "scanfix-linux-$suffix"

if ($needBinary) {
    $saved = @{ CGO_ENABLED = $env:CGO_ENABLED; GOOS = $env:GOOS; GOARCH = $env:GOARCH }
    try {
        $env:CGO_ENABLED = '0'
        $env:GOOS        = 'linux'
        $env:GOARCH      = $Arch

        Write-Host "==> 编译 linux/$Arch -> $output" -ForegroundColor Cyan
        go build -trimpath -ldflags '-s -w' -o $output ./cmd/server
        if ($LASTEXITCODE -ne 0) { throw "go build 失败 (exit code $LASTEXITCODE)" }

        $size = '{0:N2} MB' -f ((Get-Item $output).Length / 1MB)
        Write-Host "==> 编译成功: $output ($size)" -ForegroundColor Green
    }
    finally {
        foreach ($name in $saved.Keys) {
            if ($null -eq $saved[$name]) { Remove-Item "Env:$name" -ErrorAction SilentlyContinue }
            else { Set-Item "Env:$name" $saved[$name] }
        }
    }
}

# 是否需要任何远端操作？都不需要就到此为止（默认纯编译场景）。
$anyRemote = $Push -or $PushConfig -or $PushDB -or $PullDB -or $StopRemote -or $RegenCert -or $Restart
if (-not $anyRemote) { return }

# ---------------------------------------------------------------------------
# 2) 远端连接准备（SSH 工具 + 私钥权限），所有远端操作共用一次
# ---------------------------------------------------------------------------
foreach ($cmd in 'ssh', 'scp') {
    if (-not (Get-Command $cmd -ErrorAction SilentlyContinue)) {
        throw "找不到 $cmd，请安装 Windows OpenSSH 客户端（设置 > 应用 > 可选功能）"
    }
}
if (-not (Test-Path $Key)) { throw "SSH 私钥不存在: $Key" }

# Windows 下 OpenSSH 要求私钥仅当前用户可读，否则拒绝使用。幂等地收紧权限：
# 去继承 + 只授当前用户，并显式移除继承不掉的宽权限组（Authenticated Users / Users / Everyone）。
Write-Host "==> 校正私钥权限: $Key" -ForegroundColor Cyan
icacls $Key /inheritance:r /grant:r "$($env:USERNAME):F" | Out-Null
foreach ($g in @('NT AUTHORITY\Authenticated Users', 'BUILTIN\Users', 'Everyone')) {
    icacls $Key /remove:g $g 2>$null | Out-Null
}

$remote  = "$User@$Server"
$sshOpts = @('-i', $Key, '-o', 'StrictHostKeyChecking=accept-new', '-o', 'ConnectTimeout=15')

# ---------------------------------------------------------------------------
# 3) 推送二进制到服务器
# ---------------------------------------------------------------------------
if ($Push) {
    # 部署前门禁：预告本次重启会应用哪些数据库迁移，要求二次确认（-SkipMigrationGate 可跳过）
    if (-not $SkipMigrationGate) { Assert-MigrationGate -RemoteDbPath $RemoteDB }

    $tmp = "$RemoteDir/$RemoteBin.new"

    Write-Host "==> 上传 $output -> ${remote}:$tmp" -ForegroundColor Cyan
    ssh @sshOpts $remote "mkdir -p '$RemoteDir'"
    if ($LASTEXITCODE -ne 0) { throw "ssh mkdir 失败 (exit $LASTEXITCODE)" }
    scp @sshOpts $output "${remote}:$tmp"
    if ($LASTEXITCODE -ne 0) { throw "scp 上传失败 (exit $LASTEXITCODE)" }

    # 原子替换：rename 不会影响正在运行的旧进程（旧 inode 仍在跑），避免 text file busy
    Write-Host "==> 原子替换 -> $RemoteDir/$RemoteBin" -ForegroundColor Cyan
    ssh @sshOpts $remote "chmod +x '$tmp' && mv -f '$tmp' '$RemoteDir/$RemoteBin'"
    if ($LASTEXITCODE -ne 0) { throw "远端替换失败 (exit $LASTEXITCODE)" }
    Write-Host "==> 已部署到 ${remote}:$RemoteDir/$RemoteBin" -ForegroundColor Green
}

# ---------------------------------------------------------------------------
# 4) 推送配置 / 数据库（各自带远端备份 + 二次确认）
# ---------------------------------------------------------------------------
if ($PushConfig) {
    Sync-FileToRemote -Label 'config' -LocalPath $LocalConfig -RemotePath $RemoteConfig -BackupName 'config'
}
if ($PushDB) {
    Sync-DbToRemote -LocalPath $LocalDB -RemotePath $RemoteDB
}
# 反向：从远端拉库覆盖本地。叠加 -StopRemote 则拉完保持远端停止，否则自动重启远端。
if ($PullDB) {
    Pull-DbFromRemote -RemotePath $RemoteDB -LocalPath $LocalDB -StartAfter (-not $StopRemote)
}
# 仅停远端服务（若同时 -PullDB，停止已在拉取流程内处理，这里不重复）。
if ($StopRemote -and -not $PullDB) {
    Write-Host ""
    Write-Host "==> [stop] 准备停止远端服务 $Service @ ${remote}" -ForegroundColor Cyan
    $ans = Read-Host "请输入 yes 确认停止远端服务（其它任意输入取消）"
    if ($ans -ne 'yes') {
        Write-Host "==> [stop] 已取消，未做任何改动" -ForegroundColor Yellow
    }
    else {
        # systemctl status 在服务已停时返回 3，这里不据此判失败，结尾 || true 兜底
        $stopCmd = "if systemctl list-unit-files | grep -q '^$Service'; then systemctl stop '$Service'; systemctl --no-pager -l status '$Service' | head -n 5 || true; else echo '服务 $Service 未安装'; fi"
        ssh @sshOpts $remote $stopCmd
        Write-Host "==> [stop] 已停止远端服务 $Service（如需启动用 -Restart）" -ForegroundColor Green
    }
}

# ---------------------------------------------------------------------------
# 4.5) 可选删除远端旧 TLS 证书，让服务下次启动按新 tls_hosts 重新签发
#   证书「文件已存在则复用」，换 IP/机器时不删旧的，SAN 不含新 IP，浏览器会报错。
#   仅删除证书文件本身（server.crt/.key + 兜底清空目录里的 .crt/.key），不动其它文件。
#   证书在启动时生成，故本步建议与 -Restart 同用；否则运行中进程仍用已加载的旧证书。
# ---------------------------------------------------------------------------
if ($RegenCert) {
    Write-Host ""
    Write-Host "==> [cert] 删除远端旧证书 -> ${remote}:$RemoteCertDir/{server.crt,server.key,*.crt,*.key}" -ForegroundColor Cyan
    ssh @sshOpts $remote "rm -f '$RemoteCertDir/server.crt' '$RemoteCertDir/server.key' '$RemoteCertDir'/*.crt '$RemoteCertDir'/*.key 2>/dev/null; true"
    if ($LASTEXITCODE -ne 0) { throw "[cert] 删除远端证书失败 (exit $LASTEXITCODE)" }
    Write-Host "==> [cert] 已删除，服务下次启动将按 tls_hosts 重新签发" -ForegroundColor Green
    if (-not $Restart) {
        Write-Host "!! [cert] 未指定 -Restart：运行中的服务仍用旧证书，需重启后才会重签。" -ForegroundColor Yellow
    }
}

# ---------------------------------------------------------------------------
# 5) 可选重启服务
# ---------------------------------------------------------------------------
if ($Restart) {
    Write-Host "==> 重启服务 $Service" -ForegroundColor Cyan
    $restartCmd = "if systemctl list-unit-files | grep -q '^$Service'; then systemctl restart '$Service' && systemctl --no-pager -l status '$Service' | head -n 5; else echo '服务 $Service 未安装，跳过（参考 deploy/systemd/）'; fi"
    ssh @sshOpts $remote $restartCmd
    if ($LASTEXITCODE -ne 0) { throw "重启服务失败 (exit $LASTEXITCODE)" }
}
