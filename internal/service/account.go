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
	Email            string                    `json:"email"`
	OrgUUID          string                    `json:"org_uuid"`
	Status           string                    `json:"status,omitempty"`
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
func recordAccountEvent(email, action, reason, source string) {
	if err := repository.InsertAccountEvent(&repository.AccountEvent{Email: email, Action: action, Reason: reason, Source: source}); err != nil {
		slog.Warn("[账号审计] 写入失败", "email", email, "action", action, "err", err)
	}
}

func RefreshAccount(email string) (*repository.Account, bool) {
	account := repository.AccountByEmail(email)
	sessionKey := SessionKey(account)
	if sessionKey == "" {
		return nil, false
	}
	// 出口分组受限的账号完全静默：刷新也不走该出口，避免从禁用地区访问上游。
	if repository.BlockedProxyGroupIDs()[account.ProxyGroupID] {
		slog.Info("[账号刷新] 出口分组受限，跳过刷新", "email", email, "group_id", account.ProxyGroupID)
		return account, false
	}

	client := newCheckClient(sessionKey, ResolveAccountProxy(account.Email, account.ProxyGroupID), email)
	info, err := client.GetUserInfo()
	if repository.AccountByEmail(account.Email) == nil {
		return nil, false
	}
	if err != nil || info == nil || info.Email == "" {
		if err != nil && strings.Contains(err.Error(), "account_session_invalid") {
			if config.Get().RemoveInvalidAccount {
				repository.DeleteAccount(account.Email)
				recordAccountEvent(account.Email, "removed", "会话失效（上游返回 account_session_invalid）", "refresh")
				slog.Warn("[账号刷新] 会话失效，已移除账号", "email", account.Email)
				return nil, true
			}
			repository.UpdateAccount(account.Email, func(a *repository.Account) { a.Status = "expired" })
			recordAccountEvent(account.Email, "expired", "会话失效，已标记过期（未开启自动移除）", "refresh")
			return repository.AccountByEmail(account.Email), false
		}
		repository.UpdateAccount(account.Email, func(a *repository.Account) { a.Status = "error" })
		recordAccountEvent(account.Email, "error", "刷新查询失败，保留账号", "refresh")
		slog.Warn("[账号刷新] 查询失败，保留账号", "email", account.Email, "err", err)
		return repository.AccountByEmail(account.Email), false
	}

	repository.UpdateAccount(account.Email, func(a *repository.Account) {
		a.Email, a.OrgUUID, a.Status = info.Email, info.OrgUUID, "active"
		a.SubscriptionPlan = info.SubscriptionPlan
		now := time.Now().UTC()
		a.Models, a.ModelsUpdatedAt = info.Models, &now
	})
	return repository.AccountByEmail(info.Email), false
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
