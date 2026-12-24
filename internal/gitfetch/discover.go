// 自动发现注册（sync.auto_discover 开启时，在全量同步完成库同步/更新 mirror 后、PR 拉取钩子前执行）：
// ① GitCode 组织仓列表 → 未登记仓先查分支：有日期分支（结尾 MMDD）才登记（无日期分支 = 未被扫描，跳过）；
// ② 已登记库的 mirror 全分支 → 新出现的日期分支自动登记为批次。
//
// 多包仓拆分（结构驱动，不认任何命名模式）：
// 日期分支名（剥掉结尾日期段）里出现的 token 与仓内真实包目录名匹配，且该目录在分支上含 .ohos-scan 产物
// → 每包一个子库（libraries.pkg）。包目录候选：packages/ 子目录优先，无 packages/ 则顶层目录。
// upstream 统一=扫描仓（fork 父仓仅用于类型推断；存量 A 地址备份见 <removed-business-file>）；
// 基础分支按「剥日期段→逐级剥尾段→验证真实存在」推断；框架版本按类型规则解析；
// 自动登记均标记待人工确认（admin 编辑保存即确认），数据照常同步解析；未确认的自动批次每轮回填修正 版本/基础分支。
package gitfetch

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"scanfix/internal/store"
)

// orgRepo GitCode 组织仓列表项（只用必要字段）。
type orgRepo struct {
	Path   string `json:"path"` // 仓 slug（= name）
	Parent *struct {
		FullName string `json:"full_name"` // fork 父仓（原始仓 A），如 EXAMPLE-RN/xxx
	} `json:"parent"`
}

// datedBranchRe 匹配结尾的 MMDD 日期段（br_rnoh0.72_0824 / master_0908 / br_3.27-0909 等）。
var datedBranchRe = regexp.MustCompile(`[ _-](\d{4})$`)

// versionRe 分支名里的版本号（0.72 / 3.27 / v4.7.0，支持补丁位；v 前缀剥离）。
var versionRe = regexp.MustCompile(`v?(\d+\.\d+(?:\.\d+)?)`)

// rnohVerRe RN 的 RNOH 框架版本段（br_rnoh0.72_0824 → 0.72）。
var rnohVerRe = regexp.MustCompile(`rnoh(\d+\.\d+)`)

// bareVerRe 裸版本号分支（br_3.27-0909 / 0.72_0823dev_0824 → 3.27 / 0.72）。v 前缀或含 _ohos 的不匹配（那是库自身版本号）。
var bareVerRe = regexp.MustCompile(`^(?:br_)?(\d+\.\d+(?:\.\d+)?)[-_]`)

// treeProbe 仓结构探测接口（新仓走 GitCode contents API，已登记库走本地 mirror）。
type treeProbe struct {
	dirs    func(branch string) []string  // 包目录候选（全路径，如 packages/share_plus 或 GSYVideoPlayer）
	hasScan func(branch, dir string) bool // 该分支上 dir/.ohos-scan 是否有内容
}

// matchPkgBranch 结构驱动的多包识别：分支名（去日期段）含某包目录的 basename token，
// 且该目录在分支上确有 .ohos-scan → 返回（包名, 产物路径）。都不满足返回 ("","")。
func matchPkgBranch(branch string, p treeProbe) (string, string) {
	if datedBranchRe.FindStringSubmatch(branch) == nil {
		return "", ""
	}
	stripped := strings.ToLower(datedBranchRe.ReplaceAllString(branch, ""))
	dirs := p.dirs(branch) // 每分支只探一次（两次遍历复用同一结果）
	best := ""
	for _, dir := range dirs {
		base := dir[strings.LastIndex(dir, "/")+1:]
		if len(base) <= len(best) {
			continue // 多个匹配取最长包名（share_plus 优先于 share）
		}
		if tokenContains(stripped, strings.ToLower(base)) && p.hasScan(branch, dir) {
			best = base
		}
	}
	if best == "" {
		return "", ""
	}
	// 产物路径 = 命中的目录全路径
	for _, dir := range dirs {
		if dir[strings.LastIndex(dir, "/")+1:] == best {
			return best, dir
		}
	}
	return best, best
}

// tokenContains 包名作为完整 token 出现（下划线/横杠/点等非字母数字边界），防 share 误配 share_plus。
func tokenContains(s, token string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], token)
		if j < 0 {
			return false
		}
		j += i
		left := j == 0 || !isAlnum(s[j-1])
		right := j+len(token) == len(s) || !isAlnum(s[j+len(token)])
		// 包名自身可含下划线（share_plus），边界判断只看紧邻字符
		if left && right {
			return true
		}
		i = j + 1
		if i >= len(s) {
			return false
		}
	}
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z'
}

