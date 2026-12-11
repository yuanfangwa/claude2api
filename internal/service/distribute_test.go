package service

import (
	"slices"
	"testing"

	"claude2api/internal/repository"
)

// setupDistribute 建三个组与若干账号：
//   - 甲：启用，已有 3 个账号（full@1..full@3）
//   - 乙：启用，空
//   - 丙：停用，已有 1 个账号（off@1）
func setupDistribute(t *testing.T) (甲, 乙, 丙 repository.ProxyGroup) {
	t.Helper()
	setupSyncTest(t)
	甲 = repository.ProxyGroup{Name: "甲组", ProxyURL: "socks5://127.0.0.1:1", Enabled: true}
	乙 = repository.ProxyGroup{Name: "乙组", ProxyURL: "socks5://127.0.0.1:2", Enabled: true}
	丙 = repository.ProxyGroup{Name: "丙组", ProxyURL: "socks5://127.0.0.1:3", Enabled: false}
	for _, g := range []*repository.ProxyGroup{&甲, &乙, &丙} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	accounts := []string{"full@1", "full@2", "full@3", "off@1", "a@x", "b@x"}
	for i, email := range accounts {
		acct := &repository.Account{Email: email, Status: "active", Cookies: map[string]string{"sessionKey": "k"}}
		if i < 3 {
			acct.ProxyGroupID = 甲.ID
		}
		if i == 3 {
			acct.ProxyGroupID = 丙.ID
		}
		if err := repository.UpsertAccount(acct); err != nil {
			t.Fatal(err)
		}
	}
	return 甲, 乙, 丙
}

func planGroupByName(t *testing.T, plan DistributePlan, name string) DistributeGroupPlan {
	t.Helper()
	for _, g := range plan.Groups {
		if g.Name == name {
			return g
		}
	}
	t.Fatalf("预案里没有组 %s: %+v", name, plan)
	return DistributeGroupPlan{}
}

func TestPreviewDistributeFill(t *testing.T) {
	甲, 乙, _ := setupDistribute(t)

	// 只填未分组，上限 4：最少的组优先——两个账号都进空组乙，甲不再加（否则结果是 4/1/1 的悬殊分布）。
	plan := PreviewDistribute(4, false, nil)
	if plan.Mode != "fill" {
		t.Fatalf("模式应为 fill: %+v", plan)
	}
	if got := planGroupByName(t, plan, "甲组"); got.Existing != 3 || got.After != 3 || len(got.Incoming) != 0 {
		t.Fatalf("已有账号的组不应再加: %+v", got)
	}
	if got := planGroupByName(t, plan, "乙组"); got.After != 2 || !slices.Equal(got.Incoming, []string{"a@x", "b@x"}) {
		t.Fatalf("乙组应最少优先得 2 个: %+v", got)
	}
	if len(plan.Leftover) != 0 {
		t.Fatalf("容量足够时不应有剩余: %+v", plan.Leftover)
	}
	_ = 甲

	// 上限 1：甲已满、乙只能收 1 个，剩下的留在全局代理。
	plan = PreviewDistribute(1, false, nil)
	if got := planGroupByName(t, plan, "乙组"); got.After != 1 || !slices.Equal(got.Incoming, []string{"a@x"}) {
		t.Fatalf("乙组应只收 1 个: %+v", got)
	}
	if !slices.Equal(plan.Leftover, []string{"b@x"}) {
		t.Fatalf("容量用尽后剩余账号应留在全局代理: %+v", plan.Leftover)
	}

	// 预览是纯函数：连续两次结果一致，且不写库。
	again := PreviewDistribute(1, false, nil)
	if !slices.EqualFunc(plan.Groups, again.Groups, func(x, y DistributeGroupPlan) bool {
		return x.ID == y.ID && x.After == y.After && slices.Equal(x.Incoming, y.Incoming)
	}) || !slices.Equal(plan.Leftover, again.Leftover) {
		t.Fatalf("预览应确定: %+v vs %+v", plan, again)
	}
	if len(repository.AccountsInGroup(乙.ID)) != 0 {
		t.Fatal("预览不应写库")
	}
}

