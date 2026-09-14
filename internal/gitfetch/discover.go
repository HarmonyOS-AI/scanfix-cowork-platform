// 自动发现注册（sync.auto_discover 开启时随全量同步末尾执行）：
// ① GitCode 组织仓列表 → 未登记仓先查分支：有日期分支（结尾 MMDD）才自动登记为库并把日期分支登记为批次
//   （无日期分支的仓未被扫描过，不登记不 clone，避免噪音仓浪费 mirror 存储）；
// ② 已登记库的 mirror 全分支 → 新出现的日期分支自动登记为批次。
// upstream 取 fork 父仓，类型按前缀推；自动登记均标记待人工确认（admin 编辑保存即确认），数据照常同步解析。
package gitfetch

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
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

// versionRe 分支名里的框架版本号（0.72 / 3.27 等）。
var versionRe = regexp.MustCompile(`\d+\.\d+`)

// Discover 自动发现注册。返回新登记库数、新登记批次数。
func Discover(ctx context.Context, st *store.Store, gm *Manager, token, org string) (int, int, error) {
	if org == "" {
		org = "example-scan"
	}
	repos, err := listOrgRepos(ctx, token, org)
	if err != nil {
		return 0, 0, err
	}
	libs, err := st.ListLibraries(ctx)
	if err != nil {
		return 0, 0, err
	}
	byURL := map[string]store.Library{}
	for _, l := range libs {
		byURL[strings.TrimSuffix(l.PrivateRepoURL, "/")] = l
	}
	newLibs, newBatches := 0, 0
	for _, r := range repos {
		if r.Path == "" {
			continue
		}
		privateURL := "https://gitcode.com/" + org + "/" + r.Path
		if _, ok := byURL[privateURL]; ok {
			continue
		}
		// 未登记仓：先查分支，有日期分支才登记（无日期分支 = 未扫描过的噪音仓，跳过）
		branches, err := listRepoBranches(ctx, token, org, r.Path)
		if err != nil {
			slog.Error("分支查询失败", "repo", r.Path, "err", err.Error())
			continue
		}
		dated := filterDatedBranches(branches)
		if len(dated) == 0 {
			continue
		}
		upstream := ""
		if r.Parent != nil && r.Parent.FullName != "" {
			upstream = "https://gitcode.com/" + r.Parent.FullName
		}
		typ, tags := inferTypeTags(r.Path)
		id, created, err := st.AutoRegisterLibrary(ctx, r.Path, privateURL, upstream, typ, tags)
		if err != nil {
			slog.Error("自动登记库失败", "repo", r.Path, "err", err.Error())
			continue
		}
		if created {
			newLibs++
			slog.Info("自动发现新库", "library", r.Path, "upstream", upstream)
			st.Audit(ctx, "auto", "auto_register", "library", id,
				map[string]string{"name": r.Path, "private_repo_url": privateURL, "upstream_repo_url": upstream, "project_type": typ})
		}
		for _, br := range dated {
			ok, err := st.AutoRegisterBatch(ctx, id, br, inferVersion(br), batchDateOf(br))
			if err != nil {
				slog.Error("自动登记批次失败", "library", r.Path, "branch", br, "err", err.Error())
				continue
			}
			if ok {
				newBatches++
				st.Audit(ctx, "auto", "auto_register", "scan_batch", id, map[string]string{"library": r.Path, "branch_name": br})
			}
		}
	}
	// 已登记库的分支发现：只处理已有 mirror 的库（本轮同步后 mirror 已新鲜）
	for _, l := range libs {
		m, err := gm.OpenExisting(l.Name)
		if err != nil || m == nil {
			continue // 无 mirror（未同步过）跳过
		}
		branches, err := m.ListBranches(ctx, gm)
		if err != nil {
			slog.Error("分支发现失败", "library", l.Name, "err", err.Error())
			continue
		}
		for _, br := range filterDatedBranches(branches) {
			created, err := st.AutoRegisterBatch(ctx, l.ID, br, inferVersion(br), batchDateOf(br))
			if err != nil {
				slog.Error("自动登记批次失败", "library", l.Name, "branch", br, "err", err.Error())
				continue
			}
			if created {
				newBatches++
				slog.Info("自动发现新批次", "library", l.Name, "branch", br)
				st.Audit(ctx, "auto", "auto_register", "scan_batch", l.ID, map[string]string{"library": l.Name, "branch_name": br})
			}
		}
	}
	if newBatches > 0 {
		slog.Info("自动发现新批次合计", "count", newBatches)
	}
	return newLibs, newBatches, nil
}

// filterDatedBranches 过滤出结尾带合法 MMDD 日期的分支。
func filterDatedBranches(branches []string) []string {
	out := []string{}
	for _, br := range branches {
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

// inferTypeTags 按仓名前缀推断库类型与标签（rntpc_→rn / fluttertpc_/flutter_→flutter / 其余→sdk）。
func inferTypeTags(name string) (typ, tags string) {
	switch {
	case strings.HasPrefix(name, "rntpc_"):
		return "rn", ""
	case strings.HasPrefix(name, "fluttertpc_") || strings.HasPrefix(name, "flutter_"):
		return "flutter", "flutter高优先级"
	default:
		return "sdk", "SDK高优先级"
	}
}

// inferVersion 分支名尽力解析框架版本（首个 x.y 数字段；master 前缀归 master；解析不出留空待人工标注）。
func inferVersion(branch string) string {
	if strings.HasPrefix(branch, "master") {
		return "master"
	}
	return versionRe.FindString(branch)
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
