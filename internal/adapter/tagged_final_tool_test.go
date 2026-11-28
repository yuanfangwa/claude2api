package adapter

import "testing"

func toolCallsIn(ev []TaggedStreamEvent) []TaggedToolCall {
	var calls []TaggedToolCall
	for _, e := range ev {
		if e.Type == EventToolCall {
			calls = append(calls, TaggedToolCall{Name: e.Name, Arguments: e.Arguments})
		}
	}
	return calls
}

// 模型先对用户说一句、再调用工具：两者都要交付，不能因为 final_answer 在前就丢掉工具调用。
func TestTaggedStreamParser_FinalAnswerThenToolCall_DeliversBoth(t *testing.T) {
	ev := feedAll(t, `<final_answer>我先读一下配置</final_answer>`, "\n\n", `<tool_ca`, `lls>[{"name":"Read","arguments":{"path":"a"}}]</tool_calls>`)
	if got := collectText(ev); got != "我先读一下配置" {
		t.Fatalf("final_answer 文本不匹配: %q", got)
	}
	calls := toolCallsIn(ev)
	if len(calls) != 1 || calls[0].Name != "Read" || calls[0].Arguments["path"] != "a" {
		t.Fatalf("final_answer 之后的工具调用被丢弃: %+v", calls)
	}
}

// final_answer 之后只有工具调用能被放行，其它内容仍然忽略。
func TestTaggedStreamParser_NonToolContentAfterFinalAnswer_Ignored(t *testing.T) {
	cases := []struct{ name, stream string }{
		{"trailing prose", `<final_answer>done</final_answer> trailing prose`},
		{"dangling tool call", `<final_answer>done</final_answer><tool_calls>[{"name":"Re`},
		{"broken tool json", `<final_answer>done</final_answer><tool_calls>not json</tool_calls>`},
		{"second final answer", `<final_answer>done</final_answer><final_answer>again</final_answer>`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := feedAll(t, tc.stream)
			if got := collectText(ev); got != "done" {
				t.Fatalf("final_answer 之后的内容不应输出: %q", got)
			}
			if calls := toolCallsIn(ev); len(calls) != 0 {
				t.Fatalf("不应产生工具调用: %+v", calls)
			}
		})
	}
}

// 非流式解析：final_answer 后紧跟工具调用时两者都要返回。
func TestParseTaggedOutput_FinalAnswerThenToolCall_ReturnsBoth(t *testing.T) {
	out, err := ParseTaggedOutput("<final_answer>我先读一下配置</final_answer>\n\n<tool_calls>[{\"name\":\"Read\",\"arguments\":{\"path\":\"a\"}}]</tool_calls>")
	if err != nil {
		t.Fatalf("不应返回错误: %v", err)
	}
	if out.FinalAnswer != "我先读一下配置" || !out.HasFinal {
		t.Fatalf("final_answer 丢失: %+v", out)
	}
	if !out.IsToolCall() || len(out.ToolCalls) != 1 || out.ToolCalls[0].Name != "Read" || out.ToolCalls[0].Arguments["path"] != "a" {
		t.Fatalf("final_answer 之后的工具调用被丢弃: %+v", out)
	}
}

// 非流式解析：final_answer 之后的坏内容不能让整段输出降级成原始文本。
func TestParseTaggedOutput_BrokenContentAfterFinalAnswer_KeepsFinalAnswer(t *testing.T) {
	cases := []struct{ name, raw string }{
		{"trailing prose", "<final_answer>done</final_answer> trailing prose"},
		{"dangling tool call", "<final_answer>done</final_answer><tool_calls>[{\"name\":\"Re"},
		{"broken tool json", "<final_answer>done</final_answer><tool_calls>not json</tool_calls>"},
		{"second final answer", "<final_answer>done</final_answer><final_answer>again</final_answer>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := ParseTaggedOutput(tc.raw)
			if err != nil {
				t.Fatalf("不应返回错误: %v", err)
			}
			if out.FinalAnswer != "done" || out.IsToolCall() {
				t.Fatalf("final_answer 之后的内容不应进入结果: %+v", out)
			}
		})
	}
}
