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

// TestAdminListLogsAccountFilter：account 搜索参数端到端——子串命中、total 为过滤后值、
// 不带参时不过滤（现状兼容）。
func TestAdminListLogsAccountFilter(t *testing.T) {
	r := setupGroupTest(t)
	r.GET("/api/logs", AdminListLogs)
	insertLogRow(t, "gone@x.com") // 已移除账号：只有日志在
	insertLogRow(t, "here@x.com")
	insertLogRow(t, "here@x.com")

	code, body := getJSON(t, r, "/api/logs?limit=10&offset=0&account=gone%40x.com")
	if code != http.StatusOK {
		t.Fatalf("搜索请求应 200: %d %s", code, body)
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

	// 部分输入子串命中两个账号，total 同步。
	code, body = getJSON(t, r, "/api/logs?limit=10&offset=0&account=%40x.com")
	if code != http.StatusOK {
		t.Fatalf("子串搜索应 200: %d %s", code, body)
	}
	if err := json.Unmarshal(body, &filtered); err != nil {
		t.Fatalf("响应解析失败: %v", err)
	}
	if len(filtered.Logs) != 3 || filtered.Total != 3 {
		t.Fatalf("@x.com 应子串命中 3 条 total=3，得到 %d 条 total=%d", len(filtered.Logs), filtered.Total)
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
}

// TestAdminListLogsAPIKeyFilter：api_key 搜索参数端到端——按密钥名快照子串命中、
// total 为过滤后值、与 account 同时给出时取交集、不带参时不过滤（现状兼容）；
// 列表项带 api_key_id / api_key_name 两个字段供日志页展示。
func TestAdminListLogsAPIKeyFilter(t *testing.T) {
	r := setupGroupTest(t)
	r.GET("/api/logs", AdminListLogs)
	repository.InsertAPILog(repository.APILog{Account: "a@x.com", Model: "m", Endpoint: "/v1/chat/completions", APIKeyID: 5, APIKeyName: "FiveApi"})
	repository.InsertAPILog(repository.APILog{Account: "b@x.com", Model: "m", Endpoint: "/v1/chat/completions", APIKeyID: 5, APIKeyName: "FiveApi"})
	repository.InsertAPILog(repository.APILog{Account: "a@x.com", Model: "m", Endpoint: "/v1/chat/completions", APIKeyID: 7, APIKeyName: "n8n"})

	type logsResponse struct {
		Logs []struct {
			Account    string `json:"account"`
			APIKeyID   int64  `json:"api_key_id"`
			APIKeyName string `json:"api_key_name"`
		} `json:"logs"`
		Total int `json:"total"`
	}
	get := func(query string) logsResponse {
		t.Helper()
		code, body := getJSON(t, r, "/api/logs?limit=10&offset=0"+query)
		if code != http.StatusOK {
			t.Fatalf("请求应 200: %d %s", code, body)
		}
		var out logsResponse
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("响应解析失败: %v", err)
		}
		return out
	}

	filtered := get("&api_key=Five")
	if len(filtered.Logs) != 2 || filtered.Total != 2 {
		t.Fatalf("Five 应命中 2 条 total=2，得到 %d 条 total=%d", len(filtered.Logs), filtered.Total)
	}
	for _, l := range filtered.Logs {
		if l.APIKeyID != 5 || l.APIKeyName != "FiveApi" {
			t.Fatalf("列表项应带密钥身份: %+v", l)
		}
	}

	// 账号 + 密钥 = 交集。
	both := get("&account=a%40x.com&api_key=Five")
	if len(both.Logs) != 1 || both.Total != 1 || both.Logs[0].Account != "a@x.com" {
		t.Fatalf("a@x.com ∧ Five 应只剩 1 条，得到 %+v total=%d", both.Logs, both.Total)
	}

	if n := get("&api_key=missing").Total; n != 0 {
		t.Fatalf("不存在的密钥应 0 条，得到 %d", n)
	}
	if all := get(""); len(all.Logs) != 3 || all.Total != 3 {
		t.Fatalf("不带 api_key 应不过滤（3 条），得到 %d 条 total=%d", len(all.Logs), all.Total)
	}
}
