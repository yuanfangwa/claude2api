package service

import (
	"os"
	"strings"
	"testing"

	"claude2api/internal/config"
	"claude2api/internal/repository"
)

const sampleSubscription = `proxies:
  - name: 香港 01
    type: ss
    server: 1.2.3.4
    port: 8388
  - name: 日本 02
    type: vmess
    server: 5.6.7.8
    port: 443
  - name: 美国 03
    type: trojan
    server: 9.8.7.6
    port: 443
proxy-groups: []
`

func TestParseClashSubscription(t *testing.T) {
	names, err := ParseClashSubscription([]byte(sampleSubscription))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(names) != 3 || names[0] != "香港 01" || names[2] != "美国 03" {
		t.Fatalf("节点提取异常: %v", names)
	}

	// 空 proxies：报错（订阅无效）。
	if _, err := ParseClashSubscription([]byte("proxies: []\n")); err == nil {
		t.Fatal("空订阅应报错")
	}
	// 坏 yaml：报错。
	if _, err := ParseClashSubscription([]byte("not: [valid")); err == nil {
		t.Fatal("坏 yaml 应报错")
	}
	// 缺 proxies 字段：报错。
	if _, err := ParseClashSubscription([]byte("port: 7890\n")); err == nil {
		t.Fatal("缺 proxies 应报错")
	}
}

func TestGenerateMihomoConfig(t *testing.T) {
	conf := string(GenerateMihomoConfig([]string{"香港 01", "日本 02"}, 40001, "https://sub.example.com/token"))
	// provider 段。
	if !strings.Contains(conf, "type: http") || !strings.Contains(conf, "https://sub.example.com/token") {
		t.Fatalf("缺少 provider 订阅段:\n%s", conf)
	}
	// 拉订阅的 UA 与后端一致（机场按 UA 下发格式）。
	if !strings.Contains(conf, "User-Agent:") || !strings.Contains(conf, subscriptionUserAgent) {
		t.Fatalf("provider 应带订阅 UA:\n%s", conf)
	}
	// 每节点一个端口，按序递增，绑定 127.0.0.1。
	if !strings.Contains(conf, "port: 40001") || !strings.Contains(conf, "port: 40002") {
		t.Fatalf("端口未按序生成:\n%s", conf)
	}
	if strings.Count(conf, "listen: 127.0.0.1") != 2 {
		t.Fatalf("listener 应绑定 127.0.0.1:\n%s", conf)
	}
	if !strings.Contains(conf, "proxy: 香港 01") || !strings.Contains(conf, "proxy: 日本 02") {
		t.Fatalf("listener 未绑定节点:\n%s", conf)
	}
	if strings.Contains(conf, "{sid}") {
		t.Fatal("配置不应含未替换占位符")
	}
}

func setupSyncTest(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.WriteFile("config.example.yaml", []byte("admin_password: local-test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config.Load()
	if err := repository.InitDB(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := repository.CloseDB(); err != nil {
			t.Error(err)
		}
	})
}
