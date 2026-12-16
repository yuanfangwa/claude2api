package handler

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"claude2api/internal/config"
	"claude2api/internal/repository"
	"claude2api/internal/service"

	"github.com/gin-gonic/gin"
)

func setupSubscriptionTest(t *testing.T) *gin.Engine {
	r := setupGroupTest(t)
	r.GET("/api/subscriptions", AdminListSubscriptions)
	r.POST("/api/subscriptions/create", AdminCreateSubscription)
	r.POST("/api/subscriptions/update", AdminUpdateSubscription)
	r.POST("/api/subscriptions/delete", AdminDeleteSubscription)
	r.GET("/api/mihomo/status", AdminMihomoStatus)
	r.GET("/api/config", AdminGetConfig)
	return r
}

type subscriptionBody struct {
	Subscription struct {
		ID        int64  `json:"id"`
		Name      string `json:"name"`
		URLMasked string `json:"url_masked"`
	} `json:"subscription"`
	Subscriptions []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	} `json:"subscriptions"`
}

func TestSubscriptionEndpoints(t *testing.T) {
	r := setupSubscriptionTest(t)
	const token = "SECRET-TOKEN-XYZ"
	assertNoLeak := func(body []byte) {
		t.Helper()
		if strings.Contains(string(body), token) || strings.Contains(string(body), "token=") {
			t.Fatalf("响应不得回显订阅地址: %s", body)
		}
	}

	// 新增：地址只以脱敏形式返回。
	code, body := postJSON(t, r, "/api/subscriptions/create", map[string]any{"name": "机场A", "url": " https://sub.example.com/link?token=" + token})
	if code != http.StatusOK {
		t.Fatalf("新增订阅应 200: %d %s", code, body)
	}
	assertNoLeak(body)
	var created subscriptionBody
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}
	if created.Subscription.ID == 0 || created.Subscription.Name != "机场A" || created.Subscription.URLMasked != "https://sub.example.com/…" {
		t.Fatalf("新增订阅的响应异常: %s", body)
	}
	id := created.Subscription.ID

	// 列表。
	code, body = getJSON(t, r, "/api/subscriptions")
	var listed subscriptionBody
	if err := json.Unmarshal(body, &listed); err != nil {
		t.Fatal(err)
	}
	if code != http.StatusOK || len(listed.Subscriptions) != 1 || listed.Subscriptions[0].ID != id {
		t.Fatalf("列表应含刚新增的订阅: %d %s", code, body)
	}
	assertNoLeak(body)

	// 校验：同名、地址无效、请求格式错误。
	for _, tc := range []struct {
		name, path string
		body       any
		want, hint string
	}{
		{"同名订阅", "/api/subscriptions/create", map[string]any{"name": "机场A", "url": "https://b.example.com/x"}, "已有同名订阅", ""},
		{"地址无效", "/api/subscriptions/create", map[string]any{"url": "ftp://sub.example.com/" + token}, "订阅地址无效", ""},
		{"请求格式错误", "/api/subscriptions/create", "not-an-object", "请求格式错误", ""},
	} {
		code, body = postJSON(t, r, tc.path, tc.body)
		if code != http.StatusBadRequest || !strings.Contains(string(body), tc.want) {
			t.Fatalf("%s 应 400 并提示 %q: %d %s", tc.name, tc.want, code, body)
		}
		assertNoLeak(body)
	}

	// 改名与改地址：回传脱敏地址 = 不修改；明文新地址才更新。
	code, body = postJSON(t, r, "/api/subscriptions/update", map[string]any{"id": id, "name": "机场B", "url": "https://sub.example.com/…"})
	var updated subscriptionBody
	if err := json.Unmarshal(body, &updated); err != nil || code != http.StatusOK || updated.Subscription.Name != "机场B" || updated.Subscription.URLMasked != "https://sub.example.com/…" {
		t.Fatalf("只改名时地址应保持: %d %s", code, body)
	}
	code, body = postJSON(t, r, "/api/subscriptions/update", map[string]any{"id": id, "name": "机场B", "url": "https://new.example.com/link?token=" + token})
	if err := json.Unmarshal(body, &updated); err != nil || code != http.StatusOK || updated.Subscription.URLMasked != "https://new.example.com/…" {
		t.Fatalf("明文新地址应更新: %d %s", code, body)
	}
	assertNoLeak(body)
	if code, body = postJSON(t, r, "/api/subscriptions/update", map[string]any{"id": 999, "name": "x"}); code != http.StatusNotFound {
		t.Fatalf("修改不存在的订阅应 404: %d %s", code, body)
	}

	// 删除。
	if code, body = postJSON(t, r, "/api/subscriptions/delete", map[string]any{"id": 999}); code != http.StatusNotFound {
		t.Fatalf("删除不存在的订阅应 404: %d %s", code, body)
	}
	if code, body = postJSON(t, r, "/api/subscriptions/delete", map[string]any{"id": id}); code != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("删除应 200: %d %s", code, body)
	}
	if code, body = getJSON(t, r, "/api/subscriptions"); code != http.StatusOK || strings.Contains(string(body), `"id"`) {
		t.Fatalf("删除后列表应为空: %d %s", code, body)
	}
}

