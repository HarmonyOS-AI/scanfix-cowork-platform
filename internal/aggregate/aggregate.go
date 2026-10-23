// 归组逻辑：新 commit 增量归组（Assign/AssignOrCreate）+ 存量朴素组重聚（Reaggregate）。
package aggregate

import (
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"scanfix/internal/store"
)

// Aggregator 聚合器。
type Aggregator struct {
	st *store.Store
	p  Params

	// 候选组缓存（2026-10-23 性能批次）：同步循环逐 commit 触发 Assign，原实现每 commit
	// ListFixGroups（每组 5 子查询）+逐组 GetFixGroup（2 条/组），200 commit×50 组≈2万+ SQL。
	// 缓存后每次 Assign 仅 1 条存活集轻量校验（OpenFixGroupIDs），详情按组缓存复用；
	// 组被外部关闭/删除时经存活集比对即时剔除（不幻读），内容级变更靠 TTL 保守收敛。
	mu        sync.Mutex
	candCache map[string]*candEntry // libraryID → 候选组缓存
}

// candEntry 一库的候选组缓存。
type candEntry struct {
	groups map[string]candidate // groupID → 候选（代表 + 最晚时间）
	at     time.Time            // 最近全量校验时间
}

// candTTL 候选缓存详情全量刷新间隔（保守失效：人工移组等不经聚合器的内容变更靠 TTL 收敛）。
const candTTL = 60 * time.Second

// New 创建聚合器。
func New(st *store.Store, p Params) *Aggregator {
	if p.WindowHours <= 0 {
		p.WindowHours = 72
	}
	if p.JaccardThreshold <= 0 {
		p.JaccardThreshold = 0.5
	}
	if p.TitleRatio <= 0 {
		p.TitleRatio = 0.7
	}
	return &Aggregator{st: st, p: p, candCache: map[string]*candEntry{}}
}

// candidate 候选组：组代表（最早 commit）+ 组内最晚时间。
type candidate struct {
	groupID  string
	repTitle string
	repEmail string
	repFiles []string
	repAt    int64 // 代表 commit 时间（committed_at 最早者；入库更早的 commit 换代表）
	latestAt int64
}

// candidateFromGroup 从组详情构建候选（Commits 按 committed_at 升序，首个即代表）。
func candidateFromGroup(full *store.FixGroup) candidate {
	rep := full.Commits[0]
	latest := int64(0)
	for _, cm := range full.Commits {
		if cm.CommittedAt > latest {
			latest = cm.CommittedAt
		}
	}
	return candidate{
		groupID: full.ID, repTitle: rep.Message, repEmail: rep.AuthorEmail,
		repFiles: rep.Files, repAt: rep.CommittedAt, latestAt: latest,
	}
}

// candidates 取同库未完成组（待确认/修复中；「修复完成」已关闭不参与）。
// 走按库缓存：每次调用先跑存活集轻量校验（1 条单列查询），仅缓存缺失组或 TTL 到期才 GetFixGroup 补拉。
func (a *Aggregator) candidates(ctx context.Context, libraryID string) ([]candidate, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	// 存活集校验：未关闭（修复完成之外）未删组，与 ListFixGroups 同序（created_at DESC）
	ids, err := a.st.OpenFixGroupIDs(ctx, libraryID)
	if err != nil {
		return nil, err
	}
	open := make(map[string]bool, len(ids))
	for _, id := range ids {
		open[id] = true
	}
	e := a.candCache[libraryID]
	if e == nil {
		e = &candEntry{groups: map[string]candidate{}}
		a.candCache[libraryID] = e
	}
	refresh := time.Since(e.at) >= candTTL
	for _, id := range ids {
		if !refresh {
			if _, ok := e.groups[id]; ok {
				continue
			}
		}
		full, err := a.st.GetFixGroup(ctx, id)
		if err != nil {
			return nil, err
		}
		if full == nil || len(full.Commits) == 0 {
			delete(e.groups, id) // PR 驱动组等无 fix_commits 行的组不参与（与直查口径一致）
			continue
		}
		e.groups[id] = candidateFromGroup(full)
	}
	// 剔除已不在存活集的缓存组（外部关闭/删除，防幻读）
	for id := range e.groups {
		if !open[id] {
			delete(e.groups, id)
		}
	}
	e.at = time.Now()
	// 输出顺序跟随存活集 ids（created_at DESC，与 ListFixGroups 直查同序，保证同分取舍一致）
	out := make([]candidate, 0, len(ids))
	for _, id := range ids {
		if c, ok := e.groups[id]; ok {
			out = append(out, c)
		}
	}
	return out, nil
}

