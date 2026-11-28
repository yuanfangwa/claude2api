package service

import (
	"encoding/json"
	"strings"
	"testing"
)

// 带客户端工具时不给上游开网页版内置工具，模型只能用文字回答，内容不会进 Artifacts；
// 普通聊天保持原样。
func TestCompletionBody_ToolsFollowClientTools(t *testing.T) {
	cases := []struct {
		name        string
		clientTools bool
		wantTools   string
	}{
		{"client tools present", true, ""},
		{"plain chat", false, "web_search_v0,artifacts_v0,repl_v0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(completionBody("claude-sonnet-5", Prompt{Text: "hi", ClientTools: tc.clientTools}, nil, nil))
			if err != nil {
				t.Fatalf("请求体序列化失败: %v", err)
			}
			var body struct {
				Tools []struct {
					Type string `json:"type"`
				} `json:"tools"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Fatalf("请求体不是合法 JSON: %v", err)
			}
			var got []string
			for _, tool := range body.Tools {
				got = append(got, tool.Type)
			}
			if toolTypes := strings.Join(got, ","); toolTypes != tc.wantTools {
				t.Fatalf("上游 tools 应为 %q, 实际 %q:\n%s", tc.wantTools, toolTypes, raw)
			}
			if strings.Contains(string(raw), `"tools":null`) {
				t.Fatalf("tools 必须是数组而不是 null:\n%s", raw)
			}
		})
	}
}
