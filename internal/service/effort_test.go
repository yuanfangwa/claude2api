package service

import "testing"

// NormalizeEffort：白名单五档归一化为小写；空白视为未指定（合法空值）；
// 其它值一律拒绝。
func TestNormalizeEffort(t *testing.T) {
	valid := map[string]string{
		"low": "low", "medium": "medium", "high": "high", "extra": "extra", "max": "max",
		"High": "high", " EXTRA ": "extra",
	}
	for in, want := range valid {
		got, ok := NormalizeEffort(in)
		if !ok || got != want {
			t.Fatalf("NormalizeEffort(%q) = %q, %v; 应为 %q, true", in, got, ok, want)
		}
	}
	for _, in := range []string{"turbo", "xhigh"} {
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
