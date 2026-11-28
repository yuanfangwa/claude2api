package adapter

import (
	"strings"
	"testing"
)

// 同一段模型输出，流式与非流式两个解析器必须给出相同的文字和工具调用，
// 否则同一个请求换个调用方式结果就不同。
func TestTaggedParsers_SameOutput_ReturnsSameTextAndToolCalls(t *testing.T) {
	calls := `[{"name":"Read","arguments":{"path":"a"}}]`
	call := `{"name":"Read","arguments":{"path":"a"}}`
	cases := []struct {
		name, output, wantText string
		wantCalls              int
	}{
		{"final answer then tool_calls", `<final_answer>msg</final_answer><tool_calls>` + calls + `</tool_calls>`, "msg", 1},
		{"final answer then single tool_call", `<final_answer>msg</final_answer><tool_call>` + call + `</tool_call>`, "msg", 1},
		{"native thinking then final answer then tool_calls", `<think>summary</think><final_answer>msg</final_answer><tool_calls>` + calls + `</tool_calls>`, "summarymsg", 1},
		{"stray think tag between", `<final_answer>msg</final_answer><think>stray</think><tool_calls>` + calls + `</tool_calls>`, "msg", 1},
		{"stray closing tag between", `<final_answer>msg</final_answer></think><tool_calls>` + calls + `</tool_calls>`, "msg", 1},
		{"prose between", "<final_answer>msg</final_answer> okay, now the call:\n<tool_calls>" + calls + `</tool_calls>`, "msg", 1},
		{"second final answer then tool_calls", `<final_answer>msg</final_answer><final_answer>again</final_answer><tool_calls>` + calls + `</tool_calls>`, "msg", 1},
		{"final answer with trailing prose", `<final_answer>done</final_answer> trailing prose`, "done", 0},
		{"broken tool block after final answer", `<final_answer>done</final_answer><tool_calls>not json</tool_calls>`, "done", 0},
		{"dangling tool block after final answer", `<final_answer>done</final_answer><tool_calls>[{"name":"Re`, "done", 0},
		{"second final answer only", `<final_answer>done</final_answer><final_answer>again</final_answer>`, "done", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := ParseTaggedOutput(tc.output)
			if err != nil {
				t.Fatalf("非流式解析不应返回错误: %v", err)
			}
			// 流式把各块文字依次吐出，非流式把思考和回答分成两个字段，比较时拼在一起。
			if text := parsed.Thinking + parsed.FinalAnswer; text != tc.wantText || len(parsed.ToolCalls) != tc.wantCalls {
				t.Fatalf("非流式: 文字 %q（应为 %q），工具调用 %d 个（应为 %d）", text, tc.wantText, len(parsed.ToolCalls), tc.wantCalls)
			}

			events := feedAll(t, strings.Split(tc.output, "")...)
			if got := collectText(events); got != tc.wantText {
				t.Fatalf("流式: 文字 %q（应为 %q）", got, tc.wantText)
			}
			if got := len(toolCallsIn(events)); got != tc.wantCalls {
				t.Fatalf("流式: 工具调用 %d 个（应为 %d）", got, tc.wantCalls)
			}
		})
	}
}
