# mihomo 机场托管集成设计（出口分组扩展）

日期：2026-12-10
状态：实施中（用户已选定方案：全自动托管 + 容器内置 mihomo）
基点：worktree-test-8789-deploy（5c36a04，effort 线 + 出口分组合并线）
关联：docs/superpowers/specs/2026-12-10-proxy-groups-design.md

## 意图

机场订阅（clash 格式）→ mihomo 解析 → 每节点一个本地 socks 端口 → 出口分组自动绑定端口，让"机场多节点 = 多出口 IP"落地，无需人工逐节点配端口。容器内置 mihomo 由应用管理生命周期；socket 并非总存在（未配置订阅/未启动/节点下线），系统按既有容错语义处理并在界面可见。

## 目标

1. 容器内置 mihomo 二进制；应用生成配置并以子进程方式拉起/停止/重启。
2. 管理界面配置订阅 URL（敏感，脱敏展示）与端口起始值；"同步订阅"一键执行：拉订阅 → 解析节点 → 重写 mihomo 配置（listeners：每节点一个 127.0.0.1 socks 端口 + proxy-provider 自动更新）→ 重启 mihomo → 同步 proxy_groups（自动建组/更新/禁用）。
3. 分组页健康状态：mihomo 运行状态 + 每启用组端口的 TCP 存活检测（socket 不存在可视化）。
4. 组自动管理规则：以 `note` 中的 `mihomo:<节点名>` 标记匹配——节点新增则建组、仍在则更新 URL、消失则禁用组（保留账号绑定待人工处理）。

## 非目标

- 非 clash 格式订阅（base64/v2ray 列表）不做转换——要求使用机场的 clash 订阅链接。
- 不对接 mihomo external-controller API（应用是父进程，重启即可，少一个故障面）。
- 不做多订阅、不做节点级流量统计、不做 8788 的部署（本期只到 8789 测试）。

## 反目标

- mihomo 失联导致账号回退全局/直连（沿用出口分组容错语义：失败换号重试 + 日志标注）。
- 订阅 URL 的 token 泄漏到日志或列表展示。

## 设计决策

1. **进程模型**：mihomo 是 claude2api 的子进程（`exec.CommandContext`），配置文件由应用生成到数据目录 `mihomo/config.yaml`。应用退出时随容器结束（restart: unless-stopped 由 compose 兜底）。
2. **订阅解析**：应用用 Go yaml 解析订阅中的 `proxies[].name` 生成 listeners；mihomo 侧同时配置 `proxy-provider`（type: http, interval 定时拉新）保证节点定义持续更新。listeners 数量 = 同步时刻节点数。
3. **端口规划**：`socks` listener 绑 `127.0.0.1`，端口从配置的起始值（默认 40001）按节点顺序递增。容器内自用，不对外暴露。
4. **组同步幂等**：同步时先取全部现有组，按 note 前缀 `mihomo:` 匹配；执行"更新/新建/禁用"三类操作，幂等可重复执行。
5. **健康检测**：对启用组的 `host:port` 做 1.5s 超时 TCP dial（GET /api/proxy-groups 返回 `alive` 字段），前端红绿点展示；mihomo 进程状态单独接口。
6. **设置存储**：沿用 config.yaml 体系（Settings 加 `subscription_url`、`mihomo_port_start`、`mihomo_enabled`），热更路径与现有字段一致；订阅 URL 在 GET /api/config 中脱敏。

## 与既有功能的衔接

- 组的启用/禁用、均分、账号绑定逻辑完全复用；自动建组与手动建组在同一张表共存。
- socket 不存在（mihomo 停止/端口未开）时：请求失败 → 换号重试 → 错误日志带组名；不回退。
- i18n：新增文案照 EXACT 表补英文。

## 测试要点

- clash 订阅 yaml 解析（含字段缺失/空 proxies 的容错）
- mihomo 配置生成（端口递增、provider 段、listeners 段）
- 组同步幂等（重复执行结果一致；节点消失禁用不删除；重名建组后缀）
- 健康检测（dial 超时路径）
- 设置热更与订阅 URL 脱敏
