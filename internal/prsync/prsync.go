// Package prsync 原库 PR 自动拉取（二期白名单方案，设计 15）：
// 只跟踪「目标分支 ∈ 该库登记批次 base_branch 且 源分支 ∈ 扫描分支/base 分支」的 PR，
// 天然排除非我方提交；人工录入的字段（原库测试结果等）不被覆盖。
package prsync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"scanfix/internal/aggregate"
	"scanfix/internal/store"
)

// Client GitCode API 客户端（v5，Gitee 兼容）。
// apiBase GitCode API 基地址（测试可替换为 httptest 服务）。
const apiBase = "https://api.gitcode.com/api/v5"

type Client struct {
	token string
	hc    *http.Client
	base  string // 默认 apiBase；仅测试覆盖
}

// New 创建客户端。
func New(token string) *Client {
	return &Client{token: token, hc: &http.Client{Timeout: 30 * time.Second}, base: apiBase}
}

// pullRequest GitCode PR（只取用得上的字段）。
type pullRequest struct {
	Number  int    `json:"number"`
	Title   string `json:"title"`
	HTMLURL string `json:"html_url"`
	State   string `json:"state"` // open|merged|closed
	Base    struct {
		Label string `json:"label"`
	} `json:"base"`
	Head struct {
		Label string `json:"label"`
	} `json:"head"`
	User struct {
		Login string `json:"login"`
	} `json:"user"`
	CreatedAt time.Time `json:"created_at"`
}

// RepoCoords 从仓库 URL 解析 owner/repo（https://gitcode.com/owner/repo[.git]）。
// 实现已下沉到 store.RepoCoords（store 层校验 PR 归属仓也要用；本包留别名避免调用点改动）。
func RepoCoords(raw string) (string, string, error) {
	return store.RepoCoords(raw)
}

// listPRs 拉取仓库全部 PR（state=all，最多 3 页×50）。
func (c *Client) listPRs(ctx context.Context, owner, repo string) ([]pullRequest, error) {
	out := []pullRequest{}
	for page := 1; page <= 3; page++ {
		u := fmt.Sprintf(c.base+"/repos/%s/%s/pulls?state=all&per_page=50&page=%d",
			owner, repo, page)
		var batch []pullRequest
		if err := c.getJSON(ctx, u, &batch); err != nil {
			return nil, err
		}
		out = append(out, batch...)
		if len(batch) < 50 {
			break
		}
	}
	return out, nil
}

// listPRCommits 拉 PR 的 commit sha 集合（spec 4.3；已实测 v5 pulls/{n}/commits 可用）。
// 失败返回空切片+err，调用方降级（去重失效但组照建）。
func (c *Client) listPRCommits(ctx context.Context, owner, repo string, number int) ([]string, error) {
	u := fmt.Sprintf(c.base+"/repos/%s/%s/pulls/%d/commits", owner, repo, number)
	var items []struct {
		SHA string `json:"sha"`
	}
	if err := c.getJSON(ctx, u, &items); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if it.SHA != "" {
			out = append(out, it.SHA)
		}
	}
	return out, nil
}

// PRFile PR 改动文件（预审 diff 输入）。
// 实测 patch 字段两种形态：直接字符串 或 {"diff": "..."} 对象（二进制文件 diff 为提示文案）。
type PRFile struct {
	Filename  string          `json:"filename"`
	Patch     json.RawMessage `json:"patch"`
	Additions int             `json:"additions"`
	Deletions int             `json:"deletions"`
}

// PatchText 取 diff 文本：patch 可能是字符串或 {"diff": "..."} 对象。
func (f PRFile) PatchText() string {
	if len(f.Patch) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(f.Patch, &s) == nil {
		return s
	}
	var d struct {
		Diff string `json:"diff"`
	}
	if json.Unmarshal(f.Patch, &d) == nil {
		return d.Diff
	}
	return ""
}

