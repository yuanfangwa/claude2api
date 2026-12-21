package handler

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"claude2api/internal/config"
	"claude2api/internal/repository"
	"claude2api/internal/service"

	"github.com/gin-gonic/gin"
)

func AdminAccounts(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"accounts": service.PublicAccounts()})
}

// AdminImportAccounts 批量导入账号。
func AdminImportAccounts(c *gin.Context) {
	var body struct {
		SessionKeys  string `json:"session_keys"`
		ProxyGroupID int64  `json:"proxy_group_id"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	// 导入默认分组：批次导入成功的账号绑定到该组。探活仍走全局代理——
	// 此时账号未入库，无法按邮箱解析 {sid}，属可接受妥协。
	if err := validateImportGroup(body.ProxyGroupID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	items := parseImportSessionKeys(body.SessionKeys)
	if len(items) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "没有可导入的 sessionKey"})
		return
	}
	h := c.Writer.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	send := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, b)
		c.Writer.Flush()
	}
	imported, failed := 0, 0
	newAccountEmails := make([]string, 0)
	records := make([]repository.ImportBatchItem, 0, len(items))
	send("progress", gin.H{"total": len(items), "completed": 0, "imported": 0, "failed": 0})
	for result := range importAccounts(items) {
		ok := result.err == ""
		if ok {
			imported++
			// 默认分组只绑定本次新建的账号：老号重导仅更新凭证/状态，
			// 分组保持不动（否则出口节点被导入动作悄悄改掉）。
			newAccountEmails = importGroupTargets(newAccountEmails, result)
		} else {
			failed++
		}
		record := repository.ImportBatchItem{ItemIndex: result.index, Email: result.email, OK: ok, Reason: result.err}
		if !ok {
			// 失败条目才落 key（修订设计：记录的失败 key 供「按批次导出」重试）。
			record.SessionKey = result.key
		}
		records = append(records, record)
		send("progress", gin.H{"total": len(items), "completed": imported + failed, "imported": imported, "failed": failed, "index": result.index, "email": result.email, "error": result.err})
	}
	// 批次留痕不是关键路径：写失败只报警，导入结果照常返回。明细不含 sessionKey。
	if _, err := repository.InsertImportBatch(&repository.ImportBatch{Total: len(items), Imported: imported, Failed: failed, ProxyGroupID: body.ProxyGroupID}, records, maxImportBatchesKept); err != nil {
		slog.Warn("[导入] 批次记录写入失败", "err", err)
	}
	if body.ProxyGroupID > 0 && len(newAccountEmails) > 0 {
		bindImportedAccounts(newAccountEmails, body.ProxyGroupID)
	}
	send("done", gin.H{"done": true, "total": len(items), "imported": imported, "failed": failed})
	slog.Info("[导入] 批量导入完成", "total", len(items), "imported", imported, "failed", failed, "new_accounts", len(newAccountEmails), "group_id", body.ProxyGroupID)
}

// maxImportBatchesKept 是导入批次记录的保留批数，写批后裁掉更旧的。
const maxImportBatchesKept = 100

// AdminListImportBatches 返回最近的导入批次记录（含明细，不含 sessionKey）。
func AdminListImportBatches(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 {
		limit = 20
	}
	c.JSON(http.StatusOK, gin.H{"batches": repository.ListImportBatches(limit)})
}

// bindImportedAccounts 把批次导入成功的账号绑定到指定分组（尽力而为，失败记日志）。
func bindImportedAccounts(emails []string, groupID int64) {
	for _, email := range emails {
		if !repository.UpdateAccount(email, func(a *repository.Account) { a.ProxyGroupID = groupID }) {
			slog.Warn("[导入] 绑定默认分组失败", "email", email, "group_id", groupID)
		}
	}
	slog.Info("[导入] 已绑定默认分组", "count", len(emails), "group_id", groupID)
}

// importGroupTargets 往绑定名单里追加本次新建的账号邮箱：仅 created 且导入成功的
// 条目入选。老号 upsert 成功但 created=false，不出现在名单里——repository 层
// UpsertAccount 本就不动分组（见其注释），这里对齐同一意图。
func importGroupTargets(emails []string, r importResult) []string {
	if r.err == "" && r.created {
		return append(emails, r.email)
	}
	return emails
}

func parseImportSessionKeys(text string) []string {
	seen := map[string]bool{}
	items := []string{}
	for _, key := range strings.Fields(text) {
		if !seen[key] {
			seen[key] = true
			items = append(items, key)
		}
	}
	return items
}

type importResult struct {
	// index 是该条目在去重后 items 里的下标：前端按同一规则切分输入，
	// 靠它把失败事件对回输入框里的具体 key（SSE 乱序，顺序不可依赖）。
	index int
	// key 只用于失败条目落批次记录（按 2026-12-17 修订设计，供事后导出重试）；
	// SSE 事件不带 key。
	email string
	err   string
	key   string
	// created 标记该条目是否新建了账号（区别于重导更新老号）：
	// 默认分组绑定只作用于新建账号。
	created bool
}

func importAccounts(items []string) <-chan importResult {
	results := make(chan importResult, len(items))
	go func() {
		defer close(results)
		var wg sync.WaitGroup
		// ponytail: 固定 10 并发，上游限流变化时再改为配置项。
		sem := make(chan struct{}, 10)
		slog.Info("[导入] 批量导入开始", "total", len(items))
		for i, key := range items {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				client := service.NewClaudeAI(key, config.Get().Proxy, key)
				info, err := client.GetUserInfo()
				if err != nil || info == nil || info.Email == "" {
					slog.Warn("[导入] 查询账号信息失败", "err", err)
					message := "查询账号信息失败"
					if err != nil && strings.Contains(err.Error(), "account_session_invalid") {
						message = "sessionKey 已失效或格式错误"
					}
					results <- importResult{index: i, err: message, key: key}
					return
				}
				now := time.Now().UTC()
				// upsert 前一刻判定存在性：老号重导（更新凭证）不得触发默认分组绑定。
				created := repository.AccountByEmail(info.Email) == nil
				if err := repository.UpsertAccount(&repository.Account{Email: info.Email, OrgUUID: info.OrgUUID, Cookies: map[string]string{"sessionKey": key}, Status: "active", SubscriptionPlan: info.SubscriptionPlan, Models: info.Models, ModelsUpdatedAt: &now}); err != nil {
					slog.Warn("[导入] 保存账号失败", "email", info.Email, "err", err)
					results <- importResult{index: i, email: info.Email, err: "保存账号失败", key: key}
					return
				}
				results <- importResult{index: i, email: info.Email, created: created}
			})
		}
		wg.Wait()
	}()
	return results
}

// AdminRefreshAccount 刷新账号。结局如实返回：被移除带原因，未发起检测（分组受限）
// 标明"跳过"，失败原因在账号的 last_error 里——此前不论成败都只回账号，前端一律提示"已更新"。
func AdminRefreshAccount(c *gin.Context) {
	var body struct {
		Email string `json:"email"`
	}
	_ = c.ShouldBindJSON(&body)
	outcome := service.RefreshAccountOutcome(strings.TrimSpace(body.Email))
	if outcome.Removed {
		c.JSON(http.StatusOK, gin.H{"removed": 1, "reason": service.ReasonSessionInvalid})
		return
	}
	if outcome.Account == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "账号不存在或缺少 sessionKey"})
		return
	}
	result := gin.H{"account": service.PublicAccountView(outcome.Account)}
	if outcome.Skipped != "" {
		result["skipped"] = outcome.Skipped
	}
	c.JSON(http.StatusOK, result)
}

func AdminGetConfig(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"config": config.Get()})
}

func AdminUpdateConfig(c *gin.Context) {
	var patch map[string]any
	_ = c.ShouldBindJSON(&patch)
	cfg := config.Update(patch)
	slog.Info("[配置] 已更新配置项", "keys", configKeys(patch))
	c.JSON(http.StatusOK, gin.H{"config": cfg})
}

func AdminDeleteAccount(c *gin.Context) {
	var body struct {
		Email string `json:"email"`
	}
	_ = c.ShouldBindJSON(&body)
	// 组名快照在删除前取：账号行删掉后组归属无从考证。
	groupName := ""
	if acct := repository.AccountByEmail(body.Email); acct != nil {
		groupName = acct.GroupName()
	}
	removed := repository.DeleteAccount(body.Email)
	if removed > 0 {
		// 审计：手动删除也要可查，与刷新自动移除共用一张事件表。
		if err := repository.InsertAccountEvent(&repository.AccountEvent{Email: body.Email, Action: "removed", Reason: "手动删除", Source: "manual", GroupName: groupName}); err != nil {
			slog.Warn("[删除] 审计写入失败", "email", body.Email, "err", err)
		}
	}
	slog.Info("[删除] 账号已删除", "email", body.Email, "removed", removed)
	c.JSON(http.StatusOK, gin.H{"removed": removed})
}

func AdminDeleteExpired(c *gin.Context) {
	removed := repository.DeleteAccountsByStatus([]string{"expired"})
	for _, acct := range removed {
		if err := repository.InsertAccountEvent(&repository.AccountEvent{Email: acct.Email, Action: "removed", Reason: "一键删除失效账号", Source: "manual", GroupName: acct.GroupName()}); err != nil {
			slog.Warn("[删除] 审计写入失败", "email", acct.Email, "err", err)
		}
	}
	slog.Info("[删除] 一键删除失效账号", "count", len(removed))
	c.JSON(http.StatusOK, gin.H{"removed": len(removed), "emails": accountEmails(removed)})
}

// accountEmails 从账号对象列表提取 email（响应体沿用 emails 字段形状）。
func accountEmails(accounts []repository.Account) []string {
	out := make([]string, 0, len(accounts))
	for _, a := range accounts {
		out = append(out, a.Email)
	}
	return out
}

// AdminListAccountEvents 返回最近的账号事件审计记录（新在前）。
func AdminListAccountEvents(c *gin.Context) {
	limit, _ := strconv.Atoi(c.Query("limit"))
	if limit <= 0 {
		limit = 200
	}
	c.JSON(http.StatusOK, gin.H{"events": repository.ListAccountEvents(limit)})
}

func AdminListKeys(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"keys": repository.ListAPIKeys()})
}

func AdminCreateKey(c *gin.Context) {
	var body struct {
		Name          string   `json:"name"`
		Key           string   `json:"key"`
		ScopeType     string   `json:"scope_type"`
		ScopeAccounts []string `json:"scope_accounts"`
		ScopePlans    []string `json:"scope_plans"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	k, err := repository.CreateAPIKey(
		strings.TrimSpace(body.Name),
		strings.TrimSpace(body.Key),
		body.ScopeType,
		body.ScopeAccounts,
		body.ScopePlans,
	)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	slog.Info("[密钥] 新建 API 密钥", "name", k.Name, "scope_type", k.ScopeType)
	c.JSON(http.StatusOK, gin.H{"key": k})
}

func AdminUpdateKey(c *gin.Context) {
	var body struct {
		ID            int64    `json:"id"`
		Name          string   `json:"name"`
		ScopeType     string   `json:"scope_type"`
		ScopeAccounts []string `json:"scope_accounts"`
		ScopePlans    []string `json:"scope_plans"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求格式错误"})
		return
	}
	k, err := repository.UpdateAPIKey(
		body.ID,
		strings.TrimSpace(body.Name),
		body.ScopeType,
		body.ScopeAccounts,
		body.ScopePlans,
	)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	slog.Info("[密钥] 更新 API 密钥", "id", k.ID, "name", k.Name, "scope_type", k.ScopeType)
	c.JSON(http.StatusOK, gin.H{"key": k})
}

func AdminDeleteKey(c *gin.Context) {
	var body struct {
		ID int64 `json:"id"`
	}
	_ = c.ShouldBindJSON(&body)
	removed := repository.DeleteAPIKey(body.ID)
	slog.Info("[密钥] 删除 API 密钥", "id", body.ID, "removed", removed)
	c.JSON(http.StatusOK, gin.H{"removed": removed})
}

func AdminListLogs(c *gin.Context) {
	limit := atoiDefault(c.Query("limit"), 50)
	offset := atoiDefault(c.Query("offset"), 0)
	filter := repository.APILogFilter{Account: c.Query("account"), APIKey: c.Query("api_key")}
	c.JSON(http.StatusOK, gin.H{
		"logs":  repository.ListAPILogs(limit, offset, filter),
		"total": repository.CountAPILogs(filter),
	})
}

func AdminGetLog(c *gin.Context) {
	id := int64(atoiDefault(c.Param("id"), 0))
	log, ok := repository.GetAPILog(id)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "日志不存在"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"log": log})
}

func AdminDeleteLogs(c *gin.Context) {
	var body struct {
		IDs  []int64 `json:"ids"`
		Keep *int    `json:"keep"`
	}
	_ = c.ShouldBindJSON(&body)
	if body.Keep != nil {
		if *body.Keep < 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "保留条数不能小于 0"})
			return
		}
		removed := repository.TrimAPILogs(*body.Keep)
		slog.Info("[日志] 清理调用日志", "keep", *body.Keep, "removed", removed)
		c.JSON(http.StatusOK, gin.H{"removed": removed})
		return
	}
	if len(body.IDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请选择要删除的日志"})
		return
	}
	removed := repository.DeleteAPILogs(body.IDs)
	slog.Info("[日志] 批量删除调用日志", "removed", removed)
	c.JSON(http.StatusOK, gin.H{"removed": removed})
}

// configKeys 只记录配置键名。
func configKeys(patch map[string]any) []string {
	keys := make([]string, 0, len(patch))
	for k := range patch {
		keys = append(keys, k)
	}
	return keys
}

// atoiDefault 解析整数。
func atoiDefault(s string, def int) int {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		return n
	}
	return def
}
