// 归组逻辑：新 commit 增量归组（Assign/AssignOrCreate）+ 存量朴素组重聚（Reaggregate）。
package aggregate

import (
	"context"
	"sort"
	"strings"

	"scanfix/internal/store"
)

// Aggregator 聚合器。
type Aggregator struct {
	st *store.Store
	p  Params
}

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
	return &Aggregator{st: st, p: p}
}

// candidate 候选组：组代表（最早 commit）+ 组内最晚时间。
type candidate struct {
	groupID  string
	repTitle string
	repEmail string
	repFiles []string
	latestAt int64
}

// candidates 取同库未完成组（待确认/修复中；「修复完成」已关闭不参与）。
func (a *Aggregator) candidates(ctx context.Context, libraryID string) ([]candidate, error) {
	groups, err := a.st.ListFixGroups(ctx, libraryID, "", store.LibScope{})
	if err != nil {
		return nil, err
	}
	out := []candidate{}
	for _, g := range groups {
		if g.Status == "修复完成" {
			continue
		}
		full, err := a.st.GetFixGroup(ctx, g.ID)
		if err != nil {
			return nil, err
		}
		if full == nil || len(full.Commits) == 0 {
			continue
		}
		rep := full.Commits[0] // 按 committed_at 升序，首个即代表
		latest := int64(0)
		for _, cm := range full.Commits {
			if cm.CommittedAt > latest {
				latest = cm.CommittedAt
			}
		}
		out = append(out, candidate{
			groupID: g.ID, repTitle: rep.Message, repEmail: rep.AuthorEmail,
			repFiles: rep.Files, latestAt: latest,
		})
	}
	return out, nil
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
	return gid, true, newGroup, nil
}

// Reaggregate 重聚库内「待确认且无关联」的朴素组（同步器早期一 commit 一组的产物）：
// 解散后按聚合规则重聚。已确认/有关联/修复中/修复完成的组不动。返回 (解散组数, 新组数, 移动 commit 数)。
func (a *Aggregator) Reaggregate(ctx context.Context, libraryID string) (int, int, int, error) {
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
