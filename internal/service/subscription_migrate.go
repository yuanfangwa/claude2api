package service

import (
	"errors"
	"log/slog"
	"os"
	"strings"

	"claude2api/internal/config"
	"claude2api/internal/repository"

	"gopkg.in/yaml.v3"
)

// MigrateLegacySubscription 把旧版的单个订阅（config.yaml 的 subscription_url）迁进订阅表，
// 把此前同步出来的托管组归到它名下，并用现有的 mihomo 配置给它补一份缓存。
//
// 不认领的话，升级后的首次同步会把旧组当成"节点已消失"，给同样的节点另建新组，账号绑定就悬空了；
// 不补缓存的话，首次同步只要拉取失败，这些分组就会被标记受限（见 seedLegacyCache）。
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
	seeded := seedLegacyCache(sub.ID)
	config.Update(map[string]any{"subscription_url": ""})
	slog.Info("[订阅] 已迁移旧订阅", "id", sub.ID, "groups", adopted, "cached_nodes", seeded)
}

// seedLegacyCache 用现有的 mihomo 配置给迁入的订阅补一份缓存，返回写入的节点数。
//
// 缓存的意义是"上次成功拉取的节点"，而现成的 mihomo 配置正是上次同步写进去的节点表：
// 把它转回订阅格式当缓存，升级后的首次同步即使拉取失败，也能沿用这些节点。没有这份缓存，
// 同期只要有别的订阅拉取成功，这些节点就不在新配置里，名下的分组会被全部标记受限。
// 配置不存在（从没同步过）时直接跳过；读不出来或写不进去只记日志，不影响迁移本身。
func seedLegacyCache(subscriptionID int64) int {
	data, err := os.ReadFile(MihomoConfigPath())
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		slog.Warn("[订阅] 读取现有 mihomo 配置失败，迁入的订阅暂无缓存", "err", err)
		return 0
	}
	var conf mihomoConfig
	if err := yaml.Unmarshal(data, &conf); err != nil || len(conf.Proxies) == 0 {
		slog.Warn("[订阅] 现有 mihomo 配置里没有可用节点，迁入的订阅暂无缓存", "err", err)
		return 0
	}
	cache, err := yaml.Marshal(map[string]any{"proxies": conf.Proxies})
	if err != nil {
		slog.Warn("[订阅] 生成迁移缓存失败", "err", err)
		return 0
	}
	if err := writeSubscriptionCache(subscriptionID, cache); err != nil {
		slog.Warn("[订阅] 迁移缓存写入失败", "id", subscriptionID, "err", err)
		return 0
	}
	return len(conf.Proxies)
}
