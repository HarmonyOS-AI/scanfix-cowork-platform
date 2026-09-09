// Package precheck AI 预审（设计 8.2）：新建修复组 → 异步 job 起 opencode CLI 子进程，
// 输入 commit message+diff（截断）+ 该库未闭环条目清单（相关度初筛，上限可配），
// 输出 JSON links 写 ai_precheck_result 并作四下拉预选（fix_links source=ai）。
// 频控：全局串行 + 同库 debounce（窗口内多次组变化合并为一批处理）。
// 失败/超时 → status=failed，开发手动全选（降级路径）。
package precheck

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"scanfix/internal/config"
	"scanfix/internal/gitfetch"
	"scanfix/internal/prsync"
	"scanfix/internal/store"
)

// Result opencode 输出的预审结果。
type Result struct {
	Links          []store.AILink `json:"links"`
	FixStatusHint  string         `json:"fix_status_hint"`
	FamilyID       string         `json:"family_id"`        // PR 组：AI 建议挂的问题族（仅预选，人工确认生效）
	NewFamilyTitle string         `json:"new_family_title"` // PR 组：AI 建议新建族标题（仅提示，不自动建）
}

// Prechecker 预审调度器。
type Prechecker struct {
	st         *store.Store
	gm         *gitfetch.Manager
	token      string // GitCode token（PR 组预审拉 files/body 用）
	backends   []config.PrecheckBackend
	strategy   string        // fallback | roundrobin
	rrCounter  atomic.Uint64 // roundrobin 起始后端轮换计数
	timeout    time.Duration
	maxEntries int // prompt 候选条目上限，默认 80
	diffBytes  int // diff 截断（字节），默认 24KB
	debounce   time.Duration

	mu     sync.Mutex
	queues map[string][]queuedGroup // libraryID → 待预审组（debounce 合并）
	timers map[string]*time.Timer
	libs   map[string]store.Library
	sem    chan struct{} // 全局串行（容量 1）
}

type queuedGroup struct {
	groupID string
	batchID string
}

// New 创建预审器。backends 为空时退化为 opencode 单后端（bin+["run"]）。token 为 GitCode token（PR 组预审用）。
func New(st *store.Store, gm *gitfetch.Manager, token string, backends []config.PrecheckBackend, strategy string, timeout time.Duration, maxEntries, diffKB int, debounce time.Duration) *Prechecker {
	if len(backends) == 0 {
		backends = []config.PrecheckBackend{{Name: "opencode", Bin: "opencode", Args: []string{"run"}}}
	}
	if strategy != "roundrobin" {
		strategy = "fallback"
	}
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	if maxEntries <= 0 {
		maxEntries = 80
	}
	if diffKB <= 0 {
		diffKB = 24
	}
	if debounce <= 0 {
		debounce = 10 * time.Minute
	}
	return &Prechecker{
		st: st, gm: gm, token: token, backends: backends, strategy: strategy, timeout: timeout,
		maxEntries: maxEntries, diffBytes: diffKB * 1024, debounce: debounce,
		queues: map[string][]queuedGroup{}, timers: map[string]*time.Timer{},
		libs: map[string]store.Library{}, sem: make(chan struct{}, 1),
	}
}

// GitToken 返回 GitCode token（API 层代理拉 PR commits 用）。
func (p *Prechecker) GitToken() string { return p.token }

