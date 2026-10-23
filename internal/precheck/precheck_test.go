// ParseJSONOutput 容错解析测试：codefence、前后散文、嵌套括号、转义引号、非法输入降级。
package precheck

import (
	"strings"
	"testing"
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
}
