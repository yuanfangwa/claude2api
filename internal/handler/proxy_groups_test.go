package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"claude2api/internal/config"
	"claude2api/internal/repository"
	"claude2api/internal/service"

	"github.com/gin-gonic/gin"
)

func setupGroupTest(t *testing.T) *gin.Engine {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.WriteFile("config.example.yaml", []byte("admin_password: local-test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config.Load()
	config.Update(map[string]any{"proxy": "http://global:2"})
	if err := repository.InitDB(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repository.CloseDB(); err != nil {
			t.Error(err)
		}
	})

	r := gin.New()
	r.GET("/api/proxy-groups", AdminListProxyGroups)
	r.POST("/api/proxy-groups/create", AdminCreateProxyGroup)
	r.POST("/api/proxy-groups/update", AdminUpdateProxyGroup)
	r.POST("/api/proxy-groups/delete", AdminDeleteProxyGroup)
	r.POST("/api/proxy-groups/distribute", AdminDistributeProxyGroups)
	r.POST("/api/accounts/update", AdminUpdateAccountProxy)
	return r
}

func postJSON(t *testing.T, r *gin.Engine, path string, body any) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestCreateGroupValidation(t *testing.T) {
	r := setupGroupTest(t)

	// 空 URL 拒绝。
	code, _ := postJSON(t, r, "/api/proxy-groups/create", map[string]any{"name": "组A", "proxy_url": "  ", "enabled": true})
	if code != http.StatusBadRequest {
		t.Fatalf("空 URL 应 400: %d", code)
	}
	// 坏 scheme 拒绝。
	code, _ = postJSON(t, r, "/api/proxy-groups/create", map[string]any{"name": "组B", "proxy_url": "ftp://1.2.3.4:21", "enabled": true})
	if code != http.StatusBadRequest {
		t.Fatalf("坏 scheme 应 400: %d", code)
	}
	// 合法创建。
	code, body := postJSON(t, r, "/api/proxy-groups/create", map[string]any{"name": "主出口", "proxy_url": "socks5://u:realpass@1.2.3.4:1080", "note": "", "enabled": true})
	if code != http.StatusOK {
		t.Fatalf("合法创建应 200: %d %s", code, body)
	}

	// 列表含脱敏地址、不含明文凭证。
	req := httptest.NewRequest(http.MethodGet, "/api/proxy-groups", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	list := string(rec.Body.Bytes())
	if !bytes.Contains(rec.Body.Bytes(), []byte("socks5://u:***@1.2.3.4:1080")) {
		t.Fatalf("列表应返回脱敏地址: %s", list)
	}
	if bytes.Contains(rec.Body.Bytes(), []byte("realpass")) {
		t.Fatal("列表泄漏了明文凭证")
	}
	// 名称重复拒绝。
	code, _ = postJSON(t, r, "/api/proxy-groups/create", map[string]any{"name": "主出口", "proxy_url": "http://h:1", "enabled": true})
	if code != http.StatusBadRequest {
		t.Fatalf("重名应 400: %d", code)
	}
}

func TestUpdateGroupMaskedURLNoOp(t *testing.T) {
	r := setupGroupTest(t)

	if code, _ := postJSON(t, r, "/api/proxy-groups/create", map[string]any{"name": "组U", "proxy_url": "socks5://u:realpass@1.2.3.4:1080", "enabled": true}); code != http.StatusOK {
		t.Fatal("创建失败")
	}
	var list struct {
		Groups []struct {
			ID            int64  `json:"id"`
			ProxyURLMasked string `json:"proxy_url_masked"`
		} `json:"groups"`
	}
	req := httptest.NewRequest(http.MethodGet, "/api/proxy-groups", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Groups) != 1 {
		t.Fatalf("应有一个组: %+v", list.Groups)
	}
	id := list.Groups[0].ID
	masked := list.Groups[0].ProxyURLMasked

	// 回传脱敏值 = 不修改：真实地址保持不变（更新后 masked 不变且仍是原地址的脱敏）。
	if code, _ := postJSON(t, r, "/api/proxy-groups/update", map[string]any{"id": id, "name": "组U", "proxy_url": masked, "note": "", "enabled": false}); code != http.StatusOK {
		t.Fatalf("masked 值更新应成功: %d", code)
	}
	req = httptest.NewRequest(http.MethodGet, "/api/proxy-groups", nil)
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var after struct {
		Groups []struct {
			ProxyURLMasked string `json:"proxy_url_masked"`
		} `json:"groups"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &after)
	if len(after.Groups) != 1 || after.Groups[0].ProxyURLMasked != masked {
		t.Fatalf("masked 提交不应改变真实地址: %+v vs %q", after.Groups, masked)
	}

	// 提交全新地址 → 生效。
	if code, _ := postJSON(t, r, "/api/proxy-groups/update", map[string]any{"id": id, "name": "组U", "proxy_url": "http://new:1", "note": "", "enabled": true}); code != http.StatusOK {
		t.Fatalf("新地址更新应成功: %d", code)
	}
	g, _ := repository.ProxyGroupByID(id)
	if g.ProxyURL != "http://new:1" {
		t.Fatalf("新地址未保存: %+v", g)
	}
}

func TestUpdateGroupRefreshesResolution(t *testing.T) {
	r := setupGroupTest(t)

	if code, _ := postJSON(t, r, "/api/proxy-groups/create", map[string]any{"name": "变更组", "proxy_url": "socks5://old:1", "enabled": true}); code != http.StatusOK {
		t.Fatal("创建失败")
	}
	groups := repository.ListProxyGroups()
	id := groups[0].ID

	// 数据层：改 URL 后账号解析立即反映新值。
	if code, _ := postJSON(t, r, "/api/proxy-groups/update", map[string]any{"id": id, "name": "变更组", "proxy_url": "socks5://new:1", "note": "", "enabled": true}); code != http.StatusOK {
		t.Fatal("更新失败")
	}
	if got := service.ResolveAccountProxy("a@example.com", id); got != "socks5://new:1" {
		t.Fatalf("更新后解析应为新地址: %q", got)
	}
}

func TestDistribute(t *testing.T) {
	r := setupGroupTest(t)

	g1 := &repository.ProxyGroup{Name: "组1", ProxyURL: "socks5://1:1", Enabled: true}
	g2 := &repository.ProxyGroup{Name: "组2", ProxyURL: "socks5://2:1", Enabled: true}
	gOff := &repository.ProxyGroup{Name: "停用组", ProxyURL: "socks5://3:1", Enabled: false}
	for _, g := range []*repository.ProxyGroup{g1, g2, gOff} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	for _, email := range []string{"a@x.com", "b@x.com", "c@x.com"} {
		if err := repository.UpsertAccount(&repository.Account{Email: email, Status: "active", Cookies: map[string]string{"sessionKey": "k"}}); err != nil {
			t.Fatal(err)
		}
	}

	// N=1：每组 1 个，剩 1 个未分。
	code, body := postJSON(t, r, "/api/proxy-groups/distribute", map[string]any{"max_per_group": 1})
	if code != http.StatusOK {
		t.Fatalf("均分应 200: %d %s", code, body)
	}
	var res struct {
		Groups []struct {
			ID       int64 `json:"id"`
			Existing int   `json:"existing"`
			Assigned int   `json:"assigned"`
		} `json:"groups"`
		Unassigned []string `json:"unassigned"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Groups) != 2 || res.Groups[0].Assigned != 1 || res.Groups[1].Assigned != 1 || len(res.Unassigned) != 1 {
		t.Fatalf("N=1 分配结果异常: %+v", res)
	}

	// 清空绑定再全量分配：N=2 全分完（含此前未分配的那个）。
	for _, email := range []string{"a@x.com", "b@x.com"} {
		if !repository.UpdateAccount(email, func(x *repository.Account) { x.ProxyGroupID = 0 }) {
			t.Fatal("解绑失败")
		}
	}
	code, body = postJSON(t, r, "/api/proxy-groups/distribute", map[string]any{"max_per_group": 2})
	if code != http.StatusOK {
		t.Fatalf("均分应 200: %d", code)
	}
	_ = json.Unmarshal(body, &res)
	if len(res.Unassigned) != 0 {
		t.Fatalf("N=2 应全部分配: %+v", res)
	}
	// 停用组不参与。
	g, _ := repository.ProxyGroupByID(gOff.ID)
	if len(repository.AccountsInGroup(gOff.ID)) != 0 {
		t.Fatalf("停用组不应参与均分: %+v", g)
	}

	// 全部组停用且所有账号未分组：全部留在未分配且不报错。
	for _, email := range []string{"a@x.com", "b@x.com", "c@x.com"} {
		if !repository.UpdateAccount(email, func(x *repository.Account) { x.ProxyGroupID = 0 }) {
			t.Fatal("解绑失败")
		}
	}
	for _, g := range []*repository.ProxyGroup{g1, g2, gOff} {
		g.Enabled = false
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	code, body = postJSON(t, r, "/api/proxy-groups/distribute", map[string]any{"max_per_group": 4})
	if code != http.StatusOK {
		t.Fatalf("无启用组应仍 200: %d %s", code, body)
	}
	_ = json.Unmarshal(body, &res)
	if len(res.Groups) != 0 || len(res.Unassigned) != 3 {
		t.Fatalf("无启用组应全部未分配: %+v", res)
	}
}

func TestUpdateAccountProxyBinding(t *testing.T) {
	r := setupGroupTest(t)

	g := &repository.ProxyGroup{Name: "绑定组", ProxyURL: "socks5://1:1", Enabled: true}
	if err := repository.UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}
	if err := repository.UpsertAccount(&repository.Account{Email: "t@x.com", Status: "active", Cookies: map[string]string{"sessionKey": "k"}}); err != nil {
		t.Fatal(err)
	}

	// 绑定到不存在的组：400。
	code, _ := postJSON(t, r, "/api/accounts/update", map[string]any{"email": "t@x.com", "proxy_group_id": 999})
	if code != http.StatusBadRequest {
		t.Fatalf("不存在的组应 400: %d", code)
	}
	// 正常绑定。
	code, _ = postJSON(t, r, "/api/accounts/update", map[string]any{"email": "t@x.com", "proxy_group_id": g.ID})
	if code != http.StatusOK {
		t.Fatalf("绑定应 200: %d", code)
	}
	if acct := repository.AccountByEmail("t@x.com"); acct.ProxyGroupID != g.ID {
		t.Fatalf("绑定未生效: %+v", acct)
	}
	// 解绑（0）。
	code, _ = postJSON(t, r, "/api/accounts/update", map[string]any{"email": "t@x.com", "proxy_group_id": 0})
	if code != http.StatusOK {
		t.Fatalf("解绑应 200: %d", code)
	}
	if acct := repository.AccountByEmail("t@x.com"); acct.ProxyGroupID != 0 {
		t.Fatalf("解绑未生效: %+v", acct)
	}
}

func TestBindImportedAccountsValidation(t *testing.T) {
	setupGroupTest(t)

	// 组不存在时应报错（导入前的校验路径）。
	if err := validateImportGroup(999); err == nil {
		t.Fatal("不存在的组应校验失败")
	}
	g := &repository.ProxyGroup{Name: "导入组", ProxyURL: "socks5://1:1", Enabled: true}
	if err := repository.UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}
	if err := validateImportGroup(g.ID); err != nil {
		t.Fatalf("存在的组应通过: %v", err)
	}
	if err := validateImportGroup(0); err != nil {
		t.Fatalf("0 表示不绑定应通过: %v", err)
	}

	// 批次绑定。
	if err := repository.UpsertAccount(&repository.Account{Email: "imp@x.com", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	bindImportedAccounts([]string{"imp@x.com", "ghost@x.com"}, g.ID)
	if acct := repository.AccountByEmail("imp@x.com"); acct.ProxyGroupID != g.ID {
		t.Fatalf("批次绑定未生效: %+v", acct)
	}
}
