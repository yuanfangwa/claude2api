package web

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// logsTableMinWidth 是日志表的最小宽度：与加密钥列之前保持一致。
const logsTableMinWidth = 1280

// readWeb 读前端源码。
func readWeb(t *testing.T, name string) string {
	t.Helper()
	raw, err := FS.ReadFile(name)
	if err != nil {
		t.Fatalf("读取 %s: %v", name, err)
	}
	return string(raw)
}

// logsTableHeadCount 返回调用日志表的表头列数。
func logsTableHeadCount(t *testing.T, html string) int {
	t.Helper()
	start := strings.Index(html, `<table class="acc-table log-table">`)
	if start < 0 {
		t.Fatal("index.html 里找不到调用日志表")
	}
	head := html[start:]
	end := strings.Index(head, "</thead>")
	if end < 0 {
		t.Fatal("调用日志表缺少 </thead>")
	}
	return len(regexp.MustCompile(`<th[\s>]`).FindAllString(head[:end], -1))
}

// TestLogsTableHasKeyColumn：日志表在"账号"之后有"密钥"列，加载占位行的
// colspan 与表头列数一致（colspan 少一列会让占位行盖不满表宽）。
func TestLogsTableHasKeyColumn(t *testing.T) {
	html := readWeb(t, "index.html")
	cols := logsTableHeadCount(t, html)

	start := strings.Index(html, `<table class="acc-table log-table">`)
	head := html[start : start+strings.Index(html[start:], "</thead>")]
	accountAt, keyAt := strings.Index(head, ">账号<"), strings.Index(head, ">密钥<")
	if accountAt < 0 || keyAt < 0 || accountAt > keyAt {
		t.Fatalf("日志表应在账号列之后有密钥列:\n%s", head)
	}

	m := regexp.MustCompile(`<tbody id="logs-body">\s*<tr>\s*<td colspan="(\d+)" class="empty">`).FindStringSubmatch(html)
	if m == nil {
		t.Fatal("找不到日志表加载占位行")
	}
	if n, _ := strconv.Atoi(m[1]); n != cols {
		t.Fatalf("加载占位行 colspan 应为 %d（= 表头列数），得到 %d", cols, n)
	}
}

// TestLogsColspanMatchesColumnCount：app.js 里日志表的空态/失败态占位行统一用
// LOGS_COLSPAN 常量，且与表头列数一致——此前空态写 11、失败态写 10，两个硬编码
// 各改各的就会漂。（其他表格各有自己的占位行与列数，不在此约束范围内。）
func TestLogsColspanMatchesColumnCount(t *testing.T) {
	app, html := readWeb(t, "app.js"), readWeb(t, "index.html")
	m := regexp.MustCompile(`const LOGS_COLSPAN = (\d+);`).FindStringSubmatch(app)
	if m == nil {
		t.Fatal("app.js 里找不到 LOGS_COLSPAN 常量")
	}
	want, _ := strconv.Atoi(m[1])
	if got := logsTableHeadCount(t, html); got != want {
		t.Fatalf("LOGS_COLSPAN=%d 与表头列数 %d 不一致", want, got)
	}
	for _, placeholder := range []string{`暂无调用日志`, `加载失败：`} {
		if !strings.Contains(app, `colspan="${LOGS_COLSPAN}" class="empty">`+placeholder) {
			t.Errorf("日志表占位行 %q 应使用 LOGS_COLSPAN", placeholder)
		}
	}
}

// logKeyLabelSource 从 app.js 里原样取出 logKeyLabel 函数源码，交给 node 执行。
func logKeyLabelSource(t *testing.T) string {
	t.Helper()
	app := readWeb(t, "app.js")
	const anchor = "function logKeyLabel("
	start := strings.Index(app, anchor)
	if start < 0 {
		t.Fatal("app.js 里找不到 logKeyLabel")
	}
	end := strings.Index(app[start:], "\n}\n")
	if end < 0 {
		t.Fatal("找不到 logKeyLabel 的函数结尾")
	}
	return app[start : start+end+2]
}

// TestLogKeyLabel：用 node 执行真实的 logKeyLabel——密钥调用显示名字快照；
// 没有密钥 ID 却有名字的是管理密码直接调用；两者皆空是密钥记录上线前的历史行。
func TestLogKeyLabel(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("未安装 node，跳过前端函数执行测试")
	}
	cases := []struct {
		Name string         `json:"name"`
		Log  map[string]any `json:"log"`
		Want string         `json:"want"`
	}{
		{"密钥调用显示名字快照", map[string]any{"api_key_id": 5, "api_key_name": "FiveApi"}, "FiveApi"},
		{"无备注密钥显示掩码名", map[string]any{"api_key_id": 3, "api_key_name": "****mnop"}, "****mnop"},
		{"有 ID 没名字时退回 ID", map[string]any{"api_key_id": 4, "api_key_name": ""}, "#4"},
		{"管理密码调用", map[string]any{"api_key_id": 0, "api_key_name": "admin"}, "管理员"},
		{"上线前的历史行", map[string]any{"api_key_id": 0, "api_key_name": ""}, ""},
		{"旧接口完全没有这两个字段", map[string]any{}, ""},
	}
	script := `
const src = require("fs").readFileSync(0, "utf8");
eval(src);
const cases = JSON.parse(process.argv[1]);
const out = cases.map((c) => logKeyLabel(c.log));
process.stdout.write(JSON.stringify(out));
`
	dir := t.TempDir()
	srcFile := filepath.Join(dir, "label.js")
	if err := os.WriteFile(srcFile, []byte(logKeyLabelSource(t)), 0600); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(cases)
	cmd := exec.Command(node, "-e", script, string(raw))
	cmd.Stdin, _ = os.Open(srcFile)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("node 执行 logKeyLabel 失败: %v\n%s", err, out)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil || len(got) != len(cases) {
		t.Fatalf("node 输出无法解析: %q (%v)", out, err)
	}
	for i, tc := range cases {
		if got[i] != tc.Want {
			t.Errorf("%s: 应为 %q，得到 %q", tc.Name, tc.Want, got[i])
		}
	}
}

