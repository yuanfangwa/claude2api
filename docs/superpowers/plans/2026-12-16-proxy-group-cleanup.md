# 托管订阅删除后的代理组清理 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 分组表支持多选批量删除与"订阅已删除"徽章；删除订阅时可连带清理名下托管分组并可立即同步，清除孤儿组残留。

**Architecture:** 后端三处小改（分组视图加订阅归属字段、批量删除接口、删订阅级联选项），前端两处 UI（分组表多选 + 删订阅弹窗升级），复用现有事务删除 `repository.DeleteProxyGroup` 与现有同步入口 `syncMihomo()`。

**Tech Stack:** Go + gin + GORM（SQLite），原生 JS 单页管理后台（web/app.js + i18n.js 双语字典），无前端构建链。

**Spec:** `docs/superpowers/specs/2026-12-16-proxy-group-cleanup-design.md`（设计文档，含方案取舍与边缘情况）

## Global Constraints

- 分支 `worktree-test-8789-deploy`（当前 worktree 即本分支）；不动 `VERSION` 与 `CHANGELOG.md`（8789 特性线惯例：不随功能发版）。
- 所有新增 UI 文案以中文为源，固定短语须在 `web/i18n.js` 字典补英文词条（zh→en 键值对）；带插值的动态句子沿用现状不做翻译。
- 代理凭证不出后端：列表响应继续只含脱敏地址（现有 `proxy_url_masked` 语义不变）。
- Go 测试风格照 `internal/handler/proxy_groups_test.go`：`setupGroupTest` + `postJSON`；新增路由必须同时在 `setupGroupTest` 注册。
- 提交信息用中文 + 约定式前缀（feat/fix/test/docs）。
- 不做（spec 非目标）：批量删除时迁移账号到指定组、批量启停、批量检测。

## Review Focus

1. **批量删除里混入已不存在的组 ID**（并发下另一请求先删了）：应跳过、计数准确、不报错 → Task 2 测试断言 `deleted` 只数存在的组。
2. **级联删组把组内账号挪回全局出口**：账号必须真的解绑（`proxy_group_id=0`）且客户端重建 → Task 3 测试断言库内状态与 `accounts_reset`。
3. **`subscription_id<=0` 的托管组**（旧迁移未认领的边缘态）不得被判为孤儿 → Task 1 测试断言其 `subscription_exists=true`；Task 4 徽章逻辑只看 `!g.subscription_exists`。
4. **选中集合跨渲染不同步**：`renderProxyGroups` 重建 DOM，勾选状态丢失或残留已删组的 ID → Task 4 实现要求（渲染前对账 `groupSel` ∩ 当前列表）+ Task 6 手测项。
5. **英文界面下新文案不翻译**：固定短语漏配词条 → Task 6 手测项（切 EN 逐一核对批量删除按钮、徽章、弹窗）。

---

### Task 1: 分组视图暴露订阅归属

**Files:**
- Modify: `internal/handler/proxy_groups.go`（`proxyGroupView` :24-45、`proxyGroupViews` :49-68、`AdminListProxyGroups` :70、`AdminCreateProxyGroup` :92、`AdminUpdateProxyGroup` :134）
- Test: `internal/handler/proxy_groups_test.go`

**Interfaces:**
- Consumes: `repository.ListSubscriptions() []repository.Subscription`（已存在）。
- Produces: handler 内辅助函数 `existingSubscriptionIDs() map[int64]bool`；视图新增字段 `subscription_id int64`、`subscription_exists bool`（`SubscriptionID<=0` 恒为 true；否则按集合判断）。Task 4/5 前端依赖这两个字段。

- [ ] **Step 1: 写失败测试** `TestGroupListViewExposesSubscription`（加在 `proxy_groups_test.go` 末尾）：用 `setupSubscriptionTest(t)`；`service.CreateSubscription("", "https://alive.example.com/x")` 建一个真订阅；建四个组并 `repository.UpsertProxyGroup`：
  - `alive`：托管组（`Note: service.MihomoNotePrefix + "香港 01"`，`SubscriptionID: view.ID`）
  - `orphan`：托管组（`SubscriptionID: 999`，订阅不存在）
  - `legacy`：托管组（`SubscriptionID: 0`）
  - `manual`：普通组（`Note: "手动"`）
  
  GET `/api/proxy-groups`，断言：alive → `subscription_id==view.ID && subscription_exists==true`；orphan → `subscription_id==999 && subscription_exists==false`；legacy 与 manual → `subscription_id==0 && subscription_exists==true`。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/handler/ -run TestGroupListViewExposesSubscription -v`
Expected: FAIL（无 `subscription_id` 字段）

- [ ] **Step 3: 实现**：`proxyGroupView` 增参 `subIDs map[int64]bool`，新增两字段（`subscription_exists: g.SubscriptionID <= 0 || subIDs[g.SubscriptionID]`）；`proxyGroupViews` 同步增参透传；新函数 `existingSubscriptionIDs()` 遍历 `repository.ListSubscriptions()` 建集合；三个调用点改传参（列表处算一次复用；create/update 处直接 `existingSubscriptionIDs()`）。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/handler/ -run 'TestGroupListView' -v`
Expected: PASS（原有 `TestGroupListViewExposesRegion`/`ExposesProbe` 也必须过）

