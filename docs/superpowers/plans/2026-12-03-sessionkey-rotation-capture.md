# sessionKey 被动轮换捕获 实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 捕获 claude.ai 响应中轮换的 sessionKey，校验有效后替换存储，实现账号 cookie 自愈。

**Architecture:** 包装 `tlsclient.HttpClient` 接口、重写 `Do()` 作为唯一拦截点；捕获到候选 key 后异步执行"校验→条件持久化→清缓存客户端"。dispatcher 的 `clientFor()` 本就会在 key 变化时重建客户端，落库即自动生效。

**Tech Stack:** Go 1.27、bogdanfinn/tls-client + fhttp（Response.Cookies() 解析 Set-Cookie）、gorm + glebarez/sqlite（仓库已用）、标准库 `testing`。

**Spec:** `docs/superpowers/specs/2026-12-03-sessionkey-rotation-capture-design.md`

## Global Constraints

- 只信任 **2xx** 响应携带的 sessionKey；值必须以 `sk-ant-` 为前缀且与存储值不同。
- 校验**异步**执行，绝不阻塞当前请求/流式响应。
- 校验失败或 email 不一致 → **保留原 key**，只打日志，不替换。
- 校验通过 → 条件持久化（仅存储值≠候选值时写入）+ `invalidateCachedClient(email)` + info 日志。
- 任何日志不得出现完整 key（打码或不打 key）。
- 401→`expired` 现有行为不变；不改对外 API 与管理界面。
- 测试用标准库 `testing`、中文失败消息，与仓库现有风格一致（集成测试以环境变量跳过的模式不适用本功能，全部用假件单测）。
- 新文件 <400 行；注释用简体中文。

## Review Focus

1. **畸形 Set-Cookie**（空值、非 `key=value` 格式、超长值）→ 不得 panic，忽略该 cookie 并继续。测试：Task 1 的 `TestRotatedSessionKeyFromResponse/畸形行`。
2. **流式 SSE 响应中轮换**（Set-Cookie 随响应头先到）→ 捕获只读响应头，不读/不阻塞 body，`Do` 原样返回 resp。测试：Task 2 的 `TestRotationAwareClientPassthrough`（断言 body 原样可读、hook 已触发）。
3. **同账号重复/风暴候选**（多个相同候选、轮换后旧候选又到）→ 已同值直接跳过，per-email 互斥串行，不打爆校验请求。测试：Task 3 的 `TestValidateAndSwapSessionKey/候选与存储相同`。
4. **落库前账号被删** → `AccountByEmail` 返回 nil，静默放弃、不 panic。测试：Task 3 的 `TestValidateAndSwapSessionKey/账号不存在`。
5. **乱序候选**（旧候选在校验通过后到达）→ 无时间戳可判定新旧，接受"存储始终为某个已通过校验的有效 key"（旧 key 仍有效时被回写无害，下次真实轮换自愈）；不写测试，作为已知限制评审时人工确认。

---

### Task 1: 响应中提取轮换的 sessionKey

**Files:**
- Create: `internal/service/session_rotation.go`
- Test: `internal/service/session_rotation_test.go`

**Interfaces:**
- Produces: `func rotatedSessionKeyFromResponse(resp *fhttp.Response) string`（Task 2 依赖）。规则：非 2xx 返回 `""`；遍历 `resp.Cookies()`，`Name=="sessionKey"` 且 `strings.HasPrefix(Value, "sk-ant-")` 返回该值，否则 `""`。

- [ ] **Step 1: 写失败测试** `internal/service/session_rotation_test.go`

```go
package service

import (
	"testing"

	fhttp "github.com/bogdanfinn/fhttp"
)

func respWithCookie(status int, setCookies ...string) *fhttp.Response {
	resp := &fhttp.Response{StatusCode: status, Header: fhttp.Header{}}
	for _, sc := range setCookies {
		resp.Header.Add("Set-Cookie", sc)
	}
	return resp
}

func TestRotatedSessionKeyFromResponse(t *testing.T) {
	t.Run("2xx含sk-ant前缀的sessionKey", func(t *testing.T) {
		resp := respWithCookie(200, "sessionKey=sk-ant-sid01-NEW; Path=/; HttpOnly", "__cf_bm=abc; Path=/")
		if got := rotatedSessionKeyFromResponse(resp); got != "sk-ant-sid01-NEW" {
			t.Fatalf("应提取到新 key，得到 %q", got)
		}
	})
	t.Run("非2xx不信任", func(t *testing.T) {
		resp := respWithCookie(403, "sessionKey=sk-ant-sid01-NEW")
		if got := rotatedSessionKeyFromResponse(resp); got != "" {
			t.Fatalf("403 不应提取，得到 %q", got)
		}
	})
	t.Run("无sk-ant前缀不提取", func(t *testing.T) {
		resp := respWithCookie(200, "sessionKey=garbage")
		if got := rotatedSessionKeyFromResponse(resp); got != "" {
			t.Fatalf("非法前缀不应提取，得到 %q", got)
		}
	})
	t.Run("畸形Set-Cookie行不panic", func(t *testing.T) {
		resp := respWithCookie(200, "not-a-cookie", "sessionKey=", "sessionKey=sk-ant-sid01-NEW")
		if got := rotatedSessionKeyFromResponse(resp); got != "sk-ant-sid01-NEW" {
			t.Fatalf("畸形行应被忽略并继续，得到 %q", got)
		}
	})
	t.Run("无Set-Cookie返回空", func(t *testing.T) {
		if got := rotatedSessionKeyFromResponse(respWithCookie(200)); got != "" {
			t.Fatalf("应返回空，得到 %q", got)
		}
	})
}
```

- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/service/ -run TestRotatedSessionKeyFromResponse -v`
Expected: FAIL，`undefined: rotatedSessionKeyFromResponse`

- [ ] **Step 3: 实现 `rotatedSessionKeyFromResponse`** 于 `internal/service/session_rotation.go`（新建，含包名与 import：`log/slog`、`strings`、`sync`、`claude2api/internal/repository`、fhttp、tlsclient——本任务只需 fhttp、strings；先加 `package service` 与函数体，import 按需）。

- [ ] **Step 4: 运行确认通过**

Run: `go test ./internal/service/ -run TestRotatedSessionKeyFromResponse -v`
Expected: PASS（全部子测试）

- [ ] **Step 5: 提交**

```bash
git add internal/service/session_rotation.go internal/service/session_rotation_test.go
git commit -m "feat: 识别响应中的 sessionKey 轮换"
```

### Task 2: rotationAwareClient 包装器拦截 Do()

**Files:**
- Modify: `internal/service/session_rotation.go`
- Test: `internal/service/session_rotation_test.go`

**Interfaces:**
- Consumes: Task 1 的 `rotatedSessionKeyFromResponse`。
- Produces: `type rotationAwareClient struct { tlsclient.HttpClient; onRotatedSessionKey func(newValue string) }`，重写 `Do(req *fhttp.Request) (*fhttp.Response, error)`（Task 4 依赖）。注意：代码库仅通过 `client.Do()` 发请求，只保证 Do 路径拦截；嵌入接口的 Get/Head/Post 不经过重写，可接受。

- [ ] **Step 1: 写失败测试**（追加到 `session_rotation_test.go`）

```go
type fakeHTTPClient struct {
	tlsclient.HttpClient
	resp *fhttp.Response
	err  error
}

func (f *fakeHTTPClient) Do(*fhttp.Request) (*fhttp.Response, error) { return f.resp, f.err }

func TestRotationAwareClientDo(t *testing.T) {
	newReq := func() *fhttp.Request {
		req, _ := fhttp.NewRequest(fhttp.MethodGet, "https://claude.ai/api/account", nil)
		return req
	}
	t.Run("2xx轮换触发回调", func(t *testing.T) {
		inner := &fakeHTTPClient{resp: respWithCookie(200, "sessionKey=sk-ant-sid01-NEW")}
		var got []string
		wrapped := &rotationAwareClient{HttpClient: inner, onRotatedSessionKey: func(v string) { got = append(got, v) }}
		resp, err := wrapped.Do(newReq())
		if err != nil || len(got) != 1 || got[0] != "sk-ant-sid01-NEW" {
			t.Fatalf("回调应收到新 key，resp=%v err=%v got=%v", resp, err, got)
		}
	})
	t.Run("非2xx不触发回调", func(t *testing.T) {
		inner := &fakeHTTPClient{resp: respWithCookie(403, "sessionKey=sk-ant-sid01-NEW")}
		called := false
		wrapped := &rotationAwareClient{HttpClient: inner, onRotatedSessionKey: func(string) { called = true }}
		if _, err := wrapped.Do(newReq()); err != nil || called {
			t.Fatalf("403 不应触发回调，err=%v called=%v", err, called)
		}
	})
	t.Run("Do出错不触发回调且错误透传", func(t *testing.T) {
		inner := &fakeHTTPClient{err: errors.New("网络失败")}
		called := false
		wrapped := &rotationAwareClient{HttpClient: inner, onRotatedSessionKey: func(string) { called = true }}
		if _, err := wrapped.Do(newReq()); err == nil || called {
			t.Fatalf("错误应透传且不触发回调，err=%v called=%v", err, called)
		}
	})
	t.Run("回调为nil不panic", func(t *testing.T) {
		inner := &fakeHTTPClient{resp: respWithCookie(200, "sessionKey=sk-ant-sid01-NEW")}
		wrapped := &rotationAwareClient{HttpClient: inner}
		if _, err := wrapped.Do(newReq()); err != nil {
			t.Fatalf("不应出错: %v", err)
		}
	})
}

