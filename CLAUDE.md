# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## 仓库定位

claude2api：把 claude.ai 网页会话转成 OpenAI / Anthropic 兼容 API 的网关、账号池与网页镜像（Go 1.25 单二进制；gin + gorm/纯 Go sqlite；前端原生 JS 由 go:embed 打进二进制，无 npm 构建步骤）。本仓库是 basketikun/claude2api 的 fork：`upstream` 指上游，`origin` 指本 fork。

## 分支功能线地图（写代码前必读）

main 并不包含全部功能，多条功能线以未合并分支存在，部署镜像从对应分支构建：

- `main`：基线 + 上游 v1.2.0 合并 + 账号用量排序。注意：main 仍会把 `stop_sequences` 透传给上游（internal/service/claude.go 的 completionBody），而上游 completion 接口拒绝该字段——修复只在 `worktree-deploy-sort` 线。
- `worktree-deploy-sort`：main + stop_sequences 不透传（改本地 outputFilter 截断；源头 `worktree-stop-sequences-400`）→ 镜像 `c2a-mod:v1.2.0-stopseq-sort` → live 8788。
- `worktree-test-8789-deploy`：tagged 上游坏 JSON 重采样（源头 `worktree-tagged-repair`）+ 代理分组 + 内置 mihomo 托管 + 多订阅合并 + 出口地区检测 + 账号审计事件 → 镜像 `c2a-mod:effort-proxy-groups` → test 8789。
- `origin/main` 落后本地 main 且刻意未推。新建 worktree（含 EnterWorktree）基于 origin/main，进入后先 `git reset --hard main` 对齐本地基线。

## 常用命令

```bash
# 构建（与 Dockerfile 一致）
CGO_ENABLED=0 go build -ldflags="-s -w" -o claude2api ./cmd/server

# 测试：全部 / 单包 / 单个测试
go test ./...
go test ./internal/service -run TestXxx

# 本地运行（config.yaml 缺失时自动从 config.example.yaml 复制；默认 127.0.0.1:8787）
go run ./cmd/server

# 本地 Docker（docker-compose.yml 则拉 ghcr 上游镜像，不要用）
docker compose -f docker-compose.local.yml up

# sessionKey 轮换捕获诊断（只读，验证上游是否轮换）
TEST_SESSION_KEY=xxx go run ./cmd/cookietest
```

- ⚠️ `go test ./...` 会连带跑 internal/adapter/sdk_integration_test.go 的 2 个真连测试（TestOpenAISDKToolCall / TestAnthropicSDKToolCall）：直拨 `127.0.0.1:8787` 的运行中服务（API key `claude2api`，模型 `claude-sonnet-5`），产生**真实上游调用**。本机没起服务时它们以 connection refused 失败——属预期、不算回归；无服务环境把 adapter 包排除即可。

- 发布流程：把 CHANGELOG.md 的 `## 未发布` 段移到 `## vX.Y.Z · 日期`（三级标题 `### 新增/修复/调整`），同步改根目录 `VERSION`；两者编译时嵌入二进制（管理页展示，每小时对比上游 VERSION 提示更新）。
- 迁移：手写 `migrations/*.sql` 与启动 AutoMigrate 二选一即可补齐字段；已由 AutoMigrate 补齐的库**不可重复执行迁移 SQL**。

## 架构与请求路径

分层：router(gin) → handler/middleware → adapter（协议转换）→ service（claude.ai 客户端 + 调度）→ repository（sqlite WAL，data/app.db）。adapter 与 service 相互依赖（adapter 调 Dispatcher，service 定义 Prompt），无严格单向分层。

一次对话的完整路径：

