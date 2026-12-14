package service

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

// legacyManagedGroup 造一个旧版单订阅同步出来的托管组：没有订阅归属。
func legacyManagedGroup(t *testing.T, node, proxyURL string) repository.ProxyGroup {
	t.Helper()
	g := &repository.ProxyGroup{Name: node, ProxyURL: proxyURL, Enabled: true, Note: MihomoNotePrefix + node}
	if err := repository.UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}
	return *g
}

func TestMigrateLegacySubscription(t *testing.T) {
	setupSyncTest(t)
	// 旧版的现状：订阅链接在配置文件里，托管组没有订阅归属，账号绑在托管组上。
	const legacyURL = "https://old.example.com/link?token=LEGACY-TOKEN"
	config.Update(map[string]any{"subscription_url": legacyURL})
	hk := legacyManagedGroup(t, "香港 01", "socks5://127.0.0.1:40001")
	jp := legacyManagedGroup(t, "日本 02", "socks5://127.0.0.1:40002")
	manual := &repository.ProxyGroup{Name: "手动组", ProxyURL: "socks5://manual:1", Enabled: true, Note: "手动"}
	if err := repository.UpsertProxyGroup(manual); err != nil {
		t.Fatal(err)
	}
	if err := repository.UpsertAccount(&repository.Account{
		Email: "a@example.com", Status: "active", Cookies: map[string]string{"sessionKey": "sk-test"}, ProxyGroupID: hk.ID,
	}); err != nil {
		t.Fatal(err)
	}

	MigrateLegacySubscription()

	subs := repository.ListSubscriptions()
	if len(subs) != 1 || subs[0].Name != "" || subs[0].URL != legacyURL || subs[0].Nodes != 2 || subs[0].SyncedAt != "" {
		t.Fatalf("旧链接应迁成第一条订阅（不取名，节点数=已有托管组数，从未拉取）: %+v", subs)
	}
	for _, id := range []int64{hk.ID, jp.ID} {
		g, _ := repository.ProxyGroupByID(id)
		if g.SubscriptionID != subs[0].ID || g.Name == "" || g.Note == "" {
			t.Fatalf("旧托管组应归到迁入的订阅名下且原样保留: %+v", g)
		}
	}
	if g, _ := repository.ProxyGroupByID(hk.ID); g.Name != "香港 01" {
		t.Fatalf("迁移不应改分组名: %+v", g)
	}
	if g, _ := repository.ProxyGroupByID(manual.ID); g.SubscriptionID != 0 {
		t.Fatalf("手动组不应被认领: %+v", g)
	}
	if config.Get().SubscriptionURL != "" {
		t.Fatal("迁移后应清空配置里的旧订阅链接")
	}
	if acct := repository.AccountByEmail("a@example.com"); acct == nil || acct.ProxyGroupID != hk.ID {
		t.Fatalf("迁移不得改动账号绑定: %+v", acct)
	}

	// 迁移后的首次同步沿用原有分组：不重建、不改名、绑定不动。
	nodes, err := ParseClashSubscription([]byte(clashNodes("香港 01", "日本 02")))
	if err != nil {
		t.Fatal(err)
	}
	stats, err := SyncMihomoGroups(PlanMergedNodes([]SubscriptionSource{{Sub: subs[0], Nodes: nodes}}, 40001, nil))
	if err != nil || stats != (MihomoSyncStats{}) {
		t.Fatalf("迁移后的首次同步应零变更: %+v err=%v", stats, err)
	}
	if got := len(repository.ListProxyGroups()); got != 3 {
		t.Fatalf("不应出现重复分组: %d", got)
	}
	if names := managedNames(t, subs[0].ID); names["香港 01"] != "香港 01" || names["日本 02"] != "日本 02" {
		t.Fatalf("已有分组名应保持不变: %+v", names)
	}

	// 幂等；订阅表已有数据后，配置里再出现旧字段也不再导入。
	MigrateLegacySubscription()
	config.Update(map[string]any{"subscription_url": "https://another.example.com/x"})
	MigrateLegacySubscription()
	if got := repository.ListSubscriptions(); len(got) != 1 {
		t.Fatalf("不应重复导入: %+v", got)
	}
}

