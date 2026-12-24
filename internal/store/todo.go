// 待办中心（todo/20261027-todo-center.md）：状态驱动、完成自动消除。
// 读端点对本人做候选重算+diff（single-flight 去重、todoMu 与全量互斥），5 秒短缓存削减连续点击；
// 业务写请求后主动失效，处理完刷新即消；first_seen/已消除留痕由物化行维护。查询强制本人。
package store

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// todoMu 重算互斥（评审 R1 修复）：候选生成+全类型 diff 必须串行，否则并发轮次会用旧快照
// 把刚消除的待办重新插回、或把刚产生的合法待办误消（全量轮次与读时实时重算交错时真实发生）。
var todoMu sync.Mutex

// 同用户并发重算只执行一轮，后来者等待复用结果（页面 summary/list/resolved 并发三请求只算一次）。
var todoInflight = map[string]chan struct{}{}

// 5 秒短缓存只用于削减连续点击；写请求后由 API 中间件清空，后台直写最多延迟 5 秒。
// key 带 Store 指针，避免测试或同进程多库实例之间串缓存。
const todoCacheTTL = 5 * time.Second

type todoCacheKey struct {
	st       *Store
	username string
}

var todoFresh = map[todoCacheKey]time.Time{}

// todoBaseSnapshot 归属解析器与库信息只读快照：多用户冷缓存并发重算时共享，避免各自重复构建别名表。
// 仅在 todoMu 下读写；失效与 todoFresh 同步清空（TTL 同 todoCacheTTL）。
type todoBaseSnapshot struct {
	st   *Store
	at   time.Time
	a    *todoAssigner
	libs map[string]*todoLib
}

var todoBase *todoBaseSnapshot

// InvalidateTodoCache 清空本 Store 的个人待办结果短缓存；正在执行的重算不受影响。
func (s *Store) InvalidateTodoCache() {
	todoMu.Lock()
	defer todoMu.Unlock()
	for k := range todoFresh {
		if k.st == s {
			delete(todoFresh, k)
		}
	}
	if todoBase != nil && todoBase.st == s {
		todoBase = nil
	}
}

// 已消除待办保留策略：前端待办页只展示「近 7 天已消除」，后台与之对齐每批小事务异步物理清理，
// 避免历史 resolved 行无限堆积膨胀 todo_items（生产曾积到 20 万条，前端文案写保留 7 天但后端未清理）。
var (
	resolvedTodoRetention     = 7 * 24 * time.Hour
	resolvedTodoInitialDelay  = 30 * time.Second // 避开启动迁移与首轮同步窗口
	resolvedTodoPruneInterval = time.Hour
	resolvedTodoPruneBatch    = 5000
	resolvedTodoPrunePause    = 100 * time.Millisecond
)

// PruneResolvedTodosBatch 删除一批超期 resolved 待办（独立短事务 + BUSY 退避），返回删除行数。
// 严格只删 status='resolved' 且 resolved_at>0 且早于 before 的行；open 行与无有效时间戳行绝不触碰。
func (s *Store) PruneResolvedTodosBatch(ctx context.Context, before int64, limit int) (int64, error) {
	if limit <= 0 {
		limit = resolvedTodoPruneBatch
	}
	var affected int64
	err := RetryBusy(ctx, 2, func() error {
		res, err := s.DB.ExecContext(ctx, `DELETE FROM todo_items WHERE rowid IN (
			SELECT rowid FROM todo_items WHERE status='resolved' AND resolved_at > 0 AND resolved_at < ? LIMIT ?)`, before, limit)
		if err != nil {
			return err
		}
		affected, err = res.RowsAffected()
		return err
	})
	return affected, err
}

// StartResolvedTodoPruner 启动后台定期清理协程（随 ctx 取消退出）：首轮延迟避开启动高峰，之后分批清到无超期行为止，
// 批间停顿让出写锁给在线用户，清空后按 interval 周期巡检。
func (s *Store) StartResolvedTodoPruner(ctx context.Context) {
	// 启动前一次性快照参数到局部变量：协程运行期不再读包级全局，避免测试恢复参数或运行期调参引发数据竞争
	initDelay := resolvedTodoInitialDelay
	retention := resolvedTodoRetention
	interval := resolvedTodoPruneInterval
	pause := resolvedTodoPrunePause
	batchSize := resolvedTodoPruneBatch
	go func() {
		initTimer := time.NewTimer(initDelay)
		defer initTimer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-initTimer.C:
		}
		for {
			cutoff := time.Now().Add(-retention).Unix()
			for {
				n, err := s.PruneResolvedTodosBatch(ctx, cutoff, batchSize)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					slog.Warn("已消除待办超期清理失败，下一周期重试", "err", err.Error())
					break
				}
				if n < int64(batchSize) {
					break // 本轮超期存量已清完
				}
				pauseTimer := time.NewTimer(pause)
				select {
				case <-ctx.Done():
					pauseTimer.Stop()
					return
				case <-pauseTimer.C:
				}
			}
			loopTimer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				loopTimer.Stop()
				return
			case <-loopTimer.C:
			}
		}
	}()
}

