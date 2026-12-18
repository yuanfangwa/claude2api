# 调用日志账号过滤 + 移除记录代理组 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 调用日志页按账号（含已移除账号）过滤；账号事件审计记录事件时的代理组名快照并在移除记录弹窗展示。

**Architecture:** 两个独立小功能共用一批执行。日志过滤 = repository 加 account 精确过滤 + distinct 账号端点 + 前端 TomSelect 联动；组名快照 = AccountEvent 加 `group_name` 列、`Account.GroupName()` 单一解析来源、三路移除/状态写入点带组名、弹窗加列。

**Tech Stack:** Go + gin v1.10.0 + GORM/SQLite；原生 JS 单页管理后台（无构建链）+ TomSelect；i18n.js zh→en 字典。

**Spec:**
- `docs/superpowers/specs/2026-12-18-log-account-filter-design.md`
- `docs/superpowers/specs/2026-12-18-event-group-name-design.md`

## Global Constraints

- account 过滤是**精确匹配**（`WHERE account = ?`），不做 LIKE。
- 账号下拉数据源 = api_logs 的 distinct account（**含已移除账号**），不是当前账号池。
- group_name 存**组名快照**，不存 group_id；`ProxyGroupID == 0` 写字面量 `"全局"`；组已删（ProxyGroupByID miss）写空串，UI 显示 `—`。
- 存量事件记录（含 12-18 补录的 14 条）不补组名。
- i18n：组名是用户数据不翻译；新 UI 文案（「代理组」「全局」「账号」「全部账号」）补 zh→en 词条；整句 REGEX 规则必须排在兜底规则（`^已删除 (.+)$`、PHRASES 标点兜底）之前。
- TomSelect：项目统一初始化已带 `maxOptions: null`；**动态填充已初始化的 select 必须走 tomselect options API**（`clearOptions`/`addOptions`/`setValue`，先例 `fillGroupSelect` app.js:1441），不能直接改 innerHTML 了事。
- gin v1.10.0：`GET /logs/accounts`（静态段）与 `GET /logs/:id` 可共存，静态优先——路由注册顺序无所谓，但要有测试钉住。
- 部署 8789 流程（Global）：先 `docker logs c2a-mod-test > <文件>` 存旧日志并确认无在途请求；构建带 `--build-arg HTTP_PROXY=http://172.17.0.1:10808 HTTPS_PROXY=… GOPROXY=https://goproxy.cn,direct` 输出落文件；compose 改 image 行 + 头注释；`docker compose -f /opt/c2a-mod-test/docker-compose.yml up -d`。

## Review Focus

规格隐含、任务测试不直接覆盖、最容易咬到使用者的输入/条件：

1. **已移除账号的历史日志可查**：账号被移除后其调用日志仍在，下拉必须仍列出它——Task 1 handler 测试用「先插日志再删账号」数据钉住（数据上等价：distinct 只看 api_logs；手测复核）。
2. **过滤后统计与分页联动**：选中账号后「共 N 次调用」和页码必须是过滤后的 total，否则翻页错乱——Task 1 的 handler 测试断言 total；Task 2 手测翻页。
3. **空 account 参数行为不变**：不传 `account`（或空串）时查询结果与现状逐字节一致——Task 1 测试断言不带参的列表等于全量列表。
4. **删除前取组的顺序**：`removeInvalidAccountOnSessionError` 先查账号再删——若顺序颠倒 group_name 恒为空，Task 3 测试断言非空即证明顺序正确。
5. **改组后同因失败的审计增量**：账号从组 A 改到组 B 后同样原因失败应产生新事件（组名不同 = 信息增量），组没变则仍去重——Task 3 去重变异测试钉住。
6. **存量空组名显示**：旧记录与补录记录 group_name 为空，弹窗显示 `—` 而非「全局」——Task 4 手测（写入侧已区分：`"全局"` 是字面量，空串才是缺失）。

---

### Task 1: 日志账号过滤 — repository + handler + 路由

