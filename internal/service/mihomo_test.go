package service

import (
	"os"
	"strconv"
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
	// 每节点一个端口，按序递增，绑定 127.0.0.1。
	if !strings.Contains(conf, "port: 40001") || !strings.Contains(conf, "port: 40002") {
		t.Fatalf("端口未按序生成:\n%s", conf)
	}
	if strings.Count(conf, "bind-address: 127.0.0.1") != 2 {
		t.Fatalf("listener 应绑定 127.0.0.1:\n%s", conf)
	}
	if !strings.Contains(conf, "proxy: 香港 01") || !strings.Contains(conf, "proxy: 日本 02") {
		t.Fatalf("listener 未绑定节点:\n%s", conf)
	}
	// 订阅 URL 不应出现在 listeners 之外的多余位置（不校验具体次数，只校验存在）。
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

func TestSyncMihomoGroups(t *testing.T) {
	setupSyncTest(t)

	// 首次同步：3 节点建 3 组，端口从 40001 递增。
	stats, err := SyncMihomoGroups([]string{"香港 01", "日本 02", "美国 03"}, 40001)
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if stats.Created != 3 || stats.Updated != 0 || stats.Disabled != 0 {
		t.Fatalf("首次同步统计异常: %+v", stats)
	}
	groups := repository.ListProxyGroups()
	if len(groups) != 3 {
		t.Fatalf("应建 3 组: %d", len(groups))
	}
	for i, g := range groups {
		want := "socks5://127.0.0.1:" + strconv.Itoa(40001+i)
		if g.ProxyURL != want {
			t.Fatalf("组 %d 端口异常: %s want %s", i, g.ProxyURL, want)
		}
		if g.Note != "mihomo:"+g.Name {
			t.Fatalf("组 note 标记异常: %+v", g)
		}
		if !g.Enabled {
			t.Fatalf("新组应启用: %+v", g)
		}
	}

	// 二次同步（相同节点）：幂等，无任何变更。
	stats, err = SyncMihomoGroups([]string{"香港 01", "日本 02", "美国 03"}, 40001)
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if stats.Created != 0 || stats.Updated != 0 || stats.Disabled != 0 || len(repository.ListProxyGroups()) != 3 {
		t.Fatalf("重复同步应幂等零变更: %+v", stats)
	}

	// 节点缩减：消失的组被禁用（不删除），存活组无变更。
	stats, err = SyncMihomoGroups([]string{"香港 01"}, 40001)
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if stats.Disabled != 2 || stats.Updated != 0 || stats.Created != 0 {
		t.Fatalf("节点缩减统计异常: %+v", stats)
	}
	for _, g := range repository.ListProxyGroups() {
		if g.Name == "日本 02" || g.Name == "美国 03" {
			if g.Enabled {
				t.Fatalf("消失节点的组应禁用: %+v", g)
			}
			continue
		}
		if !g.Enabled {
			t.Fatalf("存活节点组应保持启用: %+v", g)
		}
	}
}

func TestSyncMihomoGroupsNameConflict(t *testing.T) {
	setupSyncTest(t)

	// 预置一个手动组占用节点名。
	manual := &repository.ProxyGroup{Name: "香港 01", ProxyURL: "socks5://manual:1", Enabled: true, Note: "手动"}
	if err := repository.UpsertProxyGroup(manual); err != nil {
		t.Fatal(err)
	}

	stats, err := SyncMihomoGroups([]string{"香港 01"}, 40001)
	if err != nil {
		t.Fatalf("同步失败: %v", err)
	}
	if stats.Created != 1 {
		t.Fatalf("应新建一组（重名加后缀）: %+v", stats)
	}
	// 手动组不受影响；新组名带后缀。
	if g, _ := repository.ProxyGroupByID(manual.ID); g.Note != "手动" || g.ProxyURL != "socks5://manual:1" {
		t.Fatalf("手动组被同步污染: %+v", g)
	}
	found := false
	for _, g := range repository.ListProxyGroups() {
		if strings.HasPrefix(g.Note, "mihomo:香港 01") {
			found = true
			if g.Name == "香港 01" {
				t.Fatal("重名节点组未加后缀")
			}
		}
	}
	if !found {
		t.Fatal("未找到 mihomo 标记的组")
	}
}
