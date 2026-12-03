package service

import (
	"strings"

	fhttp "github.com/bogdanfinn/fhttp"
	tlsclient "github.com/bogdanfinn/tls-client"
)

// rotatedSessionKeyFromResponse 从上游响应的 Set-Cookie 中提取轮换后的 sessionKey。
// 仅信任 2xx 响应；cookie 名必须为 sessionKey 且值以 sk-ant- 开头，否则返回空串。
func rotatedSessionKeyFromResponse(resp *fhttp.Response) string {
	if resp == nil || resp.StatusCode < 200 || resp.StatusCode > 299 {
		return ""
	}
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "sessionKey" && strings.HasPrefix(cookie.Value, "sk-ant-") {
			return cookie.Value
		}
	}
	return ""
}

// rotationAwareClient 包装底层 HTTP 客户端，拦截响应中的 sessionKey 轮换。
// 代码库所有上游请求都经 Do() 发出，重写它即可覆盖全部调用点。
type rotationAwareClient struct {
	tlsclient.HttpClient
	onRotatedSessionKey func(newValue string)
}

func (c *rotationAwareClient) Do(req *fhttp.Request) (*fhttp.Response, error) {
	resp, err := c.HttpClient.Do(req)
	if err == nil && resp != nil {
		if newValue := rotatedSessionKeyFromResponse(resp); newValue != "" && c.onRotatedSessionKey != nil {
			c.onRotatedSessionKey(newValue)
		}
	}
	return resp, err
}
