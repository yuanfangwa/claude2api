package repository

import (
	"testing"
)

// TestAPIKeyLogName 钉住日志里密钥显示名的快照规则：有备注用备注；没有备注
// 退回 "****"+末 4 位——足以和密钥管理页对照，又不会把可用凭据写进日志表。
func TestAPIKeyLogName(t *testing.T) {
	cases := []struct {
		name string
		key  *APIKey
		want string
	}{
		{"有备注", &APIKey{ID: 5, Name: "FiveApi", Key: "sk-abcdefghijklmnop"}, "FiveApi"},
		{"备注首尾空白裁剪", &APIKey{ID: 6, Name: "  n8n  ", Key: "sk-abcdefghijklmnop"}, "n8n"},
		{"无备注取末 4 位", &APIKey{ID: 3, Name: "", Key: "sk-abcdefghijklmnop"}, "****mnop"},
		{"备注全空白视为无备注", &APIKey{ID: 7, Name: "   ", Key: "sk-abcdefghijklmnop"}, "****mnop"},
		{"自定义短密钥不足以留尾", &APIKey{ID: 8, Key: "abc"}, "****"},
		{"nil 安全", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.key.LogName(); got != tc.want {
				t.Fatalf("显示名应为 %q，得到 %q", tc.want, got)
			}
		})
	}
}

// TestListAPILogsFilterByAPIKey：密钥搜索参数——按名字快照子串命中、total 为过滤后值、
// 与账号过滤同时给出时取交集、空串不过滤（现状兼容）。
func TestListAPILogsFilterByAPIKey(t *testing.T) {
	setupTestDB(t)
	ins := func(account string, keyID int64, keyName string) {
		InsertAPILog(APILog{Account: account, Model: "m", Endpoint: "/v1/chat/completions", APIKeyID: keyID, APIKeyName: keyName})
	}
	ins("a@x.com", 5, "FiveApi")
	ins("b@x.com", 5, "FiveApi")
	ins("a@x.com", 7, "n8n")
	ins("c@x.com", 0, APILogAdminName) // 管理员密码直接调用
	ins("d@x.com", 0, "")              // 功能上线前的历史行

	got := ListAPILogs(50, 0, APILogFilter{APIKey: "Five"})
	if len(got) != 2 {
		t.Fatalf("Five 应命中 FiveApi 的 2 条，得到 %d", len(got))
	}
	for _, l := range got {
		if l.APIKeyID != 5 || l.APIKeyName != "FiveApi" {
			t.Fatalf("过滤失效或密钥快照未随日志落库: %+v", l)
		}
	}
	if n := CountAPILogs(APILogFilter{APIKey: "Five"}); n != 2 {
		t.Fatalf("过滤后 total 应为 2，得到 %d", n)
	}

	// 账号 + 密钥同时过滤 = 交集。
	if got := ListAPILogs(50, 0, APILogFilter{Account: "a@x.com", APIKey: "Five"}); len(got) != 1 {
		t.Fatalf("a@x.com ∧ Five 应只剩 1 条，得到 %d", len(got))
	}

	// 管理员调用可按标记搜到；历史行名字为空，不命中任何名字搜索。
	if n := CountAPILogs(APILogFilter{APIKey: APILogAdminName}); n != 1 {
		t.Fatalf("管理员调用应恰 1 条，得到 %d", n)
	}
	if n := CountAPILogs(APILogFilter{APIKey: "missing"}); n != 0 {
		t.Fatalf("不存在的密钥应返回 0，得到 %d", n)
	}

	// 空过滤：行为与改造前一致（全部返回）。
	if n := CountAPILogs(APILogFilter{}); n != 5 {
		t.Fatalf("空过滤应不过滤（5），得到 %d", n)
	}
	if all := ListAPILogs(50, 0, APILogFilter{}); len(all) != 5 {
		t.Fatalf("空过滤列表应返回 5 条，得到 %d", len(all))
	}
}

// TestListAPILogsKeepsHistoricalRowsReadable：改造前写入的行没有密钥信息，
// 读取时两列必须是零值而不是报错——AutoMigrate 加列后旧行默认值可读。
func TestListAPILogsKeepsHistoricalRowsReadable(t *testing.T) {
	setupTestDB(t)
	if err := db.Exec("INSERT INTO api_logs (created_at, endpoint, model, input_tokens, output_tokens, duration_ms, first_token_ms, tps, success, stream, status_code, thinking_tokens) VALUES (?, ?, ?, 0, 0, 0, 0, 0, 1, 0, 200, 0)", nowUTC(), "/v1/chat/completions", "m").Error; err != nil {
		t.Fatalf("模拟历史行失败: %v", err)
	}
	// 该 INSERT 刻意不写新列：模拟功能上线前既有的行。
	var l APILog
	if err := db.Order("id DESC").First(&l).Error; err != nil {
		t.Fatal(err)
	}
	if l.APIKeyID != 0 || l.APIKeyName != "" {
		t.Fatalf("历史行应无密钥信息（零值），得到 id=%d name=%q", l.APIKeyID, l.APIKeyName)
	}
}
