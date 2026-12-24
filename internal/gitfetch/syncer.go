// 同步调度器：定时/手动遍历已登记库与批次，拉 mirror、识别修复 commit 入库。
// 产物解析由 ParseBatch 钩子注入（internal/parser 实现后装配），nil 时跳过。
package gitfetch

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"scanfix/internal/store"
)

// Syncer 同步调度器。全量可按并发上限多库并行；手动单库和多选批量任务全局串行。
type Syncer struct {
	st              *store.Store
	gm              *Manager
	interval        time.Duration
	roundTimeout    time.Duration // 单轮全量预算（超时未跑完的批次标 context deadline exceeded）
	concurrency     int
	excludePrefixes []string
	excludeAuthors  []string
	authorWhitelist []string
	allBranches     bool
	commitScan      bool // 老 B 仓 commit 扫描建组（spec D4，默认关，PR 驱动替代）

	// ParseBatch 产物解析钩子（item 2 装配）：在批次 head 变化后调用。
	ParseBatch func(ctx context.Context, m *Mirror, b store.ScanBatch) error

	// AggregateCommit 修复 commit 归组钩子（item 3 装配）：返回是否新插入；
	// nil 时退化为「一 commit 一组」朴素策略。
	AggregateCommit func(ctx context.Context, lib store.Library, b store.ScanBatch, in store.FixCommitInput) (bool, error)

	// AfterParse 解析后处理钩子，nil 跳过。
	AfterParse func(ctx context.Context, b store.ScanBatch) error

	// DiscoverBatches 全量同步库批次完成后、AfterSync 前执行的自动发现钩子，返回新登记批次涉及的库 ID（供当轮补同步）。nil 跳过。
	// 放在存量库同步之后是因为对已登记库的分支发现读本地 mirror refs，需先经库同步 m.Update 拉到最新分支。
	DiscoverBatches func(ctx context.Context) ([]string, error)

	// AfterSync 全量同步末尾钩子（PR 自动拉取等），nil 跳过。
	AfterSync func(ctx context.Context)

	running      atomic.Bool
	taskMu       sync.Mutex // 全量与单库任务的启动门：两类任务不能并发启动
	libRunning   sync.Map   // library_id → struct{}：手动单库任务互斥，完成/超时后释放
	mu           sync.Mutex
	lastRunAt    int64
	lastErr      string
	dailyTime    string // 每天定点调度（HH:MM；非空取代 interval 周期）
	libraryBatch *LibraryBatchStatus
}

// NewSyncer 创建同步调度器。roundTimeout<=0 时默认 2 小时（300+ 库全量一轮远超原 30min）。
func NewSyncer(st *store.Store, gm *Manager, interval time.Duration, roundTimeout time.Duration, concurrency int, excludePrefixes, excludeAuthors, authorWhitelist string, allBranches, commitScan bool) *Syncer {
	if concurrency <= 0 {
		concurrency = 1
	}
	if roundTimeout <= 0 {
		roundTimeout = 2 * time.Hour
	}
	prefixes := []string{}
	for _, p := range strings.Split(excludePrefixes, ",") {
		if p = strings.TrimSpace(p); p != "" {
			prefixes = append(prefixes, p)
		}
	}
	authors := []string{}
	for _, a := range strings.Split(excludeAuthors, ",") {
		if a = strings.TrimSpace(a); a != "" {
			authors = append(authors, a)
		}
	}
	whitelist := []string{}
	for _, w := range strings.Split(authorWhitelist, ",") {
		if w = strings.TrimSpace(w); w != "" {
			whitelist = append(whitelist, w)
		}
	}
	return &Syncer{st: st, gm: gm, interval: interval, roundTimeout: roundTimeout, concurrency: concurrency,
		excludePrefixes: prefixes, excludeAuthors: authors, authorWhitelist: whitelist, allBranches: allBranches, commitScan: commitScan}
}

// Status 同步器运行状态。
type Status struct {
	Running   bool   `json:"running"`
	Interval  string `json:"interval"`
	LastRunAt int64  `json:"last_run_at"`
	LastError string `json:"last_error"`
}

