package service

import (
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

// 刷新失败的原因归类。界面与审计记录只展示这些短句：原始错误可能带出代理地址、
// 上游响应片段乃至凭证，只进日志不进接口。
const (
	ReasonSessionInvalid = "会话失效"
	reasonNoAccountInfo  = "上游未返回账号信息"
	reasonTimeout        = "出口超时"
	reasonProxyUnreach   = "代理连不上"
	reasonDropped        = "连接被中断"
	reasonTLS            = "TLS 握手失败"
	reasonBadResponse    = "响应无法解析"
	reasonNetwork        = "网络错误"
	// skipBlockedGroup 是"没有发起检测"的原因：账号所在出口分组受限，不能从该出口访问上游。
	skipBlockedGroup = "出口分组受限"

	// eventRemoved 是审计事件"被移除"的类型标识，写入时不去重（见 recordAccountEvent）。
	eventRemoved = "removed"
)

// upstreamStatusRe 取出错误文本里上游返回的 HTTP 状态码。GetUserInfo 的非 200 错误
// 形如 "查询账号信息 HTTP 403: <响应片段>"，状态码在最前，不会与响应片段里的文字混淆。
var upstreamStatusRe = regexp.MustCompile(`HTTP (\d{3})`)

// refreshFailReason 把刷新查询的错误归类成一句可展示的原因。
// 按真实日志里的形态排序：机场节点故障绝大多数是对端直接断开（EOF）。
func refreshFailReason(err error) string {
	if err == nil {
		return reasonNetwork
	}
	msg := err.Error()
	if strings.Contains(msg, "account_session_invalid") {
		return ReasonSessionInvalid
	}
	if code, ok := upstreamStatusOf(msg); ok {
		switch {
		case code == 429:
			return fmt.Sprintf("HTTP %d（请求过于频繁）", code)
		case code >= 500:
			return fmt.Sprintf("HTTP %d（上游服务异常）", code)
		case code == 401 || code == 403:
			return fmt.Sprintf("HTTP %d（被上游拒绝）", code)
		}
		return fmt.Sprintf("HTTP %d", code)
	}
	switch {
	case strings.Contains(msg, "context deadline exceeded") || strings.Contains(msg, "Client.Timeout") || strings.Contains(msg, "i/o timeout"):
		return reasonTimeout
	case strings.Contains(msg, "proxyconnect") || strings.Contains(msg, "connection refused"):
		return reasonProxyUnreach
	case strings.Contains(msg, "EOF") || strings.Contains(msg, "connection reset") || strings.Contains(msg, "connection closed"):
		return reasonDropped
	case strings.Contains(msg, "tls:"):
		return reasonTLS
	case strings.HasPrefix(msg, "解析账号信息失败"):
		return reasonBadResponse
	}
	return reasonNetwork
}

func upstreamStatusOf(msg string) (int, bool) {
	m := upstreamStatusRe.FindStringSubmatch(msg)
	if m == nil {
		return 0, false
	}
	code, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return code, true
}

// RefreshOutcome 是一次账号刷新的结局。
type RefreshOutcome struct {
	// Account 是刷新后的账号；账号不存在、缺 sessionKey 或已被移除时为 nil。
	Account *repository.Account
	// Removed 为真表示账号因会话失效被自动移除。
	Removed bool
	// Skipped 非空表示这次没有发起检测，值是原因（如"出口分组受限"）。
	Skipped string
}

// RefreshAccount 刷新单个账号，返回刷新后的账号与"是否已被移除"。
// 只关心这两个结论的调用方（定时状态巡检）用它；接口层用 RefreshAccountOutcome，
// 以便把"跳过"与失败原因如实反馈给前端。
func RefreshAccount(email string) (*repository.Account, bool) {
	outcome := RefreshAccountOutcome(email)
	return outcome.Account, outcome.Removed
}

func RefreshAccountOutcome(email string) RefreshOutcome {
	account := repository.AccountByEmail(email)
	sessionKey := SessionKey(account)
	if sessionKey == "" {
		return RefreshOutcome{}
	}
	// 出口分组受限的账号完全静默：刷新也不走该出口，避免从禁用地区访问上游。
	if repository.BlockedProxyGroupIDs()[account.ProxyGroupID] {
		slog.Info("[账号刷新] 出口分组受限，跳过刷新", "email", email, "group_id", account.ProxyGroupID)
		return RefreshOutcome{Account: account, Skipped: skipBlockedGroup}
	}

	client := newCheckClient(sessionKey, ResolveAccountProxy(account.Email, account.ProxyGroupID), email)
	info, err := client.GetUserInfo()
	if repository.AccountByEmail(account.Email) == nil {
		return RefreshOutcome{}
	}
	if err != nil || info == nil || info.Email == "" {
		return refreshFailed(account, err)
	}

	repository.UpdateAccount(account.Email, func(a *repository.Account) {
		a.Email, a.OrgUUID, a.Status = info.Email, info.OrgUUID, "active"
		a.LastError = ""
		a.SubscriptionPlan = info.SubscriptionPlan
		now := time.Now().UTC()
		a.Models, a.ModelsUpdatedAt = info.Models, &now
	})
	return RefreshOutcome{Account: repository.AccountByEmail(info.Email)}
}

// refreshFailed 处理查询失败：把归类后的原因写到账号上，并按配置移除或标记过期。
// 原始错误只进日志。
func refreshFailed(account *repository.Account, err error) RefreshOutcome {
	reason := refreshFailReason(err)
	if err == nil {
		reason = reasonNoAccountInfo
	}
	slog.Warn("[账号刷新] 查询失败，保留账号", "email", account.Email, "reason", reason, "err", err)

	if err != nil && strings.Contains(err.Error(), "account_session_invalid") {
		if config.Get().RemoveInvalidAccount {
			groupName := account.GroupName()
			repository.DeleteAccount(account.Email)
			recordAccountEvent(account.Email, eventRemoved, ReasonSessionInvalid+"（上游返回 account_session_invalid）", "refresh", groupName)
			slog.Warn("[账号刷新] 会话失效，已移除账号", "email", account.Email)
			return RefreshOutcome{Removed: true}
		}
		repository.UpdateAccount(account.Email, func(a *repository.Account) { a.Status = "expired"; a.LastError = reason })
		recordAccountEvent(account.Email, "expired", ReasonSessionInvalid+"，已标记过期（未开启自动移除）", "refresh", account.GroupName())
		return RefreshOutcome{Account: repository.AccountByEmail(account.Email)}
	}

	repository.UpdateAccount(account.Email, func(a *repository.Account) { a.Status = "error"; a.LastError = reason })
	recordAccountEvent(account.Email, "error", "刷新查询失败："+reason, "refresh", account.GroupName())
	return RefreshOutcome{Account: repository.AccountByEmail(account.Email)}
}
