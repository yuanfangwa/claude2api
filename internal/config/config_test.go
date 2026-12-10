package config

import (
	"os"
	"slices"
	"testing"
)

func loadFrom(t *testing.T, yaml string) Settings {
	t.Helper()
	t.Chdir(t.TempDir())
	if err := os.WriteFile("config.example.yaml", []byte("admin_password: local-test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if yaml != "" {
		if err := os.WriteFile("config.yaml", []byte(yaml), 0600); err != nil {
			t.Fatal(err)
		}
	}
	Load()
	return Get()
}

func TestParseBlockedRegions(t *testing.T) {
	got := parseBlockedRegions(" 香港, HK，台湾；JP\nhk,  ，")
	want := []string{"香港", "HK", "台湾", "JP"}
	if !slices.Equal(got, want) {
		t.Fatalf("解析结果异常: %v want %v", got, want)
	}
	if len(parseBlockedRegions("  ")) != 0 {
		t.Fatal("空白输入应得到空列表")
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg := loadFrom(t, "")

	if !cfg.MihomoEnabled {
		t.Error("内置 mihomo 应默认开启，否则同步后节点端口不会监听")
	}
	if cfg.MihomoPortStart != 40001 {
		t.Errorf("端口起点默认值异常: %d", cfg.MihomoPortStart)
	}

	blocked := BlockedRegionList()
	for _, keyword := range []string{"香港", "HK", "中国", "CN", "澳门", "MO", "俄罗斯", "RU"} {
		if !slices.Contains(blocked, keyword) {
			t.Errorf("默认禁用地区应包含 %q: %v", keyword, blocked)
		}
	}
	// 台湾在 Anthropic 官方支持名单内，不得出现在默认禁用地区里。
	for _, keyword := range []string{"台湾", "TW", "Taiwan"} {
		if slices.Contains(blocked, keyword) {
			t.Errorf("默认禁用地区不应包含 %q: %v", keyword, blocked)
		}
	}
}

func TestLoadExplicitOverrides(t *testing.T) {
	cfg := loadFrom(t, "mihomo_enabled: false\nblocked_regions: \"\"\n")
	if cfg.MihomoEnabled {
		t.Error("显式关闭应生效")
	}
	if len(BlockedRegionList()) != 0 {
		t.Errorf("显式清空后不应回填默认名单: %v", BlockedRegionList())
	}
}
