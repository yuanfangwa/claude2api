package service

import (
	"errors"
	"io"
	"strings"
	"testing"

	fhttp "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"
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