**Files:**
- Modify: `internal/repository/apilog.go`
- Modify: `internal/handler/admin.go:307-315`（AdminListLogs）
- Modify: `internal/router/router.go:65`（admin.GET("/logs") 附近加一行）
- Create: `internal/repository/apilog_filter_test.go`
- Modify: `internal/handler/admin_logs_test.go`（新建，若与既有测试文件重名则并入 `account_events_test.go` 同目录新文件）

**Interfaces:**
- Consumes: 既有 `ListAPILogs(limit, offset int) []APILog`、`CountAPILogs() int`、`setupGroupTest(t)`、`getJSON(t, r, path)`。
- Produces:
  - `type APILogAccountCount struct { Account string \`json:"account"\`; Count int \`json:"count"\` }`
  - `ListAPILogs(limit, offset int, account string) []APILog`
  - `CountAPILogs(account string) int`
  - `DistinctAPILogAccounts() []APILogAccountCount`
  - `GET /api/logs?limit=&offset=&account=`；`GET /api/logs/accounts` → `{"accounts": [{"account": "...", "count": N}]}`

- [ ] **Step 1: 写失败测试（repository）**

```go
// apilog_filter_test.go
func TestListAPILogsFilterByAccount(t *testing.T) {
    setupSyncTest(t)
    insertLog := func(account, model string) {
        t.Helper()
        if err := repository.InsertAPILog(&repository.APILog{Account: account, Model: model, Endpoint: "/v1/chat/completions"}); err != nil {
            t.Fatal(err)
        }
    }
    insertLog("a@x.com", "m1")
    insertLog("a@x.com", "m2")
    insertLog("b@x.com", "m1")

    got := repository.ListAPILogs(50, 0, "a@x.com")
    if len(got) != 2 {
        t.Fatalf("应只返回 a@x.com 的 2 条，得到 %d", len(got))
    }
    for _, l := range got {
        if l.Account != "a@x.com" {
            t.Fatalf("过滤失效：混入 %s", l.Account)
        }
    }
    if n := repository.CountAPILogs("a@x.com"); n != 2 {
        t.Fatalf("过滤后 total 应为 2，得到 %d", n)
    }
    if n := repository.CountAPILogs(""); n < 3 {
        t.Fatalf("空 account 应不过滤（≥3），得到 %d", n)
    }
    if all := repository.ListAPILogs(50, 0, ""); len(all) < 3 {
        t.Fatalf("空 account 列表应不过滤，得到 %d 条", len(all))
    }
    if got := repository.ListAPILogs(50, 0, "missing@x.com"); len(got) != 0 {
        t.Fatalf("不存在账号应返回 0 条，得到 %d", len(got))
    }
}

func TestDistinctAPILogAccounts(t *testing.T) {
    setupSyncTest(t)
    // a×3、b×1、空串账号（历史脏数据）×1
    for i := 0; i < 3; i++ {
        mustInsertLog(t, "a@x.com")
    }
    mustInsertLog(t, "b@x.com")
    mustInsertLog(t, "")

    got := repository.DistinctAPILogAccounts()
    if len(got) != 3 {
        t.Fatalf("distinct 账号应为 3（含空串账号），得到 %d: %+v", len(got), got)
    }
    if got[0].Account != "a@x.com" || got[0].Count != 3 {
        t.Fatalf("按条数降序，首位应为 a@x.com(3)，得到 %+v", got[0])
    }
}
```

（`mustInsertLog` 为本文件内小 helper：InsertAPILog 失败即 t.Fatal。）

- [ ] **Step 2: 跑测试确认 RED**

Run: `go test ./internal/repository/ -run 'TestListAPILogsFilterByAccount|TestDistinctAPILogAccounts' -v`
Expected: FAIL — `ListAPILogs` 参数个数不符 / `DistinctAPILogAccounts` undefined（编译失败即功能缺失）。

- [ ] **Step 3: 实现 repository（apilog.go）**

