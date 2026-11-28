package adapter

import (
	"net/http"
	"strings"
	"testing"

	"claude2api/internal/service"

	"github.com/gin-gonic/gin"
)

const emptyUpstreamMessage = "上游没有返回任何文本内容"

// 上游一个字都没返回（例如内容进了网页版的内置工具）。
func stubEmptyReply(t *testing.T) {
	t.Helper()
	old := runner
	runner = testRunner(func(_ string, _ service.Prompt, _ func(string)) (service.CompletionResult, error) {
		return service.CompletionResult{StatusCode: http.StatusOK}, nil
	})
	t.Cleanup(func() { runner = old })
}

// 空输出不能当成一次成功的空回复，否则客户端拿到的是一条空消息。
func TestAPI_EmptyUpstreamOutput_NonStreamReturnsError(t *testing.T) {
	stubEmptyReply(t)
	cases := []struct {
		name, body string
		handler    gin.HandlerFunc
	}{
		{"chat", `{"messages":[{"role":"user","content":"hi"}]}`, OpenAIChat},
		{"chat with tools", `{"messages":[{"role":"user","content":"weather"}]` + weatherToolBody + `}`, OpenAIChat},
		{"responses", `{"input":"hi"}`, OpenAIResponses},
		{"responses with tools", `{"input":"weather"` + weatherToolBody + `}`, OpenAIResponses},
		{"messages", `{"messages":[{"role":"user","content":"hi"}]}`, AnthropicMessages},
		{"messages with tools", `{"messages":[{"role":"user","content":"weather"}]` + weatherToolBody + `}`, AnthropicMessages},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := callHandler(t, tc.handler, tc.body)
			if code != http.StatusBadGateway {
				t.Fatalf("空输出应返回 502，实际 status=%d body=%s", code, body)
			}
			if !strings.Contains(body, emptyUpstreamMessage) {
				t.Fatalf("错误信息应说明上游没有返回文本:\n%s", body)
			}
		})
	}
}

// 流式的响应头已先发出，状态码只能是 200，所以要求流里明确报告这个错误。
func TestAPI_EmptyUpstreamOutput_StreamReportsError(t *testing.T) {
	stubEmptyReply(t)
	cases := []struct {
		name, body string
		handler    gin.HandlerFunc
	}{
		{"chat", `{"stream":true,"messages":[{"role":"user","content":"hi"}]}`, OpenAIChat},
		{"chat with tools", `{"stream":true,"messages":[{"role":"user","content":"weather"}]` + weatherToolBody + `}`, OpenAIChat},
		{"responses", `{"stream":true,"input":"hi"}`, OpenAIResponses},
		{"responses with tools", `{"stream":true,"input":"weather"` + weatherToolBody + `}`, OpenAIResponses},
		{"messages", `{"stream":true,"messages":[{"role":"user","content":"hi"}]}`, AnthropicMessages},
		{"messages with tools", `{"stream":true,"messages":[{"role":"user","content":"weather"}]` + weatherToolBody + `}`, AnthropicMessages},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := callHandler(t, tc.handler, tc.body)
			if code != http.StatusOK {
				t.Fatalf("status=%d body=%s", code, body)
			}
			if !strings.Contains(body, emptyUpstreamMessage) {
				t.Fatalf("流式输出应明确报告上游没有返回文本:\n%s", body)
			}
		})
	}
}

// 停止词一开始就命中、正文被全部截掉：上游确实返回过文本，不算空输出。
func TestAPI_StopSequenceCuttingAllText_IsNotRejectedAsEmpty(t *testing.T) {
	old := runner
	runner = testRunner(func(_ string, _ service.Prompt, emit func(string)) (service.CompletionResult, error) {
		emit("STOP and everything after it")
		return service.CompletionResult{StatusCode: http.StatusOK}, nil
	})
	t.Cleanup(func() { runner = old })

	code, body := callHandler(t, OpenAIChat, `{"messages":[{"role":"user","content":"hi"}],"stop":"STOP"}`)
	if code != http.StatusOK {
		t.Fatalf("停止词截掉正文不应判为上游空输出: status=%d body=%s", code, body)
	}
	if !strings.Contains(body, `"content":""`) {
		t.Fatalf("正文应被停止词截空:\n%s", body)
	}
}