// LibraryBatchResult 一次批量手动同步中单个库的结果。
type LibraryBatchResult struct {
	LibraryID string `json:"library_id"`
	Name      string `json:"name"`
	Status    string `json:"status"` // ok / failed
	Error     string `json:"error,omitempty"`
}

// LibraryBatchStatus 批量手动同步的进度；任务结束后保留最近一次结果供页面刷新读取。
type LibraryBatchStatus struct {
	Running        bool                 `json:"running"`
	Total          int                  `json:"total"`
	Completed      int                  `json:"completed"`
	Succeeded      int                  `json:"succeeded"`
	Failed         int                  `json:"failed"`
	CurrentLibrary string               `json:"current_library,omitempty"`
	Results        []LibraryBatchResult `json:"results,omitempty"`
}

// Status 当前状态快照。
func (s *Syncer) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Status{Running: s.running.Load(), Interval: s.interval.String(), LastRunAt: s.lastRunAt, LastError: s.lastErr}
}

// LibraryBatchStatus 当前或最近一次批量手动同步的快照，结果切片复制避免并发读写。
func (s *Syncer) LibraryBatchStatus() LibraryBatchStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.libraryBatch == nil {
		return LibraryBatchStatus{}
	}
	out := *s.libraryBatch
	out.Results = append([]LibraryBatchResult(nil), s.libraryBatch.Results...)
	return out
}

// PurgeMirror 删除库的 mirror 物理目录（admin 删库时调用，凭证卫生的一部分）。
func (s *Syncer) PurgeMirror(libName string) error { return s.gm.Purge(libName) }

// SetDailyTime 设置每天定点调度（HH:MM，本地时间；非法值忽略保持 interval 周期）。
func (s *Syncer) SetDailyTime(t string) { s.dailyTime = t }

// Start 定时循环（interval<=0 且未设定点时只响应手动触发）。随 ctx 退出。
// dailyTime 非空（HH:MM）时每天定点触发一轮——库稳定后降低同步频率用（2026-10-20 用户定）。
func (s *Syncer) Start(ctx context.Context) {
	if hm := strings.TrimSpace(s.dailyTime); hm != "" {
		var hh, mm int
		if _, err := fmt.Sscanf(hm, "%d:%d", &hh, &mm); err != nil || hh > 23 || mm > 59 {
			slog.Error("daily_time 配置非法，回退 interval 周期", "daily_time", s.dailyTime)
		} else {
			go s.dailyLoop(ctx, hh, mm)
			return
		}
	}
	if s.interval <= 0 {
		return
	}
	go func() {
		t := time.NewTicker(s.interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.RunAsync()
			}
		}
	}()
}

// dailyLoop 每天 hh:mm（本地时间）触发一轮全量同步。
func (s *Syncer) dailyLoop(ctx context.Context, hh, mm int) {
	for {
		now := time.Now()
		next := time.Date(now.Year(), now.Month(), now.Day(), hh, mm, 0, 0, now.Location())
		if !next.After(now) {
			next = next.Add(24 * time.Hour)
		}
		slog.Info("定点同步调度", "next_run", next.Format("2006-01-02 15:04:05"))
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
			s.RunAsync()
		}
	}
}

// RunAsync 异步触发一轮全量同步；全量或任一手动单库任务在跑时返回 false。
func (s *Syncer) RunAsync() bool {
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	if s.librarySyncRunning() || !s.running.CompareAndSwap(false, true) {
		return false
	}
	go func() {
		defer s.running.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), s.roundTimeout)
		defer cancel()
		err := s.RunOnce(ctx)
		s.mu.Lock()
		s.lastRunAt = time.Now().Unix()
		if err != nil {
			s.lastErr = err.Error()
		} else {
			s.lastErr = ""
		}
		s.mu.Unlock()
	}()
	return true
}

// librarySyncRunning 是否有手动单库任务；调用方持 taskMu 时与其他启动路径互斥。
func (s *Syncer) librarySyncRunning() bool {
	running := false
	s.libRunning.Range(func(_, _ any) bool {
		running = true
		return false
	})
	return running
}