func TestDeleteSubscriptionReportsMarkedGroups(t *testing.T) {
	r := setupSubscriptionTest(t)
	view, err := service.CreateSubscription("", "https://a.example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	managed := &repository.ProxyGroup{Name: "香港 01", ProxyURL: "socks5://127.0.0.1:40001", Enabled: true, Note: service.MihomoNotePrefix + "香港 01", SubscriptionID: view.ID}
	manual := &repository.ProxyGroup{Name: "手动组", ProxyURL: "socks5://manual:1", Enabled: true, Note: "手动"}
	for _, g := range []*repository.ProxyGroup{managed, manual} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}

	code, body := postJSON(t, r, "/api/subscriptions/delete", map[string]any{"id": view.ID})
	if code != http.StatusOK || !strings.Contains(string(body), `"marked":1`) {
		t.Fatalf("删除订阅应报告被标记的分组数: %d %s", code, body)
	}
	g, _ := repository.ProxyGroupByID(managed.ID)
	if g.BlockedReason != "节点已从订阅移除" || !g.Enabled {
		t.Fatalf("托管分组应保留并标记受限: %+v", g)
	}
	if g, _ := repository.ProxyGroupByID(manual.ID); g.BlockedReason != "" {
		t.Fatalf("手动组不应受影响: %+v", g)
	}
}

