// 解析输出等价性对比测试：临时 git 仓铺五类产物（含 review 主通道与 crash/malfunction 兜底、
// bug-demo 三种格式中的 index/chunk 两种），同一批产物分别走「逐文件 git show」与
// 「cat-file --batch 批读」两条读取通道，断言各 Parse* 输出逐项完全一致。
package parser

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"scanfix/internal/gitfetch"
)

// buildParseRepo 建临时 git 仓并把 files 提交到指定分支。
func buildParseRepo(t *testing.T, branch string, files map[string]string) (*gitfetch.Mirror, *gitfetch.Manager) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
	}
	run("init", "-q", "-b", branch, ".")
	run("config", "user.email", "t@t")
	run("config", "user.name", "t")
	for p, c := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("add", ".")
	run("commit", "-qm", "init")
	return &gitfetch.Mirror{Dir: dir}, gitfetch.NewManager(t.TempDir(), "", "", "")
}

// reviewChannelFiles review 主通道 + bug-demo index 格式 + 黑盒/灰盒/测试集/报告全量产物。
// review-finding-0001.json 故意不写尾换行，校验批读按 size 精确截取。
func reviewChannelFiles() map[string]string {
	return map[string]string{
		".ohos-scan/review/current/manifest.json": `{"review_run_id":"run1"}`,
		".ohos-scan/review/runs/run1/stages/review-findings.json": `{"findings":[
			{"id":"C01-M01-P01-01","title":"空指针崩溃","problem_type":"crash","file":"findings/review-finding-0001.json"},
			{"id":"C01-M01-P01-002","title":"按钮无响应","problem_type":"malfunction","file":"findings/review-finding-0002.json"},
			{"id":"C01-M01-P01-003","title":"仅索引条目","problem_type":"crash"}
		]}`,
		".ohos-scan/review/runs/run1/stages/findings/review-finding-0001.json": `{"id":"C01-M01-P01-01","title":"空指针崩溃","description":"d1","problem_type":"crash","checklist_category":"cat1","primary_location":{"file":"a.ets","line":12,"symbol":"foo"}}`,
		".ohos-scan/review/runs/run1/stages/findings/review-finding-0002.json": `{"id":"C01-M01-P01-002","title":"按钮无响应","description":"d2","problem_type":"malfunction","checklist_category":"cat2","primary_location":{"file":"b.ets","line":34,"symbol":"bar"}}
`,
		".ohos-scan/review/runs/run1/stages/review-ledger.json": `{"count":1,"items":[{"finding_ref":"C01-M01-P01-01","source_scanner":"review","original_id":"O1","original_title":"ot","decision":"retain","decision_stage":"external-input","disposition":"covered","problem_type":"crash","decision_reason":{"status":"ok","reason":"r1"},"dedup":{"action":"duplicate","duplicate_of":"X","reason":"same"}}]}`,
		"bug_demo/bug-demo-cases/index.json": `{"cases":[
			{"case_id":"BUG-DEMO-crash-C01-M01-P01-01","finding_id":"C01-M01-P01-01","title":"demo1","file":"items/0001.json"},
			{"case_id":"BUG-DEMO-malfunction-C01-M01-P01-002","finding_id":"C01-M01-P01-002","title":"demo2"}
		]}`,
		"bug_demo/bug-demo-cases/items/0001.json": `{"case_id":"BUG-DEMO-crash-C01-M01-P01-01","finding_id":"C01-M01-P01-01","title":"demo1"}`,
		"outputs/entry-whitebox.hap":              "fake-hap",
		".ohos-scan/test-cases.json":              `{"suite":{"id":"s","name":"n"},"modules":[{"moduleCode":"M01","moduleName":"模块一","test_cases":[{"id":"F-01-01","title":"t1","level":"L0","assertionStrength":"strong","test_steps":[{"action":"a","checkpoint":"c"}],"expected_result":"ok"}]}]}`,
		".ohos-scan/demo-gen.json":                `{"compilationStatus":"pass"}`,
		".ohos-scan/graybox-cases.json": `{"classes":[{"class_id":"C01","class_name":"Cls","cases":[
			{"case_id":"GB-C01-001","title":"g1","public_api":"api","trigger":"tr","expected_result":"e","failure_result":"f","page_path":"p","risk_category":"r"}
		]}]}`,
		".ohos-scan/graybox-report.md":  "# 灰盒简报\n| 用例 | 标题 | 归属公开成员 | 风险路径（源码依据） |\n| GB-C01-001 | g1 | api | p |\n",
		".ohos-scan/demo-gen-report.md": "# demo 报告\n",
		"fix_verify/test-cases.json":    `{"suite":{"id":"v","name":"v"},"cases":[{"id":"V-01","title":"vt","related":["C01-M01-P01-01","不存在"],"expected_result":"ok"}]}`,
	}
}

