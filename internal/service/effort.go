package service

import "strings"

// effortAliases 是上游 completion 的 effort 合法值与别名归一化表。
// 合法线值为 low、medium、high、xhigh、max（2026-12-07 上游 400 错误信息实证）；
// claude.ai 网页 UI 的「Extra」档线值是 xhigh，此处作为别名归一化。
// 表外的值一律不发上游。
var effortAliases = map[string]string{
	"low": "low", "medium": "medium", "high": "high",
	"extra": "xhigh", "xhigh": "xhigh", "max": "max",
}

// NormalizeEffort 归一化思考力度：去空白、转小写、按表归一化别名。
// 空白视为未指定，返回 ("", true)；合法返回上游线值；表外返回 ("", false)。
func NormalizeEffort(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "", true
	}
	v, ok := effortAliases[s]
	if !ok {
		return "", false
	}
	return v, true
}
