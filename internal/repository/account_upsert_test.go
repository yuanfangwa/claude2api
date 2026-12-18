package repository

import "testing"

// TestUpsertAccountKeepsProxyGroup 重导已有账号只更新凭证/状态字段，
// 分组归属保持不动——handler 的默认分组绑定只应作用于新建账号。
// 钉住 DoUpdates 列表：将来不得把 proxy_group_id 加进去。
func TestUpsertAccountKeepsProxyGroup(t *testing.T) {
	setupTestDB(t)

	first := &Account{Email: "a@example.com", Status: "active", Cookies: map[string]string{"sessionKey": "k1"}, ProxyGroupID: 7}
	if err := UpsertAccount(first); err != nil {
		t.Fatalf("新建失败: %v", err)
	}

	again := &Account{Email: "a@example.com", Status: "active", Cookies: map[string]string{"sessionKey": "k2"}}
	if err := UpsertAccount(again); err != nil {
		t.Fatalf("重导失败: %v", err)
	}

	got := AccountByEmail("a@example.com")
	if got == nil {
		t.Fatal("账号应存在")
	}
	if got.ProxyGroupID != 7 {
		t.Fatalf("重导不得改动分组: got=%d want=7", got.ProxyGroupID)
	}
	if got.Cookies["sessionKey"] != "k2" {
		t.Fatalf("重导应更新凭证: %v", got.Cookies)
	}
}