// loadTodoBaseLocked 读取（或重建）归属解析器与库信息 5 秒快照；调用方必须持有 todoMu。
func (s *Store) loadTodoBaseLocked(ctx context.Context) (*todoAssigner, map[string]*todoLib, error) {
	if todoBase != nil && todoBase.st == s && time.Since(todoBase.at) < todoCacheTTL {
		return todoBase.a, todoBase.libs, nil
	}
	a, err := s.newTodoAssigner(ctx)
	if err != nil {
		return nil, nil, err
	}
	libs, err := s.todoLibraries(ctx)
	if err != nil {
		return nil, nil, err
	}
	todoBase = &todoBaseSnapshot{st: s, at: time.Now(), a: a, libs: libs}
	return a, libs, nil
}

// TodoItem 待办条目（library_name 展示用 join 带出，不落列）。
type TodoItem struct {
	ID          string `json:"id"`
	Type        string `json:"type"`
	Username    string `json:"username"`
	LibraryID   string `json:"library_id"`
	LibraryName string `json:"library_name"`
	BatchID     string `json:"batch_id"`
	ObjectType  string `json:"object_type"`
	ObjectID    string `json:"object_id"`
	Title       string `json:"title"`
	Link        string `json:"link"`
	FirstSeenAt int64  `json:"first_seen_at"`
	LastSeenAt  int64  `json:"last_seen_at"`
	Status      string `json:"status"`
	ResolvedAt  int64  `json:"resolved_at"`
	ResolveKind string `json:"resolve_kind"`
}

// todoCandidate 一轮计算产出的一条「该存在的待办」。
type todoCandidate struct {
	typ, username, libID, batchID, objType, objID, title, link string
}

func (c todoCandidate) dedup() string { return c.typ + ":" + c.objID + ":" + c.username }

// todoAssigner 归属人解析：库责任人（活跃账号，支持 username 或姓名、忽略首尾空格，
// 与 DualOwnerLibraryIDs 同口径）→ 未指派/无法匹配则不产生待办（R1/R2 管理类除外）。
type todoAssigner struct {
	admins            []string            // 活跃 admin
	vendorAdmins      map[string][]string // vendor_id → 活跃 vendor_admin
	platformReviewers map[string]bool     // admin / 平台方 test；供应商 test 不得复核
	active            map[string]bool     // 活跃用户名
	canonical         map[string]string   // trim(username/姓名) → 规范 username
}