// PRFiles 拉 PR 改动文件（含 patch；已实测 v5 pulls/{n}/files）。
func (c *Client) PRFiles(ctx context.Context, owner, repo string, number int) ([]PRFile, error) {
	u := fmt.Sprintf(c.base+"/repos/%s/%s/pulls/%d/files", owner, repo, number)
	var out []PRFile
	if err := c.getJSON(ctx, u, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// PRBody 拉 PR 描述（详情 body 字段，已实测存在）。
func (c *Client) PRBody(ctx context.Context, owner, repo string, number int) (string, error) {
	u := fmt.Sprintf(c.base+"/repos/%s/%s/pulls/%d", owner, repo, number)
	var d struct {
		Body string `json:"body"`
	}
	if err := c.getJSON(ctx, u, &d); err != nil {
		return "", err
	}
	return d.Body, nil
}

// PRDetail 拉单个 PR 的标题/目标分支/状态/作者（人工录入留空时自动补全用）。
func (c *Client) PRDetail(ctx context.Context, owner, repo string, number int) (title, base, state, author string, err error) {
	u := fmt.Sprintf(c.base+"/repos/%s/%s/pulls/%d", owner, repo, number)
	var d struct {
		Title string `json:"title"`
		Base  struct {
			Ref string `json:"ref"`
		} `json:"base"`
		State string `json:"state"`
		User  struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	if err = c.getJSON(ctx, u, &d); err != nil {
		return "", "", "", "", err
	}
	return d.Title, d.Base.Ref, d.State, d.User.Login, nil
}

// apiError GitCode API HTTP 错误（带状态码，供限流/服务端错误判定）。
type apiError struct{ Status int }

func (e *apiError) Error() string { return fmt.Sprintf("GitCode API %d", e.Status) }

// IsRateLimited 判定错误链是否为限流（429）。
func IsRateLimited(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusTooManyRequests
}

// retryableStatus 可退避重试的状态码：429 限流 / 5xx 服务端错误。
func retryableStatus(status int) bool {
	return status == http.StatusTooManyRequests || status >= 500
}

// getJSON 带鉴权 GET JSON（token 走 header，避免随 URL 进日志）。
// 429/5xx 指数退避重试（2s→4s→8s，至多 3 次；尊重 Retry-After 头，单次等待封顶 60s，
// 退避总长可控不挤占单轮 2h roundTimeout 预算）；其他 4xx 直接报错。
func (c *Client) getJSON(ctx context.Context, u string, v any) error {
	backoff := 2 * time.Second
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		resp, err := c.hc.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode >= 400 {
			retryAfter := resp.Header.Get("Retry-After")
			resp.Body.Close()
			aerr := &apiError{Status: resp.StatusCode}
			if attempt >= 3 || !retryableStatus(resp.StatusCode) {
				return aerr
			}
			wait := backoff
			// Retry-After（秒）优先且不小于指数退避值；封顶 60s 防服务端放大等待
			if secs, perr := strconv.Atoi(strings.TrimSpace(retryAfter)); perr == nil && secs > 0 {
				if d := time.Duration(secs) * time.Second; d > wait {
					wait = d
				}
			}
			if wait > 60*time.Second {
				wait = 60 * time.Second
			}
			slog.Warn("GitCode API 限流/服务端错误，退避重试", "status", resp.StatusCode, "attempt", attempt+1, "wait", wait.String())
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
			backoff *= 2
			continue
		}
		err = json.NewDecoder(resp.Body).Decode(v)
		resp.Body.Close()
		return err
	}
}

// PRNumberFromURL 从 PR 链接解析序号（/pulls/N 或 /merge_requests/N 两种形式）。
func PRNumberFromURL(prURL string) int {
	i := strings.LastIndex(prURL, "/")
	if i < 0 {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSuffix(prURL[i+1:], ".git"))
	return n
}

// PRCommitItem PR commit 明细（组详情页展示）。
type PRCommitItem struct {
	SHA     string `json:"sha"`
	Message string `json:"message"`
	Author  string `json:"author"`
	Date    string `json:"date"`
	HTMLURL string `json:"html_url"`
}

// PRCommitDetails 拉 PR commit 明细（sha/首行 message/作者/日期/链接）。
func (c *Client) PRCommitDetails(ctx context.Context, owner, repo string, number int) ([]PRCommitItem, error) {
	u := fmt.Sprintf(c.base+"/repos/%s/%s/pulls/%d/commits", owner, repo, number)
	var raw []struct {
		SHA     string `json:"sha"`
		HTMLURL string `json:"html_url"`
		Commit  struct {
			Message string `json:"message"`
			Author  struct {
				Name string `json:"name"`
				Date string `json:"date"`
			} `json:"author"`
		} `json:"commit"`
	}
	if err := c.getJSON(ctx, u, &raw); err != nil {
		return nil, err
	}
	out := make([]PRCommitItem, 0, len(raw))
	for _, r := range raw {
		msg := r.Commit.Message
		if i := strings.IndexByte(msg, '\n'); i > 0 {
			msg = msg[:i]
		}
		out = append(out, PRCommitItem{SHA: r.SHA, Message: msg, Author: r.Commit.Author.Name, Date: r.Commit.Author.Date, HTMLURL: r.HTMLURL})
	}
	return out, nil
}

// mapStatus GitCode state → 平台 PR 状态。
// GitCode 只有 open/closed/merged，closed 是「已关闭」（多为重发替代）；
// 平台状态与 GitCode 三态一一对应（迁移 0013 起不再设人工「被拒」）。
func mapStatus(state string) string {
	switch state {
	case "open":
		return "评审中"
	case "merged":
		return "已合入"
	default:
		return "已关闭"
	}
}

// GroupEvent 本轮新建的 PR 组（供调用方触发 AI 预审）。
type GroupEvent struct {
	Lib     store.Library
	GroupID string
}

// 限流防护参数：仓间节流 + 连续限流终止阈值（单轮 2h roundTimeout 预算内可控）。
const (
	repoThrottle     = 150 * time.Millisecond // SyncAll 仓间节流
	maxConsecLimited = 5                      // 连续 N 仓被 429 提前终止本轮
)

// SyncAll 对全部库执行 PR 白名单拉取（同步流程末尾调用）。返回 (新增, 更新, 跳过, 新建组事件)。
// authorWhitelist 为空不过滤；非白名单作者的自动 PR 不收，且清理存量自动 PR（人工录入不动）。
// 白名单按库归属取并集（权限设计 §10）：未分配库=全局 config 名册；已分配库=归属供应商人员名册 ∪ 全局名册。
func SyncAll(ctx context.Context, st *store.Store, token, authorWhitelist string, sinceDays int, grouping bool) (int, int, int, []GroupEvent, error) {
	if token == "" {
		return 0, 0, 0, nil, nil
	}
	wl := map[string]bool{}
	for _, a := range strings.Split(authorWhitelist, ",") {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
			wl[a] = true
		}
	}
	c := New(token)
	libs, err := st.ListLibraries(ctx, store.LibScope{})
	if err != nil {
		return 0, 0, 0, nil, err
	}
	// 每库有效白名单（全局 ∪ 归属供应商名册）
	wlByLib := map[string]map[string]bool{}
	for _, lib := range libs {
		m := map[string]bool{}
		for k := range wl {
			m[k] = true
		}
		if lib.VendorID != "" {
			if keys, err := st.VendorAliasKeys(ctx, lib.VendorID); err == nil {
				for _, k := range keys {
					m[k] = true
				}
			}
		}
		wlByLib[lib.ID] = m
	}
	var added, updated, skipped int
	var events []GroupEvent
	// 按仓分组：同扫描仓的多包子库 PR 只拉一次，每条 PR 按目标分支归属到正确的子库
	//（旧逻辑「归到先处理的库」在多包仓挂错库——flutter_plus_plugins 实证 2026-10-22）
	repoLibs := map[string][]store.Library{}
	for _, lib := range libs {
		// PR 拉取一律走扫描仓（私仓 B；2026-10-16 起目标仓字段统一=扫描仓）
		if !strings.Contains(lib.PrivateRepoURL, "gitcode.com") {
			continue
		}
		repoLibs[lib.PrivateRepoURL] = append(repoLibs[lib.PrivateRepoURL], lib)
	}
	consecLimited := 0 // 连续被限流（429）的仓数，命中阈值提前终止本轮
	first := true
	for _, rl := range repoLibs {
		// 仓间节流削突发（330 库一轮数百次请求集中打 GitCode 易触发限流）
		if !first {
			select {
			case <-ctx.Done():
				return added, updated, skipped, events, ctx.Err()
			case <-time.After(repoThrottle):
			}
		}
		first = false
		a, u, s, ev, err := syncRepo(ctx, c, st, rl, wlByLib, sinceDays, grouping)
		if err != nil {
			if IsRateLimited(err) {
				consecLimited++
				slog.Error("PR 拉取被限流", "library", rl[0].Name, "consecutive", consecLimited, "err", err.Error())
				if consecLimited >= maxConsecLimited {
					return added, updated, skipped, events, fmt.Errorf("PR 拉取限流终止：连续 %d 仓被 GitCode 限流（429），本轮提前终止，下轮续跑", consecLimited)
				}
			} else {
				consecLimited = 0
				slog.Error("PR 拉取失败", "library", rl[0].Name, "err", err.Error())
			}
			continue
		}
		consecLimited = 0
		added, updated, skipped = added+a, updated+u, skipped+s
		events = append(events, ev...)
	}
	if n, err := st.CleanupAutoPRsNotInWhitelist(ctx, wlByLib); err == nil && n > 0 {
		slog.Info("清理非白名单自动 PR", "count", n)
	}
	return added, updated, skipped, events, nil
}

// LibPickInfo 归属判定的子库视图（纯数据，pickOwnerLib 可单测）。
type LibPickInfo struct {
	Lib      store.Library
	Branches []string // 批次分支 + 基础分支
	PkgPaths []string // 批次 product_path（如 packages/share_plus）
	DevOwner string   // 开发责任人（平台用户名）
}

// pickOwnerLib 多包仓 PR 归属子库判定（按优先级序）：
// 1) base 精确命中子库批次分支/基础分支（master/main 这类全仓共享主干除外——多库仓里不具区分度，留给规则 2/4）
// 2) base 含包名（product_path 末段）或库名去常见前缀
// 3) PR 作者经名册映射的人员是某子库开发责任人（2026-10-23 用户定：责任人信号）
// 4) PR 改动文件路径前缀命中子库 product_path（裸 master 分支的判包手段）
// 5) 兜底：库名排序后的第一个（稳定；不再随 Go map 序随机）
// 返回 (命中库, 是否前四规则命中)。未命中时调用方可在拿到 PR 文件清单后用 files 再试一次（规则 4）。
func pickOwnerLib(rl []LibPickInfo, base, authorLogin string, aliasToUser map[string]string, files []string) (store.Library, bool) {
	if len(rl) == 1 {
		return rl[0].Lib, true
	}
	// 兜底稳定：输入拷贝按库名排序（调用方/map 序不确定，曾致同 PR 归属漂移）
	sorted := append([]LibPickInfo{}, rl...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Lib.Name < sorted[j].Lib.Name })
	rl = sorted
	// 规则 1：分支精确（多库仓下 master/main 共享主干不算数——battery_plus 的 base_branch=master
	// 曾把 network_info_plus 的 master PR 吸走，2026-10-26 生产实证）
	genericTrunk := base == "master" || base == "main"
	for _, li := range rl {
		for _, br := range li.Branches {
			if br == base && !(genericTrunk && len(rl) > 1) {
				return li.Lib, true
			}
		}
	}
	// 规则 2：base 含包名 / 库名去前缀
	for _, li := range rl {
		for _, pp := range li.PkgPaths {
			if pkg := pp[strings.LastIndex(pp, "/")+1:]; pkg != "" && strings.Contains(base, pkg) {
				return li.Lib, true
			}
		}
	}
	for _, li := range rl {
		n := li.Lib.Name
		for _, p := range []string{"rntpc_", "fluttertpc_", "ohos_"} {
			n = strings.TrimPrefix(n, p)
		}
		if n != "" && strings.Contains(base, n) {
			return li.Lib, true
		}
	}
	// 规则 3：作者 → 名册人员 → 子库开发责任人（该人员在仓内负责多个子库时不具区分度，留给规则 4/兜底）
	if authorLogin != "" {
		if person, ok := aliasToUser[strings.ToLower(authorLogin)]; ok && person != "" {
			var hit *LibPickInfo
			n := 0
			for i := range rl {
				if rl[i].DevOwner != "" && rl[i].DevOwner == person {
					hit = &rl[i]
					n++
				}
			}
			if n == 1 {
				return hit.Lib, true
			}
		}
	}
	// 规则 4：改动文件路径前缀命中子库包路径
	for _, f := range files {
		for _, li := range rl {
			for _, pp := range li.PkgPaths {
				if pp != "" && (f == pp || strings.HasPrefix(f, pp+"/")) {
					return li.Lib, true
				}
			}
		}
	}
	return rl[0].Lib, false
}

