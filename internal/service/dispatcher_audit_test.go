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
	// 全局池账号的组名快照是字面量"全局"。
	if last.GroupName != "全局" {
		t.Fatalf("全局池账号事件应带 全局，得到 %q", last.GroupName)
	}
}

// TestAPIRemovalRecordsGroupName 钉住"先查后删"顺序：组内账号被 API 路径移除时，
// 事件必须带组名快照——账号行删除后组归属无从考证，顺序颠倒此断言必失败。
func TestAPIRemovalRecordsGroupName(t *testing.T) {
	setupSyncTest(t)
	g := &repository.ProxyGroup{Name: "Tw-1", ProxyURL: "socks5://10.0.0.9:1081", Enabled: true}
	if err := repository.UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}
	const email = "grouped@example.com"
	if err := repository.UpsertAccount(&repository.Account{
		Email: email, Status: "active", Cookies: map[string]string{"sessionKey": "sk-test"}, ProxyGroupID: g.ID,
	}); err != nil {
		t.Fatal(err)
	}

	removeInvalidAccountOnSessionError(email)

	last := repository.LatestAccountEvent(email)
	if last == nil || last.GroupName != "Tw-1" {
		t.Fatalf("移除事件应带组名快照 Tw-1，得到 %+v", last)
	}
}

// TestAccountEventDedupRespectsGroupName 钉住去重规则：状态类事件同 action+reason
// 但组名不同（账号被改组后同样失败）是信息增量，必须写新记录；组没变仍去重。
func TestAccountEventDedupRespectsGroupName(t *testing.T) {
	setupSyncTest(t)
	recordAccountEvent("d@example.com", "error", "刷新查询失败：连接被中断", "refresh", "全局")
	recordAccountEvent("d@example.com", "error", "刷新查询失败：连接被中断", "refresh", "全局") // 去重
	if n := len(repository.ListAccountEvents(10)); n != 1 {
		t.Fatalf("同因同组应去重为 1 条，得到 %d", n)
	}
	recordAccountEvent("d@example.com", "error", "刷新查询失败：连接被中断", "refresh", "Tw-1") // 组变了
	events := repository.ListAccountEvents(10)
	if len(events) != 2 {
		t.Fatalf("同因不同组应写新记录（2 条），得到 %d: %+v", len(events), events)
	}
	if events[0].GroupName != "Tw-1" {
		t.Fatalf("新记录应带新组名 Tw-1，得到 %+v", events[0])
	}
}