// Discover 自动发现注册。返回新登记库数、新登记批次数。
// exclude 为排除仓名集合（测试用例仓等非扫描对象，防删除后被重新登记）。
// DiscoverResult 自动发现汇总；BatchLibIDs 为本轮新登记批次涉及的库 ID（去重），供当轮增量补同步。
type DiscoverResult struct {
	NewLibs     int
	NewBatches  int
	BatchLibIDs []string
}

func Discover(ctx context.Context, st *store.Store, gm *Manager, token, org, excludeCSV string) (DiscoverResult, error) {
	if org == "" {
		org = "example-scan"
	}
	exclude := map[string]bool{}
	for _, n := range strings.Split(excludeCSV, ",") {
		if n = strings.TrimSpace(n); n != "" {
			exclude[n] = true
		}
	}
	repos, err := listOrgRepos(ctx, token, org)
	if err != nil {
		return DiscoverResult{}, err
	}
	libs, err := st.ListLibraries(ctx, store.LibScope{})
	if err != nil {
		return DiscoverResult{}, err
	}
	byURL := map[string][]store.Library{}
	for _, l := range libs {
		k := strings.TrimSuffix(l.PrivateRepoURL, "/")
		byURL[k] = append(byURL[k], l)
	}
	newLibs, newBatches := 0, 0
	batchLibSet := map[string]bool{}
	addBatchLib := func(lid string) {
		if lid != "" && !batchLibSet[lid] {
			batchLibSet[lid] = true
		}
	}
	buildRes := func() DiscoverResult {
		res := DiscoverResult{NewLibs: newLibs, NewBatches: newBatches, BatchLibIDs: make([]string, 0, len(batchLibSet))}
		for lid := range batchLibSet {
			res.BatchLibIDs = append(res.BatchLibIDs, lid)
		}
		return res
	}

	register := func(r orgRepo, name, pkg, typ, tags string, brs []string, allBranches []string, ppOf func(string) string) {
		if len(brs) == 0 {
			return
		}
		// fork 父仓仅用于类型推断（inferTypeTags 的 parentOrg），不再写入 upstream：
		// 2026-10-16 起平台约定 目标仓=扫描仓（存量已全部覆盖，A 地址备份于 <removed-business-file>）。
		privateURL := "https://gitcode.com/" + org + "/" + r.Path
		upstream := privateURL
		id, created, err := st.AutoRegisterLibrary(ctx, name, privateURL, upstream, typ, tags, pkg)
		if err != nil {
			slog.Error("自动登记库失败", "repo", r.Path, "pkg", pkg, "err", err.Error())
			return
		}
		if created {
			newLibs++
			slog.Info("自动发现新库", "library", name, "pkg", pkg, "upstream", upstream)
			st.Audit(ctx, "auto", "auto_register", "library", id,
				map[string]string{"name": name, "pkg": pkg, "private_repo_url": privateURL, "upstream_repo_url": upstream, "project_type": typ})
		}
		for _, br := range brs {
			ok, err := st.AutoRegisterBatch(ctx, id, br, inferVersion(br, typ), batchDateOf(br), inferBaseBranch(br, allBranches), ppOf(br))
			if err != nil {
				slog.Error("自动登记批次失败", "library", name, "branch", br, "err", err.Error())
				continue
			}
			if ok {
				newBatches++
				addBatchLib(id)
				st.Audit(ctx, "auto", "auto_register", "scan_batch", id, map[string]string{"library": name, "branch_name": br})
			}
		}
	}

	// ① 未登记仓
	for _, r := range repos {
		if ctx.Err() != nil {
			return buildRes(), ctx.Err() // 子超时/取消立即退出（带回已累计的新批次库 ID），不空转刷接口错误
		}
		if r.Path == "" || exclude[r.Path] {
			continue
		}
		privateURL := "https://gitcode.com/" + org + "/" + r.Path
		if _, ok := byURL[privateURL]; ok {
			continue
		}
		branches, err := listRepoBranches(ctx, token, org, r.Path)
		if err != nil {
			slog.Error("分支查询失败", "repo", r.Path, "err", err.Error())
			continue
		}
		dated := filterDatedBranches(branches)
		if len(dated) == 0 {
			continue
		}
		parentOrg := ""
		if r.Parent != nil {
			parentOrg = strings.SplitN(r.Parent.FullName, "/", 2)[0]
		}
		typ, tags := inferTypeTags(parentOrg, r.Path)
		probe := apiProbe(ctx, token, org, r.Path)
		// 结构驱动拆包
		pkgBranches := map[string][]string{}
		pkgPP := map[string]string{}
		repoLevel := []string{}
		for _, br := range dated {
			pkg, pp := matchPkgBranch(br, probe)
			if pkg != "" {
				pkgBranches[pkg] = append(pkgBranches[pkg], br)
				pkgPP[pkg] = pp
				continue
			}
			repoLevel = append(repoLevel, br)
		}
		register(r, r.Path, "", typ, tags, repoLevel, branches, func(string) string { return "" })
		for pkg, brs := range pkgBranches {
			register(r, pkg, pkg, typ, tags, brs, branches, func(string) string { return pkgPP[pkg] })
		}
	}

	// ② 已登记库（mirror 分支发现 + 拆包归属 + 未确认自动批次回填）
	probeCache := newMirrorProbeCache() // 单轮作用域：同仓多子库共享 mirror 时合并缓存
	for _, ls := range byURL {
		if ctx.Err() != nil {
			return buildRes(), ctx.Err()
		}
		for _, l := range ls {
			m, err := gm.OpenExisting(l.MirrorName())
			if err != nil || m == nil {
				continue // 无 mirror（未同步过）跳过
			}
			branches, err := m.ListBranches(ctx, gm)
			if err != nil {
				slog.Error("分支发现失败", "library", l.Name, "err", err.Error())
				continue
			}
			probe := mirrorProbe(ctx, gm, m, probeCache)
			for _, br := range filterDatedBranches(branches) {
				pkg, pp := matchPkgBranch(br, probe)
				if l.Pkg != "" {
					// 子库只收本包分支（同仓多子库共享 mirror，全分支可见）
					if pkg != l.Pkg {
						continue
					}
				} else if pkg != "" && (l.ProjectType == "sdk" || l.ProjectType == "flutter") {
					// 仓级库的多包分支归属子库（没有则先建子库）
					subID, subCreated, err := st.AutoRegisterLibrary(ctx, pkg, l.PrivateRepoURL, l.UpstreamRepoURL, l.ProjectType, l.Tags, pkg)
					if err != nil {
						slog.Error("自动登记子库失败", "library", l.Name, "pkg", pkg, "err", err.Error())
						continue
					}
					if subCreated {
						newLibs++
						slog.Info("自动发现子库", "library", pkg, "repo", l.Name)
					}
					ok, err := st.AutoRegisterBatch(ctx, subID, br, inferVersion(br, l.ProjectType), batchDateOf(br), inferBaseBranch(br, branches), pp)
					if err == nil && ok {
						newBatches++
						addBatchLib(subID)
					}
					continue
				}
				created, err := st.AutoRegisterBatch(ctx, l.ID, br, inferVersion(br, l.ProjectType), batchDateOf(br), inferBaseBranch(br, branches), l.Pkg)
				if err != nil {
					slog.Error("自动登记批次失败", "library", l.Name, "branch", br, "err", err.Error())
					continue
				}
				if created {
					newBatches++
					addBatchLib(l.ID)
					slog.Info("自动发现新批次", "library", l.Name, "branch", br)
					st.Audit(ctx, "auto", "auto_register", "scan_batch", l.ID, map[string]string{"library": l.Name, "branch_name": br})
				}
			}
			// 回填：未确认的自动批次按最新规则重算 版本/基础分支（人工确认过的不再动）
			existing, err := st.ListBatches(ctx, l.ID)
			if err != nil {
				continue
			}
			for _, eb := range existing {
				if !eb.AutoRegistered {
					continue
				}
				v, base := inferVersion(eb.BranchName, l.ProjectType), inferBaseBranch(eb.BranchName, branches)
				if v != eb.FrameworkVersion || (base != "" && base != eb.BaseBranch) {
					if err := st.BackfillAutoBatchMeta(ctx, eb.ID, v, base); err != nil {
						slog.Error("自动批次回填失败", "batch", eb.BranchName, "err", err.Error())
					}
				}
			}
		}
	}
	if newLibs+newBatches > 0 {
		slog.Info("自动发现完成", "new_libs", newLibs, "new_batches", newBatches)
	}
	return buildRes(), nil
}

