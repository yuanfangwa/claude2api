package repository

import (
	"testing"
)

func TestInsertAndListAccountEvents(t *testing.T) {
	setupTestDB(t)

	for _, e := range []*AccountEvent{
		{Email: "a@x", Action: "removed", Reason: "会话失效", Source: "refresh"},
		{Email: "b@x", Action: "removed", Reason: "手动删除", Source: "manual"},
		{Email: "c@x", Action: "error", Reason: "出口不可达", Source: "refresh"},
	} {
		if err := InsertAccountEvent(e); err != nil {
			t.Fatal(err)
		}
		if e.ID == 0 || e.CreatedAt == "" {
			t.Fatalf("插入后应回填 ID 与时间: %+v", e)
		}
	}

	events := ListAccountEvents(10)
	if len(events) != 3 {
		t.Fatalf("应查到 3 条: %d", len(events))
	}
	if events[0].Email != "c@x" || events[2].Email != "a@x" {
		t.Fatalf("应按新到旧排序: %+v", events)
	}

	// limit 生效；缺账号或事件类型的记录被拒绝。
	if got := ListAccountEvents(1); len(got) != 1 || got[0].Email != "c@x" {
		t.Fatalf("limit 应生效: %+v", got)
	}
	if err := InsertAccountEvent(&AccountEvent{Action: "removed"}); err == nil {
		t.Fatal("缺账号应报错")
	}
	if err := InsertAccountEvent(&AccountEvent{Email: "d@x"}); err == nil {
		t.Fatal("缺事件类型应报错")
	}
	// 时间由服务端生成：传入值被覆盖。
	e := &AccountEvent{Email: "d@x", Action: "removed", CreatedAt: "2020-01-01T00:00:00Z"}
	if err := InsertAccountEvent(e); err != nil || e.CreatedAt == "2020-01-01T00:00:00Z" {
		t.Fatalf("时间应由服务端生成: %+v err=%v", e, err)
	}
}

func TestLatestAccountEvent(t *testing.T) {
	setupTestDB(t)

	if got := LatestAccountEvent("a@x"); got != nil {
		t.Fatalf("没有记录时应返回 nil: %+v", got)
	}
	for _, e := range []*AccountEvent{
		{Email: "a@x", Action: "error", Reason: "首次"},
		{Email: "b@x", Action: "removed", Reason: "别的账号，不参与比较"},
		{Email: "a@x", Action: "error", Reason: "最新"},
	} {
		if err := InsertAccountEvent(e); err != nil {
			t.Fatal(err)
		}
	}
	got := LatestAccountEvent("a@x")
	if got == nil || got.Reason != "最新" {
		t.Fatalf("应只取该账号最新的一条: %+v", got)
	}
}

func TestAccountEventGroupNameRoundTrip(t *testing.T) {
	setupTestDB(t)
	if err := InsertAccountEvent(&AccountEvent{
		Email: "g@x", Action: "removed", Reason: "会话失效", Source: "refresh", GroupName: "Tw-1",
	}); err != nil {
		t.Fatal(err)
	}
	last := LatestAccountEvent("g@x")
	if last == nil || last.GroupName != "Tw-1" {
		t.Fatalf("group_name 应 round-trip 为 Tw-1，得到 %+v", last)
	}
}

func TestAccountGroupNameResolution(t *testing.T) {
	setupTestDB(t)
	if got := (Account{ProxyGroupID: 0}).GroupName(); got != "全局" {
		t.Fatalf("全局池应得 全局，得到 %q", got)
	}
	g := &ProxyGroup{Name: "Tw-2", ProxyURL: "socks5://10.0.0.9:1082", Enabled: true}
	if err := UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}
	if got := (Account{ProxyGroupID: g.ID}).GroupName(); got != "Tw-2" {
		t.Fatalf("应得组名 Tw-2，得到 %q", got)
	}
	if got := (Account{ProxyGroupID: 99999}).GroupName(); got != "" {
		t.Fatalf("已删组应得空串，得到 %q", got)
	}
}
