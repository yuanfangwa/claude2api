# 账号出口分组（proxy groups）设计

日期：2026-12-10
状态：待批准
基点：worktree-deploy-sort（28f5367，live 8788 当前运行线）

## 意图与背景

2026-12-10 claude.ai 官方以滥用判定批量吊销 sessionKey（详见记忆 account-ban-wave-2026-12-10），live 与测试实例约 122 个账号当时全部从同一出口 IP（v2rayN VM 单节点）使用。社区与调研结论（记忆 proxy-per-account-research）：单出口 IP 挂 3-5 个账号以内是安全线，IP 固定稳定比 IP 类型更重要，且**代理失败不回退直连/全局**（回退会打散分组暴露真实模式）。

本功能给账号引入"出口分组"：每个组绑定一个代理出口，账号归属组，出站流量按账号所在组的代理发出，降低单 IP 账号密度与同 IP 聚簇信号。

## 目标

1. 新增"出口组"实体：组名、代理 URL、启用开关、备注；账号可归属一个组。
2. API 调用主链路按账号所在组的代理出站：调度对话、账号刷新巡检、手动刷新、sessionKey 轮换校验。
3. 管理界面：组的增删改、账号绑定/换组、一键均分（把未分组账号轮询分配到启用组，每组上限 N 可配，默认 4）。
4. 代理 URL 支持 `{sid}` 占位符：构造客户端时按账号替换为稳定派生值，兼容 IPRoyal/Bright Data 类旋转代理的 sticky session；静态代理 URL 不含占位符则组内共用同一出口。
5. 导入弹窗可选"默认分组"，批量导入即绑定。
6. 全部新界面文案接入 i18n（中英文）。

## 非目标（本期不做）

- 浏览器镜像站按账号分流（`internal/service/proxy.go` 的 ProxyRoundTripper 共享单客户端，改造是独立工程，列为二期）。
- 组健康检查、自动摘除、观察期（调研中 gost 调度层模式，未来增量）。
- 每账号脱离组的独立代理（分组模型已覆盖；单账号一组即可表达）。
- 自动禁用代理异常的账号（见失败语义）。

## 反目标（做了就算失败）

- 代理失败回退到全局代理或直连——会静默打散分组，这正是调研确认的反面教材。
- 绑定信息被既有流程冲掉（导入 Upsert、刷新回写）。
- 代理 URL 凭证泄漏到日志或前端展示。

## 约束