func TestRotationAwareClientPassthrough(t *testing.T) {
	inner := &fakeHTTPClient{resp: respWithCookie(200, "sessionKey=sk-ant-sid01-NEW")}
	inner.resp.Body = io.NopCloser(strings.NewReader("SSE-DATA"))
	triggered := false
	wrapped := &rotationAwareClient{HttpClient: inner, onRotatedSessionKey: func(string) { triggered = true }}
	req, _ := fhttp.NewRequest(fhttp.MethodGet, "https://claude.ai/api/organizations", nil)
	resp, err := wrapped.Do(req)
	if err != nil || !triggered {
		t.Fatalf("应透传且触发捕获，err=%v triggered=%v", err, triggered)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil || string(body) != "SSE-DATA" {
		t.Fatalf("body 应原样可读，body=%q err=%v", body, err)
	}
}
```

（需在测试文件补 import：`errors`、`io`、`strings`、`tlsclient "github.com/bogdanfinn/tls-client"`）

- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/service/ -run TestRotationAwareClient -v`
Expected: FAIL，`undefined: rotationAwareClient`

- [ ] **Step 3: 实现 `rotationAwareClient`** 于 `internal/service/session_rotation.go`：嵌入 `tlsclient.HttpClient`，字段 `onRotatedSessionKey func(newValue string)`；`Do` 中 `err == nil && resp != nil` 时提取并调用回调（回调可能为 nil），随后原样返回 `resp, err`。

- [ ] **Step 4: 运行确认通过**

Run: `go test ./internal/service/ -run TestRotationAwareClient -v`
Expected: PASS（含 Passthrough）

- [ ] **Step 5: 提交**

```bash
git add internal/service/session_rotation.go internal/service/session_rotation_test.go
git commit -m "feat: 包装 HTTP 客户端拦截轮换响应"
```

### Task 3: 校验并持久化 validateAndSwapSessionKey

**Files:**
- Modify: `internal/repository/db.go`（拆出可测的 `InitDBAt`）
- Modify: `internal/service/dispatcher.go`（新增 `invalidateCachedClient`）
- Modify: `internal/service/session_rotation.go`
- Test: `internal/service/session_rotation_test.go`

**Interfaces:**
- Consumes: `repository.UpdateAccount(email string, mutate func(*repository.Account)) bool`、`SessionKey(account *repository.Account) string`、`repository.AccountByEmail(email string) *repository.Account`、`repository.UpsertAccount(a *repository.Account) error`（均已存在）。
- Produces:
  - `func validateAndSwapSessionKey(email, proxy, candidate string)`——校验通过才替换；包级 `var validateSessionKey func(sessionKey, proxy, identity string) (*UserInfo, error)`（默认 `NewClaudeAI(...).GetUserInfo()`，测试可替换）。
  - `var startRotationCheck = func(email, proxy, candidate string) { go validateAndSwapSessionKey(email, proxy, candidate) }`（Task 4 依赖）。
  - `func invalidateCachedClient(email string)`（同包可见即可）。
  - `func repository.InitDBAt(path string) error`（Task 3 测试与未来测试依赖）。

- [ ] **Step 1: 写失败测试**（追加）

```go
func testRepositoryDB(t *testing.T) {
	t.Helper()
	if err := repository.InitDBAt(filepath.Join(t.TempDir(), "test.db")); err != nil {
		t.Fatalf("初始化测试数据库失败: %v", err)
	}
}

func seedClientCache(email, key string) {
	apiIndexLock.Lock()
	apiClients[email] = &accountClient{sessionKey: key}
	apiIndexLock.Unlock()
}

func cachedClientKey(email string) (string, bool) {
	apiIndexLock.Lock()
	defer apiIndexLock.Unlock()
	c, ok := apiClients[email]
	if !ok {
		return "", false
	}
	return c.sessionKey, true
}

func TestValidateAndSwapSessionKey(t *testing.T) {
	const email = "a@example.com"
	setup := func(t *testing.T, currentKey string) *[]string {
		t.Helper()
		testRepositoryDB(t)
		if err := repository.UpsertAccount(&repository.Account{
			Email:   email,
			Cookies: map[string]string{"sessionKey": currentKey},
		}); err != nil {
			t.Fatalf("造数失败: %v", err)
		}
		origValidate, origStart := validateSessionKey, startRotationCheck
		t.Cleanup(func() { validateSessionKey, startRotationCheck = origValidate, origStart })
		validated := &[]string{}
		validateSessionKey = func(key, proxy, identity string) (*UserInfo, error) {
			*validated = append(*validated, key)
			return &UserInfo{Email: identity}, nil
		}
		return validated
	}

	t.Run("校验通过则替换并清缓存", func(t *testing.T) {
		validated := setup(t, "sk-ant-sid01-OLD")
		seedClientCache(email, "sk-ant-sid01-OLD")
		validateAndSwapSessionKey(email, "", "sk-ant-sid01-NEW")
		acct := repository.AccountByEmail(email)
		if SessionKey(acct) != "sk-ant-sid01-NEW" {
			t.Fatalf("应已替换为新 key，得到 %q", SessionKey(acct))
		}
		if _, still := cachedClientKey(email); still {
			t.Fatalf("缓存客户端应被清除")
		}
		if len(*validated) != 1 || (*validated)[0] != "sk-ant-sid01-NEW" {
			t.Fatalf("应恰好校验一次候选 key，得到 %v", *validated)
		}
	})
	t.Run("email不一致拒绝替换", func(t *testing.T) {
		setup(t, "sk-ant-sid01-OLD")
		validateSessionKey = func(string, string, string) (*UserInfo, error) { return &UserInfo{Email: "other@example.com"}, nil }
		validateAndSwapSessionKey(email, "", "sk-ant-sid01-NEW")
		if got := SessionKey(repository.AccountByEmail(email)); got != "sk-ant-sid01-OLD" {
			t.Fatalf("应保留原 key，得到 %q", got)
		}
	})
	t.Run("校验出错保留原值", func(t *testing.T) {
		setup(t, "sk-ant-sid01-OLD")
		validateSessionKey = func(string, string, string) (*UserInfo, error) { return nil, errors.New("HTTP 403") }
		validateAndSwapSessionKey(email, "", "sk-ant-sid01-NEW")
		if got := SessionKey(repository.AccountByEmail(email)); got != "sk-ant-sid01-OLD" {
			t.Fatalf("应保留原 key，得到 %q", got)
		}
	})
	t.Run("候选与存储相同不校验", func(t *testing.T) {
		validated := setup(t, "sk-ant-sid01-OLD")
		validateAndSwapSessionKey(email, "", "sk-ant-sid01-OLD")
		if len(*validated) != 0 {
			t.Fatalf("同值不应触发校验，得到 %v", *validated)
		}
	})
	t.Run("账号不存在静默放弃", func(t *testing.T) {
		testRepositoryDB(t)
		validated := &[]string{}
		orig := validateSessionKey
		validateSessionKey = func(key, proxy, identity string) (*UserInfo, error) { *validated = append(*validated, key); return &UserInfo{Email: identity}, nil }
		t.Cleanup(func() { validateSessionKey = orig })
		validateAndSwapSessionKey("ghost@example.com", "", "sk-ant-sid01-NEW")
		if len(*validated) != 0 {
			t.Fatalf("无账号不应校验，得到 %v", *validated)
		}
	})
}
```

（补 import：`path/filepath`、`claude2api/internal/repository`）

- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/service/ -run TestValidateAndSwapSessionKey -v`
Expected: FAIL，`undefined: repository.InitDBAt`

- [ ] **Step 3: 实现**
  - `internal/repository/db.go`：把 gorm.Open、单连接、AutoMigrate、`db = conn` 的主体拆为 `func InitDBAt(path string) error`（DSN 拼接 `path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)"`）；`InitDB()` 保留 `os.MkdirAll(config.DataDir(), …)` 后调 `InitDBAt(config.DBPath())`。
  - `internal/service/dispatcher.go`：`func invalidateCachedClient(email string)`——`apiIndexLock` 保护下 `delete(apiClients, email)`。
  - `internal/service/session_rotation.go`：`validateSessionKey` 默认值、`startRotationCheck`、`rotationLocks sync.Map` 与 `validateAndSwapSessionKey`（签名与流程见上方 Interfaces；互斥用 `rotationLocks.LoadOrStore(email, &sync.Mutex{})`；持久化用 `repository.UpdateAccount`，mutate 内兜底 `a.Cookies == nil` 时初始化 map；成功后 `invalidateCachedClient(email)` + `slog.Info("[会话轮换] sessionKey 已轮换并持久化", "email", email)`；失败/不一致分支 `slog.Warn`，日志不带 key）。

