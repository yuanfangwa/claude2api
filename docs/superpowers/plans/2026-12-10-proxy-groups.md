# 账号出口分组（proxy groups）实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 给号池账号引入"出口分组"——账号归属组、组绑代理 URL，API 出站按组代理发出，管理界面含组 CRUD、账号改组、一键均分。

**Architecture:** 新增 `proxy_groups` 表与 `accounts.proxy_group_id` 列；`ResolveAccountProxy(email, groupID)` 在 service 层解析账号代理串（`{sid}` 替换、脏状态回退全局+WARN）；dispatcher 的 clientFor 与 RefreshAccount 改传解析结果；handler 照抄 keys 模式提供组 CRUD/均分/账号改组接口（URL 脱敏语义）；前端新增分组管理页与账号表格"分组"列。

**Tech Stack:** Go (gin + gorm + SQLite + bogdanfinn/tls-client)、原生 JS（无构建步骤）、go test。

**Spec:** `docs/superpowers/specs/2026-12-10-proxy-groups-design.md`（含审查决策记录，计划以该文档为准绳）

## Global Constraints

- 基点分支 worktree-deploy-sort（28f5367）；全部改动只在本 worktree（proxy-groups）。
- 凭证不泄漏：日志与 API 响应不得含代理 URL 的 userinfo 密码（`MaskProxyURL` 唯一出口）。
- 代理失败不回退直连/全局；唯一允许的回退是"脏绑定/空 URL"数据异常（回退全局 + WARN，正常流程不可达）。
- `UpsertAccount` 的 `DoUpdates` 列表不得加入 `proxy_group_id`；`RefreshAccount` 不得触碰该字段（绑定一经设置永不被动冲掉）。
- 镜像站 `internal/service/proxy.go`、`internal/handler/proxy.go` 本期不动。
- 时间字段沿用仓库惯例 `time.Now().UTC().Format("2006-01-02T15:04:15Z")`（见 repository/db.go `nowUTC`）。
- 提交规范：`feat:`/`test:`/`chore:` 小步提交；每个任务测试绿了才提交。

## Review Focus

1. **脱敏串被原样提交回 update**：用户编辑组未改 URL，前端回传 `socks5://user:***@host:port`——不得当新 URL 保存（会写坏真实凭证）。→ Task 5 测试 `TestUpdateGroupMaskedURLNoOp`。
2. **删组后绑定残留**：删组必须同事务解绑组内账号，否则产生脏绑定（运行时回退全局但仍是数据缺陷）。→ Task 1 测试 `TestDeleteProxyGroupUnbindsAccounts`。
3. **无启用组/容量全满时均分**：必须全部账号留未分组且不报错，返回明细标注。→ Task 5 测试 `TestDistributeNoCapacity`。
4. **刷新与导入不冲掉绑定**：`UpsertAccount` 重复导入、`RefreshAccount` 回写后 `ProxyGroupID` 保持原值。→ Task 2 测试 `TestProxyGroupIDSurvivesUpsertAndRefresh`。
5. **`{sid}` 替换稳定性**：同账号永远同 sid；组 URL 无占位符时原样返回。→ Task 3 测试 `TestResolveAccountProxy`。

---

### Task 1: ProxyGroup repository 层

**Files:**
- Create: `internal/repository/proxy_group.go`
- Create: `internal/repository/proxy_group_test.go`
- Create: `migrations/20261210_add_proxy_groups.sql`

