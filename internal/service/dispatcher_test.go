package service

import (
	"os"
	"testing"
	"time"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

func TestPickAPIAccountRespectsKeyScope(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("config.example.yaml", []byte("admin_password: local-test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config.Load()
	if err := repository.InitDB(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		apiIndexLock.Lock()
		apiIndexes = map[int64]int{}
		apiClients = map[string]*accountClient{}
		apiIndexLock.Unlock()
		if err := repository.CloseDB(); err != nil {
			t.Error(err)
		}
	})

	models := []repository.AccountModel{
		{ID: "claude-sonnet-4-6", Name: "Sonnet", Thinking: true},
		{ID: "claude-opus-4-6", Name: "Opus", Thinking: true},
	}
	for _, a := range []*repository.Account{
		{Email: "free1@example.com", Status: "active", SubscriptionPlan: "claude_free", Cookies: map[string]string{"sessionKey": "k1"}, Models: models},
		{Email: "pro1@example.com", Status: "active", SubscriptionPlan: "claude_pro", Cookies: map[string]string{"sessionKey": "k2"}, Models: models},
		{Email: "pro2@example.com", Status: "active", SubscriptionPlan: "claude_pro", Cookies: map[string]string{"sessionKey": "k3"}, Models: models},
	} {
		if err := repository.UpsertAccount(a); err != nil {
			t.Fatal(err)
		}
	}

	// 预先放一个非作用域内活跃账号的 client，验证不会被误清理。
	apiIndexLock.Lock()
	apiClients["free1@example.com"] = &accountClient{sessionKey: "k1"}
	apiIndexLock.Unlock()

	planKey := &repository.APIKey{ID: 10, ScopeType: repository.ScopePlans, ScopePlans: []string{"claude_pro"}}
	first := pickAPIAccount("claude-sonnet-4-6", planKey)
	second := pickAPIAccount("claude-sonnet-4-6", planKey)
	third := pickAPIAccount("claude-sonnet-4-6", planKey)
	if first == nil || second == nil || third == nil {
		t.Fatal("订阅范围轮询应能选到 Pro 账号")
	}
	if first.Email != "pro1@example.com" || second.Email != "pro2@example.com" || third.Email != "pro1@example.com" {
		t.Fatalf("订阅范围轮询顺序异常: %s, %s, %s", first.Email, second.Email, third.Email)
	}

	apiIndexLock.Lock()
	_, kept := apiClients["free1@example.com"]
	apiIndexLock.Unlock()
	if !kept {
		t.Fatal("作用域过滤不应误清理其他活跃账号的缓存客户端")
	}

	acctKey := &repository.APIKey{ID: 20, ScopeType: repository.ScopeAccounts, ScopeAccounts: []string{"free1@example.com", "pro2@example.com"}}
	a1 := pickAPIAccount("claude-sonnet-4-6", acctKey)
	a2 := pickAPIAccount("claude-sonnet-4-6", acctKey)
	if a1 == nil || a2 == nil || a1.Email != "free1@example.com" || a2.Email != "pro2@example.com" {
		t.Fatalf("指定账号轮询异常: %+v, %+v", a1, a2)
	}

	// Free 账号不支持 Opus，仅绑定 free1 的密钥请求 Opus 应返回 nil。
	freeOnlyKey := &repository.APIKey{ID: 30, ScopeType: repository.ScopeAccounts, ScopeAccounts: []string{"free1@example.com"}}
	if got := pickAPIAccount("claude-opus-4-6", freeOnlyKey); got != nil {
		t.Fatalf("不应选中不支持该模型或不在作用域内的账号: %+v", got)
	}
}

func TestClientForAccountUsesGroupProxy(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("config.example.yaml", []byte("admin_password: local-test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config.Load()
	config.Update(map[string]any{"proxy": "http://global:2"})
	if err := repository.InitDB(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		apiIndexLock.Lock()
		apiClients = map[string]*accountClient{}
		apiIndexLock.Unlock()
		if err := repository.CloseDB(); err != nil {
			t.Error(err)
		}
	})

	group := &repository.ProxyGroup{Name: "接入组", ProxyURL: "socks5://10.0.0.1:1080", Enabled: true}
	if err := repository.UpsertProxyGroup(group); err != nil {
		t.Fatal(err)
	}
	for _, a := range []*repository.Account{
		{Email: "grouped@example.com", Status: "active", Cookies: map[string]string{"sessionKey": "kg"}, ProxyGroupID: group.ID},
		{Email: "plain@example.com", Status: "active", Cookies: map[string]string{"sessionKey": "kp"}},
	} {
		if err := repository.UpsertAccount(a); err != nil {
			t.Fatal(err)
		}
	}

	clientForAccount(repository.AccountByEmail("grouped@example.com"))
	clientForAccount(repository.AccountByEmail("plain@example.com"))

	apiIndexLock.Lock()
	defer apiIndexLock.Unlock()
	if c := apiClients["grouped@example.com"]; c == nil || c.proxy != "socks5://10.0.0.1:1080" {
		t.Fatalf("分组账号应使用组代理: %+v", c)
	}
	if c := apiClients["plain@example.com"]; c == nil || c.proxy != "http://global:2" {
		t.Fatalf("未分组账号应使用全局代理: %+v", c)
	}
}

func TestPickAPIAccountSkipsBlockedGroups(t *testing.T) {
	setupSyncTest(t)
	t.Cleanup(func() {
		apiIndexLock.Lock()
		apiIndexes = map[int64]int{}
		apiClients = map[string]*accountClient{}
		apiIndexLock.Unlock()
	})

	models := []repository.AccountModel{{ID: "claude-sonnet-4-6", Name: "Sonnet", Thinking: true}}
	okGroup := &repository.ProxyGroup{Name: "正常组", ProxyURL: "socks5://10.0.0.1:1080", Enabled: true}
	blockedGroup := &repository.ProxyGroup{
		Name: "受限组", ProxyURL: "socks5://10.0.0.2:1080", Enabled: true,
		BlockedReason: RegionRestriction("HK", nil),
	}
	for _, g := range []*repository.ProxyGroup{okGroup, blockedGroup} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []*repository.Account{
		{Email: "ok@example.com", Status: "active", SubscriptionPlan: "claude_pro", Cookies: map[string]string{"sessionKey": "k1"}, Models: models, ProxyGroupID: okGroup.ID},
		{Email: "blocked@example.com", Status: "active", SubscriptionPlan: "claude_pro", Cookies: map[string]string{"sessionKey": "k2"}, Models: models, ProxyGroupID: blockedGroup.ID},
	} {
		if err := repository.UpsertAccount(a); err != nil {
			t.Fatal(err)
		}
	}

	// 受限组的账号不参与调度：怎么轮询都选不到它。
	for i := 0; i < 6; i++ {
		acct := pickAPIAccount("claude-sonnet-4-6", nil)
		if acct == nil || acct.Email != "ok@example.com" {
			t.Fatalf("受限组账号不应被选中: %+v", acct)
		}
	}

	// 解除受限后恢复参与轮询。
	repository.UpdateProxyGroup(blockedGroup.ID, func(x *repository.ProxyGroup) { x.BlockedReason = "" })
	seen := map[string]int{}
	for i := 0; i < 4; i++ {
		seen[pickAPIAccount("claude-sonnet-4-6", nil).Email]++
	}
	if seen["blocked@example.com"] != 2 || seen["ok@example.com"] != 2 {
		t.Fatalf("解除受限后应恢复轮询: %v", seen)
	}
}

func TestPickAPIAccountAllBlocked(t *testing.T) {
	setupSyncTest(t)
	t.Cleanup(func() {
		apiIndexLock.Lock()
		apiIndexes = map[int64]int{}
		apiClients = map[string]*accountClient{}
		apiIndexLock.Unlock()
	})

	models := []repository.AccountModel{{ID: "claude-sonnet-4-6", Name: "Sonnet", Thinking: true}}
	blockedGroup := &repository.ProxyGroup{Name: "受限组", ProxyURL: "socks5://10.0.0.2:1080", Enabled: true, BlockedReason: nodeVanishedReason}
	if err := repository.UpsertProxyGroup(blockedGroup); err != nil {
		t.Fatal(err)
	}
	if err := repository.UpsertAccount(&repository.Account{
		Email: "only@example.com", Status: "active", SubscriptionPlan: "claude_pro", Cookies: map[string]string{"sessionKey": "k2"}, Models: models, ProxyGroupID: blockedGroup.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if acct := pickAPIAccount("claude-sonnet-4-6", nil); acct != nil {
		t.Fatalf("全部账号受限时应返回无可用账号: %+v", acct)
	}
}

func TestRefreshAccountSkipsBlockedGroup(t *testing.T) {
	setupSyncTest(t)
	blockedGroup := &repository.ProxyGroup{Name: "受限组", ProxyURL: "socks5://10.0.0.2:1080", Enabled: true, BlockedReason: RegionRestriction("HK", nil)}
	if err := repository.UpsertProxyGroup(blockedGroup); err != nil {
		t.Fatal(err)
	}
	if err := repository.UpsertAccount(&repository.Account{
		Email: "a@example.com", Status: "active", Cookies: map[string]string{"sessionKey": "sk-test"}, ProxyGroupID: blockedGroup.ID,
	}); err != nil {
		t.Fatal(err)
	}

	// 受限组的账号完全静默：不发起任何上游请求，状态原样保留。
	start := time.Now()
	acct, removed := RefreshAccount("a@example.com")
	if removed || acct == nil || acct.Status != "active" {
		t.Fatalf("受限组账号刷新应原样返回: acct=%+v removed=%v", acct, removed)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("受限组账号不应发起上游请求（耗时 %v）", elapsed)
	}
}
