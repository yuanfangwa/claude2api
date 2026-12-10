package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"claude2api/internal/config"
	"claude2api/internal/repository"
	"claude2api/internal/service"
)

// mixedSubscription 含一个内置 mihomo 加载不了的节点。
const mixedSubscription = `proxies:
  - {name: 日本 01, type: ss, server: a, port: 1}
  - {name: 坏节点, type: unknownproto, server: b, port: 1}
  - {name: 美国 02, type: ss, server: c, port: 1}
`

// installFakeMihomo 在 PATH 最前面放一个假 mihomo：校验模式（-t）下配置含
// "unknownproto" 即判为不可加载；正常启动时挂起直到被结束。
func installFakeMihomo(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nmode=\"\"\nwhile [ $# -gt 0 ]; do\n  case \"$1\" in\n" +
		"    -t) mode=t ;;\n    -f) shift; conf=\"$1\" ;;\n  esac\n  shift\ndone\n" +
		"if [ \"$mode\" = t ]; then\n  if grep -q unknownproto \"$conf\"; then exit 1; fi\n  exit 0\nfi\n" +
		"exec sleep 60\n"
	if err := os.WriteFile(filepath.Join(dir, "mihomo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestMihomoSyncSkipsUnloadableNodes(t *testing.T) {
	r := setupGroupTest(t)
	r.POST("/api/mihomo/sync", AdminMihomoSync)
	service.StopMihomo()
	t.Cleanup(service.StopMihomo)
	installFakeMihomo(t)
	sub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(mixedSubscription))
	}))
	defer sub.Close()
	config.Update(map[string]any{"subscription_url": sub.URL})

	// 一个节点加载不了不应拖垮整次同步：剔除它，其余节点照常建组、拉起 mihomo。
	code, body := postJSON(t, r, "/api/mihomo/sync", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("同步应 200: %d %s", code, body)
	}
	var resp struct {
		Nodes   int      `json:"nodes"`
		Skipped []string `json:"skipped"`
		Started bool     `json:"started"`
		Warning string   `json:"warning"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Nodes != 2 || !slices.Equal(resp.Skipped, []string{"坏节点"}) || !resp.Started || resp.Warning != "" {
		t.Fatalf("同步响应异常: %+v", resp)
	}
	if groups := repository.ListProxyGroups(); len(groups) != 2 {
		t.Fatalf("只为可加载的节点建组: %+v", groups)
	}
	conf, err := os.ReadFile(service.MihomoConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(conf), "坏节点") || strings.Contains(string(conf), "unknownproto") {
		t.Fatalf("落盘配置不应包含加载不了的节点:\n%s", conf)
	}
}
