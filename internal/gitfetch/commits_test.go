// 修复 commit 识别纯逻辑测试：三级判定（作者黑名单→白名单→前缀黑名单→纯产物目录）、
// unquoteGitPath 八进制解码、parseLog 的 %x1e/%x1f + numstat 解析、直推 first-parent 集合。
package gitfetch

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestIsFixCommit 三级判定矩阵（设计 7.3 + 作者白名单管控）。
func TestIsFixCommit(t *testing.T) {
	fix := Commit{SHA: "a", AuthorName: "Zhang San", AuthorEmail: "zs@corp.com",
		Subject: "fix: 修复崩溃", Files: []string{"src/main.ts"}}
	cases := []struct {
		name      string
		c         Commit
		prefixes  []string
		authors   []string
		whitelist []string
		want      bool
	}{
		{"无过滤放行", fix, nil, nil, nil, true},
		{"作者黑名单命中 email", fix, nil, []string{"ZS@corp.com"}, nil, false}, // 大小写不敏感
		{"作者黑名单带空格命中", fix, nil, []string{" zs@corp.com "}, nil, false},
		{"作者黑名单未命中", fix, nil, []string{"other@corp.com"}, nil, true},
		{"白名单按 email 命中", fix, nil, nil, []string{"zs@corp.com"}, true},
		{"白名单按 name 命中", fix, nil, nil, []string{"zhang san"}, true},
		{"白名单未命中", fix, nil, nil, []string{"li si", "ls@corp.com"}, false},
		{"白名单内空串不算命中", fix, nil, nil, []string{"", " "}, false},
		{"前缀黑名单命中", fix, []string{"fix:"}, nil, nil, false},
		{"前缀黑名单未命中", fix, []string{"chore(vodscan):"}, nil, nil, true},
		{"subject 前导空格先 Trim 再比前缀", Commit{Subject: "  chore: add .ohos-scan", Files: []string{"src/a.ts"}},
			[]string{"chore:"}, nil, nil, false},
		{"纯产物目录（仓根）", Commit{Subject: "x", Files: []string{".ohos-scan/test-cases.json", "outputs/x.hap"}}, nil, nil, nil, false},
		{"纯产物目录（多包仓嵌套）", Commit{Subject: "x", Files: []string{"packages/p/.ohos-scan/review/a.json", "packages/p/bug_demo/data/cases.ts"}}, nil, nil, nil, false},
		{"纯产物目录（暂存目录）", Commit{Subject: "x", Files: []string{".bug_demo.building-abc/entry.hap"}}, nil, nil, nil, false},
		{"仅元文件", Commit{Subject: "x", Files: []string{".gitattributes", ".gitignore"}}, nil, nil, nil, false},
		{"产物+源码混合算修复", Commit{Subject: "x", Files: []string{".ohos-scan/a.json", "src/fix.ts"}}, nil, nil, nil, true},
		{"无文件列表不做产物判定", Commit{Subject: "x"}, nil, nil, nil, true},
		{"全 8 类产物目录之一 fixed-hap", Commit{Subject: "x", Files: []string{"fixed-hap/signed.hap"}}, nil, nil, nil, false},
		{"fix_verify 也算产物", Commit{Subject: "x", Files: []string{"fix_verify/test-cases.json"}}, nil, nil, nil, false},
		{"形似但非产物目录", Commit{Subject: "x", Files: []string{"src/outputs_helper.ts"}}, nil, nil, nil, true},
	}
	for _, tc := range cases {
		if got := IsFixCommitWithWhitelist(tc.c, tc.prefixes, tc.authors, tc.whitelist); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	// 优先级：作者黑名单先于白名单（同时命中应判否）
	if IsFixCommitWithWhitelist(fix, nil, []string{"zs@corp.com"}, []string{"zs@corp.com"}) {
		t.Error("黑名单应优先于白名单")
	}
}

// TestUnquoteGitPath git core.quotepath 的 C 风格引号路径解码（中文路径八进制转义）。
func TestUnquoteGitPath(t *testing.T) {
	cases := []struct{ in, want string }{
		{"src/a.ts", "src/a.ts"}, // 无引号原样
		{"", ""},                 // 空串
		{`"`, `"`},               // 长度不足 2 不视为引号
		{`"signed-hap/\347\201\260\347\233\222.hap"`, "signed-hap/灰盒.hap"}, // 八进制 → UTF-8 中文
		{`"a\\b"`, `a\b`},     // 反斜杠转义
		{`"a\"b"`, `a"b`},     // 引号转义
		{"\"a\\nb\"", "a\nb"}, // 换行转义
		{"\"a\\tb\"", "a\tb"}, // 制表转义
		{`"\12"`, `\12`},      // 八进制不足 3 位：原样保留
		{`"\999"`, `\999`},    // 非八进制数字：原样保留
	}
	for _, tc := range cases {
		if got := unquoteGitPath(tc.in); got != tc.want {
			t.Errorf("unquoteGitPath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestParseLog %x1e 分隔 log + numstat 解析：多 commit、二进制文件（- 计数）、畸形记录跳过。
func TestParseLog(t *testing.T) {
	raw := "\x1eaaa111\x1f张三\x1fzs@corp.com\x1f1725000000\x1ffix: 修复崩溃\n" +
		"10\t2\tsrc/main.ts\n" +
		"-\t-\toutputs/x.hap\n" + // 二进制：adds/dels 为 -
		"\x1ebbb222\x1f李四\x1fls@corp.com\x1f1725000100\x1fchore: 提交扫描 HAP 产物\n" +
		"1\t0\t\"signed-hap/\\347\\201\\260.hap\"\n" + // 引号中文路径应解码
		"\x1e畸形记录缺字段\n" // 不足 5 段：跳过

	commits := parseLog(raw)
	if len(commits) != 2 {
		t.Fatalf("应解析 2 条，实际 %d: %+v", len(commits), commits)
	}
	c0 := commits[0]
	if c0.SHA != "aaa111" || c0.AuthorName != "张三" || c0.AuthorEmail != "zs@corp.com" || c0.Subject != "fix: 修复崩溃" {
		t.Errorf("首条字段错: %+v", c0)
	}
	if c0.CommittedAt != 1725000000 {
		t.Errorf("CommittedAt = %d", c0.CommittedAt)
	}
	if len(c0.Files) != 2 || c0.Files[0] != "src/main.ts" || c0.Files[1] != "outputs/x.hap" {
		t.Errorf("Files = %v", c0.Files)
	}
	if c0.DiffStat != "2 files changed, +10 -2" {
		t.Errorf("DiffStat = %q（二进制 - 应计 0）", c0.DiffStat)
	}
	c1 := commits[1]
	if len(c1.Files) != 1 || c1.Files[0] != "signed-hap/灰.hap" {
		t.Errorf("中文路径应解码: %v", c1.Files)
	}
	if c1.DiffStat != "1 files changed, +1 -0" {
		t.Errorf("DiffStat = %q", c1.DiffStat)
	}
	// 空输入 → 空结果
	if got := parseLog(""); len(got) != 0 {
		t.Errorf("空输入应得空结果，实际 %v", got)
	}
}

// newDirectPushTestRepo 临时仓：main 上 base → A(直推)，feat 分支 B 经 --no-ff merge 进 main，再 C(直推)。
// 返回 mirror/manager 与各 sha。
func newDirectPushTestRepo(t *testing.T) (*Mirror, *Manager, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s (%v)", args, out, err)
		}
		return string(out)
	}
	sha := func() string { return strings.TrimSpace(run("rev-parse", "HEAD")) }
	run("init", "-q", "-b", "main", ".")
	run("config", "user.email", "t@t")
	run("config", "user.name", "t")
	shas := map[string]string{}
	write := func(name, content string) {
		if err := os.WriteFile(dir+"/"+name, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("a.txt", "base\n")
	run("add", ".")
	run("commit", "-qm", "base")
	shas["base"] = sha()
	write("a.txt", "base\nA\n")
	run("commit", "-qam", "fix A")
	shas["A"] = sha()
	run("checkout", "-qb", "feat")
	write("b.txt", "B\n")
	run("add", ".")
	run("commit", "-qm", "fix B")
	shas["B"] = sha()
	run("checkout", "-q", "main")
	run("merge", "-q", "--no-ff", "feat", "-m", "Merge PR: fix B")
	write("c.txt", "C\n")
	run("add", ".")
	run("commit", "-qm", "fix C")
	shas["C"] = sha()
	return &Mirror{Dir: dir}, NewManager(t.TempDir(), "", "", ""), shas
}

// TestFirstParentSHAs 直推判定集合：直推的 A/C 在 first-parent --no-merges 链上，
// 经 merge 带入的 B 不在；merge commit 本身被 --no-merges 排除；base..branch 窗口收窄生效。
func TestFirstParentSHAs(t *testing.T) {
	m, gm, shas := newDirectPushTestRepo(t)
	ctx := context.Background()

	set, err := m.FirstParentSHAs(ctx, gm, "main", "", 0)
	if err != nil {
		t.Fatalf("FirstParentSHAs: %v", err)
	}
	for _, k := range []string{"base", "A", "C"} {
		if !set[shas[k]] {
			t.Errorf("%s(%s) 应在 first-parent 集合中", k, shas[k])
		}
	}
	if set[shas["B"]] {
		t.Errorf("B(%s) 经 merge 带入，不应在 first-parent 集合中", shas["B"])
	}

	// base..main 窗口：base 本身被排除，窗口内直推仍在
	win, err := m.FirstParentSHAs(ctx, gm, "main", shas["base"], 0)
	if err != nil {
		t.Fatalf("FirstParentSHAs 窗口: %v", err)
	}
	if win[shas["base"]] {
		t.Error("base..main 窗口不应含 base 本身")
	}
	if !win[shas["A"]] || !win[shas["C"]] {
		t.Error("窗口内直推 A/C 应命中")
	}
	if win[shas["B"]] {
		t.Error("窗口内 merge 带入的 B 不应命中")
	}
}

// TestAuthorIsReviewer 评审人豁免：别名映射命中/原名兜底/大小写不敏感/空 reviewer 不豁免。
func TestAuthorIsReviewer(t *testing.T) {
	byGit := map[string]string{"dev_zhang": "张三", "zhang@corp.com": "张三"}
	cases := []struct {
		name     string
		c        Commit
		reviewer string
		want     bool
	}{
		{"映射命中", Commit{AuthorName: "dev_zhang"}, "张三", true},
		{"映射命中邮箱", Commit{AuthorEmail: "zhang@corp.com"}, "张三", true},
		{"未映射原名兜底", Commit{AuthorName: "李四"}, "李四", true},
		{"大小写不敏感", Commit{AuthorName: "Dev_Zhang"}, "张三", true},
		{"映射到他人", Commit{AuthorName: "dev_zhang"}, "王五", false},
		{"未映射非本人", Commit{AuthorName: "李四"}, "张三", false},
		{"空 reviewer 不豁免", Commit{AuthorName: "张三"}, "", false},
	}
	for _, tc := range cases {
		if got := AuthorIsReviewer(tc.c, tc.reviewer, byGit); got != tc.want {
			t.Errorf("%s: AuthorIsReviewer = %v, want %v", tc.name, got, tc.want)
		}
	}
}
