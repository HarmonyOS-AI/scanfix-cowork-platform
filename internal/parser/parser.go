// Package parser 解析 VOD-SCAN 产物（白盒问题/白盒Demo/黑盒用例/灰盒用例/验证测试集），
// 输入是批次分支上的 git mirror（不 checkout），输出结构化条目交 store 自然键 upsert。
// 每类产物都可能整类缺失：缺失 = 返回空，不报错。
package parser

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"scanfix/internal/gitfetch"
	"scanfix/internal/store"
)

// reader 封装分支上的文件读取（git show / ls-tree）。
// productPrefix：多包仓的产物根前缀（如 packages/share_plus/，空=仓根）；
// show 入参/ls 返回值都保持仓根相对口径（ls 返回时剥掉前缀），解析器逻辑对多包透明。
type reader struct {
	ctx    context.Context
	gm     *gitfetch.Manager
	m      *gitfetch.Mirror
	branch string
	prefix string
	cf     *gitfetch.CatFile // cat-file --batch 批读进程（nil=逐文件 git show）
}

func newReader(ctx context.Context, gm *gitfetch.Manager, m *gitfetch.Mirror, branch, productPath string) *reader {
	p := ""
	if productPath != "" {
		p = strings.TrimSuffix(productPath, "/") + "/"
	}
	r := &reader{ctx: ctx, gm: gm, m: m, branch: branch, prefix: p}
	// 一个解析会话一个批读进程（每读一文件省一次 fork/exec）；启动失败不致命，退回逐文件 git show
	if cf, err := m.StartCatFile(gm); err != nil {
		slog.Warn("cat-file 批读启动失败，退回逐文件 git show", "branch", branch, "err", err.Error())
	} else {
		r.cf = cf
	}
	return r
}

// close 回收批读进程（防僵尸）。
func (r *reader) close() {
	if r.cf != nil {
		if err := r.cf.Close(); err != nil {
			slog.Warn("cat-file 批读进程关闭异常", "branch", r.branch, "err", err.Error())
		}
		r.cf = nil
	}
}

// show 读分支上某文件；不存在返回 (nil, false, nil)。
func (r *reader) show(path string) ([]byte, bool, error) {
	if r.cf != nil {
		return r.cf.Read(r.ctx, r.branch, r.prefix+path)
	}
	return r.m.Show(r.ctx, r.gm, r.branch, r.prefix+path)
}

// ls 列出 prefix 目录下全部文件相对路径（递归，剥掉产物前缀）；目录不存在返回空。
func (r *reader) ls(prefix string) ([]string, error) {
	files, err := r.m.LsTree(r.ctx, r.gm, r.branch, r.prefix+prefix)
	if err != nil {
		return nil, err
	}
	if r.prefix == "" {
		return files, nil
	}
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, strings.TrimPrefix(f, r.prefix))
	}
	return out, nil
}

// ParseBatch 编排五类产物解析并入库。单类失败记日志继续其他类，最后返回首个错误。
func ParseBatch(ctx context.Context, st *store.Store, gm *gitfetch.Manager, m *gitfetch.Mirror, b store.ScanBatch) error {
	r := newReader(ctx, gm, m, b.BranchName, b.ProductPath)
	defer r.close()
	var firstErr error
	fail := func(kind string, err error) {
		if err == nil {
			return
		}
		slog.Error("产物解析失败", "batch", b.BranchName, "kind", kind, "err", err.Error())
		if firstErr == nil {
			firstErr = fmt.Errorf("%s: %w", kind, err)
		}
	}

	// 1. 白盒问题（review 优先，crash/malfunction/fault-analysis 兜底）；解析成功即入库（含空集）——空集也要触发收敛软删，保证只留当前产物有效集
	findings, err := ParseWhitebox(r)
	if err != nil {
		fail("whitebox", err)
	} else {
		if _, err := st.UpsertFindings(ctx, b.ID, findings); err != nil {
			fail("whitebox 入库", err)
		}
	}

	// 1b. 复核台账（review-ledger.json，老批次无台账属正常）
	ledger, err := ParseReviewLedger(r)
	if err != nil {
		fail("review-ledger", err)
	} else if len(ledger) > 0 {
		if _, err := st.UpsertReviewLedger(ctx, b.ID, ledger); err != nil {
			fail("review-ledger 入库", err)
		}
	}

	// 2. 白盒 Bug Demo（依赖白盒问题做 finding 关联）；空集同样入库触发收敛
	demos, err := ParseBugDemo(r)
	if err != nil {
		fail("bugdemo", err)
	} else {
		keyMap, kerr := st.FindingIDMap(ctx, b.ID)
		if kerr != nil {
			fail("bugdemo 关联查询", kerr)
		} else {
			rows := make([]store.DemoIngest, len(demos))
			for i := range demos {
				if demos[i].FindingID == "" && demos[i].FindingRef != "" {
					demos[i].FindingID = keyMap[demos[i].FindingRef]
				}
				rows[i] = demos[i].DemoIngest
			}
			if _, err := st.UpsertDemos(ctx, b.ID, rows); err != nil {
				fail("bugdemo 入库", err)
			}
		}
	}

	// 3. 黑盒用例（含 demo-gen 编译状态）
	bbCases, err := ParseBlackbox(r)
	if err != nil {
		fail("blackbox", err)
	} else {
		if _, err := st.UpsertBlackboxCases(ctx, b.ID, bbCases); err != nil {
			fail("blackbox 入库", err)
		}
	}

	// 4. 灰盒用例（仅解析报告中的用例表格，无表格留空）
	gbCases, err := ParseGraybox(r)
	if err != nil {
		fail("graybox", err)
	} else {
		if _, err := st.UpsertGrayboxCases(ctx, b.ID, gbCases); err != nil {
			fail("graybox 入库", err)
		}
	}

	// 5. 验证测试集（fix_verify/test-cases.json，可能不存在）
	suite, ok, err := ParseTestSuite(r)
	if err != nil {
		fail("testsuite", err)
	} else if ok {
		keySet, kerr := st.ItemKeySet(ctx, b.ID)
		if kerr != nil {
			fail("testsuite 关联查询", kerr)
		} else {
			suite.MarkUnmatchedRelated(keySet)
			cases := make([]store.TestSuiteCaseIngest, len(suite.Cases))
			for i := range suite.Cases {
				cases[i] = suite.Cases[i].TestSuiteCaseIngest
			}
			if _, err := st.UpsertTestSuite(ctx, b.ID, suite.Path, b.HeadSHA, cases); err != nil {
				fail("testsuite 入库", err)
			}
		}
	}

	// 6. 批次报告（.ohos-scan/ 下 md 报告原文落库）
	reports, err := ParseReports(r)
	if err != nil {
		fail("reports", err)
	} else if err := st.UpsertReports(ctx, b.ID, reports); err != nil {
		fail("reports 入库", err)
	}

	slog.Info("产物解析完成", "batch", b.BranchName,
		"whitebox", len(findings), "bugdemo", len(demos),
		"blackbox", len(bbCases), "graybox", len(gbCases), "testsuite", ok, "reports", len(reports))
	return firstErr
}
