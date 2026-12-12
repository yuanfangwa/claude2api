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
