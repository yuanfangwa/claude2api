package service

import (
	"os"
	"strings"
	"testing"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

func setupResolutionTest(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.WriteFile("config.example.yaml", []byte("admin_password: local-test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config.Load()
	config.Update(map[string]any{"proxy": "http://global-proxy:7890"})
	if err := repository.InitDB(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		apiIndexLock.Lock()
		apiClients = map[string]*accountClient{}
		apiIndexLock.Unlock()
		if err := repository.CloseDB(); err != nil {
			t.Error(err)
		}
	})
}

func TestResolveAccountProxy(t *testing.T) {
	setupResolutionTest(t)
	global := config.Get().Proxy

	// 未分组：回退全局代理。
	if got := ResolveAccountProxy("a@example.com", 0); got != global {
		t.Fatalf("未分组应回退全局代理: got %q want %q", got, global)
	}

	// 静态组（无占位符）：原样返回组地址。
	static := &repository.ProxyGroup{Name: "静态组", ProxyURL: "socks5://u:p@5.6.7.8:1080", Enabled: true}
	if err := repository.UpsertProxyGroup(static); err != nil {
		t.Fatalf("建组失败: %v", err)
	}
	if got := ResolveAccountProxy("a@example.com", static.ID); got != static.ProxyURL {
		t.Fatalf("静态组应原样返回: got %q", got)
	}

	// sticky 组：同账号稳定、不同账号不同、结果不含占位符。
	sticky := &repository.ProxyGroup{Name: "旋转组", ProxyURL: "http://u:p@gateway.example:31280/{sid}", Enabled: true}
	if err := repository.UpsertProxyGroup(sticky); err != nil {
		t.Fatalf("建组失败: %v", err)
	}
	s1 := ResolveAccountProxy("x@example.com", sticky.ID)
	s2 := ResolveAccountProxy("x@example.com", sticky.ID)
	if s1 != s2 || strings.Contains(s1, "{sid}") {
		t.Fatalf("sticky 会话应稳定且不含占位符: %q vs %q", s1, s2)
	}
	if ResolveAccountProxy("y@example.com", sticky.ID) == s1 {
		t.Fatal("不同账号应派生不同 sid")
	}

	// 脏绑定（组不存在）：回退全局并继续服务。
	if got := ResolveAccountProxy("z@example.com", 99999); got != global {
		t.Fatalf("脏绑定应回退全局代理: got %q want %q", got, global)
	}
}

func TestMaskProxyURL(t *testing.T) {
	cases := []struct{ in, want string }{
		{"socks5://user:pass@h:1080", "socks5://user:***@h:1080"},
		{"http://onlyuser@h:8080", "http://onlyuser@h:8080"},
		{"http://h:8080", "http://h:8080"},
		{"not a url", "not a url"},
	}
	for _, tc := range cases {
		if got := MaskProxyURL(tc.in); got != tc.want {
			t.Errorf("MaskProxyURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// 脱敏结果不得包含原密码。
	if strings.Contains(MaskProxyURL("socks5://u:secret-pw@h:1080"), "secret-pw") {
		t.Fatal("脱敏结果泄漏了密码")
	}
}