1. `/v1/chat/completions`、`/v1/responses`、`/v1/messages` → middleware.APIKey 鉴权（internal/router/router.go）→ adapter 三入口（openai_chat.go / openai_responses.go / anthropic_messages.go）。
2. internal/adapter/tool.go 把 tools 编码成 tagged 标签协议注入 prompt → runTaggedStream → pipeline.go 的 runAndCollect → Dispatcher.Complete。
3. internal/service/dispatcher.go 轮询选号：API key 作用域 + 模型支持 + AccountUsable 过滤；失败按 retry_count 换号重试，仅传输层瞬时错误退避 3s/15s，已输出内容后不再换号（防重复片段）；429 暂停该号；`remove_invalid_account` 开启且遇 `account_session_invalid` 时立即删号。
4. internal/service/claude.go 的 ClaudeAI：WarmUp → CreateConversation → SendMessage → parseCompletionSSE 逐事件回调 → outputFilter 本地截断（stop 命中即停、max_tokens×4 字节上限、UTF-8 边界安全）→ SSE 推给客户端。
5. 完成后异步 DeleteConversation + 落 APILog / UsageRecord。

关键子系统：

- **sessionKey 轮换捕获**（session_rotation.go）：rotationAwareClient 从 2xx 的 Set-Cookie 提取新 sessionKey，异步校验归属一致才 CAS 替换——上游无刷新 API，这是唯一的保活手段。
- **长上下文**：提示词超过 `max_history_length` 自动转文本附件（API 层"提示词过长"日志即此）。
- **模型目录**：`/v1/models` 按账号套餐过滤（上游 bootstrap_models_config 去掉 inactive + Free/付费套餐规则），真实响应结构见 internal/service/testdata/account_models.json；`-thinking` 后缀 = 扩展思考。
- **用量统计**：usage_records 用 tiktoken cl100k_base 本地估算（`token_source: estimated`，不可当官方计数）；账号 5h/7d 窗口来自 completion 的 `message_limit` 事件（usage.go CaptureAccountUsage），不额外发查询。
- **api_logs**：`detailed_api_log` 开启时保存全文请求/响应，base64 媒体脱敏为类型+长度。
- **网页镜像**：NoRoute 反代 claude.ai（handler/proxy.go + service/proxy.go，tls-client Chrome 146 指纹）；Artifacts 沙箱用独立域名 `web_uc_host`，单端口按域名分流。
- **i18n**：纯前端 web/i18n.js 运行时改写 DOM 文本，HTML/JS 源保持中文，无后端 i18n。

## 测试约定

- 标准库 + 表驱动，无外部框架；依赖注入靠包级变量 nil-seam（如 session_rotation_test.go 的 fakeHTTPClient 实现 tlsclient.HttpClient 接口）。
- 真实上游样本在 internal/service/testdata/（completion.sse、message_limit.json、account_models.json）——改 SSE 解析、用量、模型逻辑时以这些为准，不要凭空造结构。
- adapter/sdk_integration_test.go 是真连集成测试：用官方 openai-go / anthropic-sdk 请求 `127.0.0.1:8787` 的运行中服务（要求服务已配好账号池），非进程内测试；服务端逻辑改动先跑各包单测，真连测试留到本地起服务后验证。
- repository 测试用 InitDBAt 临时路径建库。

## 本机部署环境（此服务器）

- live = /opt/c2a-mod:8788（v1.2.0-stopseq-sort），test = /opt/c2a-mod-test:8789（effort-proxy-groups 分支线）；两实例账号池零重叠。
- 在本机构建镜像必须传代理 build-arg（构建容器不走宿主 TUN）：`docker build --build-arg HTTP_PROXY=… --build-arg HTTPS_PROXY=…`，并留意 Dockerfile 里 `go mod download` 需要网络。
- 容器时区为 UTC：docker logs 与 api_logs 的时间戳都是 UTC，CST = UTC + 8，勿当本地时间读。
- 改动要与 live 服务隔离：worktree 改代码 → 独立镜像 tag → 临时容器挂 DB 快照验证。
- 8789 的账号导入探活与巡检走全局代理 `proxy:`（家中 v2rayN VM 的 socks5），**不走 mihomo**——mihomo 只承接绑定了分组的账号流量。该出口异常时，批量校验会整批返回 403 `account_session_invalid`，伪装成"所有 key 失效"；判别方法：同一批 key 隔几分钟原样重试（出口问题会翻盘，真死的 key 稳定复现失败）。
