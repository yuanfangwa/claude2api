package handler

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"claude2api/internal/repository"
	"claude2api/internal/service"

	"github.com/gin-gonic/gin"
)

// maxDistributePerGroup 是一键均分每组上限的硬边界，防误操作把大量账号塞进一组。
const maxDistributePerGroup = 50

// aliveProbeWorkers 限制列表接口里并发探测端口的上限（远端失联代理每个要等满超时）。
const aliveProbeWorkers = 8

// existingSubscriptionIDs 返回仍然存在的订阅 ID 集合；订阅删除后其托管组借此识别为孤儿。
func existingSubscriptionIDs() map[int64]bool {
	out := map[int64]bool{}
	for _, s := range repository.ListSubscriptions() {
		out[s.ID] = true
	}
	return out
}

// proxyGroupView 输出单个分组的前端视图。代理地址只给脱敏值，凭证不出后端。
// subscription_exists 指订阅行还在：订阅已删的托管组是永久孤儿（组身份含订阅 ID，
// 重新添加同一机场也复不回来）；无归属（SubscriptionID<=0）不算孤儿。
func proxyGroupView(g repository.ProxyGroup, counts map[int64]int, subIDs map[int64]bool) gin.H {
	return gin.H{
		"id":               g.ID,
		"name":             g.Name,
		"proxy_url_masked": service.MaskProxyURL(g.ProxyURL),
		"enabled":          g.Enabled,
		"note":             g.Note,
		"created_at":       g.CreatedAt,
		"account_count":    counts[g.ID],
		"alive":            false,
		"mihomo":           service.IsManagedGroup(g.Note),
		"region":           g.Region,
		"region_label":     service.RegionDisplayName(g.Region),
		"blocked":          g.BlockedReason != "",
		"blocked_reason":   g.BlockedReason,
		"subscription_id":  g.SubscriptionID,
		// 连通性：最近一次经该组代理的出口探测。与 alive（本地端口是否存在）不同，
		// 这里反映的是经出口能否真的连到外网。
		"probe_ok":            g.ProbeOK,
		"probe_latency_ms":    g.ProbeLatencyMs,
		"probe_at":            g.ProbeAt,
		"subscription_exists": g.SubscriptionID <= 0 || subIDs[g.SubscriptionID],
	}
}

// proxyGroupViews 输出分组列表，并发探测"启用且未受限"组的端口存活
// （socket 不存在时前端可见）；受限组不再探测。
func proxyGroupViews(groups []repository.ProxyGroup, counts map[int64]int, subIDs map[int64]bool) []gin.H {
	views := make([]gin.H, len(groups))
	var wg sync.WaitGroup
	sem := make(chan struct{}, aliveProbeWorkers)
	for i, g := range groups {
		views[i] = proxyGroupView(g, counts, subIDs)
		if !g.Enabled || g.BlockedReason != "" {
			continue
		}
		wg.Add(1)
		go func(view gin.H, addr string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			view["alive"] = service.ProbePort(addr)
		}(views[i], service.ProxyHostPort(g.ProxyURL))
	}
	wg.Wait()
	return views
}

func AdminListProxyGroups(c *gin.Context) {
	groups := repository.ListProxyGroups()
	c.JSON(http.StatusOK, gin.H{"groups": proxyGroupViews(groups, repository.CountAccountsByGroup(), existingSubscriptionIDs())})
}

