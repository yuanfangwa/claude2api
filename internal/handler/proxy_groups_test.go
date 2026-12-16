package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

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
	r.POST("/api/proxy-groups/batch-delete", AdminBatchDeleteProxyGroups)
	r.POST("/api/proxy-groups/distribute", AdminDistributeProxyGroups)
	r.POST("/api/proxy-groups/distribute/preview", AdminDistributePreview)
	r.POST("/api/proxy-groups/check-region", AdminCheckProxyGroupRegions)
	r.POST("/api/proxy-groups/check-one", AdminCheckSingleProxyGroupRegion)
	r.POST("/api/accounts/update", AdminUpdateAccountProxy)
	r.POST("/api/accounts/batch-group", AdminBatchAssignGroup)
	r.POST("/api/accounts/refresh", AdminRefreshAccount)
	r.GET("/api/accounts", AdminAccounts)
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
			ID             int64  `json:"id"`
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

	// 预览（N=1）：每组 1 个、剩 1 个回全局代理；预览不写库。
	code, body := postJSON(t, r, "/api/proxy-groups/distribute/preview", map[string]any{"max_per_group": 1})
	if code != http.StatusOK {
		t.Fatalf("预览应 200: %d %s", code, body)
	}
	var plan service.DistributePlan
	if err := json.Unmarshal(body, &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Mode != "fill" || len(plan.Groups) != 2 || len(plan.Leftover) != 1 {
		t.Fatalf("N=1 预览预案异常: %+v", plan)
	}
	for _, g := range plan.Groups {
		if g.After != 1 || len(g.Incoming) != 1 {
			t.Fatalf("每组应各得 1 个: %+v", g)
		}
	}
	if len(repository.AccountsInGroup(g1.ID)) != 0 {
		t.Fatal("预览不应写库")
	}

	// 执行（N=1）：库状态与预案一致。
	code, body = postJSON(t, r, "/api/proxy-groups/distribute", map[string]any{"max_per_group": 1})
	if code != http.StatusOK {
		t.Fatalf("均分应 200: %d %s", code, body)
	}
	plan = service.DistributePlan{}
	if err := json.Unmarshal(body, &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Groups) != 2 || len(plan.Leftover) != 1 {
		t.Fatalf("N=1 执行结果异常: %+v", plan)
	}
	if len(repository.AccountsInGroup(g1.ID)) != 1 || len(repository.AccountsInGroup(g2.ID)) != 1 {
		t.Fatalf("执行后每组应有 1 个账号: %d/%d", len(repository.AccountsInGroup(g1.ID)), len(repository.AccountsInGroup(g2.ID)))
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
	plan = service.DistributePlan{}
	_ = json.Unmarshal(body, &plan)
	if len(plan.Leftover) != 0 {
		t.Fatalf("N=2 应全部分配: %+v", plan)
	}
	// 停用组不参与。
	if _, ok := repository.ProxyGroupByID(gOff.ID); !ok || len(repository.AccountsInGroup(gOff.ID)) != 0 {
		t.Fatal("停用组不应参与均分")
	}

	// 全部组停用且所有账号未分组：全部留在全局代理且不报错。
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
	plan = service.DistributePlan{}
	_ = json.Unmarshal(body, &plan)
	if len(plan.Groups) != 0 || len(plan.Leftover) != 3 {
		t.Fatalf("无启用组应全部留在全局代理: %+v", plan)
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

func TestBlockedGroupExcludedFromDistributeAndBinding(t *testing.T) {
	r := setupGroupTest(t)

	ok := &repository.ProxyGroup{Name: "正常组", ProxyURL: "socks5://10.0.0.1:1080", Enabled: true}
	blocked := &repository.ProxyGroup{
		Name: "受限组", ProxyURL: "socks5://10.0.0.2:1080", Enabled: true,
		BlockedReason: service.RegionRestriction("HK", nil),
	}
	for _, g := range []*repository.ProxyGroup{ok, blocked} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	for _, email := range []string{"a@x.com", "b@x.com", "c@x.com"} {
		if err := repository.UpsertAccount(&repository.Account{Email: email, Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}

	// 均分只落到未受限的组。
	code, body := postJSON(t, r, "/api/proxy-groups/distribute", map[string]any{"max_per_group": 5})
	if code != http.StatusOK {
		t.Fatalf("均分应 200: %d %s", code, body)
	}
	var plan service.DistributePlan
	if err := json.Unmarshal(body, &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Groups) != 1 || plan.Groups[0].Name != "正常组" || plan.Groups[0].After != 3 || len(plan.Leftover) != 0 {
		t.Fatalf("受限组不应参与均分: %+v", plan)
	}
	for _, email := range []string{"a@x.com", "b@x.com", "c@x.com"} {
		if acct := repository.AccountByEmail(email); acct.ProxyGroupID != ok.ID {
			t.Fatalf("账号 %s 应分到正常组: %d", email, acct.ProxyGroupID)
		}
	}

	// 不允许把账号改到受限组；导入默认分组同理。
	if code, _ := postJSON(t, r, "/api/accounts/update", map[string]any{"email": "a@x.com", "proxy_group_id": blocked.ID}); code != http.StatusBadRequest {
		t.Fatalf("改组到受限组应 400: %d", code)
	}
	if err := validateImportGroup(blocked.ID); err == nil {
		t.Fatal("受限组不应可作为导入默认分组")
	}
	if acct := repository.AccountByEmail("a@x.com"); acct.ProxyGroupID != ok.ID {
		t.Fatalf("被拒绝的改组不应落库: %+v", acct)
	}
}

func TestGroupListViewExposesRegion(t *testing.T) {
	r := setupGroupTest(t)

	taiwan := &repository.ProxyGroup{Name: "台湾组", ProxyURL: "socks5://10.0.0.6:1080", Enabled: true}
	blocked := &repository.ProxyGroup{
		Name: "受限组", ProxyURL: "socks5://user:secret-pw@10.0.0.2:1080", Enabled: true,
		Region: "HK", BlockedReason: service.RegionRestriction("HK", nil),
	}
	for _, g := range []*repository.ProxyGroup{taiwan, blocked} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	repository.UpdateProxyGroup(taiwan.ID, func(x *repository.ProxyGroup) { x.Region = "TW" })

	req := httptest.NewRequest(http.MethodGet, "/api/proxy-groups", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if bytes.Contains(rec.Body.Bytes(), []byte("secret-pw")) {
		t.Fatalf("列表泄漏了代理凭证: %s", rec.Body.Bytes())
	}
	var list struct {
		Groups []struct {
			Name        string `json:"name"`
			Region      string `json:"region"`
			RegionLabel string `json:"region_label"`
			Blocked     bool   `json:"blocked"`
			BlockedWhy  string `json:"blocked_reason"`
			Managed     bool   `json:"mihomo"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Groups) != 2 {
		t.Fatalf("应有两个组: %s", rec.Body.Bytes())
	}
	if g := list.Groups[0]; g.Region != "TW" || g.RegionLabel != "台湾" || g.Blocked || g.BlockedWhy != "" || g.Managed {
		t.Fatalf("台湾组视图异常: %+v", g)
	}
	if g := list.Groups[1]; g.Region != "HK" || g.RegionLabel != "香港" || !g.Blocked || g.BlockedWhy == "" {
		t.Fatalf("受限组视图异常: %+v", g)
	}
}

func TestManagedGroupEditKeepsIdentityAndBlock(t *testing.T) {
	r := setupGroupTest(t)

	g := &repository.ProxyGroup{
		Name: "托管组", ProxyURL: "socks5://127.0.0.1:40001", Enabled: true,
		Note: service.MihomoNotePrefix + "日本 01", BlockedReason: service.RegionRestriction("HK", nil),
	}
	if err := repository.UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}

	// 编辑提交改名并清空备注：托管身份与受限状态都必须保留（否则组脱离托管或静默解除受限）。
	code, body := postJSON(t, r, "/api/proxy-groups/update", map[string]any{
		"id": g.ID, "name": "托管组改名", "proxy_url": "", "note": "", "enabled": true,
	})
	if code != http.StatusOK {
		t.Fatalf("编辑应 200: %d %s", code, body)
	}
	got, _ := repository.ProxyGroupByID(g.ID)
	if got.Name != "托管组改名" {
		t.Fatalf("名称未更新: %+v", got)
	}
	if got.Note != service.MihomoNotePrefix+"日本 01" {
		t.Fatalf("托管组身份标识被编辑改写: %+v", got)
	}
	if got.BlockedReason == "" || got.ProxyURL != "socks5://127.0.0.1:40001" {
		t.Fatalf("编辑不应清除受限状态或地址: %+v", got)
	}
}

func TestCheckRegionEndpoint(t *testing.T) {
	r := setupGroupTest(t)

	// 无分组：空结果。
	code, body := postJSON(t, r, "/api/proxy-groups/check-region", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("检测应 200: %d %s", code, body)
	}
	var res service.RegionCheckResult
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if res.Detected != 0 || len(res.Groups) != 0 {
		t.Fatalf("无分组应返回空结果: %+v", res)
	}

	// 出口不可达（本机已拒绝的端口）：计为失败，已有地区不变；节点已移除的组直接跳过。
	unreachable := &repository.ProxyGroup{Name: "不可达组", ProxyURL: "socks5://127.0.0.1:1", Enabled: true, Region: "SG"}
	vanished := &repository.ProxyGroup{
		Name: "已移除组", ProxyURL: "socks5://127.0.0.1:2", Enabled: true,
		BlockedReason: "节点已从订阅移除",
	}
	for _, g := range []*repository.ProxyGroup{unreachable, vanished} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	_, body = postJSON(t, r, "/api/proxy-groups/check-region", map[string]any{})
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if res.Detected != 0 || res.Failed != 1 || res.Skipped != 1 {
		t.Fatalf("检测统计异常: %+v", res)
	}
	if got, _ := repository.ProxyGroupByID(unreachable.ID); got.Region != "SG" || got.BlockedReason != "" {
		t.Fatalf("探测失败不应改写已有地区与状态: %+v", got)
	}
}

func TestCheckSingleGroupRegionEndpoint(t *testing.T) {
	r := setupGroupTest(t)

	// 本机已拒绝的端口：探测必然失败。成功路径的探测逻辑由服务层测试覆盖
	// （桩 + 真实本地代理），这里只验证接口契约。
	dead := &repository.ProxyGroup{Name: "不通组", ProxyURL: "socks5://127.0.0.1:1", Enabled: true, Region: "SG"}
	other := &repository.ProxyGroup{Name: "无关组", ProxyURL: "socks5://127.0.0.1:2", Enabled: true}
	for _, g := range []*repository.ProxyGroup{dead, other} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	repository.UpdateProxyGroup(dead.ID, func(x *repository.ProxyGroup) {
		x.ProbeOK, x.ProbeLatencyMs, x.ProbeAt = true, 700, "2026-12-12T00:00:00Z"
	})

	// 不通：检测本身执行了所以 200；返回里 ok=false 并带原因，不回显代理地址。
	code, body := postJSON(t, r, "/api/proxy-groups/check-one", map[string]any{"id": dead.ID})
	if code != http.StatusOK {
		t.Fatalf("单组检测应 200: %d %s", code, body)
	}
	var info service.RegionInfo
	if err := json.Unmarshal(body, &info); err != nil {
		t.Fatal(err)
	}
	if info.ID != dead.ID || info.OK || info.Error == "" || info.LatencyMs != 0 || info.ProbeAt != "" {
		t.Fatalf("不通应报告原因: %+v", info)
	}
	if bytes.Contains(body, []byte("127.0.0.1")) {
		t.Fatalf("响应不应回显代理地址: %s", body)
	}
	// 失败后连通性回到未知，已有的地区结论保留。
	got, _ := repository.ProxyGroupByID(dead.ID)
	if got.ProbeOK || got.ProbeLatencyMs != 0 || got.ProbeAt != "" || got.Region != "SG" {
		t.Fatalf("失败后连通性应回到未知、地区保留: %+v", got)
	}
	// 其他组不受单组检测影响。
	if untouched, _ := repository.ProxyGroupByID(other.ID); untouched.ProbeOK || untouched.Region != "" {
		t.Fatalf("单组检测不应改动其他分组: %+v", untouched)
	}

	// 分组不存在：404。
	if code, _ := postJSON(t, r, "/api/proxy-groups/check-one", map[string]any{"id": 99999}); code != http.StatusNotFound {
		t.Fatalf("分组不存在应 404: %d", code)
	}
	// 非法 ID：400。
	for _, bad := range []any{"abc", 0, -1, nil} {
		if code, _ := postJSON(t, r, "/api/proxy-groups/check-one", map[string]any{"id": bad}); code != http.StatusBadRequest {
			t.Fatalf("非法 ID %v 应 400: %d", bad, code)
		}
	}
}

func TestGroupListViewExposesProbe(t *testing.T) {
	r := setupGroupTest(t)

	g := &repository.ProxyGroup{Name: "甲", ProxyURL: "socks5://10.0.0.6:1080", Enabled: true}
	if err := repository.UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}
	repository.UpdateProxyGroup(g.ID, func(x *repository.ProxyGroup) {
		x.ProbeOK, x.ProbeLatencyMs, x.ProbeAt = true, 850, "2026-12-12T00:00:00Z"
	})

	req := httptest.NewRequest(http.MethodGet, "/api/proxy-groups", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var list struct {
		Groups []struct {
			ProbeOK   bool   `json:"probe_ok"`
			LatencyMs int64  `json:"probe_latency_ms"`
			ProbeAt   string `json:"probe_at"`
			ProxyURL  string `json:"proxy_url"`
			HasRawURL bool   `json:"has_raw_url"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Groups) != 1 {
		t.Fatalf("应有一个组: %s", rec.Body.Bytes())
	}
	v := list.Groups[0]
	if !v.ProbeOK || v.LatencyMs != 850 || v.ProbeAt != "2026-12-12T00:00:00Z" {
		t.Fatalf("列表应带出连通性: %+v", v)
	}
	// 连通性字段只读：原始代理地址不随列表输出。
	if v.ProxyURL != "" || v.HasRawURL {
		t.Fatalf("列表不应输出原始代理地址: %+v", v)
	}
}

// TestCheckSingleGroupRegionBusyWhileFullCheckRunning 覆盖互斥：全量检测占着锁时，
// 单组检测应得到 409，而不是排队或与全量检测并发写同一分组。
func TestCheckSingleGroupRegionBusyWhileFullCheckRunning(t *testing.T) {
	r := setupGroupTest(t)

	// 代理一被调用就发信号（此刻全量检测已持有锁），随后短暂挂住再放行——
	// 保证探测有可观察的占锁窗口，且 server.Close() 不会因连接未结束而死锁。
	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	freeProxy := func() { releaseOnce.Do(func() { close(release) }) }
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		select {
		case reached <- struct{}{}:
		default:
		}
		<-release
	}))
	defer proxy.Close()
	// 测试中途失败也要放行代理，否则 server.Close() 会等连接等到死锁。
	defer freeProxy()
	g := &repository.ProxyGroup{Name: "卡住组", ProxyURL: proxy.URL, Enabled: true}
	if err := repository.UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}

	// 全量检测在后台跑；它内部会重试，整轮要等一会儿，用带超时的等待兜底。
	fullDone := make(chan int, 1)
	go func() {
		code, _ := postJSONNoFatal(t, r, "/api/proxy-groups/check-region", map[string]any{})
		fullDone <- code
	}()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("全量检测未在预期时间内进入探测")
	}

	// 此刻锁被全量检测持有：单组检测应立即让位。
	code, _ := postJSON(t, r, "/api/proxy-groups/check-one", map[string]any{"id": g.ID})
	if code != http.StatusConflict {
		t.Fatalf("全量检测进行中，单组检测应得到 409: %d", code)
	}
	freeProxy()
	select {
	case fullCode := <-fullDone:
		if fullCode != http.StatusOK {
			t.Fatalf("全量检测应 200: %d", fullCode)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("全量检测未结束")
	}
}

// postJSONNoFatal 与 postJSON 相同，但不在失败时调用 t.Fatal——
// 供非测试 goroutine 使用（在那里 t.Fatal 是非法的）。
func postJSONNoFatal(t *testing.T, r *gin.Engine, path string, body any) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, nil
	}
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestGroupListViewExposesSubscription(t *testing.T) {
	r := setupSubscriptionTest(t)

	view, err := service.CreateSubscription("", "https://alive.example.com/x")
	if err != nil {
		t.Fatal(err)
	}
	alive := &repository.ProxyGroup{Name: "在册组", ProxyURL: "socks5://127.0.0.1:40101", Enabled: true, Note: service.MihomoNotePrefix + "香港 01", SubscriptionID: view.ID}
	orphan := &repository.ProxyGroup{Name: "孤儿组", ProxyURL: "socks5://127.0.0.1:40102", Enabled: true, Note: service.MihomoNotePrefix + "香港 02", SubscriptionID: 999}
	legacy := &repository.ProxyGroup{Name: "旧迁移组", ProxyURL: "socks5://127.0.0.1:40103", Enabled: true, Note: service.MihomoNotePrefix + "香港 03"}
	manual := &repository.ProxyGroup{Name: "手动组", ProxyURL: "socks5://manual:1", Enabled: true, Note: "手动"}
	for _, g := range []*repository.ProxyGroup{alive, orphan, legacy, manual} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/proxy-groups", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var list struct {
		Groups []struct {
			Name           string `json:"name"`
			SubscriptionID int64  `json:"subscription_id"`
			SubLive        bool   `json:"subscription_exists"`
		} `json:"groups"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	byName := map[string]struct {
		subID int64
		live  bool
	}{}
	for _, g := range list.Groups {
		byName[g.Name] = struct {
			subID int64
			live  bool
		}{g.SubscriptionID, g.SubLive}
	}
	if len(byName) != 4 {
		t.Fatalf("应有四个组: %s", rec.Body.Bytes())
	}
	if v := byName["在册组"]; v.subID != view.ID || !v.live {
		t.Fatalf("在册组应带订阅归属且存活: %+v (订阅 ID %d)", v, view.ID)
	}
	if v := byName["孤儿组"]; v.subID != 999 || v.live {
		t.Fatalf("订阅已删的托管组应暴露为孤儿: %+v", v)
	}
	if v := byName["旧迁移组"]; v.subID != 0 || !v.live {
		t.Fatalf("无归属的托管组不应被判为孤儿: %+v", v)
	}
	if v := byName["手动组"]; v.subID != 0 || !v.live {
		t.Fatalf("手动组不受订阅归属影响: %+v", v)
	}
}

func TestBatchDeleteProxyGroups(t *testing.T) {
	r := setupGroupTest(t)

	g1 := &repository.ProxyGroup{Name: "批量组1", ProxyURL: "socks5://1:1", Enabled: true}
	g2 := &repository.ProxyGroup{Name: "批量组2", ProxyURL: "socks5://2:1", Enabled: true}
	keep := &repository.ProxyGroup{Name: "保留组", ProxyURL: "socks5://3:1", Enabled: true}
	for _, g := range []*repository.ProxyGroup{g1, g2, keep} {
		if err := repository.UpsertProxyGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	for _, email := range []string{"a@x.com", "b@x.com"} {
		if err := repository.UpsertAccount(&repository.Account{Email: email, Status: "active", Cookies: map[string]string{"sessionKey": "k"}}); err != nil {
			t.Fatal(err)
		}
		if !repository.UpdateAccount(email, func(x *repository.Account) { x.ProxyGroupID = g1.ID }) {
			t.Fatal("绑定失败")
		}
	}
	if err := repository.UpsertAccount(&repository.Account{Email: "c@x.com", Status: "active", Cookies: map[string]string{"sessionKey": "k"}}); err != nil {
		t.Fatal(err)
	}
	if !repository.UpdateAccount("c@x.com", func(x *repository.Account) { x.ProxyGroupID = g2.ID }) {
		t.Fatal("绑定失败")
	}

	// 缺失的 ID（99999）静默跳过：deleted 只数存在的组，保留组与其账号不受影响。
	code, body := postJSON(t, r, "/api/proxy-groups/batch-delete", map[string]any{"ids": []int64{g1.ID, g2.ID, 99999}})
	if code != http.StatusOK {
		t.Fatalf("批量删除应 200: %d %s", code, body)
	}
	var res struct {
		OK            bool `json:"ok"`
		Deleted       int  `json:"deleted"`
		AccountsReset int  `json:"accounts_reset"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if !res.OK || res.Deleted != 2 || res.AccountsReset != 3 {
		t.Fatalf("批量删除统计异常: %+v %s", res, body)
	}
	if _, ok := repository.ProxyGroupByID(g1.ID); ok {
		t.Fatal("g1 应已删除")
	}
	if _, ok := repository.ProxyGroupByID(g2.ID); ok {
		t.Fatal("g2 应已删除")
	}
	if _, ok := repository.ProxyGroupByID(keep.ID); !ok {
		t.Fatal("保留组不应受影响")
	}
	for _, email := range []string{"a@x.com", "b@x.com", "c@x.com"} {
		if acct := repository.AccountByEmail(email); acct.ProxyGroupID != 0 {
			t.Fatalf("账号 %s 应解绑回全局: %d", email, acct.ProxyGroupID)
		}
	}

	// 空列表与超限拒绝。
	if code, body = postJSON(t, r, "/api/proxy-groups/batch-delete", map[string]any{"ids": []int64{}}); code != http.StatusBadRequest || !strings.Contains(string(body), "请先选择") {
		t.Fatalf("空列表应 400: %d %s", code, body)
	}
	ids := make([]int64, 101)
	for i := range ids {
		ids[i] = int64(i + 1)
	}
	if code, body = postJSON(t, r, "/api/proxy-groups/batch-delete", map[string]any{"ids": ids}); code != http.StatusBadRequest || !strings.Contains(string(body), "一次最多删除") {
		t.Fatalf("超限应 400: %d %s", code, body)
	}
}
