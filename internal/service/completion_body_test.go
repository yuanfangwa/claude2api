package service

import "testing"

// completionBody 的 effort 透传：未指定时不得发送字段（保持上游默认行为），
// 指定后必须同时带 effort 与 thinking_mode（网页端档位机制，抓包实证）。
func TestCompletionBodyEffort(t *testing.T) {
	plain := completionBody("claude-sonnet-5-5", Prompt{Text: "hi"}, nil, nil)
	if _, ok := plain["effort"]; ok {
		t.Fatal("未指定 effort 时不得发送该字段")
	}
	if _, ok := plain["thinking_mode"]; ok {
		t.Fatal("未指定 effort 时不得发送 thinking_mode")
	}

	p := Prompt{Text: "hi", Effort: "extra"}
	body := completionBody("claude-sonnet-5-5", p, nil, nil)
	// extra 是网页 UI 名的别名，发往上游前必须归一化为线值 xhigh。
	if body["effort"] != "xhigh" {
		t.Fatalf("effort=extra 应归一化为 xhigh 发上游, 得到 %v", body["effort"])
	}
	if body["thinking_mode"] != "auto" {
		t.Fatalf("effort 下应携带 thinking_mode=auto, 得到 %v", body["thinking_mode"])
	}

	// 白名单防御：非法档位（未经 handler 校验混入）不得发往上游。
	bad := completionBody("claude-sonnet-5-5", Prompt{Text: "hi", Effort: "turbo"}, nil, nil)
	if _, ok := bad["effort"]; ok {
		t.Fatal("白名单外的 effort 不得发送")
	}
	if _, ok := bad["thinking_mode"]; ok {
		t.Fatal("白名单外的 effort 不得连带 thinking_mode")
	}
}
