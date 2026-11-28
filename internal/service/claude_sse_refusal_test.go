package service

import (
	"errors"
	"strings"
	"testing"
)

// 上游以 refusal 结束时，已经输出的内容是被掐断的半截，不能当成完整回复交给客户端，
// 要把上游给出的拒绝原因作为错误返回。事件序列取自真实抓包。
func TestParseCompletionSSE_StopReason_RefusalBecomesError(t *testing.T) {
	cases := []struct {
		name, stopReason, stopDetails, wantErr string
	}{
		{"refusal", "refusal", `,"stop_details":{"type":"refusal","category":"reasoning_extraction","explanation":"Sonnet 5.5's safeguards flagged this message."}`, "reasoning_extraction"},
		{"refusal without details", "refusal", ``, "refusal"},
		{"normal end", "end_turn", `,"stop_details":null`, ""},
		{"tool use", "tool_use", `,"stop_details":null`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Join([]string{
				`event: content_block_start`,
				`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
				``,
				`event: content_block_delta`,
				`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"<think"}}`,
				``,
				`event: content_block_stop`,
				`data: {"type":"content_block_stop","index":1}`,
				``,
				`event: message_delta`,
				`data: {"type":"message_delta","delta":{"stop_reason":"` + tc.stopReason + `","stop_sequence":null` + tc.stopDetails + `}}`,
				``,
				`event: message_stop`,
				`data: {"type":"message_stop"}`,
				``,
			}, "\n")

			err := parseCompletionSSE(strings.NewReader(raw), func(string) {})
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("stop_reason=%s 不应返回错误: %v", tc.stopReason, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !errors.Is(err, ErrUpstreamRefusal) {
				t.Fatalf("refusal 应返回带原因（%s）且可被识别的拒绝错误，实际: %v", tc.wantErr, err)
			}
		})
	}
}