**Interfaces:**
- Produces:
  - `type ProxyGroup struct { ID int64; Name string; ProxyURL string; Enabled bool; Note string; CreatedAt string }`（gorm 表名 `proxy_groups`；`ProxyGroup` 结构体含 `TableName() string` 方法返回 "proxy_groups"）
  - `ListProxyGroups() []ProxyGroup`（按 ID 升序）
  - `ProxyGroupByID(id int64) (ProxyGroup, bool)`
  - `UpsertProxyGroup(g *ProxyGroup) error`（ID==0 插入并回填 ID；否则更新 Name/ProxyURL/Enabled/Note；插入时填 CreatedAt）
  - `DeleteProxyGroup(id int64) error`（单事务：`UPDATE accounts SET proxy_group_id=0 WHERE proxy_group_id=?` 再删组）
  - `CountAccountsByGroup() map[int64]int`
  - `NormalizeProxyGroup(name, proxyURL string) error`：name 去空格非空；proxyURL 去空格非空、scheme ∈ {http, https, socks4, socks4a, socks5, socks5h}（用 `net/url.Parse` 取 scheme 且 host 非空）；`{sid}` 占位符最多出现一次且拼写精确
- Consumes: `repository/db.go` 的全局 `db` 与 `nowUTC()`（包内可见）

- [ ] **Step 1: 写失败测试** `proxy_group_test.go`：`TestNormalizeProxyGroup`（合法 socks5 带 `{sid}`、合法 http 无占位符、空 name、空 URL、坏 scheme `ftp://`、host 缺失 `socks5://`、双 `{sid}`、错拼 `{SID}` 各一例）；`TestProxyGroupCRUD`（插入回填 ID→List 有序→Update 改字段→Delete）；`TestDeleteProxyGroupUnbindsAccounts`（先插组+两个绑定该组的账号→DeleteProxyGroup→账号 proxy_group_id==0 且组消失）
- [ ] **Step 2:** `go test ./internal/repository/ -run 'ProxyGroup' -v` 期望 FAIL（未定义）
- [ ] **Step 3:** 实现 `proxy_group.go`（DeleteProxyGroup 用 `db.Transaction`；NormalizeProxyGroup 用 `url.Parse` + `strings.Count(s, "{sid}")`）
- [ ] **Step 4:** 同 Step 2 命令期望 PASS；`go build ./...` 干净
- [ ] **Step 5:** 提交 `feat: 出口分组 repository 层与校验`（含 migration SQL：建表 + `ALTER TABLE accounts ADD COLUMN proxy_group_id INTEGER NOT NULL DEFAULT 0`，格式参照 `migrations/20261208_add_apikey_scope.sql` 的 BEGIN IMMEDIATE/COMMIT——注意 CREATE TABLE 放 BEGIN 外或确认 SQLite 版本支持事务内 DDL，最稳妥是整段不用事务包裹，与 20261029_add_account_plan.sql 同风格）

### Task 2: Account 字段与视图

**Files:**
- Modify: `internal/repository/account.go`（Account 结构体 + 新增 `AccountsInGroup(groupID int64) []string` 返回组内 email 列表）
- Modify: `internal/service/account.go`（PublicAccount/PublicAccountView 加 ProxyGroupID）
- Test: `internal/repository/account_test.go`（已有则追加）

**Interfaces:**
- Produces:
  - `Account.ProxyGroupID int64` json tag `proxy_group_id`（不加 gorm tag，列名默认）
  - `PublicAccount.ProxyGroupID int64` `json:"proxy_group_id"`；`PublicAccountView` 映射之
  - `AccountsInGroup(groupID int64) []string`
- Consumes: Task 1 的表

- [ ] **Step 1: 写失败测试** `TestProxyGroupIDSurvivesUpsertAndRefresh`：插入绑定组=5 的账号 → `UpsertAccount` 同邮箱重导（DoUpdates 不含该列）→ `AccountByEmail` 的 ProxyGroupID 仍为 5；`UpdateAccount` mutate 改 Status 后仍为 5。`TestAccountsInGroup` 两账号一组一账号散
- [ ] **Step 2:** `go test ./internal/repository/ -run 'ProxyGroupID|AccountsInGroup' -v` FAIL
- [ ] **Step 3:** 加字段（`DoUpdates` 列表确认不含 proxy_group_id）+ PublicAccount/View 映射（service/account.go 同步加字段与映射）
- [ ] **Step 4:** PASS；`go build ./...` 干净（service 视图改动若破坏其他编译点则顺手修）
- [ ] **Step 5:** 提交 `feat: 账号出口分组字段与视图`

