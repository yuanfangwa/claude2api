package service

import (
	"strings"

	fhttp "github.com/bogdanfinn/fhttp"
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
