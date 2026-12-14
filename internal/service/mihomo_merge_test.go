package service

import (
	"slices"
	"strconv"
	"testing"

	"claude2api/internal/repository"

	"gopkg.in/yaml.v3"
)

// testSub 是测试用的订阅：ID、名称与节点名列表。
type testSub struct {
	id    int64
	name  string
	nodes []string
}

// planMerged 把若干测试订阅的节点合并规划。
func planMerged(portStart int, blocked []string, subs ...testSub) []MihomoNode {
	sources := make([]SubscriptionSource, 0, len(subs))
	for _, s := range subs {
		nodes := make([]ClashNode, 0, len(s.nodes))
		for _, name := range s.nodes {
			nodes = append(nodes, ClashNode{Name: name, Def: map[string]any{"name": name, "type": "http", "server": "127.0.0.1", "port": 9}})
		}
		sources = append(sources, SubscriptionSource{Sub: repository.Subscription{ID: s.id, Name: s.name}, Nodes: nodes})
	}
	return PlanMergedNodes(sources, portStart, blocked)
}

var (
	subOne = testSub{id: 1, nodes: []string{"香港 01", "日本 02"}}
	subTwo = testSub{id: 2, name: "机场B", nodes: []string{"香港 01", "美国 03"}}
)

func TestPlanMergedNodes(t *testing.T) {
	planned := planMerged(40001, []string{"香港"}, subOne, subTwo)
	for i, w := range []struct {
		node, name, subName, blocked string
		subID                        int64
		port                         int
	}{
		{node: "香港 01", name: "香港 01", subID: 1, port: 40001, blocked: "香港"},
		{node: "日本 02", name: "日本 02", subID: 1, port: 40002},
		{node: "香港 01", name: "香港 01 (2)", subID: 2, subName: "机场B", port: 40003, blocked: "香港"},
		{node: "美国 03", name: "美国 03", subID: 2, subName: "机场B", port: 40004},
	} {
		n := planned[i]
		if n.Node != w.node || n.Name != w.name || n.SubID != w.subID || n.SubName != w.subName || n.Port != w.port || n.Blocked != w.blocked {
			t.Fatalf("节点 %d 规划异常: %+v", i, n)
		}
	}

	// mihomo 配置里的节点名用的是配置内唯一的 Name，而不是订阅里的原始名。
	var conf struct {
		Proxies []struct {
			Name string `yaml:"name"`
		} `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(GenerateMihomoConfig(planned), &conf); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range conf.Proxies {
		names = append(names, p.Name)
	}
	if !slices.Equal(names, []string{"香港 01", "日本 02", "香港 01 (2)", "美国 03"}) {
		t.Fatalf("配置内节点名应唯一: %v", names)
	}
	// 不改动传入的节点定义：别名写在配置的副本上。
	if planned[2].Def["name"] != "香港 01" {
		t.Fatalf("节点原始定义不应被改写: %v", planned[2].Def)
	}
}

func TestSyncMergedNodesKeepsSameNamedNodesApart(t *testing.T) {
	setupSyncTest(t)
	full := planMerged(40001, nil, subOne, subTwo)

	stats, err := SyncMihomoGroups(full)
	if err != nil || stats != (MihomoSyncStats{Created: 4}) {
		t.Fatalf("首次同步异常: %+v err=%v", stats, err)
	}
	if got := managedNames(t, 1); got["香港 01"] != "香港 01" || got["日本 02"] != "日本 02" {
		t.Fatalf("订阅 1 的分组应保持纯节点名: %+v", got)
	}
	for node, name := range map[string]string{"香港 01": "机场B · 香港 01", "美国 03": "机场B · 美国 03"} {
		if got := managedNames(t, 2)[node]; got != name {
			t.Fatalf("订阅 2 的节点 %q 应名为 %q: %v", node, name, got)
		}
	}
	// 两个「香港 01」各占一个端口，端口与规划一致。
	wantURL := map[nodeIdentity]string{}
	for _, n := range full {
		wantURL[n.identity()] = "socks5://127.0.0.1:" + strconv.Itoa(n.Port)
	}
	if len(wantURL) != 4 {
		t.Fatalf("四个节点应各有端口: %v", wantURL)
	}
	for _, g := range repository.ListProxyGroups() {
		if !g.Enabled || g.BlockedReason != "" || g.ProxyURL != wantURL[nodeIdentity{subscriptionID: g.SubscriptionID, node: managedNodeName(g)}] {
			t.Fatalf("托管组状态异常: %+v", g)
		}
	}

	// 幂等。
	if stats, err = SyncMihomoGroups(full); err != nil || stats != (MihomoSyncStats{}) {
		t.Fatalf("重复同步应零变更: %+v err=%v", stats, err)
	}

	// 用户手改过名字的托管组：同步不碰名字。
	for _, g := range repository.ListProxyGroups() {
		if g.SubscriptionID == 2 && g.Note == MihomoNotePrefix+"香港 01" {
			repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) { x.Name = "我的香港" })
		}
	}
	if stats, err = SyncMihomoGroups(full); err != nil || stats != (MihomoSyncStats{}) {
		t.Fatalf("同步不应改名: %+v err=%v", stats, err)
	}
	if managedNames(t, 2)["香港 01"] != "我的香港" {
		t.Fatal("同步不应改写用户改过的分组名")
	}

	// 订阅 2 的「香港 01」下线：只有它被标记，订阅 1 的同名节点不受影响。
	partial := planMerged(40001, nil, subOne, testSub{id: 2, name: "机场B", nodes: []string{"美国 03"}})
	// 端口按合并后的顺序分配：「美国 03」前移一个端口，所以另有一次"更新"。
	if stats, err = SyncMihomoGroups(partial); err != nil || stats != (MihomoSyncStats{Updated: 1, Disabled: 1}) {
		t.Fatalf("节点下线统计异常: %+v err=%v", stats, err)
	}
	for _, g := range repository.ListProxyGroups() {
		vanished := g.SubscriptionID == 2 && g.Note == MihomoNotePrefix+"香港 01"
		if vanished != (g.BlockedReason == nodeVanishedReason) {
			t.Fatalf("受限状态异常: %+v", g)
		}
	}
	// 节点回归：受限自动解除。
	if stats, err = SyncMihomoGroups(full); err != nil || stats != (MihomoSyncStats{Updated: 2}) {
		t.Fatalf("节点回归统计异常: %+v err=%v", stats, err)
	}
}

func TestSyncMarksGroupsOfMissingSubscription(t *testing.T) {
	setupSyncTest(t)
	if _, err := SyncMihomoGroups(planMerged(40001, nil, subOne, subTwo)); err != nil {
		t.Fatal(err)
	}
	// 订阅 2 本次没有并入任何节点（拉取失败且没有缓存）：重写后的配置里没有它的端口，
	// 它名下的分组必须标记受限——否则组内账号会被派到一个不通的出口。
	stats, err := SyncMihomoGroups(planMerged(40001, nil, subOne))
	if err != nil || stats != (MihomoSyncStats{Disabled: 2}) {
		t.Fatalf("没有并入节点的订阅，其分组应被标记: %+v err=%v", stats, err)
	}
	for _, g := range repository.ListProxyGroups() {
		if vanished := g.SubscriptionID == 2; vanished != (g.BlockedReason == nodeVanishedReason) {
			t.Fatalf("受限状态异常: %+v", g)
		}
	}
	// 订阅 2 恢复：受限自动解除。
	if stats, err = SyncMihomoGroups(planMerged(40001, nil, subOne, subTwo)); err != nil || stats != (MihomoSyncStats{Updated: 2}) {
		t.Fatalf("恢复后应解除受限: %+v err=%v", stats, err)
	}
}

func TestSyncAdoptsLegacyManagedGroups(t *testing.T) {
	t.Run("只有一个订阅时认领", func(t *testing.T) {
		setupSyncTest(t)
		// 旧版单订阅同步出来的托管组没有订阅归属。
		for _, node := range []string{"香港 01", "日本 02"} {
			legacy := &repository.ProxyGroup{Name: node, ProxyURL: "socks5://127.0.0.1:40009", Enabled: true, Note: MihomoNotePrefix + node}
			if err := repository.UpsertProxyGroup(legacy); err != nil {
				t.Fatal(err)
			}
		}
		stats, err := SyncMihomoGroups(planMerged(40001, nil, testSub{id: 7, name: "机场", nodes: []string{"香港 01", "日本 02", "美国 03"}}))
		if err != nil || stats != (MihomoSyncStats{Created: 1, Updated: 2}) {
			t.Fatalf("旧组应被复用而不是重建: %+v err=%v", stats, err)
		}
		if got := len(repository.ListProxyGroups()); got != 3 {
			t.Fatalf("不应出现重复分组: %d", got)
		}
		names := managedNames(t, 7)
		if names["香港 01"] != "香港 01" || names["日本 02"] != "日本 02" || names["美国 03"] != "机场 · 美国 03" {
			t.Fatalf("认领的旧组保留原名，新节点按新订阅命名: %+v", names)
		}
	})

	t.Run("多个订阅时分不清归属，不认领", func(t *testing.T) {
		setupSyncTest(t)
		legacy := &repository.ProxyGroup{Name: "香港 01", ProxyURL: "socks5://127.0.0.1:40009", Enabled: true, Note: MihomoNotePrefix + "香港 01"}
		if err := repository.UpsertProxyGroup(legacy); err != nil {
			t.Fatal(err)
		}
		if _, err := SyncMihomoGroups(planMerged(40001, nil, subOne, subTwo)); err != nil {
			t.Fatal(err)
		}
		// 旧组没有被认领（归属不明），它的节点也不在这次的列表里：照常标记受限。
		g, _ := repository.ProxyGroupByID(legacy.ID)
		if g.SubscriptionID != 0 || g.BlockedReason != nodeVanishedReason {
			t.Fatalf("分不清归属的旧组不应被认领，节点不在配置里则标记受限: %+v", g)
		}
	})
}