- [ ] **Step 4: 运行确认通过**

Run: `go test ./internal/service/ -run TestValidateAndSwapSessionKey -v`
Expected: PASS（全部子测试）

- [ ] **Step 5: 提交**

```bash
git add internal/repository/db.go internal/service/dispatcher.go internal/service/session_rotation.go internal/service/session_rotation_test.go
git commit -m "feat: 校验并持久化轮换的 sessionKey"
```

### Task 4: 装配到 NewClaudeAI

**Files:**
- Modify: `internal/service/claude.go:44-70`（`NewClaudeAI`）
- Test: `internal/service/session_rotation_test.go`

**Interfaces:**
- Consumes: Task 2 的 `rotationAwareClient`、Task 3 的 `startRotationCheck`。
- Produces: `func newClaudeAIWithClient(client tlsclient.HttpClient, sessionKey, proxy, identity string, orgUUID ...string) *ClaudeAI`——`NewClaudeAI` 保留现有 client 构造（jar、SetCookies、proxy）后委托给它；wrapper 的回调为 `func(newValue string) { startRotationCheck(identity, proxy, newValue) }`。`ClaudeAI.client` 字段类型不变（`tlsclient.HttpClient`）。

- [ ] **Step 1: 写失败测试**（追加）

```go
func TestNewClaudeAIWiring(t *testing.T) {
	inner := &fakeHTTPClient{resp: respWithCookie(200)}
	var got struct{ email, proxy, candidate string }
	orig := startRotationCheck
	startRotationCheck = func(email, proxy, candidate string) { got = struct{ email, proxy, candidate string }{email, proxy, candidate} }
	t.Cleanup(func() { startRotationCheck = orig })

	ai := newClaudeAIWithClient(inner, "sk-ant-sid01-OLD", "http://127.0.0.1:7890", "a@example.com")
	wrapped, ok := ai.client.(*rotationAwareClient)
	if !ok {
		t.Fatalf("client 应为 rotationAwareClient，得到 %T", ai.client)
	}
	inner.resp.Header.Add("Set-Cookie", "sessionKey=sk-ant-sid01-NEW")
	req, _ := fhttp.NewRequest(fhttp.MethodGet, "https://claude.ai/api/account", nil)
	if _, err := wrapped.Do(req); err != nil {
		t.Fatalf("Do 不应出错: %v", err)
	}
	if got.email != "a@example.com" || got.proxy != "http://127.0.0.1:7890" || got.candidate != "sk-ant-sid01-NEW" {
		t.Fatalf("回调参数不符: %+v", got)
	}

	real := NewClaudeAI("sk-ant-sid01-OLD", "", "a@example.com")
	if _, ok := real.client.(*rotationAwareClient); !ok {
		t.Fatalf("NewClaudeAI 也应装配 wrapper，得到 %T", real.client)
	}
}
```