// RunLibraryAsync 异步触发手动单库同步；全量或任一手动单库任务在跑时返回 false。
// 手动单库全局串行，避免多个 force 重解析任务把 SQLite 单写连接打满（生产曾因此阻塞业务写入）。
// 与全量同步共用 roundTimeout，避免 goroutine 与批次 syncing 状态永久悬挂。
func (s *Syncer) RunLibraryAsync(lib store.Library) bool {
	return s.runLibraryAsync(lib, s.SyncLibrary)
}

func (s *Syncer) runLibraryAsync(lib store.Library, run func(context.Context, store.Library) error) bool {
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	if s.running.Load() || s.librarySyncRunning() {
		return false
	}
	if _, loaded := s.libRunning.LoadOrStore(lib.ID, struct{}{}); loaded {
		return false
	}
	go func() {
		defer s.libRunning.Delete(lib.ID)
		ctx, cancel := context.WithTimeout(context.Background(), s.roundTimeout)
		defer cancel()
		if err := run(ctx, lib); err != nil {
			slog.Error("单库同步失败", "library", lib.Name, "err", err.Error())
		}
	}()
	return true
}

// RunLibrariesAsync 异步触发多选库批量同步：同一任务内逐库串行，单库失败继续后续。
// 全量、单库和其他批量任务均互斥，避免前端并发触发多个 force 重解析打满 SQLite 写锁。
func (s *Syncer) RunLibrariesAsync(libs []store.Library) bool {
	return s.runLibrariesAsync(libs, s.SyncLibrary)
}

func (s *Syncer) runLibrariesAsync(libs []store.Library, run func(context.Context, store.Library) error) bool {
	if len(libs) == 0 {
		return false
	}
	// 调用方和这里都去重：API 去重决定 total，底层去重保证互斥锁和任务数一致。
	uniq := make([]store.Library, 0, len(libs))
	seen := map[string]bool{}
	for _, lib := range libs {
		if lib.ID == "" || seen[lib.ID] {
			continue
		}
		seen[lib.ID] = true
		uniq = append(uniq, lib)
	}
	if len(uniq) == 0 {
		return false
	}
	s.taskMu.Lock()
	defer s.taskMu.Unlock()
	if s.running.Load() || s.librarySyncRunning() {
		return false
	}
	for _, lib := range uniq {
		s.libRunning.Store(lib.ID, struct{}{})
	}
	st := &LibraryBatchStatus{Running: true, Total: len(uniq), Results: make([]LibraryBatchResult, 0, len(uniq))}
	s.mu.Lock()
	s.libraryBatch = st
	s.mu.Unlock()
	go func() {
		defer func() {
			for _, lib := range uniq {
				s.libRunning.Delete(lib.ID)
			}
		}()
		for _, lib := range uniq {
			s.mu.Lock()
			st.CurrentLibrary = lib.Name
			s.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), s.roundTimeout)
			err := run(ctx, lib)
			cancel()
			res := LibraryBatchResult{LibraryID: lib.ID, Name: lib.Name, Status: "ok"}
			if err != nil {
				res.Status = "failed"
				res.Error = err.Error()
				slog.Error("批量同步单库失败", "library", lib.Name, "err", err.Error())
			}
			s.mu.Lock()
			st.Results = append(st.Results, res)
			st.Completed++
			if res.Status == "ok" {
				st.Succeeded++
			} else {
				st.Failed++
			}
			s.mu.Unlock()
		}
		s.mu.Lock()
		st.Running = false
		st.CurrentLibrary = ""
		s.mu.Unlock()
	}()
	return true
}

