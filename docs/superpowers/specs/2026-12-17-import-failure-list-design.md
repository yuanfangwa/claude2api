# 批量导入失败明细 + 批次记录设计（实时失败清单 + 失败回填重试 + 导入批次详情留痕）

日期：2026-12-17　分支：worktree-test-8789-deploy　规模：中等改动（含两张新表与一个新弹窗）

## 意图与背景

批量导入 sessionKey 时部分失败，用户只看到"成功 X，失败 Y"计数，具体哪个失败、为什么失败、失败的 key 是哪个都无从知晓。封号潮期间的教训：全灭≠key 全死，同批复试是最强判别器——用户需要能快速把失败项找出来重试。

现状基础：后端 `/api/accounts/import` 是 SSE 流，每条 progress 事件已带 `email` 与 `error` 字段，但前端只取计数刷进度条、明细全被丢弃；且 SSE 事件不含 key、后端 10 并发乱序返回，前端无法把失败对应回输入框里的具体 key。

## 方案取舍

- A（只改 toast 列失败邮箱）：最常见的失败（key 失效）恰恰查不到邮箱，等于没解决 → 弃。
- B（只做失败 key 回填输入框）：能重试但看不到失败明细，"列出"的诉求落空 → 弃。
- **C = 实时失败清单 + 完成不自动关 + 失败回填按钮（采纳，用户已确认）**：明细可见、失败 key 可一键找回重试；代价是后端事件加一个下标字段 + 弹窗加一块结果区。

## 设计要点

### 后端（internal/handler/admin.go）

1. `importResult` 增加 `index int`（在去重后 items 数组中的下标）；`importAccounts` 的循环用 `for i, key := range items` 带入。
2. SSE progress 事件增加 `"index": result.index` 字段，其余不动（email/error/计数语义不变）。

### 前端（web/app.js + web/index.html）

3. 发送前前端按与后端一致的规则（按空白切分 + 去重）自留一份 `keys` 数组，用于把事件里的 `index` 映射回 key。
4. 导入弹窗（`modal-lg` 已是宽版）进度条下新增失败区 `#import-failures`（默认隐藏）：每条 progress 事件 `error` 非空时实时追加一行——有邮箱显示「邮箱 — 原因」，无邮箱显示「第 N 个 sessionKey — 原因」（N = index+1，**不展示 key 片段**，防泄漏）；同时收集对应的 key（index 有效时）供回填。
5. 完成后有失败时：**弹窗不自动关、输入框不清空**，失败区显示汇总并出现「把失败的 sessionKey 填回输入框」按钮；全部失败（failed==total）时加一句提示"全部失败可能是出口或网络问题，可填回后重试"。全成功时维持现状（清空、关窗、toast）。
6. 回填动作：textarea 替换为失败的 key（每行一个），清空失败区，toast 确认；用户改完可再次提交。再次打开弹窗或再次导入时失败区重置。
7. toast 维持现有汇总语义（成功 X 失败 Y），不重复罗列明细。

### 通用约束

- 新增固定文案补 zh/en 词条；带插值的整句按仓库惯例配 REGEX 规则（排在兜底规则之前——上次评审的教训）。
- Go 测试：SSE 流解析断言 progress 事件的 `index` 与 `email`/`error` 对应关系（httptest 读流式响应体）；批次记录的落库与查询接口走 handler 测试。前端无测试基建，`node --check` + 部署后手测。
- 部署目标 8789（新镜像 tag）；重启 8789 前先 `docker logs` 存旧日志并确认无在途请求（上次部署的教训）。

### 批次详情记录（2026-12-17 追加，用户提出"加一个导入批次详情记录？"）

8. 新表两张（AutoMigrate，同 `account_events` 先例）：`import_batches`（id/created_at/total/imported/failed/proxy_group_id）与 `import_batch_items`（id/batch_id/item_index/email/ok/reason）。~~不存原始 sessionKey~~
   **修订（2026-12-17 追加，用户提出"按批次导出到剪贴板，以逗号分隔"并确认）**：失败条目拿不到邮箱、唯一身份是 sessionKey，故 `import_batch_items` 增加 `session_key` 列**只存失败条目**的 key（成功条目的 key 已在账号表，不重复落库；100 批自动裁剪兜底）；「导入记录」弹窗每批加「复制失败 sessionKey」按钮，失败 key 以半角逗号连接写入剪贴板。记录 UI 仍以「第 N 个 sessionKey」指代、key 只进剪贴板；`GET /api/import-batches` 按设计带失败 key（管理接口 AdminAuth 保护，原"输出不含 key"约束相应修订：**SSE 流仍不得含 key**）。
9. 落库时机：批次 SSE 流的 done 事件前，由 handler 把整批结果写入（成功+失败都记，email 未知时置空串）；写完把批次日志顺带打进 slog（现状已有汇总行，保持）。
10. 保留策略：只留最近 100 批，插入后裁剪更旧的（比照日志保留思路，防表无限涨）。
11. 查询接口 `GET /api/import-batches`：返回最近若干批（默认 20），每批带 items 明细；响应不含 key、不含凭据。
12. UI 入口：账号页操作区新增「导入记录」按钮（「移除记录」旁边），弹窗版式照「移除记录」先例（960px、表格区滚动、表头吸顶）：每批一块——头行（时间/总数/成功/失败/默认分组），失败明细常显（第 N 个 key 或 email + 原因），成功明细折叠可展开（邮箱列表）。

## 边缘情况

- key 查询失败（无邮箱）是主要场景；保存失败（有邮箱）同样进清单。
- index 缺失或越界（前后端不同步的部署瞬间）：回填时跳过收集不到的 key，清单行照常显示"第 N 个"。
- 用户中途关闭弹窗：SSE 继续跑完（现状行为）；失败区随下次打开弹窗或重新导入重置。
- 客户端中途断开 SSE：批次落库在 done 发送前由 handler 完成，不受断开影响（记录照常留痕）。
- 重复 key 在后端入口去重（现状），回填的 key 再次提交即等同重试。
- 批次记录写入失败（DB 异常）：不影响导入结果返回，slog 报错即可（记录是留痕，不是关键路径）。

## 留给实现者

- 失败区 DOM 结构与样式按现有弹窗风格取近（batch-group-list / sub-delete-row 的行样式可复用）。
- SSE 事件解析的前端 keys 切分规则与后端 `strings.Fields` 保持一致（空白切分 + 去重），注释里互相点名。