// noteCommit AddFixCommit 成功后的缓存增量维护：命中既有组 → 前推窗口锚点 latestAt / 更早 commit 换代表；
// 新建组 → 新组追加进缓存。关键正确性：缺了追加，同修复的连续 commit 会被拆成多组（行为劣化，不允许）。
func (a *Aggregator) noteCommit(libraryID, groupID string, c store.FixCommitInput) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.candCache[libraryID]
	if e == nil {
		return // 缓存未建：下次 Assign 存活集校验时自然带上
	}
	if cd, ok := e.groups[groupID]; ok {
		if c.CommittedAt > cd.latestAt {
			cd.latestAt = c.CommittedAt
		}
		if c.CommittedAt < cd.repAt { // 更早 commit 入库（乱序回填）换代表，与 DB 重算口径一致
			cd.repTitle, cd.repEmail, cd.repFiles, cd.repAt = c.Message, c.AuthorEmail, c.Files, c.CommittedAt
		}
		e.groups[groupID] = cd
		return
	}
	e.groups[groupID] = candidate{
		groupID: groupID, repTitle: c.Message, repEmail: c.AuthorEmail,
		repFiles: c.Files, repAt: c.CommittedAt, latestAt: c.CommittedAt,
	}
}

// Assign 给新 commit 选组：命中最优（最近活跃）候选则返组 ID，否则返 ""。
func (a *Aggregator) Assign(ctx context.Context, libraryID string, c store.FixCommitInput) (string, error) {
	cands, err := a.candidates(ctx, libraryID)
	if err != nil {
		return "", err
	}
	best := ""
	var bestAt int64 = -1
	for _, cd := range cands {
		if a.p.Match(c.AuthorEmail, c.Message, c.Files, c.CommittedAt,
			cd.repEmail, cd.repTitle, cd.repFiles, cd.latestAt) && cd.latestAt > bestAt {
			best, bestAt = cd.groupID, cd.latestAt
		}
	}
	return best, nil
}

// AssignOrCreate 选组或建组并插入 commit（自然键 (batch_id,sha) 去重）。
// 返回 (组ID, 是否新插入, 是否新建了组)。新建组是触发 AI 预审的时机（设计 8.2）。
func (a *Aggregator) AssignOrCreate(ctx context.Context, libraryID, batchID string, c store.FixCommitInput) (string, bool, bool, error) {
	gid, err := a.Assign(ctx, libraryID, c)
	if err != nil {
		return "", false, false, err
	}
	newGroup := gid == ""
	created, err := a.st.AddFixCommit(ctx, libraryID, batchID, gid, c)
	if err != nil {
		return "", false, false, err
	}
	if !created {
		return "", false, false, nil
	}
	if newGroup {
		// 新建的组：取回组 ID
		gid, err = a.st.GroupIDOfCommit(ctx, batchID, c.SHA)
		if err != nil {
			return "", false, false, err
		}
	}
	// 缓存增量维护（关键：新建组必须入缓存，否则同修复的连续 commit 会被拆成多组）
	a.noteCommit(libraryID, gid, c)
	return gid, true, newGroup, nil
}