// RunOnce 同步全部库（并发上限内并行，库内批次串行）。
func (s *Syncer) RunOnce(ctx context.Context) error {
	libs, err := s.st.ListLibraries(ctx, store.LibScope{})
	if err != nil {
		return err
	}
	sem := make(chan struct{}, s.concurrency)
	var wg sync.WaitGroup
	var errMu sync.Mutex
	errs := []string{}
	for _, lib := range libs {
		select {
		case <-ctx.Done():
			wg.Wait()
			return ctx.Err()
		default:
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(lib store.Library) {
			defer wg.Done()
			defer func() { <-sem }()
			if err := s.syncLibrary(ctx, lib, false); err != nil {
				slog.Error("同步库失败", "library", lib.Name, "err", err.Error())
				errMu.Lock()
				errs = append(errs, lib.Name+": "+err.Error())
				errMu.Unlock()
			}
		}(lib)
	}
	wg.Wait()
	// 自动发现与补同步放在存量库同步之后：此时各库 mirror 已更新能发现新推分支；存量库已完成本轮同步，不被发现慢拖累。
	if s.DiscoverBatches != nil && ctx.Err() == nil {
		dctx, cancel := context.WithTimeout(ctx, discoverSyncBudget)
		libIDs, derr := s.DiscoverBatches(dctx)
		cancel()
		if derr != nil {
			slog.Error("自动发现失败", "err", derr.Error())
		}
		// 即使发现中途超时/报错，已登记成功的部分新批次（若父轮预算仍够）也一并补同步。
		if len(libIDs) > 0 {
			s.syncPendingInLibs(ctx, libIDs, &errMu, &errs)
		}
	}
	if s.AfterSync != nil && ctx.Err() == nil {
		s.AfterSync(ctx)
	}
	if len(errs) > 0 {
		return fmt.Errorf("%d 个库同步失败（如 %s）", len(errs), errs[0])
	}
	return nil
}

// discoverSyncBudget 自动发现子超时上限（测试可缩小）：隔离 GitCode API 慢/卡，确保不挤掉后续补同步与 AfterSync。
var discoverSyncBudget = 10 * time.Minute

// syncPendingInLibs 对自动发现涉及库里的「pending 待首同步批次」逐个走 syncBatch 补同步。
// 只同步 pending 批次（不碰老 ok 批次不连坐、不重跑首轮已失败批次），mirror 直接复用主轮刚更新的（新库 Ensure 克隆），
// 不再二次 m.Update。使用外层父 ctx，轮预算不足时及时停止，残余批次下轮自然重试。
func (s *Syncer) syncPendingInLibs(ctx context.Context, libIDs []string, errMu *sync.Mutex, errs *[]string) {
	seen := map[string]bool{}
	uniq := []string{}
	for _, id := range libIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			uniq = append(uniq, id)
		}
	}
	for _, lid := range uniq {
		if ctx.Err() != nil {
			return
		}
		lib, err := s.st.GetLibrary(ctx, lid)
		if err != nil || lib == nil {
			continue // 已删或不存在的库跳过
		}
		batches, err := s.st.ListBatches(ctx, lid)
		if err != nil || len(batches) == 0 {
			continue
		}
		pend := make([]store.ScanBatch, 0, len(batches))
		for _, b := range batches {
			if b.SyncStatus == "pending" {
				pend = append(pend, b)
			}
		}
		if len(pend) == 0 {
			continue
		}
		m, err := s.gm.Ensure(ctx, lib.MirrorName(), lib.PrivateRepoURL)
		if err != nil {
			slog.Error("新批次补同步准备 mirror 失败", "library", lib.Name, "err", err.Error())
			s.failBatches(ctx, pend, err) // 只标这批 pending 批次失败，绝不连坐老批次
			errMu.Lock()
			*errs = append(*errs, lib.Name+"(新批次补同步): "+err.Error())
			errMu.Unlock()
			continue
		}
		effWl := s.effectiveAuthorWhitelist(ctx, *lib)
		for _, b := range pend {
			if ctx.Err() != nil {
				return
			}
			s.syncBatch(ctx, *lib, m, b, effWl, false)
		}
	}
}

