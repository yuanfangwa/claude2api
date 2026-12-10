package service

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeMihomoTestBody 是假 mihomo 校验模式的判定逻辑：配置含 "unknownproto" 即不可加载。
const fakeMihomoTestBody = `if grep -q unknownproto "$conf"; then exit 1; fi
exit 0
`

// installFakeMihomo 在 PATH 最前面放一个假 mihomo：校验模式（-t）执行 testBody 判定配置
// 是否可加载，正常启动时执行 run。真二进制只在镜像里有，单测用假货覆盖流程与分支。
func installFakeMihomo(t *testing.T, testBody, run string) {
	t.Helper()
	script := "#!/bin/sh\n" +
		"mode=\"\"\n" +
		"while [ $# -gt 0 ]; do\n" +
		"  case \"$1\" in\n" +
		"    -t) mode=t ;;\n" +
		"    -f) shift; conf=\"$1\" ;;\n" +
		"  esac\n" +
		"  shift\n" +
		"done\n" +
		"if [ \"$mode\" = t ]; then\n" +
		testBody +
		"fi\n" +
		run + "\n"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "mihomo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestValidateMihomoNodes(t *testing.T) {
	setupSyncTest(t)
	installFakeMihomo(t, fakeMihomoTestBody, "exec sleep 60")
	good := planNames([]string{"日本 01", "美国 02"}, 40001, nil)
	bad := MihomoNode{
		Name: "坏节点", Port: 40003,
		Def: map[string]any{"name": "坏节点", "type": "unknownproto", "server": "a", "port": 1},
	}

	// 整份配置能加载：原样返回，不剔除任何节点。
	kept, dropped, err := ValidateMihomoNodes(good)
	if err != nil || len(kept) != 2 || len(dropped) != 0 {
		t.Fatalf("配置可加载时不应剔除节点: kept=%+v dropped=%v err=%v", kept, dropped, err)
	}

	// 有加载不了的节点：逐节点定位后剔除，其余照常可用。
	kept, dropped, err = ValidateMihomoNodes(append(slices.Clone(good), bad))
	if err != nil || len(kept) != 2 || !slices.Equal(dropped, []string{"坏节点"}) {
		t.Fatalf("应只剔除加载不了的节点: kept=%+v dropped=%v err=%v", kept, dropped, err)
	}

	// 全部加载不了：报错，不产出空配置。
	if _, _, err = ValidateMihomoNodes([]MihomoNode{bad}); err == nil {
		t.Fatal("全部节点不可加载应报错")
	}

	// 单个节点都能加载、合在一起却不行：定位不出坏节点，只能整体判为不可用。
	installFakeMihomo(t, "if grep -q 日本 \"$conf\" && grep -q 美国 \"$conf\"; then exit 1; fi\nexit 0\n", "exec sleep 60")
	if _, _, err = ValidateMihomoNodes(good); err == nil {
		t.Fatal("剔除后整份配置仍不可加载应报错")
	}
}

// TestValidateMihomoNodesLive 用真实 mihomo 二进制验证应用前校验（重名加后缀、不支持的
// 类型被剔除）。默认跳过，需要显式指定二进制才运行：
//
//	MIHOMO_LIVE_BIN=/usr/bin/mihomo go test ./internal/service/ -run TestValidateMihomoNodesLive -v
func TestValidateMihomoNodesLive(t *testing.T) {
	bin := os.Getenv("MIHOMO_LIVE_BIN")
	if bin == "" {
		t.Skip("未设置 MIHOMO_LIVE_BIN，跳过真实 mihomo 校验")
	}
	t.Setenv("PATH", filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	setupSyncTest(t)

	parsed, err := ParseClashSubscription([]byte(`proxies:
  - {name: 台湾 01, type: http, server: 127.0.0.1, port: 10808}
  - {name: 台湾 01, type: http, server: 127.0.0.1, port: 10808}
  - {name: 坏节点, type: unknownproto, server: 1.2.3.4, port: 443}
`))
	if err != nil {
		t.Fatal(err)
	}
	// 重名节点在解析阶段已加后缀；不支持的类型由 mihomo 校验时剔除，其余节点保留。
	kept, dropped, err := ValidateMihomoNodes(PlanMihomoNodes(parsed, 40001, nil))
	if err != nil || len(kept) != 2 || !slices.Equal(dropped, []string{"坏节点"}) {
		t.Fatalf("真实 mihomo 校验结果异常: kept=%+v dropped=%v err=%v", kept, dropped, err)
	}
	if kept[0].Name != "台湾 01" || kept[1].Name != "台湾 01 (2)" || kept[1].Port != 40002 {
		t.Fatalf("重名节点应加后缀且端口不位移: %+v", kept)
	}
	bad := PlanMihomoNodes(parsed, 40001, nil)[2:]
	if _, _, err = ValidateMihomoNodes(bad); err == nil {
		t.Fatal("只有不可加载的节点时应报错")
	}
}

func TestEnsureMihomoRunning(t *testing.T) {
	setupSyncTest(t)
	StopMihomo()
	t.Cleanup(StopMihomo)
	if err := WriteMihomoConfig(planNames([]string{"日本 01"}, 40001, nil)); err != nil {
		t.Fatal(err)
	}

	// 启动即退出（配置加载失败的典型表现）：必须如实报错，不能报告启动成功。
	installFakeMihomo(t, fakeMihomoTestBody, "exit 1")
	if err := EnsureMihomoRunning(); err == nil || !strings.Contains(err.Error(), "退出") {
		t.Fatalf("启动即退出应报错: %v", err)
	}
	if MihomoRunning() {
		t.Fatal("已退出的进程不应报告为运行中")
	}

	// 进程稳定运行：报成功；已在运行时再启动是空操作。
	installFakeMihomo(t, fakeMihomoTestBody, "exec sleep 60")
	if err := EnsureMihomoRunning(); err != nil {
		t.Fatalf("进程稳定运行应报成功: %v", err)
	}
	if !MihomoRunning() {
		t.Fatal("进程运行中应报告为运行中")
	}
	if err := EnsureMihomoRunning(); err != nil {
		t.Fatalf("已运行时应跳过启动: %v", err)
	}
}
