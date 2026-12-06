package adapter

import (
	"os"
	"strings"
	"testing"
)

// loadFixture 读取 testdata 下的真实上游样本。
func loadFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatalf("读取样本失败: %v", err)
	}
	return string(data)
}

// B 类故障（合成样本 embedded_final_answer，复刻线上内嵌形态）：模型把完整合法的
// <tool_calls> 块嵌进了 <final_answer> 内部。流式解析必须把内嵌块捞回为真工具调用，
// 且这些协议原文不能再作为正文文本发给客户端。
func TestStreamEmbeddedToolCallsPromoted(t *testing.T) {
	ev := feedAll(t, loadFixture(t, "embedded_final_answer.txt"))

	calls := toolCallsIn(ev)
	if len(calls) != 1 {
		t.Fatalf("应捞回 1 个工具调用, 得到 %d 个", len(calls))
	}
	if calls[0].Name != "Bash" {
		t.Fatalf("工具名应为 Bash, 得到 %q", calls[0].Name)
	}
	if _, ok := calls[0].Arguments["command"]; !ok {
		t.Fatalf("工具参数应包含 command: %+v", calls[0].Arguments)
	}

	text := collectText(ev)
	if strings.Contains(text, "<tool_calls>") {
		t.Fatal("协议标签不应出现在发给客户端的正文里")
	}
	if strings.Contains(text, "demo-sandbox") {
		t.Fatal("工具参数 JSON 不应出现在发给客户端的正文里")
	}
	if !strings.Contains(text, "三种部署形态都已验证") {
		t.Fatalf("final_answer 的解说文字应保留: %q", text)
	}
}

// 非流式解析与流式保持一致：内嵌块捞回为工具调用，正文剔除协议标签。
func TestParseTolerantEmbeddedToolCallsPromoted(t *testing.T) {
	out := ParseTaggedOutputTolerant(loadFixture(t, "embedded_final_answer.txt"))

	if !out.IsToolCall() || len(out.ToolCalls) != 1 || out.ToolCalls[0].Name != "Bash" {
		t.Fatalf("应捞回 1 个 Bash 工具调用, 得到 %+v", out.ToolCalls)
	}
	if strings.Contains(out.FinalAnswer, "<tool_calls>") {
		t.Fatal("协议标签不应留在 final_answer 文本里")
	}
	if !strings.Contains(out.FinalAnswer, "三种部署形态都已验证") {
		t.Fatalf("解说文字应保留: %q", out.FinalAnswer)
	}
}

// 合成样本：单数形式 <tool_call> 嵌在 final_answer 内部，同样要捞回。
func TestStreamEmbeddedSingleToolCallPromoted(t *testing.T) {
	ev := feedAll(t, `<final_answer>先看一下<tool_call>{"name":"Read","arguments":{"path":"a"}}</tool_call>再看</final_answer>`)

	calls := toolCallsIn(ev)
	if len(calls) != 1 || calls[0].Name != "Read" || calls[0].Arguments["path"] != "a" {
		t.Fatalf("内嵌的单数工具调用应被捞回: %+v", calls)
	}
	if text := collectText(ev); strings.Contains(text, "<tool_call>") {
		t.Fatalf("协议标签不应出现在正文里: %q", text)
	}
}

// A 类故障（合成样本 repair_missing_quote，复刻线上缺引号形态）：工具块 JSON
// 语法坏（首项 new_string 缺开头引号）。定点修复必须还原全部 5 个调用
// （4 个 Edit + 1 个 Bash）且内容与原始意图一致；修复器不得臆造键、
// 不得截断值，更不能把坏块当正文透传。
func TestStreamBrokenJSONRepairedToFiveCalls(t *testing.T) {
	ev := feedAll(t, loadFixture(t, "repair_missing_quote.txt"))

	calls := toolCallsIn(ev)
	if len(calls) != 5 {
		t.Fatalf("应还原 5 个工具调用, 得到 %d 个", len(calls))
	}
	want := []string{"Edit", "Edit", "Edit", "Edit", "Bash"}
	for i, c := range calls {
		if c.Name != want[i] {
			t.Fatalf("第 %d 个调用应为 %s, 得到 %s", i, want[i], c.Name)
		}
	}
	ns, _ := calls[0].Arguments["new_string"].(string)
	if !strings.Contains(ns, "AppError::render(e.to_string())") {
		t.Fatalf("首项 new_string 未被完整还原: %q", ns)
	}
	// 值的前导缩进（冒号后的多个空白属于值）不能丢失。
	if !strings.HasPrefix(ns, "    pub fn render") {
		t.Fatalf("new_string 的缩进丢失: %q", ns[:min(len(ns), 30)])
	}
	// 参数键必须是原始意图里的 4 个，不得混入修复器从代码内容臆造的键。
	if len(calls[0].Arguments) != 4 {
		t.Fatalf("首项参数键数应为 4: %+v", calls[0].Arguments)
	}
	for _, k := range []string{"file_path", "old_string", "new_string", "replace_all"} {
		if _, ok := calls[0].Arguments[k]; !ok {
			t.Fatalf("缺少键 %s: %+v", k, calls[0].Arguments)
		}
	}
	if text := collectText(ev); strings.Contains(text, "<tool_calls>") {
		t.Fatal("协议标签不应出现在发给客户端的正文里")
	}
}