- `APILogAccountCount` 结构（上面 Interfaces 的精确形状）。
- `ListAPILogs`/`CountAPILogs` 加 `account string` 参数：非空时 `db.Where("account = ?", account)`，空串不加条件；其余行为（Omit Request/Response、Order id DESC、limit/offset 兜底）不变。
- `DistinctAPILogAccounts()`：`db.Model(&APILog{}).Select("account, COUNT(*) as count").Group("account").Order("count DESC, account ASC").Scan(&out)`。
- 同步更新 `internal/repository/apilog.go` 内既有调用点/注释（如有）。

- [ ] **Step 4: 跑 repository 测试确认 GREEN**

Run: `go test ./internal/repository/ -run 'APILog' -v`
Expected: PASS（含既有 apilog 相关测试不回归）。

- [ ] **Step 5: 写失败测试（handler，含路由共存与已移除账号语义）**

```go
// admin_logs_test.go
func TestAdminListLogsAccountFilter(t *testing.T) {
    r := setupGroupTest(t)
    mustInsertAPILog(t, "gone@x.com") // 模拟"已移除账号"：日志在、账号池无此人
    mustInsertAPILog(t, "here@x.com")

    code, body := getJSON(t, r, "/api/logs?limit=10&offset=0&account=gone%40x.com")
    if code != http.StatusOK { t.Fatalf("过滤请求应 200: %d %s", code, body) }
    // 只含 gone@x.com 且 total 是过滤后的
    // （用 encoding/json 解析 logs/total 断言）

    code, body = getJSON(t, r, "/api/logs/accounts")
    if code != http.StatusOK { t.Fatalf("账号列表应 200（/logs/accounts 不得被 /logs/:id 吞掉）: %d %s", code, body) }
    // accounts 含两个账号，按 count 降序
}
```

（`mustInsertAPILog` 为同文件 helper：直接 `repository.InsertAPILog`。路由注册照 Task 1 Files 所列。）

- [ ] **Step 6: 跑 handler 测试确认 RED**

Run: `go test ./internal/handler/ -run TestAdminListLogsAccountFilter -v`
Expected: FAIL（路由不存在 404 / 字段缺失）。

- [ ] **Step 7: 实现 handler + 路由**

- `AdminListLogs`：`account := c.Query("account")` 透传两个 repository 调用。
- 新 `AdminListLogAccounts`：返回 `gin.H{"accounts": repository.DistinctAPILogAccounts()}`。
- router.go：`admin.GET("/logs/accounts", handler.AdminListLogAccounts)`。

- [ ] **Step 8: 跑 handler + 全量 Go 测试**

Run: `go test ./internal/handler/ ./internal/repository/ ./internal/service/`
Expected: PASS。

- [ ] **Step 9: Commit**

```bash
git add internal/repository/apilog.go internal/repository/apilog_filter_test.go internal/handler/admin.go internal/handler/admin_logs_test.go internal/router/router.go
git commit -m "feat: 调用日志按账号过滤（repository+API+distinct 账号端点）"
```

### Task 2: 日志账号过滤 — 前端（下拉 + 联动 + i18n）

**Files:**
- Modify: `web/index.html`（调用日志工具栏，"删除选中"与"仅保留最近"之间）
- Modify: `web/app.js`（logsPage 状态区 2391 附近、loadLogs、openLogs/切页初始化）
- Modify: `web/i18n.js`

**Interfaces:**
- Consumes: Task 1 的 `GET /api/logs/accounts` 与 `account` 参数；TomSelect 统一初始化（initAdmin 对所有 select 生效）。
- Produces: 无（叶子 UI）。

- [ ] **Step 1: index.html 工具栏加下拉**

```html
<label class="logs-account-filter"
  >账号
  <select id="logs-account-filter" aria-label="按账号过滤调用日志">
    <option value="">全部账号</option>
  </select>
</label>
```

位置：`#btn-logs-delete` 之后、`.logs-keep` 之前。

