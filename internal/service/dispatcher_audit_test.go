package service

import (
	"strings"
	"testing"

	"claude2api/internal/repository"
)

// TestAPIRemovalWritesAuditEvent 钉住 API 请求路径的移除审计：建会话确认
// account_session_invalid 后移除账号，必须与刷新路径一样写 removed 事件。
// 回归背景：2026-12-18 ilhghxg09663@hotmail.com 走此路径被移除，事件表零记录。
func TestAPIRemovalWritesAuditEvent(t *testing.T) {
	setupSyncTest(t)
	const email = "ilhghxg09663@hotmail.com"
	if err := repository.UpsertAccount(&repository.Account{
		Email: email, Status: "active", Cookies: map[string]string{"sessionKey": "sk-test"},
	}); err != nil {
		t.Fatal(err)
	}

	removeInvalidAccountOnSessionError(email)

	if repository.AccountByEmail(email) != nil {
		t.Fatal("会话失效的账号应已被移除")
	}
	last := repository.LatestAccountEvent(email)
	if last == nil {
		t.Fatal("移除必须写审计事件（API 路径此前漏写）")
	}
	if last.Action != "removed" || last.Source != "api" {
		t.Fatalf("事件应为 removed/api，得到 %s/%s", last.Action, last.Source)
	}
	if !strings.Contains(last.Reason, "account_session_invalid") {
		t.Fatalf("原因应含上游错误码，得到 %q", last.Reason)
	}
}
