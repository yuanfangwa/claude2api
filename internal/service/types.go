package service

import (
	"encoding/json"
	"slices"

	"claude2api/internal/repository"
)

// UserInfo 是账号信息。
type UserInfo struct {
	Email            string
	OrgUUID          string
	SubscriptionPlan string
	Models           []repository.AccountModel
}

type ClaudeAccount struct {
	EmailAddress string `json:"email_address"`
	Memberships  []struct {
		Organization struct {
			UUID             string `json:"uuid"`
			SubscriptionPlan string `json:"analytics_subscription_plan"`
			Models           []struct {
				ID           string   `json:"model"`
				Name         string   `json:"name"`
				Inactive     bool     `json:"inactive"`
				PaprikaModes []string `json:"paprika_modes"`
				HardLimit    int      `json:"hard_limit"`
			} `json:"claude_ai_bootstrap_models_config"`
		} `json:"organization"`
	} `json:"memberships"`
}

func (account ClaudeAccount) UserInfo() *UserInfo {
	info := &UserInfo{Email: account.EmailAddress, Models: []repository.AccountModel{}}
	if len(account.Memberships) == 0 {
		return info
	}
	organization := account.Memberships[0].Organization
	info.OrgUUID = organization.UUID
	info.SubscriptionPlan = organization.SubscriptionPlan
	for _, model := range organization.Models {
		if !model.Inactive {
			info.Models = append(info.Models, repository.AccountModel{ID: model.ID, Name: model.Name, Thinking: slices.Contains(model.PaprikaModes, "extended"), ContextWindow: model.HardLimit})
		}
	}
	return info
}

// SseEvent 是 completion SSE 事件。
type SseEvent struct {
	Type         string `json:"type"`
	ContentBlock struct {
		Type string `json:"type"`
	} `json:"content_block"`
	Delta struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
		// Summary 是 thinking_summary_delta 事件携带的思考摘要。
		Summary struct {
			Summary string `json:"summary"`
		} `json:"summary"`
		PartialJSON string `json:"partial_json"`
		// StopReason 与 StopDetails 来自 message_delta 事件；refusal 表示上游拒绝了本次回复。
		StopReason  string `json:"stop_reason"`
		StopDetails struct {
			Category    string `json:"category"`
			Explanation string `json:"explanation"`
		} `json:"stop_details"`
	} `json:"delta"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Prompt 是协议适配层交给上游实现的输入。
type Prompt struct {
	Text        string
	Images      []string
	RawRequest  json.RawMessage
	ForceInline bool
	// ClientTools 表示请求自带客户端工具，此时上游请求不带网页版内置工具
	// （Artifacts、REPL、联网搜索）：客户端用不上这些内置工具的结果。
	ClientTools bool
	MaxTokens   int
	Temperature *float64
	TopP        *float64
	Stop        []string
	// Effort 是客户端指定的思考力度（网页端 completion 的 effort 字段，
	// 如 high/extra）。非空即视为思考请求；空串保持上游默认行为。
	Effort string
	APIKey *repository.APIKey
}

type CompletionResult struct {
	Account    string
	StatusCode int
	Usage      *repository.UsageRecord
}

type CompletionError struct {
	StatusCode int
	Err        error
}

func (e *CompletionError) Error() string { return e.Err.Error() }
func (e *CompletionError) Unwrap() error { return e.Err }
