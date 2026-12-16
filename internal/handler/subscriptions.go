package handler

import (
	"errors"
	"net/http"

	"claude2api/internal/service"

	"github.com/gin-gonic/gin"
)

// AdminListSubscriptions 返回订阅列表（地址脱敏）。
func AdminListSubscriptions(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"subscriptions": service.ListSubscriptionViews()})
}

// AdminCreateSubscription 新增订阅：{name, url}。名称可为空。
func AdminCreateSubscription(c *gin.Context) {
	var body struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	view, err := service.CreateSubscription(body.Name, body.URL)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscription": view})
}

// AdminUpdateSubscription 修改订阅：{id, name, url}。名称可为空；地址回传空串或脱敏串
// 表示不修改。名下自动命名的托管分组跟着改名。
func AdminUpdateSubscription(c *gin.Context) {
	var body struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	view, err := service.UpdateSubscription(body.ID, body.Name, body.URL)
	if err != nil {
		c.JSON(subscriptionErrorStatus(err), gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscription": view})
}

// AdminDeleteSubscription 删除订阅：{id, delete_groups?}。默认名下托管分组保留并标记受限
// （marked 是被标记的分组数）；delete_groups=true 时连带删除托管分组，账号解绑回全局代理
// （deleted_groups / accounts_reset 报告删除的分组数与受影响账号数）。
func AdminDeleteSubscription(c *gin.Context) {
	var body struct {
		ID           int64 `json:"id"`
		DeleteGroups bool  `json:"delete_groups"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	marked, deletedGroups, accountsReset, err := service.DeleteSubscription(body.ID, body.DeleteGroups)
	if err != nil {
		c.JSON(subscriptionErrorStatus(err), gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "marked": marked, "deleted_groups": deletedGroups, "accounts_reset": accountsReset})
}

func subscriptionErrorStatus(err error) int {
	if errors.Is(err, service.ErrSubscriptionNotFound) {
		return http.StatusNotFound
	}
	return http.StatusBadRequest
}
