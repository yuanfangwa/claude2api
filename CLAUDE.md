# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## 仓库定位

claude2api：把 claude.ai 网页会话转成 OpenAI / Anthropic 兼容 API 的网关、账号池与网页镜像（Go 1.25 单二进制；gin + gorm/纯 Go sqlite；前端原生 JS 由 go:embed 打进二进制，无 npm 构建步骤）。本仓库是 basketikun/claude2api 的 fork：`upstream` 指上游，`origin` 指本 fork。

## 分支与部署线（写代码前必读）

2026-12-21 汇总后，功能全部汇于一条线，不再有"功能散在未合并分支"的情况：

- `main`：唯一功能线 = 上游 v1.2.0 合并 + 账号用量排序 + `stop_sequences` / `temperature` / `top_p` 不再透传上游 + tagged 上游坏 JSON 重采样 + 思考力度 + 代理分组 + 内置 mihomo 托管 + 多订阅合并 + 出口地区检测 + 账号审计与导入记录 + 调用日志的密钥记录与搜索。
- 历史分支 `worktree-deploy-sort`（原 live 8788 线）与 `worktree-test-8789-deploy`（原 test 8789 线，含 `worktree-tagged-repair` / `worktree-proxy-groups` / `worktree-stop-sequences-400`）的提交已全部是 main 的祖先。这些分支的 worktree 目录可能仍在，清理前先确认目录里没有未提交改动。
- `origin/main` 可能落后本地 main（fork 的 main 不自动推）。新建 worktree（含 EnterWorktree）基于 origin/main，进入后先对比并 `git reset --hard main` 对齐本地基线。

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

- ⚠️ `go test ./...` 会连带跑 internal/adapter/sdk_integration_test.go 的 2 个真连测试（TestOpenAISDKToolCall / TestAnthropicSDKToolCall）：直拨 `127.0.0.1:8787` 的运行中服务（API key `claude2api`，模型 `claude-sonnet-5`），产生**真实上游调用**。本机没起服务时它们以 connection refused 失败——属预期、不算回归；只跑单测时用 `go test ./... -skip 'TestOpenAISDKToolCall|TestAnthropicSDKToolCall'`。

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
- **api_logs**：每条都记调用方身份——`api_key_id` + 写入当时的密钥名字快照 `api_key_name`（无备注的密钥记 `****`+末 4 位，密钥值不落库；管理密码直接调用记 `admin`；两列皆空是 2026-12-21 之前写入的历史行）。`detailed_api_log` 开启时另存全文请求/响应，base64 媒体脱敏为类型+长度。
- **网页镜像**：NoRoute 反代 claude.ai（handler/proxy.go + service/proxy.go，tls-client Chrome 146 指纹）；Artifacts 沙箱用独立域名 `web_uc_host`，单端口按域名分流。
- **i18n**：纯前端 web/i18n.js 运行时改写 DOM 文本，HTML/JS 源保持中文，无后端 i18n。

## 测试约定

- 标准库 + 表驱动，无外部框架；依赖注入靠包级变量 nil-seam（如 session_rotation_test.go 的 fakeHTTPClient 实现 tlsclient.HttpClient 接口）。
- 真实上游样本在 internal/service/testdata/（completion.sse、message_limit.json、account_models.json）——改 SSE 解析、用量、模型逻辑时以这些为准，不要凭空造结构。
- adapter/sdk_integration_test.go 是真连集成测试：用官方 openai-go / anthropic-sdk 请求 `127.0.0.1:8787` 的运行中服务（要求服务已配好账号池），非进程内测试；服务端逻辑改动先跑各包单测，真连测试留到本地起服务后验证。
- 建库类测试（repository 的 setupTestDB、handler 的 setupGroupTest、adapter 的 setupLogTestDB）用 t.Chdir 切到临时目录再 InitDB；service 的 session_rotation_test 直接用 InitDBAt 指定临时路径。

## 本机部署环境（此服务器）

- live = /opt/c2a-mod:8788，test = /opt/c2a-mod-test:8789；两实例各有独立的配置与数据目录，账号池零重叠。每个实例在跑哪个镜像以各自 docker-compose.yml 的 `image:` 为准（先 grep 再动手，别凭记忆）；live 是否已跟进汇总后的代码线同样以该文件为准。
- 本机构建镜像走"宿主机编译 + 叠加"：构建容器不走宿主 TUN，Dockerfile 里的 `go mod download` 与下载 mihomo 都要外网，本机直连不通。做法是宿主机直接编译（依赖在本机 Go 模块缓存），再叠加到当前运行的镜像上：

  ```bash
  CGO_ENABLED=0 go build -ldflags="-s -w" -o claude2api ./cmd/server
  printf 'FROM <当前运行镜像>\nCOPY claude2api /app/claude2api\n' > Dockerfile.local
  docker build -f Dockerfile.local -t <新 tag> .   # 输出重定向到文件，再去看退出码
  ```

- 容器时区为 UTC：docker logs 与 api_logs 的时间戳都是 UTC，CST = UTC + 8，勿当本地时间读。
- 改动要与 live 服务隔离：worktree 改代码 → 独立镜像 tag → 临时容器挂 DB 快照验证。验证界面时可以给临时容器一个空库和测试密码：没有账号就不会产生任何上游调用。浏览器本身跑在容器里，访问宿主端口要走 `172.17.0.1`，`127.0.0.1` 是浏览器容器自己。
- 重启任一实例前：先 `docker logs <容器> > <文件>` 保存日志（容器重建会连同 json 日志一起丢），并确认没有在途请求（最近几分钟日志里没有 `POST "/v1/…"` 行；GIN 行形如 `[GIN] 2026/12/18 - 13:07:55`）。
- 8789 的账号导入探活与巡检走全局代理 `proxy:`（现为 homeproxy 容器的 mihomo 混合端口 `192.168.3.6:18081`，anytls 出口，带认证），**不走 mihomo 托管**——mihomo 只承接绑定了分组的账号流量。该出口异常时，批量校验会整批返回 403 `account_session_invalid`，伪装成"所有 key 失效"；判别方法：同一批 key 隔几分钟原样重试（出口问题会翻盘，真死的 key 稳定复现失败）。
