package service

import (
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"claude2api/internal/config"
	"claude2api/internal/repository"

	"gopkg.in/yaml.v3"
)

const sampleSubscription = `proxies:
  - name: " 香港 01 "
    type: ss
    server: 1.2.3.4
    port: 8388
    cipher: aes-128-gcm
    password: node-secret
  - name: 日本 02
    type: vmess
    server: 5.6.7.8
    port: 443
    tls: true
  - name: 美国 03
    type: trojan
    server: 9.8.7.6
    port: 443
  - type: ss
    server: no-name
proxy-groups: []
`

func TestParseClashSubscription(t *testing.T) {
	nodes, err := ParseClashSubscription([]byte(sampleSubscription))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	if len(nodes) != 3 || nodes[0].Name != "香港 01" || nodes[2].Name != "美国 03" {
		t.Fatalf("节点提取异常（应去空白并跳过无名节点）: %+v", nodes)
	}
	// 节点的原始定义必须完整保留，才能原样写入 mihomo 配置。
	if nodes[0].Def["server"] != "1.2.3.4" || nodes[0].Def["password"] != "node-secret" || nodes[0].Def["name"] != "香港 01" {
		t.Fatalf("节点定义未完整保留: %+v", nodes[0].Def)
	}
	if nodes[1].Def["tls"] != true || nodes[1].Def["port"] != 443 {
		t.Fatalf("节点定义类型未保留: %+v", nodes[1].Def)
	}

	for name, data := range map[string]string{
		"空 proxies": "proxies: []\n",
		"坏 yaml":    "not: [valid",
		"缺 proxies": "port: 7890\n",
		"节点全无名":     "proxies:\n  - {type: ss, server: a}\n",
	} {
		if _, err := ParseClashSubscription([]byte(data)); err == nil {
			t.Errorf("%s 应报错", name)
		}
	}
}

// TestParseClashSubscriptionDedupesNames：mihomo 遇到重名节点会拒绝启动
// （"proxy X is the duplicate name"），一个重名就让全部出口失效，所以节点名必须在订阅内唯一。
func TestParseClashSubscriptionDedupesNames(t *testing.T) {
	nodes, err := ParseClashSubscription([]byte(`proxies:
  - {name: "香港 01", type: ss, server: a, port: 1}
  - {name: "香港 01", type: ss, server: b, port: 1}
  - {name: 日本 02, type: ss, server: c, port: 1}
  - {name: "香港 01 (2)", type: ss, server: d, port: 1}
`))
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	want := []string{"香港 01", "香港 01 (2)", "日本 02", "香港 01 (2) (2)"}
	names := make([]string, 0, len(nodes))
	for _, node := range nodes {
		names = append(names, node.Name)
		// 节点定义里的名称同步改写：listener 按名称引用节点。
		if node.Def["name"] != node.Name {
			t.Fatalf("节点定义名称未同步改写: %+v", node)
		}
	}
	if !slices.Equal(names, want) {
		t.Fatalf("重名节点应加后缀区分: %v want %v", names, want)
	}
}

func TestFetchSubscription(t *testing.T) {
	var gotAgent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAgent = r.Header.Get("User-Agent")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()

	// 机场按 UA 下发 clash 配置，Go 默认 UA 会被直接 403。
	_, err := FetchSubscription(srv.URL + "/link/secret-token?clash=1")
	if gotAgent != subscriptionUserAgent {
		t.Fatalf("应以 clash UA 拉取订阅: %q", gotAgent)
	}
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("应报告订阅返回的状态码: %v", err)
	}
	// 订阅链接带 token：错误信息不得回显地址。
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("错误信息不应回显订阅地址: %v", err)
	}

	// 网络错误的底层信息带完整 URL，只保留原因部分。
	if _, err = FetchSubscription("http://127.0.0.1:1/link/secret-token"); err == nil || strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("网络错误不应回显订阅地址: %v", err)
	}
	if _, err = FetchSubscription("not a url"); err == nil || strings.Contains(err.Error(), "not a url") {
		t.Fatalf("无效地址应报错且不回显: %v", err)
	}
}

func TestGenerateMihomoConfig(t *testing.T) {
	parsed, err := ParseClashSubscription([]byte(sampleSubscription))
	if err != nil {
		t.Fatal(err)
	}
	conf := string(GenerateMihomoConfig(PlanMihomoNodes(parsed, 40001, nil)))

	// 节点定义内联：每节点一个端口，按序递增，绑定 127.0.0.1，listener 以节点名引用。
	if !strings.Contains(conf, "server: 1.2.3.4") || !strings.Contains(conf, "port: 8388") {
		t.Fatalf("节点定义未内联:\n%s", conf)
	}
	if !strings.Contains(conf, "port: 40001") || !strings.Contains(conf, "port: 40002") || !strings.Contains(conf, "port: 40003") {
		t.Fatalf("端口未按序生成:\n%s", conf)
	}
	if strings.Count(conf, "listen: 127.0.0.1") != 3 {
		t.Fatalf("listener 应绑定 127.0.0.1:\n%s", conf)
	}
	// 回归：listener 引用的节点必须在配置内存在，否则 mihomo 报 "proxy xxx not found"。
	var roundTrip struct {
		Proxies []struct {
			Name string `yaml:"name"`
		} `yaml:"proxies"`
		Listeners []struct {
			Proxy string `yaml:"proxy"`
		} `yaml:"listeners"`
	}
	if err := yaml.Unmarshal([]byte(conf), &roundTrip); err != nil {
		t.Fatalf("生成的配置不是合法 yaml: %v", err)
	}
	defined := map[string]bool{}
	for _, p := range roundTrip.Proxies {
		defined[p.Name] = true
	}
	if len(roundTrip.Listeners) != 3 {
		t.Fatalf("应有三条 listener: %+v", roundTrip.Listeners)
	}
	for _, l := range roundTrip.Listeners {
		if !defined[l.Proxy] {
			t.Fatalf("listener 引用的节点 %q 未内联定义:\n%s", l.Proxy, conf)
		}
	}
	// 回归：不得使用 proxy-provider——节点被机场改名/下线后策略组为空会回落 DIRECT，
	// 把服务器真实出口暴露给上游。
	if strings.Contains(conf, "proxy-providers") || strings.Contains(conf, "DIRECT") {
		t.Fatalf("不应依赖 provider 或出现直连:\n%s", conf)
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

// planNames 把节点名包装成带最小定义的订阅节点并分配端口（测试用）。
func planNames(names []string, portStart int, blockedKeywords []string) []MihomoNode {
	nodes := make([]ClashNode, 0, len(names))
	for _, name := range names {
		nodes = append(nodes, ClashNode{Name: name, Def: map[string]any{"name": name, "type": "http", "server": "127.0.0.1", "port": 9}})
	}
	return PlanMihomoNodes(nodes, portStart, blockedKeywords)
}