func TestDeleteSubscriptionCascade(t *testing.T) {
	r := setupSubscriptionTest(t)

	subA, err := service.CreateSubscription("", "https://cascade-a.example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	subB, err := service.CreateSubscription("", "https://cascade-b.example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	mA := &repository.ProxyGroup{Name: "级联组", ProxyURL: "socks5://127.0.0.1:40201", Enabled: true, Note: service.MihomoNotePrefix + "香港 01", SubscriptionID: subA.ID}
	manual := &repository.ProxyGroup{Name: "手动组", ProxyURL: "socks5://manual:1", Enabled: true, Note: "手动"}
	mB := &repository.ProxyGroup{Name: "现状组", ProxyURL: "socks5://127.0.0.1:40202", Enabled: true, Note: service.MihomoNotePrefix + "香港 02", SubscriptionID: subB.ID}
	for _, g := range []*repository.ProxyGroup{mA, manual, mB} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		email  string
		group  int64
	}{
		{"cascaded@x.com", mA.ID},
		{"manual@x.com", manual.ID},
	} {
		if err := repository.UpsertAccount(&repository.Account{Email: tc.email, Status: "active", Cookies: map[string]string{"sessionKey": "k"}}); err != nil {
			t.Fatal(err)
		}
		if !repository.UpdateAccount(tc.email, func(x *repository.Account) { x.ProxyGroupID = tc.group }) {
			t.Fatal("绑定失败")
		}
	}

	// 连组删除：名下托管组被删、组内账号回全局，无关组与其账号不动。
	code, body := postJSON(t, r, "/api/subscriptions/delete", map[string]any{"id": subA.ID, "delete_groups": true})
	if code != http.StatusOK {
		t.Fatalf("级联删除应 200: %d %s", code, body)
	}
	var res struct {
		OK            bool `json:"ok"`
		Marked        int  `json:"marked"`
		DeletedGroups int  `json:"deleted_groups"`
		AccountsReset int  `json:"accounts_reset"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.DeletedGroups != 1 || res.Marked != 0 || res.AccountsReset != 1 {
		t.Fatalf("级联删除统计异常: %+v %s", res, body)
	}
	if _, ok := repository.ProxyGroupByID(mA.ID); ok {
		t.Fatal("级联删除应删掉托管分组")
	}
	if acct := repository.AccountByEmail("cascaded@x.com"); acct.ProxyGroupID != 0 {
		t.Fatalf("级联删除后账号应回全局: %d", acct.ProxyGroupID)
	}
	if g, ok := repository.ProxyGroupByID(manual.ID); !ok || g.BlockedReason != "" {
		t.Fatalf("手动组不应受影响: %+v", g)
	}
	if acct := repository.AccountByEmail("manual@x.com"); acct.ProxyGroupID != manual.ID {
		t.Fatalf("手动组的账号绑定不应受影响: %+v", acct)
	}

	// 不传 delete_groups：维持现状——托管组保留并标记受限。
	code, body = postJSON(t, r, "/api/subscriptions/delete", map[string]any{"id": subB.ID})
	if code != http.StatusOK {
		t.Fatalf("现状删除应 200: %d %s", code, body)
	}
	res = struct {
		OK            bool `json:"ok"`
		Marked        int  `json:"marked"`
		DeletedGroups int  `json:"deleted_groups"`
		AccountsReset int  `json:"accounts_reset"`
	}{}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Marked != 1 || res.DeletedGroups != 0 {
		t.Fatalf("现状删除应只标记不删除: %+v %s", res, body)
	}
	g, ok := repository.ProxyGroupByID(mB.ID)
	if !ok || g.BlockedReason != "节点已从订阅移除" {
		t.Fatalf("现状删除应保留托管组并标记受限: %+v ok=%v", g, ok)
	}
}

func TestMihomoStatusCountsSubscriptions(t *testing.T) {
	r := setupSubscriptionTest(t)
	type status struct {
		Running       bool `json:"running"`
		Configured    bool `json:"configured"`
		Subscriptions int  `json:"subscriptions"`
	}
	code, body := getJSON(t, r, "/api/mihomo/status")
	var st status
	if err := json.Unmarshal(body, &st); err != nil || code != http.StatusOK || st.Configured || st.Subscriptions != 0 {
		t.Fatalf("没有订阅时状态异常: %d %s", code, body)
	}
	// 单订阅时代的脱敏地址字段已随订阅列表下线。
	if strings.Contains(string(body), "subscription_masked") {
		t.Fatalf("不应再有单订阅的字段: %s", body)
	}
	if _, err := service.CreateSubscription("", "https://a.example.com/x"); err != nil {
		t.Fatal(err)
	}
	code, body = getJSON(t, r, "/api/mihomo/status")
	if err := json.Unmarshal(body, &st); err != nil || code != http.StatusOK || !st.Configured || st.Subscriptions != 1 {
		t.Fatalf("添加订阅后状态异常: %d %s", code, body)
	}
}

func TestConfigAPIDropsLegacySubscriptionURL(t *testing.T) {
	r := setupSubscriptionTest(t)
	config.Update(map[string]any{"subscription_url": "https://old.example.com/link?token=OLD-TOKEN"})
	code, body := getJSON(t, r, "/api/config")
	if code != http.StatusOK || strings.Contains(string(body), "OLD-TOKEN") || strings.Contains(string(body), "subscription_url") {
		t.Fatalf("配置接口不应再带出旧版订阅链接: %d %s", code, body)
	}
}