// TestLogsKeySearchWired：密钥搜索框存在、复用账号搜索的防抖绑定、请求带 api_key 参数；
// 列表与详情页都渲染调用方密钥。
func TestLogsKeySearchWired(t *testing.T) {
	app, html := readWeb(t, "app.js"), readWeb(t, "index.html")

	if !strings.Contains(html, `id="logs-key-filter"`) || !strings.Contains(html, `placeholder="搜索密钥"`) {
		t.Fatal("日志页工具栏应有密钥搜索框 logs-key-filter")
	}
	for _, selector := range []string{`"#logs-account-filter"`, `"#logs-key-filter"`} {
		if !strings.Contains(app, "bindLogSearch("+selector+",") {
			t.Errorf("搜索框 %s 应通过 bindLogSearch 绑定（与账号搜索共用防抖逻辑）", selector)
		}
	}
	if !regexp.MustCompile(`api_key=\$\{encodeURIComponent\((\w+)\)\}`).MatchString(app) {
		t.Error("日志列表请求应带 api_key 搜索参数")
	}
	// 渲染：列表单元格与详情页都取 logKeyLabel 的结果，不各自重判。
	definition := strings.Replace(app, "function logKeyLabel(l) {", "", 1)
	if calls := strings.Count(definition, "logKeyLabel(l)"); calls != 2 {
		t.Errorf("列表与详情页应各调用一次 logKeyLabel，得到 %d 处", calls)
	}
}

// TestLogsTableColumnWidthsSumToFullWidth：日志表各列的百分比宽度之和必须正好
// 100%，且表格最小宽度保持 1280。加一列时若只是往总和中再加一点（或干脆调大
// min-width），表就会超出容器，最右的"详情"列被挤出首屏——2026-12-21 加密钥列
// 时踩过。新列的宽度要从既有列的余量里出：各列数值按实测的内容自然宽度分配
// （中文/英文表头与最长样本取大者），别凭感觉调。
func TestLogsTableColumnWidthsSumToFullWidth(t *testing.T) {
	css := readWeb(t, "style.css")

	m := regexp.MustCompile(`\.log-table \{ min-width: (\d+)px;`).FindStringSubmatch(css)
	if m == nil {
		t.Fatal("style.css 里找不到 .log-table 的 min-width")
	}
	if minWidth, _ := strconv.Atoi(m[1]); minWidth != logsTableMinWidth {
		t.Fatalf("日志表 min-width 应保持 %dpx（加列不得靠加宽表格腾地方），得到 %d", logsTableMinWidth, minWidth)
	}

	// 首列（全选框）的宽度写在 th:first-child 规则里，其余各列一条 th 规则。
	sum := 0.0
	for _, w := range regexp.MustCompile(`\.log-table th(?:\.[\w-]+)?:first-child, \.log-table td:first-child \{ width: ([\d.]+)%;`).FindAllStringSubmatch(css, -1) {
		v, _ := strconv.ParseFloat(w[1], 64)
		sum += v
	}
	cols := regexp.MustCompile(`\.log-table th\.(\w[\w-]*) \{ width: ([\d.]+)%; \}`).FindAllStringSubmatch(css, -1)
	for _, c := range cols {
		v, _ := strconv.ParseFloat(c[2], 64)
		sum += v
	}
	if len(cols) != logsTableHeadCount(t, readWeb(t, "index.html"))-1 {
		t.Fatalf("应有 %d 条具名列宽规则（表头列数减去首列），得到 %d", logsTableHeadCount(t, readWeb(t, "index.html"))-1, len(cols))
	}
	if sum < 99.99 || sum > 100.01 {
		t.Fatalf("日志表各列宽度之和应为 100%%，得到 %.2f%%", sum)
	}
}

// TestI18nHasKeyTrackingTerms：新增的界面文案都要有英文词条，否则切到英文后
// 中文原样漏出。
func TestI18nHasKeyTrackingTerms(t *testing.T) {
	i18n := readWeb(t, "i18n.js")
	for _, term := range []string{"搜索密钥", "按密钥搜索调用日志", "管理员", "密钥记录功能上线前的调用"} {
		if !strings.Contains(i18n, `"`+term+`": "`) {
			t.Errorf("i18n.js 缺少词条 %q", term)
		}
	}
}
