package service

import "testing"

// NormalizeEffort：白名单归一化为小写，extra 作为网页 UI 名的别名映射为
// 上游线值 xhigh（2026-12-07 上游 400 错误信息实证）；空白视为未指定；其它值拒绝。
func TestNormalizeEffort(t *testing.T) {
	valid := map[string]string{
		"low": "low", "medium": "medium", "high": "high",
		"extra": "xhigh", "xhigh": "xhigh", "max": "max",
		"High": "high", " EXTRA ": "xhigh",
	}
	for in, want := range valid {
		got, ok := NormalizeEffort(in)
		if !ok || got != want {
			t.Fatalf("NormalizeEffort(%q) = %q, %v; 应为 %q, true", in, got, ok, want)
		}
	}
	for _, in := range []string{"turbo", "ultra"} {
		if got, ok := NormalizeEffort(in); ok || got != "" {
			t.Fatalf("NormalizeEffort(%q) 应拒绝, 得到 %q, %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "  "} {
		if got, ok := NormalizeEffort(in); !ok || got != "" {
			t.Fatalf("空白 %q 应视为合法未指定, 得到 %q, %v", in, got, ok)
		}
	}
}
