package handler

import (
	"errors"
	"net/http"

	"claude2api/internal/config"
	"claude2api/internal/repository"
	"claude2api/internal/service"

	"github.com/gin-gonic/gin"
)

// AdminMihomoStatus 报告内置 mihomo 的运行状态与订阅数量。
func AdminMihomoStatus(c *gin.Context) {
	count := len(repository.ListSubscriptions())
	c.JSON(http.StatusOK, gin.H{
		"running":       service.MihomoRunning(),
		"configured":    count > 0,
		"subscriptions": count,
		"port_start":    config.Get().MihomoPortStart,
	})
}

// scheduleRegionCheckAfterSync 在同步成功、mihomo 拉起后安排一轮后台地区检测。
// 做成变量是为了让测试换成空实现：后台 goroutine 会落到后面的测试里去。
var scheduleRegionCheckAfterSync = service.ScheduleRegionCheckAfterSync

// AdminMihomoSync 同步全部订阅：拉取 → 合并节点 → mihomo 校验 → 重写配置 → 同步分组 → 拉起进程。
// 流程在 service.SyncSubscriptions；响应带逐订阅的结果（沿用缓存的、失败的、被剔除的节点）。
func AdminMihomoSync(c *gin.Context) {
	result, err := service.SyncSubscriptions()
	if err != nil {
		// 全部订阅都没拿到节点：错误文案只留笼统的一句，各订阅的原因放进 subscriptions，
		// 界面在面板里逐条列出（简讯一闪而过，多条原因读不完）。
		var allFailed *service.AllSubscriptionsFailedError
		if errors.As(err, &allFailed) {
			c.JSON(mihomoSyncErrorStatus(err), gin.H{"error": service.ErrAllSubscriptionsFailed.Error(), "subscriptions": allFailed.Outcomes})
			return
		}
		c.JSON(mihomoSyncErrorStatus(err), gin.H{"error": err.Error()})
		return
	}
	if result.Started {
		// 等节点加载完成后后台实测各出口地区，结果稍后出现在分组列表。
		scheduleRegionCheckAfterSync()
	}
	c.JSON(http.StatusOK, result)
}

// mihomoSyncErrorStatus 把同步失败映射为状态码：进行中 409、应用失败 500；
// 其余（没有订阅、全部拉取失败、配置校验不过）是这次请求无法完成，400。
func mihomoSyncErrorStatus(err error) int {
	switch {
	case errors.Is(err, service.ErrMihomoSyncBusy):
		return http.StatusConflict
	case errors.Is(err, service.ErrMihomoApplyFailed):
		return http.StatusInternalServerError
	default:
		return http.StatusBadRequest
	}
}

// AdminMihomoStop 停止内置 mihomo 进程（分组配置保留）。
func AdminMihomoStop(c *gin.Context) {
	service.StopMihomo()
	c.JSON(http.StatusOK, gin.H{"ok": true})
}
