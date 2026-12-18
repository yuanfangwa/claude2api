package handler

import (
	"encoding/json"
	"net/http"
	"testing"

	"claude2api/internal/repository"
)

// insertLogRow 直接落一条调用日志；account 模拟"已移除账号"时账号池无此人。
func insertLogRow(t *testing.T, account string) {
	t.Helper()
	repository.InsertAPILog(repository.APILog{Account: account, Model: "claude-sonnet-5-5", Endpoint: "/v1/chat/completions"})
}

// TestAdminListLogsAccountFilter 钉住三件事：account 参数精确过滤且 total 同步、
// /logs/accounts 不被 /logs/:id 吞掉（gin 静态段优先）、distinct 列表含已移除账号。
func TestAdminListLogsAccountFilter(t *testing.T) {
	r := setupGroupTest(t)
	r.GET("/api/logs", AdminListLogs)
	r.GET("/api/logs/accounts", AdminListLogAccounts)
	insertLogRow(t, "gone@x.com") // 已移除账号：只有日志在
	insertLogRow(t, "here@x.com")
	insertLogRow(t, "here@x.com")

	code, body := getJSON(t, r, "/api/logs?limit=10&offset=0&account=gone%40x.com")
	if code != http.StatusOK {
		t.Fatalf("过滤请求应 200: %d %s", code, body)
	}
	var filtered struct {
		Logs  []repository.APILog `json:"logs"`
		Total int                 `json:"total"`
	}
	if err := json.Unmarshal(body, &filtered); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	if len(filtered.Logs) != 1 || filtered.Logs[0].Account != "gone@x.com" {
		t.Fatalf("应只含 gone@x.com 一条: %+v", filtered.Logs)
	}
	if filtered.Total != 1 {
		t.Fatalf("total 应为过滤后的 1，得到 %d", filtered.Total)
	}

	code, body = getJSON(t, r, "/api/logs?limit=10&offset=0")
	if code != http.StatusOK {
		t.Fatalf("不带参请求应 200: %d %s", code, body)
	}
	var all struct {
		Logs  []repository.APILog `json:"logs"`
		Total int                 `json:"total"`
	}
	if err := json.Unmarshal(body, &all); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	if len(all.Logs) != 3 || all.Total != 3 {
		t.Fatalf("不带 account 应不过滤（3 条），得到 %d 条 total=%d", len(all.Logs), all.Total)
	}

	code, body = getJSON(t, r, "/api/logs/accounts")
	if code != http.StatusOK {
		t.Fatalf("账号列表应 200（/logs/accounts 不得被 /logs/:id 吞掉）: %d %s", code, body)
	}
	var accounts struct {
		Accounts []repository.APILogAccountCount `json:"accounts"`
	}
	if err := json.Unmarshal(body, &accounts); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	if len(accounts.Accounts) != 2 {
		t.Fatalf("distinct 账号应为 2，得到 %+v", accounts.Accounts)
	}
	if accounts.Accounts[0].Account != "here@x.com" || accounts.Accounts[0].Count != 2 {
		t.Fatalf("按条数降序首位应为 here@x.com(2)，得到 %+v", accounts.Accounts[0])
	}
}
