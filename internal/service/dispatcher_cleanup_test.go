package service

import (
	"errors"
	"fmt"
	"testing"
)

// 一次发送结束后是否清理已创建的会话：成功要清理；上游拒绝了本次回复也要清理，
// 否则拒绝会在账号上留下半截会话；其它失败沿用原有行为。
func TestConversationCleanupDue(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"success", nil, true},
		{"upstream refusal", fmt.Errorf("请求失败: %w", fmt.Errorf("%w: reasoning_extraction", ErrUpstreamRefusal)), true},
		{"other failure", errors.New("rate limit exceeded"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := conversationCleanupDue(tc.err); got != tc.want {
				t.Fatalf("conversationCleanupDue(%v) = %v，应为 %v", tc.err, got, tc.want)
			}
		})
	}
}