- [ ] **Step 5: Commit**

```bash
git add internal/handler/proxy_groups.go internal/handler/proxy_groups_test.go
git commit -m "feat: 分组视图暴露订阅归属与存活状态"
```

### Task 2: 批量删除接口

**Files:**
- Modify: `internal/handler/proxy_groups.go`（新常量 + 新 handler，放在 `AdminDeleteProxyGroup` :137-153 之后）、`internal/router/router.go:46` 附近（新路由）
- Test: `internal/handler/proxy_groups_test.go`（`setupGroupTest` :38-50 注册新路由 + 新测试）

**Interfaces:**
- Produces: `POST /api/proxy-groups/batch-delete`，入参 `{ids: []int64}`，上限 `maxBatchDeleteGroups = 100`；成功 `200 {ok:true, deleted:int, accounts_reset:int}`；空列表 `400 "请先选择要删除的分组"`；超限 `400 "一次最多删除 100 个分组"`。`deleted` 只数请求时存在的组，缺失 ID 静默跳过。Task 4 前端消费该接口。

- [ ] **Step 1: 写失败测试** `TestBatchDeleteProxyGroups`：建 g1、g2 两组；建 3 个账号（2 个绑 g1，1 个绑 g2，用 `repository.UpsertAccount` + `UpdateAccount` 设 `ProxyGroupID`）。断言：
  - `postJSON(batch-delete, {ids: [g1.ID, g2.ID, 99999]})` → 200 且 `deleted==2 && accounts_reset==3`；
  - `repository.ProxyGroupByID(g1.ID)/g2.ID` 均 `!ok`；三个账号 `ProxyGroupID==0`；
  - 空列表 `{ids: []}` → 400 且含"请先选择"；101 个 ID → 400 且含"一次最多删除"。
  
  同步在 `setupGroupTest` 注册 `r.POST("/api/proxy-groups/batch-delete", AdminBatchDeleteProxyGroups)`。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/handler/ -run TestBatchDeleteProxyGroups -v`
Expected: FAIL（404，路由不存在）

- [ ] **Step 3: 实现** `AdminBatchDeleteProxyGroups`：先收全部 `repository.AccountsInGroup(id)` 的邮箱（map 去重），再逐个 `repository.DeleteProxyGroup(id)`（存在才计入 deleted，用 `ProxyGroupByID` 预判），最后 `service.InvalidateAccountClients(邮箱列表)` 一次；`slog.Info("[代理分组] 批量删除分组", ...)`。路由加到 `router.go` proxy-groups 组内。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/handler/ -run 'TestBatch|TestDeleteProxyGroup|TestUpdateAccountProxyBinding' -v`
Expected: PASS（含既有单删/绑定回归）

- [ ] **Step 5: Commit**

```bash
git add internal/handler/proxy_groups.go internal/handler/proxy_groups_test.go internal/router/router.go
git commit -m "feat: 分组支持批量删除（逐组事务、账号回全局）"
```

### Task 3: 删订阅级联清理

**Files:**
- Modify: `internal/service/subscription.go:127-140`（`DeleteSubscription` 签名与逻辑）、`internal/handler/subscriptions.go:55-70`（`AdminDeleteSubscription`）
- Test: `internal/handler/subscriptions_test.go`

**Interfaces:**
- Produces: `service.DeleteSubscription(id int64, deleteGroups bool) (marked int, deletedGroups int, err error)`；`POST /api/subscriptions/delete` 入参增可选 `delete_groups bool`（缺省 false = 现状），响应 `{ok, marked, deleted_groups, accounts_reset}`。Task 5 前端消费。改签名前先 `grep -rn "DeleteSubscription(" --include="*.go"` 确认只有 handler 与测试引用。

