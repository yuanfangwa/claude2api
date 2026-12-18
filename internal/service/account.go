package service

import (
	"log/slog"
	"strings"
	"time"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

// PublicAccount 是前端账号视图。
type PublicAccount struct {
	Email   string `json:"email"`
	OrgUUID string `json:"org_uuid"`
	Status  string `json:"status,omitempty"`
	// LastError 是最近一次刷新的失败原因，状态不是 error/expired 时为空。
	LastError        string                    `json:"last_error,omitempty"`
	SubscriptionPlan string                    `json:"subscription_plan"`
	ProxyGroupID     int64                     `json:"proxy_group_id"`
	CreatedAt        time.Time                 `json:"created_at"`
	UpdatedAt        time.Time                 `json:"updated_at"`
	HasSession       bool                      `json:"has_session"`
	Usage            *repository.AccountUsage  `json:"usage"`
	UsageUpdatedAt   *time.Time                `json:"usage_updated_at"`
	Models           []repository.AccountModel `json:"models"`
	ModelsUpdatedAt  *time.Time                `json:"models_updated_at"`
}

func SessionKey(account *repository.Account) string {
	if account == nil || account.Cookies == nil {
		return ""
	}
	return account.Cookies["sessionKey"]
}

func AccountUsable(account *repository.Account) bool {
	return SessionKey(account) != "" && account.Status != "expired"
}

func AccountByEmail(email string) *repository.Account {
	account := repository.AccountByEmail(email)
	if !AccountUsable(account) {
		return nil
	}
	return account
}

func PublicAccountView(account *repository.Account) *PublicAccount {
	if account == nil {
		return nil
	}
	return &PublicAccount{
		Email:            account.Email,
		OrgUUID:          account.OrgUUID,
		Status:           account.Status,
		LastError:        account.LastError,
		SubscriptionPlan: account.SubscriptionPlan,
		ProxyGroupID:     account.ProxyGroupID,
		CreatedAt:        account.CreatedAt,
		UpdatedAt:        account.UpdatedAt,
		HasSession:       SessionKey(account) != "",
		Usage:            account.Usage,
		UsageUpdatedAt:   account.UsageUpdatedAt,
		Models:           AccountModels(account),
		ModelsUpdatedAt:  account.ModelsUpdatedAt,
	}
}

// PublicAccounts 返回前端账号列表。
func PublicAccounts() []PublicAccount {
	src := repository.LoadAccounts()
	out := make([]PublicAccount, 0, len(src))
	for i := range src {
		out = append(out, *PublicAccountView(&src[i]))
	}
	return out
}

func StartAccountStatusMonitor() {
	go func() {
		for {
			time.Sleep(time.Duration(config.Get().StatusCheckIntervalSeconds) * time.Second)
			checkAccountStatuses()
		}
	}()
}

// CheckClient 是账号校验所需的最小上游接口；测试用假实现替换。
type CheckClient interface {
	GetUserInfo() (*UserInfo, error)
}

// newCheckClient 是刷新/校验用的客户端构造器，测试可替换。
var newCheckClient = func(sessionKey, proxy, identity string, orgUUID ...string) CheckClient {
	return NewClaudeAIForCheck(sessionKey, proxy, identity, orgUUID...)
}

// recordAccountEvent 追加一条账号审计记录；失败只记日志，不影响主流程。
//
// 状态类记录（查询失败/过期）只在相对该账号上一条记录发生变化时才写：状态巡检每个周期
// 都会把同一个失败账号再查一遍，每次都写会刷屏，还会把真正的移除记录挤出界面可见的
// 最近 200 条。组名参与比较：账号被改组后同样原因失败是信息增量（出口变了），写新记录。
// 移除记录不受此限——每次移除都必须可查。
func recordAccountEvent(email, action, reason, source, groupName string) {
	if action != eventRemoved {
		if last := repository.LatestAccountEvent(email); last != nil && last.Action == action && last.Reason == reason && last.GroupName == groupName {
			return
		}
	}
	if err := repository.InsertAccountEvent(&repository.AccountEvent{Email: email, Action: action, Reason: reason, Source: source, GroupName: groupName}); err != nil {
		slog.Warn("[账号审计] 写入失败", "email", email, "action", action, "err", err)
	}
}

// AccountModels 按套餐筛选目录；Free 仅开放 Sonnet 和 Haiku。
func AccountModels(account *repository.Account) []repository.AccountModel {
	models := []repository.AccountModel{}
	if account.SubscriptionPlan == "" {
		return models
	}
	for _, model := range account.Models {
		if account.SubscriptionPlan == "claude_free" && !strings.HasPrefix(model.ID, "claude-sonnet-") && !strings.HasPrefix(model.ID, "claude-haiku-") {
			continue
		}
		models = append(models, model)
	}
	return models
}

func AccountSupportsModel(account *repository.Account, model string) bool {
	base := strings.TrimSuffix(model, "-thinking")
	for _, available := range AccountModels(account) {
		if available.ID == base && (base == model || available.Thinking) {
			return true
		}
	}
	return false
}

func checkAccountStatuses() {
	for _, account := range repository.LoadAccounts() {
		if SessionKey(&account) == "" {
			continue
		}
		RefreshAccount(account.Email)
	}
}
