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