func TestPreviewDistributeRebalance(t *testing.T) {
	_, 乙, 丙 := setupDistribute(t)

	// 全部重新均衡，上限 3：6 个账号按最少优先重排成 3/3，停用的丙组被清空。
	plan := PreviewDistribute(3, true, nil)
	if plan.Mode != "rebalance" {
		t.Fatalf("模式应为 rebalance: %+v", plan)
	}
	if got := planGroupByName(t, plan, "甲组"); got.Existing != 3 || got.After != 3 {
		t.Fatalf("甲组重排后应为 3: %+v", got)
	}
	if got := planGroupByName(t, plan, "乙组"); got.Existing != 0 || got.After != 3 {
		t.Fatalf("乙组重排后应有 3 个: %+v", got)
	}
	if len(plan.Cleared) != 1 || plan.Cleared[0].Name != "丙组" || plan.Cleared[0].Existing != 1 || plan.Cleared[0].After != 0 {
		t.Fatalf("停用组应出现在将被清空列表: %+v", plan.Cleared)
	}
	if len(plan.Leftover) != 0 {
		t.Fatalf("6 个账号上限 3 恰好分满，不应有剩余: %+v", plan.Leftover)
	}
	_ = 乙

	// 上限 2：每组最多 2 个，6 个账号剩 2 个回全局代理。
	plan = PreviewDistribute(2, true, nil)
	if len(plan.Leftover) != 2 {
		t.Fatalf("容量不足的账号应回全局代理: %+v", plan.Leftover)
	}

	// 剔除参与组：排除乙后只剩甲（容量 3），其余 3 个账号全部回全局代理。
	plan = PreviewDistribute(3, true, []int64{乙.ID})
	if got := planGroupByName(t, plan, "甲组"); got.After != 3 {
		t.Fatalf("排除乙后甲应容纳 3 个: %+v", got)
	}
	if len(plan.Leftover) != 3 {
		t.Fatalf("容量不足的账号应全部回全局代理: %+v", plan.Leftover)
	}
	for _, g := range plan.Groups {
		if g.ID == 乙.ID {
			t.Fatalf("被排除的组不应出现在参与组里: %+v", plan.Groups)
		}
	}
	_ = 丙
}

func TestApplyDistribute(t *testing.T) {
	甲, 乙, 丙 := setupDistribute(t)

	// 执行 fill 预案：未分组账号按预案入组，库状态与预案一致，被移动账号的客户端被失效。
	plan := ApplyDistribute(4, false, nil)
	if got := repository.AccountByEmail("a@x"); got == nil || got.ProxyGroupID != 乙.ID {
		t.Fatalf("a@x 应分入乙组: %+v", got)
	}
	if got := repository.AccountByEmail("b@x"); got == nil || got.ProxyGroupID != 乙.ID {
		t.Fatalf("b@x 应同样分入乙组（最少优先）: %+v", got)
	}
	if got := repository.AccountByEmail("full@1"); got == nil || got.ProxyGroupID != 甲.ID {
		t.Fatalf("已分组账号不应被 fill 模式移动: %+v", got)
	}
	if len(plan.Leftover) != 0 {
		t.Fatalf("执行结果应与预案一致: %+v", plan)
	}

	// 执行 rebalance 预案（上限 3）：所有账号重排成 3/3，停用组清空（off@1 被移出丙组）。
	plan = ApplyDistribute(3, true, nil)
	if got := repository.AccountByEmail("off@1"); got == nil || got.ProxyGroupID == 丙.ID {
		t.Fatalf("rebalance 应把停用组账号移出丙组: %+v", got)
	}
	if n := len(repository.AccountsInGroup(甲.ID)); n != 3 {
		t.Fatalf("甲组重排后应有 3 个: %d", n)
	}
	if n := len(repository.AccountsInGroup(乙.ID)); n != 3 {
		t.Fatalf("乙组重排后应有 3 个: %d", n)
	}
	if n := len(repository.AccountsInGroup(丙.ID)); n != 0 {
		t.Fatalf("停用组应被清空: %d", n)
	}
	if len(plan.Cleared) != 1 || plan.Cleared[0].ID != 丙.ID {
		t.Fatalf("执行结果应包含清空列表: %+v", plan)
	}
}
