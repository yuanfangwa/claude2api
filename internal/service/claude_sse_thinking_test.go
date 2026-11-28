package service

import (
	"strings"
	"testing"
)

// 上游以「思考摘要」事件给出思考过程时，要转成 <think> 文本输出。
// 协议不再要求模型自己写 <think>（会触发推理提取防护），这是客户端看到思考过程的唯一来源。
func TestParseCompletionSSE_ThinkingSummaryDelta_EmittedAsThinkText(t *testing.T) {
	raw := strings.Join([]string{
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","summaries":[],"truncated":true}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_summary_delta","summary":{"summary":"正在准备写入。"}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_summary_delta","summary":{"summary":"正在编写页面。"}}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"<final_answer>done</final_answer>"}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")

	var got strings.Builder
	if err := parseCompletionSSE(strings.NewReader(raw), func(s string) { got.WriteString(s) }); err != nil {
		t.Fatalf("parseCompletionSSE 不应返回错误: %v", err)
	}
	want := "<think> 正在准备写入。正在编写页面。</think>\n<final_answer>done</final_answer>"
	if got.String() != want {
		t.Fatalf("思考摘要应转成 <think> 文本:\n got=%q\nwant=%q", got.String(), want)
	}
}
