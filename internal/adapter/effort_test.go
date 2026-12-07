package adapter

import (
	"encoding/json"
	"testing"
)

// Anthropic 端 effort 从 output_config.effort 解析：网页端档位机制对齐。
func TestEffortFromOutputConfig(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"标准形态", `{"effort":"extra"}`, "extra"},
		{"多余字段", `{"effort":"high","other":1}`, "high"},
		{"缺 effort", `{"format":{}}`, ""},
		{"空对象", `{}`, ""},
		{"null", `null`, ""},
		{"非 JSON", `not json`, ""},
		{"空白值", `{"effort":"  "}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := effortFromOutputConfig(json.RawMessage(tc.raw)); got != tc.want {
				t.Fatalf("effortFromOutputConfig(%s) = %q, 应为 %q", tc.raw, got, tc.want)
			}
		})
	}
}