func TestMigrateLegacySubscriptionWithoutLegacyConfig(t *testing.T) {
	setupSyncTest(t)
	MigrateLegacySubscription()
	if got := repository.ListSubscriptions(); len(got) != 0 {
		t.Fatalf("没有旧链接时不应凭空建订阅: %+v", got)
	}
}

// writeLegacyMihomoConfig 模拟旧版上次同步留下的 mihomo 配置（节点表）。
func writeLegacyMihomoConfig(t *testing.T, names ...string) {
	t.Helper()
	parsed, err := ParseClashSubscription([]byte(clashNodes(names...)))
	if err != nil {
		t.Fatal(err)
	}
	planned := PlanMergedNodes([]SubscriptionSource{{Nodes: parsed}}, 40001, nil)
	if err := WriteMihomoConfig(planned); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateLegacySubscriptionSeedsCache(t *testing.T) {
	setupSyncTest(t)
	config.Update(map[string]any{"subscription_url": "https://old.example.com/link?token=LEGACY-TOKEN"})
	legacyManagedGroup(t, "香港 01", "socks5://127.0.0.1:40001")
	legacyManagedGroup(t, "日本 02", "socks5://127.0.0.1:40002")
	writeLegacyMihomoConfig(t, "香港 01", "日本 02")

	MigrateLegacySubscription()

	subs := repository.ListSubscriptions()
	if len(subs) != 1 {
		t.Fatalf("应迁入一条订阅: %+v", subs)
	}
	// 旧版没有逐订阅缓存：迁移时用现有的 mihomo 配置（上次同步写入的节点表）补一份，
	// 内容就是上次同步的节点。
	cached, ok := readSubscriptionCache(subs[0].ID)
	if !ok {
		t.Fatal("迁移应为迁入的订阅补一份缓存")
	}
	nodes, err := ParseClashSubscription(cached)
	if err != nil || len(nodes) != 2 || nodes[0].Name != "香港 01" || nodes[1].Name != "日本 02" {
		t.Fatalf("补的缓存应与上次同步的节点一致: %+v err=%v", nodes, err)
	}
	if info, err := os.Stat(subscriptionCachePath(subs[0].ID)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("缓存应仅属主可读: %v %v", info, err)
	}
}

// 升级后的首次同步：旧订阅拉取失败、另一个订阅成功。旧订阅的节点来自迁移时补的缓存，
// 它名下的分组必须原样可用——没有这份缓存的话，它的分组会因为"节点不在配置里"被全部标记受限。
func TestSyncAfterMigrationKeepsLegacyGroupsWhenFetchFails(t *testing.T) {
	setupMihomoSyncTest(t)
	legacySource := serveSubscription(t, clashNodes("香港 01", "日本 02"))
	config.Update(map[string]any{"subscription_url": legacySource.URL() + "/link?token=LEGACY-TOKEN"})
	hk := legacyManagedGroup(t, "香港 01", "socks5://127.0.0.1:40001")
	jp := legacyManagedGroup(t, "日本 02", "socks5://127.0.0.1:40002")
	writeLegacyMihomoConfig(t, "香港 01", "日本 02")
	MigrateLegacySubscription()
	if _, err := CreateSubscription("机场B", serveSubscription(t, clashNodes("美国 03")).URL()); err != nil {
		t.Fatal(err)
	}

	legacySource.set(http.StatusInternalServerError, "")
	result := mustSync(t)
	legacy := result.Subscriptions[0]
	if legacy.Name != "" || !legacy.Cached || legacy.Nodes != 2 || !strings.Contains(legacy.Error, "500") {
		t.Fatalf("旧订阅拉取失败时应沿用迁移补的缓存: %+v", legacy)
	}
	wantProxyURL := map[int64]string{hk.ID: "socks5://127.0.0.1:40001", jp.ID: "socks5://127.0.0.1:40002"}
	for id, proxyURL := range wantProxyURL {
		g, _ := repository.ProxyGroupByID(id)
		if g.BlockedReason != "" || !g.Enabled || g.ProxyURL != proxyURL {
			t.Fatalf("旧订阅名下的分组应保持可用、端口不变: %+v", g)
		}
	}
	if result.Nodes != 3 || result.Stats != (MihomoSyncStats{Created: 1}) {
		t.Fatalf("应为旧订阅的 2 个节点沿用 + 新订阅的 1 个节点建组: %+v", result)
	}
}
