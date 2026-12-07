package adapter

import (
	"encoding/json"
	"fmt"

	"claude2api/internal/service"
)

// effortParam 归一化客户端思考力度参数（OpenAI reasoning_effort 等）：
// 空白视为未指定，白名单外返回 400 用的错误。extra 是网页 UI 名的别名，
// 归一化为上游线值 xhigh。
func effortParam(s string) (string, error) {
	effort, ok := service.NormalizeEffort(s)
	if !ok {
		return "", fmt.Errorf("无效的思考力度 %q，允许值：low、medium、high、xhigh（extra）、max", s)
	}
	return effort, nil
}

// effortFromOutputConfig 提取并校验 Anthropic output_config.effort。
// 未提供返回 ("", nil)；output_config 形态非法或档位不在白名单返回错误。
func effortFromOutputConfig(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var cfg struct {
		Effort string `json:"effort"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return "", fmt.Errorf("无效的 output_config: %w", err)
	}
	return effortParam(cfg.Effort)
}
