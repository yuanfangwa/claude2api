package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"claude2api/internal/repository"

	"github.com/gin-gonic/gin"
)

// getJSON 发 GET 请求并返回状态码与响应体。
func getJSON(t *testing.T, r *gin.Engine, path string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestAccountEventsEndpointAndManualDeleteAudit(t *testing.T) {
	r := setupGroupTest(t)
	r.POST("/api/delete", AdminDeleteAccount)
	r.GET("/api/account-events", AdminListAccountEvents)

	if err := repository.UpsertAccount(&repository.Account{
		Email: "victim@example.com", Status: "active", Cookies: map[string]string{"sessionKey": "sk-test"},
	}); err != nil {
		t.Fatal(err)
	}

	// 手动删除写审计记录。
	code, body := postJSON(t, r, "/api/delete", map[string]any{"email": "victim@example.com"})
	if code != http.StatusOK {
		t.Fatalf("删除应 200: %d %s", code, body)
	}
	if repository.AccountByEmail("victim@example.com") != nil {
		t.Fatal("账号应已删除")
	}

	// 事件接口返回最新记录在前；审计不含任何凭证字段。
	code, body = getJSON(t, r, "/api/account-events?limit=10")
	if code != http.StatusOK {
		t.Fatalf("事件接口应 200: %d %s", code, body)
	}
	var res struct {
		Events []repository.AccountEvent `json:"events"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatal(err)
	}
	if len(res.Events) != 1 {
		t.Fatalf("应有 1 条事件: %+v", res.Events)
	}
	e := res.Events[0]
	if e.Email != "victim@example.com" || e.Action != "removed" || e.Source != "manual" || e.Reason != "手动删除" {
		t.Fatalf("手动删除审计记录异常: %+v", e)
	}
	if e.CreatedAt == "" {
		t.Fatal("事件应有发生时间")
	}
	raw := string(body)
	if strings.Contains(raw, "sessionKey") || strings.Contains(raw, "sk-test") {
		t.Fatalf("审计响应不得包含凭证字段: %s", raw)
	}
}

// 组内账号被手动删除时，移除事件必须带组名快照——查询必须在删除之前
// （变异：把查询挪到删除之后，此断言变红）。
func TestManualDeleteCarriesGroupName(t *testing.T) {
	r := setupGroupTest(t)
	r.POST("/api/delete", AdminDeleteAccount)
	g := &repository.ProxyGroup{Name: "Tw-6", ProxyURL: "socks5://10.0.0.9:1086", Enabled: true}
	if err := repository.UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}
	if err := repository.UpsertAccount(&repository.Account{
		Email: "grouped@x.com", Status: "active", Cookies: map[string]string{"sessionKey": "sk"}, ProxyGroupID: g.ID,
	}); err != nil {
		t.Fatal(err)
	}

	code, body := postJSON(t, r, "/api/delete", map[string]any{"email": "grouped@x.com"})
	if code != http.StatusOK {
		t.Fatalf("删除应 200: %d %s", code, body)
	}
	events := repository.ListAccountEvents(10)
	if len(events) == 0 || events[0].Email != "grouped@x.com" || events[0].GroupName != "Tw-6" {
		t.Fatalf("手动删除事件应带组名 Tw-6: %+v", events)
	}
}

// 一键删除失效账号：每个被删账号的事件带删除时刻的组名快照。
func TestDeleteExpiredCarriesGroupName(t *testing.T) {
	r := setupGroupTest(t)
	r.POST("/api/delete-expired", AdminDeleteExpired)
	g := &repository.ProxyGroup{Name: "Tw-7", ProxyURL: "socks5://10.0.0.9:1087", Enabled: true}
	if err := repository.UpsertProxyGroup(g); err != nil {
		t.Fatal(err)
	}
	if err := repository.UpsertAccount(&repository.Account{
		Email: "dead@x.com", Status: "expired", Cookies: map[string]string{"sessionKey": "sk"}, ProxyGroupID: g.ID,
	}); err != nil {
		t.Fatal(err)
	}

	code, body := postJSON(t, r, "/api/delete-expired", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("一键删除应 200: %d %s", code, body)
	}
	events := repository.ListAccountEvents(10)
	if len(events) == 0 || events[0].Email != "dead@x.com" || events[0].GroupName != "Tw-7" {
		t.Fatalf("一键删除事件应带组名 Tw-7: %+v", events)
	}
}
