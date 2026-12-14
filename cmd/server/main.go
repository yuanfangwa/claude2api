package main

import (
	"log/slog"

	"claude2api/internal/config"
	"claude2api/internal/repository"
	"claude2api/internal/router"
	"claude2api/internal/service"
)

func main() {
	config.Load()
	if err := repository.InitDB(); err != nil {
		slog.Error("[启动] 数据库初始化失败", "err", err)
		return
	}
	defer repository.CloseDB()
	// 旧版配置里的单个订阅迁进订阅表：升级后原有的托管分组与账号绑定照常可用。
	service.MigrateLegacySubscription()
	service.StartAccountStatusMonitor()
	// 定时复测各出口地区：机场出口会变，受限状态需要跟随。
	service.StartRegionCheckLoop()
	// 容器重启后恢复内置 mihomo：此前同步过订阅（配置文件已生成）才自启。
	if service.MihomoConfigExists() {
		if err := service.EnsureMihomoRunning(); err != nil {
			// 启动失败不阻断主服务：组端口不可达时请求走换号容错。
			slog.Warn("[mihomo] 开机自启失败", "err", err)
		}
	}
	router.RunServer()
}