func AdminCreateProxyGroup(c *gin.Context) {
	var body struct {
		Name     string `json:"name"`
		ProxyURL string `json:"proxy_url"`
		Note     string `json:"note"`
		Enabled  bool   `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	g := repository.ProxyGroup{Name: body.Name, ProxyURL: body.ProxyURL, Enabled: body.Enabled, Note: body.Note}
	if err := repository.UpsertProxyGroup(&g); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	slog.Info("[代理分组] 新建分组", "name", g.Name, "enabled", g.Enabled)
	c.JSON(http.StatusOK, gin.H{"group": proxyGroupView(g, repository.CountAccountsByGroup(), existingSubscriptionIDs())})
}

func AdminUpdateProxyGroup(c *gin.Context) {
	var body struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		ProxyURL string `json:"proxy_url"`
		Note     string `json:"note"`
		Enabled  bool   `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	old, ok := repository.ProxyGroupByID(body.ID)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "分组不存在"})
		return
	}
	// 编辑弹窗回传空串或脱敏串都表示"保持原地址"；提交其他非空值才是新地址。
	finalURL := old.ProxyURL
	trimmed := strings.TrimSpace(body.ProxyURL)
	if trimmed != "" && trimmed != service.MaskProxyURL(old.ProxyURL) {
		finalURL = trimmed
	}
	note := strings.TrimSpace(body.Note)
	if service.IsManagedGroup(old.Note) {
		// 托管组以 note 里的节点名作为身份标识，编辑不得改写（否则该组脱离托管）。
		note = old.Note
	}
	g := repository.ProxyGroup{ID: body.ID, Name: body.Name, ProxyURL: finalURL, Enabled: body.Enabled, Note: note}
	if err := repository.UpsertProxyGroup(&g); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if g.ProxyURL != old.ProxyURL {
		emails := repository.AccountsInGroup(g.ID)
		service.InvalidateAccountClients(emails)
		slog.Info("[代理分组] 地址变更，已重建组内账号客户端", "group", g.Name, "accounts", len(emails))
	}
	slog.Info("[代理分组] 更新分组", "id", g.ID, "name", g.Name, "enabled", g.Enabled)
	c.JSON(http.StatusOK, gin.H{"group": proxyGroupView(g, repository.CountAccountsByGroup(), existingSubscriptionIDs())})
}

func AdminDeleteProxyGroup(c *gin.Context) {
	var body struct {
		ID int64 `json:"id"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	emails := repository.AccountsInGroup(body.ID)
	if err := repository.DeleteProxyGroup(body.ID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "删除失败"})
		return
	}
	service.InvalidateAccountClients(emails)
	slog.Info("[代理分组] 删除分组并解绑账号", "id", body.ID, "accounts", len(emails))
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// maxBatchDeleteGroups 是一次批量删除的分组数上限，防误操作一次清掉全部分组。
const maxBatchDeleteGroups = 100

// AdminBatchDeleteProxyGroups 批量删除分组：逐组走单删事务（组内账号回全局代理），
// 与前端多选批量清理孤儿组配套。缺失的 ID 静默跳过——另一请求可能已把组删掉；
// 客户端重建统一做一次，避免重复失效。
func AdminBatchDeleteProxyGroups(c *gin.Context) {
	var body struct {
		IDs []int64 `json:"ids"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	if len(body.IDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请先选择要删除的分组"})
		return
	}
	if len(body.IDs) > maxBatchDeleteGroups {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("一次最多删除 %d 个分组", maxBatchDeleteGroups)})
		return
	}
	emails := map[string]bool{}
	deleted := 0
	for _, id := range body.IDs {
		if _, ok := repository.ProxyGroupByID(id); !ok {
			continue
		}
		for _, email := range repository.AccountsInGroup(id) {
			emails[email] = true
		}
		if err := repository.DeleteProxyGroup(id); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "删除失败"})
			return
		}
		deleted++
	}
	affected := make([]string, 0, len(emails))
	for email := range emails {
		affected = append(affected, email)
	}
	service.InvalidateAccountClients(affected)
	slog.Info("[代理分组] 批量删除分组", "count", deleted, "accounts", len(affected))
	c.JSON(http.StatusOK, gin.H{"ok": true, "deleted": deleted, "accounts_reset": len(affected)})
}