- [ ] **Step 1: 写失败测试** `TestDeleteSubscriptionCascade`（加在 `subscriptions_test.go`）：建订阅 A、B（`service.CreateSubscription`）；托管组 mA（`SubscriptionID: A.ID`，note 带 `service.MihomoNotePrefix`）绑 1 个账号，普通组 manual 绑 1 个账号（账号用 `repository.UpsertAccount` + `UpdateAccount`）。断言：
  - 删 A 传 `{id: A.ID, delete_groups: true}` → 200 且 `deleted_groups==1 && marked==0 && accounts_reset==1`；`ProxyGroupByID(mA.ID)` 为 `!ok`；该账号 `ProxyGroupID==0`；manual 组与其账号均不变；
  - 删 B 不传 `delete_groups` → 现状：`marked==1`，托管组保留且 `BlockedReason=="节点已从订阅移除"`（可仿照既有 `TestDeleteSubscriptionReportsMarkedGroups`）。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/handler/ -run TestDeleteSubscriptionCascade -v`
Expected: FAIL（编译错误：DeleteSubscription 单返回值）

- [ ] **Step 3: 实现**：`service.DeleteSubscription(id, deleteGroups bool)`：`deleteGroups==true` 时先遍历 `repository.ListProxyGroups()` 取 `IsManagedGroup(note) && SubscriptionID==id` 的组，逐组收集 `repository.AccountsInGroup` 邮箱并 `repository.DeleteProxyGroup(g.ID)`（失败即 `fmt.Errorf` 返回）；随后照旧删订阅行与缓存；`deleteGroups==false` 时才 `markManagedGroupsVanished`；两种路径都 `service.InvalidateAccountClients(邮箱)`（级联时非空，现状路径为空 slice 等价于现状行为）并调整 slog 字段。handler：body 加 `DeleteGroups bool \`json:"delete_groups"\``，响应加 `deleted_groups`、`accounts_reset`。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/handler/ -run 'TestDeleteSubscription|TestSubscriptionEndpoints' -v`
Expected: PASS（含既有删除回归）

- [ ] **Step 5: Commit**

```bash
git add internal/service/subscription.go internal/handler/subscriptions.go internal/handler/subscriptions_test.go
git commit -m "feat: 删除订阅可连带清理名下托管分组（账号回全局）"
```

### Task 4: 前端：分组表多选 + 批量删除 + "订阅已删除"徽章

**Files:**
- Modify: `web/index.html:359-379`（表头加勾选列、空行 colspan 8→9、块头加批量删除按钮）、`web/app.js`（`renderProxyGroups` :1406-1433、`groupStatusCell` :1458-1463、新增选中集合与批量删除函数）、`web/style.css`（仅当需要时加最小样式）、`web/i18n.js`（词条）
- Test: 无 JS 测试基建；验证 = `node --check` + `go test ./web/...`（embed）+ Task 6 手测

**Interfaces:**
- Consumes: Task 1 的 `subscription_id`/`subscription_exists`；Task 2 的 batch-delete 接口。
- Produces: 模块级 `const groupSel = new Set()`（存分组 id）；`#proxy-groups-check-all`、`#btn-group-batch-delete`、`.group-check`；函数 `updateGroupBatchState()`、`runGroupBatchDelete()`。Task 5 依赖 `groupSel` 无关，但依赖本任务建立的"渲染前对账"模式。

- [ ] **Step 1: index.html**：表头第一列加 `<th class="col-check"><input type="checkbox" id="proxy-groups-check-all" /></th>`；两处 `colspan="8"`（:375 与 app.js 空列表行）改 `9`；在 `.block-desc` 与 `.table-area` 之间加 `<div class="table-toolbar"><button id="btn-group-batch-delete" class="btn danger hidden">批量删除</button></div>`（class 名照现有按钮风格取近；若无 table-toolbar 先例就用现有块头结构，保持与"一键均分"入口风格一致）。

- [ ] **Step 2: app.js 选中集合**：`renderProxyGroups` 渲染前先对账：`for (const id of groupSel) if (!PROXY_GROUPS.some(g => g.id === id)) groupSel.delete(id)`；行模板首列加 `<td class="col-check"><input type="checkbox" class="group-check" data-id="${g.id}"${groupSel.has(g.id) ? " checked" : ""}/></td>`；序号列顺延。事件：`$("#proxy-groups-body")` 加 `change` 委托（勾选/去勾选同步 `groupSel`），`#proxy-groups-check-all` change 时全选/清空；`updateGroupBatchState()`：全选框三态（checked/indeterminate），`#btn-group-batch-delete` 按 `groupSel.size` 显隐并把按钮文案设为 `批量删除（N）`（N>0 时）。

