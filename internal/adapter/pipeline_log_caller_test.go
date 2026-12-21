package adapter

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"claude2api/internal/config"
	"claude2api/internal/repository"
	"claude2api/internal/service"
)

// setupLogTestDB 给 adapter 测试一张真实的 SQLite 库：logCompletion 直接落库，
// 要断言的是"日志行里写了什么"，绕过数据库就测不到接线。
func setupLogTestDB(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.WriteFile("config.example.yaml", []byte("admin_password: local-test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config.Load()
	if err := repository.InitDB(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repository.CloseDB(); err != nil {
			t.Error(err)
		}
	})
}

// lastAPILog 取最新一条调用日志。
func lastAPILog(t *testing.T) repository.APILog {
	t.Helper()
	logs := repository.ListAPILogs(1, 0, repository.APILogFilter{})
	if len(logs) != 1 {
		t.Fatalf("应写入 1 条调用日志，得到 %d", len(logs))
	}
	return logs[0]
}

// logWithKey 用给定密钥走一遍 logCompletion（不发网络请求），返回落库的日志行。
func logWithKey(key *repository.APIKey) repository.APILog {
	logCompletion("chat/completions", "claude-sonnet-5", false,
		service.Prompt{Text: "hi", APIKey: key}, "", service.CompletionResult{Account: "a@x.com", StatusCode: 200}, nil, time.Now(), 0)
	return repository.APILog{}
}

// TestLogCompletionRecordsAPIKey：带密钥的请求，日志行记下密钥 ID 与名字快照。
// 这是调用方溯源的唯一写入点——漏了接线，日志页就又只剩账号可看。
func TestLogCompletionRecordsAPIKey(t *testing.T) {
	setupLogTestDB(t)
	key := &repository.APIKey{ID: 5, Name: "FiveApi", Key: "sk-abcdefghijklmnop"}

	logWithKey(key)
	l := lastAPILog(t)
	if l.APIKeyID != 5 || l.APIKeyName != "FiveApi" {
		t.Fatalf("日志行应记下密钥身份 id=5 name=FiveApi，得到 id=%d name=%q", l.APIKeyID, l.APIKeyName)
	}
	// 密钥值本身绝不能出现在日志行里。
	if strings.Contains(l.APIKeyName, key.Key) {
		t.Fatalf("日志行不得出现密钥值: %q", l.APIKeyName)
	}
}

// TestLogCompletionRecordsAdminCaller：/v1 路由全部经 APIKey() 中间件，能走到
// completion 而 prompt.APIKey 为 nil 的只有管理密码调用——记为管理员而不是留空，
// 否则和功能上线前的历史行无法区分。
func TestLogCompletionRecordsAdminCaller(t *testing.T) {
	setupLogTestDB(t)

	logWithKey(nil)
	l := lastAPILog(t)
	if l.APIKeyID != 0 || l.APIKeyName != repository.APILogAdminName {
		t.Fatalf("管理密码调用应记为 id=0 name=%q，得到 id=%d name=%q", repository.APILogAdminName, l.APIKeyID, l.APIKeyName)
	}
}

// TestLogCompletionNeverStoresKeyMaterial：无备注密钥的名字快照只留末 4 位，
// 失败日志同样如此（错误分支是另一条写入路径）。
func TestLogCompletionNeverStoresKeyMaterial(t *testing.T) {
	setupLogTestDB(t)
	const secret = "sk-abcdefghijklmnopqrstuv"
	key := &repository.APIKey{ID: 9, Key: secret}

	logCompletion("messages", "claude-sonnet-5", true, service.Prompt{Text: "hi", APIKey: key}, "",
		service.CompletionResult{Account: "a@x.com", StatusCode: 400}, errors.New("上游 400"), time.Now(), 0)
	l := lastAPILog(t)
	if l.Success {
		t.Fatalf("失败请求不应记为成功")
	}
	if l.APIKeyID != 9 || l.APIKeyName != "****stuv" {
		t.Fatalf("失败分支也应记下密钥身份与掩码名，得到 id=%d name=%q", l.APIKeyID, l.APIKeyName)
	}
	for _, field := range []string{l.APIKeyName, l.Error, string(l.Request), l.Response} {
		if strings.Contains(field, secret) {
			t.Fatalf("日志行不得出现密钥值，%q 泄漏", field)
		}
	}
}