// effectiveAuthorWhitelist 本库有效修复作者白名单（权限设计 §10，按库归属取并集）：
// 全局 config 名册 ∪（库已分配给供应商时）该供应商人员名册（git author / GitCode login）。
// 未分配库=仅全局名册；名册查询失败退回全局名册不阻断同步。
func (s *Syncer) effectiveAuthorWhitelist(ctx context.Context, lib store.Library) []string {
	if lib.VendorID == "" {
		return s.authorWhitelist
	}
	keys, err := s.st.VendorAliasKeys(ctx, lib.VendorID)
	if err != nil || len(keys) == 0 {
		return s.authorWhitelist
	}
	seen := map[string]bool{}
	out := []string{}
	for _, w := range append(append([]string{}, s.authorWhitelist...), keys...) {
		w = strings.ToLower(strings.TrimSpace(w))
		if w != "" && !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}

// SyncLibrary 手动单库同步（API 触发）：force=true——即使 head 未变也强制重解析产物
// （解析器升级/数据修复后需要全量重刷的场景走这里）。
func (s *Syncer) SyncLibrary(ctx context.Context, lib store.Library) error {
	return s.syncLibrary(ctx, lib, true)
}

// syncLibrary 同步一个库：确保 mirror、拉取、逐批次处理。force=false（定时轮）时
// head 未变且上次成功的批次跳过重解析——这是全量轮时长的主控开关（300+ 库全量重解析曾超 1h）。
func (s *Syncer) syncLibrary(ctx context.Context, lib store.Library, force bool) error {
	batches, err := s.st.ListBatches(ctx, lib.ID)
	if err != nil {
		return err
	}
	if len(batches) == 0 {
		return nil
	}
	effWl := s.effectiveAuthorWhitelist(ctx, lib)
	m, err := s.gm.Ensure(ctx, lib.MirrorName(), lib.PrivateRepoURL)
	if err != nil {
		return s.failBatches(ctx, batches, err)
	}
	if err := m.Update(ctx, s.gm); err != nil {
		return s.failBatches(ctx, batches, err)
	}
	for _, b := range batches {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		s.syncBatch(ctx, lib, m, b, effWl, force)
	}
	// 全分支增量收集（修复分支 fix_*、版本基分支直推的修复）
	if s.allBranches && s.commitScan {
		if err := s.syncAllBranches(ctx, lib, m, batches, effWl); err != nil {
			slog.Error("全分支增量收集失败", "library", lib.Name, "err", err.Error())
		}
	}
	// 作者白名单非空：清理存量非白名单作者的 commit（空组随之软删）
	if len(effWl) > 0 {
		if n, g, err := s.st.CleanupFixCommitsNotInWhitelist(ctx, lib.ID, effWl); err == nil && (n > 0 || g > 0) {
			slog.Info("清理非白名单修复 commit", "library", lib.Name, "commits", n, "groups", g)
		}
	}
	return nil
}

// syncAllBranches 收集「登记扫描分支之外的所有分支」在批次基线时间之后的增量 commit。
// 覆盖：fix_* 修复分支（PR 创建前推的 commit 也能收到）、版本基分支（0.82/master 等直推的修复）。
func (s *Syncer) syncAllBranches(ctx context.Context, lib store.Library, m *Mirror, batches []store.ScanBatch, effWl []string) error {
	registered := []string{}
	var cutoff int64
	for _, b := range batches {
		registered = append(registered, b.BranchName)
		if b.BaselineSHA != "" {
			if t, err := m.CommitTime(ctx, s.gm, b.BaselineSHA); err == nil && (cutoff == 0 || t < cutoff) {
				cutoff = t
			}
		}
	}
	if cutoff == 0 {
		for _, b := range batches {
			if cutoff == 0 || (b.CreatedAt > 0 && b.CreatedAt < cutoff) {
				cutoff = b.CreatedAt
			}
		}
	}
	if cutoff == 0 {
		return nil
	}
	branches, err := m.ListBranches(ctx, s.gm)
	if err != nil {
		return err
	}
	isRegistered := map[string]bool{}
	for _, r := range registered {
		isRegistered[r] = true
	}
	newFix := 0
	for _, br := range branches {
		if isRegistered[br] {
			continue
		}
		commits, err := m.NewCommitsOnBranchSince(ctx, s.gm, br, cutoff, registered)
		if err != nil {
			slog.Warn("分支增量收集失败，跳过", "library", lib.Name, "branch", br, "err", err.Error())
			continue
		}
		for _, c := range commits {
			if !IsFixCommitWithWhitelist(c, s.excludePrefixes, s.excludeAuthors, effWl) {
				continue
			}
			// 全库去重（同一 commit 可能被多个分支包含，或已在扫描分支收过）
			exists, err := s.st.SHAExistsInLibrary(ctx, lib.ID, c.SHA)
			if err != nil {
				return err
			}
			if exists {
				continue
			}
			batchID := matchBatchForBranch(batches, br)
			in := store.FixCommitInput{
				SHA: c.SHA, AuthorName: c.AuthorName, AuthorEmail: c.AuthorEmail,
				Message: c.Subject, CommittedAt: c.CommittedAt, Files: c.Files, DiffStat: c.DiffStat,
			}
			var created bool
			if s.AggregateCommit != nil {
				b := findBatch(batches, batchID)
				created, err = s.AggregateCommit(ctx, lib, b, in)
			} else {
				created, err = s.st.AddFixCommit(ctx, lib.ID, batchID, "", in)
			}
			if err != nil {
				slog.Error("全分支 commit 入库失败", "library", lib.Name, "branch", br, "sha", c.SHA, "err", err.Error())
				continue
			}
			if created {
				newFix++
				slog.Info("全分支修复 commit 入池", "library", lib.Name, "branch", br, "sha", short(c.SHA), "msg", c.Subject)
			}
		}
	}
	if newFix > 0 {
		slog.Info("全分支增量收集完成", "library", lib.Name, "new_fix_commits", newFix)
	}
	return nil
}

// matchBatchForBranch 分支归属批次：分支名含批次框架版本（如 fix_0.72 → 0.72 批次），否则取最早登记批次。
func matchBatchForBranch(batches []store.ScanBatch, branch string) string {
	for _, b := range batches {
		if b.FrameworkVersion != "" && strings.Contains(branch, b.FrameworkVersion) {
			return b.ID
		}
	}
	if len(batches) > 0 {
		return batches[0].ID
	}
	return ""
}

// findBatch 按 ID 取批次。
func findBatch(batches []store.ScanBatch, id string) store.ScanBatch {
	for _, b := range batches {
		if b.ID == id {
			return b
		}
	}
	return store.ScanBatch{ID: id}
}

// detectProductPath 多包仓（monorepo）产物路径探测：
// 根有 .ohos-scan → ""（单包仓）；否则在顶层目录和 packages/ 子目录中找含 .ohos-scan 的包目录，
// 优先选目录名出现在分支名里的（br_share_plus-v12.0.1_ohos_0907 → packages/share_plus、
// master_GSYVideoPlayer_0910 → GSYVideoPlayer）。返回不带尾斜杠的前缀，探测不到返回 ""。
func (s *Syncer) detectProductPath(ctx context.Context, m *Mirror, branch string) string {
	hasScan := func(prefix string) bool {
		files, err := m.LsTree(ctx, s.gm, branch, prefix+"/.ohos-scan")
		return err == nil && len(files) > 0
	}
	// 仓根有产物 → 单包仓，空前缀
	if files, err := m.LsTree(ctx, s.gm, branch, ".ohos-scan"); err == nil && len(files) > 0 {
		return ""
	}
	tops, err := m.LsTreeDirs(ctx, s.gm, branch, "")
	if err != nil {
		return ""
	}
	cands := []string{}
	for _, d := range tops {
		if strings.HasPrefix(d, ".") {
			continue
		}
		if d == "packages" {
			continue // 子目录单独展开
		}
		cands = append(cands, d)
	}
	subs, err := m.LsTreeDirs(ctx, s.gm, branch, "packages")
	if err == nil {
		// ls-tree -- packages/ 返回的子项已带 packages/ 前缀，直接用
		cands = append(cands, subs...)
	}
	// 两遍：先选目录名出现在分支名中的，再选任意含产物的
	branchLow := strings.ToLower(branch)
	for _, prefer := range []bool{true, false} {
		for _, c := range cands {
			name := c[strings.LastIndex(c, "/")+1:]
			if prefer != strings.Contains(branchLow, strings.ToLower(name)) {
				continue
			}
			if hasScan(c) {
				return c
			}
		}
	}
	return ""
}

func (s *Syncer) failBatches(ctx context.Context, batches []store.ScanBatch, err error) error {
	ids := make([]string, 0, len(batches))
	for _, b := range batches {
		ids = append(ids, b.ID)
	}
	wctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if e := s.st.FailBatches(wctx, ids, err); e != nil {
		slog.Error("批量标记同步失败落库失败", "count", len(ids), "err", e.Error())
	}
	return err
}

// syncBatch 同步单批次：检测 head 变化、定位产物基线、识别修复 commit、解析产物。
// 快速路径（head 未变且上次 ok）只在 force（手动单库同步）时重解析产物。
func (s *Syncer) syncBatch(ctx context.Context, lib store.Library, m *Mirror, b store.ScanBatch, effWl []string, force bool) {
	if err := s.st.SetBatchSyncing(ctx, b.ID); err != nil {
		slog.Error("标记同步中失败", "batch", b.ID, "err", err.Error())
		return
	}
	head, err := m.HeadSHA(ctx, s.gm, b.BranchName)
	if err != nil {
		s.finish(ctx, b, "", "", 0, err)
		return
	}
	if head == "" {
		s.finish(ctx, b, "", "", 0, errString("分支不存在: "+b.BranchName))
		return
	}
	// 多包仓产物路径探测：批次未标 product_path 时自动探测（根无 .ohos-scan 则在包目录中找），探测到即落库
	if b.ProductPath == "" {
		if pp := s.detectProductPath(ctx, m, b.BranchName); pp != "" {
			if err := s.st.SetBatchProductPath(ctx, b.ID, pp); err != nil {
				slog.Error("产物路径落库失败", "batch", b.ID, "err", err.Error())
			}
			b.ProductPath = pp
			slog.Info("探测到多包仓产物路径", "batch", b.BranchName, "product_path", pp)
		}
	}
	productPrefix := ""
	if b.ProductPath != "" {
		productPrefix = strings.TrimSuffix(b.ProductPath, "/") + "/"
	}
	// head 未变且此前成功过（sync_error 为空才算成功，解析失败会标 failed 下轮重试）：
	// 定时轮跳过重解析（幂等 upsert 的产物数据与 head 一致，重跑只是烧 CPU）；
	// force（手动单库同步）仍重解析，用于解析器升级后的全量重刷。
	if head == b.HeadSHA && b.SyncStatus == "ok" {
		var parseErr error
		if force && s.ParseBatch != nil {
			if err := s.ParseBatch(ctx, m, b); err != nil {
				slog.Error("解析产物失败", "batch", b.BranchName, "err", err.Error())
				parseErr = err // 快速路径的解析失败也要标 failed（否则列表悄悄停在旧数据）
			}
		}
		if s.AfterParse != nil {
			if err := s.AfterParse(ctx, b); err != nil {
				slog.Error("解析后处理失败", "batch", b.BranchName, "err", err.Error())
			}
		}
		s.backfillPusher(ctx, m, b, b.BaselineSHA)
		s.finish(ctx, b, head, b.BaselineSHA, 0, parseErr)
		return
	}

	baseline := b.BaselineSHA
	if baseline == "" {
		if baseline, err = m.BaselineSHA(ctx, s.gm, b.BranchName, productPrefix); err != nil {
			s.finish(ctx, b, head, "", 0, err)
			return
		}
	}
	s.backfillPusher(ctx, m, b, baseline)

	// 注意：commitScan=false（PR 驱动模式）时 commits 随后被丢弃，这里仍执行 NewCommits 是刻意的——
	// 它能探测 baseline 分叉（ErrBaselineDiverged，扫描基线被 force push 改写）并经 finish 落 sync_error 告警。
	commits, err := m.NewCommits(ctx, s.gm, b.BranchName, baseline)
	if err != nil {
		s.finish(ctx, b, head, baseline, 0, err)
		return
	}
	var lastAt int64
	var commitErr error
	newFix := 0
	if !s.commitScan { // PR 驱动模式：不扫 commit（产物解析照常）
		commits = nil
	}
	for _, c := range commits {
		if c.CommittedAt > lastAt {
			lastAt = c.CommittedAt
		}
		if !IsFixCommitWithWhitelist(c, s.excludePrefixes, s.excludeAuthors, effWl) {
			continue
		}
		in := store.FixCommitInput{
			SHA: c.SHA, AuthorName: c.AuthorName, AuthorEmail: c.AuthorEmail,
			Message: c.Subject, CommittedAt: c.CommittedAt, Files: c.Files, DiffStat: c.DiffStat,
		}
		var created bool
		var err error
		if s.AggregateCommit != nil {
			created, err = s.AggregateCommit(ctx, lib, b, in)
		} else {
			created, err = s.st.AddFixCommit(ctx, lib.ID, b.ID, "", in)
		}
		if err != nil {
			slog.Error("修复 commit 入库失败", "batch", b.BranchName, "sha", c.SHA, "err", err.Error())
			if commitErr == nil {
				commitErr = err // 任一失败则批次标 failed：下轮全路径重扫（自然键幂等），防永久丢失
			}
			continue
		}
		if created {
			newFix++
		}
	}

	if s.ParseBatch != nil {
		b.HeadSHA, b.BaselineSHA = head, baseline
		if err := s.ParseBatch(ctx, m, b); err != nil {
			slog.Error("解析产物失败", "batch", b.BranchName, "err", err.Error())
			if commitErr == nil {
				commitErr = err // 解析失败必须可见（sync_error），否则列表悄悄停在旧数据
			}
		}
	}
	if s.AfterParse != nil {
		if err := s.AfterParse(ctx, b); err != nil {
			slog.Error("解析后处理失败", "batch", b.BranchName, "err", err.Error())
		}
	}
	slog.Info("批次同步完成", "library", lib.Name, "branch", b.BranchName,
		"head", short(head), "baseline", short(baseline), "new_fix_commits", newFix)
	s.finish(ctx, b, head, baseline, lastAt, commitErr)
}

// backfillPusher 回填批次推送人：产物基线 commit 的作者即推送扫描产物的人。
// 只在 pushed_by 为空时写（人工编辑过的值不覆盖）；回填失败不阻断同步。
func (s *Syncer) backfillPusher(ctx context.Context, m *Mirror, b store.ScanBatch, baseline string) {
	if b.PushedBy != "" || baseline == "" {
		return
	}
	author, err := m.CommitAuthor(ctx, s.gm, baseline)
	if err != nil || author == "" {
		return
	}
	if err := s.st.SetBatchPushedByIfEmpty(ctx, b.ID, author); err != nil {
		slog.Error("推送人回填失败", "batch", b.BranchName, "err", err.Error())
	}
}

func (s *Syncer) finish(ctx context.Context, b store.ScanBatch, head, baseline string, lastAt int64, err error) {
	// 收尾必须用独立于业务 ctx 的短预算：轮次超时/取消后原 ctx 已失效，若继续复用会导致
	// SetBatchSyncResult 写不进去、批次永久卡在 syncing（只能重启 ResetStaleSyncing 兜底）。
	wctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if e := store.RetryBusy(wctx, 2, func() error {
		return s.st.SetBatchSyncResult(wctx, b.ID, head, baseline, lastAt, err)
	}); e != nil {
		slog.Error("写同步结果失败", "batch", b.ID, "err", e.Error())
	}
	if err != nil {
		slog.Error("批次同步失败", "branch", b.BranchName, "err", err.Error())
	}
}

func short(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

type errString string

func (e errString) Error() string { return string(e) }
