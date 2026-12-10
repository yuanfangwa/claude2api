package handler

import (
	"log/slog"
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
		"subscription_masked": service.MaskSubscriptionURL(cfg.SubscriptionURL),
		"configured":          cfg.SubscriptionURL != "",
		"port_start":          cfg.MihomoPortStart,
	})
}

// AdminMihomoSync 拉取订阅 → 解析节点 → mihomo 校验 → 重写 mihomo 配置 → 同步分组 → 拉起进程。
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
	// 节点名初筛 + 分组同步；真实出口地区在 mihomo 拉起后由地区检测确定。
	planned := service.PlanMihomoNodes(nodes, cfg.MihomoPortStart, config.BlockedRegionList())
	// 应用前先让 mihomo 校验配置：加载不了的节点剔除，整份都不过则不改动现有配置与进程——
	// 一个坏节点就会让 mihomo 整个起不来，所有出口一起失效。
	planned, skipped, err := service.ValidateMihomoNodes(planned)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if len(skipped) == 0 {
		skipped = []string{}
	}
	if err := service.WriteMihomoConfig(planned); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	stats, err := service.SyncMihomoGroups(planned)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	// 同步即拉起 mihomo：配置已变更，重启子进程加载新 listeners。
	// 这里不设开关——端口不监听时托管组全部不可用，开关只会留下"同步成功但不通"的陷阱。
	started := false
	warning := ""
	if err := service.RestartMihomo(); err != nil {
		// 分组已同步，进程启动失败仅提示（账号请求会走容错语义）。
		warning = err.Error()
	} else {
		started = true
		// 等节点加载完成后后台实测各出口地区，结果稍后出现在分组列表。
		service.ScheduleRegionCheckAfterSync()
	}
	slog.Info("[mihomo] 同步完成", "nodes", len(planned), "skipped", len(skipped), "created", stats.Created,
		"updated", stats.Updated, "disabled", stats.Disabled, "blocked", stats.Blocked, "started", started, "warning", warning)
	resp := gin.H{"nodes": len(planned), "skipped": skipped, "stats": stats, "started": started}
	if warning != "" {
		resp["warning"] = warning
	}
	c.JSON(http.StatusOK, resp)
}

// AdminMihomoStop 停止内置 mihomo 进程（分组配置保留）。
func AdminMihomoStop(c *gin.Context) {
	service.StopMihomo()
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