// Reaggregate 重聚库内「待确认且无关联」的朴素组（同步器早期一 commit 一组的产物）：
// 解散后按聚合规则重聚。已确认/有关联/修复中/修复完成的组不动。返回 (解散组数, 新组数, 移动 commit 数)。
func (a *Aggregator) Reaggregate(ctx context.Context, libraryID string) (int, int, int, error) {
	// 重聚解散/新建组，候选缓存整体作废（保守失效，防旧组幻读）
	a.mu.Lock()
	delete(a.candCache, libraryID)
	a.mu.Unlock()
	groups, err := a.st.ListFixGroups(ctx, libraryID, "待确认", store.LibScope{})
	if err != nil {
		return 0, 0, 0, err
	}
	type item struct {
		oldGroupID string
		c          store.FixCommit
	}
	items := []item{}
	for _, g := range groups {
		has, err := a.st.GroupHasLinks(ctx, g.ID)
		if err != nil {
			return 0, 0, 0, err
		}
		if has || g.DevConfirmedAt > 0 {
			continue // 已有关联或确认痕迹的组不动
		}
		full, err := a.st.GetFixGroup(ctx, g.ID)
		if err != nil {
			return 0, 0, 0, err
		}
		for _, cm := range full.Commits {
			items = append(items, item{oldGroupID: g.ID, c: cm})
		}
	}
	if len(items) == 0 {
		return 0, 0, 0, nil
	}
	sort.Slice(items, func(i, j int) bool { return items[i].c.CommittedAt < items[j].c.CommittedAt })

	// 贪心聚类：每条 commit 命中最匹配的既有簇，否则开新簇
	type cluster struct {
		repTitle string
		repEmail string
		repFiles []string
		latestAt int64
		commits  []store.FixCommit
	}
	clusters := []cluster{}
	for _, it := range items {
		best, bestAt := -1, int64(-1)
		for i := range clusters {
			cl := &clusters[i]
			if a.p.Match(it.c.AuthorEmail, it.c.Message, it.c.Files, it.c.CommittedAt,
				cl.repEmail, cl.repTitle, cl.repFiles, cl.latestAt) && cl.latestAt > bestAt {
				best, bestAt = i, cl.latestAt
			}
		}
		if best >= 0 {
			clusters[best].commits = append(clusters[best].commits, it.c)
			if it.c.CommittedAt > clusters[best].latestAt {
				clusters[best].latestAt = it.c.CommittedAt
			}
		} else {
			clusters = append(clusters, cluster{
				repTitle: it.c.Message, repEmail: it.c.AuthorEmail, repFiles: it.c.Files,
				latestAt: it.c.CommittedAt, commits: []store.FixCommit{it.c},
			})
		}
	}

	// 落库：建新组 → 移动 commit → 软删旧组（单事务）
	oldSet := map[string]bool{}
	for _, it := range items {
		oldSet[it.oldGroupID] = true
	}
	ngs := []newGroup{}
	for _, cl := range clusters {
		title := cl.repTitle
		if i := strings.IndexByte(title, '\n'); i >= 0 {
			title = title[:i]
		}
		g := newGroup{Title: title}
		for _, cm := range cl.commits {
			g.CommitIDs = append(g.CommitIDs, cm.ID)
		}
		ngs = append(ngs, g)
	}
	oldIDs := []string{}
	for id := range oldSet {
		oldIDs = append(oldIDs, id)
	}
	titles := make([]string, len(ngs))
	commits := make([][]string, len(ngs))
	for i, g := range ngs {
		titles[i], commits[i] = g.Title, g.CommitIDs
	}
	if err := a.st.ReplaceGroups(ctx, libraryID, oldIDs, titles, commits); err != nil {
		return 0, 0, 0, err
	}
	return len(oldIDs), len(ngs), len(items), nil
}

// newGroup 重聚待建的新组。
type newGroup struct {
	Title     string
	CommitIDs []string
}