// filterDatedBranches 过滤出结尾带合法 MMDD 日期的三方库扫描分支；APP_ 应用工程分支不登记为批次。
func filterDatedBranches(branches []string) []string {
	out := []string{}
	for _, br := range branches {
		if strings.HasPrefix(br, "APP_") {
			continue
		}
		if mm := datedBranchRe.FindStringSubmatch(br); mm != nil && validMMDD(mm[1]) {
			out = append(out, br)
		}
	}
	return out
}

// batchDateOf 取分支名结尾的 MMDD。
func batchDateOf(branch string) string {
	if mm := datedBranchRe.FindStringSubmatch(branch); mm != nil {
		return mm[1]
	}
	return ""
}

// ---------- 仓结构探测（API / mirror 两个实现） ----------

// apiProbe GitCode contents API 探测（未登记的新仓无本地 mirror 时用）。
func apiProbe(ctx context.Context, token, org, repo string) treeProbe {
	dirCache := map[string][]string{}
	listDirs := func(branch, path string) []string {
		key := branch + ":" + path
		if v, ok := dirCache[key]; ok {
			return v
		}
		u := fmt.Sprintf("https://api.gitcode.com/api/v5/repos/%s/%s/contents/%s?ref=%s",
			org, repo, path, url.QueryEscape(branch))
		names := []string{}
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+token)
			if resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req); err == nil {
				var arr []struct {
					Name string `json:"name"`
					Type string `json:"type"`
				}
				if resp.StatusCode == 200 {
					if json.NewDecoder(resp.Body).Decode(&arr) == nil {
						for _, e := range arr {
							if e.Type == "dir" {
								names = append(names, e.Name)
							}
						}
					}
				}
				resp.Body.Close()
			}
		}
		dirCache[key] = names
		return names
	}
	return treeProbe{
		dirs: func(branch string) []string {
			tops := listDirs(branch, "")
			out := []string{}
			hasPackages := false
			for _, d := range tops {
				if d == "packages" {
					hasPackages = true
					continue
				}
				if strings.HasPrefix(d, ".") {
					continue
				}
				out = append(out, d)
			}
			if hasPackages {
				for _, d := range listDirs(branch, "packages") {
					out = append(out, "packages/"+d)
				}
			}
			return out
		},
		hasScan: func(branch, dir string) bool {
			return len(apiListAny(ctx, token, org, repo, branch, dir+"/.ohos-scan")) > 0
		},
	}
}

