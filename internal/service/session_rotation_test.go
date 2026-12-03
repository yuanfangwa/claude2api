package service

import (
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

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
	t.Run("账号不存在静默放弃", func(t *testing.T) {
		testRepositoryDB(t)
		validated := &[]string{}
		orig := validateSessionKey
		validateSessionKey = func(key, proxy, identity string) (*UserInfo, error) { *validated = append(*validated, key); return &UserInfo{Email: identity}, nil }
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
