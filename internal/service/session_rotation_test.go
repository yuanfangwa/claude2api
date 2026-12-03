package service

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"

	"claude2api/internal/repository"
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
	t.Run("超长候选返回空", func(t *testing.T) {
		longKey := skAntPrefix + strings.Repeat("a", 260)
		resp := respWithCookie(200, sessionKeyName+"="+longKey+"; Path=/; HttpOnly")
		if got := rotatedSessionKeyFromResponse(resp); got != "" {
			t.Fatalf("超长候选（%d 字符）不应提取，得到长度 %d", len(longKey), len(got))
		}
	})
}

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

func testRepositoryDB(t *testing.T) {
	t.Helper()
	if err := repository.InitDBAt(filepath.Join(t.TempDir(), "test.db")); err != nil {
		t.Fatalf("初始化测试数据库失败: %v", err)
	}
	t.Cleanup(func() { _ = repository.CloseDB() })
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
		validateAndSwapSessionKey(email, "", "sk-ant-sid01-NEWNEW")
		acct := repository.AccountByEmail(email)
		if SessionKey(acct) != "sk-ant-sid01-NEWNEW" {
			t.Fatalf("应已替换为新 key，得到 %q", SessionKey(acct))
		}
		if _, still := cachedClientKey(email); still {
			t.Fatalf("缓存客户端应被清除")
		}
		if len(*validated) != 1 || (*validated)[0] != "sk-ant-sid01-NEWNEW" {
			t.Fatalf("应恰好校验一次候选 key，得到 %v", *validated)
		}
	})
	t.Run("email不一致拒绝替换", func(t *testing.T) {
		setup(t, "sk-ant-sid01-OLD")
		validateSessionKey = func(string, string, string) (*UserInfo, error) { return &UserInfo{Email: "other@example.com"}, nil }
		validateAndSwapSessionKey(email, "", "sk-ant-sid01-NEWNEW")
		if got := SessionKey(repository.AccountByEmail(email)); got != "sk-ant-sid01-OLD" {
			t.Fatalf("应保留原 key，得到 %q", got)
		}
	})
	t.Run("校验出错保留原值", func(t *testing.T) {
		setup(t, "sk-ant-sid01-OLD")
		validateSessionKey = func(string, string, string) (*UserInfo, error) { return nil, errors.New("HTTP 403") }
		validateAndSwapSessionKey(email, "", "sk-ant-sid01-NEWNEW")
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
	t.Run("超长候选拒收", func(t *testing.T) {
		validated := setup(t, "sk-ant-sid01-OLD")
		longKey := skAntPrefix + strings.Repeat("x", 260)
		validateAndSwapSessionKey(email, "", longKey)
		if got := SessionKey(repository.AccountByEmail(email)); got != "sk-ant-sid01-OLD" {
			t.Fatalf("超长候选（%d 字符）应拒收，存储变为 %q", len(longKey), got)
		}
		if len(*validated) != 0 {
			t.Fatalf("超长候选不应触发校验，得到 %v", *validated)
		}
	})
	t.Run("账号不存在静默放弃", func(t *testing.T) {
		testRepositoryDB(t)
		validated := &[]string{}
		orig := validateSessionKey
		validateSessionKey = func(key, proxy, identity string) (*UserInfo, error) {
			*validated = append(*validated, key)
			return &UserInfo{Email: identity}, nil
		}
		t.Cleanup(func() { validateSessionKey = orig })
		validateAndSwapSessionKey("ghost@example.com", "", "sk-ant-sid01-NEWNEW")
		if len(*validated) != 0 {
			t.Fatalf("无账号不应校验，得到 %v", *validated)
		}
	})
}

func TestNewClaudeAIWiring(t *testing.T) {
	inner := &fakeHTTPClient{resp: respWithCookie(200)}
	var got struct {
		email, proxy, candidate string
	}
	orig := startRotationCheck
	startRotationCheck = func(email, proxy, candidate string) {
		got = struct {
			email, proxy, candidate string
		}{email, proxy, candidate}
	}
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

// ---- 并发、默认异步路径与日志脱敏（最终评审并入）----

var (
	skOld    = "sk-ant-" + "reviewold000000000"
	skA      = "sk-ant-" + "reviewA00000000000"
	skB      = "sk-ant-" + "reviewB00000000000"
	skManual = "sk-ant-" + "reviewManual00000"
)

// rotationFixture 造库 + 造账号 + 保存/恢复接缝，供并发与异步路径测试复用。
func rotationFixture(t *testing.T, email, key string) {
	t.Helper()
	testRepositoryDB(t)
	if err := repository.UpsertAccount(&repository.Account{Email: email, Cookies: map[string]string{sessionKeyName: key}}); err != nil {
		t.Fatalf("造数失败: %v", err)
	}
	origValidate, origStart := validateSessionKey, startRotationCheck
	t.Cleanup(func() { validateSessionKey, startRotationCheck = origValidate, origStart })
}

func storedKey(email string) string { return SessionKey(repository.AccountByEmail(email)) }

func waitStored(t *testing.T, email, want string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if storedKey(email) == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("超时：存储 = %q，期望 %q", storedKey(email), want)
}

// 32 个 goroutine 携带同一候选并发进入：应恰好校验一次。
func TestValidateAndSwapConcurrentSameCandidateValidatesOnce(t *testing.T) {
	const email = "same@example.com"
	rotationFixture(t, email, skOld)
	var calls atomic.Int32
	validateSessionKey = func(key, proxy, identity string) (*UserInfo, error) {
		calls.Add(1)
		time.Sleep(30 * time.Millisecond)
		return &UserInfo{Email: identity}, nil
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			validateAndSwapSessionKey(email, "", skA)
		}()
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("并发同候选：校验次数 = %d，期望 1", got)
	}
	if got := storedKey(email); got != skA {
		t.Fatalf("并发同候选：存储未落到候选 A")
	}
}

// 两个不同候选并发进入：校验不得重叠（互斥必须覆盖网络校验全程）。
func TestValidateAndSwapDifferentCandidatesSerialized(t *testing.T) {
	const email = "diff@example.com"
	rotationFixture(t, email, skOld)
	var inflight, overlaps, calls atomic.Int32
	validateSessionKey = func(key, proxy, identity string) (*UserInfo, error) {
		if inflight.Add(1) > 1 {
			overlaps.Add(1)
		}
		calls.Add(1)
		time.Sleep(20 * time.Millisecond)
		inflight.Add(-1)
		return &UserInfo{Email: identity}, nil
	}
	const trials = 10
	for range trials {
		if !repository.UpdateAccount(email, func(a *repository.Account) { a.Cookies[sessionKeyName] = skOld }) {
			t.Fatal("重置存储失败")
		}
		var wg sync.WaitGroup
		for _, candidate := range []string{skA, skB} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				validateAndSwapSessionKey(email, "", candidate)
			}()
		}
		wg.Wait()
	}
	if got := overlaps.Load(); got != 0 {
		t.Fatalf("不同候选并发：校验重叠 %d 次，期望 0", got)
	}
	if got := calls.Load(); got != 2*trials {
		t.Fatalf("不同候选并发：校验次数 = %d，期望 %d", got, 2*trials)
	}
	final := storedKey(email)
	t.Logf("不同候选并发：重叠 0 次，最终存储为候选 %s（两种到达顺序都被接受）", map[bool]string{final == skA: "A", final == skB: "B"}[true])
}

