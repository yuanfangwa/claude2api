package adapter

import (
	"encoding/json"
	"testing"
)

// effortParam 归一化客户端思考力度参数：仅放行白名单五档（大小写归一），
// 空白视为未指定，其它值拒绝（由 handler 转成 400）。
func TestEffortParam(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"low", "low", "low", false},
		{"大写归一化", "High", "high", false},
		{"extra 别名映射 xhigh", "  extra ", "xhigh", false},
		{"xhigh 直发", "xhigh", "xhigh", false},
		{"max", "max", "max", false},
		{"空白视为未指定", "  ", "", false},
		{"空串视为未指定", "", "", false},
		{"非法档位拒绝", "turbo", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := effortParam(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("应拒绝 %q", tc.in)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("effortParam(%q) = %q, %v; 应为 %q, nil", tc.in, got, err, tc.want)
			}
		})
	}
}

// Anthropic 端 effort 从 output_config.effort 解析并校验。
func TestEffortFromOutputConfig(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{"标准形态", `{"effort":"high"}`, "high", false},
		{"大写归一化", `{"effort":"High"}`, "high", false},
		{"多余字段", `{"effort":"high","other":1}`, "high", false},
		{"非法档位拒绝", `{"effort":"turbo"}`, "", true},
		{"缺 effort", `{"format":{}}`, "", false},
		{"空对象", `{}`, "", false},
		{"null", `null`, "", false},
		{"空白值视为未指定", `{"effort":"  "}`, "", false},
		{"非对象 output_config", `"high"`, "", true},
		{"非 JSON", `not json`, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := effortFromOutputConfig(json.RawMessage(tc.raw))
			if tc.wantErr {
				if err == nil {
					t.Fatalf("应拒绝 %s", tc.raw)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("effortFromOutputConfig(%s) = %q, %v; 应为 %q, nil", tc.raw, got, err, tc.want)
			}
		})
	}
}