// 非流式与流式一致：坏 JSON 修复后还原全部调用。
func TestParseTolerantBrokenJSONRepaired(t *testing.T) {
	out := ParseTaggedOutputTolerant(loadFixture(t, "repair_missing_quote.txt"))
	if !out.IsToolCall() || len(out.ToolCalls) != 5 {
		t.Fatalf("应还原 5 个工具调用, 得到 %+v", out.ToolCalls)
	}
}

// L3(a)：两级修复都无法还原时，只要能从原文辨认出唯一工具名，就以
// {"raw": 原文} 为参数发出该调用——客户端 schema 校验会回喂错误，
// 模型在下一轮对话里自行修正，而不是整轮作废。
func TestStreamUnrepairableJSONKeepsToolNameAsRawCall(t *testing.T) {
	ev := feedAll(t, `<tool_calls>garbage prose with "name":"Edit" inside</tool_calls>`)

	calls := toolCallsIn(ev)
	if len(calls) != 1 || calls[0].Name != "Edit" {
		t.Fatalf("应发出 1 个 Edit 兜底调用: %+v", calls)
	}
	rawArg, _ := calls[0].Arguments["raw"].(string)
	if !strings.Contains(rawArg, "garbage prose") {
		t.Fatalf("raw 参数应保留原文: %+v", calls[0].Arguments)
	}
	if text := collectText(ev); strings.Contains(text, "<tool_calls>") {
		t.Fatal("协议原文不应作为正文透传")
	}
}

// 流在上游提前断开、工具块未闭合：收尾时尝试修复解析（库能补全括号），
// 能还原就交付调用，不再输出半截协议原文。
func TestStreamTruncatedToolJSONCompletesViaRepair(t *testing.T) {
	ev := feedAll(t, `<tool_calls>[{"name":"Read","arguments":{"path":"a"}`)

	calls := toolCallsIn(ev)
	if len(calls) != 1 || calls[0].Name != "Read" || calls[0].Arguments["path"] != "a" {
		t.Fatalf("截断块应修复还原: %+v", calls)
	}
	if text := collectText(ev); strings.Contains(text, "<tool_calls>") {
		t.Fatal("半截协议原文不应作为正文透传")
	}
}

// salvageToolNamesFromRaw：唯一名字可兜底；多个名字或没有名字都不可。
func TestSalvageToolNamesFromRaw(t *testing.T) {
	if calls, ok := salvageToolNamesFromRaw(`prose {"name":"Edit","arguments":{"x":1`); !ok || calls[0].Name != "Edit" {
		t.Fatalf("唯一名字应可兜底: %+v ok=%v", calls, ok)
	}
	if _, ok := salvageToolNamesFromRaw(`[{"name":"Edit"},{"name":"Bash"}]`); ok {
		t.Fatal("多个名字不可兜底")
	}
	if _, ok := salvageToolNamesFromRaw(`nothing here`); ok {
		t.Fatal("无名字不可兜底")
	}
}

// 六类常见坏 JSON 形态都要能修复还原出合法调用。
func TestParseToolCallsBlockRepairsCommonDefects(t *testing.T) {
	cases := []struct {
		name, raw string
		wantP     any
	}{
		{"缺失值引号", `[{"name":"Read","arguments":{"p": hello}}]`, "hello"},
		{"未转义换行", "[{\"name\":\"Read\",\"arguments\":{\"p\":\"a\nb\"}}]", "a\nb"},
		{"尾逗号", `[{"name":"Read","arguments":{"p":"a"}},]`, "a"},
		{"截断未闭合", `[{"name":"Read","arguments":{"p":"a"}`, "a"},
		{"单引号", `[{'name':'Read','arguments':{'p':'a'}}]`, "a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls, err := parseToolCallsBlock(tc.raw)
			if err != nil {
				t.Fatalf("应修复成功: %v", err)
			}
			if len(calls) != 1 || calls[0].Name != "Read" {
				t.Fatalf("应还原 1 个 Read 调用: %+v", calls)
			}
			if calls[0].Arguments["p"] != tc.wantP {
				t.Fatalf("参数 p 应为 %v: %+v", tc.wantP, calls[0].Arguments)
			}
		})
	}
	// 单数形式 + python 字面量：True 翻译为 JSON 布尔 true。
	call, err := parseToolCallBlock(`{"name":"Read","arguments":{"p":True}}`)
	if err != nil || call[0].Name != "Read" || call[0].Arguments["p"] != true {
		t.Fatalf("True 字面量应修复为布尔: %+v err=%v", call, err)
	}
}