// fallbackChannelFiles 无 review 产物：crash/malfunction 兜底（含跨扫描器同 id 去重）+ chunk 格式 bug-demo。
func fallbackChannelFiles() map[string]string {
	return map[string]string{
		".ohos-scan/crash/run20260901/stages/findings/index.json": `{"findings":[
			{"id":"CR-1","title":"崩溃一","problem_type":"crash","file":"cr-1.json"}
		]}`,
		".ohos-scan/crash/run20260901/stages/findings/cr-1.json": `{"id":"CR-1","title":"崩溃一","description":"cd","problem_type":"crash","primary_location":{"file":"c.ets","line":1,"symbol":"cf"}}`,
		".ohos-scan/malfunction/run20260902/stages/findings/index.json": `{"findings":[
			{"id":"CR-1","title":"崩溃一（重叠应去重）","problem_type":"crash","file":"mf-cr1.json"},
			{"id":"MF-1","title":"故障一","file":"mf-1.json"}
		]}`,
		".ohos-scan/malfunction/run20260902/stages/findings/mf-cr1.json": `{"id":"CR-1","title":"不应被采用","problem_type":"crash"}`,
		".ohos-scan/malfunction/run20260902/stages/findings/mf-1.json":   `{"id":"MF-1","title":"故障一","description":"md","primary_location":{"file":"m.ets","line":2,"symbol":"mf"}}`,
		"bug_demo/data/testCases.ts":                                     "export const testCases = [];\n",
		"bug_demo/data/cases/chunk_0001.ts":                              `export const casesChunk0001 = [{"id":"BUG-DEMO-crash-CR-1","displayId":"CR-1","title":"dc","expectedResult":"e"}];`,
		"bug_demo/entry-default-unsigned.hap":                            "fake-hap2",
	}
}

// compareReaders 同一批产物走两条读取通道，逐项断言各 Parse* 输出完全一致。
func compareReaders(t *testing.T, m *gitfetch.Mirror, gm *gitfetch.Manager, branch string) {
	t.Helper()
	ctx := context.Background()
	plain := &reader{ctx: ctx, gm: gm, m: m, branch: branch} // 逐文件 git show（旧通道）
	batch := newReader(ctx, gm, m, branch, "")               // cat-file --batch 批读（新通道）
	if batch.cf == nil {
		t.Fatal("批读进程未启动")
	}
	defer batch.close()

	eq := func(name string, a, b any) {
		t.Helper()
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s 两通道输出不一致:\n  show = %+v\n  batch= %+v", name, a, b)
		}
	}

	pw, perr := ParseWhitebox(plain)
	bw, berr := ParseWhitebox(batch)
	if perr != nil || berr != nil {
		t.Fatalf("ParseWhitebox err: show=%v batch=%v", perr, berr)
	}
	eq("ParseWhitebox", pw, bw)

	pl, perr := ParseReviewLedger(plain)
	bl, berr := ParseReviewLedger(batch)
	if perr != nil || berr != nil {
		t.Fatalf("ParseReviewLedger err: show=%v batch=%v", perr, berr)
	}
	eq("ParseReviewLedger", pl, bl)

	pd, perr := ParseBugDemo(plain)
	bd, berr := ParseBugDemo(batch)
	if perr != nil || berr != nil {
		t.Fatalf("ParseBugDemo err: show=%v batch=%v", perr, berr)
	}
	eq("ParseBugDemo", pd, bd)

	pbb, perr := ParseBlackbox(plain)
	bbb, berr := ParseBlackbox(batch)
	if perr != nil || berr != nil {
		t.Fatalf("ParseBlackbox err: show=%v batch=%v", perr, berr)
	}
	eq("ParseBlackbox", pbb, bbb)

	pgb, perr := ParseGraybox(plain)
	bgb, berr := ParseGraybox(batch)
	if perr != nil || berr != nil {
		t.Fatalf("ParseGraybox err: show=%v batch=%v", perr, berr)
	}
	eq("ParseGraybox", pgb, bgb)

	pr, perr := ParseReports(plain)
	br, berr := ParseReports(batch)
	if perr != nil || berr != nil {
		t.Fatalf("ParseReports err: show=%v batch=%v", perr, berr)
	}
	eq("ParseReports", pr, br)

	pts, pok, perr := ParseTestSuite(plain)
	bts, bok, berr := ParseTestSuite(batch)
	if perr != nil || berr != nil || pok != bok {
		t.Fatalf("ParseTestSuite: show=(%v,%v) batch=(%v,%v)", pok, perr, bok, berr)
	}
	eq("ParseTestSuite", pts, bts)
}

// TestBatchReadParityReviewChannel review 主通道（热点：每条 finding 一次批读）+ 全产物类型。
func TestBatchReadParityReviewChannel(t *testing.T) {
	m, gm := buildParseRepo(t, "br_test_0101", reviewChannelFiles())
	compareReaders(t, m, gm, "br_test_0101")
}

// TestBatchReadParityFallbackChannel crash/malfunction 兜底（每条至多 2 次批读 + 去重）+ chunk bug-demo。
func TestBatchReadParityFallbackChannel(t *testing.T) {
	m, gm := buildParseRepo(t, "master_fb_0102", fallbackChannelFiles())
	compareReaders(t, m, gm, "master_fb_0102")
}

// TestBatchReadParityEmptyRepo 产物整类缺失：两通道都应解析为空。
func TestBatchReadParityEmptyRepo(t *testing.T) {
	m, gm := buildParseRepo(t, "br_empty_0103", map[string]string{"README.md": "# r\n"})
	compareReaders(t, m, gm, "br_empty_0103")
}
