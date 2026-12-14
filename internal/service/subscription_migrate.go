package service

import (
	"log/slog"
	"strings"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

// MigrateLegacySubscription 把旧版的单个订阅（config.yaml 的 subscription_url）迁进订阅表，
// 并把此前同步出来的托管组归到它名下——否则升级后的首次同步会把旧组当成"节点已消失"，
// 给同样的节点另建新组，账号绑定就悬空了。
//
// 只在订阅表为空且配置里还有旧链接时做一次；迁完清空旧字段，订阅链接只保留在订阅表里。
// 迁入的订阅不取名，所以已有分组名保持不变。
func MigrateLegacySubscription() {
	legacy := strings.TrimSpace(config.Get().SubscriptionURL)
	if legacy == "" || len(repository.ListSubscriptions()) > 0 {
		return
	}
	sub := repository.Subscription{URL: legacy}
	if err := repository.InsertSubscription(&sub); err != nil {
		slog.Error("[订阅] 旧订阅迁移失败，下次启动重试", "err", err)
		return
	}
	adopted := repository.AdoptManagedGroups(sub.ID, MihomoNotePrefix)
	if !repository.UpdateSubscription(sub.ID, func(x *repository.Subscription) { x.Nodes = int(adopted) }) {
		slog.Warn("[订阅] 旧订阅的节点数未写入", "id", sub.ID)
	}
	config.Update(map[string]any{"subscription_url": ""})
	slog.Info("[订阅] 已迁移旧订阅", "id", sub.ID, "groups", adopted)
}