// Enqueue 登记一个新修复组待预审（同库 debounce 窗口内合并）。
func (p *Prechecker) Enqueue(lib store.Library, batchID, groupID string) {
	if err := p.st.SetGroupPrecheckPending(context.Background(), groupID); err != nil {
		slog.Error("预审标记 pending 失败", "group", groupID, "err", err.Error())
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.libs[lib.ID] = lib
	p.queues[lib.ID] = append(p.queues[lib.ID], queuedGroup{groupID: groupID, batchID: batchID})
	if t, ok := p.timers[lib.ID]; ok {
		t.Stop()
	}
	p.timers[lib.ID] = time.AfterFunc(p.debounce, func() { p.fire(lib.ID) })
	slog.Info("预审排队", "library", lib.Name, "group", groupID, "debounce", p.debounce)
}

// EnqueueNow 立即预审一组（手动重试，绕过 debounce；失败组降级后可人工触发）。
func (p *Prechecker) EnqueueNow(lib store.Library, batchID, groupID string) {
	if err := p.st.SetGroupPrecheckPending(context.Background(), groupID); err != nil {
		slog.Error("预审标记 pending 失败", "group", groupID, "err", err.Error())
	}
	p.mu.Lock()
	p.libs[lib.ID] = lib
	// 从 debounce 队列摘除同组，防 fire 到点重复执行
	if q := p.queues[lib.ID]; len(q) > 0 {
		kept := q[:0]
		for _, g := range q {
			if g.groupID != groupID {
				kept = append(kept, g)
			}
		}
		p.queues[lib.ID] = kept
	}
	p.mu.Unlock()
	go func() {
		p.sem <- struct{}{}
		defer func() { <-p.sem }()
		defer func() {
			if r := recover(); r != nil {
				slog.Error("预审 panic", "group", groupID, "panic", r)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), p.timeout*2)
		defer cancel()
		if err := p.precheckGroup(ctx, lib, queuedGroup{groupID: groupID, batchID: batchID}); err != nil {
			slog.Error("预审失败", "library", lib.Name, "group", groupID, "err", err.Error())
		}
	}()
}

// fire debounce 到点：取出该库队列，全局串行逐组预审。
func (p *Prechecker) fire(libraryID string) {
	p.mu.Lock()
	groups := p.queues[libraryID]
	lib := p.libs[libraryID]
	delete(p.queues, libraryID)
	delete(p.timers, libraryID)
	p.mu.Unlock()
	if len(groups) == 0 {
		return
	}
	go func() {
		for _, g := range groups {
			func() {
				p.sem <- struct{}{}
				defer func() { <-p.sem }()
				defer func() {
					if r := recover(); r != nil {
						slog.Error("预审 panic", "group", g.groupID, "panic", r)
					}
				}()
				ctx, cancel := context.WithTimeout(context.Background(), p.timeout*2)
				defer cancel()
				if err := p.precheckGroup(ctx, lib, g); err != nil {
					slog.Error("预审失败", "library", lib.Name, "group", g.groupID, "err", err.Error())
				}
			}()
		}
	}()
}

// precheckGroup 单组预审全流程：取 commit → 取 diff → 组 prompt → 调 opencode → 解析 → 落库。
func (p *Prechecker) precheckGroup(ctx context.Context, lib store.Library, g queuedGroup) error {
	grp, err := p.st.GetFixGroup(ctx, g.groupID)
	if err != nil {
		return err
	}
	if grp == nil {
		return store.ErrGroupNotFound
	}
	// PR 驱动组：无 fix_commits 行（batch 无关），diff 改走 GitCode files API（spec 4.4）
	if grp.Source == "pr" {
		return p.precheckPRGroup(ctx, lib, grp)
	}

	// 组内 commit 的 diff（共享截断预算）
	m, err := p.gm.Ensure(ctx, lib.Name, lib.PrivateRepoURL)
	if err != nil {
		return p.fail(ctx, g.groupID, fmt.Errorf("mirror: %w", err))
	}
	var diffs strings.Builder
	for _, cm := range grp.Commits {
		d, err := m.Diff(ctx, p.gm, cm.SHA)
		if err != nil {
			slog.Warn("取 diff 失败，跳过", "sha", cm.SHA, "err", err.Error())
			continue
		}
		remain := p.diffBytes - diffs.Len()
		if remain <= 0 {
			diffs.WriteString("\n...（diff 过长已截断）\n")
			break
		}
		if len(d) > remain {
			d = d[:remain] + "\n...（单 commit diff 截断）\n"
		}
		diffs.WriteString("--- commit " + cm.SHA[:8] + "（分支 " + cm.BranchName + "）---\n" + d + "\n")
	}

	// 候选条目：相关度初筛 + 上限
	cands, err := p.st.PrecheckCandidates(ctx, lib.ID)
	if err != nil {
		return p.fail(ctx, g.groupID, err)
	}
	cands = filterCandidates(cands, grp.Commits, p.maxEntries)

	res, raw, err := p.run(ctx, buildPrompt(lib.Name, grp, diffs.String(), cands))
	if err != nil {
		return p.fail(ctx, g.groupID, err)
	}

	// key → id 解析
	keyID := map[string]map[string]string{}
	for _, c := range candsAll(ctx, p, lib.ID) {
		if keyID[c.TargetType] == nil {
			keyID[c.TargetType] = map[string]string{}
		}
		keyID[c.TargetType][c.Key] = c.ID
	}
	idOf := func(typ, key string) (string, bool) {
		id, ok := keyID[typ][key]
		return id, ok
	}
	unmatched, err := p.st.ReplaceAILinks(ctx, g.groupID, res.Links, idOf)
	if err != nil {
		return p.fail(ctx, g.groupID, err)
	}
	if len(unmatched) > 0 {
		slog.Warn("预审关联 key 未匹配", "group", g.groupID, "unmatched", unmatched)
	}
	if err := p.st.SetGroupPrecheck(ctx, g.groupID, "done", map[string]any{
		"result": res, "unmatched": unmatched, "raw": raw,
	}); err != nil {
		return err
	}
	slog.Info("预审完成", "library", lib.Name, "group", g.groupID, "links", len(res.Links))
	return nil
}

// precheckPRGroup PR 驱动组预审（spec 4.4）：输入 = PR 标题/body + files API patch diff（截断）+
// 候选问题族（族标题/版本/成员 key+标题）+ 条目清单（族不足时兜底）；links 落预选态。
func (p *Prechecker) precheckPRGroup(ctx context.Context, lib store.Library, grp *store.FixGroup) error {
	owner, repo, err := prsync.RepoCoords(lib.UpstreamRepoURL)
	if err != nil {
		return p.fail(ctx, grp.ID, err)
	}
	num := grp.PRNumber
	if num == 0 {
		num = prsync.PRNumberFromURL(grp.PRURL)
	}
	if num == 0 {
		return p.fail(ctx, grp.ID, fmt.Errorf("PR 序号缺失: %s", grp.PRURL))
	}
	c := prsync.New(p.token)

	// PR 描述 + 改动文件（patch 共享截断预算）
	body, err := c.PRBody(ctx, owner, repo, num)
	if err != nil {
		slog.Warn("取 PR 描述失败，继续", "pr", grp.PRURL, "err", err.Error())
	}
	files, err := c.PRFiles(ctx, owner, repo, num)
	if err != nil {
		return p.fail(ctx, grp.ID, fmt.Errorf("取 PR files: %w", err))
	}
	var diffs strings.Builder
	filenames := []string{}
	for _, f := range files {
		filenames = append(filenames, f.Filename)
		remain := p.diffBytes - diffs.Len()
		if remain <= 0 {
			diffs.WriteString("\n...（diff 过长已截断）\n")
			break
		}
		patch := f.PatchText()
		if len(patch) > remain {
			patch = patch[:remain] + "\n...（单文件 patch 截断）\n"
		}
		fmt.Fprintf(&diffs, "--- %s（+%d -%d）---\n%s\n", f.Filename, f.Additions, f.Deletions, patch)
	}

	// 候选问题族（两级关联的第一级）
	fams, err := p.st.ListFamilies(ctx, lib.ID)
	if err != nil {
		return p.fail(ctx, grp.ID, err)
	}

	// 候选条目：复用相关度初筛（把 PR 文件名包成 FixCommit.Files 口径）
	cands, err := p.st.PrecheckCandidates(ctx, lib.ID)
	if err != nil {
		return p.fail(ctx, grp.ID, err)
	}
	cands = filterCandidates(cands, []store.FixCommit{{Files: filenames}}, p.maxEntries)

	res, raw, err := p.run(ctx, buildPRPrompt(lib.Name, grp, body, diffs.String(), fams, cands))
	if err != nil {
		return p.fail(ctx, grp.ID, err)
	}

	// key → id 解析（与 commit 组同路径）
	keyID := map[string]map[string]string{}
	for _, c2 := range candsAll(ctx, p, lib.ID) {
		if keyID[c2.TargetType] == nil {
			keyID[c2.TargetType] = map[string]string{}
		}
		keyID[c2.TargetType][c2.Key] = c2.ID
	}
	idOf := func(typ, key string) (string, bool) {
		id, ok := keyID[typ][key]
		return id, ok
	}
	unmatched, err := p.st.ReplaceAILinks(ctx, grp.ID, res.Links, idOf)
	if err != nil {
		return p.fail(ctx, grp.ID, err)
	}
	if len(unmatched) > 0 {
		slog.Warn("预审关联 key 未匹配", "group", grp.ID, "unmatched", unmatched)
	}
	// family_id 合法性校验（必须属于本库；AI 编造则丢弃仅留提示）
	famOK := false
	for _, f := range fams {
		if f.ID == res.FamilyID {
			famOK = true
			break
		}
	}
	if res.FamilyID != "" && !famOK {
		slog.Warn("预审建议的族 id 不存在，丢弃", "group", grp.ID, "family_id", res.FamilyID)
		res.FamilyID = ""
	}
	if err := p.st.SetGroupPrecheck(ctx, grp.ID, "done", map[string]any{
		"result": res, "unmatched": unmatched, "raw": raw,
	}); err != nil {
		return err
	}
	slog.Info("PR 组预审完成", "library", lib.Name, "group", grp.ID, "links", len(res.Links), "family", res.FamilyID)
	return nil
}

// buildPRPrompt PR 组预审 prompt：问题族上下文优先（两级关联：先选族，再选族内/清单条目）。
func buildPRPrompt(libName string, grp *store.FixGroup, prBody, diffs string, fams []store.IssueFamily, cands []store.PrecheckCandidate) string {
	var b strings.Builder
	fmt.Fprintf(&b, "你是代码修复关联分析助手。鸿蒙化三方库 %s 的一个目标仓 PR 是扫描问题的修复，请分析它应关联到哪些问题。\n\n", libName)
	fmt.Fprintf(&b, "【修复 PR】标题：%s\n目标分支：%s\n描述：%s\n\n", grp.Title, grp.PRBaseBranch, prBody)
	b.WriteString("【PR 改动文件及 diff】\n")
	b.WriteString(diffs)
	if len(fams) > 0 {
		b.WriteString("\n【候选问题族】（同库共性问题归并；family id/标题/覆盖版本/成员编号+标题）\n")
		for _, f := range fams {
			vers := strings.Join(f.CrossVersions, "/")
			fmt.Fprintf(&b, "- 族 %s | %s | 版本:%s\n", f.ID, f.Title, vers)
			for i, m := range f.Members {
				if i >= 5 {
					fmt.Fprintf(&b, "    …等 %d 条\n", len(f.Members))
					break
				}
				fmt.Fprintf(&b, "    %s | %s\n", m.FindingKey, m.Title)
			}
		}
	}
	b.WriteString("\n【候选条目清单】（target_type/key/标题/位置提示）\n")
	for _, c := range cands {
		fmt.Fprintf(&b, "- %s | %s | %s | %s\n", c.TargetType, c.Key, c.Title, c.Hint)
	}
	b.WriteString(`
【要求】只输出一个 JSON 对象（不要输出其他文字）：
{"family_id":"<候选问题族的 id，完全匹配才填；都不相关填空字符串>","new_family_title":"<若这是新问题共性且没有合适族，建议的新族标题；否则空字符串>","links":[{"target_type":"whitebox_finding|whitebox_demo|blackbox_case|graybox_case","target_key":"<候选清单中的 key>","confidence":0.0-1.0,"reason":"一句话理由"}],"fix_status_hint":"修复中|修复完成"}
优先选族：family_id 命中后，links 优先从该族成员里选；族外条目确有直接关联也可列入。
只关联有实际代码改动的条目，宁缺毋滥；family_id 必须来自候选问题族，target_key 必须来自候选条目清单。`)
	return b.String()
}

func (p *Prechecker) fail(ctx context.Context, groupID string, err error) error {
	_ = p.st.SetGroupPrecheck(ctx, groupID, "failed", map[string]any{"error": err.Error()})
	return err
}

// run 按策略调后端并容错解析输出 JSON。
// fallback：按序尝试，首个成功即止；roundrobin：轮换起始后端（并发量大时分路由），失败同样降级。
func (p *Prechecker) run(ctx context.Context, prompt string) (*Result, string, error) {
	start := 0
	if p.strategy == "roundrobin" && len(p.backends) > 1 {
		start = int(p.rrCounter.Add(1)-1) % len(p.backends)
	}
	var raw string
	var errs []string
	for i := 0; i < len(p.backends); i++ {
		b := p.backends[(start+i)%len(p.backends)]
		res, out, err := p.runBackend(ctx, b, prompt)
		raw = out
		if err == nil {
			if i > 0 {
				slog.Warn("预审降级成功", "backend", b.Name)
			}
			return res, raw, nil
		}
		slog.Error("预审后端失败，尝试降级", "backend", b.Name, "err", err.Error())
		errs = append(errs, b.Name+": "+err.Error())
	}
	return nil, raw, fmt.Errorf("全部后端失败: %s", strings.Join(errs, " | "))
}

// RunPrompt 通用 prompt 执行（AI 归族等复用预审后端与降级策略）。
func (p *Prechecker) RunPrompt(ctx context.Context, prompt string) (string, error) {
	start := 0
	if p.strategy == "roundrobin" && len(p.backends) > 1 {
		start = int(p.rrCounter.Add(1)-1) % len(p.backends)
	}
	var errs []string
	for i := 0; i < len(p.backends); i++ {
		b := p.backends[(start+i)%len(p.backends)]
		ctx2, cancel := context.WithTimeout(ctx, p.timeout)
		args := append(append([]string{}, b.Args...), prompt)
		cmd := exec.CommandContext(ctx2, b.Bin, args...)
		out, err := cmd.CombinedOutput()
		cancel()
		if err == nil {
			return string(out), nil
		}
		errs = append(errs, b.Name+": "+err.Error())
	}
	return "", fmt.Errorf("全部后端失败: %s", strings.Join(errs, " | "))
}

// ParseJSONOutput 容错解析 AI 输出中的首个完整 JSON 对象（导出给 AI 归族等用）。
func ParseJSONOutput(raw string, v any) error {
	s := raw
	if i := strings.Index(s, "```json"); i >= 0 {
		s = s[i+7:]
		if j := strings.Index(s, "```"); j >= 0 {
			s = s[:j]
		}
	} else if i := strings.Index(s, "```"); i >= 0 {
		s = s[i+3:]
		if j := strings.Index(s, "```"); j >= 0 {
			s = s[:j]
		}
	}
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return fmt.Errorf("输出中无 JSON 对象")
	}
	depth, end := 0, -1
	inStr, esc := false, false
	for i := start; i < len(s); i++ {
		c := s[i]
		if esc {
			esc = false
			continue
		}
		if c == '\\' && inStr {
			esc = true
			continue
		}
		if c == '"' {
			inStr = !inStr
			continue
		}
		if inStr {
			continue
		}
		if c == '{' {
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 {
				end = i + 1
				break
			}
		}
	}
	if end < 0 {
		return fmt.Errorf("JSON 对象未闭合")
	}
	return json.Unmarshal([]byte(s[start:end]), v)
}