- 遵循仓库现有模式：gorm AutoMigrate 自动补列（另按惯例提交 migrations/*.sql 手工脚本）、admin handler + router 照抄密钥管理（keys）模式、前端 i18n.js 是运行时 zh→en 改写器（EXACT 表补条目）。
- `UpsertAccount` 的 `DoUpdates` 列表**不加入** proxy_group_id：重复导入同一邮箱不覆盖已有分组。
- `RefreshAccount`/管理端更新接口不触碰 proxy_group_id 除非显式传入：绑定一经设置，刷新不冲掉。
- Go 后端 + 原生 JS 前端，无构建步骤，测试用仓库现有 go test 风格。
- 演示/测试不用 live 账号的 sessionKey（记忆 no-testing-with-live-accounts）。

## 方案对比（已由用户决策）

| 方案 | 内容 | 取舍 | 结果 |
|---|---|---|---|
| 甲：账号直存代理 URL | accounts 加 proxy 列手填 | 最小改动；逐账号绑定/换出口痛苦 | 未选 |
| 乙：代理池表 + 均分 | proxies 表，账号绑池条目 | 换 URL 一处改；无组级语义 | 未选 |
| **丙：出口分组** | proxy_groups 表，账号归属组，组绑代理 URL | 多一层抽象；组级管理/未来组策略的落点 | **用户选定** |

镜像站范围：用户选定二期再做。代理来源：机场多节点 / 静态 ISP / 旋转 sticky 通吃，先建功能后补资源——因此 URL 字符串通吃全部协议（tls-client 支持 http/https/socks4/4a/5/5h，认证走 URL userinfo），`{sid}` 必须支持。

## 数据模型

```sql
-- migrations/20261210_add_proxy_groups.sql（手工脚本；AutoMigrate 亦会自动建表补列）
CREATE TABLE IF NOT EXISTS proxy_groups (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  proxy_url TEXT NOT NULL DEFAULT '',
  enabled BOOLEAN NOT NULL DEFAULT TRUE,
  note TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL DEFAULT ''
);
ALTER TABLE accounts ADD COLUMN proxy_group_id INTEGER NOT NULL DEFAULT 0;
```

- `ProxyGroup`（repository/proxy_group.go）：`ID int64`、`Name string`（唯一，非空）、`ProxyURL string`、`Enabled bool`、`Note string`、`CreatedAt string`（沿用仓库 UTC 字符串惯例）。
- `Account.ProxyGroupID int64`：0 = 未分组，出站回退全局代理 `config.Get().Proxy`。
- 删除组：先解绑（组内账号 proxy_group_id 置 0）再删组；前端确认框提示影响账号数。

## `{sid}` 语义

- 组 `ProxyURL` 含 `{sid}` 时，对每个账号替换为稳定派生值：`sid = sha256(email)[0:12] 十六进制`（同账号永远同值；不同账号不同值 → 旋转代理为组内每账号分配独立 sticky 会话 IP）。
- 替换发生在**构造客户端取代理串时**（`resolveAccountProxy(acct) string`），不在存储层——组 URL 原样保存。
- 缓存键天然兼容：`clientFor` 已按 `(sessionKey, proxy)` 双键失效，代理串解析结果变化即重建客户端。

## 出站链路改造点（侦察已确认）

| 路径 | 现状 | 改法 |
|---|---|---|
| dispatcher.go:145 | `clientFor(acct, s.Proxy)`，s.Proxy=全局 | `clientFor(acct, resolveAccountProxy(acct))`；resolve 未分组时返回全局 |
| account.go:91 RefreshAccount | `NewClaudeAI(key, config.Get().Proxy, email)` | 用账号当前记录的 ProxyGroupID 解析后传入 |
| session_rotation.go | 继承父客户端代理 | 无需改（自动跟随） |
| admin.go:88 导入探活 | 全局代理，账号未入库 | 导入表单"默认分组"选中时按组 URL（`{sid}` 以导入 key 的哈希派生）探活；未选则全局 |
| 镜像站 proxy.go | 全局共享客户端 | 二期，不动 |
| invalidateCachedClient | 轮换后失效客户端 | 账号换组/组改 URL 时对组内账号批量调用，确保立即重建 |

## 失败语义

- 账号组代理连接失败：**不回退**全局/直连。请求失败进入现有换号重试（其他账号顶上），错误日志带 `proxy_group=<名>` 标注。
- 刷新巡检失败同样不回退；连续失败使账号状态走既有 error/expired 判定逻辑，不新增自动禁用。
- 错误信息不含代理 URL 的 userinfo（凭证）部分。

## API 设计（照抄 keys 模式）

| 路由 | 方法 | body / 行为 |
|---|---|---|
| `/api/proxy-groups` | GET | 列表（含每组已绑定账号数） |
| `/api/proxy-groups/create` | POST | `{name, proxy_url, note, enabled}`；name 唯一校验；proxy_url 协议前缀校验（http/https/socks4/4a/5/5h，{sid} 占位符白名单） |
| `/api/proxy-groups/update` | POST | `{id, name, proxy_url, note, enabled}`；URL 变更时批量失效组内账号缓存客户端 |
| `/api/proxy-groups/delete` | POST | `{id}`；组内账号解绑后删组 |
| `/api/proxy-groups/distribute` | POST | `{max_per_group, rebalance, exclude[]}`；执行均分，返回实际执行的预案 |
| `/api/proxy-groups/distribute/preview` | POST | 同参数；纯计算预案（无副作用），供界面"先看后做" |
| `/api/accounts/update` | POST | `{email, proxy_group_id}`；仅改分组，其他字段不动 |

## 管理界面

1. **代理分组管理页**（page-proxies，侧栏新入口）：组表格（名称/代理/账号数/状态/备注/操作），新建与编辑走弹窗（名称、URL、备注、启用开关；URL 输入框 placeholder 示例含 `{sid}` 说明）。
2. **账号表格**：新增"分组"列（colspan 同步 10→11，共三处），组名徽章样式复用 `.account-plan` 类；未分组显示"全局"。
3. **账号编辑**：操作列加"改组"按钮 → 小弹窗下拉选组（含"全局（不分组）"）→ POST accounts/update。
4. **详情弹窗**：rows 数组加"出口分组"一行。
5. **导入弹窗**：加"默认分组"下拉（可选"不绑定"）。
6. **一键均分**（2026-12-11 重构为"先看后做"）：分组管理页按钮 → 弹窗展示**分配预案**——模式（只填未分组 / 全部重新均衡）、每组上限、参与分组勾选（默认全选；伪节点组一眼可见可排除），改任意参数即时重算；确认后执行，结果与预案同版式。算法为**最少的组优先**（平局取 ID 小，账号按 email 排序保证确定），取代旧版按组 ID 轮询（旧版会先填满已有账号的组，出现 4/1/1 的悬殊分布）。rebalance 模式重排所有账号：停用/受限/被排除的组被清空（预案的 Cleared 列出），容量不足的账号回全局代理（Leftover 列出）；fill 模式不动任何已绑定账号。执行后失效被移动账号的缓存客户端。
7. i18n.js EXACT 表补全部新文案英文映射；`{sid}` 等 placeholder 文案经 ATTRS。

## 测试计划

- 组 CRUD 与校验（名称唯一、URL 协议白名单、{sid} 白名单）repository/handler 层测试。
- `resolveAccountProxy`：未分组回退全局、{sid} 替换稳定性（同账号同值）、凭证不泄漏。
- 均分：0 组/未启用组/上限溢出/账号数为 0 的边界；分配确定性（同输入同结果）；最少优先的均衡性（已有账号的组不再加）；rebalance 清空非参与组与容量不足回退；exclude 生效；preview 不写库。
- 绑定持久化：导入重复 Upsert 不覆盖绑定；RefreshAccount 不冲掉绑定。
- dispatcher：分组账号的 clientFor 收到解析代理串（现有 dispatcher_test 风格扩展）。

## 审查决策记录（builder check 2026-12-10，用户授权代决策）

核对结论：设计声称的全部接入点与基点 28f5367 代码核实一致。

1. **禁用组（enabled=false）的已绑定账号**：照常走组代理。`enabled` 仅约束均分参与与状态展示，不影响绑定账号的出站。代理故障由换号重试兜底，错误日志标注组名；不回退全局（反目标）、不剔除账号（静默缩池）。
2. **无效状态防御**：create/update 拒绝空 `proxy_url`（必填 + 协议白名单）。运行时遇到脏绑定（组不存在，正常流程不会产生——删组先原子解绑）或空 URL（仅手工改库可致）→ 视为未分组回退全局代理并打 WARN 日志，不报错打断请求。
3. **凭证脱敏**：`GET /api/proxy-groups` 返回 `proxy_url_masked`（userinfo 密码替换为 `***`）而非原文；update 的 `proxy_url` 为空串或等于脱敏串 = 不修改 URL，提交其他非空值 = 更新（过协议校验）并以真实值比较决定是否批量失效组内客户端缓存。新建时 URL 必填明文。
4. **均分上限口径**：组内**总**账号数 ≤ N（安全密度语义，非本次增量数）。启用组容量不足时溢出账号留在未分组，不整体报错；响应明细标注每组的存量/新分/拒绝数与未分配账号清单。

## 留给实现者的决策

- 组列表页放侧栏哪个位置（建议"密钥管理"附近）。
- distribute 的轮询顺序（按组 id 升序即可）。
- 前端徽章在表格行内的具体排版。
- `max_per_group` 的上限校验值（建议 ≤50，防误操作把 90 号塞一组）。

## 二期展望（不在本期）

镜像站按账号选客户端池（侦察确认是共享单客户端 → 需重写为按代理字符串的客户端池，注意热切换与 429 语义）；组健康检查与自动摘除；代理出口指纹/地域一致性预检。