// syncRepo 拉一个仓的 PR（仓级一次拉取，PR 按目标分支归属到正确子库）。
func syncRepo(ctx context.Context, c *Client, st *store.Store, rl []store.Library, wlByLib map[string]map[string]bool, sinceDays int, grouping bool) (int, int, int, []GroupEvent, error) {
	// 兜底归属稳定：子库按名称排序（Go map 遍历序随机，曾致同 PR 归属漂移）
	sort.Slice(rl, func(i, j int) bool { return rl[i].Name < rl[j].Name })
	owner, repo, err := RepoCoords(rl[0].PrivateRepoURL) // 扫描仓（目标仓字段已统一=扫描仓）
	if err != nil {
		return 0, 0, 0, nil, err
	}
	// 仓级分支白名单与登记时间：全部子库批次的并集 / 最早登记
	batchesByLib := map[string][]store.ScanBatch{}
	baseOK := map[string]bool{}
	headOK := map[string]bool{}
	var libEpoch int64
	for _, lib := range rl {
		batches, err := st.ListBatches(ctx, lib.ID)
		if err != nil {
			return 0, 0, 0, nil, err
		}
		batchesByLib[lib.ID] = batches
		for _, b := range batches {
			if b.CreatedAt > 0 && (libEpoch == 0 || b.CreatedAt < libEpoch) {
				libEpoch = b.CreatedAt
			}
			base := b.BaseBranch
			// base 分支合成兜底仅对 RN 库（br_rnoh+版本是 RNOH 命名约定）；
			// flutter/sdk 分支命名无统一约定（br_3.27-0909/master_0908/br_v4.7.0_ohos 混用），不猜。
			if base == "" && b.FrameworkVersion != "" && (lib.ProjectType == "rn" || lib.ProjectType == "") {
				base = "br_rnoh" + b.FrameworkVersion
			}
			if base != "" {
				baseOK[base] = true
				headOK[base] = true
			}
			if b.BranchName != "" {
				headOK[b.BranchName] = true
			}
		}
	}
	if libEpoch == 0 {
		libEpoch = time.Now().Unix()
	}
	// 滚动窗口优先：>0 时只看最近 N 天（替代登记时间口径）
	if sinceDays > 0 {
		libEpoch = time.Now().Unix() - int64(sinceDays)*86400
	}
	prs, err := c.listPRs(ctx, owner, repo)
	if err != nil {
		return 0, 0, 0, nil, err
	}
	// 组清单/已入库 PR 按子库懒加载缓存（组标题匹配在子库范围内）
	groupsByLib := map[string][]store.FixGroup{}
	existingByLib := map[string]map[string]bool{}
	// 归属判定输入：子库视图（分支/包路径/开发责任人）+ 名册作者映射（一次查询全仓复用）
	pickInfos := make([]LibPickInfo, 0, len(rl))
	for _, l := range rl {
		pi := LibPickInfo{Lib: l, DevOwner: l.DevOwner}
		for _, b := range batchesByLib[l.ID] {
			if b.BranchName != "" {
				pi.Branches = append(pi.Branches, b.BranchName)
			}
			if b.BaseBranch != "" {
				pi.Branches = append(pi.Branches, b.BaseBranch)
			}
			if b.ProductPath != "" {
				pi.PkgPaths = append(pi.PkgPaths, b.ProductPath)
			}
		}
		pickInfos = append(pickInfos, pi)
	}
	aliasToUser, err := st.AliasUserByKeys(ctx)
	if err != nil {
		return 0, 0, 0, nil, err
	}
	loadFor := func(lib store.Library) error {
		if _, ok := groupsByLib[lib.ID]; !ok {
			g, err := st.ListFixGroups(ctx, lib.ID, "", store.LibScope{})
			if err != nil {
				return err
			}
			groupsByLib[lib.ID] = g
		}
		if _, ok := existingByLib[lib.ID]; !ok {
			e, err := st.ListPRURLs(ctx, lib.ID)
			if err != nil {
				return err
			}
			existingByLib[lib.ID] = e
		}
		return nil
	}
	var added, updated, skipped int
	var events []GroupEvent
	// 归属粘性：同仓多库时 PR 一旦入库就固定在原库（信号随时间变化——批次注册/责任人调整/别名补录——
	// 曾致同 PR 每轮换库重复建行，2026-10-26 flutter_plus_plugins 实证）。纠偏走删行重同步。
	libIDs := make([]string, 0, len(rl))
	libByID := map[string]store.Library{}
	for _, l := range rl {
		libIDs = append(libIDs, l.ID)
		libByID[l.ID] = l
	}
	for _, pr := range prs {
		base := pr.Base.Label
		head := pr.Head.Label
		// label 可能带 owner 前缀（owner:branch），取分支名部分
		if i := strings.IndexByte(base, ':'); i >= 0 {
			base = base[i+1:]
		}
		if i := strings.IndexByte(head, ':'); i >= 0 {
			head = head[i+1:]
		}
		var lib store.Library
		if existLibID, err := st.FindPRLibraryByURL(ctx, libIDs, pr.HTMLURL); err != nil {
			return added, updated, skipped, nil, err
		} else if existLibID != "" {
			lib = libByID[existLibID] // 粘性命中：沿用既有归属
		} else {
			var confident bool
			lib, confident = pickOwnerLib(pickInfos, base, pr.User.Login, aliasToUser, nil)
			if !confident && len(rl) > 1 {
				// 分支无线索（裸 master 等）：拉改动文件清单按包路径判包
				if fs, ferr := c.PRFiles(ctx, owner, repo, pr.Number); ferr == nil {
					names := make([]string, 0, len(fs))
					for _, f := range fs {
						names = append(names, f.Filename)
					}
					lib, _ = pickOwnerLib(pickInfos, base, pr.User.Login, aliasToUser, names)
				}
			}
		}
		if err := loadFor(lib); err != nil {
			return added, updated, skipped, nil, err
		}
		groups := groupsByLib[lib.ID]
		existing := existingByLib[lib.ID]
		wl := wlByLib[lib.ID]
		author := strings.ToLower(pr.User.Login)
		if len(wl) > 0 {
			// 作者白名单优先于分支限制（设计：跨版本 0.61/0.72/0.77/0.82/master 的修复都要跟踪）
			if !wl[author] {
				skipped++
				continue
			}
		} else if !baseOK[base] || !headOK[head] {
			// 无作者白名单时退化为分支白名单兜底
			skipped++
			continue
		}
		// 降噪：已关闭（合入/未合入）的历史 PR 不入库——只收 open 或窗口内创建的；
		// 但已入库的 PR 不受窗口限制（状态要跟踪到终态，且要补建组）。
		if pr.State != "open" && pr.CreatedAt.Unix() < libEpoch && !existing[store.NormalizePRURL(pr.HTMLURL)] {
			skipped++
			continue
		}
		groupID := matchGroup(pr.Title, groups)
		if grouping {
			gid, created, err := resolvePRGroup(ctx, st, c, lib, groups, pr, base, owner, repo)
			if err != nil {
				slog.Error("PR 建组失败", "pr", pr.HTMLURL, "err", err.Error())
			} else if gid != "" {
				groupID = gid
				if created {
					events = append(events, GroupEvent{Lib: lib, GroupID: gid})
					// groups 是该子库进入 PR 循环前的快照：新建组要追加进去，
					// 同轮后续同标题 PR（跨分支同修复）才能并进来，否则会各建一组。
					groupsByLib[lib.ID] = append(groups, store.FixGroup{ID: gid, Title: pr.Title, Source: "pr"})
				}
			}
		}
		a, u, err := st.UpsertPRAuto(ctx, lib.ID, pr.HTMLURL, pr.Title, pr.User.Login, base, mapStatus(pr.State), groupID)
		if err != nil {
			return added, updated, skipped, nil, err
		}
		added, updated = added+a, updated+u
	}
	return added, updated, skipped, events, nil
}

