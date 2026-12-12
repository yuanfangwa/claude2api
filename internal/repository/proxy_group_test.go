package repository

import (
	"testing"
)

func TestNormalizeProxyGroup(t *testing.T) {
	cases := []struct {
		name    string
		gName   string
		url     string
		wantErr bool
	}{
		{"合法 socks5 带 sid", "组A", "socks5://user:pass@1.2.3.4:1080/{sid}", false},
		{"合法 http 无占位符", "组B", "http://1.2.3.4:8080", false},
		{"空名称", "   ", "http://1.2.3.4:8080", true},
		{"空 URL", "组C", "  ", true},
		{"坏 scheme", "组D", "ftp://1.2.3.4:21", true},
		{"缺 host", "组E", "socks5://", true},
		{"双占位符", "组F", "http://u:p@h:1/{sid}/{sid}", true},
		{"错拼占位符", "组G", "http://u:p@h:1/{SID}", true},
		{"花括号不配对", "组H", "http://u:p@h:1/{sid", true},
	}
	for _, tc := range cases {
		err := NormalizeProxyGroup(tc.gName, tc.url)
		if tc.wantErr && err == nil {
			t.Errorf("%s: 应拒绝 (name=%q url=%q)", tc.name, tc.gName, tc.url)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("%s: 应通过: %v", tc.name, err)
		}
	}
}