- [ ] **Step 2: app.js 联动**

- 状态：`let logsAccount = "";`（2391 附近）。
- `loadLogs()`：URL 拼 `&account=${encodeURIComponent(logsAccount)}`；空串时照旧不带参也可（带空参等价）。
- 填充（走 tomselect options API，照 `fillGroupSelect` 先例）：切到日志页（`name === "logs"` 的分支，app.js:1050）时拉 `/api/logs/accounts`，选项 `text = account + " (" + count + ")"`，value=account；用 `clearOptions/addOptions`，并保住当前 `logsAccount` 选中值；无 tomselect 时回退 innerHTML。
- 变更处理：`#logs-account-filter` change → `logsAccount = value; logsPage = 1; loadLogs();`。
- 统计文案不动（total 来自后端已过滤）。

- [ ] **Step 3: i18n 词条**

「账号」「全部账号」「按账号过滤调用日志」补 en 词条；确认不被既有整句 REGEX 误吞（按现有规则优先级惯例排列）。

- [ ] **Step 4: 验证（无前端构建链，跑语法与手测）**

Run: `node --check web/app.js && node --check web/i18n.js`
Expected: 无输出（语法通过）。
手测（8789 部署后 Task 5 一并做，先在本地静态页或待部署后验）：选中某账号 → 表格只剩该账号、统计变化、翻页正常；切回「全部账号」恢复。

- [ ] **Step 5: Commit**

```bash
git add web/index.html web/app.js web/i18n.js
git commit -m "feat: 调用日志页账号过滤下拉（TomSelect 联动过滤/统计/分页）"
```

### Task 3: 账号事件记代理组 — 数据与三路写入

**Files:**
- Modify: `internal/repository/account_event.go`（结构加字段）
- Modify: `internal/repository/account.go`（`Account.GroupName()` 方法；`DeleteAccountsByStatus` 返回类型）
- Modify: `internal/service/account.go:104`（recordAccountEvent 签名与去重）
- Modify: `internal/service/dispatcher.go`（removeInvalidAccountOnSessionError）
- Modify: `internal/service/account_refresh.go`（三处调用点）
- Modify: `internal/handler/admin.go`（AdminDeleteAccount、AdminDeleteExpired）
- Test: `internal/service/dispatcher_audit_test.go`（扩展）、`internal/service/account_audit_test.go`（扩展或新增用例）、`internal/repository/account_event_test.go`（新增/扩展）

**Interfaces:**
- Consumes: 既有 `ProxyGroupByID(id int64) (ProxyGroup, bool)`、`setupSyncTest(t)`、`newCheckClient` 可替换 var。
- Produces:
  - `AccountEvent.GroupName string \`json:"group_name" gorm:"not null;default:''"\``
  - `func (a Account) GroupName() string`（0→"全局"；命中→组名；miss→""）
  - `recordAccountEvent(email, action, reason, source, groupName string)`
  - `DeleteAccountsByStatus(statuses []string) []Account`（返回删掉的账号对象）
  - API：`GET /api/account-events` 每条多 `group_name` 字段

- [ ] **Step 1: 写失败测试（repository round-trip + GroupName 解析）**