- [ ] **Step 3: app.js 批量删除** `runGroupBatchDelete()`：收集 `groupSel`；确认框文案 `将删除选中的 ${n} 个分组：${names}。组内共 ${m} 个账号将解绑回全局出口。`（`names` = 前 5 个组名用"、"连接，超出部分以 `等 ${n} 个分组` 收尾；`m` = 各组 `account_count` 求和），`confirmDialog(..., {title: "批量删除分组", okText: "确认删除"})`；确认后 POST `/api/proxy-groups/batch-delete`，清空 `groupSel`，`await Promise.all([refreshProxiesPage(), loadAccounts()])` + `renderTable()`，toast `已删除 ${deleted} 个分组，${accounts_reset} 个账号回到全局代理`；按钮绑定点加在现有 `#btn-proxy-group-save` 等监听附近。

- [ ] **Step 4: app.js 徽章**：`groupStatusCell(g)` 的受限分支里，`g.mihomo && g.subscription_exists === false` 时徽章文字改 `订阅已删除`（title 仍为 `blocked_reason`），其余维持 `受限`。

- [ ] **Step 5: i18n 词条**：在 `web/i18n.js` 相应区块补 `"批量删除"`（先 grep 是否已有）、`"订阅已删除"`、`"批量删除分组"` 等固定短语的英文。

- [ ] **Step 6: 验证**

Run: `node --check web/app.js && go test ./web/... && go build ./...`
Expected: 全部通过

- [ ] **Step 7: Commit**

```bash
git add web/index.html web/app.js web/style.css web/i18n.js
git commit -m "feat: 分组表多选批量删除与订阅已删除徽章"
```

### Task 5: 前端：删订阅弹窗升级（列受影响组 + 连组删除 + 立即同步）

**Files:**
- Modify: `web/index.html`（新弹窗，仿 `#batch-group-mask` :920 的 mask/modal 结构）、`web/app.js`（`deleteSubscription` :1583-1601 重写 + 新函数）、`web/i18n.js`
- Test: 同 Task 4（无 JS 测试基建）

**Interfaces:**
- Consumes: Task 3 的 `delete_groups` 参数与响应字段；现有 `subscriptionLabel()` :1508、`syncMihomo()` :1639 附近、`PROXY_GROUPS` 缓存。
- Produces: 弹窗 `#sub-delete-mask` 及内部元素 `#sub-delete-groups`（组列表容器）、`#sub-delete-cascade`（连组删除勾选）、`#sub-delete-sync`（立即同步勾选）、`#btn-sub-delete-run`、`#btn-sub-delete-cancel`、`#sub-delete-close`；`deleteSubscription(id)` 改为打开该弹窗。

- [ ] **Step 1: index.html 新弹窗**：结构与既有弹窗一致（mask + modal + 标题 + 内容区 + 底部按钮）；文案元素：标题 `删除订阅`、简介行 `#sub-delete-intro`、组列表 `#sub-delete-groups`、提示行 `#sub-delete-warn`、两个勾选框（label 文案见 Step 3）、底部 `取消` + `#btn-sub-delete-run`（文字 `确认删除`）。

- [ ] **Step 2: app.js 打开逻辑**：`deleteSubscription(id)` 改为 `openSubDeleteModal(id)`：先 `await loadProxyGroups()` 保缓存新鲜；`target` 取自 `SUBSCRIPTIONS`；`affected = PROXY_GROUPS.filter(g => g.mihomo && Number(g.subscription_id) === Number(id))`；列表逐行渲 `${组名}（${account_count} 个账号）`；无组时列表区显示 `该订阅名下没有托管分组` 且 cascade 勾选禁用；有组时 `#sub-delete-cascade` 默认勾选；`#sub-delete-sync` 默认勾选。intro 文案 `确认删除${subscriptionLabel(target)}？`。

