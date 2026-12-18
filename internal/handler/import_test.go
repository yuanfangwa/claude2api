package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"claude2api/internal/repository"
)

// parseSSEEvents 把 SSE 响应体按事件切开，抽出每条 data: 行的 JSON。
func parseSSEEvents(t *testing.T, body string) []map[string]any {
	t.Helper()
	events := []map[string]any{}
	for _, raw := range strings.Split(body, "\n\n") {
		for _, line := range strings.Split(raw, "\n") {
			if !strings.HasPrefix(line, "data:") {
				continue
			}
			var data map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data:")), &data); err != nil {
				t.Fatalf("SSE data 行不是合法 JSON: %q err=%v", line, err)
			}
			events = append(events, data)
		}
	}
	return events
}

// TestImportStreamIndexesAndRecords 走一遍真实导入 SSE：代理不可达时全部条目
// 必然"查询账号信息失败"（email 空），借这个确定性断言 index/落库/防泄漏。
func TestImportStreamIndexesAndRecords(t *testing.T) {
	r := setupGroupTest(t)
	r.POST("/api/accounts/import", AdminImportAccounts)
	r.GET("/api/import-batches", AdminListImportBatches)

	const bodyText = "fake-key-甲 fake-key-乙\nfake-key-丙"
	code, body := postJSON(t, r, "/api/accounts/import", map[string]any{"session_keys": bodyText})
	if code != http.StatusOK {
		t.Fatalf("导入应 200: %d %s", code, body)
	}
	// 泄漏断言：SSE 全文不得出现输入的 key 片段。
	if strings.Contains(string(body), "fake-key-") {
		t.Fatalf("SSE 响应泄漏了 sessionKey: %s", body)
	}

	events := parseSSEEvents(t, string(body))
	progress := make([]map[string]any, 0)
	var done map[string]any
	for _, ev := range events {
		if ev["done"] == true {
			done = ev
			continue
		}
		progress = append(progress, ev)
	}
	if len(progress) != 4 {
		t.Fatalf("progress 事件应 4 条（1 初始 + 3 条目）: %d", len(progress))
	}
	// 初始事件无 index；条目事件 index 集合 {0,1,2}（10 并发乱序，只认集合）。
	indexes := map[int]bool{}
	for i, ev := range progress {
		if i == 0 {
			if _, has := ev["index"]; has {
				t.Fatalf("初始事件不应带 index: %v", ev)
			}
			continue
		}
		idx, ok := ev["index"].(float64)
		if !ok {
			t.Fatalf("条目事件应带 index: %v", ev)
		}
		indexes[int(idx)] = true
		if ev["error"] == "" || ev["error"] == nil {
			t.Fatalf("不可达代理下条目必失败: %v", ev)
		}
		if ev["email"] != "" && ev["email"] != nil {
			t.Fatalf("查询失败不应有 email: %v", ev)
		}
	}
	if len(indexes) != 3 || !indexes[0] || !indexes[1] || !indexes[2] {
		t.Fatalf("index 集合应为 {0,1,2}: %v", indexes)
	}
	if done == nil || done["failed"].(float64) != 3 || done["imported"].(float64) != 0 {
		t.Fatalf("done 统计应全失败: %v", done)
	}

	// 批次记录：恰 1 批、计数一致、明细全失败、按修订设计带失败 key（供按批次导出）；
	// SSE 全文则仍然不含 key。
	req := httptest.NewRequest(http.MethodGet, "/api/import-batches", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("查询导入记录应 200: %d %s", rec.Code, rec.Body)
	}
	var list struct {
		Batches []struct {
			Total    int `json:"total"`
			Imported int `json:"imported"`
			Failed   int `json:"failed"`
			Items    []struct {
				ItemIndex  int    `json:"item_index"`
				Email      string `json:"email"`
				OK         bool   `json:"ok"`
				Reason     string `json:"reason"`
				SessionKey string `json:"session_key"`
			} `json:"items"`
		} `json:"batches"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Batches) != 1 {
		t.Fatalf("应恰 1 批记录: %d", len(list.Batches))
	}
	b := list.Batches[0]
	if b.Total != 3 || b.Imported != 0 || b.Failed != 3 || len(b.Items) != 3 {
		t.Fatalf("批次计数异常: %+v", b)
	}
	// 记录按设计带失败 key：item_index 能对回输入里的具体 key（供按批次导出重试）。
	wantKeys := map[int]string{0: "fake-key-甲", 1: "fake-key-乙", 2: "fake-key-丙"}
	got := map[int]bool{}
	for _, item := range b.Items {
		if item.OK || item.Email != "" || item.Reason != "查询账号信息失败" {
			t.Fatalf("明细应为查询失败: %+v", item)
		}
		if item.SessionKey != wantKeys[item.ItemIndex] {
			t.Fatalf("失败明细应带对应的 sessionKey: index=%d got=%q want=%q", item.ItemIndex, item.SessionKey, wantKeys[item.ItemIndex])
		}
		got[item.ItemIndex] = true
	}
	if len(got) != 3 || !got[0] || !got[1] || !got[2] {
		t.Fatalf("明细 item_index 应为 {0,1,2}: %v", got)
	}
}

// TestImportBindsGroupOnlyForNewAccounts 钉住 2026-12-18 修复：导入选默认分组
// 只对本次新建的账号生效，重导的老号保持原分组（出口节点不被改动）。
func TestImportBindsGroupOnlyForNewAccounts(t *testing.T) {
	setupGroupTest(t)
	groupA := &repository.ProxyGroup{Name: "原出口", ProxyURL: "http://a:1", Enabled: true}
	if err := repository.UpsertProxyGroup(groupA); err != nil {
		t.Fatal(err)
	}
	groupB := &repository.ProxyGroup{Name: "默认组", ProxyURL: "http://b:2", Enabled: true}
	if err := repository.UpsertProxyGroup(groupB); err != nil {
		t.Fatal(err)
	}
	// 老号已在库且归属原出口组。
	if err := repository.UpsertAccount(&repository.Account{Email: "old@example.com", Status: "active", ProxyGroupID: groupA.ID}); err != nil {
		t.Fatal(err)
	}
	// 新号：模拟 importAccounts 已 upsert 入库（尚未分组）的时序。
	for _, email := range []string{"new@example.com", "new2@example.com"} {
		if err := repository.UpsertAccount(&repository.Account{Email: email, Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}

	// 模拟一次导入的结果流：老号（upsert 更新）、新号×2、失败×1。
	targets := []string{}
	targets = importGroupTargets(targets, importResult{email: "old@example.com"})
	targets = importGroupTargets(targets, importResult{email: "new@example.com", created: true})
	targets = importGroupTargets(targets, importResult{err: "查询账号信息失败"})
	targets = importGroupTargets(targets, importResult{email: "new2@example.com", created: true})

	if len(targets) != 2 || targets[0] != "new@example.com" || targets[1] != "new2@example.com" {
		t.Fatalf("绑定名单应只含新建账号且保持顺序: %v", targets)
	}
	bindImportedAccounts(targets, groupB.ID)

	old := repository.AccountByEmail("old@example.com")
	if old == nil || old.ProxyGroupID != groupA.ID {
		t.Fatalf("老号分组不得被导入改动: %+v", old)
	}
	for _, email := range []string{"new@example.com", "new2@example.com"} {
		a := repository.AccountByEmail(email)
		if a == nil || a.ProxyGroupID != groupB.ID {
			t.Fatalf("新号应绑定默认分组 %d: %+v", groupB.ID, a)
		}
	}
}
