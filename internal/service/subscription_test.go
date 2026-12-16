package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"claude2api/internal/repository"
)

// managedGroup 造一个归属于指定订阅的托管分组。
func managedGroup(t *testing.T, subID int64, node, name string) repository.ProxyGroup {
	t.Helper()
	g := &repository.ProxyGroup{
		Name:           name,
		ProxyURL:       "socks5://127.0.0.1:40001",
		Enabled:        true,
		Note:           MihomoNotePrefix + node,
		SubscriptionID: subID,
	}
	if err := repository.UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}
	return *g
}

// managedNames 取某个订阅名下全部托管分组的「节点名 → 分组名」。
// 托管分组的身份是"订阅 + 节点"：不同订阅可以有同名节点，所以要按订阅分别看。
func managedNames(t *testing.T, subscriptionID int64) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, g := range repository.ListProxyGroups() {
		if IsManagedGroup(g.Note) && g.SubscriptionID == subscriptionID {
			out[managedNodeName(g)] = g.Name
		}
	}
	return out
}

func TestCreateSubscriptionValidation(t *testing.T) {
	setupSyncTest(t)

	const token = "SECRET-TOKEN-123"
	for _, raw := range []string{
		"", "not-a-url", "ftp://sub.example.com/" + token, "http://", "https://",
		"https://sub.example.com/link?token=" + token + " has-space",
	} {
		_, err := CreateSubscription("", raw)
		if !errors.Is(err, ErrSubscriptionURLInvalid) {
			t.Fatalf("地址 %q 应判为无效: %v", raw, err)
		}
		if strings.Contains(err.Error(), token) {
			t.Fatalf("错误信息不得回显订阅地址: %v", err)
		}
	}

	view, err := CreateSubscription("  机场A  ", "  https://sub.example.com/link?token="+token+"  ")
	if err != nil {
		t.Fatalf("合法地址应创建成功: %v", err)
	}
	if view.Name != "机场A" || view.Nodes != 0 || view.SyncedAt != "" || view.CreatedAt == "" {
		t.Fatalf("订阅视图异常: %+v", view)
	}
	// 对外只给脱敏地址：主机与路径头可见，token 不可见。
	if !strings.HasPrefix(view.URLMasked, "https://sub.example.com/") || strings.Contains(view.URLMasked, token) {
		t.Fatalf("订阅地址应脱敏: %q", view.URLMasked)
	}
	if got := repository.ListSubscriptions(); len(got) != 1 || got[0].URL != "https://sub.example.com/link?token="+token {
		t.Fatalf("入库的应是去掉首尾空白的完整地址: %+v", got)
	}

	// 名称唯一；未命名可以多个。
	if _, err := CreateSubscription("机场A", "https://b.example.com/x"); !errors.Is(err, ErrSubscriptionNameTaken) {
		t.Fatalf("同名订阅应被拒绝: %v", err)
	}
	for i := range 2 {
		if _, err := CreateSubscription("", "https://unnamed.example.com/"+strings.Repeat("i", i+1)); err != nil {
			t.Fatalf("未命名的订阅可以有多个: %v", err)
		}
	}
	if _, err := CreateSubscription(strings.Repeat("长", subscriptionNameMaxRunes+1), "https://c.example.com/x"); !errors.Is(err, ErrSubscriptionNameTooLong) {
		t.Fatalf("超长名称应被拒绝: %v", err)
	}
}