- [ ] **Step 3: app.js 联动与执行**：cascade 或 sync 勾选变化时更新 `#sub-delete-warn`：cascade 勾选 → `将连带删除 ${affected.length} 个托管分组，${账号合计} 个账号回到全局代理`；未勾选且有组 → `它的托管分组会保留并标记受限，账号绑定不变`。`runSubDelete()`：POST `/api/subscriptions/delete` `{id, delete_groups: cascadeChecked}` → 关弹窗 → `editingSubId` 清理（照旧）→ 若 `#sub-delete-sync` 勾选则 `await syncMihomo()`（其内部已含 warnings 渲染与地区刷新排程；失败时 toast 错误但不回滚删除）→ `await Promise.all([loadMihomoStatus(), loadProxyGroups(), loadAccounts()])` + `renderProxyGroups()` + `renderTable()` + `renderSubscriptionForm()` → toast：cascade ? `已删除订阅，连带删除 ${deleted_groups} 个分组${accounts_reset ? `，${accounts_reset} 个账号回到全局代理` : ""}` : 现有 marked 文案。事件绑定（按钮、mask 点击、Esc——补进 :2566 的全局 Esc 处理器）照既有弹窗模式。

- [ ] **Step 4: i18n 词条**：`"连托管分组一起删除（组内账号回到全局代理）"`、`"删除后立即同步剩余订阅，清掉残留的节点与端口"`、`"该订阅名下没有托管分组"`、`"删除订阅"`（先 grep 是否已有）等。

- [ ] **Step 5: 验证**

Run: `node --check web/app.js && go test ./web/... && go build ./...`
Expected: 全部通过

- [ ] **Step 6: Commit**

```bash
git add web/index.html web/app.js web/i18n.js
git commit -m "feat: 删订阅弹窗列出受影响托管分组，支持连组删除与立即同步"
```

### Task 6: 全量验证 + 构建镜像 + 部署 8789

**Files:** 无代码改动；产出 = 已部署的测试实例与验证记录。

**Interfaces:**
- Consumes: 前五个任务的全部提交；8789 实例由 `/opt/c2a-mod-test/docker-compose.yml` 管理（image 行 `c2a-mod:effort-proxy-groups`）。

- [ ] **Step 1: 全量测试**

Run: `gofmt -l internal/ | wc -l && go vet ./... && go test ./...`
Expected: gofmt 无输出；vet 与测试全绿（mihomo/订阅测试不依赖外网）。

- [ ] **Step 2: 构建镜像**（build 容器不走 TUN，必须带代理 build-arg；输出重定向到文件，禁用管道 tail 以免吞掉退出码）

```bash
mkdir -p /root/.claude/jobs/8aebb605/tmp
docker build -t c2a-mod:proxy-group-cleanup \
  --build-arg HTTP_PROXY=http://172.17.0.1:10808 --build-arg HTTPS_PROXY=http://172.17.0.1:10808 \
  --build-arg http_proxy=http://172.17.0.1:10808 --build-arg https_proxy=http://172.17.0.1:10808 \
  . > /root/.claude/jobs/8aebb605/tmp/build-proxy-group-cleanup.log 2>&1
echo "exit=$?"; tail -5 /root/.claude/jobs/8aebb605/tmp/build-proxy-group-cleanup.log
```
Expected: exit=0

- [ ] **Step 3: 部署**：改 `/opt/c2a-mod-test/docker-compose.yml` 的 `image:` 行为 `c2a-mod:proxy-group-cleanup`（顺带把文件头注释的镜像名更新），然后 `cd /opt/c2a-mod-test && docker compose up -d`。注意：会短暂中断 8789（mihomo 随容器重启，账号预热重新付费，属测试实例可接受范围）。

- [ ] **Step 4: 手测清单**（`http://127.0.0.1:8789`，管理密码在 `/opt/c2a-mod-test/config.yaml`）：
  1. 分组表出现勾选列；勾选后批量删除按钮出现并带数量，全选框三态正确；
  2. 批量删除确认框列出组名与账号数，执行后组消失、账号回全局、toast 计数正确；
  3. 删一个测试订阅：弹窗列出名下托管组，勾选连组删除 + 立即同步，执行后组被删、mihomo 配置残留被同步清掉（托管面板端口数下降）；
  4. 孤儿组（若有存量）显示「订阅已删除」徽章；旧迁移未认领组（subscription_id=0）不误标；
  5. 切英文：批量删除按钮、徽章、弹窗固定文案均有英文；
  6. 常规回归：单组删除、一键均分、批量改组、同步订阅照常工作。

- [ ] **Step 5: 收尾报告**：确认 `git log --oneline` 提交完整、`git status` 干净；向用户报告部署结果与手测结论（分支惯例不推远端）。
