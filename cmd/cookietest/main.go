// 一次性诊断程序：验证 claude.ai 是否会在响应中轮换/续期 sessionKey。
// 用法：TEST_SESSION_KEY=xxx TEST_PROXY=xxx go run ./cmd/cookietest
// 只发起 GET 请求，不写任何数据；结果输出到 stdout，敏感值截断。
package main

import (
	"fmt"
	"net/url"
	"os"

	fhttp "github.com/bogdanfinn/fhttp"
	"github.com/bogdanfinn/fhttp/cookiejar"
	tlsclient "github.com/bogdanfinn/tls-client"
	"github.com/bogdanfinn/tls-client/profiles"
)

const baseURL = "https://claude.ai"

func mask(v string) string {
	if len(v) <= 12 {
		return "***"
	}
	return v[:12] + "...[REDACTED]"
}

func newClient(sessionKey, proxy string) tlsclient.HttpClient {
	jar, _ := cookiejar.New(nil)
	client, err := tlsclient.NewHttpClient(tlsclient.NewNoopLogger(),
		tlsclient.WithClientProfile(profiles.Chrome_146),
		tlsclient.WithTimeoutSeconds(60),
		tlsclient.WithCookieJar(jar),
		tlsclient.WithInsecureSkipVerify(),
	)
	if err != nil {
		panic(err)
	}
	if proxy != "" {
		_ = client.SetProxy(proxy)
	}
	if u, parseErr := url.Parse(baseURL); parseErr == nil {
		client.SetCookies(u, []*fhttp.Cookie{{Name: "sessionKey", Value: sessionKey, Domain: "claude.ai"}})
	}
	return client
}

func dumpResp(label string, resp *fhttp.Response, sentKey string) {
	fmt.Printf("\n=== %s: HTTP %d ===\n", label, resp.StatusCode)
	found := false
	for _, sc := range resp.Header.Values("Set-Cookie") {
		// 解析出 cookie 名和值（值截断）
		name := sc
		for i := 0; i < len(sc); i++ {
			if sc[i] == '=' {
				name = sc[:i]
				break
			}
		}
		value := ""
		rest := sc
		if i := indexByte(sc, '='); i >= 0 {
			if j := indexByte(sc[i:], ';'); j >= 0 {
				value = sc[i+1 : i+j]
				rest = sc[i+j+1:]
			} else {
				value = sc[i+1:]
				rest = ""
			}
		}
		note := ""
		if name == "sessionKey" {
			found = true
			if value == sentKey {
				note = "  <== 值与发送的一致（未轮换）"
			} else {
				note = "  <== 值发生变化（已轮换！旧值可能失效）"
			}
		}
		fmt.Printf("Set-Cookie: %s=%s; %s%s\n", name, mask(value), rest, note)
	}
	if !found {
		fmt.Println("Set-Cookie: （响应未下发 sessionKey）")
	}
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

func main() {
	key := os.Getenv("TEST_SESSION_KEY")
	proxy := os.Getenv("TEST_PROXY")
	if key == "" {
		fmt.Println("缺少 TEST_SESSION_KEY")
		os.Exit(1)
	}
	fmt.Printf("发送 sessionKey: %s，proxy: %v\n", mask(key), proxy != "")

	client := newClient(key, proxy)
	headers := map[string]string{
		"user-agent":         "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/149.0.0.0 Safari/537.36",
		"accept":             "application/json",
		"accept-language":    "en-US,en;q=0.9",
		"sec-fetch-dest":     "empty",
		"sec-fetch-mode":     "cors",
		"sec-fetch-site":     "same-origin",
		"referer":            baseURL + "/new",
	}

	for _, path := range []string{"/api/account", "/api/organizations", "/new"} {
		req, err := fhttp.NewRequest(fhttp.MethodGet, baseURL+path, nil)
		if err != nil {
			fmt.Println("构造请求失败:", err)
			continue
		}
		if path == "/new" {
			req.Header.Set("accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
			req.Header.Set("sec-fetch-dest", "document")
			req.Header.Set("sec-fetch-mode", "navigate")
		} else {
			for k, v := range headers {
				req.Header.Set(k, v)
			}
		}
		resp, err := client.Do(req)
		if err != nil {
			fmt.Printf("\n=== %s: 请求失败: %v ===\n", path, err)
			continue
		}
		dumpResp(path, resp, key)
		resp.Body.Close()
	}

	// 请求完成后检查 jar 里 sessionKey 的最终值
	fmt.Println("\n=== 结束 ===")
}
