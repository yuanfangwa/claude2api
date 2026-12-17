# 批量导入失败明细 + 批次记录 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 批量导入 sessionKey 时实时展示失败明细、失败 key 一键回填重试，并把每批导入的完整结果落库供事后在「导入记录」弹窗翻查。

**Architecture:** 后端在现有 SSE progress 事件上加 `index` 字段并把逐条结果写入两张新表（AutoMigrate）；前端导入弹窗加实时失败区与回填按钮（index↔key 由前端在发送前自留的切分数组映射），账号页新增「导入记录」入口照「移除记录」弹窗先例。

**Tech Stack:** Go + gin（SSE）+ GORM/SQLite，原生 JS 单页 + i18n zh→en 字典，无前端构建链。

**Spec:** `docs/superpowers/specs/2026-12-17-import-failure-list-design.md`（含"批次记录不存原始 sessionKey"的裁定）

## Global Constraints

- 分支 `worktree-test-8789-deploy`；不动 `VERSION`/`CHANGELOG.md`（本分支惯例）。
- **任何输出不得包含 sessionKey 明文**：SSE 事件、import_batches 表、GET 响应都只有下标/邮箱/原因。
- 新增固定 UI 文案补 zh/en 词条（`web/i18n.js`）；带插值的整句配 REGEX 规则且必须排在兜底规则（如 `^已删除 (.+)$`、PHRASES 标点兜底）之前。
- Go 测试风格照 `proxy_groups_test.go`（`setupGroupTest` + 路由手动注册）；新路由在 `setupGroupTest`/`setupSubscriptionTest` 注册要同步。
- 提交信息中文 + 约定式前缀（feat/test/docs/fix）。
- 部署 8789：**重启前先 `docker logs c2a-mod-test > <文件>` 存旧日志并确认无在途请求**（12-17 部署教训）；构建带代理 build-arg、日志落文件。

## Review Focus

1. **index↔key 错位**（前后端切分/去重规则不一致 → 回填错 key）：后端用 `strings.Fields`（空白切分+去重+保序），前端必须逐字对齐并在两处注释互指 → Task 2 测试断言 progress 事件的 index 集合 == {0..n-1}，Task 5 手测回填。
2. **SSE 乱序**（10 并发返回顺序不定）：清单与记录不得依赖事件顺序 → Task 2 断言用集合/计数，不用序列。
3. **key/凭据泄漏**：Task 2 测试断言 SSE 全文与 GET 响应不含输入的 key 子串。
4. **批次裁剪**：超过 100 批时旧批次连同明细一起删 → Task 1 repository 测试（写 101 批，查最新 100，首批不存在）。
5. **批次记录不得阻塞导入**（记录是留痕不是关键路径）：写失败仅 slog.Warn → Task 2 走查 + 代码注释点名。

---

### Task 1: 批次记录仓储（两张新表）

**Files:**
- Create: `internal/repository/import_batch.go`
- Modify: `internal/repository/db.go:45`（AutoMigrate 追加两个模型）
- Test: `internal/repository/import_batch_test.go`（新建）

**Interfaces:**
- Produces（Task 2 消费）:
  - `repository.ImportBatch{ID, CreatedAt, Total, Imported, Failed int, ProxyGroupID int64}`，TableName `import_batches`
  - `repository.ImportBatchItem{ID, BatchID int64, ItemIndex int, Email, Reason string, OK bool}`，TableName `import_batch_items`
  - `repository.ImportBatchWithItems{ImportBatch; Items []ImportBatchItem}`（Items 按 item_index 升序）
  - `InsertImportBatch(b *ImportBatch, items []ImportBatchItem, keep int) (int64, error)`——单事务写批次+明细并裁剪到最近 keep 批；CreatedAt 由服务端 nowUTC() 生成
  - `ListImportBatches(limit int) []ImportBatchWithItems`——新在前；limit<=0 默认 20

