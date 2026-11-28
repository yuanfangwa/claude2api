package adapter

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"claude2api/internal/service"

	"github.com/gin-gonic/gin"
)

const (
	textBeforeTool  = "我先查一下上海的天气"
	weatherToolBody = `,"tools":[{"type":"function","function":{"name":"weather","parameters":{"type":"object"}}}]`
)

func callHandler(t *testing.T, handler gin.HandlerFunc, body string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	handler(c)
	return w.Code, w.Body.String()
}

// 上游在调用工具前先给用户留了一句话。
func stubTextBeforeToolReply(t *testing.T) {
	t.Helper()
	old := runner
	runner = testRunner(func(_ string, _ service.Prompt, emit func(string)) (service.CompletionResult, error) {
		emit("<final_answer>" + textBeforeTool + "</final_answer>")
		emit("\n\n")
		emit(`<tool_calls>[{"name":"weather","arguments":{"city":"上海"}}]</tool_calls>`)
		return service.CompletionResult{StatusCode: http.StatusOK}, nil
	})
	t.Cleanup(func() { runner = old })
}

func TestAPI_TextBeforeToolCall_StreamKeepsBoth(t *testing.T) {
	stubTextBeforeToolReply(t)
	cases := []struct {
		name, body string
		handler    gin.HandlerFunc
		want       []string
	}{
		{"chat", `{"stream":true,"messages":[{"role":"user","content":"weather"}]` + weatherToolBody + `}`, OpenAIChat,
			[]string{textBeforeTool, `"tool_calls"`, `"finish_reason":"tool_calls"`}},
		{"responses", `{"stream":true,"input":"weather"` + weatherToolBody + `}`, OpenAIResponses,
			[]string{textBeforeTool, `"type":"function_call"`}},
		{"messages", `{"stream":true,"messages":[{"role":"user","content":"weather"}]` + weatherToolBody + `}`, AnthropicMessages,
			[]string{textBeforeTool, `"type":"tool_use"`, `"stop_reason":"tool_use"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := callHandler(t, tc.handler, tc.body)
			if code != http.StatusOK {
				t.Fatalf("status=%d body=%s", code, body)
			}
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Fatalf("流式输出缺少 %q:\n%s", want, body)
				}
			}
		})
	}
}

func TestAPI_TextBeforeToolCall_MessagesNonStreamKeepsBoth(t *testing.T) {
	stubTextBeforeToolReply(t)
	_, body := callHandler(t, AnthropicMessages, `{"messages":[{"role":"user","content":"weather"}]`+weatherToolBody+`}`)
	var res struct {
		Content []struct {
			Type  string         `json:"type"`
			Text  string         `json:"text"`
			Name  string         `json:"name"`
			Input map[string]any `json:"input"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatalf("响应不是合法 JSON: %v\n%s", err, body)
	}
	if res.StopReason != "tool_use" {
		t.Fatalf("stop_reason 应为 tool_use: %q\n%s", res.StopReason, body)
	}
	if len(res.Content) != 2 || res.Content[0].Type != "text" || res.Content[0].Text != textBeforeTool ||
		res.Content[1].Type != "tool_use" || res.Content[1].Name != "weather" || res.Content[1].Input["city"] != "上海" {
		t.Fatalf("应依次输出文字块和 tool_use 块:\n%s", body)
	}
}

func TestAPI_TextBeforeToolCall_ChatNonStreamKeepsBoth(t *testing.T) {
	stubTextBeforeToolReply(t)
	_, body := callHandler(t, OpenAIChat, `{"messages":[{"role":"user","content":"weather"}]`+weatherToolBody+`}`)
	var res struct {
		Choices []struct {
			Message struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatalf("响应不是合法 JSON: %v\n%s", err, body)
	}
	if len(res.Choices) != 1 {
		t.Fatalf("应有一个 choice:\n%s", body)
	}
	choice := res.Choices[0]
	if choice.FinishReason != "tool_calls" || len(choice.Message.ToolCalls) != 1 || choice.Message.ToolCalls[0].Function.Name != "weather" ||
		choice.Message.Content != textBeforeTool {
		t.Fatalf("应同时带上有 tool_calls 的结构和给用户的文字:\n%s", body)
	}
}

func TestAPI_TextBeforeToolCall_ResponsesNonStreamKeepsBoth(t *testing.T) {
	stubTextBeforeToolReply(t)
	_, body := callHandler(t, OpenAIResponses, `{"input":"weather"`+weatherToolBody+`}`)
	var res struct {
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			Name string `json:"name"`
		} `json:"output"`
		OutputText string `json:"output_text"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatalf("响应不是合法 JSON: %v\n%s", err, body)
	}
	if len(res.Output) != 2 || res.Output[0].Type != "message" || len(res.Output[0].Content) != 1 ||
		res.Output[0].Content[0].Text != textBeforeTool || res.Output[1].Type != "function_call" || res.Output[1].Name != "weather" ||
		res.OutputText != textBeforeTool {
		t.Fatalf("应依次输出 message 项和 function_call 项:\n%s", body)
	}
}

// 模型输出了空的 final_answer：不能给客户端一个空字符串或一个空的消息项。
func TestAPI_EmptyFinalAnswerBeforeToolCall_OmitsEmptyText(t *testing.T) {
	old := runner
	runner = testRunner(func(_ string, _ service.Prompt, emit func(string)) (service.CompletionResult, error) {
		emit(`<final_answer>  </final_answer><tool_calls>[{"name":"weather","arguments":{"city":"上海"}}]</tool_calls>`)
		return service.CompletionResult{StatusCode: http.StatusOK}, nil
	})
	t.Cleanup(func() { runner = old })

	t.Run("chat", func(t *testing.T) {
		_, body := callHandler(t, OpenAIChat, `{"messages":[{"role":"user","content":"weather"}]`+weatherToolBody+`}`)
		if !strings.Contains(body, `"content":null`) || !strings.Contains(body, `"tool_calls"`) {
			t.Fatalf("content 应为 null 且带 tool_calls:\n%s", body)
		}
	})
	t.Run("responses", func(t *testing.T) {
		_, body := callHandler(t, OpenAIResponses, `{"input":"weather"`+weatherToolBody+`}`)
		var res struct {
			Output []struct {
				Type string `json:"type"`
			} `json:"output"`
			OutputText string `json:"output_text"`
		}
		if err := json.Unmarshal([]byte(body), &res); err != nil {
			t.Fatalf("响应不是合法 JSON: %v\n%s", err, body)
		}
		if len(res.Output) != 1 || res.Output[0].Type != "function_call" || res.OutputText != "" {
			t.Fatalf("应只有 function_call 项:\n%s", body)
		}
	})
	t.Run("messages", func(t *testing.T) {
		_, body := callHandler(t, AnthropicMessages, `{"messages":[{"role":"user","content":"weather"}]`+weatherToolBody+`}`)
		var res struct {
			Content []struct {
				Type string `json:"type"`
			} `json:"content"`
		}
		if err := json.Unmarshal([]byte(body), &res); err != nil {
			t.Fatalf("响应不是合法 JSON: %v\n%s", err, body)
		}
		if len(res.Content) != 1 || res.Content[0].Type != "tool_use" {
			t.Fatalf("应只有 tool_use 块:\n%s", body)
		}
	})
}

// 服务会把上游的原生思考包成 <think> 文本，后面紧跟给用户的话和工具调用：三段都要送到客户端。
func TestAPI_NativeThinkingTextAndToolCall_KeepsAllThree(t *testing.T) {
	old := runner
	runner = testRunner(func(_ string, _ service.Prompt, emit func(string)) (service.CompletionResult, error) {
		emit("<think> native summary </think>\n")
		emit("<final_answer>" + textBeforeTool + "</final_answer>")
		emit(`<tool_calls>[{"name":"weather","arguments":{"city":"上海"}}]</tool_calls>`)
		return service.CompletionResult{StatusCode: http.StatusOK}, nil
	})
	t.Cleanup(func() { runner = old })
	body := `{"messages":[{"role":"user","content":"weather"}]` + weatherToolBody + `}`

	t.Run("messages stream", func(t *testing.T) {
		code, out := callHandler(t, AnthropicMessages, `{"stream":true,`+body[1:])
		if code != http.StatusOK {
			t.Fatalf("status=%d body=%s", code, out)
		}
		for _, want := range []string{"native summary", textBeforeTool, `"type":"tool_use"`, `"stop_reason":"tool_use"`} {
			if !strings.Contains(out, want) {
				t.Fatalf("流式输出缺少 %q:\n%s", want, out)
			}
		}
	})
	t.Run("messages non-stream", func(t *testing.T) {
		_, out := callHandler(t, AnthropicMessages, body)
		var res struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
				Name string `json:"name"`
			} `json:"content"`
			StopReason string `json:"stop_reason"`
		}
		if err := json.Unmarshal([]byte(out), &res); err != nil {
			t.Fatalf("响应不是合法 JSON: %v\n%s", err, out)
		}
		if len(res.Content) != 3 || res.Content[0].Type != "text" || res.Content[0].Text != "native summary" ||
			res.Content[1].Type != "text" || res.Content[1].Text != textBeforeTool ||
			res.Content[2].Type != "tool_use" || res.Content[2].Name != "weather" || res.StopReason != "tool_use" {
			t.Fatalf("应依次输出思考、给用户的话、tool_use:\n%s", out)
		}
	})
}
