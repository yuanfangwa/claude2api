# 移除记录记录代理组 — 短设计

日期：2026-12-18 · 分支：worktree-test-8789-deploy · 部署：8789 测试实例

## 意图与为什么

移除记录（account_events）目前只有 时间/邮箱/类型/原因 四列。排查封号潮时"账号当时在哪个代理组（=哪个出口 IP 池）"是关键关联信息——防风控的核心就是账号与出口的映射。移除时账号行即将删除，组信息必须随事件落库，否则删完无从考证。

## 目标 / 非目标

- 目标：所有账号事件（removed/expired/error）记录事件发生时账号所在代理组的**组名快照**；移除记录弹窗加"代理组"列。
- 非目标：不补录存量记录（账号已删，当时组无从可靠考证）；不改组本身的生命周期。

## 方案取舍

- **选中的方案**：存组名快照（`group_name` 字符串列）。理由：组会被删除（订阅级联/批量删组）或改名，存 ID 会成孤儿、查名要二次映射且查不到；审计记录是不可变历史，快照组名自解释。
- 否决：存 group_id 前端实时映射（组删后显示断链；改名后历史失真）。
- 全局池账号（ProxyGroupID=0）写"全局"字面量；组已被删（ProxyGroupByID miss）写空串，UI 显示 "—"。

## 设计

### 数据与写入

1. `internal/repository/account_event.go`：`AccountEvent` 加 `GroupName string \`json:"group_name" gorm:"not null;default:''"\``（AutoMigrate 自动加列，SQLite ADD COLUMN 安全）。
2. `internal/service/account.go` `recordAccountEvent(email, action, reason, source, groupName string)`：签名加组名；**去重比较加 groupName**——状态类（error/expired）同 action+reason 但组名不同视为变化，写新记录（账号改组后同因失败，信息有增量）；组没变则仍去重。
3. 组名解析 helper（service 层）：`proxyGroupNameAt(groupID int64) string`：0 → "全局"；`ProxyGroupByID` 命中 → 名字；miss → ""。
4. 三个移除/状态写入点全部带组名：
   - `dispatcher.go` `removeInvalidAccountOnSessionError`：**必须先查账号拿 ProxyGroupID 再 DeleteAccount**（顺序关键）。
   - `account_refresh.go` 三处（removed/expired/error）：`account` 对象在手。
   - `admin.go` 手动删除：删前查账号；`AdminDeleteExpired`：`repository.DeleteAccountsByStatus` 改为返回 `[]Account`（删掉的账号对象，含 ProxyGroupID），handler 逐个解析组名——**改函数返回类型**，调用点仅 admin.go 一处。
5. i18n 无关（组名是用户数据不翻译；"全局"是新词条）。

### 展示

6. `web/index.html` 移除记录弹窗表头加"代理组"列；`web/app.js` `openAccountEvents` 行模板加 `<td>${esc(e.group_name || "—")}</td>`，空态 colspan 4→5。
7. `web/i18n.js`：「代理组」「全局」词条。

### 测试（TDD）

- repository：group_name round-trip（Insert→读回）。
- service：`TestAPIRemovalWritesAuditEvent` 扩展——删前账号带组，断言事件 group_name=组名；`TestRefreshAccountSkipsBlockedGroup` 场景扩展 error/expired 带组名；去重规则变异：同 email+action+reason 不同组名 → 新记录。
- handler：一键删除失效账号后事件带组名。
- RED→GREEN，全量套件绿。

## 留给实现者的

- 补录的 14 条 12-18 移除记录 group_name 为空（显示 "—"）——当时账号已删无法考证，如实留空。
- 部署按 8789 流程（存日志、查在途、带代理 build-arg、compose 改 image 行）。