// runBackend 调单个后端 CLI（prompt 作为最后一个位置参数）。
func (p *Prechecker) runBackend(ctx context.Context, b config.PrecheckBackend, prompt string) (*Result, string, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	args := append(append([]string{}, b.Args...), prompt)
	cmd := exec.CommandContext(ctx, b.Bin, args...)
	out, err := cmd.CombinedOutput()
	raw := string(out)
	if err != nil {
		return nil, raw, fmt.Errorf("%s 执行失败: %w", b.Bin, err)
	}
	res, err := parseOutput(raw)
	if err != nil {
		return nil, raw, err
	}
	return res, raw, nil
}

// parseOutput 容错解析：剥 ```json 代码块、截取首个完整 JSON 对象。
func parseOutput(raw string) (*Result, error) {
	s := raw
	if i := strings.Index(s, "```json"); i >= 0 {
		s = s[i+7:]
		if j := strings.Index(s, "```"); j >= 0 {
			s = s[:j]
		}
	} else if i := strings.Index(s, "```"); i >= 0 {
		s = s[i+3:]
		if j := strings.Index(s, "```"); j >= 0 {
			s = s[:j]
		}
	}
	// 截取首个完整 JSON 对象（括号配平）
	start := strings.IndexByte(s, '{')
	if start < 0 {
		return nil, fmt.Errorf("输出中无 JSON 对象")
	}
	depth := 0
	end := -1
	inStr := false
	esc := false
	for i := start; i < len(s); i++ {
		c := s[i]
		if esc {
			esc = false
			continue
		}
		if c == '\\' && inStr {
			esc = true
			continue
		}
		if c == '"' {
			inStr = !inStr
			continue
		}
		if inStr {
			continue
		}
		if c == '{' {
			depth++
		} else if c == '}' {
			depth--
			if depth == 0 {
				end = i + 1
				break
			}
		}
	}
	if end < 0 {
		return nil, fmt.Errorf("JSON 对象未闭合")
	}
	var res Result
	if err := json.Unmarshal([]byte(s[start:end]), &res); err != nil {
		return nil, fmt.Errorf("JSON 解析失败: %w", err)
	}
	return &res, nil
}