- [ ] **Step 1: 写失败测试** `import_batch_test.go`（用现有仓库测试的 setup 先例，参考 `account_event_test.go` 的初始化方式）：
  - `TestInsertAndListImportBatch`：写 1 批（Total 3/Imported 2/Failed 1，items 三条：两条 OK 有邮箱、一条 !OK Email 空 Reason "查询账号信息失败"，item_index 0/1/2 乱序传入）→ `ListImportBatches(20)` 返回 1 批、计数字段一致、CreatedAt 非空、Items 按 item_index 升序、字段值一致；
  - `TestImportBatchPrune`：循环写 101 批（每批 1 条 item，keep=100）→ `ListImportBatches(200)` 恰 100 批、最旧一批（首支 ID）不在其中、其明细也无残留（按 batch_id 查数=0，直接用 `db` 不可及则经 ListImportBatches 断言每批 items 数）；
  - `TestListImportBatchesEmpty`：空库返回空切片非 nil、limit<=0 用默认 20 不报错。

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/repository/ -run TestImportBatch -v`
Expected: FAIL（ImportBatch 未定义，编译错误）

- [ ] **Step 3: 实现** `import_batch.go`（结构体与两个函数，签名照 Interfaces；裁剪实现：事务内建批 → 查第 keep 新批的 ID → 删 `id < 该ID` 的批次与 `batch_id < 该ID` 的明细；keep<=0 不裁剪）+ `db.go` AutoMigrate 追加 `&ImportBatch{}, &ImportBatchItem{}`。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/repository/ -run 'TestImportBatch|TestListImportBatchesEmpty' -v`
Expected: PASS（3 个测试全绿）

- [ ] **Step 5: Commit**

```bash
git add internal/repository/import_batch.go internal/repository/import_batch_test.go internal/repository/db.go
git commit -m "feat: 导入批次记录仓储（批次+明细+保留裁剪）"
```

### Task 2: SSE index + 落库 + 查询接口

**Files:**
- Modify: `internal/handler/admin.go`（`importResult` :96、`importAccounts` :98-133、`AdminImportAccounts` :25-72、文件末尾新 handler）、`internal/router/router.go:36` 附近
- Test: `internal/handler/import_test.go`（新建）

**Interfaces:**
- Consumes: Task 1 的 `InsertImportBatch` / `ListImportBatches`。
- Produces:
  - SSE progress 事件数据增加 `"index": int`（items 去重后下标；初始事件无 index）
  - `POST /api/accounts/import` 行为新增：批次结果在 done 前落库（写失败仅 `slog.Warn("[导入] 批次记录写入失败", ...)`，不影响响应）
  - `GET /api/import-batches?limit=` → `{"batches": [ImportBatchWithItems...]}`，limit 缺省 20
  - handler 常量 `maxImportBatchesKept = 100`

- [ ] **Step 1: 写失败测试** `import_test.go`：`setupGroupTest(t)` + 注册 `r.POST("/api/accounts/import", AdminImportAccounts)` 与 `r.GET("/api/import-batches", AdminListImportBatches)`。`TestImportStreamIndexesAndRecords`：
  - 输入 3 个互不相同的假 key（`"fake-key-甲 fake-key-乙\nfake-key-丙"`），POST 拿响应体（handler 跑完后 recorder 里有完整 SSE 文本）；
  - 解析 SSE：按 `\n\n` 切事件，取 `data:` 行 JSON；断言 progress 事件数 = 4（1 初始 + 3 条目）且**初始事件无 index、3 条目事件 index 集合 == {0,1,2}**（乱序允许）、每条目事件 `error` 非空且 `email` 为空（测试配置代理 `http://global:2` 不可达，必然全部"查询账号信息失败"）、done 事件 `failed==3 && imported==0`；
  - **泄漏断言**：SSE 全文不含 `"fake-key-` 子串；
  - 随后 GET `/api/import-batches`：恰 1 批，total==3/failed==3/imported==0，items 3 条均 `ok==false`、reason=="查询账号信息失败"、email==""、item_index 集合 {0,1,2}，GET 响应全文不含 `"fake-key-`。
  
  （说明：此测试依赖"代理不可达 → 查询必然失败"这一确定性，与既有测试 `config.Update(map[string]any{"proxy": "http://global:2"})` 一致。）

- [ ] **Step 2: 跑测试确认失败**

Run: `go test ./internal/handler/ -run TestImportStreamIndexesAndRecords -v`
Expected: FAIL（无 index 字段 / 无 import-batches 路由 404）

- [ ] **Step 3: 实现**：`importResult` 加 `index int`；`importAccounts` 改 `for i, key := range items`（wg.Go 闭包捕获 i 与 key，结果带 `index: i`）；`AdminImportAccounts` 循环里收集 `records := make([]repository.ImportBatchItem, 0, len(items))`（`{ItemIndex: result.index, Email: result.email, OK: result.err == "", Reason: result.err}`），progress 事件加 `"index": result.index`；循环后、bind 前落库（`InsertImportBatch(&repository.ImportBatch{Total: len(items), Imported: imported, Failed: failed, ProxyGroupID: body.ProxyGroupID}, records, maxImportBatchesKept)`，err 仅 Warn——注释点名"留痕不是关键路径"）；新 handler `AdminListImportBatches`（仿 `AdminListAccountEvents` :198 的 limit 解析，默认 20）；路由 `admin.GET("/import-batches", handler.AdminListImportBatches)`。

