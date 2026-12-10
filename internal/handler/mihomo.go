package handler

import (
	"net/http"

	"claude2api/internal/config"
	"claude2api/internal/service"

	"github.com/gin-gonic/gin"
)

// AdminMihomoStatus 报告内置 mihomo 的运行与配置状态。
func AdminMihomoStatus(c *gin.Context) {
	cfg := config.Get()
	c.JSON(http.StatusOK, gin.H{
		"running":             service.MihomoRunning(),
		"enabled":             cfg.MihomoEnabled,
		"subscription_masked": service.MaskSubscriptionURL(cfg.SubscriptionURL),
		"configured":          cfg.SubscriptionURL != "",
		"port_start":          cfg.MihomoPortStart,
	})
}

// AdminMihomoSync 拉取订阅 → 解析节点 → 重写 mihomo 配置 → 同步分组 → 拉起进程。
func AdminMihomoSync(c *gin.Context) {
	cfg := config.Get()
	if cfg.SubscriptionURL == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请先在系统配置里填写机场订阅链接（clash 格式）"})
		return
	}
	data, err := service.FetchSubscription(cfg.SubscriptionURL)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	nodes, err := service.ParseClashSubscription(data)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := service.WriteMihomoConfig(nodes, cfg.MihomoPortStart, cfg.SubscriptionURL); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	// 节点名初筛 + 分组同步；真实出口地区在 mihomo 拉起后由地区检测确定。
	planned := service.PlanMihomoNodes(nodes, cfg.MihomoPortStart, config.BlockedRegionList())
	stats, err := service.SyncMihomoGroups(planned)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	started := false
	if cfg.MihomoEnabled {
		// 配置已变更，重启子进程加载新 listeners。
		if err := service.RestartMihomo(); err != nil {
			// 分组已同步，进程启动失败仅提示（账号请求会走容错语义）。
			c.JSON(http.StatusOK, gin.H{"nodes": len(nodes), "stats": stats, "started": false, "warning": err.Error()})
			return
		}
		started = true
		// 等节点加载完成后后台实测各出口地区，结果稍后出现在分组列表。
		service.ScheduleRegionCheckAfterSync()
	}
	c.JSON(http.StatusOK, gin.H{"nodes": len(nodes), "stats": stats, "started": started})
}

// AdminMihomoStop 停止内置 mihomo 进程（分组配置保留）。
func AdminMihomoStop(c *gin.Context) {
	service.StopMihomo()
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