// apiListAny contents API 列目录全部条目（文件+目录，判断 .ohos-scan 非空用——产物多为文件）。
func apiListAny(ctx context.Context, token, org, repo, branch, path string) []string {
	u := fmt.Sprintf("https://api.gitcode.com/api/v5/repos/%s/%s/contents/%s?ref=%s",
		org, repo, path, url.QueryEscape(branch))
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil
	}
	var arr []struct {
		Name string `json:"name"`
	}
	if json.NewDecoder(resp.Body).Decode(&arr) != nil {
		return nil
	}
	out := []string{}
	for _, e := range arr {
		out = append(out, e.Name)
	}
	return out
}

// mirrorProbeCache Discover 单轮内的 mirror 结构探测缓存（对照 apiProbe 的 dirCache）。
// 一轮内调用前存量库 mirror 刚 update 完、结构视为不变，跨轮不缓存；
// key 带 mirror 目录：同仓多子库共享 mirror 时合并缓存（②循环按库逐个建 probe）。
type mirrorProbeCache struct {
	dirs map[string][]string // key: mirrorDir + "\x00" + branch
	scan map[string]bool     // key: mirrorDir + "\x00" + branch + "\x00" + dir
}

func newMirrorProbeCache() *mirrorProbeCache {
	return &mirrorProbeCache{dirs: map[string][]string{}, scan: map[string]bool{}}
}

// mirrorProbe 本地 mirror 探测（已登记库）。cache 为 Discover 单轮作用域缓存。
func mirrorProbe(ctx context.Context, gm *Manager, m *Mirror, cache *mirrorProbeCache) treeProbe {
	return treeProbe{
		dirs: func(branch string) []string {
			key := m.Dir + "\x00" + branch
			if v, ok := cache.dirs[key]; ok {
				return v
			}
			tops, err := m.LsTreeDirs(ctx, gm, branch, "")
			if err != nil {
				return nil // 不缓存失败：下个分支/库可重试
			}
			out := []string{}
			for _, d := range tops {
				if d == "packages" || strings.HasPrefix(d, ".") {
					continue
				}
				out = append(out, d)
			}
			subs, err := m.LsTreeDirs(ctx, gm, branch, "packages")
			if err == nil {
				out = append(out, subs...) // 返回已带 packages/ 前缀
			}
			cache.dirs[key] = out
			return out
		},
		hasScan: func(branch, dir string) bool {
			key := m.Dir + "\x00" + branch + "\x00" + dir
			if v, ok := cache.scan[key]; ok {
				return v
			}
			files, err := m.LsTree(ctx, gm, branch, dir+"/.ohos-scan")
			v := err == nil && len(files) > 0
			cache.scan[key] = v
			return v
		},
	}
}

