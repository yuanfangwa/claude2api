package service

import (
	"errors"
	"strings"
	"testing"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

// fakeCheckClient 是刷新路径的假上游：按脚本返回错误，不发起任何网络请求。
type fakeCheckClient struct{ err error }

func (f fakeCheckClient) GetUserInfo() (*UserInfo, error) { return nil, f.err }

// setupAuditTest 建库、开启"自动移除失效账号"并替换校验客户端为假货。
func setupAuditTest(t *testing.T, err error) {
	t.Helper()
	setupSyncTest(t)
	config.Update(map[string]any{"remove_invalid_account": true})
	orig := newCheckClient
	newCheckClient = func(sessionKey, proxy, identity string, orgUUID ...string) CheckClient {
		return fakeCheckClient{err: err}
	}
	t.Cleanup(func() { newCheckClient = orig })
	if err := repository.UpsertAccount(&repository.Account{
		Email: "a@example.com", Status: "active", Cookies: map[string]string{"sessionKey": "sk-test"},
	}); err != nil {
		t.Fatal(err)
	}
}

func lastEvent(t *testing.T) repository.AccountEvent {
	t.Helper()
	events := repository.ListAccountEvents(1)
	if len(events) != 1 {
		t.Fatalf("应有 1 条审计记录: %+v", events)
	}
	return events[0]
}

// TestRefreshAccountAuditCoversOutcomes 覆盖刷新三种结局的审计留痕：
// 会话失效移除、查询失败保留，以及未开启自动移除时的过期标记。
func TestRefreshAccountAuditCoversOutcomes(t *testing.T) {
	t.Run("会话失效自动移除", func(t *testing.T) {
		setupAuditTest(t, errors.New("上游返回 account_session_invalid"))
		acct, removed := RefreshAccount("a@example.com")
		if !removed || acct != nil {
			t.Fatalf("失效账号应被移除: acct=%+v removed=%v", acct, removed)
		}
		if repository.AccountByEmail("a@example.com") != nil {
			t.Fatal("账号应已从库中删除")
		}
		e := lastEvent(t)
		if e.Email != "a@example.com" || e.Action != "removed" || e.Source != "refresh" || !strings.Contains(e.Reason, "会话失效") {
			t.Fatalf("移除审计记录异常: %+v", e)
		}
	})

	t.Run("查询失败保留", func(t *testing.T) {
		setupAuditTest(t, errors.New("查询账号信息失败: EOF"))
		acct, removed := RefreshAccount("a@example.com")
		if removed || acct == nil {
			t.Fatalf("查询失败不应移除: acct=%+v removed=%v", acct, removed)
		}
		e := lastEvent(t)
		if e.Action != "error" || !strings.Contains(e.Reason, "查询失败") {
			t.Fatalf("失败审计记录异常: %+v", e)
		}
	})

	t.Run("未开启自动移除时标记过期", func(t *testing.T) {
		setupAuditTest(t, errors.New("上游返回 account_session_invalid"))
		config.Update(map[string]any{"remove_invalid_account": false})
		acct, removed := RefreshAccount("a@example.com")
		if removed || acct == nil || acct.Status != "expired" {
			t.Fatalf("应标记过期不移除: acct=%+v removed=%v", acct, removed)
		}
		e := lastEvent(t)
		if e.Action != "expired" {
			t.Fatalf("过期审计记录异常: %+v", e)
		}
	})
}

// TestRefreshErrorEventCarriesGroupName：刷新查询失败（error 事件）也带组名快照，
// 账号在全局池时为字面量"全局"。
func TestRefreshErrorEventCarriesGroupName(t *testing.T) {
	setupAuditTest(t, errors.New("连接被中断"))
	RefreshAccount("a@example.com")
	e := lastEvent(t)
	if e.Action != "error" {
		t.Fatalf("应为 error 事件: %+v", e)
	}
	if e.GroupName != "全局" {
		t.Fatalf("error 事件应带 全局，得到 %q", e.GroupName)
	}
}

// withGroupAccount 在 setupAuditTest 之后把测试账号挪进指定组，供组名断言用。
func withGroupAccount(t *testing.T, name string) {
	t.Helper()
	g := &repository.ProxyGroup{Name: name, ProxyURL: "socks5://10.0.0.9:1083", Enabled: true}
	if err := repository.UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}
	repository.UpdateAccount("a@example.com", func(a *repository.Account) { a.ProxyGroupID = g.ID })
}

// TestRefreshRemovedCarriesGroupName：组内账号被刷新移除时事件带组名快照。
func TestRefreshRemovedCarriesGroupName(t *testing.T) {
	setupAuditTest(t, errors.New("上游返回 account_session_invalid"))
	withGroupAccount(t, "Tw-3")
	RefreshAccount("a@example.com")
	if e := lastEvent(t); e.Action != "removed" || e.GroupName != "Tw-3" {
		t.Fatalf("removed 事件应带组名 Tw-3: %+v", e)
	}
}

// TestRefreshExpiredCarriesGroupName：未开启自动移除时过期事件带组名快照。
func TestRefreshExpiredCarriesGroupName(t *testing.T) {
	setupAuditTest(t, errors.New("上游返回 account_session_invalid"))
	config.Update(map[string]any{"remove_invalid_account": false})
	withGroupAccount(t, "Tw-4")
	RefreshAccount("a@example.com")
	if e := lastEvent(t); e.Action != "expired" || e.GroupName != "Tw-4" {
		t.Fatalf("expired 事件应带组名 Tw-4: %+v", e)
	}
}

// TestRefreshErrorGroupChangeWritesNewEvent：真实链路的去重增量——组 A 失败记 error，
// 账号改到组 B 后同样原因再失败，必须写第二条带新组名的事件。
func TestRefreshErrorGroupChangeWritesNewEvent(t *testing.T) {
	setupAuditTest(t, errors.New("连接被中断"))
	RefreshAccount("a@example.com") // 组 A = 全局
	withGroupAccount(t, "Tw-5")     // 改到组 B
	RefreshAccount("a@example.com")
	events := repository.ListAccountEvents(10)
	if len(events) != 2 || events[0].GroupName != "Tw-5" || events[1].GroupName != "全局" {
		t.Fatalf("改组后同因失败应产生带新组名的新记录: %+v", events)
	}
}
