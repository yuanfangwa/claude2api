package service

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/url"
	"strings"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

// ResolveAccountProxy 解析账号的出站代理串。
// 未分组回退全局代理；分组数据异常（脏绑定/空地址）同样回退全局并告警，
// 正常流程不会产生这两种状态（删组事务内解绑、创建校验非空）。
func ResolveAccountProxy(email string, groupID int64) string {
	if groupID <= 0 {
		return config.Get().Proxy
	}
	group, ok := repository.ProxyGroupByID(groupID)
	if !ok || strings.TrimSpace(group.ProxyURL) == "" {
		slog.Warn("[代理分组] 分组数据异常，回退全局代理", "email", email, "group_id", groupID)
		return config.Get().Proxy
	}
	if !strings.Contains(group.ProxyURL, "{sid}") {
		return group.ProxyURL
	}
	sum := sha256.Sum256([]byte(email))
	return strings.Replace(group.ProxyURL, "{sid}", hex.EncodeToString(sum[:])[:12], 1)
}

// MaskProxyURL 隐藏代理地址中的密码段，用于日志与前端展示。
// 手工拼接而非 url.URL.String()：后者会把 *** 百分号编码成 %2A%2A%2A。
func MaskProxyURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.User == nil {
		return raw
	}
	if _, hasPassword := u.User.Password(); !hasPassword {
		return raw
	}
	return u.Scheme + "://" + u.User.Username() + ":***@" + u.Host + u.Path + u.RawQuery + u.Fragment
}

// InvalidateAccountClients 丢弃指定账号的缓存客户端，下次请求按新代理重建。
func InvalidateAccountClients(emails []string) {
	for _, email := range emails {
		invalidateCachedClient(email)
	}
}
