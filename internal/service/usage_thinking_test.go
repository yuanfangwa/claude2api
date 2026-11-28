package service

import (
	"bytes"
	"io"
	"testing"
	"testing/iotest"
	"time"

	"claude2api/internal/repository"
	"claude2api/internal/utils"
)

// captureUsage 让一段上游事件流经过用量采集，返回采集结果。事件结构取自真实抓包。
func captureUsage(t *testing.T, raw string) *repository.UsageRecord {
	t.Helper()
	record := &repository.UsageRecord{CreatedAt: time.Now().UTC()}
	stream := CaptureAccountUsage(io.NopCloser(iotest.OneByteReader(bytes.NewReader([]byte(raw)))), record, 7)
	output, err := io.ReadAll(stream)
	if err != nil {
		t.Fatalf("读取采集流失败: %v", err)
	}
	if err := stream.Close(); err != nil {
		t.Fatalf("关闭采集流失败: %v", err)
	}
	if string(output) != raw {
		t.Fatalf("采集改变了事件流")
	}
	return record
}

const (
	summaryStream = `event: message_start
data: {"type":"message_start","message":{"model":"claude-sonnet-5-5"}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_summary_delta","summary":{"summary":"正在准备写入。"}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_summary_delta","summary":{"summary":"正在编写页面。"}}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"<final_answer>done</final_answer>"}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null,"stop_details":null}}

event: message_stop
data: {"type":"message_stop"}

`
	refusalStream = `event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"<think"}}

event: content_block_stop
data: {"type":"content_block_stop","index":1}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"refusal","stop_sequence":null,"stop_details":{"type":"refusal","category":"reasoning_extraction","explanation":"Sonnet 5.5's safeguards flagged this message."}}}

event: message_stop
data: {"type":"message_stop"}

`
)

// 思考摘要会作为思考文本输出给客户端，用量统计也要把它们计入思考 token。
func TestCaptureAccountUsage_ThinkingSummaryDelta_CountedAsThinkingTokens(t *testing.T) {
	record := captureUsage(t, summaryStream)
	if record.ThinkingTokens != utils.EstimateTokens("正在准备写入。正在编写页面。") {
		t.Fatalf("思考摘要应计入思考 token: %+v", record.TextUsage)
	}
	if record.OutputTokens != utils.EstimateTokens("<final_answer>done</final_answer>") || !record.Success {
		t.Fatalf("正常结束的流应计入输出 token 并记为成功: %+v", record.TextUsage)
	}
}

// 上游以 refusal 结束时，这次调用不能记为成功。
func TestCaptureAccountUsage_Refusal_NotRecordedAsSuccess(t *testing.T) {
	record := captureUsage(t, refusalStream)
	if record.Success {
		t.Fatalf("refusal 不应记为成功: %+v", record.TextUsage)
	}
}
