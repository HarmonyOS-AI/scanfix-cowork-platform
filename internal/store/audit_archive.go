// 审计日志按月归档出库与查询路由（方案 A，2026-12-24 用户定：热数据保留 30 天/一个月，历史数据全部留存不丢失）。
// 设计要点：
//  1. 归档文件独立于主库（<dir>/audit-YYYY-MM.db，0600），表结构镜像主库 audit_log，放在 data/audit-archive 而非 backups/
//     避免被备份滚动清理脚本误删；不新增主库表，零主库迁移。注意归档目录不在 VACUUM INTO 主库快照内，需纳入宿主机目录备份。
//  2. 归档顺序严格「先写归档库事务提交 → 校验归档区间行数 >= 主库剩余区间行数 → 再小批 autocommit 删主库」：
//     崩溃只可能两边都有，绝不可能两边都没有；写入按主键 id INSERT OR IGNORE 幂等，断点重跑不重复。
//  3. 归档高水位 cut = max(各归档文件 archive_meta.archived_until)：所有归档行 created_at 恒 < cut（随每次写入在同一事务内推进）。
//     以 cut 而非 hotFrom 划分查询边界：即使运维调大 audit_hot_days 或时钟回拨导致 hotFrom 变小，也不会漏查已归档区间。
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrAuditRangeTooLarge 查询跨度过宽触及保护上限（由 API 映射为 400 而非 500）。
var ErrAuditRangeTooLarge = errors.New("审计查询时间跨度过大")

var (
	auditArchiveRunMu sync.Mutex   // 串行化归档执行；运行时入口用 TryLock 避免任务排队堆积
	archMetaStateMu   sync.RWMutex // 保护 Store 的 archMaxUntil / auditAutoRun 读写（多测试 Store 共享包锁无害）

	auditArchiveInitialDelay   = 2 * time.Minute // 后台首轮延迟，避开启动迁移与首轮同步
	auditArchiveInterval       = 24 * time.Hour
	auditArchiveRunTimeout     = 10 * time.Minute // 单次后台/手动异步归档的独立执行超时（不随 HTTP 请求断开取消）
	auditArchiveBatchSize      = 5000
	auditArchiveBatchPause     = 50 * time.Millisecond
	auditArchiveMaxQueryMonths = 24 // 单次跨源查询最多打开的归档月份文件数
)

const auditArchiveDefaultHotDays = 30

type AuditArchiveInfo struct {
	Month         string `json:"month"` // YYYY-MM
	Rows          int    `json:"rows"`
	MinCreated    int64  `json:"min_created_at"`
	MaxCreated    int64  `json:"max_created_at"`
	SizeBytes     int64  `json:"size_bytes"`
	ArchivedUntil int64  `json:"archived_until"` // 已归档到的水位线（Unix 秒，区间上界开区间）
}

type AuditArchiveSummary struct {
	ArchivedRows int64              `json:"archived_rows"` // 本次从主库移入归档并清理主库的行数
	ArchiveDir   string             `json:"archive_dir"`
	HotDays      int                `json:"hot_days"`
	Archives     []AuditArchiveInfo `json:"archives"`
}

// SetAuditArchive 配置审计归档目录、热保留天数与是否启用后台自动归档（dir 非空时即启用跨源读取，autoRun 只控后台自动搬移）。
func (s *Store) SetAuditArchive(dir string, hotDays int, autoRun bool) {
	archMetaStateMu.Lock()
	s.auditArchiveDir = dir
	if hotDays <= 0 {
		hotDays = auditArchiveDefaultHotDays
	}
	s.auditHotDays = hotDays
	s.auditAutoRun = autoRun
	archMetaStateMu.Unlock()
	s.setArchMaxUntil(s.scanMaxArchivedUntil())
}

func (s *Store) auditHotWindow() time.Duration {
	archMetaStateMu.RLock()
	d := s.auditHotDays
	archMetaStateMu.RUnlock()
	if d <= 0 {
		d = auditArchiveDefaultHotDays
	}
	return time.Duration(d) * 24 * time.Hour
}

// AuditArchiveConfigured 是否配置了非空归档目录（用于区分未配置 400 与任务冲突 409）。
func (s *Store) AuditArchiveConfigured() bool {
	return s.auditArchiveDir != ""
}

func (s *Store) getArchMaxUntil() int64 {
	archMetaStateMu.RLock()
	defer archMetaStateMu.RUnlock()
	return s.archMaxUntil
}

