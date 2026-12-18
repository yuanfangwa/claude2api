package repository

import (
	"testing"
)

// 过滤与 distinct 账号列表的测试数据用固定模型区分行。
func insertAPILogRow(t *testing.T, account, model string) {
	t.Helper()
	InsertAPILog(APILog{Account: account, Model: model, Endpoint: "/v1/chat/completions"})
}

func TestListAPILogsFilterByAccount(t *testing.T) {
	setupTestDB(t)
	insertAPILogRow(t, "a@x.com", "m1")
	insertAPILogRow(t, "a@x.com", "m2")
	insertAPILogRow(t, "b@x.com", "m1")

	got := ListAPILogs(50, 0, "a@x.com")
	if len(got) != 2 {
		t.Fatalf("应只返回 a@x.com 的 2 条，得到 %d", len(got))
	}
	for _, l := range got {
		if l.Account != "a@x.com" {
			t.Fatalf("过滤失效：混入 %s", l.Account)
		}
	}
	if n := CountAPILogs("a@x.com"); n != 2 {
		t.Fatalf("过滤后 total 应为 2，得到 %d", n)
	}
	// 空 account：行为与不带过滤一致（现状兼容）。
	if n := CountAPILogs(""); n != 3 {
		t.Fatalf("空 account 应不过滤（3），得到 %d", n)
	}
	if all := ListAPILogs(50, 0, ""); len(all) != 3 {
		t.Fatalf("空 account 列表应不过滤，得到 %d 条", len(all))
	}
	if got := ListAPILogs(50, 0, "missing@x.com"); len(got) != 0 {
		t.Fatalf("不存在账号应返回 0 条，得到 %d", len(got))
	}
}

func TestDistinctAPILogAccounts(t *testing.T) {
	setupTestDB(t)
	for i := 0; i < 3; i++ {
		insertAPILogRow(t, "a@x.com", "m1")
	}
	insertAPILogRow(t, "b@x.com", "m1")
	insertAPILogRow(t, "", "m1") // "未分配"行：前端用空串当"全部账号"哨兵，distinct 不得返回空串

	got := DistinctAPILogAccounts()
	if len(got) != 2 {
		t.Fatalf("distinct 账号应为 2（排除空账号），得到 %d: %+v", len(got), got)
	}
	for _, a := range got {
		if a.Account == "" {
			t.Fatal("空账号不得出现在下拉数据源里（会覆盖「全部账号」选项文案）")
		}
	}
	if got[0].Account != "a@x.com" || got[0].Count != 3 {
		t.Fatalf("按条数降序，首位应为 a@x.com(3)，得到 %+v", got[0])
	}
}

// TestListAPILogsExactMatchNotPrefix 钉住精确匹配约束：互为前缀的账号不得互相命中。
func TestListAPILogsExactMatchNotPrefix(t *testing.T) {
	setupTestDB(t)
	insertAPILogRow(t, "u@x.com", "m1")
	insertAPILogRow(t, "u@x.com.tw", "m1")

	if got := ListAPILogs(50, 0, "u@x.com"); len(got) != 1 || got[0].Account != "u@x.com" {
		t.Fatalf("u@x.com 应精确命中 1 条（不含 u@x.com.tw），得到 %+v", got)
	}
	if n := CountAPILogs("u@x.com"); n != 1 {
		t.Fatalf("u@x.com 的 total 应为 1，得到 %d", n)
	}
}
