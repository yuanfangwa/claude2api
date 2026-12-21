package repository

import (
	"strings"
	"testing"
)

// 过滤测试数据用固定模型区分行。
func insertAPILogRow(t *testing.T, account, model string) {
	t.Helper()
	InsertAPILog(APILog{Account: account, Model: model, Endpoint: "/v1/chat/completions"})
}

func TestListAPILogsFilterByAccount(t *testing.T) {
	setupTestDB(t)
	insertAPILogRow(t, "a@x.com", "m1")
	insertAPILogRow(t, "a@x.com", "m2")
	insertAPILogRow(t, "b@x.com", "m1")

	// 搜索语义：子串匹配（手输搜索的自然预期），"a@x.com" 命中含该串的全部账号。
	got := ListAPILogs(50, 0, APILogFilter{Account: "a@x.com"})
	if len(got) != 2 {
		t.Fatalf("应只返回含 a@x.com 的 2 条，得到 %d", len(got))
	}
	for _, l := range got {
		if !strings.Contains(l.Account, "a@x.com") {
			t.Fatalf("过滤失效：混入 %s", l.Account)
		}
	}
	if n := CountAPILogs(APILogFilter{Account: "a@x.com"}); n != 2 {
		t.Fatalf("过滤后 total 应为 2，得到 %d", n)
	}
	// 空 account：行为与不带过滤一致（现状兼容）。
	if n := CountAPILogs(APILogFilter{Account: ""}); n != 3 {
		t.Fatalf("空 account 应不过滤（3），得到 %d", n)
	}
	if all := ListAPILogs(50, 0, APILogFilter{Account: ""}); len(all) != 3 {
		t.Fatalf("空 account 列表应不过滤，得到 %d 条", len(all))
	}
	if got := ListAPILogs(50, 0, APILogFilter{Account: "missing@x.com"}); len(got) != 0 {
		t.Fatalf("不存在账号应返回 0 条，得到 %d", len(got))
	}
}

func TestListAPILogsSubstringMatch(t *testing.T) {
	setupTestDB(t)
	insertAPILogRow(t, "u@x.com", "m1")
	insertAPILogRow(t, "u@x.com.tw", "m1")
	insertAPILogRow(t, "v@y.net", "m1")

	// 部分输入命中所有含该子串的账号；完全不含的账号不出现。
	if got := ListAPILogs(50, 0, APILogFilter{Account: "u@x.com"}); len(got) != 2 {
		t.Fatalf("u@x.com 应子串命中 2 条（含 u@x.com.tw），得到 %+v", got)
	}
	if n := CountAPILogs(APILogFilter{Account: "u@x.com"}); n != 2 {
		t.Fatalf("u@x.com 的 total 应为 2，得到 %d", n)
	}
	if got := ListAPILogs(50, 0, APILogFilter{Account: "@x.com"}); len(got) != 2 {
		t.Fatalf("@x.com 应命中 2 条，得到 %d", len(got))
	}
	if got := ListAPILogs(50, 0, APILogFilter{Account: "@y."}); len(got) != 1 {
		t.Fatalf("@y. 应命中 1 条，得到 %d", len(got))
	}
}
