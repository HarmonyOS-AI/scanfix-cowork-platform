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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"scanfix/internal/config"
	"scanfix/internal/gitfetch"
	"scanfix/internal/prsync"
	"scanfix/internal/store"
)

// Result opencode 输出的预审结果。
type Result struct {
	Links         []store.AILink `json:"links"`
	FixStatusHint string         `json:"fix_status_hint"`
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

	mu      sync.Mutex
	queues  map[string][]queuedGroup // libraryID → 待预审组（debounce 合并）
	timers  map[string]*time.Timer
	libs    map[string]store.Library
	sem     chan struct{} // 全局串行（容量 1）
	mergeMu sync.Mutex    // AI 同修复并组全局互斥（手动/自动入口共用，TryLock 模式撞锁即拒）

	// 测试注入点（仅单测设置；nil=走生产实现）。AI 并组链路用：避免真实 AI 子进程与 GitCode 网络。
	runJSONForTest     func(ctx context.Context, prompt string, v any) error                  // 替代 RunJSON
	prBodyForTest      func(ctx context.Context, owner, repo string, num int) (string, error) // 替代 Client.PRBody
	mergeGroupsForTest func(ctx context.Context, targetID, sourceID string) (bool, error)     // 替代 MergeGroupInto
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
	m, err := p.gm.Ensure(ctx, lib.MirrorName(), lib.PrivateRepoURL)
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

	// 候选条目：一次全量查询，拷贝上筛（相关度初筛 + 上限），原切片留作 key→id 解析
	all, err := p.st.PrecheckCandidates(ctx, lib.ID)
	if err != nil {
		return p.fail(ctx, g.groupID, err)
	}
	cands := filterCandidates(append([]store.PrecheckCandidate{}, all...), grp.Commits, p.maxEntries)

	res, raw, err := p.run(ctx, buildPrompt(lib.Name, grp, diffs.String(), cands))
	if err != nil {
		return p.fail(ctx, g.groupID, err)
	}

	// key → id 解析（与候选初筛同一次查询结果，不再二次全表）
	keyID := map[string]map[string]string{}
	for _, c := range all {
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
// 四类条目候选清单；links 落预选态。
func (p *Prechecker) precheckPRGroup(ctx context.Context, lib store.Library, grp *store.FixGroup) error {
	owner, repo, err := prsync.RepoCoords(lib.PrivateRepoURL) // 扫描仓（目标仓字段已统一=扫描仓）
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

	// 候选条目：一次全量查询，拷贝上筛（把 PR 文件名包成 FixCommit.Files 口径），原切片留作 key→id 解析
	all, err := p.st.PrecheckCandidates(ctx, lib.ID)
	if err != nil {
		return p.fail(ctx, grp.ID, err)
	}
	cands := filterCandidates(append([]store.PrecheckCandidate{}, all...), []store.FixCommit{{Files: filenames}}, p.maxEntries)

	res, raw, err := p.run(ctx, buildPRPrompt(lib.Name, grp, body, diffs.String(), cands))
	if err != nil {
		return p.fail(ctx, grp.ID, err)
	}

	// key → id 解析（与 commit 组同路径；与候选初筛同一次查询结果，不再二次全表）
	keyID := map[string]map[string]string{}
	for _, c2 := range all {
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
	if err := p.st.SetGroupPrecheck(ctx, grp.ID, "done", map[string]any{
		"result": res, "unmatched": unmatched, "raw": raw,
	}); err != nil {
		return err
	}
	slog.Info("PR 组预审完成", "library", lib.Name, "group", grp.ID, "links", len(res.Links))
	return nil
}

// buildPRPrompt PR 组预审 prompt：PR 上下文 + 四类条目候选清单（纯条目关联）。
func buildPRPrompt(libName string, grp *store.FixGroup, prBody, diffs string, cands []store.PrecheckCandidate) string {
	var b strings.Builder
	fmt.Fprintf(&b, "你是代码修复关联分析助手。鸿蒙化三方库 %s 的一个目标仓 PR 是扫描问题的修复，请分析它应关联到哪些问题。\n\n", libName)
	fmt.Fprintf(&b, "【修复 PR】标题：%s\n目标分支：%s\n描述：%s\n\n", grp.Title, grp.PRBaseBranch, prBody)
	b.WriteString("【PR 改动文件及 diff】\n")
	b.WriteString(diffs)
	b.WriteString("\n【候选条目清单】（target_type/key/标题/位置提示）\n")
	for _, c := range cands {
		fmt.Fprintf(&b, "- %s | %s | %s | %s\n", c.TargetType, c.Key, c.Title, c.Hint)
	}
	b.WriteString(`
【要求】只输出一个 JSON 对象（不要输出其他文字）：
{"links":[{"target_type":"whitebox_finding|whitebox_demo|blackbox_case|graybox_case","target_key":"<候选清单中的 key>","confidence":0.0-1.0,"reason":"一句话理由"}],"fix_status_hint":"修复中|修复完成"}
只关联有实际代码改动的条目，宁缺毋滥；target_key 必须来自候选条目清单。`)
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

// RunJSON 通用 AI JSON 判定（预审之外的复用点：PR 组同修复并组判定）。
// 与预审同策略（fallback/roundrobin 降级），任一后端输出可解析为 v 即成功；全失败返回组合错误。
// 同预审铁律走 p.sem 全局串行——AI 子进程（pi）不可与预审并发跑。
func (p *Prechecker) RunJSON(ctx context.Context, prompt string, v any) error {
	p.sem <- struct{}{}
	defer func() { <-p.sem }()
	start := 0
	if p.strategy == "roundrobin" && len(p.backends) > 1 {
		start = int(p.rrCounter.Add(1)-1) % len(p.backends)
	}
	var errs []string
	for i := 0; i < len(p.backends); i++ {
		b := p.backends[(start+i)%len(p.backends)]
		ctxB, cancel := context.WithTimeout(ctx, p.timeout)
		args := append(append([]string{}, b.Args...), prompt)
		out, err := exec.CommandContext(ctxB, b.Bin, args...).CombinedOutput()
		cancel()
		if err != nil {
			msg := fmt.Sprintf("执行失败: %v", err)
			if tail := outputTail(out, errorTailMaxRunes); tail != "" {
				msg += "，输出尾部: " + tail
			}
			slog.Error("AI 判定后端失败，尝试降级", "backend", b.Name, "err", msg)
			errs = append(errs, b.Name+": "+msg)
			continue
		}
		if err := ParseJSONOutput(string(out), v); err != nil {
			msg := err.Error()
			if tail := outputTail(out, errorTailMaxRunes); tail != "" {
				msg += "，输出尾部: " + tail
			}
			slog.Error("AI 判定输出解析失败，尝试降级", "backend", b.Name, "err", msg)
			errs = append(errs, b.Name+": 输出解析失败（"+msg+"）")
			continue
		}
		return nil
	}
	return fmt.Errorf("全部后端失败: %s", strings.Join(errs, " | "))
}

const errorTailMaxRunes = 300

// outputTail 提取子进程输出末尾摘要（压缩空白、剥离 ESC/控制/双向格式字符、按 rune 截断），供失败日志定位原因。
// 只截取末尾 maxRunes*4 字节窗口处理：CLI 异常刷出数百 MB 输出时内存开销仍固定在 KB 级，不会放大故障内存峰值。
func outputTail(out []byte, maxRunes int) string {
	if maxRunes <= 0 || len(out) == 0 {
		return ""
	}
	b := out
	if len(b) > maxRunes*4 {
		b = b[len(b)-maxRunes*4:]
	}
	var sb strings.Builder
	sb.Grow(len(b))
	prevSpace := true // 开头空白不落盘
	for _, r := range string(b) {
		switch {
		case unicode.IsSpace(r):
			if !prevSpace {
				sb.WriteByte(' ')
				prevSpace = true
			}
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf):
			continue
		default:
			sb.WriteRune(r)
			prevSpace = false
		}
	}
	s := strings.TrimRight(sb.String(), " ")
	r := []rune(s)
	if len(r) > maxRunes {
		r = r[len(r)-maxRunes:]
	}
	return string(r)
}

// ParseJSONOutput 容错解析 AI 输出中的首个完整 JSON 对象（导出供复用）。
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
		if tail := outputTail(out, errorTailMaxRunes); tail != "" {
			return nil, raw, fmt.Errorf("%s 执行失败: %w，输出尾部: %s", b.Bin, err, tail)
		}
		return nil, raw, fmt.Errorf("%s 执行失败: %w", b.Bin, err)
	}
	res, err := parseOutput(raw)
	if err != nil {
		if tail := outputTail(out, errorTailMaxRunes); tail != "" {
			return nil, raw, fmt.Errorf("%w，输出尾部: %s", err, tail)
		}
		return nil, raw, err
	}
	return res, raw, nil
}

// parseOutput 容错解析 AI 输出为 Result（逻辑在 ParseJSONOutput，这里只定目标类型）。
func parseOutput(raw string) (*Result, error) {
	var res Result
	if err := ParseJSONOutput(raw, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// filterCandidates 相关度初筛：commit 改动文件与条目 hint 的文本重叠打分，取前 n。
// 不就地改传入切片（打分包装在 ss 上排序，输入切片保持原序，调用方可复用）。
func filterCandidates(cands []store.PrecheckCandidate, commits []store.FixCommit, n int) []store.PrecheckCandidate {
	if len(cands) <= n {
		return cands
	}
	type scored struct {
		c     store.PrecheckCandidate
		score int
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
		ss[i] = scored{c: c, score: sc}
	}
	// 稳定排序：分高优先，同分保持原序（与原手写选择排序口径一致）
	sort.SliceStable(ss, func(i, j int) bool { return ss[i].score > ss[j].score })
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
