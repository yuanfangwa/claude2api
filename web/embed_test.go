package web

import (
	"strings"
	"testing"
)

// initSelectSettingsSource 取出 initAdmin 里共用下拉初始化传给 TomSelect 的设置对象源码。
// 管理页的每个 <select>（改组、批量改组、导入默认分组、每页条数等）都由这一处初始化。
func initSelectSettingsSource(t *testing.T) string {
	t.Helper()
	raw, err := FS.ReadFile("app.js")
	if err != nil {
		t.Fatalf("读取 app.js: %v", err)
	}
	src := string(raw)
	adminStart := strings.Index(src, "function initAdmin(")
	if adminStart < 0 {
		t.Fatal("app.js 里找不到 initAdmin")
	}
	const anchor = "new TomSelect(select, {"
	open := strings.Index(src[adminStart:], anchor)
	if open < 0 {
		t.Fatalf("initAdmin 里找不到共用下拉初始化 %q", anchor)
	}
	open += adminStart + len(anchor) - 1 // 指向设置对象的 "{"
	closeAt := strings.Index(src[open:], "});")
	if closeAt < 0 {
		t.Fatal("找不到共用下拉初始化的结束位置")
	}
	return src[open : open+closeAt]
}

// 改组下拉曾经看不到新建的分组：TomSelect 默认只渲染前 50 个选项（maxOptions: 50），
// 而共用初始化又去掉了搜索框（controlInput: null），其余选项既翻不到也搜不到。
// 分组超过 49 个后，id 最大、排在最后的新建分组就这样从下拉里消失。
func TestSharedSelectInitDoesNotCapRenderedOptions(t *testing.T) {
	settings := initSelectSettingsSource(t)
	if !strings.Contains(settings, "maxOptions: null") {
		t.Fatalf("共用下拉初始化必须设置 maxOptions: null（不限制渲染的选项数），当前设置：\n%s", settings)
	}
}
