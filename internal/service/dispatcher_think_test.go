package service

import "testing"

// 思考判定：-thinking 后缀或显式 effort 任一存在即视为思考请求；
// 客户端只传 effort 不带后缀时也应开启思考。
func TestRequestThinking(t *testing.T) {
	cases := []struct {
		name   string
		model  string
		effort string
		want   bool
	}{
		{"带后缀", "claude-sonnet-5-5-thinking", "", true},
		{"仅 effort", "claude-sonnet-5-5", "high", true},
		{"后缀+effort", "claude-sonnet-5-5-thinking", "extra", true},
		{"都没有", "claude-sonnet-5-5", "", false},
		{"空白 effort 视为未指定", "claude-sonnet-5-5", "  ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := requestThinking(tc.model, Prompt{Effort: tc.effort}); got != tc.want {
				t.Fatalf("requestThinking(%q, effort=%q) = %v, 应为 %v", tc.model, tc.effort, got, tc.want)
			}
		})
	}
}