// 默认接缝（startRotationCheck == nil）：触发方不得被校验阻塞，且校验最终异步落库。
func TestDefaultAsyncDispatchDoesNotBlockCaller(t *testing.T) {
	const email = "async@example.com"
	rotationFixture(t, email, skOld)
	startRotationCheck = nil
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	validateSessionKey = func(key, proxy, identity string) (*UserInfo, error) {
		entered <- struct{}{}
		<-release
		return &UserInfo{Email: identity}, nil
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		dispatchRotationCheck(email, "", skA)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("默认路径：dispatchRotationCheck 被校验阻塞")
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("默认路径：异步校验未启动")
	}
	if got := storedKey(email); got != skOld {
		t.Fatalf("默认路径：校验未返回前存储已变化")
	}
	close(release)
	waitStored(t, email, skA)
}

// 真实装配（newClaudeAIWithClient）+ 默认接缝：Do 在校验挂起时必须立即返回。
func TestWiredClientDoesNotBlockOnValidation(t *testing.T) {
	const email = "wired@example.com"
	rotationFixture(t, email, skOld)
	startRotationCheck = nil
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	validateSessionKey = func(key, proxy, identity string) (*UserInfo, error) {
		entered <- struct{}{}
		<-release
		return &UserInfo{Email: identity}, nil
	}
	inner := &fakeHTTPClient{resp: respWithCookie(200, sessionKeyName+"="+skA+"; Path=/; HttpOnly")}
	inner.resp.Body = io.NopCloser(strings.NewReader("SSE-DATA"))
	ai := newClaudeAIWithClient(inner, skOld, "", email)
	req, err := fhttp.NewRequest(fhttp.MethodGet, "https://claude.ai/api/organizations", nil)
	if err != nil {
		t.Fatal(err)
	}
	seedClientCache(email, skOld)

	started := time.Now()
	resp, err := ai.client.Do(req)
	elapsed := time.Since(started)
	if err != nil || resp == nil {
		t.Fatalf("装配路径：Do 出错 err=%v resp=%v", err, resp)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("装配路径：异步校验未启动")
	}
	if got := storedKey(email); got != skOld {
		t.Fatalf("装配路径：校验未返回前存储已变化")
	}
	t.Logf("装配路径：校验挂起期间 Do 用时 %v；存储保持旧值", elapsed)

	close(release)
	waitStored(t, email, skA)
	if _, still := cachedClientKey(email); still {
		t.Fatal("装配路径：落库后缓存客户端应被清除")
	}
}