### Task 3: 代理解析与脱敏（service 层）

**Files:**
- Create: `internal/service/proxy_resolution.go`
- Test: `internal/service/proxy_resolution_test.go`

**Interfaces:**
- Consumes: Task 1 `repository.ProxyGroupByID/ListProxyGroups`；`config.Get().Proxy`；`repository.AccountByEmail`
- Produces:
  - `ResolveAccountProxy(email string, groupID int64) string`：groupID==0 → `config.Get().Proxy`；组不存在或 ProxyURL 为空 → 全局 + `slog.Warn("[代理分组] 分组数据异常，回退全局代理", "email", email, "group_id", groupID)`；否则取 URL，含 `{sid}` 时替换为 `hex(sha256(email))[:12]`；返回值绝不带原始凭证以外的变化（不脱敏）
  - `MaskProxyURL(raw string) string`：解析 URL，有 userinfo 时密码段替换 `***`（`socks5://user:pass@h:p` → `socks5://user:***@h:p`）；解析失败或无 userinfo 原样返回
  - `InvalidateAccountClients(emails []string)`：循环调用 `invalidateCachedClient`（导出包装，供 handler 用）
- 测试注意：config 全局代理通过测试内 config 设置或留空均可（断言相对行为）

- [ ] **Step 1: 写失败测试**：`TestResolveAccountProxy`（未分组回退全局；{sid} 同账号两次调用结果一致且 ≠ 原 URL、不同账号结果不同；无 {sid} 组原样返回；脏绑定回退全局）；`TestMaskProxyURL`（带密码脱敏、带 user 无密码原样、无 userinfo 原样、坏 URL 原样）
- [ ] **Step 2:** `go test ./internal/service/ -run 'ResolveAccountProxy|MaskProxyURL' -v` FAIL
- [ ] **Step 3:** 实现（sha256 用 `crypto/sha256` + `encoding/hex`）
- [ ] **Step 4:** PASS；`go build ./...`
- [ ] **Step 5:** 提交 `feat: 账号代理解析与 URL 脱敏`

### Task 4: 出站链路接入

**Files:**
- Modify: `internal/service/dispatcher.go:145`（`clientFor(acct, s.Proxy)` → `clientFor(acct, ResolveAccountProxy(acct.Email, acct.ProxyGroupID))`）
- Modify: `internal/service/account.go:91`（RefreshAccount 的 `NewClaudeAI(sessionKey, config.Get().Proxy, email)` → `NewClaudeAI(sessionKey, ResolveAccountProxy(account.Email, account.ProxyGroupID), email)`）
- Test: `internal/service/dispatcher_test.go`（追加）

**Interfaces:**
- Consumes: Task 3 `ResolveAccountProxy`；Task 2 字段
- Produces: 行为变更无新签名（调度与刷新按账号代理出站）

- [ ] **Step 1: 写失败测试** `TestClientForUsesAccountProxy`：构造两个账号（A 分组到 socks5://127.0.0.1:1 组、B 未分组）+ config 全局代理设为 http://127.0.0.1:2 → 断言 clientFor(A) 的 client.proxy == 解析组值、clientFor(B) == 全局值（复用现有 dispatcher_test 对 accountClient.proxy 字段的断言风格；若现有测试直接查缓存 map，照做）
- [ ] **Step 2:** FAIL
- [ ] **Step 3:** 改两处调用（session_rotation.go 经 claude.go 闭包继承，确认无需改）
- [ ] **Step 4:** PASS；`go test ./internal/service/ ./internal/handler/ ./internal/repository/` 全绿（旧测试若因签名外行为破坏则修测试前提不修断言意图）
- [ ] **Step 5:** 提交 `feat: 调度与刷新按账号出口分组代理出站`

### Task 5: Admin handler 与路由

