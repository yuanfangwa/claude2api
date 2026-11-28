package adapter

import "testing"

// 只有带了客户端工具的请求才标记 ClientTools：它决定上游请求是否关闭网页版内置工具。
func TestBuildToolPrompt_WithClientTools_FlagsPrompt(t *testing.T) {
	msgs := []Message{{Role: "user", Content: "hi"}}
	tools := []map[string]any{{"type": "function", "function": map[string]any{"name": "Read", "parameters": map[string]any{"type": "object"}}}}

	withTools, err := buildPrompt(msgs, nil, tools, true, nil)
	if err != nil {
		t.Fatalf("buildPrompt 不应返回错误: %v", err)
	}
	if !withTools.ClientTools {
		t.Fatal("带客户端工具的请求应标记 ClientTools")
	}

	withoutTools, err := buildPrompt(msgs, nil, nil, true, nil)
	if err != nil {
		t.Fatalf("buildPrompt 不应返回错误: %v", err)
	}
	if withoutTools.ClientTools {
		t.Fatal("不带客户端工具的请求不应标记 ClientTools")
	}
}