- [ ] **Step 4: 跑测试确认通过**

Run: `go test ./internal/handler/ ./internal/repository/ -v 2>&1 | tail -5`
Expected: 全绿（含既有各 handler 测试回归）

- [ ] **Step 5: Commit**

```bash
git add internal/handler/admin.go internal/handler/import_test.go internal/router/router.go
git commit -m "feat: 导入流带条目下标并落批次记录，提供导入记录查询接口"
```

### Task 3: 前端导入弹窗：实时失败清单 + 回填

**Files:**
- Modify: `web/index.html`（`#import-progress` :795 之后插失败区）、`web/app.js`（`importAccounts` :534-568 重写 + 新函数）、`web/style.css`（失败行小样式）、`web/i18n.js`
- Test: 同前例（无 JS 测试基建）：`node --check` + `go test ./web/...` + `go build`

**Interfaces:**
- Consumes: Task 2 的 SSE `index` 字段。
- Produces: `#import-failures`（容器）、`#import-failures-list`（行容器）、`#import-failures-summary`、`#btn-import-refill`、`#import-failures-hint`；模块级 `importFailedKeys` 数组；`runImportRefill()`。

- [ ] **Step 1: index.html 失败区**：`#import-progress` 之后加（默认 `hidden`）：头行（汇总 `#import-failures-summary` + 回填按钮 `#btn-import-refill`，按钮默认 `hidden`）、`#import-failures-list`、提示行 `#import-failures-hint`（默认 `hidden`，文案「全部失败可能是出口或网络问题，可把失败的 sessionKey 填回后重试。」）。

- [ ] **Step 2: app.js**：
  - 发送前：`const keys = [...new Set(text.trim().split(/\s+/).filter(Boolean))]`——注释**双向点名**"必须与后端 parseImportSessionKeys 的 strings.Fields（空白切分+去重+保序）一致，index 才能对回 key"；`importFailedKeys = []` 并重置失败区；
  - 每条 progress 事件 `error` 非空时：`importFailedKeys.push(keys[result.index])`（index 无效时 push 跳过），追加失败行——有 `email` 用「email — error」，否则「第 index+1 个 sessionKey — error」（行内容用 `esc()`/`textContent`，**不展示 key**）；
  - 流结束后 `result.failed > 0`：**不关弹窗、不清 textarea**，显示失败区（汇总 `失败 M/N`；`importFailedKeys.length > 0` 时显示回填按钮；`failed === total` 时显示提示行）；`failed === 0` 维持现状（清空、关窗、toast）；
  - `runImportRefill()`：`$("#import-keys").value = importFailedKeys.join("\n")`，重置失败区，`showMsg("已把 N 个失败的 sessionKey 填回输入框", "ok")`；按钮监听 + 打开弹窗（:2472 的 `btn-import` 监听）与重新导入时重置失败区。

- [ ] **Step 3: style.css**：失败行小样式（照 `.sub-delete-row` 的 flex 两列行思路，名抄近防撞）。

- [ ] **Step 4: i18n**：词条「把失败的 sessionKey 填回输入框」「全部失败可能是出口或网络问题，可把失败的 sessionKey 填回后重试。」等 + REGEX 整句「已把 (\d+) 个失败的 sessionKey 填回输入框」→ `Filled ${m[1]} failed sessionKey(s) back into the input`（**排在兜底规则之前**）。

- [ ] **Step 5: 验证**

Run: `node --check web/app.js && node --check web/i18n.js && go test ./web/... && go build ./...`
Expected: 全部通过

- [ ] **Step 6: Commit**

```bash
git add web/index.html web/app.js web/style.css web/i18n.js
git commit -m "feat: 导入弹窗实时失败清单与失败 sessionKey 一键回填"
```

### Task 4: 前端「导入记录」弹窗

**Files:**
- Modify: `web/index.html`（:176「移除记录」旁加按钮 + :883 移除记录弹窗后加新弹窗）、`web/app.js`（照 `openAccountEvents`/`closeAccountEvents` :1990-2012 先例）、`web/style.css`（批次卡片小样式）、`web/i18n.js`
- Test: 同 Task 3

