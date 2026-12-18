package service

import (
	"errors"
	"strings"
	"testing"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

// TestRefreshFailReason 覆盖刷新失败的归类：真实日志里出现过的错误形态都要落到可读的原因，
// 且原因里不能带出代理地址、上游响应片段或凭证。
func TestRefreshFailReason(t *testing.T) {
	cases := []struct {
		name  string
		err   string
		want  string
		avoid string
	}{
		{"会话失效", `查询账号信息 HTTP 401: {"error":{"type":"account_session_invalid"}}`, "会话失效", "HTTP"},
		{"连接被对端关闭（机场节点故障的典型表现）", `查询账号信息失败: Get "https://claude.ai/api/account": EOF`, "连接被中断", "claude.ai"},
		{"响应读到一半断开", `查询账号信息失败: Get "https://claude.ai/api/account": unexpected EOF`, "连接被中断", ""},
		{"超时", `查询账号信息失败: Get "https://claude.ai/api/account": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`, "出口超时", ""},
		{"代理拒绝连接", `查询账号信息失败: proxyconnect tcp: dial tcp 127.0.0.1:40005: connect: connection refused`, "代理连不上", "40005"},
		{"被上游拒绝", `查询账号信息 HTTP 403: <html><head><title>Just a moment...</title></head>`, "HTTP 403（被上游拒绝）", "moment"},
		{"限流", `查询账号信息 HTTP 429: {"error":{"type":"rate_limit_error"}}`, "HTTP 429（请求过于频繁）", "rate_limit"},
		{"上游故障", `查询账号信息 HTTP 503: upstream connect error`, "HTTP 503（上游服务异常）", "upstream"},
		{"其他状态码", `查询账号信息 HTTP 418: i'm a teapot`, "HTTP 418", "teapot"},
		{"TLS 握手失败", `查询账号信息失败: tls: handshake failure`, "TLS 握手失败", ""},
		{"响应无法解析", `解析账号信息失败: invalid character '<' looking for beginning of value`, "响应无法解析", "<"},
		{"其他网络错误", `构造请求失败: boom`, "网络错误", "boom"},
		{"错误里带代理凭证也不外泄", `查询账号信息失败: Get "http://user:secret-pw@10.0.0.1:8080": EOF`, "连接被中断", "secret-pw"},
	}
	for _, tc := range cases {
		got := refreshFailReason(errors.New(tc.err))
		if got != tc.want {
			t.Errorf("%s: 得到 %q，期望 %q", tc.name, got, tc.want)
		}
		if tc.avoid != "" && strings.Contains(got, tc.avoid) {
			t.Errorf("%s: 原因不应包含 %q: %q", tc.name, tc.avoid, got)
		}
	}
}

// fakeOKCheckClient 模拟上游正常返回账号信息。
type fakeOKCheckClient struct{}

func (fakeOKCheckClient) GetUserInfo() (*UserInfo, error) {
	return &UserInfo{Email: "a@example.com", OrgUUID: "org-1", SubscriptionPlan: "claude_pro"}, nil
}

func useCheckClient(t *testing.T, client CheckClient) {
	t.Helper()
	orig := newCheckClient
	newCheckClient = func(sessionKey, proxy, identity string, orgUUID ...string) CheckClient {
		return client
	}
	t.Cleanup(func() { newCheckClient = orig })
}

func TestRefreshAccountRecordsFailureReason(t *testing.T) {
	t.Run("查询失败写入具体原因", func(t *testing.T) {
		setupAuditTest(t, nil)
		useCheckClient(t, fakeCheckClient{err: errors.New(`查询账号信息失败: Get "https://claude.ai/api/account": EOF`)})
		outcome := RefreshAccountOutcome("a@example.com")
		if outcome.Removed || outcome.Skipped != "" || outcome.Account == nil {
			t.Fatalf("查询失败不应移除或跳过: %+v", outcome)
		}
		if outcome.Account.Status != "error" || outcome.Account.LastError != "连接被中断" {
			t.Fatalf("应记录具体失败原因: %+v", outcome.Account)
		}
		if got := repository.AccountByEmail("a@example.com"); got.LastError != "连接被中断" {
			t.Fatalf("失败原因应落库: %+v", got)
		}
		// 审计记录同样写明具体原因，"少了号"时能分清是哪类故障。
		if e := lastEvent(t); e.Action != "error" || !strings.Contains(e.Reason, "连接被中断") {
			t.Fatalf("失败审计记录应带具体原因: %+v", e)
		}
	})

	t.Run("恢复后清空原因", func(t *testing.T) {
		setupAuditTest(t, nil)
		useCheckClient(t, fakeCheckClient{err: errors.New(`查询账号信息失败: EOF`)})
		RefreshAccountOutcome("a@example.com")
		useCheckClient(t, fakeOKCheckClient{})
		outcome := RefreshAccountOutcome("a@example.com")
		if outcome.Account.Status != "active" || outcome.Account.LastError != "" {
			t.Fatalf("刷新成功后应清空失败原因: %+v", outcome.Account)
		}
	})

	t.Run("过期记录会话失效", func(t *testing.T) {
		setupAuditTest(t, nil)
		useCheckClient(t, fakeCheckClient{err: errors.New("上游返回 account_session_invalid")})
		config.Update(map[string]any{"remove_invalid_account": false})
		outcome := RefreshAccountOutcome("a@example.com")
		if outcome.Account.Status != "expired" || outcome.Account.LastError != "会话失效" {
			t.Fatalf("过期账号应记录原因: %+v", outcome.Account)
		}
	})

	t.Run("受限组跳过且不检测", func(t *testing.T) {
		setupAuditTest(t, nil)
		g := &repository.ProxyGroup{Name: "受限组", ProxyURL: "socks5://10.0.0.2:1080", Enabled: true, BlockedReason: RegionRestriction("HK", nil)}
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
		repository.UpdateAccount("a@example.com", func(a *repository.Account) { a.ProxyGroupID = g.ID })
		outcome := RefreshAccountOutcome("a@example.com")
		if outcome.Skipped == "" || outcome.Removed || outcome.Account == nil || outcome.Account.Status != "active" {
			t.Fatalf("受限组账号应跳过并原样返回: %+v", outcome)
		}
		if outcome.Account.LastError != "" {
			t.Fatalf("跳过检测不应写入失败原因: %+v", outcome.Account)
		}
		if events := repository.ListAccountEvents(10); len(events) != 0 {
			t.Fatalf("跳过检测不应留审计记录: %+v", events)
		}
	})
}

func TestAssignAccountsToGroup(t *testing.T) {
	setupSyncTest(t)
	good := &repository.ProxyGroup{Name: "可用组", ProxyURL: "socks5://10.0.0.1:1080", Enabled: true}
	blocked := &repository.ProxyGroup{
		Name: "受限组", ProxyURL: "socks5://10.0.0.2:1080", Enabled: true,
		BlockedReason: RegionRestriction("HK", nil),
	}
	for _, g := range []*repository.ProxyGroup{good, blocked} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	for _, email := range []string{"a@example.com", "b@example.com", "c@example.com"} {
		if err := repository.UpsertAccount(&repository.Account{Email: email, Status: "active", Cookies: map[string]string{"sessionKey": "sk-" + email}}); err != nil {
			t.Fatal(err)
		}
	}

	updated, err := AssignAccountsToGroup([]string{"a@example.com", "b@example.com", "missing@example.com"}, good.ID)
	if err != nil || len(updated) != 2 {
		t.Fatalf("批量改组应更新名单内存在的账号: updated=%v err=%v", updated, err)
	}
	groupOf := func(email string) int64 {
		a := repository.AccountByEmail(email)
		if a == nil {
			t.Fatalf("账号 %s 不存在", email)
		}
		return a.ProxyGroupID
	}
	if groupOf("a@example.com") != good.ID || groupOf("b@example.com") != good.ID || groupOf("c@example.com") != 0 {
		t.Fatalf("改组结果异常: a=%d b=%d c=%d", groupOf("a@example.com"), groupOf("b@example.com"), groupOf("c@example.com"))
	}
	// 改组后状态与失败原因原样保留：那是上一次检测的结论，要靠下一次刷新翻案。
	if a := repository.AccountByEmail("a@example.com"); a.Status != "active" {
		t.Fatalf("改组不应改动账号状态: %+v", a)
	}

	// 受限组不能作为目标：绑过去等于把账号静默停用。
	if _, err := AssignAccountsToGroup([]string{"a@example.com"}, blocked.ID); err == nil || !strings.Contains(err.Error(), "受限") {
		t.Fatalf("受限组应被拒绝: %v", err)
	}
	if _, err := AssignAccountsToGroup([]string{"a@example.com"}, 99999); err == nil {
		t.Fatal("不存在的分组应被拒绝")
	}
	if _, err := AssignAccountsToGroup(nil, good.ID); err == nil {
		t.Fatal("空名单应被拒绝")
	}
	if _, err := AssignAccountsToGroup([]string{"  "}, good.ID); err == nil {
		t.Fatal("只有空白邮箱的名单应被拒绝")
	}
	if groupOf("a@example.com") != good.ID {
		t.Fatal("被拒绝的请求不应改动账号")
	}
}

// TestAccountEventDeduplicatesRepeatedStatus 覆盖审计记录的去重规则：状态类记录只在
// 相对该账号上一条记录发生变化时写一条，移除记录每次都写。
func TestAccountEventDeduplicatesRepeatedStatus(t *testing.T) {
	setupSyncTest(t)
	count := func() int { return len(repository.ListAccountEvents(100)) }

	// 状态巡检每个周期都会把同一个失败账号再查一遍：同样的失败只留一条。
	recordAccountEvent("a@x", "error", "连接被中断", "refresh", "全局")
	recordAccountEvent("a@x", "error", "连接被中断", "refresh", "全局")
	if got := count(); got != 1 {
		t.Fatalf("重复的失败只应留一条: %d", got)
	}
	// 原因变了、事件变了，都值得再记一条。
	recordAccountEvent("a@x", "error", "出口超时", "refresh", "全局")
	recordAccountEvent("a@x", "expired", "会话失效", "refresh", "全局")
	if got := count(); got != 3 {
		t.Fatalf("原因或事件变化应各记一条: %d", got)
	}
	// 移除不受去重限制：每次移除都必须可查（重新导入后再删一次也要留痕）。
	recordAccountEvent("a@x", "removed", "手动删除", "manual", "全局")
	recordAccountEvent("a@x", "removed", "手动删除", "manual", "全局")
	if got := count(); got != 5 {
		t.Fatalf("移除记录每次都应保留: %d", got)
	}
	// 移除之后再次出现同样的失败，是新的一段生命周期，照常记录。
	recordAccountEvent("a@x", "expired", "会话失效", "refresh", "全局")
	if got := count(); got != 6 {
		t.Fatalf("移除之后的状态变化应记录: %d", got)
	}
}

// TestRefreshRepeatedFailureWritesOneEvent 覆盖真实刷新链路：同一账号连续多个巡检周期
// 都以同一原因失败（哪怕中途恢复过），审计表里只有一条。
func TestRefreshRepeatedFailureWritesOneEvent(t *testing.T) {
	setupAuditTest(t, nil)
	fail := errors.New(`查询账号信息失败: Get "https://claude.ai/api/account": EOF`)
	useCheckClient(t, fakeCheckClient{err: fail})
	for range 3 {
		RefreshAccountOutcome("a@example.com")
	}
	// 中途恢复一次之后再次以同一原因失败：从审计角度仍是同一段问题，不重复记录。
	useCheckClient(t, fakeOKCheckClient{})
	RefreshAccountOutcome("a@example.com")
	useCheckClient(t, fakeCheckClient{err: fail})
	RefreshAccountOutcome("a@example.com")

	events := repository.ListAccountEvents(100)
	if len(events) != 1 || !strings.Contains(events[0].Reason, "连接被中断") {
		t.Fatalf("反复以同一原因失败只应留一条审计记录: %+v", events)
	}
}
