package service

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

// 换号重试对传输层瞬时错误按档位退避（先短歇再长歇），让重试能跨过
// 数十秒的出口断流窗口；非瞬时错误不等待，业务失败换号即可。
func TestRetryBackoffFor(t *testing.T) {
	eof := &wrappedEOF{}
	cases := []struct {
		name    string
		attempt int
		err     error
		want    time.Duration
	}{
		{"first transient failure waits short", 0, eof, 3 * time.Second},
		{"second transient failure waits long", 1, eof, 15 * time.Second},
		{"beyond schedule no wait", 2, eof, 0},
		{"business error no wait", 0, errors.New("上游返回 429"), 0},
		{"deadline is transient", 1, context.DeadlineExceeded, 15 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := retryBackoffFor(tc.attempt, tc.err); got != tc.want {
				t.Fatalf("retryBackoffFor(%d, %v) = %v，应为 %v", tc.attempt, tc.err, got, tc.want)
			}
		})
	}
}

type wrappedEOF struct{}

func (*wrappedEOF) Error() string { return `Get "https://claude.ai/new": EOF` }
func (*wrappedEOF) Unwrap() error { return io.EOF }
