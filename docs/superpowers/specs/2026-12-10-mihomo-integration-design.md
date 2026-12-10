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
2. **订阅解析与节点内联**：应用解析订阅中完整的 `proxies:` 定义，**原样内联**进生成的 mihomo 配置，每个节点对应一个 listener。不用 proxy-provider：listener 的 `proxy` 只能引用配置内的代理/策略组，引用不到 provider 节点（实测报 `proxy xxx not found`）；且若用 provider 加策略组，节点被机场改名或下线后策略组为空，mihomo 会回落 DIRECT，把服务器真实出口暴露给上游。内联能做到"失败即断"。代价：节点定义只在"同步订阅"时更新，机场改了服务器地址需重新同步。
3. **端口规划**：`socks` listener 绑 `127.0.0.1`（字段是 `listen`，`bind-address` 不生效），端口从配置的起始值（默认 40001）按节点顺序递增。容器内自用，不对外暴露。
4. **组同步幂等**：同步时先取全部现有组，按 note 前缀 `mihomo:` 匹配；执行"更新/新建/标记受限"三类操作，幂等可重复执行。同步**不动用户的启用开关**。
5. **健康检测**：对"启用且未受限"组的 `host:port` 做 1.5s 超时 TCP dial（GET /api/proxy-groups 返回 `alive` 字段），前端红绿点展示；mihomo 进程状态单独接口。
6. **设置存储**：沿用 config.yaml 体系（Settings 加 `subscription_url`、`mihomo_port_start`、`blocked_regions`），热更路径与现有字段一致；订阅 URL 在 GET /api/config 中脱敏。**不设 mihomo 开关**："同步订阅"总是拉起 mihomo，开机时只要同步过（配置文件已生成）就自启。曾有过一个 `mihomo_enabled` 开关，界面上没有入口，旧版本把 `false` 写进了配置文件，导致"同步成功但端口不监听、地区检测全失败"；该开关已移除，配置文件里残留的键不再有任何影响。

## 出口地区检测与过滤

目的：不让账号从不被 Anthropic 支持的地区访问上游。

**判定依据（白名单，而非手写禁用名单）**：`service.supportedRegionCodes` 是 Anthropic 官方支持地区的 ISO 3166-1 国家码全集，来源 <https://platform.claude.com/docs/en/api/supported-regions>（2026-12-10 核对，175 项；国家名经 iso-codes 标准数据映射）。漏写支持地区只会多拦（可见、可纠正），漏写禁用地区则会让账号静默地从禁用地区出站，所以采用白名单。

- **实测出口**（权威）：经每个组的代理访问 Cloudflare trace 取国家码，写入 `proxy_groups.region`。国家码**不在官方名单内 → 受限**；在名单内但命中用户配置的"额外禁用地区"（按国家码或中文名精确匹配）→ 也受限。受限原因写入 `blocked_reason`，前缀 `出口地区受限：`。
- **节点名初筛**（临时）：尚未实测的托管节点，名称命中禁用关键词（含国旗 emoji；短代码按整词匹配）即先标记受限，前缀 `名称命中禁用地区：`。实测后以实测为准，名称误伤会被自动纠正。实测得出的受限只能由实测解除，同步不触碰。
- **节点消失**：托管节点不在订阅中 → 标记 `节点已从订阅移除`，节点回归自动解除。

**受限的后果**：`blocked_reason` 非空的组，其账号在调度选账号时被跳过、账号刷新不发任何请求、不参与均分、不能作为改组目标或导入默认分组。启用开关归用户，受限状态归系统，两者独立——受限组在界面上可见并显示原因，不删除。

**生效时机**：同步订阅后约 5 秒后台实测一轮；应用启动 1 分钟后首测，之后每 6 小时复测（机场出口会变）；分组页可手动触发"检测出口地区"。

**默认禁用关键词**（`config.blocked_regions`，可改）：中国大陆/中国/CN/China、香港/HK/Hong Kong/HongKong、澳门/MO/Macao/Macau、俄罗斯/RU/Russia、白俄罗斯/BY/Belarus、伊朗/IR/Iran、朝鲜/KP/North Korea、古巴/CU/Cuba、叙利亚/SY/Syria。**台湾在官方支持名单内，不在默认禁用之列。**

**国家码 → 中文名**：`service.regionNames` 由 golang.org/x/text（CLDR）生成，仅用于显示与关键词精确匹配。官方名单变更时需同步维护 `supportedRegionCodes`。

## 与既有功能的衔接

- 组的启用/禁用、均分、账号绑定逻辑完全复用；自动建组与手动建组在同一张表共存。
- socket 不存在（mihomo 停止/端口未开）时：请求失败 → 换号重试 → 错误日志带组名；不回退。
- i18n：新增文案照 EXACT 表补英文。

## 测试要点

- clash 订阅 yaml 解析（含字段缺失/空 proxies 的容错）
- mihomo 配置生成（端口递增、provider 段、listeners 段）
- 组同步幂等（重复执行结果一致；节点消失标记受限不删除、不动启用开关；重名建组后缀；实测受限不被同步清除）
- 健康检测（dial 超时路径）
- 设置热更与订阅 URL 脱敏
- 地区判定：官方名单（含 TW、不含 CN/HK/MO/RU）、额外禁用的精确匹配、节点名初筛（短代码整词、国旗 emoji）
- 受限组的账号不参与调度与刷新；受限组不参与均分、不能被绑定
