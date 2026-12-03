# sessionKey 被动轮换捕获（cookie 自愈）— 设计

- 日期：2026-12-03
- 状态：已批准（用户确认设计，无修正点）
- 前置调研：claude.ai 无主动刷新 API；服务端会在部分 2xx 响应的 Set-Cookie 中轮换 sessionKey（参考 CodexBar `ClaudeWebSessionKeyRenewalTracker`、anthropics/claude-code#89812）

## 意图与背景

claude.ai 服务端会主动轮换 sessionKey（cookie 载体有效期约 28 天，会话寿命由服务端控制）。当前项目的 cookiejar 随客户端实例销毁，响应下发的新 key 被直接丢弃，账号只能等过期后手工重新导入。目标：捕获轮换 → 校验新 key 有效 → 才替换存储，实现账号自动保活。

## 目标 / 非目标 / 反目标

- **目标**：全响应点捕获轮换；替换前必须校验（用户明确要求）；落库后下次请求自动生效。
- **非目标**：不做管理界面改动（仅日志）；轮换捕获不附带刷新套餐/模型（周期监控已有）；不做 sessionKey→OAuth 路径；管理端导入验证路径不捕获轮换（导入时账号尚不存在，候选无处校验持久化）。
- **反目标**：不允许未经校验的 key 覆盖存储；不允许完整 key 出现在日志中。

## 约束

- 只信任 2xx 响应携带的 sessionKey；要求 `sk-ant-` 前缀且与当前值不同。
- 校验异步执行，不阻塞当前请求（尤其流式响应）。
- 校验失败或无法校验（如 CF 拦截）→ 保留旧 key 不动，仅告警日志。
- 401 → `expired` 的现有行为不变。
- 并发：按 email 互斥，防止同一账号并发重复校验与乱序覆盖。

## 方案比较

- **A. 包装 `tlsclient.HttpClient` 接口，重写 `Do()`** —— **选定**。`client.Do()` 在 `claude.go` 有 7 处调用，单一拦截点全部覆盖，未来新增调用点自动受益。
- B. 各调用点逐一检查 —— 放弃：易漏、维护差。
- C. 同步校验 —— 放弃：校验请求会拖慢当前流式响应。
- D. 先替换后校验回滚 —— 放弃：不满足"替换前确保有效"。

## 设计

1. **捕获**：`rotationAwareClient` 包装 `HttpClient`（嵌入接口、重写 `Do()`）；2xx 响应扫描 `Set-Cookie` 中的 `sessionKey`。
2. **校验**（用户要求的重点）：候选值 ≠ 当前值时，按 email 互斥、异步触发：
   - 用候选 key 构造临时客户端，调 `GET /api/account`；
   - 要求 200 **且返回 email 与账号一致**方为有效；
   - 有效 → 条件更新 `account.Cookies["sessionKey"]`（仅当存储值仍 ≠ 候选值，防乱序）→ 删除 `apiClients[email]` 缓存条目（`clientFor` 下次自动以新 key 重建）→ info 级日志（key 打码）；
   - 无效 → 告警日志，存储不动。
3. **装配**：`NewClaudeAI` 内部装配 wrapper；dispatcher 与 `RefreshAccount` 两处使用方自动受益。管理端导入验证路径（`handler/admin.go` 以 key 为 identity 的 `GetUserInfo`）为**非目标**：导入时账号尚不存在，即便捕获到轮换，候选也无处校验与落库。
4. **已知边界**：轮换落库前的在途请求仍用旧 key；若旧 key 立即失效，该次请求失败一次，由现有错误处理兜底；旧 key 到新 key 的切换窗口为单次请求粒度。

## 留给实现者的

- 单元测试：假 `HttpClient` 模拟带/不带 Set-Cookie 的 2xx 与非 2xx 响应，覆盖捕获、校验通过、校验失败、email 不匹配、并发去重分支。
- 日志脱敏复用统一工具函数，不新造。
