package repository

import "testing"

func TestUpdateAccountsProxyGroup(t *testing.T) {
	setupTestDB(t)
	for _, email := range []string{"a@example.com", "b@example.com", "c@example.com"} {
		if err := UpsertAccount(&Account{Email: email, Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := UpsertProxyGroup(&ProxyGroup{Name: "组一", ProxyURL: "socks5://1.1.1.1:1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	gid := ListProxyGroups()[0].ID

	groupOf := func(email string) int64 {
		t.Helper()
		a := AccountByEmail(email)
		if a == nil {
			t.Fatalf("账号 %s 不存在", email)
		}
		return a.ProxyGroupID
	}

	// 只改名单内的账号；名单里不存在的邮箱不影响其余账号，也不算作已更新。
	updated := UpdateAccountsProxyGroup([]string{"a@example.com", "b@example.com", "missing@example.com"}, gid)
	if len(updated) != 2 {
		t.Fatalf("应返回 2 个已更新的账号: %v", updated)
	}
	if groupOf("a@example.com") != gid || groupOf("b@example.com") != gid || groupOf("c@example.com") != 0 {
		t.Fatalf("改组结果异常: a=%d b=%d c=%d", groupOf("a@example.com"), groupOf("b@example.com"), groupOf("c@example.com"))
	}

	// 0 表示回到全局代理。
	if updated := UpdateAccountsProxyGroup([]string{"a@example.com"}, 0); len(updated) != 1 {
		t.Fatalf("改回全局应更新 1 个账号: %v", updated)
	}
	if groupOf("a@example.com") != 0 {
		t.Fatalf("应回到全局: %d", groupOf("a@example.com"))
	}

	// 空名单不执行任何更新。
	if updated := UpdateAccountsProxyGroup(nil, gid); len(updated) != 0 {
		t.Fatalf("空名单不应更新任何账号: %v", updated)
	}
	if groupOf("b@example.com") != gid {
		t.Fatalf("空名单不应改动账号: %d", groupOf("b@example.com"))
	}
}
