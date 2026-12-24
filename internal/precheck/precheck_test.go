// ParseJSONOutput 容错解析测试：codefence、前后散文、嵌套括号、转义引号、非法输入降级。
package precheck

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"scanfix/internal/config"
)

type jsonPayload struct {
	Title string `json:"title"`
	Links []struct {
		ID         string  `json:"id"`
		Confidence float64 `json:"confidence"`
	} `json:"links"`
}

func TestParseJSONOutput(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		wantErr   string // 非空=期望报错（包含该子串）
		wantTitle string
		wantLinks int
	}{
		{"正常JSON", `{"title":"t","links":[{"id":"a","confidence":0.9}]}`, "", "t", 1},
		{"json代码围栏", "结果：\n```json\n{\"title\":\"f\",\"links\":[{\"id\":\"b\",\"confidence\":0.5}]}\n```\n完", "", "f", 1},
		{"裸代码围栏", "```\n{\"title\":\"p\",\"links\":[]}\n```", "", "p", 0},
		{"前后散文", "分析结果如下：\n{\"title\":\"prose\",\"links\":[]}\n以上是预审结论。", "", "prose", 0},
		{"字符串内花括号不干扰配对", `{"title":"含 } 与 { 的字符串","links":[]}`, "", "含 } 与 { 的字符串", 0},
		{"嵌套对象", `{"title":"nest","links":[{"id":"x","confidence":0.7}],"extra":{"a":{"b":1}}}`, "", "nest", 1},
		{"转义引号", `{"title":"他说 \"你好\" 结束","links":[]}`, "", `他说 "你好" 结束`, 0},
		{"首个对象后内容忽略", `{"title":"first","links":[]} 补充说明 {"title":"second"}`, "", "first", 0},
		{"完全非法输入", "完全不是 JSON，没有任何对象", "无 JSON 对象", "", 0},
		{"未闭合对象", `{"title":"x","links":[`, "未闭合", "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var v jsonPayload
			err := ParseJSONOutput(tc.input, &v)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("应报错含 %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("解析失败: %v", err)
			}
			if v.Title != tc.wantTitle {
				t.Errorf("title=%q, want %q", v.Title, tc.wantTitle)
			}
			if len(v.Links) != tc.wantLinks {
				t.Errorf("links=%d, want %d", len(v.Links), tc.wantLinks)
			}
		})
	}

	t.Run("后端失败输出尾部诊断", func(t *testing.T) {
		writeSh := func(name, body string) string {
			p := filepath.Join(t.TempDir(), name)
			if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			return p
		}
		badB := config.PrecheckBackend{
			Name: "bad",
			Bin:  writeSh("bad.sh", "printf 'HEADMARKER_"+strings.Repeat("x", 1200)+" AUTH_TOKEN_EXPIRED 登录态失效' >&2\nexit 1"),
		}
		badJSONB := config.PrecheckBackend{
			Name: "badjson",
			Bin:  writeSh("badjson.sh", "echo '这不是JSON输出：模型返回被截断'"),
		}
		okB := config.PrecheckBackend{
			Name: "ok",
			Bin:  writeSh("ok.sh", "echo '{\"title\":\"ok\",\"links\":[]}'"),
		}
		ctx := context.Background()
		p := &Prechecker{strategy: "fallback", timeout: 5 * time.Second, sem: make(chan struct{}, 1)}

		// RunJSON 单后端 exit 1：错误里带 stderr 尾部关键原因，且长输出已截断不含前段填充
		p.backends = []config.PrecheckBackend{badB}
		var v1 jsonPayload
		err := p.RunJSON(ctx, "p", &v1)
		if err == nil || !strings.Contains(err.Error(), "AUTH_TOKEN_EXPIRED") || !strings.Contains(err.Error(), "输出尾部") {
			t.Fatalf("RunJSON 失败错误应含 stderr 尾部原因: %v", err)
		}
		if strings.Contains(err.Error(), "HEADMARKER") || len([]rune(err.Error())) > 400 {
			t.Fatalf("长输出应按尾部 300 rune 截断，不应包含开头填充: runes=%d", len([]rune(err.Error())))
		}

		// RunJSON 主失败降级次成功仍正常返回
		p.backends = []config.PrecheckBackend{badB, okB}
		var v2 jsonPayload
		if err := p.RunJSON(ctx, "p", &v2); err != nil || v2.Title != "ok" {
			t.Fatalf("RunJSON 降级成功不应受影响: v=%+v err=%v", v2, err)
		}

		// runBackend 执行失败与输出解析失败都附输出尾部（覆盖 JSON 未闭合定位场景）
		if _, _, err := p.runBackend(ctx, badB, "p"); err == nil || !strings.Contains(err.Error(), "执行失败") || !strings.Contains(err.Error(), "AUTH_TOKEN_EXPIRED") {
			t.Fatalf("runBackend 执行失败缺少输出尾部: %v", err)
		}
		if _, _, err := p.runBackend(ctx, badJSONB, "p"); err == nil || !strings.Contains(err.Error(), "输出尾部") || !strings.Contains(err.Error(), "模型返回被截断") {
			t.Fatalf("runBackend 解析失败缺少输出尾部: %v", err)
		}

		// RunJSON 解析失败分支同样带输出尾部；多后端全失败组合错误包含各后端尾部且长度有界
		unclosedB := config.PrecheckBackend{
			Name: "unclosed",
			Bin:  writeSh("unclosed.sh", "printf '{\"title\":\"断掉的回复'"),
		}
		p.backends = []config.PrecheckBackend{unclosedB}
		var v3 jsonPayload
		err = p.RunJSON(ctx, "p", &v3)
		if err == nil || !strings.Contains(err.Error(), "输出尾部") || !strings.Contains(err.Error(), "断掉的回复") {
			t.Fatalf("RunJSON 解析失败应带输出尾部: %v", err)
		}
		p.backends = []config.PrecheckBackend{badB, unclosedB}
		err = p.RunJSON(ctx, "p", &v3)
		if err == nil || !strings.Contains(err.Error(), "全部后端失败") || !strings.Contains(err.Error(), "AUTH_TOKEN_EXPIRED") || !strings.Contains(err.Error(), "断掉的回复") {
			t.Fatalf("多后端全失败应聚合各自尾部: %v", err)
		}
		if len([]rune(err.Error())) > 1200 {
			t.Fatalf("多后端组合错误长度应受尾部上限约束，实际 runes=%d", len([]rune(err.Error())))
		}

		// outputTail 直接单测：rune 截断不断多字节、剥离 ESC/C0/双向控制符、非法 UTF-8 转合法、超长输出内存有界
		tail := outputTail([]byte("前  \x1b[31m红\x1b[0m\u202e尾🙂🙂🙂"), 3)
		if tail != "🙂🙂🙂" {
			t.Fatalf("emoji 尾部按 rune 截断不符: %q", tail)
		}
		cleanTail := outputTail([]byte("a\x07\u202eb\n\tc"), 300)
		if cleanTail != "ab c" {
			t.Fatalf("控制字符与空白压缩不符: %q", cleanTail)
		}
		if ansiTail := outputTail([]byte("\x1b[31mred\x1b[0m"), 300); strings.ContainsRune(ansiTail, 0x1b) {
			t.Fatalf("ESC 控制符必须被剥离: %q", ansiTail)
		}
		if badUTF := outputTail(append([]byte{0xff, 0xfe}, []byte("好坏")...), 10); !utf8.ValidString(badUTF) || !strings.Contains(badUTF, "好") {
			t.Fatalf("非法 UTF-8 处理后应为合法字符串并保留有效尾部: %q", badUTF)
		}
		huge := append(bytes.Repeat([]byte("噪音行填充内容\n"), 200000), []byte("末尾关键原因")...)
		if bigTail := outputTail(huge, errorTailMaxRunes); !strings.HasSuffix(bigTail, "末尾关键原因") || len([]rune(bigTail)) > errorTailMaxRunes {
			t.Fatalf("大输出尾部关键内容应保留且 rune 长度不超上限: runes=%d", len([]rune(bigTail)))
		}
	})
}