// 取证：校验在途期间管理员手工重导入，CAS 应保留手工导入值（现状记录，不断言）。
func TestManualReimportDuringValidationProbe(t *testing.T) {
	const email = "clobber@example.com"
	rotationFixture(t, email, skOld)
	validateSessionKey = func(key, proxy, identity string) (*UserInfo, error) {
		manual := &repository.Account{Email: email, Cookies: map[string]string{sessionKeyName: skManual}}
		if err := repository.UpsertAccount(manual); err != nil {
			t.Errorf("模拟手工导入失败: %v", err)
		}
		return &UserInfo{Email: identity}, nil
	}
	validateAndSwapSessionKey(email, "", skA)
	t.Logf("取证：校验在途期间手工导入另一把 key，校验结束后存储 = 手工导入值? %v", storedKey(email) == skManual)
}

// 取证：校验在成功/失败/归属不符三条路径上都不含完整 key。
func TestValidationLogsDoNotLeakKey(t *testing.T) {
	const email = "logs@example.com"
	rotationFixture(t, email, skOld)
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	validateSessionKey = func(string, string, string) (*UserInfo, error) {
		return nil, errors.New("HTTP 403")
	}
	validateAndSwapSessionKey(email, "", skA) // 失败路径
	validateSessionKey = func(string, string, string) (*UserInfo, error) {
		return &UserInfo{Email: "other@example.com"}, nil
	}
	validateAndSwapSessionKey(email, "", skA) // 归属不符路径
	validateSessionKey = func(key, proxy, identity string) (*UserInfo, error) {
		return &UserInfo{Email: identity}, nil
	}
	validateAndSwapSessionKey(email, "", skA)               // 成功路径
	validateAndSwapSessionKey(email, "", "no-prefix-value") // 前缀守卫
	for _, secret := range []string{skA, skOld} {
		if strings.Contains(buf.String(), secret) {
			t.Fatalf("日志泄露完整 key；输出行数 %d", strings.Count(buf.String(), "\n"))
		}
	}
	t.Logf("日志取证：三条路径共 %d 行，均不含完整 key", strings.Count(buf.String(), "\n"))
}