```go
// account_event_test.go 增补
func TestAccountEventGroupNameRoundTrip(t *testing.T) {
    setupTest(t) // 或该包既有 DB 初始化 helper
    g := &repository.ProxyGroup{Name: "Tw-1", ProxyURL: "socks5://10.0.0.9:1081", Enabled: true}
    if err := repository.UpsertProxyGroup(g); err != nil { t.Fatal(err) }
    if err := repository.InsertAccountEvent(&repository.AccountEvent{
        Email: "x@y.com", Action: "removed", Reason: "r", Source: "refresh", GroupName: g.Name,
    }); err != nil { t.Fatal(err) }
    last := repository.LatestAccountEvent("x@y.com")
    if last == nil || last.GroupName != "Tw-1" {
        t.Fatalf("group_name 应 round-trip 为 Tw-1，得到 %+v", last)
    }
}

func TestAccountGroupNameResolution(t *testing.T) {
    setupTest(t)
    if got := (repository.Account{ProxyGroupID: 0}).GroupName(); got != "全局" {
        t.Fatalf("全局池应得 全局，得到 %q", got)
    }
    g := &repository.ProxyGroup{Name: "Tw-2", ProxyURL: "socks5://10.0.0.9:1082", Enabled: true}
    mustUpsertGroup(t, g)
    if got := (repository.Account{ProxyGroupID: g.ID}).GroupName(); got != "Tw-2" {
        t.Fatalf("应得组名 Tw-2，得到 %q", got)
    }
    if got := (repository.Account{ProxyGroupID: 99999}).GroupName(); got != "" {
        t.Fatalf("已删组应得空串，得到 %q", got)
    }
}
```

（helper 名称以该包既有测试为准；`setupTest`/`mustUpsertGroup` 若无则照邻近测试的模式建。）

- [ ] **Step 2: 跑测试确认 RED**

Run: `go test ./internal/repository/ -run 'GroupName' -v`
Expected: FAIL — `GroupName` 字段/方法 undefined。

- [ ] **Step 3: 实现 repository（字段 + 方法 + DeleteAccountsByStatus）**

- `AccountEvent` 加 `GroupName string \`json:"group_name" gorm:"not null;default:''"\``。
- `Account.GroupName()`：见 Interfaces；单一解析来源（service/handler 都调它）。
- `DeleteAccountsByStatus` 返回 `[]Account`（循环里 append 被删的 `a`）；调用点仅 `internal/handler/admin.go`。

- [ ] **Step 4: 跑 repository 测试确认 GREEN**

Run: `go test ./internal/repository/ -run 'GroupName' -v`
Expected: PASS（此时 handler 编译会因调用点签名不匹配而失败——下一步一起修）。

- [ ] **Step 5: 写失败测试（service：三路写入带组名 + 去重视组名）**

```go
// dispatcher_audit_test.go 扩展 TestAPIRemovalWritesAuditEvent：
// 建组 + 插账号（ProxyGroupID=组ID）→ removeInvalidAccountOnSessionError(email)
// 断言 last.GroupName == 组名（非空即证明"先查后删"顺序正确）。
// 新增 TestAPIRemovalGlobalPoolGroupName：
// 账号 ProxyGroupID=0 → 断言 last.GroupName == "全局"。

// account_audit_test.go 增补（error/expired 路径，参照该文件既有 newCheckClient 替换模式）：
// 假 client 返回查询失败 → 断言 error 事件带账号组名；
// 组 A 失败记 error → 账号改到组 B 再失败同因 → 断言产生第二条事件（组名 B）。
```

- [ ] **Step 6: 跑 service 测试确认 RED**

Run: `go test ./internal/service/ -run 'Audit|Removal|GroupName' -v`
Expected: FAIL（签名不匹配编译失败或断言失败）。

- [ ] **Step 7: 实现 service + handler 写入点**

- `recordAccountEvent(email, action, reason, source, groupName string)`：去重比较改为 `last.Action == action && last.Reason == reason && last.GroupName == groupName`（仅状态类）。
- `dispatcher.go removeInvalidAccountOnSessionError`：`acct := repository.AccountByEmail(email)` → 组名 `acct.GroupName()` → `DeleteAccount` → `recordAccountEvent(..., groupName)`（顺序：先查后删）。
- `account_refresh.go` 三处：`account.GroupName()`。
- `admin.go AdminDeleteAccount`：删前 `repository.AccountByEmail` 取组名（查不到则空串照写事件）。
- `admin.go AdminDeleteExpired`：用 `[]Account` 返回值逐个 `a.GroupName()` 写事件。

- [ ] **Step 8: 全量 Go 测试**