// filterCandidates 相关度初筛：commit 改动文件与条目 hint 的文本重叠打分，取前 n。
func filterCandidates(cands []store.PrecheckCandidate, commits []store.FixCommit, n int) []store.PrecheckCandidate {
	if len(cands) <= n {
		return cands
	}
	type scored struct {
		c     store.PrecheckCandidate
		score int
		idx   int
	}
	files := []string{}
	for _, cm := range commits {
		files = append(files, cm.Files...)
	}
	ss := make([]scored, len(cands))
	for i, c := range cands {
		sc := 0
		for _, f := range files {
			if c.Hint != "" && strings.Contains(f, hintBase(c.Hint)) {
				sc += 2
			}
			if c.Title != "" && strings.Contains(strings.ToLower(f), strings.ToLower(firstWord(c.Title))) {
				sc++
			}
		}
		ss[i] = scored{c: c, score: sc, idx: i}
	}
	// 稳定排序：分高优先，同分保持原序
	for i := 0; i < len(ss)-1; i++ {
		for j := i + 1; j < len(ss); j++ {
			if ss[j].score > ss[i].score {
				ss[i], ss[j] = ss[j], ss[i]
			}
		}
	}
	out := make([]store.PrecheckCandidate, n)
	for i := 0; i < n; i++ {
		out[i] = ss[i].c
	}
	return out
}

