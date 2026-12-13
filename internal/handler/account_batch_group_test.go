package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"claude2api/internal/repository"
	"claude2api/internal/service"
)

// seedAccounts 建若干带 sessionKey 的账号，供刷新与改组测试使用。
func seedAccounts(t *testing.T, emails ...string) {
	t.Helper()
	for _, email := range emails {
		if err := repository.UpsertAccount(&repository.Account{
			Email: email, Status: "active", Cookies: map[string]string{"sessionKey": "sk-" + email},
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBatchAssignGroupEndpoint(t *testing.T) {
	r := setupGroupTest(t)
	seedAccounts(t, "a@example.com", "b@example.com", "c@example.com")
	good := &repository.ProxyGroup{Name: "可用组", ProxyURL: "socks5://10.0.0.1:1080", Enabled: true}
	// 受限组的地址带凭证：响应里绝不能出现。
	blocked := &repository.ProxyGroup{
		Name: "受限组", ProxyURL: "socks5://user:secret-pw@10.0.0.2:1080", Enabled: true,
		BlockedReason: service.RegionRestriction("HK", nil),
	}
	for _, g := range []*repository.ProxyGroup{good, blocked} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	groupOf := func(email string) int64 {
		t.Helper()
		a := repository.AccountByEmail(email)
		if a == nil {
			t.Fatalf("账号 %s 不存在", email)
		}
		return a.ProxyGroupID
	}

	// 成功：只改名单内存在的账号，响应给出实际改动的邮箱。
	code, body := postJSON(t, r, "/api/accounts/batch-group", map[string]any{
		"emails": []string{"a@example.com", "b@example.com", "missing@example.com"}, "proxy_group_id": good.ID,
	})
	if code != http.StatusOK {
		t.Fatalf("批量改组应 200: %d %s", code, body)
	}
	var res struct {
		Updated int      `json:"updated"`
		Emails  []string `json:"emails"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if res.Updated != 2 || len(res.Emails) != 2 {
		t.Fatalf("应更新 2 个账号: %+v", res)
	}
	if bytes.Contains(body, []byte("secret-pw")) || bytes.Contains(body, []byte("proxy_url")) {
		t.Fatalf("响应泄漏了代理地址或凭证: %s", body)
	}
	if groupOf("a@example.com") != good.ID || groupOf("b@example.com") != good.ID || groupOf("c@example.com") != 0 {
		t.Fatalf("改组结果异常: a=%d b=%d c=%d", groupOf("a@example.com"), groupOf("b@example.com"), groupOf("c@example.com"))
	}

	// 0 = 回到全局代理。
	code, body = postJSON(t, r, "/api/accounts/batch-group", map[string]any{
		"emails": []string{"a@example.com"}, "proxy_group_id": 0,
	})
	if code != http.StatusOK || groupOf("a@example.com") != 0 {
		t.Fatalf("改回全局应成功: %d %s group=%d", code, body, groupOf("a@example.com"))
	}

	// 受限组不能作为目标：400 并说明原因，账号不动。
	code, body = postJSON(t, r, "/api/accounts/batch-group", map[string]any{
		"emails": []string{"a@example.com"}, "proxy_group_id": blocked.ID,
	})
	if code != http.StatusBadRequest || !bytes.Contains(body, []byte("受限")) {
		t.Fatalf("受限组应 400 并说明原因: %d %s", code, body)
	}
	if groupOf("a@example.com") != 0 {
		t.Fatal("被拒绝的请求不应改动账号")
	}

	// 没选账号、非法 ID：400。
	for _, bad := range []map[string]any{
		{"emails": []string{}, "proxy_group_id": good.ID},
		{"emails": []string{"a@example.com"}, "proxy_group_id": "abc"},
	} {
		if code, _ := postJSON(t, r, "/api/accounts/batch-group", bad); code != http.StatusBadRequest {
			t.Fatalf("非法请求 %v 应 400: %d", bad, code)
		}
	}
}

func TestRefreshEndpointReportsSkip(t *testing.T) {
	r := setupGroupTest(t)
	blocked := &repository.ProxyGroup{
		Name: "受限组", ProxyURL: "socks5://10.0.0.2:1080", Enabled: true,
		BlockedReason: service.RegionRestriction("HK", nil),
	}
	if err := repository.UpsertProxyGroup(blocked); err != nil {
		t.Fatal(err)
	}
	seedAccounts(t, "a@example.com")
	repository.UpdateAccount("a@example.com", func(a *repository.Account) { a.ProxyGroupID = blocked.ID })

	// 受限组的账号不检测：如实返回"跳过"及原因，而不是让前端当成"已更新"。
	code, body := postJSON(t, r, "/api/accounts/refresh", map[string]any{"email": "a@example.com"})
	if code != http.StatusOK {
		t.Fatalf("受限组账号刷新应 200: %d %s", code, body)
	}
	var res struct {
		Skipped string                  `json:"skipped"`
		Removed int                     `json:"removed"`
		Account struct{ Status string } `json:"account"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if res.Skipped == "" || res.Removed != 0 || res.Account.Status != "active" {
		t.Fatalf("应返回跳过及原因: %s", body)
	}
	if bytes.Contains(body, []byte("sk-a@example.com")) {
		t.Fatalf("响应泄漏了 sessionKey: %s", body)
	}

	// 缺 sessionKey 的账号：404。
	seedAccounts(t, "nosession@example.com")
	repository.UpdateAccount("nosession@example.com", func(a *repository.Account) { a.Cookies = map[string]string{} })
	if code, _ := postJSON(t, r, "/api/accounts/refresh", map[string]any{"email": "nosession@example.com"}); code != http.StatusNotFound {
		t.Fatalf("缺 sessionKey 应 404: %d", code)
	}
}

func TestAccountsViewExposesLastError(t *testing.T) {
	r := setupGroupTest(t)
	seedAccounts(t, "a@example.com", "b@example.com")
	repository.UpdateAccount("a@example.com", func(a *repository.Account) {
		a.Status, a.LastError = "error", "连接被中断"
	})

	req := httptest.NewRequest(http.MethodGet, "/api/accounts", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if !bytes.Contains(rec.Body.Bytes(), []byte(`"last_error":"连接被中断"`)) {
		t.Fatalf("账号视图应带出失败原因: %s", rec.Body.Bytes())
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("sk-a@example.com")) || bytes.Contains(rec.Body.Bytes(), []byte("sessionKey")) {
		t.Fatalf("账号视图泄漏了 sessionKey: %s", rec.Body.Bytes())
	}
}