func (s *Store) newTodoAssigner(ctx context.Context) (*todoAssigner, error) {
	a := &todoAssigner{vendorAdmins: map[string][]string{}, platformReviewers: map[string]bool{}, active: map[string]bool{}, canonical: map[string]string{}}
	rows, err := s.DB.QueryContext(ctx, `SELECT username, role, org, COALESCE(vendor_id,'') FROM users
		WHERE deleted_at IS NULL AND disabled_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var u, role, org, vid string
		if err := rows.Scan(&u, &role, &org, &vid); err != nil {
			return nil, err
		}
		a.active[u] = true
		a.canonical[strings.TrimSpace(u)] = u
		if role == "admin" || (role == "test" && org == "ours") {
			a.platformReviewers[u] = true
		}
		switch role {
		case "admin":
			a.admins = append(a.admins, u)
		case "vendor_admin":
			a.vendorAdmins[vid] = append(a.vendorAdmins[vid], u)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// 姓名别名（取最近一条已通过账号申请的 name，与 UserDisplayName / identity.Name 同口径）。
	// 一条 SQL 批量查出而非逐用户调用 UserDisplayName（后者每次全表扫 account_requests，N 个活跃用户会放大 N 倍）。
	arows, err := s.DB.QueryContext(ctx, `SELECT username, COALESCE(name,'') FROM account_requests WHERE status='approved' AND name<>'' ORDER BY created_at DESC`)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for arows.Next() {
		var u, name string
		if err := arows.Scan(&u, &name); err != nil {
			arows.Close()
			return nil, err
		}
		if seen[u] || !a.active[u] {
			continue // 每个 username 首行即最新（与 LIMIT 1 同口径）
		}
		seen[u] = true
		nm := ""
		if name != u {
			nm = strings.TrimSpace(name)
		}
		if nm != "" {
			a.canonical[nm] = u
		}
	}
	arows.Close()
	return a, nil
}

// resolve 责任人字段 → 规范用户名（trim + 姓名别名；无法匹配=未指派）。
func (a *todoAssigner) resolve(owner string) string {
	return a.canonical[strings.TrimSpace(owner)]
}

// resolveReviewer 只接受 admin/平台方 test；防止把供应商 test_owner 错当复核人。
func (a *todoAssigner) resolveReviewer(owner string) string {
	u := a.resolve(owner)
	if a.platformReviewers[u] {
		return u
	}
	return ""
}

// todoLib 计算期库维度缓存。
type todoLib struct {
	id, name, vendorID     string
	dev, test, reviewer    string
	accAssignee, accActual string
}

func (s *Store) todoLibraries(ctx context.Context) (map[string]*todoLib, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT l.id,l.name,COALESCE(l.vendor_id,''),COALESCE(l.dev_owner,''),
		COALESCE(l.test_owner,''),COALESCE(l.reviewer,''),COALESCE(a.assignee,''),COALESCE(a.accepted_by,'')
		FROM libraries l LEFT JOIN library_acceptances a ON a.library_id=l.id AND a.deleted_at IS NULL
		WHERE l.deleted_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*todoLib{}
	for rows.Next() {
		l := &todoLib{}
		if err := rows.Scan(&l.id, &l.name, &l.vendorID, &l.dev, &l.test, &l.reviewer, &l.accAssignee, &l.accActual); err != nil {
			return nil, err
		}
		out[l.id] = l
	}
	return out, rows.Err()
}

// ComputeTodos 全量重算一轮待办（定时任务 + admin 手动补算）。
// 返回各类型 [新增, 本次更新, 消除] 计数。按类型分事务，单类型失败不拖垮整轮。
func (s *Store) ComputeTodos(ctx context.Context) (map[string][3]int, error) {
	todoMu.Lock()
	defer todoMu.Unlock()
	// 手动全量补算必须每次用最新库归属与别名（不能用 5s 基础快照，防刚改责任人后全量补算拿到旧归属）。
	a, err := s.newTodoAssigner(ctx)
	if err != nil {
		return nil, err
	}
	libs, err := s.todoLibraries(ctx)
	if err != nil {
		return nil, err
	}
	cands, err := s.todoCandidates(ctx, a, libs, "")
	if err != nil {
		return nil, err
	}
	stats := map[string][3]int{}
	// 必须遍历全部类型而非仅本轮有候选的类型：零候选类型的存量 open 行也要被 auto resolved
	// （否则确认/处理完成后旧待办永远消不掉——TestTodoLifecycle 抓到的真 bug）。
	// 已下线类型（D1 逐条待确认 / T3 验证测试集 / R3 新库确认 / A1 待指派，2026-10-27 裁剪）
	// 也保留在列表里：不再产生候选，存量行随下一轮自动消除。
	for _, typ := range []string{"D1", "D2", "D3", "D4", "D5", "D6", "T1", "T2", "T3", "R1", "R2", "R3", "A1", "F1", "F2"} {
		n, err := s.applyTodoType(ctx, typ, cands[typ], "")
		if err != nil {
			return stats, fmt.Errorf("待办类型 %s 计算失败: %w", typ, err)
		}
		stats[typ] = n
	}
	return stats, nil
}

// RefreshUserTodos 读时重算本人待办；个人结果有 5 秒短缓存（归属解析器/库信息为 5s 只读共享快照），写后失效。
// 候选生成同全量口径，但只对当前用户的行做 diff，其他用户的待办不受影响。
// 全程持 todoMu 与全量轮次互斥（候选已按本人归属库在 SQL 收窄，单次毫秒级，持锁时间短）；同用户并发重算 single-flight 去重。
func (s *Store) RefreshUserTodos(ctx context.Context, username string) error {
	key := todoCacheKey{st: s, username: username}
	todoMu.Lock()
	if time.Since(todoFresh[key]) < todoCacheTTL {
		todoMu.Unlock()
		return nil
	}
	// 同用户并发去重：在算则等其完成复用，不在算则登记为本轮执行者。
	if ch, ok := todoInflight[username]; ok {
		todoMu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
			return nil
		}
	}
	ch := make(chan struct{})
	todoInflight[username] = ch
	todoMu.Unlock()
	defer func() {
		todoMu.Lock()
		delete(todoInflight, username)
		close(ch)
		todoMu.Unlock()
	}()
	todoMu.Lock() // 与全量轮次互斥（防旧快照覆盖新状态）
	defer todoMu.Unlock()
	a, libs, err := s.loadTodoBaseLocked(ctx)
	if err != nil {
		return err
	}
	// 只生成当前用户归属库的候选（SQL 按库过滤 + 只回传几十行），不再全平台扫 4.5 万条候选再在 Go 里筛本人。
	cands, err := s.todoCandidates(ctx, a, libs, username)
	if err != nil {
		return err
	}
	for _, typ := range []string{"D1", "D2", "D3", "D4", "D5", "D6", "T1", "T2", "T3", "R1", "R2", "R3", "A1", "F1", "F2"} {
		// 量大类型已在 SQL 按归属库收窄；R2/F1/F2 小集合未下推库过滤仍含多用户候选，
		// 这里必须过滤只留本人（applyTodoType 内部按 onlyUser 隔离增删，不能混入他人 username）。
		cs := cands[typ]
		mine := make([]todoCandidate, 0, len(cs))
		for _, c := range cs {
			if c.username == username {
				mine = append(mine, c)
			}
		}
		if _, err := s.applyTodoType(ctx, typ, mine, username); err != nil {
			return fmt.Errorf("待办类型 %s 实时重算失败: %w", typ, err)
		}
	}
	todoFresh[key] = time.Now()
	return nil
}

// applyTodoType 单类型 diff 落库（带 BUSY 退避重试）：先在库外读快照算出差集，
// 无新增/更新/消除时直接返回不开写事务；仅真实差集在一个短事务内提交。
func (s *Store) applyTodoType(ctx context.Context, typ string, cs []todoCandidate, onlyUser string) ([3]int, error) {
	var out [3]int
	err := RetryBusy(ctx, 2, func() error {
		var err error
		out, err = s.applyTodoTypeOnce(ctx, typ, cs, onlyUser)
		return err
	})
	return out, err
}

func (s *Store) applyTodoTypeOnce(ctx context.Context, typ string, cs []todoCandidate, onlyUser string) ([3]int, error) {
	var out [3]int
	now := time.Now().Unix()
	type existRow struct {
		id          string
		title, link string
		lastSeen    int64
	}
	existing := map[string]existRow{} // dedup_key → 存量行
	q := `SELECT dedup_key, id, COALESCE(title,''), COALESCE(link,''), COALESCE(last_seen_at,0)
	      FROM todo_items WHERE type=? AND status='open'`
	args := []any{typ}
	if onlyUser != "" {
		q += ` AND username=?`
		args = append(args, onlyUser)
	}
	rows, err := s.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var k string
		var e existRow
		if err := rows.Scan(&k, &e.id, &e.title, &e.link, &e.lastSeen); err != nil {
			rows.Close()
			return out, err
		}
		existing[k] = e
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return out, err
	}

	seen := map[string]bool{}
	toInsert := []todoCandidate{}
	toUpdateIDs := []string{}
	toUpdateCands := []todoCandidate{}
	for _, c := range cs {
		k := c.dedup()
		if seen[k] { // 同轮同人同事不重复（兜底多管理员去重）
			continue
		}
		seen[k] = true
		if e, ok := existing[k]; ok {
			// 标题/链接变化立即同步；last_seen 最多每小时刷一次。
			if e.title != c.title || e.link != c.link || e.lastSeen <= now-3600 {
				toUpdateIDs = append(toUpdateIDs, e.id)
				toUpdateCands = append(toUpdateCands, c)
			}
		} else {
			toInsert = append(toInsert, c)
		}
	}
	toResolveIDs := []string{}
	for k, e := range existing {
		if !seen[k] {
			toResolveIDs = append(toResolveIDs, e.id)
		}
	}
	if len(toInsert) == 0 && len(toUpdateIDs) == 0 && len(toResolveIDs) == 0 {
		return out, nil // 无实际变更：不开 BEGIN IMMEDIATE 写事务、不抢写锁
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	for _, c := range toInsert {
		if _, err := tx.ExecContext(ctx, `INSERT INTO todo_items
			(id,dedup_key,type,username,library_id,batch_id,object_type,object_id,title,link,first_seen_at,last_seen_at,status)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,'open')`,
			newID(), c.dedup(), c.typ, c.username, nz(c.libID), nz(c.batchID), c.objType, c.objID, c.title, c.link, now, now); err != nil {
			return out, err
		}
		out[0]++
	}
	for i, id := range toUpdateIDs {
		c := toUpdateCands[i]
		if _, err := tx.ExecContext(ctx, `UPDATE todo_items SET last_seen_at=?, title=?, link=? WHERE id=?`,
			now, c.title, c.link, id); err != nil {
			return out, err
		}
		out[1]++
	}
	for _, id := range toResolveIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE todo_items SET status='resolved', resolved_at=?, resolve_kind='auto' WHERE id=?`, now, id); err != nil {
			return out, err
		}
		out[2]++
	}
	return out, tx.Commit()
}