// distributeRequest 是均分的公共参数：上限、模式（rebalance=全部重新均衡）与排除的分组。
type distributeRequest struct {
	MaxPerGroup int     `json:"max_per_group"`
	Rebalance   bool    `json:"rebalance"`
	Exclude     []int64 `json:"exclude"`
}

func (r *distributeRequest) validate() error {
	if r.MaxPerGroup < 1 || r.MaxPerGroup > maxDistributePerGroup {
		return errors.New("每组上限需在 1-50 之间")
	}
	return nil
}

// AdminDistributePreview 计算均分预案（先看后做，无任何写入）。
func AdminDistributePreview(c *gin.Context) {
	var body distributeRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	if err := body.validate(); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, service.PreviewDistribute(body.MaxPerGroup, body.Rebalance, body.Exclude))
}

// AdminDistributeProxyGroups 执行均分：按与预览相同的算法落地，返回实际执行的预案。
func AdminDistributeProxyGroups(c *gin.Context) {
	var body distributeRequest
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	if err := body.validate(); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	plan := service.ApplyDistribute(body.MaxPerGroup, body.Rebalance, body.Exclude)
	c.JSON(http.StatusOK, plan)
}

func AdminUpdateAccountProxy(c *gin.Context) {
	var body struct {
		Email        string `json:"email"`
		ProxyGroupID int64  `json:"proxy_group_id"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	if err := validateImportGroup(body.ProxyGroupID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if !repository.UpdateAccount(strings.TrimSpace(body.Email), func(a *repository.Account) { a.ProxyGroupID = body.ProxyGroupID }) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "账号不存在"})
		return
	}
	service.InvalidateAccountClients([]string{strings.TrimSpace(body.Email)})
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// maxBatchAssignAccounts 是一次批量改组的账号数上限，防误操作把整个账号池一次挪走。
const maxBatchAssignAccounts = 500

// AdminBatchAssignGroup 把一批账号改到指定分组（0 = 回全局代理）。
// 典型用途：出口抖动后，把"错误"列表里的账号整体换到可用的分组。
func AdminBatchAssignGroup(c *gin.Context) {
	var body struct {
		Emails       []string `json:"emails"`
		ProxyGroupID int64    `json:"proxy_group_id"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	if len(body.Emails) > maxBatchAssignAccounts {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("一次最多改组 %d 个账号", maxBatchAssignAccounts)})
		return
	}
	updated, err := service.AssignAccountsToGroup(body.Emails, body.ProxyGroupID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"updated": len(updated), "emails": updated})
}

// validateImportGroup 校验导入/改组时的分组 ID；规则与批量改组共用同一处实现。
func validateImportGroup(groupID int64) error {
	return service.ValidateBindableGroup(groupID)
}

// AdminCheckProxyGroupRegions 经每个分组的出口实测地区并套用限制规则。
func AdminCheckProxyGroupRegions(c *gin.Context) {
	result, ok := service.CheckGroupRegions()
	if !ok {
		c.JSON(http.StatusConflict, gin.H{"error": "地区检测正在进行中，请稍后再试"})
		return
	}
	c.JSON(http.StatusOK, result)
}

// AdminCheckSingleProxyGroupRegion 单独检测一个分组的出口地区与连通性。
func AdminCheckSingleProxyGroupRegion(c *gin.Context) {
	var body struct {
		ID int64 `json:"id"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.ID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "分组 ID 无效"})
		return
	}
	info, err := service.CheckSingleGroupRegion(body.ID)
	if err != nil {
		switch {
		case errors.Is(err, service.ErrGroupNotFound):
			c.JSON(http.StatusNotFound, gin.H{"error": "分组不存在"})
		case errors.Is(err, service.ErrRegionCheckBusy):
			c.JSON(http.StatusConflict, gin.H{"error": "地区检测正在进行中，请稍后再试"})
		default:
			c.JSON(http.StatusInternalServerError, gin.H{"error": "检测失败"})
		}
		return
	}
	c.JSON(http.StatusOK, info)
}