- [ ] **Step 2: 运行确认失败**

Run: `go test ./internal/service/ -run TestNewClaudeAIWiring -v`
Expected: FAIL，`undefined: newClaudeAIWithClient`

- [ ] **Step 3: 实现**：`claude.go` 中 `NewClaudeAI` 保留 jar/tls-client/proxy/SetCookies 构造，末尾改为 `return newClaudeAIWithClient(client, sessionKey, proxy, identity, orgUUID...)`；新增 `newClaudeAIWithClient`（签名见 Interfaces，装配 wrapper 与回调）。

- [ ] **Step 4: 运行确认通过**

Run: `go test ./internal/service/ -run TestNewClaudeAIWiring -v`
Expected: PASS

- [ ] **Step 5: 提交**

```bash
git add internal/service/claude.go internal/service/session_rotation_test.go
git commit -m "feat: 装配轮换捕获到 Claude Web 客户端"
```

### Task 5: 全量验证

**Files:** 无新改动（如需修复则修复后一并提交）

- [ ] **Step 1: 全量构建与静态检查**

Run: `go build ./... && go vet ./...`
Expected: 无输出（成功）

- [ ] **Step 2: 全量单测**（集成测试因缺 `CLAUDE_SESSION_KEY` 自动 skip）

Run: `go test ./... 2>&1 | tail -20`
Expected: 全部 ok，0 FAIL

- [ ] **Step 3: 确认无遗漏**

Run: `git log --oneline main..HEAD` 与 `git diff main..HEAD --stat`
Expected: 4 个 feat 提交 + 本计划的 2 个文档提交，改动集中在 `internal/service/session_rotation*.go`、`internal/service/claude.go`、`internal/service/dispatcher.go`、`internal/repository/db.go`、`docs/`、`cmd/cookietest/`
