package service

import "strings"

// EffortLevels 是允许透传给上游 completion 的思考力度档位（网页端 UI 五档）。
// paprika_mode 只有 extended 开/关，真正的档位机制是 completion 的 effort 字段
// （2026-12-06 网页端抓包实证）；白名单外的值一律不发上游。
var EffortLevels = map[string]bool{
	"low": true, "medium": true, "high": true, "extra": true, "max": true,
}

// NormalizeEffort 归一化思考力度：去空白、转小写并校验白名单。
// 空白视为未指定，返回 ("", true)；合法返回小写档位；白名单外返回 ("", false)。
func NormalizeEffort(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "", true
	}
	if !EffortLevels[s] {
		return "", false
	}
	return s, true
}