// ---------- GitCode API ----------

// listOrgRepos 分页拉组织仓列表。
func listOrgRepos(ctx context.Context, token, org string) ([]orgRepo, error) {
	out := []orgRepo{}
	for page := 1; ; page++ {
		u := fmt.Sprintf("https://api.gitcode.com/api/v5/orgs/%s/repos?per_page=100&page=%d", org, page)
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			return nil, err
		}
		var arr []orgRepo
		err = json.NewDecoder(resp.Body).Decode(&arr)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("组织仓列表解析失败: %w", err)
		}
		out = append(out, arr...)
		if len(arr) < 100 {
			return out, nil
		}
	}
}

// listRepoBranches 分页拉仓分支名列表。
func listRepoBranches(ctx context.Context, token, owner, repo string) ([]string, error) {
	out := []string{}
	for page := 1; ; page++ {
		u := fmt.Sprintf("https://api.gitcode.com/api/v5/repos/%s/%s/branches?per_page=100&page=%d", owner, repo, page)
		req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			return nil, err
		}
		var arr []struct {
			Name string `json:"name"`
		}
		err = json.NewDecoder(resp.Body).Decode(&arr)
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("分支列表解析失败: %w", err)
		}
		for _, b := range arr {
			out = append(out, b.Name)
		}
		if len(arr) < 100 {
			return out, nil
		}
	}
}

// ---------- 命名推断（类型/版本/基础分支） ----------

// inferTypeTags 库类型与标签：优先按上游组织（EXAMPLE-RN→rn / EXAMPLE-Flutter→flutter / EXAMPLE-Application*→sdk），
// 父仓未知（非 fork 或 API 未返回 parent）退回仓名前缀（rntpc_→rn / fluttertpc_/flutter_→flutter / 其余→sdk）。
func inferTypeTags(parentOrg, name string) (typ, tags string) {
	switch {
	case parentOrg == "EXAMPLE-RN":
		return "rn", ""
	case parentOrg == "EXAMPLE-Flutter":
		return "flutter", "flutter高优先级"
	case strings.HasPrefix(parentOrg, "EXAMPLE-Application"):
		return "sdk", "SDK高优先级"
	}
	switch {
	case strings.HasPrefix(name, "rntpc_") || strings.HasPrefix(name, "react-native-"):
		return "rn", ""
	case strings.HasPrefix(name, "fluttertpc_") || strings.HasPrefix(name, "flutter_"):
		return "flutter", "flutter高优先级"
	default:
		return "sdk", "SDK高优先级"
	}
}

// inferVersion 分支名尽力解析框架版本，按库类型区分：
// - master 前缀 → master（主干扫描）
// - rnohX.Y 段 → X.Y（RN 框架版本）
// - 裸版本号开头（br_3.27-0909 等）→ X.Y（Flutter SDK 版本 / RN 裸版本分支）
// - v 前缀/含 _ohos 的版本段是**库自身版本号**：仅 SDK 库采用（约定 SDK 填库版本），flutter/rn 留空待人工标注
func inferVersion(branch, libType string) string {
	if strings.HasPrefix(branch, "master") {
		return "master"
	}
	if m := rnohVerRe.FindStringSubmatch(branch); m != nil {
		return m[1]
	}
	if m := bareVerRe.FindStringSubmatch(branch); m != nil {
		return m[1]
	}
	if libType == "sdk" {
		if m := versionRe.FindStringSubmatch(branch); m != nil {
			return m[1]
		}
	}
	return ""
}

// inferBaseBranch 推断基础分支（原仓 A 侧，PR 合入目标）：剥掉结尾日期段后**验证候选分支真实存在**。
// 逐级剥尾段（_ 或 - 分隔），第一个真实存在的即基础分支；验证不过留空待人工标注。
func inferBaseBranch(branch string, all []string) string {
	set := map[string]bool{}
	for _, b := range all {
		set[b] = true
	}
	cand := datedBranchRe.ReplaceAllString(branch, "")
	for cand != "" {
		cand = strings.TrimRight(cand, "_- ")
		if set[cand] {
			return cand
		}
		i := strings.LastIndexAny(cand, "_-")
		if i < 0 {
			break
		}
		cand = cand[:i]
	}
	return ""
}

// validMMDD 校验 4 位月日（01-12 / 01-31）。
func validMMDD(s string) bool {
	if len(s) != 4 {
		return false
	}
	m := int(s[0]-'0')*10 + int(s[1]-'0')
	d := int(s[2]-'0')*10 + int(s[3]-'0')
	return m >= 1 && m <= 12 && d >= 1 && d <= 31
}