**Files:**
- Modify: `internal/handler/admin.go`（新增 ProxyGroup handler 族 + AdminUpdateAccountProxy）
- Modify: `internal/router/router.go`（注册 6 条路由）
- Test: `internal/handler/proxy_groups_test.go`（新建，参照 keys_test.go 的 httptest 风格）

**Interfaces:**
- Consumes: Task 1-3 全部；keys 的 handler 模式（admin.go:190 AdminUpdateKey 先例）
- Produces（HTTP 契约，前端 Task 7 依赖）:
  - `GET /api/proxy-groups` → `{"groups":[{id,name,proxy_url_masked,enabled,note,created_at,account_count}]}`（**响应不含原始 proxy_url**）
  - `POST /api/proxy-groups/create` body `{name,proxy_url,note,enabled}`；校验失败 400 中文错误
  - `POST /api/proxy-groups/update` body 同上 + `id`；`proxy_url` 为空串或 == `MaskProxyURL(现值)` → 保留现值；否则为新值（过 Normalize）；真实 URL 变更 → 对 `AccountsInGroup(id)` 逐个 `service.InvalidateAccountClients`
  - `POST /api/proxy-groups/delete` body `{id}` → 解绑+删组 + 失效组内（原组）账号客户端
  - `POST /api/proxy-groups/distribute` body `{max_per_group}`（1..50，越界 400）→ 未分组账号（`ProxyGroupID==0` 全部，不筛状态）轮询分配到 enabled 组，容量 = N − 组内现有总数；容量不足溢出留未分组。响应 `{"groups":[{id,name,existing,assigned}], "unassigned":[emails]}`
  - `POST /api/accounts/update` body `{email,proxy_group_id}`（0=解绑）→ 组存在性校验；成功后失效该账号客户端
  - `POST /accounts/import` body 增加可选 `proxy_group_id`：提供时校验组存在（不存在 400）；批次导入成功（Upsert 完成）的账号逐个 `UpdateAccount` 绑定该组。导入探活（admin.go:88）仍用全局代理（账号未入库无法解析 `{sid}`，属可接受妥协，记录在代码注释）

- [ ] **Step 1: 写失败测试**（httptest，参照 keys_test.go 的鉴权绕过方式）：`TestCreateGroupValidation`（空 URL 400、坏 scheme 400、合法 200 且 GET 不含明文凭证含 masked）；`TestUpdateGroupMaskedURLNoOp`（create socks5://u:realpass@h:1 → update 提交 masked 值 → GET 的 masked 仍是 u:***@h:1 且内部真实值不变——通过再 update 提交新 URL 后 masked 变化间接验证）；`TestUpdateGroupURLChangeInvalidates`（组改 URL 后对应账号缓存客户端被重建——断言 service 缓存 map 中该 email 的 client.proxy 为新解析值，参照 dispatcher_test 取缓存的方式）；`TestDistribute`（3 账号 2 组 N=1 → 每组 1 个 1 个未分；N=2 → 全分完；0 启用组 → 全部 unassigned 无错误）；`TestUpdateAccountProxyBinding`（绑定/解绑 0）；`TestImportBindsGroup`（带 proxy_group_id 导入 1 个测试 key（mock GetUserInfo 或用现有测试探活绕过方式）→ 账号 ProxyGroupID==组 ID；不带则 0；不存在的组 ID → 400）
- [ ] **Step 2:** `go test ./internal/handler/ -run 'Group|Distribute|AccountProxy' -v` FAIL
- [ ] **Step 3:** 实现 handler + 路由（错误返回格式照抄 keys：`c.JSON(400, gin.H{"error": "..."})` 或仓库实际惯例）
- [ ] **Step 4:** PASS；`go test ./...` 全绿（adapter 集成测试两例 connection refused 为预置环境失败，排除）
- [ ] **Step 5:** 提交 `feat: 出口分组管理接口与账号改组`

### Task 6: 前端（并行执行，可由子代理承担）

