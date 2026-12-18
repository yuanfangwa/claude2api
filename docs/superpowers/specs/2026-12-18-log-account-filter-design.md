# 调用日志按账号过滤 — 短设计

日期：2026-12-18 · 分支：worktree-test-8789-deploy · 部署：8789 测试实例

## 意图与为什么

管理界面"调用日志"页目前没有任何筛选（`/api/logs` 只收 `limit`/`offset`）。账号池 107 个、日志里 distinct 账号 196 个——大量已移除账号的调用历史仍留在日志里，排查（如今天追查 ilhghxg09663 的调用轨迹）只能翻页肉眼找。加按账号过滤。

## 目标 / 非目标

- 目标：工具栏账号下拉（可搜索），选中后表格、统计"共 N 次调用"、分页全部按该账号过滤；含已移除账号。
- 非目标：不做模型/状态/时间过滤（未要求，YAGNI）；不改日志写入与清理逻辑。

## 方案取舍

- **选中的方案**：TomSelect 可搜索下拉 + distinct 账号端点 + 精确匹配过滤。196 个账号需要搜索；账号来自日志 distinct（含已移除账号的历史）。
- 否决：纯文本输入框（易拼错、无发现性）；下拉只列当前账号池（漏掉已移除账号，恰是最需要查的）。

## 设计

### 后端

1. `internal/repository/apilog.go`：
   - `ListAPILogs(limit, offset int, account string)`：`account` 非空时加 `WHERE account = ?`（精确匹配）；空串行为不变。
   - `CountAPILogs(account string)`：同上过滤。
   - 新 `DistinctAPILogAccounts() []APILogAccountCount`（`{Account string; Count int}`）：`GROUP BY account ORDER BY count DESC, account ASC`。
2. `internal/handler/admin.go`：
   - `AdminListLogs` 读 `account` query 透传。
   - 新 `AdminListLogAccounts`：`GET /api/logs/accounts` → `{"accounts": [...]}`。
3. `internal/router/router.go`：注册 `admin.GET("/logs/accounts", ...)`（注意放在 `/logs/:id` 类路由之前避免冲突；现有路由表里 `/logs/:id` 若存在需核对顺序）。

### 前端（原生 JS，无构建链）

4. `web/index.html`：工具栏加 `<label>账号 <select id="logs-account-filter">…</select></label>`，位置在"删除选中"与"仅保留最近"之间。
5. `web/app.js`：
   - 状态 `logsAccount = ""`；`loadLogs()` 拼接 `&account=`；选中变更时 `logsPage = 1` 并重载。
   - 打开日志页时拉取 `/api/logs/accounts` 填充下拉（"全部账号" 空值置顶）；TomSelect 走现有统一初始化（必须 `maxOptions: null`，见 app.js:66 教训）。
6. `web/i18n.js`：新文案 zh→en 词条。

### 测试（TDD）

- repository：`TestListAPILogsFilterByAccount`（多账号日志只返回该账号；total 同步过滤）、`TestDistinctAPILogAccounts`（计数与排序、空日志空列表）。
- handler：`account` 参数端到端（插入两条不同账号日志，GET `/api/logs?account=x` 只回 x）。
- RED→GREEN，全量套件绿。

## 留给实现者的

- 下拉选项文案 `email (N 次)`；过滤中再次切换账号不闪烁由 TomSelect 自身处理。
- 部署按 8789 流程：先存 docker logs、确认无在途请求，构建带代理 build-arg，compose 改 image 行。