// todoCandidates 全类型候选生成。返回 type → 候选列表。
// onlyUser 非空时只生成该用户相关库（开发/测试/评审归属命中）的候选；空串=全平台全量（admin 手动补算用）。
func (s *Store) todoCandidates(ctx context.Context, a *todoAssigner, libs map[string]*todoLib, onlyUser string) (map[string][]todoCandidate, error) {
	out := map[string][]todoCandidate{}
	add := func(typ string, users []string, libID, batchID, objType, objID, title, link string) {
		for _, u := range users {
			out[typ] = append(out[typ], todoCandidate{typ, u, libID, batchID, objType, objID, title, link})
		}
	}
	// 归属规则（2026-10-27 用户定）：只派给库的开发/测试责任人（活跃账号）；
	// 未指派责任人的库完全不产生待办（不兜底、不聚合，避免存量洪泛）。
	devOf := func(libID string) []string {
		if l := libs[libID]; l != nil {
			if u := a.resolve(l.dev); u != "" {
				return []string{u}
			}
		}
		return nil
	}
	testOf := func(libID string) []string {
		if l := libs[libID]; l != nil {
			if u := a.resolve(l.test); u != "" {
				return []string{u}
			}
		}
		return nil
	}
	r1Pick := func(libID string) []string {
		if l := libs[libID]; l != nil {
			if u := a.resolve(l.reviewer); u != "" {
				return []string{u}
			}
		}
		return a.admins
	}
	// 预收集当前用户在各角色侧归属的库集合，把过滤下推到 SQL，避免全表扫描后再在 Go 里丢弃 99% 行。
	hasUser := func(us []string) bool {
		for _, u := range us {
			if u == onlyUser {
				return true
			}
		}
		return false
	}
	var selDevLibs, selTestLibs, selRevLibs []string
	if onlyUser != "" {
		for libID := range libs {
			if hasUser(devOf(libID)) {
				selDevLibs = append(selDevLibs, libID)
			}
			if hasUser(testOf(libID)) {
				selTestLibs = append(selTestLibs, libID)
			}
			if hasUser(r1Pick(libID)) {
				selRevLibs = append(selRevLibs, libID)
			}
		}
	}
	sideFilter := func(col string, libIDs []string) (string, []any) {
		if onlyUser == "" {
			return "", nil
		}
		if len(libIDs) == 0 {
			return " AND 0=1", nil
		}
		return " AND " + col + " IN (SELECT value FROM json_each(?))", []any{toJSON(libIDs)}
	}
	// 简单行查询：扫描回调补归属与文案。fn 参数：对象 id、业务 key、批次 id、库 id。
	scan := func(q, typ, objType string, pick func(string) []string, fn func(id, key, batchID, libID string) (title, link string), condArgs ...any) error {
		rows, err := s.DB.QueryContext(ctx, q, condArgs...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, key, batchID, libID string
			if err := rows.Scan(&id, &key, &batchID, &libID); err != nil {
				return err
			}
			title, link := fn(id, key, batchID, libID)
			add(typ, pick(libID), libID, batchID, objType, id, title, link)
		}
		return rows.Err()
	}

	// 三用例表共用片段（D3 开发确认 / T1 测试执行 / T2 轮次复核）
	caseTables := []struct {
		table, typ, ownerType string
	}{
		{"whitebox_demos", "demo", "whitebox_demo"},
		{"blackbox_cases", "blackbox", "blackbox_case"},
		{"graybox_cases", "graybox", "graybox_case"},
	}
	// T2 轮次待复核子查询（从 fix_rounds 待复核集反查 owner，替代全量扫 12 万用例行逐行 EXISTS；owner_id 非空语义等价）
	latestReviewRoundSub := func(ownerType string) string {
		return ` (SELECT r.owner_id FROM fix_rounds r WHERE r.owner_type='` + ownerType + `' AND r.deleted_at IS NULL AND r.status='待测试复核'
			AND r.round_no=(SELECT MAX(r2.round_no) FROM fix_rounds r2 WHERE r2.owner_type=r.owner_type AND r2.owner_id=r.owner_id AND r2.deleted_at IS NULL))`
	}
	for _, ct := range caseTables {
		base := ` FROM ` + ct.table + ` t JOIN scan_batches b ON b.id=t.batch_id AND b.deleted_at IS NULL WHERE t.deleted_at IS NULL`
		sel := `SELECT t.id, t.case_key, t.batch_id, b.library_id` + base
		// T1 用例待执行（测试；含撤销确认后的字面量「待测试」，与工作台同口径）
		cT, aT := sideFilter("b.library_id", selTestLibs)
		if err := scan(sel+` AND COALESCE(t.test_result,'') IN ('','待测试')`+cT, "T1", "case", testOf,
			func(id, key, _, _ string) (string, string) {
				return "用例 " + key + " 待执行", "#/case/" + ct.typ + "/" + id
			}, aT...); err != nil {
			return nil, err
		}
		// D3 测试已执行、开发确认待办（「待测试」=撤销未执行，不算已执行）
		cD, aD := sideFilter("b.library_id", selDevLibs)
		if err := scan(sel+` AND COALESCE(t.test_result,'') NOT IN ('','待测试') AND COALESCE(t.dev_confirm_type,'')=''`+cD, "D3", "case", devOf,
			func(id, key, _, _ string) (string, string) {
				return "用例 " + key + " 待开发确认", "#/case/" + ct.typ + "/" + id
			}, aD...); err != nil {
			return nil, err
		}
		// T2 最新修复轮次待复核（测试；轮次挂在用例上）
		if err := scan(sel+` AND t.id IN`+latestReviewRoundSub(ct.ownerType)+cT,
			"T2", "case", testOf,
			func(id, key, _, _ string) (string, string) {
				return "用例 " + key + " 修复轮次待复核", "#/case/" + ct.typ + "/" + id + "/fix"
			}, aT...); err != nil {
			return nil, err
		}
	}
	// T2 问题上的轮次待复核
	cTF, aTF := sideFilter("b.library_id", selTestLibs)
	if err := scan(`SELECT f.id, f.finding_key, f.batch_id, b.library_id FROM whitebox_findings f
		JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL
		WHERE f.deleted_at IS NULL AND f.id IN`+latestReviewRoundSub("whitebox_finding")+cTF,
		"T2", "finding", testOf,
		func(id, key, _, _ string) (string, string) {
			return "问题 " + key + " 修复轮次待复核", "#/issue/" + id + "/fix"
		}, aTF...); err != nil {
		return nil, err
	}

	// D4 修复组待确认（开发；PR 组天然无 commit，不算空组）
	cD4, aD4 := sideFilter("g.library_id", selDevLibs)
	if err := scan(`SELECT g.id, g.title, '', g.library_id FROM fix_groups g
		WHERE g.deleted_at IS NULL AND COALESCE(g.dev_confirmed_by,'')=''
		AND (g.source='pr' OR EXISTS (SELECT 1 FROM fix_commits c WHERE c.fix_group_id=g.id AND c.deleted_at IS NULL))`+cD4,
		"D4", "fix_group", devOf,
		func(id, title, _, _ string) (string, string) {
			return "修复组待确认：" + title, "#/fixgroup/" + id
		}, aD4...); err != nil {
		return nil, err
	}

	// R1 PR 待评审（评审人，未指派归 admin）
	cR1, aR1 := sideFilter("p.library_id", selRevLibs)
	if err := scan(`SELECT p.id, COALESCE(NULLIF(p.pr_title,''),p.pr_url), '', p.library_id FROM upstream_prs p
		WHERE p.deleted_at IS NULL AND p.status='评审中' AND p.library_id IN (SELECT id FROM libraries WHERE deleted_at IS NULL)`+cR1, "R1", "pr", r1Pick,
		func(id, title, _, libID string) (string, string) {
			// 跳到 PR 列表并带筛选：本库 + 状态评审中；已指派评审人的库再加「评审人=我」
			// （兜底给 admin 的库评审人字段为空，若也按我筛会一条都看不到）
			link := "#/prs?lib=" + libID + "&st=评审中"
			if l := libs[libID]; l != nil && a.resolve(l.reviewer) != "" {
				link += "&rev=me"
			}
			return "PR 待评审：" + title, link
		}, aR1...); err != nil {
		return nil, err
	}

	// D2/D5/D6：有效问题的链式综合状态派生（与详情/漏斗同一状态机，不另造口径）
	cD2, aD2 := sideFilter("b.library_id", selDevLibs)
	frows, err := s.DB.QueryContext(ctx, `SELECT f.id, f.finding_key, f.batch_id, b.library_id
		FROM whitebox_findings f JOIN scan_batches b ON b.id=f.batch_id AND b.deleted_at IS NULL
		WHERE f.deleted_at IS NULL AND f.dev_verdict='是问题'`+cD2, aD2...)
	if err != nil {
		return nil, err
	}
	type vf struct{ id, key, batchID, libID string }
	var vfinds []vf
	for frows.Next() {
		var f vf
		if err := frows.Scan(&f.id, &f.key, &f.batchID, &f.libID); err != nil {
			frows.Close()
			return nil, err
		}
		vfinds = append(vfinds, f)
	}
	frows.Close()
	// 单用户路径只为该用户的有效问题加载链数据（loadChainsBatch 对空切片会当全量，需单独防空）。
	var chainIDs []string
	for _, f := range vfinds {
		chainIDs = append(chainIDs, f.id)
	}
	chains := map[string]*findingChain{}
	if onlyUser == "" || len(chainIDs) > 0 {
		chains, err = s.loadChainsBatch(ctx, chainIDs)
		if err != nil {
			return nil, err
		}
	}
	for _, f := range vfinds {
		c := chains[f.id]
		if c == nil {
			continue
		}
		st := deriveFindingStatus("是问题", c.GroupStatuses, c.VerifyTotal, c.VerifyPass, c.LatestPRStatus, c.LatestUpstreamRes, c.LatestRound)
		switch {
		case c.LatestRound == "修复失败" && st == "修复中":
			add("D5", devOf(f.libID), f.libID, f.batchID, "finding", f.id, "问题 "+f.key+" 复核失败，需重新修复", "#/issue/"+f.id+"/fix")
		case c.LatestUpstreamRes == "不通过" && st == "修复中":
			add("D6", devOf(f.libID), f.libID, f.batchID, "finding", f.id, "问题 "+f.key+" 原库测试不通过，已回退", "#/issue/"+f.id+"/fix")
		case st == "待修复" && c.LatestRound == "":
			add("D2", devOf(f.libID), f.libID, f.batchID, "finding", f.id, "问题 "+f.key+" 已确认，待登记修复（轮次/修复组）", "#/issue/"+f.id+"/fix")
		}
	}

	// R2 账号申请待审批（供应商申请→本方管理员，平台方申请→admin）
	arRows, err := s.DB.QueryContext(ctx, `SELECT id, username, org, COALESCE(vendor_id,'') FROM account_requests WHERE status='pending'`)
	if err != nil {
		return nil, err
	}
	defer arRows.Close()
	for arRows.Next() {
		var id, uname, org, vid string
		if err := arRows.Scan(&id, &uname, &org, &vid); err != nil {
			return nil, err
		}
		users, link := a.admins, "#/accounts"
		if org == "vendor" {
			users, link = a.vendorAdmins[vid], "#/vacct"
		}
		add("R2", users, "", "", "account_request", id, "账号申请待审批："+uname, link)
	}
	if err := arRows.Err(); err != nil {
		return nil, err
	}

	// F1/F2 验收反馈：待复核仅归平台验收人（无匹配归 admin）；
	// 待补充优先最近发言的供应商作者，失联时按角色归库 dev/test 责任人，最后归本方管理员。
	fbRows, err := s.DB.QueryContext(ctx, `SELECT t.id,t.library_id,t.status,t.acceptance_issue_id,
		COALESCE((SELECT m.author FROM feedback_messages m JOIN users u ON u.username=m.author AND u.org='vendor'
			WHERE m.thread_id=t.id AND m.deleted_at IS NULL ORDER BY m.created_at DESC,m.id DESC LIMIT 1),''),
		COALESCE((SELECT m.author_role FROM feedback_messages m JOIN users u ON u.username=m.author AND u.org='vendor'
			WHERE m.thread_id=t.id AND m.deleted_at IS NULL ORDER BY m.created_at DESC,m.id DESC LIMIT 1),'')
		FROM feedback_threads t WHERE t.deleted_at IS NULL AND t.status IN ('待复核','待供应商反馈')`)
	if err != nil {
		return nil, err
	}
	defer fbRows.Close()
	for fbRows.Next() {
		var id, libID, status, issueID, supplier, supplierRole string
		if err := fbRows.Scan(&id, &libID, &status, &issueID, &supplier, &supplierRole); err != nil {
			return nil, err
		}
		link := "#/acceptance/" + libID
		if issueID != "" {
			link += "/issues/" + issueID
		}
		if status == "待复核" {
			users := a.admins
			// 每次计算都读当前库验收人，改派后历史反馈也跟随新验收人，不看创建时快照。
			var owner string
			if l := libs[libID]; l != nil {
				owner = l.accActual
				if l.accAssignee != "" {
					owner = l.accAssignee
				}
			}
			if u := a.resolveReviewer(owner); u != "" {
				users = []string{u}
			}
			add("F1", users, libID, "", "feedback_thread", id, "验收反馈待复核", link)
		} else {
			var users []string
			if u := a.resolve(supplier); u != "" {
				users = []string{u}
			} else if l := libs[libID]; l != nil {
				owner := l.dev
				if supplierRole == "test" {
					owner = l.test
				}
				if u := a.resolve(owner); u != "" {
					users = []string{u}
				} else {
					users = a.vendorAdmins[l.vendorID]
				}
			}
			add("F2", users, libID, "", "feedback_thread", id, "验收反馈待补充", link)
		}
	}
	return out, fbRows.Err()
}