// matchGroup 按标题归一化包含匹配修复组（只关联未删除组；无匹配留空）。
func matchGroup(title string, groups []store.FixGroup) string {
	nt := aggregate.NormalizeTitle(title)
	if nt == "" {
		return ""
	}
	for _, g := range groups {
		ng := aggregate.NormalizeTitle(g.Title)
		if ng == "" {
			continue
		}
		short, long := nt, ng
		if len([]rune(short)) > len([]rune(long)) {
			short, long = long, short
		}
		if len([]rune(short)) >= 6 && strings.Contains(long, short) {
			return g.ID
		}
	}
	return ""
}

// ---------- PR 驱动修复组（spec docs/pr-driven-fixgroups.md D1/D3） ----------

// resolvePRGroup 决定 PR 归属组：已有同 pr_url 组 → sha 命中存量扫描组 → 标题相似并入既有 PR 组 → 新建。
// 同时做 PR 状态→组状态联动（merged→修复完成 / closed→回退修复中）。
// grouping 语义外的「只收 PR 不建组」由调用方控制（grouping=false 时不进这里）。
// listPRCommits 已下沉到本函数按需调用（2026-10-23）：第 1 步同 pr_url 组已存在只需刷新代表信息，
// 不再拉 PR commits（省每个在跟踪 PR 一次 HTTP）；**口径变化**：此分支 commitCount 传 -1（不覆盖），
// 组的 pr_commit_count 滞后到并组/重排（regroup-prs）/新建路径补齐，不再每轮无条件刷新。
// 仅第 1 步未命中（需 sha 去重 + 新组计数）才拉 commits；拉取失败 commitCount=-1：并入既有组时
// 不覆盖组上已有计数（新建组按 0 起步，下轮补齐）。
func resolvePRGroup(ctx context.Context, st *store.Store, c *Client, lib store.Library, groups []store.FixGroup, pr pullRequest, base, owner, repo string) (gid string, created bool, err error) {
	status := mapStatus(pr.State)
	// 1) 同 pr_url 组已存在：刷新代表信息后直接返回（不拉 commits，见函数头口径说明）
	if gid, err := st.FindGroupByPRURL(ctx, lib.ID, pr.HTMLURL); err != nil {
		return "", false, err
	} else if gid != "" {
		if err := st.AttachPRToGroup(ctx, gid, pr.HTMLURL, pr.Number, base, -1); err != nil {
			return gid, false, err
		}
		return gid, false, st.SetGroupStatusFromPR(ctx, gid, status)
	}
	// 组不存在才拉 commit sha（第 2 步 sha 去重 + 第 4 步新组计数需要）
	var shas []string
	commitCount := -1
	if c != nil {
		var ferr error
		shas, ferr = listPRCommitsFn(ctx, c, owner, repo, pr.Number)
		if ferr != nil {
			slog.Warn("PR commits 拉取失败（组 sha 去重失效，照建组）", "pr", pr.HTMLURL, "err", ferr.Error())
		} else {
			commitCount = len(shas)
		}
	}
	// 2) 过渡期 sha 去重：命中存量扫描组则只挂不建
	if gid, err := st.FindGroupByCommitSHAs(ctx, lib.ID, shas); err != nil {
		return "", false, err
	} else if gid != "" {
		if err := st.SetPRGroupID(ctx, gid, pr.HTMLURL); err != nil {
			return gid, false, err
		}
		return gid, false, st.SetGroupStatusFromPR(ctx, gid, status)
	}
	// 3) 标题相似并入既有 PR 组（跨目标分支同修复并组）
	for _, g := range groups {
		if g.Source != "pr" {
			continue
		}
		if titlesSimilar(pr.Title, g.Title) {
			if err := st.AttachPRToGroup(ctx, g.ID, pr.HTMLURL, pr.Number, base, commitCount); err != nil {
				return g.ID, false, err
			}
			return g.ID, false, st.SetGroupStatusFromPR(ctx, g.ID, status)
		}
	}
	// 4) 新建 PR 组（commit 数未知时按 0 起步，下轮自动拉取补齐）
	cc := commitCount
	if cc < 0 {
		cc = 0
	}
	gid, err = st.CreatePRGroup(ctx, lib.ID, pr.Title, pr.HTMLURL, pr.Number, base, cc)
	if err != nil {
		return "", false, err
	}
	return gid, true, st.SetGroupStatusFromPR(ctx, gid, status)
}

