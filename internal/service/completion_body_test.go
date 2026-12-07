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
	if body["effort"] != "extra" {
		t.Fatalf("effort 应原样透传, 得到 %v", body["effort"])
	}
	if body["thinking_mode"] != "auto" {
		t.Fatalf("effort 下应携带 thinking_mode=auto, 得到 %v", body["thinking_mode"])
	}
}
