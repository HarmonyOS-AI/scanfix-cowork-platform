package api

import (
	"fmt"
	"net/http"
	"testing"
)

// TestStatsLibraryFilters 统计页四漏斗/矩阵/成员产出共用库筛选；供应商只能在本方可见集内收窄。
func TestStatsLibraryFilters(t *testing.T) {
	env := newHTTPEnv(t)
	for _, x := range []struct{ id, typ, tags, dev, test string }{
		{env.libA, "rn", "第一批, 高1", "dev1", "test1"},
		{env.libB, "flutter", "第二批,高1", "dev2", "test2"},
		{env.libOwn, "sdk", "第一批", "dev1", "test2"},
	} {
		if _, err := env.st.DB.Exec(`UPDATE libraries SET project_type=?,tags=?,dev_owner=?,test_owner=? WHERE id=?`, x.typ, x.tags, x.dev, x.test, x.id); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{env.findA, env.findOwn} {
		if _, err := env.st.DB.Exec(`UPDATE whitebox_findings SET dev_confirmed_by='dev1',dev_confirmed_at=1 WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
	}
	// 每库各一条黑盒/灰盒用例，以及 dev1 的修复组、PR、测试集产出，覆盖四类 scope 查询路径。
	for _, x := range []struct{ lib, batch, suffix string }{
		{env.libA, env.batchA, "a"}, {env.libB, env.batchB, "b"}, {env.libOwn, env.batchOwn, "own"},
	} {
		stmts := []string{
			`INSERT INTO blackbox_cases(id,batch_id,case_key,title) VALUES('bb-` + x.suffix + `','` + x.batch + `','F-01-01','黑盒')`,
			`INSERT INTO graybox_cases(id,batch_id,case_key,title) VALUES('gb-` + x.suffix + `','` + x.batch + `','GB-C01-001','灰盒')`,
			`INSERT INTO fix_groups(id,library_id,title,dev_confirmed_by,dev_confirmed_at) VALUES('group-` + x.suffix + `','` + x.lib + `','组','dev1',1)`,
			`INSERT INTO upstream_prs(id,library_id,pr_url,pr_author,submitted_by,submitted_at) VALUES('pr-` + x.suffix + `','` + x.lib + `','https://gitcode.test/pr/` + x.suffix + `','dev1','dev1',1)`,
			`INSERT INTO test_suites(id,batch_id,path) VALUES('suite-` + x.suffix + `','` + x.batch + `','fix_verify/test-cases.json')`,
			`INSERT INTO test_suite_cases(id,suite_id,case_key,dev_by,dev_at) VALUES('sc-` + x.suffix + `','suite-` + x.suffix + `','FX-1','dev1',1)`,
		}
		for _, q := range stmts {
			if _, err := env.st.DB.Exec(q); err != nil {
				t.Fatalf("造统计覆盖数据失败: %v\n%s", err, q)
			}
		}
	}
	admin, vendor := env.as(t, "admin"), env.as(t, "vadev")
	for _, tc := range []struct {
		name, query, cookie string
		wantTotal, wantDev  int
	}{
		{"类型 RN", "type=rn", "admin", 1, 1},
		{"类型 Flutter", "type=flutter", "admin", 1, 0},
		{"类型 SDK", "type=sdk", "admin", 1, 1},
		{"标签", "tag=第一批", "admin", 2, 2},
		{"开发责任人", "dev_owner=dev1", "admin", 2, 2},
		{"测试责任人", "test_owner=test2", "admin", 2, 1},
		{"组合条件", "type=rn&tag=第一批&dev_owner=dev1&test_owner=test1", "admin", 1, 1},
		{"无匹配返回零", "type=rn&dev_owner=nobody", "admin", 0, 0},
		{"供应商本方收窄", "tag=第一批", "vendor", 1, 1},
		{"供应商不能越权扩大", "type=flutter", "vendor", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ck := admin
			if tc.cookie == "vendor" {
				ck = vendor
			}
			code, body := env.doMap(t, http.MethodGet, "/api/stats/funnel?"+tc.query, ck, nil)
			if code != 200 {
				t.Fatalf("漏斗状态码=%d body=%v", code, body)
			}
			wb := body["whitebox"].(map[string]any)
			demo := body["demo"].(map[string]any)
			bb := body["blackbox"].(map[string]any)
			gb := body["graybox"].(map[string]any)
			matrix := body["matrix"].([]any)
			if wb["total"] != float64(tc.wantTotal) || demo["total"] != float64(tc.wantTotal) || bb["total"] != float64(tc.wantTotal) || gb["total"] != float64(tc.wantTotal) || len(matrix) != tc.wantTotal {
				t.Fatalf("白盒/demo/黑盒/灰盒/矩阵=%v/%v/%v/%v/%d，期望 %d", wb["total"], demo["total"], bb["total"], gb["total"], len(matrix), tc.wantTotal)
			}
			code, members := env.doMap(t, http.MethodGet, "/api/stats/members?"+tc.query, ck, nil)
			if code != 200 {
				t.Fatalf("成员统计状态码=%d body=%v", code, members)
			}
			if tc.wantTotal == 0 {
				if len(members) != 0 {
					t.Fatalf("零统计时成员产出必须为空，实际 %s", fmt.Sprint(members))
				}
				return
			}
			m, ok := members["dev1"].(map[string]any)
			if !ok || len(members) != 1 {
				t.Fatalf("筛选后应只有 dev1 的产出，实际 %s", fmt.Sprint(members))
			}
			for field, want := range map[string]int{"findings_dev": tc.wantDev, "groups_confirmed": tc.wantTotal, "prs_submitted": tc.wantTotal, "prs_authored": tc.wantTotal, "suite_dev": tc.wantTotal} {
				if got := int(m[field].(float64)); got != want {
					t.Fatalf("dev1.%s=%d，期望 %d（%s）", field, got, want, fmt.Sprint(m))
				}
			}
		})
	}
}