func TestUpdateSubscriptionFollowsManagedGroups(t *testing.T) {
	setupSyncTest(t)
	sub, err := CreateSubscription("", "https://a.example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	other, err := CreateSubscription("机场B", "https://b.example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	// 自动名的托管组、被用户手改过的托管组、别的订阅的托管组、手动组各一个；
	// 再放一个手动组占用改名后会撞上的名字。
	managedGroup(t, sub.ID, "香港 01", "香港 01")
	managedGroup(t, sub.ID, "美国 03", "我的美国")
	managedGroup(t, sub.ID, "新加坡 04", "新加坡 04")
	managedGroup(t, other.ID, "香港 01", "机场B · 香港 01")
	manual := &repository.ProxyGroup{Name: "手动组", ProxyURL: "socks5://manual:1", Enabled: true, Note: "手动"}
	if err := repository.UpsertProxyGroup(manual); err != nil {
		t.Fatal(err)
	}
	if err := repository.UpsertProxyGroup(&repository.ProxyGroup{Name: "机场A · 新加坡 04", ProxyURL: "socks5://manual:2", Enabled: true, Note: "手动"}); err != nil {
		t.Fatal(err)
	}

	view, err := UpdateSubscription(sub.ID, "机场A", "")
	if err != nil {
		t.Fatalf("改名失败: %v", err)
	}
	if view.Name != "机场A" || view.ID != sub.ID {
		t.Fatalf("改名后的视图异常: %+v", view)
	}
	names := managedNames(t, sub.ID)
	want := map[string]string{
		"香港 01":  "机场A · 香港 01",
		"美国 03":  "我的美国",
		"新加坡 04": "机场A · 新加坡 04 (2)",
	}
	for node, name := range want {
		if names[node] != name {
			t.Fatalf("节点 %q 的分组应名为 %q，实际 %q（全部: %+v）", node, name, names[node], names)
		}
	}
	// 别的订阅的分组与手动组不受影响；分组总数不变（同名节点各是独立的分组）。
	if got := managedNames(t, other.ID); got["香港 01"] != "机场B · 香港 01" {
		t.Fatalf("别的订阅的分组不应被改名: %+v", got)
	}
	if g, _ := repository.ProxyGroupByID(manual.ID); g.Name != "手动组" || len(repository.ListProxyGroups()) != 6 {
		t.Fatalf("手动组不应被改名、分组数不应变化: %+v", repository.ListProxyGroups())
	}

	// 名称清空：自动名的组（含带了后缀的）回到纯节点名；手改过的仍不动。
	if _, err := UpdateSubscription(sub.ID, "", ""); err != nil {
		t.Fatalf("清空名称失败: %v", err)
	}
	names = managedNames(t, sub.ID)
	want = map[string]string{
		"香港 01":  "香港 01",
		"美国 03":  "我的美国",
		"新加坡 04": "新加坡 04",
	}
	for node, name := range want {
		if names[node] != name {
			t.Fatalf("清空名称后节点 %q 的分组应名为 %q，实际 %q", node, name, names[node])
		}
	}

	if _, err := UpdateSubscription(sub.ID, "机场B", ""); !errors.Is(err, ErrSubscriptionNameTaken) {
		t.Fatalf("改成别的订阅已有的名称应被拒绝: %v", err)
	}
	if _, err := UpdateSubscription(999, "x", ""); !errors.Is(err, ErrSubscriptionNotFound) {
		t.Fatalf("不存在的订阅应报不存在: %v", err)
	}
}

func TestDeleteSubscriptionKeepsGroups(t *testing.T) {
	setupSyncTest(t)
	sub, err := CreateSubscription("", "https://a.example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	kept, err := CreateSubscription("机场B", "https://b.example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	managedGroup(t, sub.ID, "香港 01", "香港 01")
	blocked := managedGroup(t, sub.ID, "美国 03", "美国 03")
	repository.UpdateProxyGroup(blocked.ID, func(x *repository.ProxyGroup) { x.BlockedReason = regionBlockedPrefix + "US" })
	otherGroup := managedGroup(t, kept.ID, "香港 01", "机场B · 香港 01")
	if err := writeSubscriptionCache(sub.ID, []byte(sampleSubscription)); err != nil {
		t.Fatal(err)
	}

	marked, _, _, err := DeleteSubscription(sub.ID, false)
	if err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if marked != 2 {
		t.Fatalf("它的两个托管分组都应被标记: %d", marked)
	}
	// 分组保留、绑定不丢，受限原因改为"节点已从订阅移除"（覆盖原有的实测受限）。
	for _, g := range repository.ListProxyGroups() {
		switch g.ID {
		case otherGroup.ID:
			if g.BlockedReason != "" {
				t.Fatalf("别的订阅的分组不应受影响: %+v", g)
			}
		default:
			if !IsManagedGroup(g.Note) || g.BlockedReason != nodeVanishedReason || !g.Enabled {
				t.Fatalf("被删订阅的托管组应保留并标记受限、不动启用开关: %+v", g)
			}
		}
	}
	if _, ok := readSubscriptionCache(sub.ID); ok {
		t.Fatal("删除订阅应清掉它的缓存")
	}
	if got := repository.ListSubscriptions(); len(got) != 1 || got[0].ID != kept.ID {
		t.Fatalf("只应删掉指定的订阅: %+v", got)
	}
	if _, _, _, err := DeleteSubscription(sub.ID, false); !errors.Is(err, ErrSubscriptionNotFound) {
		t.Fatalf("重复删除应报不存在: %v", err)
	}
}

func TestSubscriptionCacheIsOwnerOnly(t *testing.T) {
	setupSyncTest(t)
	if _, ok := readSubscriptionCache(7); ok {
		t.Fatal("没有缓存时应读不到")
	}
	if err := writeSubscriptionCache(7, []byte("proxies: []\n")); err != nil {
		t.Fatal(err)
	}
	data, ok := readSubscriptionCache(7)
	if !ok || string(data) != "proxies: []\n" {
		t.Fatalf("缓存内容应原样读回: %q ok=%v", data, ok)
	}
	for _, path := range []string{filepath.Dir(subscriptionCachePath(7)), subscriptionCachePath(7)} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		// 目录 0700、文件 0600：缓存含节点凭证，仅属主可访问。
		wantPerm := os.FileMode(0o600)
		if info.IsDir() {
			wantPerm = 0o700
		}
		if info.Mode().Perm() != wantPerm {
			t.Fatalf("%s 的权限应为仅属主可访问: %v", path, info.Mode().Perm())
		}
	}
	removeSubscriptionCache(7)
	if _, ok := readSubscriptionCache(7); ok {
		t.Fatal("缓存应已删除")
	}
	// 缓存不在 mihomo 的工作目录里：那是 mihomo 自己的数据目录。
	if strings.Contains(subscriptionCachePath(7), "mihomo") {
		t.Fatalf("缓存目录不应放在 mihomo 目录下: %s", subscriptionCachePath(7))
	}
}

func TestUpdateSubscriptionURL(t *testing.T) {
	setupSyncTest(t)
	view, err := CreateSubscription("机场A", "https://old.example.com/link?token=OLD-TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSubscriptionCache(view.ID, []byte(sampleSubscription)); err != nil {
		t.Fatal(err)
	}

	// 编辑表单里显示的是脱敏地址：回传脱敏串或空串都表示"不修改"。
	for _, raw := range []string{"", view.URLMasked} {
		got, err := UpdateSubscription(view.ID, "机场A", raw)
		if err != nil || got.URLMasked != "https://old.example.com/…" {
			t.Fatalf("回传脱敏串或空串不应改动地址: %+v err=%v", got, err)
		}
	}
	// 地址无效：整次修改都不生效（名称也不改）。
	const badURL = "ftp://new.example.com/link?token=NEW-TOKEN"
	if _, err := UpdateSubscription(view.ID, "机场C", badURL); !errors.Is(err, ErrSubscriptionURLInvalid) {
		t.Fatalf("无效地址应被拒绝: %v", err)
	}
	if s, _ := repository.SubscriptionByID(view.ID); s.Name != "机场A" || s.URL != "https://old.example.com/link?token=OLD-TOKEN" {
		t.Fatalf("被拒绝的修改不应落库: %+v", s)
	}

	// 明文新地址才更新；旧地址的缓存与拉取统计一并清掉，不把上一个机场的节点带过来。
	got, err := UpdateSubscription(view.ID, "机场C", "  https://new.example.com/link?token=NEW-TOKEN ")
	if err != nil {
		t.Fatalf("修改地址失败: %v", err)
	}
	if got.URLMasked != "https://new.example.com/…" || got.Name != "机场C" {
		t.Fatalf("修改后的视图异常: %+v", got)
	}
	if s, _ := repository.SubscriptionByID(view.ID); s.URL != "https://new.example.com/link?token=NEW-TOKEN" || s.Nodes != 0 || s.SyncedAt != "" {
		t.Fatalf("入库的应是去掉首尾空白的完整地址，拉取统计清零: %+v", s)
	}
	if _, ok := readSubscriptionCache(view.ID); ok {
		t.Fatal("换了地址不应沿用旧地址的缓存")
	}
}

func TestUpdateSubscriptionSameURLKeepsCacheAndStats(t *testing.T) {
	setupSyncTest(t)
	view, err := CreateSubscription("机场A", "https://old.example.com/link?token=OLD-TOKEN")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSubscriptionCache(view.ID, []byte(sampleSubscription)); err != nil {
		t.Fatal(err)
	}
	const syncedAt = "2026-12-13T10:02:11Z"
	if !repository.UpdateSubscription(view.ID, func(x *repository.Subscription) { x.Nodes, x.SyncedAt = 3, syncedAt }) {
		t.Fatal("准备拉取统计失败")
	}

	// 编辑时把原地址原样再填一遍：地址其实没变，缓存与拉取统计都应保留——
	// 否则下一次拉取失败就没有可沿用的节点了。
	if got, err := UpdateSubscription(view.ID, "机场A", " https://old.example.com/link?token=OLD-TOKEN "); err != nil || got.URLMasked != view.URLMasked {
		t.Fatalf("原地址重填不应改动地址: %+v err=%v", got, err)
	}
	if s, _ := repository.SubscriptionByID(view.ID); s.Nodes != 3 || s.SyncedAt != syncedAt {
		t.Fatalf("地址未变时拉取统计不应清零: %+v", s)
	}
	if _, ok := readSubscriptionCache(view.ID); !ok {
		t.Fatal("地址未变时不应清掉缓存")
	}
}

func TestUpdateSubscriptionKeepsNamesUniqueAgainstRenamedGroups(t *testing.T) {
	setupSyncTest(t)
	sub, err := CreateSubscription("", "https://a.example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	managedGroup(t, sub.ID, "新加坡 04", "新加坡 04")
	// 使用者把另一个托管组手改成了"机场A · 新加坡 04"：订阅改名后它不跟随改名，但这个名字仍是它的。
	managedGroup(t, sub.ID, "东京 09", "机场A · 新加坡 04")

	if _, err := UpdateSubscription(sub.ID, "机场A", ""); err != nil {
		t.Fatalf("改名失败: %v", err)
	}
	want := map[string]string{"新加坡 04": "机场A · 新加坡 04 (2)", "东京 09": "机场A · 新加坡 04"}
	got := managedNames(t, sub.ID)
	if len(got) != len(want) {
		t.Fatalf("分组数不应变化: %+v", got)
	}
	for node, name := range want {
		if got[node] != name {
			t.Fatalf("节点 %q 的分组应名为 %q，实际 %q（自动改名的分组不得占用手改过的分组名）", node, name, got[node])
		}
	}
}