// titlesSimilar 标题相似（复用 aggregate.TitleSimilar：归一化去括号/标点 + 互相包含 + 编辑距离≥0.7）。
// 跨版本 PR 变体（…（RN 0.72）/…72分支…/…master）先剥版本注记再宽松比一次（≥0.6）。
func titlesSimilar(a, b string) bool {
	if aggregate.TitleSimilar(a, b, 0.7) {
		return true
	}
	return aggregate.TitleSimilar(stripVersionNote(a), stripVersionNote(b), 0.6)
}

// versionNoteRe PR 标题里的版本注记（0.72/master/72分支/v042 等）
var versionNoteRe = regexp.MustCompile(`(?i)0\.\d{2}|master|v?\d{2,3}分支`)

// stripVersionNote 剥掉版本注记（跨版本同修复 PR 并组用）
func stripVersionNote(s string) string {
	return versionNoteRe.ReplaceAllString(s, "")
}

// listPRCommitsFn 拉 PR commit sha 列表的注入点（生产=Client.listPRCommits；测试可替换，避免真实网络）。
var listPRCommitsFn = func(ctx context.Context, c *Client, owner, repo string, number int) ([]string, error) {
	return c.listPRCommits(ctx, owner, repo, number)
}

// AttachManualPRGroup 人工录入 PR 的建组/挂组（与自动拉取 resolvePRGroup 同口径，无 commit sha 故走标题相似）：
// 同 pr_url 组已存在 → 复用；标题相似并入同库既有 PR 组；否则新建 PR 组并回写 PR 归属。
// c 非 nil 时顺手拉 PR commit 数（否则组的 commit 列为 0——2026-10-22 管示例录入组实证）。
// 2026-10-22：人工录入此前不进组建组（管示例/张示例录入 10 个 PR 无组，生产实证）。
func AttachManualPRGroup(ctx context.Context, st *store.Store, c *Client, libraryID, prURL, title, base string) (string, error) {
	if gid, err := st.FindGroupByPRURL(ctx, libraryID, prURL); err != nil || gid != "" {
		return gid, err
	}
	groups, err := st.ListFixGroups(ctx, libraryID, "", store.LibScope{})
	if err != nil {
		return "", err
	}
	num := 0
	tail := strings.TrimRight(prURL, "/")
	if n, err := strconv.Atoi(tail[strings.LastIndex(tail, "/")+1:]); err == nil {
		num = n
	}
	// commit 数尽力拉取；未知（无 client / 拉取失败）记 -1：并入既有组时不覆盖已有计数，
	// 新建组按 0 起步（下轮自动拉取补齐）。
	commitCount := -1
	if c != nil {
		// PR 地址路径 ≥4 段（/owner/repo/pulls/N），必须用 PRURLCoords——
		// RepoCoords 只认两段仓地址，曾致人工建组 commit 数恒 0（2026-10-22 管示例录入组实证）。
		if owner, repo, err := store.PRURLCoords(prURL); err == nil {
			if shas, err := listPRCommitsFn(ctx, c, owner, repo, num); err == nil {
				commitCount = len(shas)
			}
		}
	}
	for _, g := range groups {
		if g.Source != "pr" {
			continue
		}
		if titlesSimilar(title, g.Title) {
			if err := st.AttachPRToGroup(ctx, g.ID, prURL, num, base, commitCount); err != nil {
				return g.ID, err
			}
			return g.ID, nil
		}
	}
	cc := commitCount
	if cc < 0 {
		cc = 0
	}
	gid, err := st.CreatePRGroup(ctx, libraryID, title, prURL, num, base, cc)
	if err != nil {
		return "", err
	}
	return gid, st.SetPRGroupID(ctx, gid, prURL)
}
