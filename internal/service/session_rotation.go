package service

import (
	"log/slog"
	"strings"
	"sync"

	fhttp "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"

	"claude2api/internal/repository"
)

const (
	sessionKeyName      = "sessionKey"
	skAntPrefix         = "sk-ant-"
	maxSessionKeyLength = 256
	// validationTimeoutSeconds 校验客户端的短超时：校验在 rotationLocks 互斥下串行执行，
	// 长超时会拖垮同一账号后续的轮换处理；生产客户端保持独立的长超时不变。
	validationTimeoutSeconds = 30
)

// rotatedSessionKeyFromResponse 从上游响应的 Set-Cookie 中提取轮换后的 sessionKey。
// 仅信任 2xx 响应；cookie 名必须为 sessionKey、值以 sk-ant- 开头且不超长，否则返回空串。
func rotatedSessionKeyFromResponse(resp *fhttp.Response) string {
	if resp == nil || resp.StatusCode < 200 || resp.StatusCode > 299 {
		return ""
	}
	for _, cookie := range resp.Cookies() {
		if cookie.Name == sessionKeyName && strings.HasPrefix(cookie.Value, skAntPrefix) && len(cookie.Value) <= maxSessionKeyLength {
			return cookie.Value
		}
	}
	return ""
}

// rotationAwareClient 包装底层 HTTP 客户端，拦截响应中的 sessionKey 轮换。
// 代码库所有上游请求都经 Do() 发出，重写它即可覆盖全部调用点。
type rotationAwareClient struct {
	tlsclient.HttpClient
	onRotatedSessionKey func(newValue string)
}

func (c *rotationAwareClient) Do(req *fhttp.Request) (*fhttp.Response, error) {
	resp, err := c.HttpClient.Do(req)
	// 先判回调是否存在再解析提取，回调未装配时省一次无谓的 Set-Cookie 解析。
	if err == nil && resp != nil && c.onRotatedSessionKey != nil {
		if newValue := rotatedSessionKeyFromResponse(resp); newValue != "" {
			c.onRotatedSessionKey(newValue)
		}
	}
	return resp, err
}

// validateSessionKey 校验候选 sessionKey 是否真实有效。测试接缝：可整体替换，
// 为 nil 时回落到默认实现（包级变量不允许带形成环路的初始化器，故用 nil-seam）。
var validateSessionKey func(sessionKey, proxy, identity string) (*UserInfo, error)

func defaultValidateSessionKey(sessionKey, proxy, identity string) (*UserInfo, error) {
	client := newUnderlyingClient(sessionKey, proxy, validationTimeoutSeconds)
	return newClaudeAIWithClient(client, sessionKey, proxy, identity).GetUserInfo()
}

// startRotationCheck 触发轮换校验。测试接缝：可替换为同步桩，nil 时默认异步执行。
var startRotationCheck func(email, proxy, candidate string)

func defaultStartRotationCheck(email, proxy, candidate string) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Warn("[会话轮换] 校验协程异常退出", "email", email, "panic", r)
			}
		}()
		validateAndSwapSessionKey(email, proxy, candidate)
	}()
}

// dispatchRotationCheck 经接缝触发校验，未注入时走默认异步路径。
func dispatchRotationCheck(email, proxy, candidate string) {
	start := startRotationCheck
	if start == nil {
		start = defaultStartRotationCheck
	}
	start(email, proxy, candidate)
}

// rotationLocks 按 email 串行化校验替换，防止并发重复校验与乱序覆盖。
var rotationLocks sync.Map

// validateAndSwapSessionKey 校验候选 sessionKey：有效且归属同一账号才替换存储。
// 替换前先与存储值比对（相同则跳过），失败路径一律保留原值并记告警日志。
func validateAndSwapSessionKey(email, proxy, candidate string) {
	if !strings.HasPrefix(candidate, skAntPrefix) || len(candidate) > maxSessionKeyLength {
		return
	}
	// 存在性检查是只读操作，可先做：无账号的 email/粘贴 key 不产生永久锁条目。
	if repository.AccountByEmail(email) == nil {
		return
	}
	lock, _ := rotationLocks.LoadOrStore(email, &sync.Mutex{})
	mutex := lock.(*sync.Mutex)
	mutex.Lock()
	defer mutex.Unlock()

	account := repository.AccountByEmail(email)
	if account == nil {
		return
	}
	storedBefore := SessionKey(account)
	if storedBefore == candidate {
		return
	}
	validate := validateSessionKey
	if validate == nil {
		validate = defaultValidateSessionKey
	}
	info, err := validate(candidate, proxy, email)
	if err != nil || info == nil || info.Email == "" {
		slog.Warn("[会话轮换] 新 sessionKey 校验失败，保留原值", "email", email, "err", err)
		return
	}
	if info.Email != account.Email {
		slog.Warn("[会话轮换] 新 sessionKey 归属不符，拒绝替换", "email", email, "rotated_email", info.Email)
		return
	}
	// CAS：mutate 收到的是落库前重读的最新账号，若校验在途期间存储已被
	// 并发写入者（如手工重导入）改写，则跳过赋值，不覆盖其新决定。
	swapped := false
	if !repository.UpdateAccount(email, func(a *repository.Account) {
		if SessionKey(a) != storedBefore {
			return
		}
		if a.Cookies == nil {
			a.Cookies = map[string]string{}
		}
		a.Cookies[sessionKeyName] = candidate
		swapped = true
	}) {
		slog.Warn("[会话轮换] 持久化失败，保留原值", "email", email)
		return
	}
	if !swapped {
		slog.Warn("[会话轮换] 校验期间存储已被并发改写，放弃覆盖", "email", email)
		return
	}
	invalidateCachedClient(email)
	slog.Info("[会话轮换] sessionKey 已轮换并持久化", "email", email)
}