func hintBase(hint string) string {
	if i := strings.LastIndexByte(hint, ':'); i > 0 {
		return hint[:i]
	}
	return hint
}

func firstWord(s string) string {
	if i := strings.IndexByte(s, ' '); i > 0 {
		return s[:i]
	}
	if len([]rune(s)) > 8 {
		return string([]rune(s)[:8])
	}
	return s
}

// candsAll 全量候选（key→id 解析用；条目多时只查 id/key 两列也行，这里复用清单）。
func candsAll(ctx context.Context, p *Prechecker, libraryID string) []store.PrecheckCandidate {
	c, err := p.st.PrecheckCandidates(ctx, libraryID)
	if err != nil {
		return nil
	}
	return c
}

// buildPrompt 组预审 prompt（规模受控：候选 ≤ maxEntries，diff 已截断）。
func buildPrompt(libName string, grp *store.FixGroup, diffs string, cands []store.PrecheckCandidate) string {
	var b strings.Builder
	fmt.Fprintf(&b, "你是代码修复关联分析助手。鸿蒙化三方库 %s 的一个修复组包含以下 commit，请分析它们与扫描发现的条目（白盒问题/白盒Demo/黑盒用例/灰盒用例）的关联。\n\n", libName)
	b.WriteString("【修复组 commit 及 diff】\n")
	b.WriteString(diffs)
	b.WriteString("\n【候选条目清单】（target_type/key/标题/位置提示）\n")
	for _, c := range cands {
		fmt.Fprintf(&b, "- %s | %s | %s | %s\n", c.TargetType, c.Key, c.Title, c.Hint)
	}
	b.WriteString(`
【要求】只输出一个 JSON 对象（不要输出其他文字）：
{"links":[{"target_type":"whitebox_finding|whitebox_demo|blackbox_case|graybox_case","target_key":"<候选清单中的 key>","confidence":0.0-1.0,"reason":"一句话理由"}],"fix_status_hint":"修复中|修复完成"}
只关联有实际代码改动的条目，宁缺毋滥；target_key 必须来自候选清单。`)
	return b.String()
}