Run: `go test ./...`
Expected: PASS（adapter 的 2 个 SDK 集成测试因本机无 8787 实例失败属既有环境问题，如实记录不算回归）。

- [ ] **Step 9: Commit**

```bash
git add internal/repository/account_event.go internal/repository/account.go internal/repository/account_event_test.go internal/service/account.go internal/service/dispatcher.go internal/service/account_refresh.go internal/service/dispatcher_audit_test.go internal/service/account_audit_test.go internal/handler/admin.go
git commit -m "feat: 账号事件记录代理组名快照（三路移除/状态写入+去重视组名）"
```

### Task 4: 移除记录弹窗加代理组列 + i18n

**Files:**
- Modify: `web/index.html`（account-events 弹窗表头）
- Modify: `web/app.js:2162-2189`（openAccountEvents）
- Modify: `web/i18n.js`

**Interfaces:**
- Consumes: Task 3 的 `group_name` JSON 字段。
- Produces: 无（叶子 UI）。

- [ ] **Step 1: index.html 表头加列**

`#account-events-mask` 内表头 `<th>代理组</th>`，插在「类型」与「原因」之间或「原因」之后（实现者定，弹窗宽 960px 先例可容纳第 5 列；空态行 `colspan="4"` → `colspan="5"`，两处：加载中/暂无记录）。

- [ ] **Step 2: app.js 行模板加单元格**

`openAccountEvents`：`<td>${esc(e.group_name || "—")}</td>`（空串显示 `—`，`"全局"` 字面量原样显示）。表头列数与单元格列数一致（5 列）。

- [ ] **Step 3: i18n 词条**

「代理组」「全局」补 en 词条。

- [ ] **Step 4: 验证**

Run: `node --check web/app.js && node --check web/i18n.js`
Expected: 语法通过。手测（Task 5 部署后）：打开移除记录 → 5 列；存量/补录行显示 `—`；新触发的移除显示组名或「全局」。

- [ ] **Step 5: Commit**

```bash
git add web/index.html web/app.js web/i18n.js
git commit -m "feat: 移除记录弹窗展示代理组快照列"
```

### Task 5: 部署 8789 并实测

**Files:** 无代码变更（部署操作）。

- [ ] **Step 1: 存日志 + 查在途请求**

```bash
docker logs c2a-mod-test > /opt/c2a-mod-test/logs-pre-logfilter-eventgroup-$(date +%Y%m%d-%H%M).log 2>&1
docker logs --since 60s c2a-mod-test 2>&1 | grep -aE "chat/completions|完成一次对话" # 无输出或最后一行年龄 >2min 才继续
```

- [ ] **Step 2: 构建镜像（输出落文件）**

```bash
docker build --build-arg HTTP_PROXY=http://172.17.0.1:10808 --build-arg HTTPS_PROXY=http://172.17.0.1:10808 --build-arg GOPROXY=https://goproxy.cn,direct -t c2a-mod:log-filter-event-group /root/project/claude2api/.claude/worktrees/test-8789-deploy > /tmp/build-logfilter.log 2>&1
```

- [ ] **Step 3: compose 切镜像 + 滚动**

`/opt/c2a-mod-test/docker-compose.yml` image 行 → `c2a-mod:log-filter-event-group`、头注释更新；`docker compose -f /opt/c2a-mod-test/docker-compose.yml up -d`。

- [ ] **Step 4: 部署后验证**

- 管理页 200；账号池数量与部署前一致；启动日志无 error/panic。
- `GET /api/logs/accounts` 返回 distinct 账号（含已移除账号，如 ilhghxg09663@hotmail.com）。
- `GET /api/logs?account=<某账号>` 只回该账号、total 为过滤值。
- puppeteer/浏览器手测 Review Focus 第 2、6 条（过滤联动、存量组名显示 `—`）。

- [ ] **Step 5: 部署完成记录（compose 头注释已含镜像与提交号；如需回滚则切回 `c2a-mod:audit-api-removal`）**
