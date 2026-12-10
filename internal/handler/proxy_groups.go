package handler

import (
	"errors"
	"net/http"
	"log/slog"
	"strings"

	"claude2api/internal/repository"
	"claude2api/internal/service"

	"github.com/gin-gonic/gin"
)

// maxDistributePerGroup 是一键均分每组上限的硬边界，防误操作把大量账号塞进一组。
const maxDistributePerGroup = 50

func proxyGroupView(g repository.ProxyGroup, counts map[int64]int) gin.H {
	// enabled 组做端口存活探测（socket 不存在时前端可见），禁用组不探测。
	alive := false
	if g.Enabled {
		if addr := service.ProxyHostPort(g.ProxyURL); addr != "" {
			alive = service.ProbePort(addr)
		}
	}
	return gin.H{
		"id":               g.ID,
		"name":             g.Name,
		"proxy_url_masked": service.MaskProxyURL(g.ProxyURL),
		"enabled":          g.Enabled,
		"note":             g.Note,
		"created_at":       g.CreatedAt,
		"account_count":    counts[g.ID],
		"alive":            alive,
		"mihomo":           strings.HasPrefix(g.Note, "mihomo:"),
	}
}

func AdminListProxyGroups(c *gin.Context) {
	groups := repository.ListProxyGroups()
	counts := repository.CountAccountsByGroup()
	out := make([]gin.H, 0, len(groups))
	for _, g := range groups {
		out = append(out, proxyGroupView(g, counts))
	}
	c.JSON(http.StatusOK, gin.H{"groups": out})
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
	c.JSON(http.StatusOK, gin.H{"group": proxyGroupView(g, repository.CountAccountsByGroup())})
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
	g := repository.ProxyGroup{ID: body.ID, Name: body.Name, ProxyURL: finalURL, Enabled: body.Enabled, Note: body.Note}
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
	c.JSON(http.StatusOK, gin.H{"group": proxyGroupView(g, repository.CountAccountsByGroup())})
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

func AdminDistributeProxyGroups(c *gin.Context) {
	var body struct {
		MaxPerGroup int `json:"max_per_group"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	if body.MaxPerGroup < 1 || body.MaxPerGroup > maxDistributePerGroup {
		c.JSON(http.StatusBadRequest, gin.H{"error": "每组上限需在 1-50 之间"})
		return
	}

	// 仅启用组参与；按 ID 升序轮询分配，容量为上限减去组内现有总数。
	enabled := make([]repository.ProxyGroup, 0)
	for _, g := range repository.ListProxyGroups() {
		if g.Enabled {
			enabled = append(enabled, g)
		}
	}
	counts := repository.CountAccountsByGroup()
	capacity := make([]int, len(enabled))
	for i, g := range enabled {
		capacity[i] = body.MaxPerGroup - counts[g.ID]
		if capacity[i] < 0 {
			capacity[i] = 0
		}
	}

	unassigned := make([]string, 0)
	assigned := make([]int, len(enabled))
	idx := 0
	for _, acct := range repository.LoadAccounts() {
		if acct.ProxyGroupID != 0 {
			continue
		}
		placed := false
		for step := 0; step < len(enabled); step++ {
			i := (idx + step) % len(enabled)
			if capacity[i] > 0 {
				if repository.UpdateAccount(acct.Email, func(a *repository.Account) { a.ProxyGroupID = enabled[i].ID }) {
					assigned[i]++
					capacity[i]--
					idx = (i + 1) % len(enabled)
				}
				placed = true
				break
			}
		}
		if !placed {
			unassigned = append(unassigned, acct.Email)
		}
	}

	out := make([]gin.H, 0, len(enabled))
	for i, g := range enabled {
		out = append(out, gin.H{"id": g.ID, "name": g.Name, "existing": counts[g.ID], "assigned": assigned[i]})
	}
	slog.Info("[代理分组] 一键均分完成", "max_per_group", body.MaxPerGroup, "groups", len(enabled), "unassigned", len(unassigned))
	c.JSON(http.StatusOK, gin.H{"groups": out, "unassigned": unassigned})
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

// validateImportGroup 校验导入/改组时的分组 ID：0 表示不绑定。
func validateImportGroup(groupID int64) error {
	if groupID == 0 {
		return nil
	}
	if _, ok := repository.ProxyGroupByID(groupID); !ok {
		return errors.New("出口分组不存在")
	}
	return nil
}
