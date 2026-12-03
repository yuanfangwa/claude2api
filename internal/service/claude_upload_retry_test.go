package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"
)

const uploadTestImageBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="

// stubDoResult 编排一次 Do 的行为：err 优先，否则回 status/body。
type stubDoResult struct {
	err    error
	status int
	body   string
}

// stubUploadClient 内嵌真实底层客户端，仅按脚本覆写 Do；记录每次请求的
// body 与 ContentLength，用于断言重试时请求被完整重建。
type stubUploadClient struct {
	tlsclient.HttpClient
	mu      sync.Mutex
	script  []stubDoResult
	bodies  []string
	lengths []int64
}

func (s *stubUploadClient) Do(req *fhttp.Request) (*fhttp.Response, error) {
	s.mu.Lock()
	idx := len(s.bodies)
	body, _ := io.ReadAll(req.Body)
	_ = req.Body.Close()
	s.bodies = append(s.bodies, string(body))
	s.lengths = append(s.lengths, req.ContentLength)
	s.mu.Unlock()

	if idx >= len(s.script) {
		return nil, fmt.Errorf("stub 脚本耗尽，第 %d 次调用无编排结果", idx+1)
	}
	result := s.script[idx]
	if result.err != nil {
		return nil, result.err
	}
	return &fhttp.Response{
		StatusCode: result.status,
		Header:     fhttp.Header{},
		Body:       io.NopCloser(strings.NewReader(result.body)),
		Request:    req,
	}, nil
}

func TestIsTransientTransportError(t *testing.T) {
	wrappedEOF := &url.Error{Op: "Post", URL: "https://claude.ai/api/org/upload", Err: io.EOF}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"bare EOF", io.EOF, true},
		{"url.Error wrapped EOF", wrappedEOF, true},
		{"http2 stream protocol error", errors.New(`Post "https://claude.ai/api/x/completion": stream error: stream ID 5; PROTOCOL_ERROR`), true},
		{"connection reset", errors.New("read tcp 1.2.3.4:5->6.7.8.9:443: connection reset by peer"), true},
		{"broken pipe", errors.New("write tcp 1.2.3.4:5->6.7.8.9:443: broken pipe"), true},
		{"deadline exceeded", context.DeadlineExceeded, true},
		{"client timeout", errors.New("context deadline exceeded (Client.Timeout exceeded while awaiting headers)"), true},
		{"closed connection", errors.New("use of closed network connection"), true},
		{"tls certificate", errors.New("tls: bad certificate"), false},
		{"plain business error", errors.New("上传文件 HTTP 413: too large"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isTransientTransportError(tc.err); got != tc.want {
				t.Fatalf("isTransientTransportError(%v) = %v，应为 %v", tc.err, got, tc.want)
			}
		})
	}
}

// 上传遇到传输层瞬时错误（如代理/边缘断流导致的 EOF）时应重建请求重试，
// 而不是把偶发故障直接抛给调用方。
func TestUploadFileRetriesOnEOF(t *testing.T) {
	restore := shortenUploadRetryDelay(t)
	defer restore()

	stub := &stubUploadClient{script: []stubDoResult{
		{err: &url.Error{Op: "Post", URL: "https://claude.ai/api/org-1/upload", Err: io.EOF}},
		{status: 200, body: `{"file_uuid":"file-1"}`},
	}}
	claudeAI := newClaudeAIWithClient(stub, "sk-ant-test", "", "user@example.com", "org-1")

	uuids, err := claudeAI.UploadFile([]string{uploadTestImageBase64})
	if err != nil {
		t.Fatalf("EOF 后重试应成功，实际失败: %v", err)
	}
	if len(uuids) != 1 || uuids[0] != "file-1" {
		t.Fatalf("file_uuids = %v，应为 [file-1]", uuids)
	}
	if len(stub.bodies) != 2 {
		t.Fatalf("Do 应被调用 2 次（1 次原始 + 1 次重试），实际 %d 次", len(stub.bodies))
	}
	if stub.bodies[1] == "" || stub.bodies[0] != stub.bodies[1] {
		t.Fatalf("重试请求的 body 未完整重建: 第一次 %d 字节，第二次 %d 字节", len(stub.bodies[0]), len(stub.bodies[1]))
	}
	if stub.lengths[1] <= 0 || stub.lengths[0] != stub.lengths[1] {
		t.Fatalf("重试请求的 ContentLength 不一致或非正: %v", stub.lengths)
	}
}

// 传输层错误持续出现时应在重试耗尽后把最后的错误返回给调用方。
func TestUploadFileStopsAfterRetryBudget(t *testing.T) {
	restore := shortenUploadRetryDelay(t)
	defer restore()

	eof := &url.Error{Op: "Post", URL: "https://claude.ai/api/org-1/upload", Err: io.EOF}
	stub := &stubUploadClient{script: []stubDoResult{
		{err: eof}, {err: eof}, {err: eof},
	}}
	claudeAI := newClaudeAIWithClient(stub, "sk-ant-test", "", "user@example.com", "org-1")

	_, err := claudeAI.UploadFile([]string{uploadTestImageBase64})
	if err == nil {
		t.Fatalf("重试耗尽后应返回错误")
	}
	if !errors.Is(err, io.EOF) {
		t.Fatalf("返回错误应保留底层 EOF，实际: %v", err)
	}
	if len(stub.bodies) != uploadMaxAttempts {
		t.Fatalf("Do 应被调用 %d 次，实际 %d 次", uploadMaxAttempts, len(stub.bodies))
	}
}

// 非传输层错误（如 TLS 证书问题）重试无意义，应立即返回。
func TestUploadFileNoRetryOnPermanentError(t *testing.T) {
	restore := shortenUploadRetryDelay(t)
	defer restore()

	stub := &stubUploadClient{script: []stubDoResult{
		{err: errors.New("tls: bad certificate")},
	}}
	claudeAI := newClaudeAIWithClient(stub, "sk-ant-test", "", "user@example.com", "org-1")

	_, err := claudeAI.UploadFile([]string{uploadTestImageBase64})
	if err == nil {
		t.Fatalf("非瞬时错误应返回失败")
	}
	if len(stub.bodies) != 1 {
		t.Fatalf("非瞬时错误不应重试，Do 被调用了 %d 次", len(stub.bodies))
	}
}

// shortenUploadRetryDelay 把重试退避压缩到毫秒级，避免单元测试真实等待；
// 返回恢复函数。
func shortenUploadRetryDelay(t *testing.T) func() {
	t.Helper()
	original := uploadRetryBaseDelay
	uploadRetryBaseDelay = time.Millisecond
	return func() { uploadRetryBaseDelay = original }
}