func TestProxyGroupCRUD(t *testing.T) {
	setupTestDB(t)

	g := &ProxyGroup{Name: "出口一", ProxyURL: "socks5://u:p@1.2.3.4:1080", Enabled: true, Note: "主出口"}
	if err := UpsertProxyGroup(g); err != nil {
		t.Fatalf("插入失败: %v", err)
	}
	if g.ID == 0 || g.CreatedAt == "" {
		t.Fatalf("插入未回填 ID/CreatedAt: %+v", g)
	}

	g2 := &ProxyGroup{Name: "出口二", ProxyURL: "http://5.6.7.8:8080/{sid}", Enabled: false}
	if err := UpsertProxyGroup(g2); err != nil {
		t.Fatalf("插入第二组失败: %v", err)
	}

	groups := ListProxyGroups()
	if len(groups) != 2 || groups[0].ID != g.ID || groups[1].ID != g2.ID {
		t.Fatalf("列表应按 ID 升序返回两组: %+v", groups)
	}

	loaded, ok := ProxyGroupByID(g.ID)
	if !ok || loaded.Name != "出口一" || loaded.ProxyURL != "socks5://u:p@1.2.3.4:1080" {
		t.Fatalf("按 ID 回读失败: %+v ok=%v", loaded, ok)
	}
	if _, ok := ProxyGroupByID(99999); ok {
		t.Fatal("不存在的组不应返回")
	}

	g.Enabled = false
	g.Note = "已停用"
	if err := UpsertProxyGroup(g); err != nil {
		t.Fatalf("更新失败: %v", err)
	}
	updated, _ := ProxyGroupByID(g.ID)
	if updated.Enabled || updated.Note != "已停用" {
		t.Fatalf("更新未生效: %+v", updated)
	}
	if len(ListProxyGroups()) != 2 {
		t.Fatal("更新不应新增行")
	}

	if err := DeleteProxyGroup(g.ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, ok := ProxyGroupByID(g.ID); ok {
		t.Fatal("删除后不应存在")
	}
}

func TestDeleteProxyGroupUnbindsAccounts(t *testing.T) {
	setupTestDB(t)

	g := &ProxyGroup{Name: "待删组", ProxyURL: "socks5://u:p@1.2.3.4:1080", Enabled: true}
	if err := UpsertProxyGroup(g); err != nil {
		t.Fatalf("建组失败: %v", err)
	}

	a1 := &Account{Email: "a@example.com", ProxyGroupID: g.ID}
	a2 := &Account{Email: "b@example.com", ProxyGroupID: g.ID}
	if err := UpsertAccount(a1); err != nil {
		t.Fatalf("插入账号失败: %v", err)
	}
	if err := UpsertAccount(a2); err != nil {
		t.Fatalf("插入账号失败: %v", err)
	}

	if err := DeleteProxyGroup(g.ID); err != nil {
		t.Fatalf("删组失败: %v", err)
	}
	for _, email := range []string{"a@example.com", "b@example.com"} {
		acct := AccountByEmail(email)
		if acct == nil {
			t.Fatalf("账号 %s 不应被删除", email)
		}
		if acct.ProxyGroupID != 0 {
			t.Fatalf("账号 %s 的分组未解绑: %d", email, acct.ProxyGroupID)
		}
	}
}

func TestCountAccountsByGroup(t *testing.T) {
	setupTestDB(t)

	g := &ProxyGroup{Name: "计数组", ProxyURL: "socks5://u:p@1.2.3.4:1080", Enabled: true}
	if err := UpsertProxyGroup(g); err != nil {
		t.Fatalf("建组失败: %v", err)
	}
	for _, email := range []string{"a@example.com", "b@example.com"} {
		if err := UpsertAccount(&Account{Email: email, ProxyGroupID: g.ID}); err != nil {
			t.Fatalf("插入账号失败: %v", err)
		}
	}
	if err := UpsertAccount(&Account{Email: "c@example.com"}); err != nil {
		t.Fatalf("插入未分组账号失败: %v", err)
	}

	counts := CountAccountsByGroup()
	if counts[g.ID] != 2 {
		t.Fatalf("组计数应为一: %v", counts)
	}
	if _, has := counts[0]; has {
		t.Fatal("未分组账号不应计入任何组")
	}
}

func TestProxyGroupIDSurvivesUpsertAndRefresh(t *testing.T) {
	setupTestDB(t)

	g := &ProxyGroup{Name: "存活组", ProxyURL: "socks5://u:p@1.2.3.4:1080", Enabled: true}
	if err := UpsertProxyGroup(g); err != nil {
		t.Fatalf("建组失败: %v", err)
	}
	a := &Account{Email: "a@example.com", ProxyGroupID: g.ID}
	if err := UpsertAccount(a); err != nil {
		t.Fatalf("插入账号失败: %v", err)
	}

	// 模拟重复导入同一邮箱（Upsert 的 DoUpdates 列表不含 proxy_group_id）。
	re := &Account{Email: "a@example.com", Status: "active", SubscriptionPlan: "claude_pro"}
	if err := UpsertAccount(re); err != nil {
		t.Fatalf("重复导入失败: %v", err)
	}
	got := AccountByEmail("a@example.com")
	if got == nil || got.ProxyGroupID != g.ID {
		t.Fatalf("重复导入不应冲掉分组绑定: %+v", got)
	}

	// 模拟刷新回写（UpdateAccount 改状态字段）。
	if !UpdateAccount("a@example.com", func(x *Account) { x.Status = "active"; x.OrgUUID = "org-1" }) {
		t.Fatal("刷新回写失败")
	}
	got = AccountByEmail("a@example.com")
	if got == nil || got.ProxyGroupID != g.ID {
		t.Fatalf("刷新回写不应冲掉分组绑定: %+v", got)
	}
}

func TestAccountsInGroup(t *testing.T) {
	setupTestDB(t)

	g := &ProxyGroup{Name: "枚举组", ProxyURL: "socks5://u:p@1.2.3.4:1080", Enabled: true}
	if err := UpsertProxyGroup(g); err != nil {
		t.Fatalf("建组失败: %v", err)
	}
	for _, email := range []string{"in1@example.com", "in2@example.com"} {
		if err := UpsertAccount(&Account{Email: email, ProxyGroupID: g.ID}); err != nil {
			t.Fatalf("插入账号失败: %v", err)
		}
	}
	if err := UpsertAccount(&Account{Email: "out@example.com"}); err != nil {
		t.Fatalf("插入未分组账号失败: %v", err)
	}

	emails := AccountsInGroup(g.ID)
	if len(emails) != 2 {
		t.Fatalf("组内应有两账号: %v", emails)
	}
	if len(AccountsInGroup(99999)) != 0 {
		t.Fatal("空组应返回空列表")
	}
}

func TestUpsertProxyGroupPreservesSystemFields(t *testing.T) {
	setupTestDB(t)

	g := &ProxyGroup{Name: "保留组", ProxyURL: "socks5://1.1.1.1:1", Enabled: true}
	if err := UpsertProxyGroup(g); err != nil {
		t.Fatalf("建组失败: %v", err)
	}
	if !UpdateProxyGroup(g.ID, func(x *ProxyGroup) {
		x.Region = "HK"
		x.BlockedReason = "出口地区受限：HK"
	}) {
		t.Fatal("写入系统字段失败")
	}

	// 编辑接口的提交方式：全新结构体只带可编辑字段。
	edit := &ProxyGroup{ID: g.ID, Name: "保留组改名", ProxyURL: "socks5://2.2.2.2:2", Enabled: false, Note: "手改"}
	if err := UpsertProxyGroup(edit); err != nil {
		t.Fatalf("编辑失败: %v", err)
	}
	got, _ := ProxyGroupByID(g.ID)
	if got.Region != "HK" || got.BlockedReason != "出口地区受限：HK" {
		t.Fatalf("编辑不应清掉实测地区与受限状态: %+v", got)
	}
	if got.Name != "保留组改名" || got.ProxyURL != "socks5://2.2.2.2:2" || got.Enabled || got.Note != "手改" {
		t.Fatalf("可编辑字段未更新: %+v", got)
	}
	if got.CreatedAt == "" {
		t.Fatal("编辑不应清掉创建时间")
	}
}

func TestUpsertProxyGroupClearsProbeFieldsWhenProxyChanges(t *testing.T) {
	setupTestDB(t)

	g := &ProxyGroup{Name: "换线组", ProxyURL: "socks5://1.1.1.1:1", Enabled: true}
	if err := UpsertProxyGroup(g); err != nil {
		t.Fatalf("建组失败: %v", err)
	}
	if !UpdateProxyGroup(g.ID, func(x *ProxyGroup) {
		x.Region = "HK"
		x.BlockedReason = "出口地区受限：HK"
		x.ProbeOK = true
		x.ProbeLatencyMs = 1200
		x.ProbeAt = "2026-12-12T00:00:00Z"
	}) {
		t.Fatal("写入探测字段失败")
	}

	// 只改备注：代理没换，探测结论仍然有效，必须保留。
	if err := UpsertProxyGroup(&ProxyGroup{ID: g.ID, Name: "换线组", ProxyURL: "socks5://1.1.1.1:1", Enabled: true, Note: "只改备注"}); err != nil {
		t.Fatalf("编辑失败: %v", err)
	}
	got, _ := ProxyGroupByID(g.ID)
	if got.Region != "HK" || got.BlockedReason == "" || !got.ProbeOK || got.ProbeLatencyMs != 1200 || got.ProbeAt == "" {
		t.Fatalf("代理未变时不应清掉探测结果: %+v", got)
	}

	// 换了代理地址：连通性描述的是旧地址，对新地址没有意义，回到"未知"。
	// 但地区与受限必须保留——清掉等于把未经检测的出口直接放进调度；受限只能靠实测解除。
	if err := UpsertProxyGroup(&ProxyGroup{ID: g.ID, Name: "换线组", ProxyURL: "socks5://9.9.9.9:9", Enabled: true}); err != nil {
		t.Fatalf("编辑失败: %v", err)
	}
	got, _ = ProxyGroupByID(g.ID)
	if got.Region != "HK" || got.BlockedReason == "" {
		t.Fatalf("换代理不应解除地区与受限（只能靠实测解除）: %+v", got)
	}
	if got.ProbeOK || got.ProbeLatencyMs != 0 || got.ProbeAt != "" {
		t.Fatalf("换代理后连通性应回到未知: %+v", got)
	}
	if got.ProxyURL != "socks5://9.9.9.9:9" {
		t.Fatalf("新代理地址未生效: %+v", got)
	}
}

func TestBlockedProxyGroupIDs(t *testing.T) {
	setupTestDB(t)

	ok := &ProxyGroup{Name: "正常组", ProxyURL: "socks5://1.1.1.1:1", Enabled: true}
	blocked := &ProxyGroup{Name: "受限组", ProxyURL: "socks5://2.2.2.2:2", Enabled: true, BlockedReason: "出口地区受限：HK"}
	for _, g := range []*ProxyGroup{ok, blocked} {
		if err := UpsertProxyGroup(g); err != nil {
			t.Fatalf("建组失败: %v", err)
		}
	}
	if blocked.BlockedReason != "出口地区受限：HK" {
		t.Fatalf("新建时受限状态应落库: %+v", blocked)
	}

	ids := BlockedProxyGroupIDs()
	if len(ids) != 1 || !ids[blocked.ID] || ids[ok.ID] {
		t.Fatalf("受限组集合异常: %v", ids)
	}
}
