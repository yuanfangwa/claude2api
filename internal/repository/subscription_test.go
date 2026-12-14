package repository

import (
	"errors"
	"testing"
)

func TestSubscriptionCRUD(t *testing.T) {
	setupTestDB(t)

	if got := ListSubscriptions(); len(got) != 0 {
		t.Fatalf("初始应没有订阅: %+v", got)
	}
	named := &Subscription{Name: "机场A", URL: "https://a.example.com/link?token=secret-a"}
	unnamed := &Subscription{Name: "", URL: "https://b.example.com/link?token=secret-b"}
	for _, s := range []*Subscription{named, unnamed} {
		if err := InsertSubscription(s); err != nil {
			t.Fatal(err)
		}
		if s.ID == 0 || s.CreatedAt == "" {
			t.Fatalf("插入后应回填 ID 与创建时间: %+v", s)
		}
	}

	// 列表按 ID 升序 = 添加顺序。
	got := ListSubscriptions()
	if len(got) != 2 || got[0].ID != named.ID || got[1].ID != unnamed.ID {
		t.Fatalf("列表应按添加顺序返回: %+v", got)
	}
	if got[0].URL != named.URL || got[0].Nodes != 0 || got[0].SyncedAt != "" {
		t.Fatalf("订阅字段应原样存取、同步信息初始为零值: %+v", got[0])
	}

	if s, ok := SubscriptionByID(unnamed.ID); !ok || s.URL != unnamed.URL {
		t.Fatalf("按 ID 应查到订阅: %+v ok=%v", s, ok)
	}
	if _, ok := SubscriptionByID(999); ok {
		t.Fatal("不存在的 ID 不应查到")
	}
	if _, ok := SubscriptionByName("机场A"); !ok {
		t.Fatal("应能按名称查到订阅")
	}
	if _, ok := SubscriptionByName("机场a"); ok {
		t.Fatal("名称区分大小写")
	}
	if _, ok := SubscriptionByName(""); ok {
		t.Fatal("空名称不做匹配：未命名的订阅可以有多个")
	}

	if !UpdateSubscription(named.ID, func(x *Subscription) {
		x.Name, x.Nodes, x.SyncedAt = "新名字", 12, "2026-12-14T00:00:00Z"
	}) {
		t.Fatal("修改订阅应成功")
	}
	if s, _ := SubscriptionByName("新名字"); s.Nodes != 12 || s.SyncedAt != "2026-12-14T00:00:00Z" {
		t.Fatalf("修改应落库: %+v", s)
	}
	if UpdateSubscription(999, func(*Subscription) {}) {
		t.Fatal("修改不存在的订阅应返回 false")
	}

	if err := DeleteSubscription(unnamed.ID); err != nil {
		t.Fatalf("删除订阅失败: %v", err)
	}
	if got := ListSubscriptions(); len(got) != 1 || got[0].ID != named.ID {
		t.Fatalf("删除后只剩一个订阅: %+v", got)
	}
	if err := DeleteSubscription(999); !errors.Is(err, ErrSubscriptionNotFound) {
		t.Fatalf("删除不存在的订阅应报不存在: %v", err)
	}
}

func TestAdoptManagedGroups(t *testing.T) {
	setupTestDB(t)

	legacy := &ProxyGroup{Name: "香港 01", ProxyURL: "socks5://127.0.0.1:40001", Enabled: true, Note: "mihomo:香港 01"}
	owned := &ProxyGroup{Name: "香港 02", ProxyURL: "socks5://127.0.0.1:40002", Enabled: true, Note: "mihomo:香港 02", SubscriptionID: 7}
	manual := &ProxyGroup{Name: "手动组", ProxyURL: "socks5://manual:1", Enabled: true, Note: "手动"}
	for _, g := range []*ProxyGroup{legacy, owned, manual} {
		if err := UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}

	// 只认领"托管且没有订阅归属"的分组：已有归属的与手动组都不动。
	if n := AdoptManagedGroups(1, "mihomo:"); n != 1 {
		t.Fatalf("应认领 1 个分组: %d", n)
	}
	for _, g := range ListProxyGroups() {
		switch g.ID {
		case legacy.ID:
			if g.SubscriptionID != 1 {
				t.Fatalf("旧托管组应归到订阅 1: %+v", g)
			}
		case owned.ID:
			if g.SubscriptionID != 7 {
				t.Fatalf("已有归属的分组不应被改写: %+v", g)
			}
		case manual.ID:
			if g.SubscriptionID != 0 {
				t.Fatalf("手动组不应被认领: %+v", g)
			}
		}
	}

	// 没有无主分组时是空操作。
	if n := AdoptManagedGroups(2, "mihomo:"); n != 0 {
		t.Fatalf("没有无主分组时不应认领: %d", n)
	}

	// 分组的订阅归属不随编辑接口丢失（Upsert 的更新路径只改可编辑字段）。
	legacy.Name = "改个名"
	if err := UpsertProxyGroup(legacy); err != nil {
		t.Fatal(err)
	}
	if g, _ := ProxyGroupByID(legacy.ID); g.SubscriptionID != 1 || g.Name != "改个名" {
		t.Fatalf("编辑分组应保留订阅归属: %+v", g)
	}
}
