package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"claude2api/internal/config"
)

// subscriptionCacheDir 是订阅缓存的目录名（在数据目录下）。
const subscriptionCacheDir = "subscriptions"

// 订阅缓存：每个订阅留存一份上次成功拉取的原文，拉取失败时沿用它，不让一个机场的
// 故障拖垮其他订阅的节点。内容含节点凭证，敏感度与 mihomo 配置相同——仅属主可读，
// 随订阅删除。

// subscriptionCachePath 返回某个订阅的缓存文件路径。
func subscriptionCachePath(id int64) string {
	return filepath.Join(config.DataDir(), subscriptionCacheDir, strconv.FormatInt(id, 10)+".yaml")
}

// writeSubscriptionCache 落盘一次成功的拉取结果（仅属主可读）。
func writeSubscriptionCache(id int64, data []byte) error {
	path := subscriptionCachePath(id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("创建订阅缓存目录失败: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("写入订阅缓存失败: %w", err)
	}
	return nil
}

// readSubscriptionCache 读取某个订阅上一次成功拉取的内容；没有缓存时 ok 为 false。
func readSubscriptionCache(id int64) (data []byte, ok bool) {
	data, err := os.ReadFile(subscriptionCachePath(id))
	if err != nil {
		return nil, false
	}
	return data, true
}

// removeSubscriptionCache 删除某个订阅的缓存（没有缓存时静默）。
func removeSubscriptionCache(id int64) {
	_ = os.Remove(subscriptionCachePath(id))
}