func (s *Store) setArchMaxUntil(v int64) {
	archMetaStateMu.Lock()
	if v > s.archMaxUntil {
		s.archMaxUntil = v
	}
	archMetaStateMu.Unlock()
}

// sqliteDSN 构造转义安全的绝对 file: URI，避免路径含 ?/#/% 被解析成 query/fragment，
// 或相对路径（如 data/audit-archive）被 url.URL 拼成 file://data/... 触发 SQLite invalid uri authority。
func sqliteDSN(p, rawParams string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(p)}
	u.RawQuery = rawParams
	return u.String()
}

var reAuditMonthFile = regexp.MustCompile(`^audit-(\d{4}-\d{2})\.db$`)

func monthRange(month string) (int64, int64, error) {
	t, err := time.ParseInLocation("2006-01", month, time.Local)
	if err != nil {
		return 0, 0, err
	}
	start := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.Local)
	return start.Unix(), start.AddDate(0, 1, 0).Unix(), nil
}

const auditSelectCols = `id,COALESCE(username,''),COALESCE(action,''),COALESCE(entity_type,''),COALESCE(entity_id,''),COALESCE(detail,''),created_at`

type queryCtxRunner interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// queryAuditRowsFrom 单表审计查询共用实现（主库/归档库同构 audit_log 表）。
func queryAuditRowsFrom(ctx context.Context, db queryCtxRunner, limit int, col, dir string, f AuditFilter) ([]AuditRow, error) {
	cond := `1=1`
	args := []any{}
	if f.Username != "" {
		cond += ` AND username LIKE ?`
		args = append(args, "%"+f.Username+"%")
	}
	if f.Action != "" {
		cond += ` AND action LIKE ?`
		args = append(args, "%"+f.Action+"%")
	}
	if f.Entity != "" {
		cond += ` AND entity_type = ?`
		args = append(args, f.Entity)
	}
	if f.From > 0 {
		cond += ` AND created_at >= ?`
		args = append(args, f.From)
	}
	if f.To > 0 {
		cond += ` AND created_at <= ?`
		args = append(args, f.To)
	}
	rows, err := db.QueryContext(ctx, `SELECT `+auditSelectCols+` FROM audit_log WHERE `+cond+` ORDER BY `+col+` `+dir+`, id DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditRow{}
	for rows.Next() {
		var r AuditRow
		if err := rows.Scan(&r.ID, &r.Username, &r.Action, &r.EntityType, &r.EntityID, &r.Detail, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func compareAuditVal(a, b AuditRow, col string) int {
	switch col {
	case "username":
		return strings.Compare(a.Username, b.Username)
	case "action":
		return strings.Compare(a.Action, b.Action)
	case "entity_type":
		return strings.Compare(a.EntityType, b.EntityType)
	case "entity_id":
		return strings.Compare(a.EntityID, b.EntityID)
	default:
		if a.CreatedAt < b.CreatedAt {
			return -1
		}
		if a.CreatedAt > b.CreatedAt {
			return 1
		}
		return 0
	}
}

// queryAuditMerged 跨源查询：f.From >= 归档高水位 cut 时只查主库（归档行均 < cut）；否则主库按原条件查、
// 只按月份文件名枚举并打开与时间范围相交的归档文件（绝不静默跳过打不开的目标月份文件，失败直接返回错误）。
func (s *Store) queryAuditMerged(ctx context.Context, limit int, col, dir string, f AuditFilter, now time.Time) ([]AuditRow, error) {
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	cut := s.getArchMaxUntil()
	if f.From <= 0 {
		f.From = now.Add(-s.auditHotWindow()).Unix() // 默认只查热数据近 30 天；若热窗口参数调大仍小于 cut，会自动走跨源合并
	}
	if cut == 0 || f.From >= cut {
		return queryAuditRowsFrom(ctx, s.DB, limit, col, dir, f)
	}

	fetchN := limit * 2
	if fetchN > 2000 {
		fetchN = 2000
	}
	mainRows, err := queryAuditRowsFrom(ctx, s.DB, fetchN, col, dir, f)
	if err != nil {
		return nil, err
	}
	merged := make([]AuditRow, 0, len(mainRows))
	seen := map[string]bool{}
	appendDedup := func(rows []AuditRow) {
		for _, r := range rows {
			if !seen[r.ID] {
				seen[r.ID] = true
				merged = append(merged, r)
			}
		}
	}
	appendDedup(mainRows)

	entries, err := os.ReadDir(s.auditArchiveDir)
	if err != nil {
		if os.IsNotExist(err) {
			return mainRows, nil
		}
		return nil, err
	}
	// 闭区间/半开区间相交判定：[f.From, f.To]（f.To<=0 表无上界）与 [mStart, mEnd)：mEnd > f.From 且 (f.To<=0 || mStart <= f.To)
	months := []string{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := reAuditMonthFile.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		mStart, mEnd, err := monthRange(m[1])
		if err != nil {
			continue
		}
		if mStart >= cut || mEnd <= f.From || (f.To > 0 && mStart > f.To) {
			continue
		}
		months = append(months, m[1])
	}
	sort.Strings(months)
	if len(months) > auditArchiveMaxQueryMonths {
		return nil, fmt.Errorf("%w：覆盖归档月份 %d 个超过上限 %d 个，请缩小时间范围或按归档月份查询", ErrAuditRangeTooLarge, len(months), auditArchiveMaxQueryMonths)
	}
	for _, month := range months {
		p := filepath.Join(s.auditArchiveDir, "audit-"+month+".db")
		adb, err := sql.Open("sqlite", sqliteDSN(p, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"))
		if err != nil {
			return nil, err
		}
		rows, qerr := queryAuditRowsFrom(ctx, adb, fetchN, col, dir, f)
		adb.Close() // 每个命中归档文件用完即关闭，不长持句柄
		if qerr != nil {
			return nil, fmt.Errorf("查询归档月份 %s 失败: %w", month, qerr)
		}
		appendDedup(rows)
	}

	sort.Slice(merged, func(i, j int) bool {
		c := compareAuditVal(merged[i], merged[j], col)
		if c == 0 {
			return merged[i].ID > merged[j].ID // 与 SQL `, id DESC` 次排序严格一致
		}
		if dir == "ASC" {
			return c < 0
		}
		return c > 0
	})
	if len(merged) > limit {
		merged = merged[:limit]
	}
	return merged, nil
}

func openAuditArchiveFile(path, month string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	d, err := sql.Open("sqlite", sqliteDSN(path, "_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"))
	if err != nil {
		return nil, err
	}
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS audit_log (
			id TEXT PRIMARY KEY, username TEXT, action TEXT, entity_type TEXT, entity_id TEXT,
			library_id TEXT, detail TEXT, created_at INTEGER NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS archive_meta (id INTEGER PRIMARY KEY CHECK(id=1), month TEXT NOT NULL, archived_until INTEGER NOT NULL DEFAULT 0, row_count INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL DEFAULT 0)`,
		`CREATE INDEX IF NOT EXISTS ix_aa_created ON audit_log(created_at)`,
		`CREATE INDEX IF NOT EXISTS ix_aa_user ON audit_log(username, created_at)`,
		`CREATE INDEX IF NOT EXISTS ix_aa_action ON audit_log(action, created_at)`,
		`CREATE INDEX IF NOT EXISTS ix_aa_entity ON audit_log(entity_type, created_at)`,
	} {
		if _, err := d.Exec(q); err != nil {
			d.Close()
			return nil, err
		}
	}
	if _, err := d.Exec(`INSERT OR IGNORE INTO archive_meta(id, month, archived_until) VALUES(1, ?, 0)`, month); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func (s *Store) scanMaxArchivedUntil() int64 {
	entries, err := os.ReadDir(s.auditArchiveDir)
	if err != nil {
		return 0
	}
	var maxU int64
	for _, e := range entries {
		if e.IsDir() || reAuditMonthFile.FindStringSubmatch(e.Name()) == nil {
			continue
		}
		p := filepath.Join(s.auditArchiveDir, e.Name())
		adb, err := sql.Open("sqlite", sqliteDSN(p, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"))
		if err != nil {
			continue
		}
		var u int64
		err = adb.QueryRow(`SELECT COALESCE(archived_until,0) FROM archive_meta WHERE id=1`).Scan(&u)
		adb.Close()
		if err == nil && u > maxU {
			maxU = u
		}
	}
	return maxU
}

// RunAuditArchive 同步执行一轮归档（测试/脚本用，互斥串行等待完成）。
func (s *Store) RunAuditArchive(ctx context.Context, now time.Time) (AuditArchiveSummary, error) {
	auditArchiveRunMu.Lock()
	defer auditArchiveRunMu.Unlock()
	return s.runAuditArchiveLocked(ctx, now)
}

// TryRunAuditArchive 非阻塞尝试执行一轮（锁被占用时 started=false 立即返回，不堆积等待）。
func (s *Store) TryRunAuditArchive(ctx context.Context, now time.Time) (sum AuditArchiveSummary, started bool, err error) {
	if !auditArchiveRunMu.TryLock() {
		return sum, false, nil
	}
	defer auditArchiveRunMu.Unlock()
	sum, err = s.runAuditArchiveLocked(ctx, now)
	return sum, true, err
}

// AuditArchiveRunning 当前是否有归档任务在执行（供状态查询/测试轮询）。
func (s *Store) AuditArchiveRunning() bool {
	if !auditArchiveRunMu.TryLock() {
		return true
	}
	auditArchiveRunMu.Unlock()
	return false
}

// StartAuditArchiveAsync 手动触发后台异步归档：TryLock 成功即立刻返回 true，后台用独立 10min 超时 ctx 执行
// （不受 HTTP 请求断开或 nginx 60s 超时影响）；结束后用独立 5s ctx 写一条审计记录（无论成功或失败）。
func (s *Store) StartAuditArchiveAsync(username string) bool {
	if s.auditArchiveDir == "" || !auditArchiveRunMu.TryLock() {
		return false
	}
	go func() {
		defer auditArchiveRunMu.Unlock()
		runCtx, cancel := context.WithTimeout(context.Background(), auditArchiveRunTimeout)
		defer cancel()
		sum, err := s.runAuditArchiveLocked(runCtx, time.Now())
		s.writeArchiveAuditLog(username, sum.ArchivedRows, err) // 手动触发无论结果如何都留审计痕
	}()
	return true
}

func (s *Store) writeArchiveAuditLog(username string, rows int64, runErr error) {
	if username == "" {
		username = "auto"
	}
	detail := map[string]any{"archived_rows": rows, "mode": "archive_to_files"}
	if runErr != nil {
		detail["error"] = runErr.Error()
	}
	// 独立短超时 ctx：即便上一轮执行 ctx 已取消/超时，归档动作本身仍能落审计
	wctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s.Audit(wctx, username, "audit_archive", "audit_log", "", detail)
}

func (s *Store) runAuditArchiveLocked(ctx context.Context, now time.Time) (AuditArchiveSummary, error) {
	archMetaStateMu.RLock()
	hotDays := s.auditHotDays
	archMetaStateMu.RUnlock()
	if hotDays <= 0 {
		hotDays = auditArchiveDefaultHotDays
	}
	sum := AuditArchiveSummary{ArchiveDir: s.auditArchiveDir, HotDays: hotDays, Archives: []AuditArchiveInfo{}}
	if s.auditArchiveDir == "" {
		return sum, fmt.Errorf("未配置审计归档目录")
	}

	hotFrom := now.Add(-s.auditHotWindow()).Unix()
	var minCreated sql.NullInt64
	if err := s.DB.QueryRowContext(ctx, `SELECT MIN(created_at) FROM audit_log`).Scan(&minCreated); err != nil {
		return sum, err
	}
	if minCreated.Valid && minCreated.Int64 < hotFrom {
		first := time.Unix(minCreated.Int64, 0)
		cur := time.Date(first.Year(), first.Month(), 1, 0, 0, 0, 0, time.Local)
		for cur.Unix() < hotFrom {
			if ctx.Err() != nil {
				sum.Archives, _ = s.listAuditArchivesUnlocked(ctx)
				return sum, ctx.Err()
			}
			month := cur.Format("2006-01")
			mStart := cur.Unix()
			mEnd := cur.AddDate(0, 1, 0).Unix()
			targetUntil := mEnd
			if targetUntil > hotFrom {
				targetUntil = hotFrom
			}
			cur = cur.AddDate(0, 1, 0)
			if targetUntil <= mStart {
				continue
			}
			deleted, err := s.archiveMonthRange(ctx, month, mStart, targetUntil)
			if err != nil {
				sum.Archives, _ = s.listAuditArchivesUnlocked(ctx)
				return sum, err
			}
			sum.ArchivedRows += deleted
		}
	}
	archives, err := s.listAuditArchivesUnlocked(ctx)
	sum.Archives = archives
	return sum, err
}

func (s *Store) archiveMonthRange(ctx context.Context, month string, mStart, targetUntil int64) (int64, error) {
	var mainCnt int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE created_at >= ? AND created_at < ?`, mStart, targetUntil).Scan(&mainCnt); err != nil {
		return 0, err
	}
	if mainCnt == 0 {
		return 0, nil // 主库该区间已无数据，无需导出或删除
	}
	p := filepath.Join(s.auditArchiveDir, "audit-"+month+".db")
	adb, err := openAuditArchiveFile(p, month)
	if err != nil {
		return 0, err
	}
	defer adb.Close()
	_ = os.Chmod(p, 0o600) // 含审计详情，收紧权限

	// 主库只读事务固定快照点导出（WAL deferred 只读不抢写锁），整月写入归档库单事务（独立 SQLite 文件无锁竞争）
	rTx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, err
	}
	defer rTx.Rollback()
	aTx, err := adb.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	stmt, err := aTx.PrepareContext(ctx, `INSERT OR IGNORE INTO audit_log(id,username,action,entity_type,entity_id,library_id,detail,created_at) VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		aTx.Rollback()
		return 0, err
	}
	rows, err := rTx.QueryContext(ctx, `SELECT id,username,action,entity_type,entity_id,library_id,detail,created_at FROM audit_log WHERE created_at >= ? AND created_at < ? ORDER BY created_at, id`, mStart, targetUntil)
	if err != nil {
		stmt.Close()
		aTx.Rollback()
		return 0, err
	}
	for rows.Next() {
		var id, un, act, et, eid, lid, det sql.NullString
		var created int64
		if err := rows.Scan(&id, &un, &act, &et, &eid, &lid, &det, &created); err != nil {
			rows.Close()
			stmt.Close()
			aTx.Rollback()
			return 0, err
		}
		insArgs := []any{id.String}
		for _, v := range []sql.NullString{un, act, et, eid, lid, det} {
			if v.Valid {
				insArgs = append(insArgs, v.String)
			} else {
				insArgs = append(insArgs, nil)
			}
		}
		insArgs = append(insArgs, created)
		if _, err := stmt.ExecContext(ctx, insArgs...); err != nil {
			rows.Close()
			stmt.Close()
			aTx.Rollback()
			return 0, err
		}
	}
	if err := rows.Err(); err != nil { // 读取中途出错绝不提交半段归档事务
		rows.Close()
		stmt.Close()
		aTx.Rollback()
		return 0, err
	}
	rows.Close()
	stmt.Close()
	// 在同一归档事务内按当前已提交可见内容精确维护 row_count 元数据，列表查询无需再全表 COUNT
	var archRowsTotal int
	if err := aTx.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log`).Scan(&archRowsTotal); err != nil {
		aTx.Rollback()
		return 0, err
	}
	if _, err := aTx.ExecContext(ctx, `UPDATE archive_meta SET archived_until=MAX(archived_until, ?), row_count=?, updated_at=? WHERE id=1`, targetUntil, archRowsTotal, time.Now().Unix()); err != nil {
		aTx.Rollback()
		return 0, err
	}
	if err := aTx.Commit(); err != nil {
		return 0, err
	}
	if err := rTx.Commit(); err != nil { // 释放主库读事务（defer 兜底回滚幂等）
		return 0, err
	}
	s.setArchMaxUntil(targetUntil) // 归档高水位已推进到 targetUntil（归档事务已落盘）

	// 安全不变量：只有确认归档区间行数 >= 主库剩余区间行数才允许删主库（首次两者相等；断点续删时归档更多也安全）
	var archCnt, mainCnt2 int
	if err := adb.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE created_at >= ? AND created_at < ?`, mStart, targetUntil).Scan(&archCnt); err != nil {
		return 0, err
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE created_at >= ? AND created_at < ?`, mStart, targetUntil).Scan(&mainCnt2); err != nil {
		return 0, err
	}
	if archCnt < mainCnt2 {
		return 0, fmt.Errorf("审计归档安全校验未通过 month=%s archive=%d < main=%d，已保留主库数据未删除", month, archCnt, mainCnt2)
	}

	deletedTotal := int64(0)
	for {
		if ctx.Err() != nil {
			return deletedTotal, ctx.Err()
		}
		var aff int64
		err := RetryBusy(ctx, 2, func() error {
			res, err := s.DB.ExecContext(ctx, `DELETE FROM audit_log WHERE rowid IN (SELECT rowid FROM audit_log WHERE created_at >= ? AND created_at < ? LIMIT ?)`, mStart, targetUntil, auditArchiveBatchSize)
			if err != nil {
				return err
			}
			aff, err = res.RowsAffected()
			return err
		})
		if err != nil {
			return deletedTotal, err
		}
		deletedTotal += aff
		if aff < int64(auditArchiveBatchSize) {
			break
		}
		if auditArchiveBatchPause > 0 {
			t := time.NewTimer(auditArchiveBatchPause)
			select {
			case <-ctx.Done():
				t.Stop()
				return deletedTotal, ctx.Err()
			case <-t.C:
			}
		}
	}
	slog.Info("历史审计月份归档完成", "month", month, "archived_and_purged", deletedTotal, "file", p)
	return deletedTotal, nil
}

// ListAuditArchives 列出归档文件清单（按月份倒序）：只读 archive_meta 单行与索引首尾各一行，不做全表 COUNT。
func (s *Store) ListAuditArchives(ctx context.Context) ([]AuditArchiveInfo, error) {
	return s.listAuditArchivesUnlocked(ctx)
}

func (s *Store) listAuditArchivesUnlocked(ctx context.Context) ([]AuditArchiveInfo, error) {
	out := []AuditArchiveInfo{}
	if s.auditArchiveDir == "" {
		return out, nil
	}
	entries, err := os.ReadDir(s.auditArchiveDir)
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := reAuditMonthFile.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		p := filepath.Join(s.auditArchiveDir, e.Name())
		adb, err := sql.Open("sqlite", sqliteDSN(p, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"))
		if err != nil {
			slog.Warn("打开审计归档元数据失败，列表跳过该文件", "file", e.Name(), "err", err.Error())
			continue
		}
		info := AuditArchiveInfo{Month: m[1]}
		err = adb.QueryRowContext(ctx, `SELECT COALESCE(row_count,0), COALESCE(archived_until,0) FROM archive_meta WHERE id=1`).Scan(&info.Rows, &info.ArchivedUntil)
		var minC, maxC sql.NullInt64
		if err == nil {
			err = adb.QueryRowContext(ctx, `SELECT created_at FROM audit_log ORDER BY created_at ASC LIMIT 1`).Scan(&minC)
		}
		if err == nil {
			err = adb.QueryRowContext(ctx, `SELECT created_at FROM audit_log ORDER BY created_at DESC LIMIT 1`).Scan(&maxC)
		}
		adb.Close()
		if err != nil {
			slog.Warn("读取审计归档元数据失败，列表跳过该文件", "file", e.Name(), "err", err.Error())
			continue
		}
		if minC.Valid {
			info.MinCreated = minC.Int64
		}
		if maxC.Valid {
			info.MaxCreated = maxC.Int64
		}
		if st, err := e.Info(); err == nil {
			info.SizeBytes = st.Size()
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Month > out[j].Month })
	return out, nil
}

// StartAuditArchiver 后台定期归档协程（随服务 ctx 取消退出；目录为空或未开启 autoRun 则不启动）。
// 轮次用 TryLock 非抢占：已有手动归档在跑时本轮直接跳过不排队；有实际搬移或失败时写一条审计记录。
func (s *Store) StartAuditArchiver(ctx context.Context) {
	archMetaStateMu.RLock()
	dir, auto := s.auditArchiveDir, s.auditAutoRun
	archMetaStateMu.RUnlock()
	if dir == "" || !auto {
		return
	}
	initDelay := auditArchiveInitialDelay
	interval := auditArchiveInterval
	go func() {
		initTimer := time.NewTimer(initDelay)
		defer initTimer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-initTimer.C:
		}
		for {
			sum, started, err := s.TryRunAuditArchive(ctx, time.Now())
			if !started {
				slog.Info("上一轮审计归档仍在进行，本轮跳过")
			} else if err != nil {
				if ctx.Err() != nil {
					return
				}
				slog.Warn("审计按月归档失败，下一周期重试", "err", err.Error())
				s.writeArchiveAuditLog("auto", sum.ArchivedRows, err)
			} else if sum.ArchivedRows > 0 {
				slog.Info("审计按月归档轮次完成", "moved_rows", sum.ArchivedRows, "dir", sum.ArchiveDir)
				s.writeArchiveAuditLog("auto", sum.ArchivedRows, nil)
			}
			t := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
	}()
}