**Interfaces:**
- Consumes: Task 2 的 `GET /api/import-batches`（`{batches: [{id, created_at, total, imported, failed, proxy_group_id, items: [{item_index, email, ok, reason}]}]}`）。
- Produces: `#btn-import-batches`、`#import-batches-mask`、`#import-batches-body`；`openImportBatches()`/`closeImportBatches()`/`renderImportBatches()`。

- [ ] **Step 1: index.html**：账号页操作区「移除记录」旁加 `<button id="btn-import-batches" class="btn">导入记录</button>`；移除记录弹窗之后加 `#import-batches-mask`（`modal modal-lg` + `events-body` 类滚动区 + 底部关闭按钮），提示行说明"每批导入的完整结果（新在前，最多 100 批）；sessionKey 不入记录"。

- [ ] **Step 2: app.js**：`openImportBatches()` 拉 `GET /api/import-batches` 渲染 `#import-batches-body`；每批一块卡片：头行 `时间 · 成功 X / 失败 Y / 共 Z · 默认分组：<组名或全局>`（组名经 `groupById()`，找不到显示 `#id`，0 → 「全局（不分组）」）；失败明细常显（行样式同 Task 3：email 或 第 N 个 — reason）；成功明细用原生 `<details><summary>成功 N 个</summary>` 折叠列出邮箱；空态「还没有导入记录」；事件绑定（按钮/mask 点击/Esc——补进全局 Esc 处理器）照移除记录弹窗模式。

- [ ] **Step 3: style.css**：批次卡片样式（分隔线 + 头行 flex + 失败行复用 Task 3 的行样式）。

- [ ] **Step 4: i18n**：词条「导入记录」「还没有导入记录」「成功」「失败」等 + REGEX「成功 (\d+) / 失败 (\d+) / 共 (\d+)」若以整句出现则配规则（排在兜底前）。

- [ ] **Step 5: 验证**

Run: `node --check web/app.js && node --check web/i18n.js && go test ./web/... && go build ./...`
Expected: 全部通过

- [ ] **Step 6: Commit**

```bash
git add web/index.html web/app.js web/style.css web/i18n.js
git commit -m "feat: 导入记录弹窗（批次详情，成功折叠/失败常显）"
```

### Task 5: 全量验证 + 构建 + 部署 8789 + 手测

**Files:** 无代码改动（compose 换镜像 tag 除外）。

- [ ] **Step 1: 全量测试**

Run: `gofmt -l internal/ | wc -l && go vet ./... && go test ./... > /tmp/full-test.log 2>&1; grep -E "^(ok|FAIL)" /tmp/full-test.log`
Expected: gofmt 0；仅 `internal/adapter` 两条 SDK 集成测试 FAIL（127.0.0.1:8787 需活实例，既有红灯），其余全 ok。

- [ ] **Step 2: 存日志**：`docker logs c2a-mod-test > /root/.claude/jobs/<job>/tmp/c2a-mod-test-logs-$(date +%s).log 2>&1`，并按上次教训确认无在途请求（最后一条 GIN/slog 行的年龄）。

- [ ] **Step 3: 构建镜像**（带代理 build-arg，输出落文件，禁用管道吞退出码；tag 例 `c2a-mod:import-failure-list`）；改 `/opt/c2a-mod-test/docker-compose.yml` image 行 + 头注释；`docker compose up -d`。

- [ ] **Step 4: 手测清单**（`http://127.0.0.1:8789`，管理密码读 `/opt/c2a-mod-test/config.yaml`；AdminAuth 走 `Authorization: Bearer <密码>`）：
  1. 用 2 个假 key + 1 个真实 key（用户提供的测试 key；没有真实 key 就全用假的）导入：失败区实时追加「第 N 个 sessionKey — 查询账号信息失败」，真实 key 成功；
  2. 完成后弹窗不关、输入框保留；点「填回」→ textarea 只剩失败的假 key；再次导入全失败 → 提示"全部失败可能是出口或网络问题"；
  3. 「导入记录」弹窗：刚才的批次在列表（时间/计数/默认分组正确），失败明细与成功邮箱与实际一致，无任何 key 片段；
  4. 英文界面：失败行/按钮/提示/记录弹窗均有英文；
  5. 回归：全成功导入走旧路径（自动关窗 + toast）；移除记录弹窗照常。
  （假 key 导入会在记录里留 2-3 条失败项属预期，报告里注明。）

- [ ] **Step 5: 整分支评审**（同前例：`review-package` + 最 capability 模型独立评审 + 一次性修复轮）→ 收尾报告（含 rulings 与 deferred minors），并确认 `git status` 干净。