// CountOpenTodos 当前账号 open 待办数（侧栏/铃铛气泡）。
func (s *Store) CountOpenTodos(ctx context.Context, username string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM todo_items WHERE username=? AND status='open'`, username).Scan(&n)
	return n, err
}

// TodoFilter 待办列表筛选（username 由 API 强制为当前账号）。
type TodoFilter struct {
	Username  string
	Status    string // open/resolved，默认 open
	Type      string
	LibraryID string
	From, To  int64 // first_seen_at 区间（可选）
	Page      int
	PageSize  int
}

// ListTodos 待办列表（默认回退类 D5/D6 优先，其余按欠账时长降序）。
func (s *Store) ListTodos(ctx context.Context, f TodoFilter) ([]TodoItem, int, error) {
	if f.Status == "" {
		f.Status = "open"
	}
	if f.Page <= 0 {
		f.Page = 1
	}
	if f.PageSize <= 0 || f.PageSize > 500 {
		f.PageSize = 50
	}
	args := []any{f.Username, f.Status}
	cond := ` WHERE t.username=? AND t.status=?`
	if f.Type != "" {
		cond += ` AND t.type=?`
		args = append(args, f.Type)
	}
	if f.LibraryID != "" {
		cond += ` AND t.library_id=?`
		args = append(args, f.LibraryID)
	}
	if f.From > 0 {
		cond += ` AND t.first_seen_at>=?`
		args = append(args, f.From)
	}
	if f.To > 0 {
		cond += ` AND t.first_seen_at<?`
		args = append(args, f.To)
	}
	var total int
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM todo_items t`+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	order := `CASE WHEN t.status='open' AND t.type IN ('D5','D6') THEN 0 ELSE 1 END, t.first_seen_at ASC`
	if f.Status == "resolved" {
		order = `t.resolved_at DESC` // 已消除留痕按消除时间倒序
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT t.id,t.type,t.username,COALESCE(t.library_id,''),COALESCE(l.name,''),
		COALESCE(t.batch_id,''),t.object_type,t.object_id,t.title,t.link,t.first_seen_at,t.last_seen_at,
		t.status,COALESCE(t.resolved_at,0),COALESCE(t.resolve_kind,'')
		FROM todo_items t LEFT JOIN libraries l ON l.id=t.library_id`+cond+`
		ORDER BY `+order+`
		LIMIT ? OFFSET ?`, append(args, f.PageSize, (f.Page-1)*f.PageSize)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []TodoItem{}
	for rows.Next() {
		var it TodoItem
		if err := rows.Scan(&it.ID, &it.Type, &it.Username, &it.LibraryID, &it.LibraryName, &it.BatchID,
			&it.ObjectType, &it.ObjectID, &it.Title, &it.Link, &it.FirstSeenAt, &it.LastSeenAt,
			&it.Status, &it.ResolvedAt, &it.ResolveKind); err != nil {
			return nil, 0, err
		}
		out = append(out, it)
	}
	return out, total, rows.Err()
}

// TodoSummary 待办页分组聚合：按类型 / 按库（open 口径）。
// 日期分组由前端本地时区计算（评审 R2 修复：服务端/浏览器时区不一致会让临界时段条目整组消失）；
// 今日统计用调用方传入的 dayStart（浏览器本地零点 Unix 秒，0=服务器本地零点兜底）。
type TodoSummary struct {
	ByType    map[string]int `json:"by_type"`
	ByLibrary map[string]int `json:"by_library"` // library_id → 数（名字前端映射）
	OpenTotal int            `json:"open_total"`
	TodayNew  int            `json:"today_new"`  // 今日新增（first_seen_at>=dayStart）
	TodayDone int            `json:"today_done"` // 今日自动消除
}

func (s *Store) TodoSummary(ctx context.Context, username string, dayStart int64) (*TodoSummary, error) {
	sm := &TodoSummary{ByType: map[string]int{}, ByLibrary: map[string]int{}}
	if dayStart <= 0 {
		now := time.Now()
		dayStart = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Unix()
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT type, COALESCE(library_id,''), first_seen_at FROM todo_items WHERE username=? AND status='open'`, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var typ, lib string
		var fs int64
		if err := rows.Scan(&typ, &lib, &fs); err != nil {
			return nil, err
		}
		sm.ByType[typ]++
		sm.ByLibrary[lib]++
		sm.OpenTotal++
		if fs >= dayStart {
			sm.TodayNew++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM todo_items WHERE username=? AND status='resolved' AND resolved_at>=?`, username, dayStart).Scan(&sm.TodayDone); err != nil {
		return nil, err
	}
	return sm, nil
}

// TodoTypeNames 待办类型中文名（前端分组标题/筛选选项）。
var TodoTypeNames = map[string]string{
	"D1": "白盒问题待确认", "D2": "修复未启动", "D3": "用例开发确认", "D4": "修复组待确认",
	"D5": "复核失败需重修", "D6": "原库回退需重修",
	"T1": "用例待执行", "T2": "修复轮次待复核", "T3": "验证测试集待验证",
	"R1": "PR 待评审", "R2": "账号申请待审批", "R3": "新库待确认",
	"A1": "待指派责任人",
	"F1": "验收反馈待复核", "F2": "验收反馈待补充",
}