**Files:**
- Modify: `web/index.html`、`web/app.js`、`web/i18n.js`、`web/style.css`

**Interfaces:**
- Consumes: Task 5 的 HTTP 契约（唯一依据，前端不依赖后端代码存在）
- Produces: 管理界面完整功能

- [ ] **Step 1: 代理分组管理页**：侧栏加"代理分组"入口（参照"密钥管理" `page-keys` 的 section/nav 结构）+ `page-proxies`：组表格（# / 名称 / 代理 / 账号数 / 状态 / 备注 / 操作），空态 colspan=7；"新建分组"按钮；行操作"编辑/删除"（删除确认框文案含当前绑定账号数）
- [ ] **Step 2: 组编辑弹窗**（新建与编辑共用 `#proxy-group-mask`，仿 `#key-edit-mask` 模式）：字段 名称 / 代理地址（textarea 或 input，placeholder `socks5://user:pass@host:port，支持 {sid} 占位符`） / 备注 / 启用开关；**编辑模式代理地址留空 = 不修改**（placeholder 与表单文案明确提示）；提交对应 create/update；成功后刷新列表
- [ ] **Step 3: 一键均分**：分组页头部"一键均分"按钮 → 小弹窗输入每组上限（默认 4，提示 1-50）→ 调 distribute → 结果弹窗逐组展示"组名：新分 X 个（原有 Y 个）"与未分配账号清单
- [ ] **Step 4: 账号表格**：`thead#acc-head` 加"分组"列（表头 + 三处 colspan 10→11：index.html 一处、app.js 两处——**日志表另有三处 colspan=10 绝不能动**）；`renderTable()` 单元格显示组名徽章（复用 `account-plan` 类样式；未分组显示"全局"；组禁用时徽章加禁用样式类如 `account-plan.disabled`）；前端用 groups 列表做 id→名称映射（页面加载时与操作后拉取）
- [ ] **Step 5: 账号改组**：操作列加"改组"按钮 → 小弹窗下拉（全局=0 + 各组）→ POST `/api/accounts/update` → 刷新账号列表
- [ ] **Step 6: 详情弹窗与导入**：`openDetail` rows 加 `["出口分组", 组名或"全局"]`；导入弹窗加"默认分组"下拉（默认"不绑定"），importAccounts 的 payload 加 `proxy_group_id`（后端 Task 5 已实现消费：批次导入成功即绑定）
- [ ] **Step 7: i18n**：app.js/index.html 所有新中文文案在 i18n.js EXACT 表补英文条目（参照 2583cca 对 scope 文案的做法）；ATTRS 覆盖新 placeholder/title
- [ ] **Step 8: 验证与提交**：`node -e "new Function(require('fs').readFileSync('web/app.js','utf8'))"` 之类的语法自检（或浏览器打开）；提交 `feat: 出口分组管理界面`

### Task 7: 收尾集成与验证

**Files:** 无新改动（集成验证）

- [ ] **Step 1:** `go build ./... && go vet ./...` 干净
- [ ] **Step 2:** `go test ./...` 全绿（排除 sdk_integration_test 两例预置环境失败）
- [ ] **Step 3:** 前后端契约走查：前端每个 fetch 的路径/字段与 Task 5 契约逐一对照（重点 masked URL 的 update 语义、distribute 响应形状）
- [ ] **Step 4:** 构建镜像 `c2a-mod:proxy-groups`（proxy build-args 四件套，日志写文件，验证 BUILD_EXIT=0）——**不部署、不合并**
- [ ] **Step 5:** 提交（如有零星修复）并 `git push origin worktree-proxy-groups`

## 执行方式（用户已指定）

并行：Task 6（前端）派子代理按本契约执行；Task 1-5 由主会话顺序 TDD 实施（文件重叠少但 service/handler 接口依序依赖）。Task 7 收尾由主会话完成。全程不合并回 main/部署线、不触碰 8788/8789 实例。
