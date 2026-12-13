package service

import (
	"errors"
	"fmt"
	"strings"

	"claude2api/internal/repository"
)

// ValidateBindableGroup 校验账号能否绑定到该分组：0 表示回全局代理。
// 受限组不能绑定账号——受限组的账号不参与调度、刷新与均分，绑过去等于静默停用。
func ValidateBindableGroup(groupID int64) error {
	if groupID == 0 {
		return nil
	}
	g, ok := repository.ProxyGroupByID(groupID)
	if !ok {
		return errors.New("出口分组不存在")
	}
	if g.BlockedReason != "" {
		return fmt.Errorf("该分组出口受限（%s），不能绑定账号", g.BlockedReason)
	}
	return nil
}

// AssignAccountsToGroup 把一批账号改到指定分组（0 = 回全局代理），并丢弃它们的缓存客户端，
// 下次请求按新出口重建。账号的状态与失败原因原样保留——那是上一次检测的结论，
// 要靠下一次刷新翻案。返回实际更新的账号邮箱；名单为空或目标分组不可绑定时返回错误。
func AssignAccountsToGroup(emails []string, groupID int64) ([]string, error) {
	cleaned := make([]string, 0, len(emails))
	seen := make(map[string]bool, len(emails))
	for _, email := range emails {
		email = strings.TrimSpace(email)
		if email != "" && !seen[email] {
			seen[email] = true
			cleaned = append(cleaned, email)
		}
	}
	if len(cleaned) == 0 {
		return nil, errors.New("没有选择账号")
	}
	if err := ValidateBindableGroup(groupID); err != nil {
		return nil, err
	}
	updated := repository.UpdateAccountsProxyGroup(cleaned, groupID)
	InvalidateAccountClients(updated)
	return updated, nil
}
