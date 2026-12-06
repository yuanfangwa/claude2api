package adapter

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	"claude2api/internal/service"
)

// 失败请求对外呈现的状态码：CompletionError 自带 >=400（如 429）时沿用，
// 其余（含 WarmUp 等未到达上游的失败，StatusCode 为 0）一律视为 502，
// 让调用日志记录与客户端实际收到的一致。
func TestFinalFailureStatus(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"warmup eof maps to bad gateway", fmt.Errorf("请求失败: %w", errors.New(`Get "https://claude.ai/new": EOF`)), http.StatusBadGateway},
		{"upstream 429 preserved", &service.CompletionError{StatusCode: http.StatusTooManyRequests, Err: errors.New("rate limited")}, http.StatusTooManyRequests},
		{"upstream 5xx preserved", &service.CompletionError{StatusCode: 500, Err: errors.New("boom")}, 500},
		{"wrapped completion error preserved", fmt.Errorf("请求失败: %w", &service.CompletionError{StatusCode: 429, Err: errors.New("rate limited")}), http.StatusTooManyRequests},
		{"plain error maps to bad gateway", errors.New("something broke"), http.StatusBadGateway},
		{"nil maps to bad gateway", nil, http.StatusBadGateway},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := finalFailureStatus(tc.err); got != tc.want {
				t.Fatalf("finalFailureStatus(%v) = %d，应为 %d", tc.err, got, tc.want)
			}
		})
	}
}
